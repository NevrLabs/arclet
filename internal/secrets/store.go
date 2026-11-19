// Package secrets stores provider tokens for a trusted standalone install.
package secrets

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/chacha20poly1305"
)

const (
	keyDirName     = "keys"
	keyFileName    = "secret.key"
	maxTokenBytes  = 4 << 10
	sealedOverhead = chacha20poly1305.NonceSizeX + chacha20poly1305.Overhead
	minSealedBytes = sealedOverhead + 1
	maxSealedBytes = sealedOverhead + maxTokenBytes
	aadPrefix      = "arclet:provider:v1:"
)

var (
	errKeyDir     = errors.New("key directory must be owned by this user with mode 0700")
	errKeyFile    = errors.New("secret key must be an owned 32-byte regular file with mode 0600")
	errKeyMissing = errors.New("secret key is missing")
	errInitKey    = errors.New("cannot initialize secret key")
	errToken      = errors.New("provider token must contain 1–4096 printable non-space ASCII bytes")
	errSet        = errors.New("cannot store provider secret")
	errResolve    = errors.New("cannot resolve provider secret")
)

// InitKey creates the install key if absent. An existing key must validate.
// The caller must already have verified the private install home.
func InitKey(home string) error {
	return initKey(home, syncDir)
}

func initKey(home string, syncDirectory func(string) error) error {
	dir := filepath.Join(home, keyDirName)
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return errInitKey
	}
	if !privateDir(dir) {
		return errKeyDir
	}
	path := filepath.Join(dir, keyFileName)
	err := checkKey(path)
	if err == errKeyMissing {
		err = createKey(dir, path)
	}
	if err != nil {
		return err
	}
	// Sync both entries, even if another attempt already published the key.
	if syncDirectory(dir) != nil || syncDirectory(home) != nil {
		return errInitKey
	}
	return nil
}

func syncDir(path string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func createKey(dir, path string) error {
	f, err := os.CreateTemp(dir, ".secret-key-*")
	if err != nil {
		return errInitKey
	}
	defer os.Remove(f.Name())
	defer f.Close()
	var key [chacha20poly1305.KeySize]byte
	defer clear(key[:])
	_, _ = rand.Read(key[:])
	if err := f.Chmod(0600); err != nil {
		return errInitKey
	}
	if _, err := f.Write(key[:]); err != nil || f.Sync() != nil {
		return errInitKey
	}
	if err := f.Close(); err != nil {
		return errInitKey
	}
	// Publish only a complete key; Link cannot replace an existing entry.
	if err := os.Link(f.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return checkKey(path)
		}
		return errInitKey
	}
	return nil
}

// ReadKey reads the install key under an already verified private home.
func ReadKey(home string) ([]byte, error) {
	dir := filepath.Join(home, keyDirName)
	if !privateDir(dir) {
		return nil, errKeyDir
	}
	return readKey(filepath.Join(dir, keyFileName))
}

func privateDir(dir string) bool {
	info, err := os.Lstat(dir)
	return err == nil && info.Mode() == os.ModeDir|0700 && owned(info)
}

func owned(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

func checkKey(path string) error {
	key, err := readKey(path)
	clear(key)
	return err
}

func readKey(path string) ([]byte, error) {
	// Do not follow leaf symlinks or wait for a FIFO writer. Validate the
	// opened descriptor, not a potentially stale stat of the path.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errKeyMissing
	}
	if err != nil {
		return nil, errKeyFile
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Mode() != 0600 || !owned(info) || info.Size() != chacha20poly1305.KeySize {
		return nil, errKeyFile
	}
	key, err := io.ReadAll(io.LimitReader(f, chacha20poly1305.KeySize+1))
	if err != nil || len(key) != chacha20poly1305.KeySize {
		clear(key)
		return nil, errKeyFile
	}
	return key, nil
}

// ReadToken reads one token with an optional final LF or CRLF.
func ReadToken(in io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(in, maxTokenBytes+3))
	token, hasLF := bytes.CutSuffix(data, []byte("\n"))
	if hasLF {
		token = bytes.TrimSuffix(token, []byte("\r"))
	}
	if err != nil || !validToken(token) {
		clear(data)
		return nil, errToken
	}
	return token, nil
}

func validToken(token []byte) bool {
	if len(token) == 0 || len(token) > maxTokenBytes {
		return false
	}
	for _, b := range token {
		if b < '!' || b > '~' {
			return false
		}
	}
	return true
}

// Set stores a named provider token or replaces an authenticated, unchanged record.
func Set(ctx context.Context, pool *pgxpool.Pool, key []byte, name string, token []byte) error {
	sealed, err := seal(key, name, token)
	if err != nil {
		return err
	}
	// Keep malformed rows distinguishable from missing rows without fetching oversized data.
	var current []byte
	err = pool.QueryRow(ctx, `SELECT CASE WHEN octet_length(sealed) BETWEEN $2 AND $3 THEN sealed END
		FROM arclet_core.secrets WHERE name = $1`, name, minSealedBytes, maxSealedBytes).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		tag, err := pool.Exec(ctx, `INSERT INTO arclet_core.secrets (name, sealed) VALUES ($1, $2)
			ON CONFLICT (name) DO NOTHING`, name, sealed)
		if err != nil || tag.RowsAffected() != 1 {
			return errSet
		}
		return nil
	}
	if err != nil {
		return errSet
	}
	old, err := openToken(key, name, current)
	clear(old)
	if err != nil {
		return errSet
	}
	// Only replace the exact ciphertext that was authenticated above.
	tag, err := pool.Exec(ctx, `UPDATE arclet_core.secrets SET sealed = $2 WHERE name = $1 AND sealed = $3`,
		name, sealed, current)
	if err != nil || tag.RowsAffected() != 1 {
		return errSet
	}
	return nil
}

// Resolve authenticates and decrypts a named provider token.
func Resolve(ctx context.Context, pool *pgxpool.Pool, key []byte, name string) (string, error) {
	if name == "" || len(key) != chacha20poly1305.KeySize {
		return "", errResolve
	}
	// Do not transfer an oversized database value to the client.
	var sealed []byte
	if err := pool.QueryRow(ctx, `SELECT sealed FROM arclet_core.secrets
		WHERE name = $1 AND octet_length(sealed) BETWEEN $2 AND $3`, name, minSealedBytes, maxSealedBytes).Scan(&sealed); err != nil {
		return "", errResolve
	}
	return unseal(key, name, sealed)
}

func seal(key []byte, name string, token []byte) ([]byte, error) {
	if name == "" || !validToken(token) {
		return nil, errSet
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, errSet
	}
	nonce := make([]byte, chacha20poly1305.NonceSizeX, sealedOverhead+len(token))
	_, _ = rand.Read(nonce)
	return aead.Seal(nonce, nonce, token, []byte(aadPrefix+name)), nil
}

func unseal(key []byte, name string, sealed []byte) (string, error) {
	token, err := openToken(key, name, sealed)
	defer clear(token)
	return string(token), err
}

func openToken(key []byte, name string, sealed []byte) ([]byte, error) {
	if len(sealed) < minSealedBytes || len(sealed) > maxSealedBytes || name == "" {
		return nil, errResolve
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, errResolve
	}
	nonce, ciphertext := sealed[:chacha20poly1305.NonceSizeX], sealed[chacha20poly1305.NonceSizeX:]
	token, err := aead.Open(nil, nonce, ciphertext, []byte(aadPrefix+name))
	if err != nil || !validToken(token) {
		clear(token)
		return nil, errResolve
	}
	return token, nil
}

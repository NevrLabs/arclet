// Package secrets stores provider tokens for a trusted standalone install.
package secrets

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

// KeyPath is the install key's location under home.
func KeyPath(home string) string { return filepath.Join(home, keyDirName, keyFileName) }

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
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, errKeyMissing
	case errors.Is(err, syscall.EMFILE):
		return nil, errors.New("cannot open secret key: too many open files")
	case errors.Is(err, syscall.ENFILE):
		return nil, errors.New("cannot open secret key: too many open files in system")
	case err != nil:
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

var (
	errOrigin      = errors.New("secrets: invalid provider origin")
	errWrongOrigin = errors.New("secrets: provider origin does not match stored binding")
	errNotLegacy   = errors.New("secrets: rebind requires an unbound provider secret")
	errUnbound     = errors.New("secrets: provider secret is unbound; use arclet secrets rebind")
)

// ProviderEndpoint holds the normalized URL used on the wire and for origin checks.
type ProviderEndpoint struct {
	u  url.URL
	ip netip.Addr
}

func ParseProviderEndpoint(raw string) (ProviderEndpoint, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.Host == "" || strings.Contains(raw, "#") ||
		(u.Scheme != "https" && u.Scheme != "http") {
		return ProviderEndpoint{}, errOrigin
	}

	var host, suffix string
	bracketed := strings.HasPrefix(u.Host, "[")
	if bracketed {
		var ok bool
		host, suffix, ok = strings.Cut(u.Host[1:], "]")
		if !ok {
			return ProviderEndpoint{}, errOrigin
		}
	} else {
		host = u.Host
		if i := strings.IndexByte(host, ':'); i >= 0 {
			host, suffix = host[:i], host[i:]
		}
	}
	ip, ipErr := netip.ParseAddr(host)
	switch {
	case bracketed:
		if ipErr != nil || !ip.Is6() || ip.Zone() != "" {
			return ProviderEndpoint{}, errOrigin
		}
		host = ip.String()
	case ipErr == nil && ip.Is4():
		host = ip.String()
	default:
		if !validDNSHost(host) {
			return ProviderEndpoint{}, errOrigin
		}
		host = strings.ToLower(host)
	}

	port := 443
	if u.Scheme == "http" {
		port = 80
	}
	if suffix != "" {
		digits, ok := strings.CutPrefix(suffix, ":")
		n, err := strconv.ParseUint(digits, 10, 16)
		if !ok || err != nil || n == 0 {
			return ProviderEndpoint{}, errOrigin
		}
		port = int(n)
	}
	u.Host = net.JoinHostPort(host, strconv.Itoa(port))
	return ProviderEndpoint{u: *u, ip: ip}, nil
}

func validDNSHost(host string) bool {
	if len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' ||
			strings.Trim(label, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != "" {
			return false
		}
	}
	return true
}

func (e ProviderEndpoint) URL() string    { return e.u.String() }
func (e ProviderEndpoint) Scheme() string { return e.u.Scheme }

// RequiresCredential retains keyless localhost and mapped loopback support.
func (e ProviderEndpoint) RequiresCredential() bool {
	return e.u.Hostname() != "localhost" && !e.ip.Unmap().IsLoopback()
}

func (e ProviderEndpoint) AllowsStoredSecret(allowHTTP bool) bool {
	return e.u.Scheme == "https" || (e.u.Scheme == "http" && allowHTTP && e.ip.IsLoopback() && !e.ip.Is4In6())
}

func (e ProviderEndpoint) origin() string { return e.u.Scheme + "://" + e.u.Host }

// ProviderOrigin is an explicitly validated write target, not a request URL.
type ProviderOrigin struct{ value string }

func (o ProviderOrigin) String() string { return o.value }

func ParseProviderOrigin(raw string, allowHTTP bool) (ProviderOrigin, error) {
	e, err := ParseProviderEndpoint(raw)
	if err != nil || !e.AllowsStoredSecret(allowHTTP) ||
		(e.u.EscapedPath() != "" && e.u.EscapedPath() != "/") || e.u.ForceQuery || e.u.RawQuery != "" {
		return ProviderOrigin{}, errOrigin
	}
	return ProviderOrigin{e.origin()}, nil
}

type record struct {
	sealed []byte
	origin *string // NULL is the only legacy marker
}

func readRecord(ctx context.Context, pool *pgxpool.Pool, name string) (record, error) {
	var r record
	// Keep malformed rows distinguishable from missing rows without fetching oversized data.
	err := pool.QueryRow(ctx, `SELECT CASE WHEN octet_length(sealed) BETWEEN $2 AND $3 THEN sealed END, provider_origin
		FROM arclet_core.secrets WHERE name = $1`, name, minSealedBytes, maxSealedBytes).Scan(&r.sealed, &r.origin)
	return r, err
}

// Set creates a bound record or rotates it at the same authenticated origin.
func Set(ctx context.Context, pool *pgxpool.Pool, key []byte, name string, origin ProviderOrigin, token []byte) error {
	return store(ctx, pool, key, name, origin, token, false)
}

// Rebind replaces an authentic legacy envelope with a bound record and fresh token.
func Rebind(ctx context.Context, pool *pgxpool.Pool, key []byte, name string, origin ProviderOrigin, token []byte) error {
	return store(ctx, pool, key, name, origin, token, true)
}

func store(ctx context.Context, pool *pgxpool.Pool, key []byte, name string, origin ProviderOrigin, token []byte, rebind bool) error {
	if origin.value == "" {
		return errOrigin
	}
	r, err := readRecord(ctx, pool, name)
	missing := errors.Is(err, pgx.ErrNoRows)
	if !missing && err != nil {
		return errSet
	}
	switch {
	case rebind && (missing || r.origin != nil):
		return errNotLegacy
	case !rebind && !missing && r.origin == nil:
		return errUnbound
	case r.origin != nil && *r.origin != origin.value:
		return errWrongOrigin
	}
	if !missing {
		old, err := openToken(key, name, r.origin, r.sealed)
		clear(old)
		if err != nil {
			return errSet
		}
	}
	sealed, err := seal(key, name, origin.value, token)
	if err != nil {
		return err
	}
	if missing {
		tag, err := pool.Exec(ctx, `INSERT INTO arclet_core.secrets (name, sealed, provider_origin) VALUES ($1, $2, $3)
			ON CONFLICT (name) DO NOTHING`, name, sealed, origin.value)
		if err != nil || tag.RowsAffected() != 1 {
			return errSet
		}
		return nil
	}
	// Replace only the exact origin and envelope that were authenticated above.
	tag, err := pool.Exec(ctx, `UPDATE arclet_core.secrets SET sealed = $2, provider_origin = $3
		WHERE name = $1 AND sealed = $4 AND provider_origin IS NOT DISTINCT FROM $5`,
		name, sealed, origin.value, r.sealed, r.origin)
	if err != nil || tag.RowsAffected() != 1 {
		return errSet
	}
	return nil
}

// Resolve returns a token only for its bound outbound endpoint.
func Resolve(ctx context.Context, pool *pgxpool.Pool, key []byte, name, endpoint string, allowHTTP bool) (string, error) {
	e, err := ParseProviderEndpoint(endpoint)
	if err != nil || !e.AllowsStoredSecret(allowHTTP) || name == "" || len(key) != chacha20poly1305.KeySize {
		return "", errResolve
	}
	r, err := readRecord(ctx, pool, name)
	if err != nil || r.origin == nil || *r.origin != e.origin() {
		return "", errResolve
	}
	return unseal(key, name, r.origin, r.sealed)
}

// Verify checks custody against the recorded AAD without resolving a provider target.
func Verify(ctx context.Context, pool *pgxpool.Pool, key []byte, name string) error {
	r, err := readRecord(ctx, pool, name)
	if err != nil {
		return errResolve
	}
	token, err := openToken(key, name, r.origin, r.sealed)
	clear(token)
	return err
}

func aad(name string, origin *string) []byte {
	if origin == nil {
		return []byte(aadPrefix + name)
	}
	return []byte("arclet:provider:v2:" + name + "\x00" + *origin)
}

func seal(key []byte, name, origin string, token []byte) ([]byte, error) {
	if name == "" || strings.ContainsRune(name, 0) || origin == "" || !validToken(token) {
		return nil, errSet
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, errSet
	}
	nonce := make([]byte, chacha20poly1305.NonceSizeX, sealedOverhead+len(token))
	_, _ = rand.Read(nonce)
	return aead.Seal(nonce, nonce, token, aad(name, &origin)), nil
}

func unseal(key []byte, name string, origin *string, sealed []byte) (string, error) {
	token, err := openToken(key, name, origin, sealed)
	defer clear(token)
	return string(token), err
}

func openToken(key []byte, name string, origin *string, sealed []byte) ([]byte, error) {
	if len(sealed) < minSealedBytes || len(sealed) > maxSealedBytes || name == "" || strings.ContainsRune(name, 0) {
		return nil, errResolve
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, errResolve
	}
	nonce, ciphertext := sealed[:chacha20poly1305.NonceSizeX], sealed[chacha20poly1305.NonceSizeX:]
	token, err := aead.Open(nil, nonce, ciphertext, aad(name, origin))
	if err != nil || !validToken(token) {
		clear(token)
		return nil, errResolve
	}
	return token, nil
}

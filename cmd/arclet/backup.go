package main

// lane backup (C6): pg_dump/pg_restore based backup and rehearsed restore drill.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/jackc/pgx/v5"
)

const (
	dumpSuffix     = ".dump"
	manifestSuffix = ".json"
	scratchPrefix  = "arclet_drill_"
)

// pgEnvNames maps the libpq connection parameters accepted in the ARCLET_DSN
// query to their client environment variables.
var pgEnvNames = map[string]string{
	"application_name": "PGAPPNAME",
	"connect_timeout":  "PGCONNECT_TIMEOUT",
	"dbname":           "PGDATABASE",
	"host":             "PGHOST",
	"options":          "PGOPTIONS",
	"password":         "PGPASSWORD",
	"port":             "PGPORT",
	"sslcert":          "PGSSLCERT",
	"sslkey":           "PGSSLKEY",
	"sslmode":          "PGSSLMODE",
	"sslrootcert":      "PGSSLROOTCERT",
	"user":             "PGUSER",
}

// pgEnv translates a URL-form DSN into libpq environment variables so client
// binaries receive credentials only through their environment, never argv.
func pgEnv(dsn string) ([]string, error) {
	u, err := url.Parse(dsn)
	scheme := ""
	if err == nil {
		scheme = strings.ToLower(u.Scheme)
	}
	if err != nil || (scheme != "postgres" && scheme != "postgresql") {
		return nil, errors.New("ARCLET_DSN must be a URL-form PostgreSQL DSN (postgres://user@host/db)")
	}
	query := u.Query()
	dbname := query.Get("dbname")
	if dbname == "" {
		dbname = strings.TrimPrefix(u.Path, "/")
	}
	if dbname == "" {
		return nil, errors.New("ARCLET_DSN must name a database")
	}
	env := make([]string, 0, len(pgEnvNames)+1)
	set := func(name, value string) {
		if value != "" {
			env = append(env, name+"="+value)
		}
	}
	set("PGDATABASE", dbname)
	for key, name := range pgEnvNames {
		if key == "dbname" {
			continue
		}
		set(name, query.Get(key))
	}
	// The userinfo carries the defaults; query parameters win.
	if query.Get("host") == "" {
		set("PGHOST", u.Hostname())
	}
	if query.Get("port") == "" {
		set("PGPORT", u.Port())
	}
	if u.User != nil {
		if query.Get("user") == "" {
			set("PGUSER", u.User.Username())
		}
		if query.Get("password") == "" {
			password, _ := u.User.Password()
			set("PGPASSWORD", password)
		}
	}
	return env, nil
}

// environment returns base with every extra entry replacing its base value,
// so a child never receives the same variable twice.
func environment(base, extra []string) []string {
	overrides := make(map[string]bool, len(extra))
	for _, kv := range extra {
		key, _, _ := strings.Cut(kv, "=")
		overrides[key] = true
	}
	env := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		key, _, _ := strings.Cut(kv, "=")
		if !overrides[key] {
			env = append(env, kv)
		}
	}
	return append(env, extra...)
}

func withEnv(env []string, key, value string) []string {
	filtered := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if name, _, _ := strings.Cut(kv, "="); name != key {
			filtered = append(filtered, kv)
		}
	}
	return append(filtered, key+"="+value)
}

// pgBin locates a libpq client binary next to ARCLET_TEST_PSQL or on PATH.
func pgBin(name string) (string, error) {
	if psql := os.Getenv("ARCLET_TEST_PSQL"); psql != "" {
		dir := filepath.Dir(psql)
		candidate := filepath.Join(dir, name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
		return "", fmt.Errorf("%s not found next to ARCLET_TEST_PSQL (%s)", name, dir)
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s not found on PATH", name)
	}
	return path, nil
}

func ownedByEuid(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

func ensurePrivateDir(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != os.ModeDir|0700 || !ownedByEuid(info) {
		return errors.New("backup directory must be a directory owned by this user with mode 0700")
	}
	return nil
}

func buildCommit() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return ""
}

func hashFile(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return size, hex.EncodeToString(h.Sum(nil)), nil
}

func runBackup(ctx context.Context, args []string, out io.Writer) error {
	usage := errors.New("usage: arclet backup --out DIR [--include-key]")
	flags := flag.NewFlagSet("backup", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	target := flags.String("out", "", "backup directory, created with mode 0700")
	includeKey := flags.Bool("include-key", false, "also copy the secret key into the backup directory")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *target == "" {
		return usage
	}
	dsn := os.Getenv("ARCLET_DSN")
	if dsn == "" {
		return errors.New("set ARCLET_DSN to a dedicated PostgreSQL database")
	}
	connEnv, err := pgEnv(dsn)
	if err != nil {
		return err
	}
	if err := ensurePrivateDir(*target); err != nil {
		return err
	}
	pgDump, err := pgBin("pg_dump")
	if err != nil {
		return err
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	dumpPath := filepath.Join(*target, "arclet-"+stamp+dumpSuffix)
	// Build under a private temporary name and publish by link: a failed or
	// partial dump never replaces an existing backup, and the file never
	// appears with a wider mode than 0600.
	tmp, err := os.CreateTemp(*target, ".arclet-dump-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpName)
	dumpCmd := exec.CommandContext(ctx, pgDump, "-Fc", "-f", tmpName)
	dumpCmd.Env = environment(os.Environ(), connEnv)
	dumpCmd.Stderr = os.Stderr
	if err := dumpCmd.Run(); err != nil {
		return fmt.Errorf("pg_dump failed: %w", err)
	}
	if err := os.Chmod(tmpName, 0600); err != nil {
		return err
	}
	if err := os.Link(tmpName, dumpPath); err != nil {
		if errors.Is(err, os.ErrExist) {
			return errors.New("a backup for this second already exists: " + filepath.Base(dumpPath))
		}
		return err
	}
	size, sum, err := hashFile(dumpPath)
	if err != nil {
		return err
	}
	manifest := struct {
		File    string `json:"file"`
		Sha256  string `json:"sha256"`
		Bytes   int64  `json:"bytes"`
		Created string `json:"created"`
		Commit  string `json:"arclet_commit,omitempty"`
	}{File: filepath.Base(dumpPath), Sha256: sum, Bytes: size, Created: stamp, Commit: buildCommit()}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	manifestPath := strings.TrimSuffix(dumpPath, dumpSuffix) + manifestSuffix
	if err := os.WriteFile(manifestPath, append(raw, '\n'), 0600); err != nil {
		return err
	}
	fmt.Fprintf(out, "backup: %s (%d bytes)\nsha256: %s\nmanifest: %s\n",
		filepath.Base(dumpPath), size, sum, filepath.Base(manifestPath))
	if !*includeKey {
		return nil
	}
	sock, err := socketPath(false)
	if err != nil {
		return fmt.Errorf("cannot locate the install key: %w", err)
	}
	key, err := secrets.ReadKey(filepath.Dir(sock))
	if err != nil {
		return err
	}
	keyCopy := filepath.Join(*target, "secret.key")
	if err := os.WriteFile(keyCopy, key, 0600); err != nil {
		return err
	}
	fmt.Fprintln(out, "WARNING: secret.key was copied next to the database backup. The key decrypts every stored provider secret; keep this copy offline, separate from the dump, and delete it after use. Prefer running backup without --include-key.")
	return nil
}

type backupManifest struct {
	File   string `json:"file"`
	Sha256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

func runRestoreDrill(ctx context.Context, args []string, out io.Writer) error {
	usage := errors.New("usage: arclet restore-drill --from FILE.dump")
	flags := flag.NewFlagSet("restore-drill", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	from := flags.String("from", "", "dump file produced by arclet backup")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *from == "" {
		return usage
	}
	dump, err := os.OpenFile(*from, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer dump.Close()
	if info, err := dump.Stat(); err != nil || !info.Mode().IsRegular() {
		return errors.New("backup must be a regular dump file")
	}
	manifestPath := strings.TrimSuffix(*from, dumpSuffix) + manifestSuffix
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return fmt.Errorf("cannot read the backup manifest: %w", err)
	}
	var manifest backupManifest
	if err := json.Unmarshal(raw, &manifest); err != nil || len(manifest.Sha256) != 64 {
		return errors.New("backup manifest is missing a usable sha256")
	}
	h := sha256.New()
	if _, err := io.Copy(h, dump); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != manifest.Sha256 {
		return errors.New("backup checksum mismatch; the dump is corrupted or was altered after the manifest was written")
	}
	dsn := os.Getenv("ARCLET_DSN")
	if dsn == "" {
		return errors.New("set ARCLET_DSN to a dedicated PostgreSQL database")
	}
	connEnv, err := pgEnv(dsn)
	if err != nil {
		return err
	}
	pgRestore, err := pgBin("pg_restore")
	if err != nil {
		return err
	}
	adminDSN, err := engine.WithDatabase(dsn, "postgres")
	if err != nil {
		return err
	}
	admin, err := engine.Connect(ctx, adminDSN, engine.DefaultLimits)
	if err != nil {
		return errors.New("cannot connect to PostgreSQL")
	}
	defer admin.Close()
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return err
	}
	scratch := scratchPrefix + hex.EncodeToString(suffix)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+scratch); err != nil {
		return fmt.Errorf("cannot create the scratch database %s (does this role have CREATEDB?): %w", scratch, err)
	}
	defer func() {
		dropCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, _ = admin.Exec(dropCtx, "DROP DATABASE "+scratch+" WITH (FORCE)")
	}()
	restoreCmd := exec.CommandContext(ctx, pgRestore, "--exit-on-error", "-d", scratch, *from)
	restoreCmd.Env = environment(os.Environ(), withEnv(connEnv, "PGDATABASE", scratch))
	restoreCmd.Stderr = os.Stderr
	if err := restoreCmd.Run(); err != nil {
		return fmt.Errorf("pg_restore failed; the backup did not restore cleanly: %w", err)
	}
	scratchDSN, err := engine.WithDatabase(dsn, scratch)
	if err != nil {
		return err
	}
	pool, err := engine.Connect(ctx, scratchDSN, engine.DefaultLimits)
	if err != nil {
		return errors.New("cannot connect to the restored scratch database")
	}
	defer pool.Close()
	for _, table := range []string{"session", "task", "submission", "entry", "secrets", "schedule", "hermes_message"} {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass('arclet_core.`+table+`') IS NOT NULL`).Scan(&exists); err != nil || !exists {
			return errors.New("restored schema is incomplete: missing arclet_core." + table)
		}
	}
	var sessions, tasks int64
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM arclet_core.session), (SELECT count(*) FROM arclet_core.task)`).
		Scan(&sessions, &tasks); err != nil {
		return err
	}
	fmt.Fprintf(out, "restore drill: checksum ok, schema ok, %d sessions, %d tasks\n", sessions, tasks)
	var name string
	err = pool.QueryRow(ctx, `SELECT name FROM arclet_core.secrets ORDER BY name LIMIT 1`).Scan(&name)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		fmt.Fprintln(out, "restore drill: no stored secrets; key decryption not exercised")
	case err != nil:
		return errors.New("cannot read restored secrets")
	default:
		var key []byte
		var keyErr error
		if sock, sockErr := socketPath(false); sockErr != nil {
			keyErr = sockErr
		} else {
			key, keyErr = secrets.ReadKey(filepath.Dir(sock))
		}
		if keyErr != nil {
			fmt.Fprintln(out, "restore drill: note: install key unavailable; secret decryption not verified")
			break
		}
		if _, err := secrets.Resolve(ctx, pool, key, name); err != nil {
			return errors.New("restored secret did not decrypt with the install key; the key backup does not match this database")
		}
		// The plaintext token is discarded; only successful decryption is reported.
		fmt.Fprintln(out, "restore drill: verified the install key decrypts a stored secret (plaintext discarded)")
	}
	fmt.Fprintln(out, "restore drill: scratch database dropped; the live database was not modified")
	return nil
}

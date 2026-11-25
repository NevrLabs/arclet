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
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	dumpSuffix        = ".dump"
	manifestSuffix    = ".json"
	scratchPrefix     = "arclet_drill_"
	backupPrefix      = "arclet-"
	backupStampLayout = "20060102T150405Z"
	maxManifest       = 64 << 10
)

type backupConnection struct {
	database, user, password, host, port, mode, ca string
}

// Parse once; neither client gets the original URL or gets to pick a target.
func parseBackupConnection(dsn string) (backupConnection, error) {
	var c backupConnection
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Opaque != "" || strings.ContainsAny(dsn, " #") {
		return c, errors.New("ARCLET_DSN must be a URL-form PostgreSQL DSN without a fragment")
	}
	badDatabase := errors.New("ARCLET_DSN database must be specified only in the URL path")
	c.database = strings.TrimPrefix(u.Path, "/")
	if !validID(c.database) || len(c.database) > 63 {
		return c, badDatabase
	}
	if u.User != nil {
		c.user = u.User.Username()
		c.password, _ = u.User.Password()
	}
	_, authority, _ := strings.Cut(dsn, "://")
	if end := strings.IndexAny(authority, "/?"); end >= 0 {
		authority = authority[:end]
	}
	if strings.Count(authority, "@") != 1 || len(c.user) == 0 || len(c.user) > 63 || !validConnectionValue(c.user) || !validConnectionValue(c.password) {
		return c, errors.New("ARCLET_DSN must specify valid userinfo")
	}
	query, err := url.ParseQuery(u.RawQuery)
	malformed := errors.New("ARCLET_DSN has a malformed query")
	if err != nil || u.ForceQuery {
		return c, malformed
	}
	if u.RawQuery != "" {
		for _, pair := range strings.Split(u.RawQuery, "&") {
			if strings.Count(pair, "=") != 1 {
				return c, malformed
			}
		}
	}
	for key, values := range query {
		if len(values) != 1 {
			return c, errors.New("ARCLET_DSN must not repeat query fields")
		}
		if values[0] == "" || !validConnectionValue(values[0]) {
			return c, malformed
		}
		switch key {
		case "host", "port", "sslmode", "sslrootcert":
		case "dbname", "database":
			return c, badDatabase
		default:
			return c, errors.New("ARCLET_DSN has an unsupported query field")
		}
	}
	c.mode, c.ca = query.Get("sslmode"), query.Get("sslrootcert")
	c.host, c.port = u.Hostname(), u.Port()
	badHost := errors.New("ARCLET_DSN must name exactly one valid host")
	badPort := errors.New("ARCLET_DSN must specify at most one valid port")
	if u.Host == "" {
		c.host, c.port = query.Get("host"), query.Get("port")
		if !filepath.IsAbs(c.host) || filepath.Clean(c.host) != c.host || strings.Contains(c.host, ",") {
			return c, badHost
		}
		if (c.mode != "" && c.mode != "disable") || c.ca != "" {
			return c, errors.New("ARCLET_DSN Unix sockets do not support TLS settings other than sslmode=disable")
		}
		c.mode = "disable"
	} else {
		if query.Has("host") || !validBackupTCPHost(c.host, strings.HasPrefix(u.Host, "[")) {
			return c, badHost
		}
		if query.Has("port") || strings.HasSuffix(u.Host, ":") {
			return c, badPort
		}
		if c.mode != "verify-full" && c.mode != "verify-ca" {
			return c, engine.ErrInsecureTransport
		}
		if !filepath.IsAbs(c.ca) {
			return c, errors.New("ARCLET_DSN TCP requires an absolute sslrootcert path")
		}
	}
	if c.port == "" {
		c.port = "5432"
	}
	port, err := strconv.ParseUint(c.port, 10, 16)
	if err != nil || port == 0 {
		return c, badPort
	}
	c.port = strconv.FormatUint(port, 10)
	return c, nil
}

func validConnectionValue(value string) bool {
	return utf8.ValidString(value) && strings.IndexFunc(value, unicode.IsControl) < 0
}

func validBackupTCPHost(host string, bracketed bool) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == "" && bracketed == ip.Is6()
	}
	if bracketed || len(host) > 254 {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") ||
			strings.Trim(label, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != "" {
			return false
		}
	}
	return true
}

func (c backupConnection) pgxDSN(database string) string {
	query := url.Values{
		"host": {c.host}, "port": {c.port}, "user": {c.user}, "password": {c.password},
		"sslmode": {c.mode}, "sslrootcert": {c.ca}, "passfile": {os.DevNull}, "sslcert": {""}, "sslkey": {""},
	}
	// pgx follows libpq's URI decoding, which requires %20 for spaces.
	u := url.URL{Path: "/" + database, RawQuery: strings.ReplaceAll(query.Encode(), "+", "%20")}
	// A hostless PostgreSQL URL needs an explicit authority separator.
	return "postgres://" + u.RequestURI()
}

func pgBaseEnv() []string {
	env := []string{}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "PG") && !strings.HasPrefix(kv, "ARCLET_DSN=") {
			env = append(env, kv)
		}
	}
	return env
}

func (c backupConnection) pgEnv(database string) []string {
	return append(pgBaseEnv(),
		"PGDATABASE="+database, "PGUSER="+c.user, "PGPASSWORD="+c.password, "PGHOST="+c.host, "PGPORT="+c.port,
		"PGSSLMODE="+c.mode, "PGSSLROOTCERT="+c.ca, "PGGSSENCMODE=disable", "PGPASSFILE="+os.DevNull,
		// A nonexistent path disables the default certificate even on older libpq.
		"PGSSLCERT="+os.DevNull+"/arclet", "PGSSLCRL="+os.DevNull+"/arclet",
	)
}

// pgBin locates a libpq client binary next to ARCLET_TEST_PSQL or on PATH.
func pgBin(name string) (string, error) {
	if psql := os.Getenv("ARCLET_TEST_PSQL"); psql != "" {
		dir := filepath.Dir(psql)
		candidate := filepath.Join(dir, name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
		return "", fmt.Errorf("%s not found next to ARCLET_TEST_PSQL", name)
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

func openBackupDir(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
}

func lockBackupDir(path string) (*os.File, error) {
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	invalid := errors.New("backup directory must be a real directory owned by this user with mode 0700")
	f, err := openBackupDir(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", invalid, err)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if info.Mode() != os.ModeDir|0700 || !ownedByEuid(info) {
		f.Close()
		return nil, invalid
	}
	// ponytail: one writer per DIR; revisit only if contention warrants it.
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("backup directory busy: %s", path)
		}
		return nil, fmt.Errorf("lock backup directory %s: %w", path, err)
	}
	return f, nil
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
	return hashBackup(f)
}

func hashBackup(r io.Reader) (int64, string, error) {
	h := sha256.New()
	size, err := io.Copy(h, r)
	if err != nil {
		return 0, "", err
	}
	return size, hex.EncodeToString(h.Sum(nil)), nil
}

func runBackup(ctx context.Context, args []string, out io.Writer) error {
	usage := errors.New("usage: arclet backup --out DIR [--keep N] (N must be a positive integer)")
	flags := flag.NewFlagSet("backup", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	target := flags.String("out", "", "backup directory, created with mode 0700")
	var keep int // zero only when the flag is omitted
	flags.Func("keep", "number of verified backups to retain", func(value string) error {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 {
			return usage
		}
		keep = n
		return nil
	})
	if flags.Parse(args) != nil || flags.NArg() != 0 || *target == "" {
		return usage
	}
	dsn := os.Getenv("ARCLET_DSN")
	if dsn == "" {
		return errors.New("set ARCLET_DSN to a dedicated PostgreSQL database")
	}
	conn, err := parseBackupConnection(dsn)
	if err != nil {
		return err
	}
	dir, err := filepath.Abs(*target)
	if err != nil {
		return err
	}
	lockedDir, err := lockBackupDir(dir)
	if err != nil {
		return err
	}
	defer lockedDir.Close()
	pgDump, err := pgBin("pg_dump")
	if err != nil {
		return err
	}
	pgRestore, err := pgBin("pg_restore")
	if err != nil {
		return err
	}
	stamp := time.Now().UTC().Format(backupStampLayout)
	name := backupPrefix + stamp
	stage, err := os.MkdirTemp(dir, ".arclet-backup-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	dumpPath := filepath.Join(stage, name+dumpSuffix)
	f, err := os.OpenFile(dumpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	dumpCmd := exec.CommandContext(ctx, pgDump, "-Fc", "-f", dumpPath, "--no-password")
	dumpCmd.Env = conn.pgEnv(conn.database)
	if err := dumpCmd.Run(); err != nil {
		return errors.New("pg_dump failed")
	}
	if err := os.Chmod(dumpPath, 0600); err != nil {
		return err
	}
	listCmd := exec.CommandContext(ctx, pgRestore, "--list", dumpPath)
	listCmd.Env = pgBaseEnv()
	if err := listCmd.Run(); err != nil {
		return errors.New("pg_restore --list failed; backup not published")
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
	published := filepath.Join(dir, name)
	// The directory lock serializes Arclet backups. External writers must stay out.
	if _, err := os.Lstat(published); err == nil {
		return errors.New("a backup destination for this second already exists: " + name)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(stage, published); err != nil {
		return err
	}
	fmt.Fprintf(out, "backup: %s (%d bytes)\nsha256: %s\nmanifest: %s\n",
		filepath.Join(published, filepath.Base(dumpPath)), size, sum, filepath.Join(published, filepath.Base(manifestPath)))
	if keep > 0 {
		if err := retainBackups(ctx, lockedDir, name, keep, out); err != nil {
			return fmt.Errorf("backup published; retention failed: %w", err)
		}
	}
	return nil
}

func retainBackups(ctx context.Context, dir *os.File, published string, keep int, out io.Writer) error {
	path := filepath.Join(dir.Name(), published)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("verify published pair %s: %w", path, err)
	}
	if valid, err := verifyBackupPair(path, published, strings.TrimPrefix(published, backupPrefix)); err != nil {
		return fmt.Errorf("verify published pair %s: %w", path, err)
	} else if !valid {
		return fmt.Errorf("verify published pair %s: invalid backup pair", path)
	}

	// ponytail: hash every matching pair before pruning; revisit only if scan cost warrants it.
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return fmt.Errorf("scan %s: %w", dir.Name(), err)
	}
	eligible := []string{published}
	for _, entry := range entries {
		name := entry.Name()
		stamp, ok := strings.CutPrefix(name, backupPrefix)
		if !ok || !entry.IsDir() || name == published {
			continue
		}
		if t, err := time.Parse(backupStampLayout, stamp); err != nil || t.Format(backupStampLayout) != stamp {
			continue
		}
		path := filepath.Join(dir.Name(), name)
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("scan pair %s: %w", path, err)
		}
		valid, err := verifyBackupPair(path, name, stamp)
		if err != nil {
			return fmt.Errorf("scan pair %s: %w", path, err)
		}
		if valid {
			eligible = append(eligible, name)
		}
	}
	if n := len(eligible) - keep; n > 0 {
		slices.Sort(eligible)
		victims := eligible[:n]
		if slices.Contains(victims, published) {
			return fmt.Errorf("no backups pruned: %s falls outside the newest %d (check clock and future-dated backups)", path, keep)
		}
		for _, name := range victims {
			if err := pruneBackupPair(ctx, dir.Name(), name); err != nil {
				return fmt.Errorf("prune %s: %w", filepath.Join(dir.Name(), name), err)
			}
			fmt.Fprintf(out, "pruned: %s\n", filepath.Join(dir.Name(), name))
		}
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("retaining backups in %s: %w", dir.Name(), err)
	}
	return nil
}

// A malformed pair is ineligible; filesystem errors stop the entire scan.
func verifyBackupPair(path, name, stamp string) (bool, error) {
	if ok, err := backupPairEntries(path, name); err != nil || !ok {
		return false, err
	}
	manifestFile, err := openRestoreFile(filepath.Join(path, name+manifestSuffix))
	if err != nil {
		return false, err
	}
	defer manifestFile.Close()
	raw, err := io.ReadAll(io.LimitReader(manifestFile, maxManifest+1))
	if err != nil {
		return false, err
	}
	var manifest struct {
		backupManifest
		Created string `json:"created"`
	}
	if len(raw) > maxManifest || json.Unmarshal(raw, &manifest) != nil ||
		manifest.File != name+dumpSuffix || manifest.Created != stamp ||
		manifest.Bytes < 1 || len(manifest.Sha256) != sha256.Size*2 {
		return false, nil
	}
	dump, err := openRestoreFile(filepath.Join(path, name+dumpSuffix))
	if err != nil {
		return false, err
	}
	defer dump.Close()
	size, sum, err := hashBackup(dump)
	return err == nil && size == manifest.Bytes && sum == manifest.Sha256, err
}

func backupPairEntries(path, name string) (bool, error) {
	dir, err := openBackupDir(path)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(3)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	if len(entries) != 2 {
		return false, nil
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || (entry.Name() != name+dumpSuffix && entry.Name() != name+manifestSuffix) {
			return false, nil
		}
	}
	return true, nil
}

func pruneBackupPair(ctx context.Context, dir, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	hidden, err := os.MkdirTemp(dir, ".arclet-prune-*")
	if err != nil {
		return err
	}
	// Unix rename replaces the reserved empty directory atomically; os.Rename refuses it.
	source := filepath.Join(dir, name)
	if err := syscall.Rename(source, hidden); err != nil {
		return errors.Join(&os.LinkError{Op: "rename", Old: source, New: hidden, Err: err}, os.Remove(hidden))
	}
	// Recheck the renamed pair, and never recursively remove a prune victim.
	if ok, err := backupPairEntries(hidden, name); err != nil {
		return fmt.Errorf("recheck %s: %w", hidden, err)
	} else if !ok {
		return fmt.Errorf("recheck %s: expected only the original dump and manifest", hidden)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("remove %s: %w", hidden, err)
	}
	for _, suffix := range []string{dumpSuffix, manifestSuffix} {
		if err := os.Remove(filepath.Join(hidden, name+suffix)); err != nil {
			return err
		}
	}
	return os.Remove(hidden)
}

type backupManifest struct {
	File   string `json:"file"`
	Sha256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

func runRestoreDrill(ctx context.Context, args []string, out io.Writer) error {
	return restoreDrill(ctx, args, out, func(ctx context.Context, dsn string, limits engine.Limits) (drillAdmin, error) {
		return engine.Connect(ctx, dsn, limits)
	}, engine.Connect)
}

type drillAdmin interface {
	Close()
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

type drillConnect func(context.Context, string, engine.Limits) (*pgxpool.Pool, error)

func restoreDrill(ctx context.Context, args []string, out io.Writer, connectAdmin func(context.Context, string, engine.Limits) (drillAdmin, error), connectScratch drillConnect) error {
	usage := errors.New("usage: arclet restore-drill --from FILE.dump")
	flags := flag.NewFlagSet("restore-drill", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	from := flags.String("from", "", "dump file produced by arclet backup")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *from == "" {
		return usage
	}
	snapshot, digest, err := verifiedRestoreInput(*from)
	if err != nil {
		return err
	}
	defer snapshot.Close()
	dsn := os.Getenv("ARCLET_DSN")
	if dsn == "" {
		return errors.New("set ARCLET_DSN to a dedicated PostgreSQL database")
	}
	conn, err := parseBackupConnection(dsn)
	if err != nil {
		return err
	}
	// pgx reads ambient settings in-process. Refuse them without mutating
	// process-wide state or letting a service file supply unpinned options.
	for _, kv := range os.Environ() {
		key, value, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(key, "PG") && value != "" {
			return errors.New("restore drill: unset inherited PG environment settings")
		}
	}
	pgRestore, err := pgBin("pg_restore")
	if err != nil {
		return err
	}
	admin, err := connectAdmin(ctx, conn.pgxDSN("postgres"), engine.DefaultLimits)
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
		return fmt.Errorf("cannot create the scratch database %s (does this role have CREATEDB?)", scratch)
	}
	var version int
	if err := withRestoreDrillScratch(ctx, out, scratch, admin.Exec, func() error {
		return restoreDrillIntoScratch(ctx, out, conn, scratch, pgRestore, snapshot, connectScratch, &version)
	}); err != nil {
		return err
	}
	fmt.Fprintf(out, "restore drill: snapshot ready: schema v%d, sha256 %s\n", version, digest)
	return nil
}

func verifiedRestoreInput(from string) (*os.File, string, error) {
	dump, err := openRestoreFile(from)
	if err != nil {
		return nil, "", fmt.Errorf("cannot open the backup dump: %w", err)
	}
	defer dump.Close()
	manifestPath := strings.TrimSuffix(from, dumpSuffix) + manifestSuffix
	manifestFile, err := openRestoreFile(manifestPath)
	if err != nil {
		return nil, "", fmt.Errorf("cannot open the backup manifest: %w", err)
	}
	defer manifestFile.Close()
	raw, err := io.ReadAll(io.LimitReader(manifestFile, maxManifest+1))
	if err != nil {
		return nil, "", errors.New("cannot read the backup manifest")
	}
	if len(raw) > maxManifest {
		return nil, "", errors.New("backup manifest exceeds 64 KiB")
	}
	var manifest backupManifest
	if err := json.Unmarshal(raw, &manifest); err != nil || len(manifest.Sha256) != 64 {
		return nil, "", errors.New("backup manifest is missing a usable sha256")
	}

	// Keep the verified bytes independent of both the source name and inode.
	snapshot, err := os.CreateTemp("", "arclet-restore-*")
	if err != nil {
		return nil, "", fmt.Errorf("cannot create the restore snapshot: %w", err)
	}
	if err := os.Remove(snapshot.Name()); err != nil {
		snapshot.Close()
		return nil, "", fmt.Errorf("cannot unlink the restore snapshot: %w", err)
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(snapshot, h), dump); err != nil {
		snapshot.Close()
		return nil, "", fmt.Errorf("cannot copy the restore snapshot: %w", err)
	}
	if hex.EncodeToString(h.Sum(nil)) != manifest.Sha256 {
		snapshot.Close()
		return nil, "", errors.New("backup checksum mismatch; the dump is corrupted or was altered after the manifest was written")
	}
	if _, err := snapshot.Seek(0, io.SeekStart); err != nil {
		snapshot.Close()
		return nil, "", fmt.Errorf("cannot rewind the restore snapshot: %w", err)
	}
	return snapshot, manifest.Sha256, nil
}

func openRestoreFile(path string) (*os.File, error) {
	// Non-blocking open lets the descriptor check reject a FIFO promptly.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("backup input must be a regular file")
	}
	return f, nil
}

func withRestoreDrillScratch(ctx context.Context, out io.Writer, scratch string, execDrop func(context.Context, string, ...any) (pgconn.CommandTag, error), restore func() error) (err error) {
	restored := false
	defer func() {
		// The restore callback closes its scratch pool before this runs.
		dropCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if _, dropErr := execDrop(dropCtx, "DROP DATABASE "+scratch+" WITH (FORCE)"); dropErr != nil {
			err = errors.Join(err, errors.New("restore drill: cleanup not confirmed for scratch database "+scratch))
		} else if restored {
			fmt.Fprintln(out, "restore drill: scratch database dropped; the live database was not modified")
		}
	}()
	err = restore()
	restored = err == nil
	return err
}

func restoreDrillIntoScratch(ctx context.Context, out io.Writer, conn backupConnection, scratch, pgRestore string, snapshot *os.File, connect drillConnect, version *int) error {
	restoreCmd := exec.CommandContext(ctx, pgRestore, "--exit-on-error", "--no-password", "-d", scratch)
	restoreCmd.Stdin = snapshot
	restoreCmd.Env = conn.pgEnv(scratch)
	if err := restoreCmd.Run(); err != nil {
		return errors.New("pg_restore failed; the backup did not restore cleanly")
	}
	pool, err := connect(ctx, conn.pgxDSN(scratch), engine.DefaultLimits)
	if err != nil {
		return errors.New("cannot connect to the restored scratch database")
	}
	defer pool.Close()
	if err := schemaCheck(ctx, pool); err != nil {
		return fmt.Errorf("restored database: %w", err)
	}
	var sessions, tasks int64
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM arclet_core.session),
		(SELECT count(*) FROM arclet_core.task), (SELECT max(version) FROM ONLY arclet_core.schema_version)`).
		Scan(&sessions, &tasks, version); err != nil {
		return errors.New("cannot read restored schema version or counts")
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
			return errors.New("restore drill: install key unavailable; secret decryption not verified")
		}
		defer clear(key)
		if err := secrets.Verify(ctx, pool, key, name); err != nil {
			return errors.New("restored secret did not decrypt with the install key; the key backup does not match this database")
		}
		// The plaintext token is discarded; only successful decryption is reported.
		fmt.Fprintln(out, "restore drill: verified the install key decrypts a stored secret (plaintext discarded)")
	}
	return nil
}

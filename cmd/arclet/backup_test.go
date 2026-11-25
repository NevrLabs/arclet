package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const backupTestDSN = "postgres://arclet:sup3rs3cret@/arclet?host=/private/tmp/drill-sock&port=54321&sslmode=disable"

// fakePgBin writes a recording stand-in for a libpq client binary and returns
// its directory. The stand-in writes its argv (NUL-separated) to $RECORD and
// its PG* environment to $RECORD_ENV, then exits 0 without touching the dump.
func fakePgBin(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do printf '%s\\0' \"$a\" >> \"$RECORD\"; done\n" +
		"env | grep '^PG' > \"$RECORD_ENV\"\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The recording pg_dump tests use an empty synthetic archive. Keep the
// offline list invocation separate so it cannot overwrite their recorder.
func stubBackupList(t *testing.T, dir string) {
	t.Helper()
	script := "#!/bin/sh\n[ \"$#\" = 2 ] && [ \"$1\" = --list ] && [ -f \"$2\" ]\n"
	if err := os.WriteFile(filepath.Join(dir, "pg_restore"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestBackupNeverPassesCredentialsOnArgv(t *testing.T) {
	bin := fakePgBin(t, "pg_dump")
	stubBackupList(t, bin)
	t.Setenv("ARCLET_TEST_PSQL", filepath.Join(bin, "psql"))
	t.Setenv("ARCLET_DSN", backupTestDSN)
	// A stale base value must be replaced, never duplicated into the child.
	t.Setenv("PGPASSWORD", "base-value-must-lose")
	t.Setenv("RECORD", filepath.Join(t.TempDir(), "argv"))
	t.Setenv("RECORD_ENV", filepath.Join(t.TempDir(), "child-env"))
	out := filepath.Join(t.TempDir(), "backups")
	var printed bytes.Buffer
	if err := runBackup(context.Background(), []string{"--out", out}, &printed); err != nil {
		t.Fatal(err)
	}
	argvRaw, err := os.ReadFile(os.Getenv("RECORD"))
	if err != nil {
		t.Fatal(err)
	}
	envRaw, err := os.ReadFile(os.Getenv("RECORD_ENV"))
	if err != nil {
		t.Fatal(err)
	}
	// argv must carry no connection material. The PG* environment is the
	// sanctioned channel: it must hold the password exactly once and never
	// the DSN itself.
	if strings.Contains(string(argvRaw), "sup3rs3cret") ||
		strings.Contains(string(argvRaw), "postgres://") || strings.Contains(string(argvRaw), backupTestDSN) {
		t.Fatal("credentials reached the pg_dump command line")
	}
	if strings.Contains(string(envRaw), "postgres://") || strings.Contains(string(envRaw), backupTestDSN) {
		t.Fatal("the DSN itself must not reach the child environment")
	}
	argv := strings.Split(string(argvRaw), "\x00")
	argv = argv[:len(argv)-1] // trailing separator
	if len(argv) != 4 || argv[0] != "-Fc" || argv[1] != "-f" || filepath.Dir(filepath.Dir(argv[2])) != out || argv[3] != "--no-password" {
		t.Fatal("unexpected pg_dump argv")
	}
	childEnv := string(envRaw)
	if got := strings.Count(childEnv, "PGPASSWORD="); got != 1 || !strings.Contains(childEnv, "PGPASSWORD=sup3rs3cret") {
		t.Fatal("child environment must carry exactly one PGPASSWORD from the DSN")
	}
	for _, want := range []string{"PGHOST=/private/tmp/drill-sock", "PGPORT=54321", "PGSSLMODE=disable", "PGUSER=arclet", "PGDATABASE=arclet"} {
		if !strings.Contains(childEnv, want) {
			t.Fatalf("child environment missing %q", want)
		}
	}
	dumps, err := filepath.Glob(filepath.Join(out, "arclet-*", "arclet-*.dump"))
	if err != nil || len(dumps) != 1 {
		t.Fatalf("expected exactly one dump in %s: %v %v", out, dumps, err)
	}
	dump := dumps[0]
	if info, err := os.Stat(dump); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("dump mode = %v, %v", info.Mode(), err)
	}
	if info, err := os.Stat(out); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("backup directory mode = %v, %v", info.Mode(), err)
	}
	if _, err := os.Stat(filepath.Join(out, "secret.key")); !os.IsNotExist(err) {
		t.Fatalf("the key must not be copied by default: %v", err)
	}
	raw, err := os.ReadFile(strings.TrimSuffix(dump, ".dump") + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		File   string `json:"file"`
		Sha256 string `json:"sha256"`
		Bytes  int64  `json:"bytes"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(nil) // the stand-in leaves the dump empty
	if manifest.File != filepath.Base(dump) || manifest.Bytes != 0 ||
		manifest.Sha256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("manifest does not describe the dump: %+v", manifest)
	}
}

func TestBackupConnectionPolicy(t *testing.T) {
	const sentinel = "synthetic-child-stderr-marker"
	const remote = "postgres://arclet@db.example.invalid/arclet"
	for _, tc := range []struct {
		name, dsn, want string
		spawn           bool
	}{
		{"unix", backupTestDSN, "", true},
		{"remote-verified", remote + "?sslmode=verify-full&sslrootcert=/fixture/ca.pem", "", true},
		{"remote-omitted-mode", remote, engine.ErrInsecureTransport.Error(), false},
		{"remote-require", remote + "?sslmode=require", engine.ErrInsecureTransport.Error(), false},
		{"remote-disable", remote + "?sslmode=disable", engine.ErrInsecureTransport.Error(), false},
		{"missing-ca", remote + "?sslmode=verify-full", "ARCLET_DSN TCP requires an absolute sslrootcert path", false},
		{"duplicate", backupTestDSN + "&ssl%6dode=disable", "ARCLET_DSN must not repeat query fields", false},
		{"malformed", backupTestDSN + "&port=%ZZ", "ARCLET_DSN has a malformed query", false},
		{"empty-query-value", backupTestDSN + "&sslrootcert=", "ARCLET_DSN has a malformed query", false},
		{"bare-query-field", backupTestDSN + "&sslrootcert", "ARCLET_DSN has a malformed query", false},
		{"unknown-field", backupTestDSN + "&ssl=true", "ARCLET_DSN has an unsupported query field", false},
		{"dbname", backupTestDSN + "&dbname=other", "ARCLET_DSN database must be specified only in the URL path", false},
		{"database", backupTestDSN + "&data%62ase=other", "ARCLET_DSN database must be specified only in the URL path", false},
		{"multiple-hosts", "postgres://arclet@one.invalid,two.invalid/arclet?sslmode=verify-full", "ARCLET_DSN must name exactly one valid host", false},
		{"conflicting-target", remote + "?host=/fixture/socket&sslmode=disable", "ARCLET_DSN must name exactly one valid host", false},
		{"conflicting-port", remote + "?port=54329&sslmode=verify-full", "ARCLET_DSN must specify at most one valid port", false},
		{"multiple-ports", strings.Replace(backupTestDSN, "54321", "54321,54322", 1), "ARCLET_DSN must specify at most one valid port", false},
		{"database-path", strings.Replace(backupTestDSN, "/arclet?", "/one/two?", 1), "ARCLET_DSN database must be specified only in the URL path", false},
		{"failed-child", backupTestDSN, "pg_dump failed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			bin := filepath.Join(tmp, "pg_dump")
			script := `#!/bin/sh
printf 'spawned\n' > "$I1_MARKER"
if [ "${PGHOSTADDR+x}${PGSERVICE+x}${PGSERVICEFILE+x}${PGSYSCONFDIR+x}${PGOPTIONS+x}${PGFUTURE+x}${ARCLET_DSN+x}" != "" ]; then
  printf 'inherited\n' >> "$I1_MARKER"
fi
if [ "$PGHOST" != "$I1_HOST" ] || [ "$PGPORT" != "$I1_PORT" ] || [ "$PGUSER" != arclet ] ||
   [ "$PGDATABASE" != arclet ] || [ "$PGSSLMODE" != "$I1_MODE" ] || [ "$PGSSLROOTCERT" != "$I1_CA" ] ||
   [ "$PGGSSENCMODE" != disable ] || [ "$PGPASSFILE" != /dev/null ]; then
  printf 'selection\n' >> "$I1_MARKER"
fi
if [ "$I1_FAIL" = yes ]; then
  printf '%s\n' "$I1_STDERR" "$PGPASSWORD" >&2
  exit 9
fi
`
			if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			stubBackupList(t, tmp)
			marker := filepath.Join(tmp, "marker")
			t.Setenv("ARCLET_TEST_PSQL", filepath.Join(tmp, "psql"))
			t.Setenv("ARCLET_DSN", tc.dsn)
			t.Setenv("I1_MARKER", marker)
			t.Setenv("I1_STDERR", sentinel)
			t.Setenv("I1_HOST", "/private/tmp/drill-sock")
			t.Setenv("I1_PORT", "54321")
			t.Setenv("I1_MODE", "disable")
			t.Setenv("I1_CA", "")
			t.Setenv("I1_FAIL", "no")
			if tc.name == "remote-verified" {
				t.Setenv("I1_HOST", "db.example.invalid")
				t.Setenv("I1_PORT", "5432")
				t.Setenv("I1_MODE", "verify-full")
				t.Setenv("I1_CA", "/fixture/ca.pem")
			}
			if tc.name == "failed-child" {
				t.Setenv("I1_FAIL", "yes")
			}
			for _, key := range []string{"PGHOSTADDR", "PGSERVICE", "PGSERVICEFILE", "PGSYSCONFDIR", "PGOPTIONS", "PGFUTURE", "PGGSSENCMODE", "PGPASSFILE"} {
				t.Setenv(key, "inherited-fixture")
			}
			var out bytes.Buffer
			err, stderr := captureBackupStderr(t, func() error {
				return run(context.Background(), []string{"backup", "--out", filepath.Join(tmp, "backup")}, nil, &out)
			})
			checkBackupError(t, err, tc.want)
			if strings.Contains(stderr, sentinel) || stderr != "" || strings.Contains(out.String(), sentinel) {
				t.Error("raw pg_dump stderr escaped")
			}
			got, readErr := os.ReadFile(marker)
			if !tc.spawn {
				if !os.IsNotExist(readErr) {
					t.Error("refused DSN reached pg_dump")
				}
				return
			}
			if readErr != nil || !strings.HasPrefix(string(got), "spawned\n") {
				t.Fatal("accepted DSN did not reach pg_dump")
			}
			if strings.Contains(string(got), "inherited") {
				t.Error("child inherited an ambient connection setting or the DSN")
			}
			if strings.Contains(string(got), "selection") {
				t.Error("pg_dump did not receive exactly the intended connection selection")
			}
			if tc.want == "" && !strings.HasPrefix(out.String(), "backup: ") {
				t.Error("successful fake backup did not print completion")
			}
		})
	}
}

func captureBackupStderr(t *testing.T, call func() error) (error, string) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	original := os.Stderr
	defer func() { os.Stderr = original }()
	os.Stderr = f
	callErr := call()
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal("could not read captured stderr")
	}
	return callErr, string(b)
}

func checkBackupError(t *testing.T, err error, want string) {
	t.Helper()
	if (want == "" && err != nil) || (want != "" && (err == nil || err.Error() != want)) {
		t.Errorf("unexpected error; wanted fixed diagnostic %q (actual suppressed)", want)
	}
}

func TestBackupRefusals(t *testing.T) {
	var buf bytes.Buffer
	t.Setenv("ARCLET_DSN", backupTestDSN)
	loose := filepath.Join(t.TempDir(), "loose")
	if err := os.Mkdir(loose, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runBackup(context.Background(), []string{"--out", loose}, &buf); err == nil || !strings.Contains(err.Error(), "0700") {
		t.Fatalf("loose backup directory accepted: %v", err)
	}
	if entries, err := os.ReadDir(loose); err != nil || len(entries) != 0 {
		t.Fatalf("refused backup wrote into the loose directory: %v %v", entries, err)
	}
	private := t.TempDir()
	t.Setenv("ARCLET_DSN", "")
	if err := runBackup(context.Background(), []string{"--out", private}, &buf); err == nil || !strings.Contains(err.Error(), "ARCLET_DSN") {
		t.Fatalf("backup without a DSN accepted: %v", err)
	}
	t.Setenv("ARCLET_DSN", "host=localhost dbname=arclet")
	if err := runBackup(context.Background(), []string{"--out", private}, &buf); err == nil || !strings.Contains(err.Error(), "URL") {
		t.Fatalf("keyword-form DSN accepted: %v", err)
	}
	t.Setenv("ARCLET_DSN", backupTestDSN)
	if err := runBackup(context.Background(), []string{"--out", private, "--nope"}, &buf); err == nil {
		t.Fatal("unknown flag accepted")
	}
	if err := runBackup(context.Background(), nil, &buf); err == nil {
		t.Fatal("backup without --out accepted")
	}
}

func TestRestoreDrillRefusesDamagedBackups(t *testing.T) {
	dir := t.TempDir()
	dump := filepath.Join(dir, "arclet-20261121T000000Z.dump")
	if err := os.WriteFile(dump, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := strings.TrimSuffix(dump, ".dump") + ".json"
	good := sha256.Sum256([]byte("payload"))
	writeManifest := func(sha string) {
		t.Helper()
		body := `{"file":"arclet-20261121T000000Z.dump","sha256":"` + sha + `"}`
		if err := os.WriteFile(manifest, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	writeManifest(strings.Repeat("a", 64))
	if err := runRestoreDrill(context.Background(), []string{"--from", dump}, &buf); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("tampered dump accepted: %v", err)
	}
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	if err := runRestoreDrill(context.Background(), []string{"--from", dump}, &buf); err == nil || !strings.Contains(err.Error(), "manifest") {
		t.Fatalf("dump without a manifest accepted: %v", err)
	}
	writeManifest(hex.EncodeToString(good[:]))
	t.Setenv("ARCLET_DSN", "")
	if err := runRestoreDrill(context.Background(), []string{"--from", dump}, &buf); err == nil || !strings.Contains(err.Error(), "ARCLET_DSN") {
		t.Fatalf("drill without a DSN accepted: %v", err)
	}
	if err := runRestoreDrill(context.Background(), []string{"--from", filepath.Join(dir, "nope.dump")}, &buf); err == nil {
		t.Fatal("missing dump accepted")
	}
	if err := runRestoreDrill(context.Background(), nil, &buf); err == nil {
		t.Fatal("drill without --from accepted")
	}
	for _, tc := range []struct {
		name, path, want string
	}{
		{"dump-fifo", dump, "cannot open the backup dump"},
		{"manifest-fifo", manifest, "cannot open the backup manifest"},
		{"dump-symlink", dump, "cannot open the backup dump"},
		{"manifest-symlink", manifest, "cannot open the backup manifest"},
		{"oversize-manifest", manifest, "backup manifest exceeds 64 KiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := tc.path + ".original"
			if err := os.Rename(tc.path, original); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := os.Rename(original, tc.path); err != nil {
					t.Fatal(err)
				}
			}()
			var err error
			switch {
			case strings.HasSuffix(tc.name, "-fifo"):
				err = syscall.Mkfifo(tc.path, 0o600)
			case strings.HasSuffix(tc.name, "-symlink"):
				err = os.Symlink(original, tc.path)
			default:
				err = os.WriteFile(tc.path, bytes.Repeat([]byte{' '}, (64<<10)+1), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			err = runRestoreDrill(context.Background(), []string{"--from", dump}, &buf)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want refusal %q, got %v", tc.want, err)
			}
		})
	}
}

type connectionTestAdmin struct {
	statements []string
}

func (*connectionTestAdmin) Close() {}

func (a *connectionTestAdmin) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	a.statements = append(a.statements, sql)
	return pgconn.CommandTag{}, nil
}

func TestRestoreDrillConnectionPolicy(t *testing.T) {
	dir := t.TempDir()
	dump := filepath.Join(dir, "arclet.dump")
	sum := sha256.Sum256(nil)
	if err := os.WriteFile(dump, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "arclet.json"), []byte(`{"sha256":"`+hex.EncodeToString(sum[:])+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// A synthetic CA allows inspecting pgx's effective configuration without dialing.
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, key.Public(), key)
	if err != nil {
		t.Fatal("could not create synthetic CA")
	}
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	defaults := filepath.Join(dir, ".postgresql")
	if err := os.Mkdir(defaults, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"postgresql.crt", "postgresql.key"} {
		if err := os.WriteFile(filepath.Join(defaults, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bin := fakePgBin(t, "pg_restore")
	t.Setenv("ARCLET_TEST_PSQL", filepath.Join(bin, "psql"))
	marker := filepath.Join(dir, "argv")
	t.Setenv("RECORD", marker)
	t.Setenv("RECORD_ENV", filepath.Join(dir, "child-env"))
	const host = "db.example.invalid"
	const remote = "postgres://arclet@" + host + ":54329/live"
	for _, tc := range []struct {
		name, mode, extra, inherited, refusal string
	}{
		{"verify-full", "verify-full", "", "", ""},
		{"verify-ca", "verify-ca", "", "", ""},
		{"insecure", "disable", "", "", engine.ErrInsecureTransport.Error()},
		{"dbname", "verify-full", "&dbname=live", "", "ARCLET_DSN database must be specified only in the URL path"},
		{"database", "verify-full", "&database=live", "", "ARCLET_DSN database must be specified only in the URL path"},
		{"inherited-service", "verify-full", "", "fixture", "restore drill: unset inherited PG environment settings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			t.Setenv("ARCLET_DSN", remote+"?sslmode="+tc.mode+"&sslrootcert="+ca+tc.extra)
			t.Setenv("PGSERVICE", tc.inherited)
			admin := &connectionTestAdmin{}
			var targets []string
			check := func(dsn string) {
				if tc.refusal != "" {
					t.Fatal("refused DSN reached the PostgreSQL connect boundary")
				}
				cfg, err := pgconn.ParseConfig(dsn)
				if err != nil {
					t.Fatal("pgx rejected the intended connection (detail suppressed)")
				}
				targets = append(targets, cfg.Database)
				tls := cfg.TLSConfig
				if cfg.Host != host || cfg.Port != 54329 || cfg.User != "arclet" || len(cfg.Fallbacks) != 0 ||
					tls == nil || tls.RootCAs == nil || tls.ServerName != host || tls.InsecureSkipVerify != (tc.mode == "verify-ca") ||
					(tc.mode == "verify-ca" && tls.VerifyPeerCertificate == nil) {
					t.Fatal("pgx did not select the explicit host, port, user and verified TLS")
				}
				if len(tls.Certificates) != 0 || tls.GetClientCertificate != nil {
					t.Fatal("pgx selected a default client certificate")
				}
				// Without the overrides, the same parser must reach the empty default key.
				base, query, _ := strings.Cut(dsn, "?")
				params := slices.DeleteFunc(strings.Split(query, "&"), func(param string) bool {
					return strings.HasPrefix(param, "sslcert=") || strings.HasPrefix(param, "sslkey=")
				})
				if _, err := pgconn.ParseConfig(base + "?" + strings.Join(params, "&")); err == nil ||
					!strings.Contains(err.Error(), "failed to decode sslkey") {
					t.Fatal("pgx did not reach the default client key without the overrides")
				}
			}
			var out bytes.Buffer
			err := restoreDrill(context.Background(), []string{"--from", dump}, &out,
				func(_ context.Context, dsn string, _ engine.Limits) (drillAdmin, error) {
					check(dsn)
					return admin, nil
				},
				func(_ context.Context, dsn string, _ engine.Limits) (*pgxpool.Pool, error) {
					check(dsn)
					return nil, errors.New("synthetic connection stop")
				})
			if tc.refusal != "" {
				checkBackupError(t, err, tc.refusal)
				if _, err := os.Stat(marker); !os.IsNotExist(err) {
					t.Error("refused DSN reached pg_restore")
				}
				return
			}
			checkBackupError(t, err, "cannot connect to the restored scratch database")
			if len(targets) != 2 || len(admin.statements) != 2 {
				t.Fatal("drill did not reach both connection boundaries and cleanup")
			}
			scratch := strings.TrimPrefix(admin.statements[0], "CREATE DATABASE ")
			if !strings.HasPrefix(scratch, scratchPrefix) || !slices.Equal(targets, []string{"postgres", scratch}) ||
				!slices.Equal(admin.statements, []string{"CREATE DATABASE " + scratch, "DROP DATABASE " + scratch + " WITH (FORCE)"}) {
				t.Error("admin, scratch verification or scratch cleanup selected the wrong database")
			}
			argv, err := os.ReadFile(marker)
			if err != nil || !strings.Contains(string(argv), "-d\x00"+scratch+"\x00") {
				t.Error("pg_restore argv did not select the scratch database")
			}
			env, err := os.ReadFile(os.Getenv("RECORD_ENV"))
			if err != nil {
				t.Fatal("could not read synthetic pg_restore settings")
			}
			lines := strings.Split(string(env), "\n")
			for _, want := range []string{"PGDATABASE=" + scratch, "PGHOST=" + host, "PGPORT=54329", "PGUSER=arclet", "PGSSLMODE=" + tc.mode, "PGSSLROOTCERT=" + ca} {
				if !slices.Contains(lines, want) {
					t.Error("pg_restore did not match the pgx connection selection")
				}
			}
		})
	}
}

func TestRestoreDrillReportsConfirmedCleanup(t *testing.T) {
	const scratch = "arclet_drill_0123abcd"
	const complete = "restore drill: scratch database dropped; the live database was not modified\n"
	const cleanup = "restore drill: cleanup not confirmed for scratch database " + scratch
	operationErr := errors.New("operation failed")
	dropErr := errors.New("synthetic driver detail")
	for _, tc := range []struct {
		name             string
		operation, drop  error
		wantErr, wantOut string
	}{
		{"both succeed", nil, nil, "", complete},
		{"operation fails", operationErr, nil, "operation failed", ""},
		{"drop fails", nil, dropErr, cleanup, ""},
		{"both fail", operationErr, dropErr, "operation failed\n" + cleanup, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			drops := 0
			err := withRestoreDrillScratch(ctx, &out, scratch, func(dropCtx context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
				drops++
				if sql != "DROP DATABASE "+scratch+" WITH (FORCE)" {
					t.Errorf("unexpected cleanup SQL: %q", sql)
				}
				if deadline, ok := dropCtx.Deadline(); ctx.Err() != context.Canceled || dropCtx.Err() != nil || !ok || time.Until(deadline) > 10*time.Second {
					t.Error("cleanup did not receive a fresh bounded context after the operation was canceled")
				}
				if out.Len() != 0 {
					t.Errorf("completion printed before DROP returned: %q", out.String())
				}
				return pgconn.CommandTag{}, tc.drop
			}, func() error {
				cancel()
				return tc.operation
			})
			if drops != 1 {
				t.Errorf("cleanup attempts = %d, want 1", drops)
			}
			var gotErr string
			if err != nil {
				gotErr = err.Error()
			}
			if gotErr != tc.wantErr || (tc.operation != nil && !errors.Is(err, tc.operation)) || errors.Is(err, dropErr) {
				t.Errorf("got error %q, want %q with primary failure preserved and no driver detail", gotErr, tc.wantErr)
			}
			if out.String() != tc.wantOut {
				t.Errorf("got output %q, want %q", out.String(), tc.wantOut)
			}
		})
	}
}

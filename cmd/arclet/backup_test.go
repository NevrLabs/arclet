package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

func runBackupOK(t *testing.T, args ...string) (string, string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "backups")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := runBackup(context.Background(), append([]string{"--out", out}, args...), &buf); err != nil {
		t.Fatalf("backup %v: %v", args, err)
	}
	return out, buf.String()
}

func installKey(t *testing.T) string {
	t.Helper()
	// An explicit 0700 directory: a raw testing temp dir does not satisfy
	// the private-home check on every platform.
	home := filepath.Join(t.TempDir(), "install")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "keys", "secret.key"), key, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARCLET_HOME", home)
	return home
}

func TestBackupNeverPassesCredentialsOnArgv(t *testing.T) {
	t.Setenv("ARCLET_TEST_PSQL", filepath.Join(fakePgBin(t, "pg_dump"), "psql"))
	t.Setenv("ARCLET_DSN", backupTestDSN)
	// A stale base value must be replaced, never duplicated into the child.
	t.Setenv("PGPASSWORD", "base-value-must-lose")
	t.Setenv("RECORD", filepath.Join(t.TempDir(), "argv"))
	t.Setenv("RECORD_ENV", filepath.Join(t.TempDir(), "child-env"))
	out, _ := runBackupOK(t)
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
		t.Fatalf("credentials reached the pg_dump command line: %q", argvRaw)
	}
	if strings.Contains(string(envRaw), "postgres://") || strings.Contains(string(envRaw), backupTestDSN) {
		t.Fatalf("the DSN itself must not reach the child environment: %q", envRaw)
	}
	argv := strings.Split(string(argvRaw), "\x00")
	argv = argv[:len(argv)-1] // trailing separator
	if len(argv) != 3 || argv[0] != "-Fc" || argv[1] != "-f" || filepath.Dir(argv[2]) != out {
		t.Fatalf("unexpected pg_dump argv: %q", argv)
	}
	childEnv := string(envRaw)
	if got := strings.Count(childEnv, "PGPASSWORD="); got != 1 || !strings.Contains(childEnv, "PGPASSWORD=sup3rs3cret") {
		t.Fatalf("child environment must carry exactly one PGPASSWORD from the DSN: %q", childEnv)
	}
	for _, want := range []string{"PGHOST=/private/tmp/drill-sock", "PGPORT=54321", "PGSSLMODE=disable", "PGUSER=arclet", "PGDATABASE=arclet"} {
		if !strings.Contains(childEnv, want) {
			t.Fatalf("child environment missing %q: %q", want, childEnv)
		}
	}
	dumps, err := filepath.Glob(filepath.Join(out, "arclet-*.dump"))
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

func TestBackupIncludeKey(t *testing.T) {
	t.Setenv("ARCLET_TEST_PSQL", filepath.Join(fakePgBin(t, "pg_dump"), "psql"))
	t.Setenv("ARCLET_DSN", backupTestDSN)
	t.Setenv("RECORD", filepath.Join(t.TempDir(), "argv"))
	t.Setenv("RECORD_ENV", filepath.Join(t.TempDir(), "child-env"))
	home := installKey(t)
	out, printed := runBackupOK(t, "--include-key")
	copied, err := os.ReadFile(filepath.Join(out, "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filepath.Join(home, "keys", "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(copied, original) {
		t.Fatal("copied key differs from the install key")
	}
	if info, err := os.Stat(filepath.Join(out, "secret.key")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key copy mode = %v, %v", info.Mode(), err)
	}
	if !strings.Contains(printed, "WARNING") {
		t.Fatalf("key copy did not print a warning: %q", printed)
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
}

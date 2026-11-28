package main

// C4 lane tests: `arclet doctor` checks and the gateway /status counters.
// Every check is exercised against temp dirs and a scratch ARCLET_TEST_DSN
// database; the leak tests assert doctor/status output never carries the DSN,
// the provider token or the install key bytes.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var doctorDBSeq atomic.Int64

// doctorTestDB creates a scratch database; with schema it also applies the
// engine schema, mirroring arclet init.
func doctorTestDB(t *testing.T, schema bool) string {
	t.Helper()
	admin := os.Getenv("ARCLET_TEST_DSN")
	if admin == "" {
		t.Skip("ARCLET_TEST_DSN not set")
	}
	ctx := context.Background()
	name := fmt.Sprintf("doctor_%d_%d", os.Getpid(), doctorDBSeq.Add(1))
	c, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(ctx, admin)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close(ctx)
		if _, err := c.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Fatal(err)
		}
	})
	dsn, err := engine.WithDatabase(admin, name)
	if err != nil {
		t.Fatal(err)
	}
	if schema {
		pool, err := engine.Connect(ctx, dsn, engine.DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		if _, err := engine.Migrate(ctx, pool, false, nil); err != nil {
			t.Fatal(err)
		}
	}
	return dsn
}

func findCheck(t *testing.T, cs []check, name string) check {
	t.Helper()
	for _, c := range cs {
		if c.name == name {
			return c
		}
	}
	t.Fatalf("no %q line in the doctor checks", name)
	return check{}
}

func mustExec(t *testing.T, pool *pgxpool.Pool, sql string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

func pinDoctorEnv(t *testing.T, home string) {
	t.Helper()
	t.Setenv("ARCLET_HOME", home)
	t.Setenv("ARCLET_DSN", "")
	t.Setenv("ARCLET_ENDPOINT", "")
	t.Setenv("ARCLET_MODEL", "")
	t.Setenv("ARCLET_PROVIDER_SECRET", "")
	t.Setenv("ARCLET_ALLOW_PLAINTEXT_SECRET", "")
}

// doctorHome creates a short, mode-0700 install home. t.TempDir paths are
// long enough to exceed the 104-byte macOS sun_path limit once "gateway.sock"
// is appended, and its per-test subdirectory is created 0777&~umask, not 0700.
func doctorHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("", "d")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	return home
}

func TestDoctorHome(t *testing.T) {
	ctx := context.Background()
	t.Setenv("ARCLET_DSN", "")
	missing := filepath.Join(t.TempDir(), "absent")
	t.Setenv("ARCLET_HOME", missing)
	cs := doctorChecks(ctx)
	if c := findCheck(t, cs, "ARCLET_HOME"); c.err == nil || !strings.Contains(c.err.Error(), "arclet init") {
		t.Fatalf("missing home = %v, want an init hint", c.err)
	}
	if c := findCheck(t, cs, "secret key"); !errors.Is(c.err, errSkipped) {
		t.Fatalf("key with a missing home = %v, want skipped", c.err)
	}
	if c := findCheck(t, cs, "gateway"); !errors.Is(c.err, errSkipped) {
		t.Fatalf("gateway with a missing home = %v, want skipped", c.err)
	}
	loose := filepath.Join(t.TempDir(), "loose")
	if err := os.Mkdir(loose, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARCLET_HOME", loose)
	if c := findCheck(t, doctorChecks(ctx), "ARCLET_HOME"); c.err == nil || !strings.Contains(c.err.Error(), "0700") {
		t.Fatalf("loose home = %v, want a 0700 fix", c.err)
	}
	private := doctorHome(t)
	t.Setenv("ARCLET_HOME", private)
	if c := findCheck(t, doctorChecks(ctx), "ARCLET_HOME"); c.err != nil {
		t.Fatalf("private home = %v, want OK", c.err)
	}
}

func TestDoctorKey(t *testing.T) {
	pinDoctorEnv(t, doctorHome(t))
	ctx := context.Background()
	if c := findCheck(t, doctorChecks(ctx), "secret key"); c.err == nil || !strings.Contains(c.err.Error(), "missing") {
		t.Fatalf("absent key = %v, want missing", c.err)
	}
	dir := filepath.Join(doctorHome(t), "keys")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.key"), make([]byte, 32), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARCLET_HOME", filepath.Dir(dir))
	if c := findCheck(t, doctorChecks(ctx), "secret key"); c.err == nil {
		t.Fatal("world-readable key accepted")
	}
	if err := os.Chmod(filepath.Join(dir, "secret.key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := findCheck(t, doctorChecks(ctx), "secret key"); c.err != nil {
		t.Fatalf("mode-0600 key = %v, want OK", c.err)
	}
	home := doctorHome(t)
	t.Setenv("ARCLET_HOME", home)
	if err := secrets.InitKey(home); err != nil {
		t.Fatal(err)
	}
	if c := findCheck(t, doctorChecks(ctx), "secret key"); c.err != nil {
		t.Fatalf("initialized key = %v, want OK", c.err)
	}
}

func TestDoctorDSN(t *testing.T) {
	home := doctorHome(t)
	pinDoctorEnv(t, home)
	ctx := context.Background()
	if c := findCheck(t, doctorChecks(ctx), "ARCLET_DSN"); c.err == nil || !strings.Contains(c.err.Error(), "set ARCLET_DSN") {
		t.Fatalf("unset DSN = %v, want a set-it hint", c.err)
	}
	t.Setenv("ARCLET_DSN", "not a postgres dsn")
	if c := findCheck(t, doctorChecks(ctx), "ARCLET_DSN"); c.err == nil || !strings.Contains(c.err.Error(), "cannot parse") {
		t.Fatalf("garbage DSN = %v, want a parse refusal", c.err)
	}
	for _, tc := range []struct{ dsn, kind string }{
		{"postgres://arclet@/db?host=" + home, "unix socket"},
		{"postgres://arclet@127.0.0.1:5432/db", "loopback TCP"},
		{"postgres://arclet@db.example.com:5432/db?sslmode=verify-full", "remote TCP, sslmode=verify-full"},
		{"postgres://arclet@db.example.com:5432/db?sslmode=verify-ca", "remote TCP, sslmode=verify-ca"},
		{"postgres://arclet@db.example.com:5432/db?sslmode=disable", "remote TCP, no TLS"},
	} {
		// Test transport labels without dialing the remote fixtures.
		cfg, err := pgxpool.ParseConfig(tc.dsn)
		if err != nil {
			t.Fatalf("cannot parse fixture for DSN label %q", tc.kind)
		}
		if got := dsnKind(&cfg.ConnConfig.Config); got != tc.kind {
			t.Fatalf("unexpected DSN label; want %q without endpoint details", tc.kind)
		}
	}
}

func TestDoctorDSNReportsRejectedFallbackSeparately(t *testing.T) {
	pinDoctorEnv(t, doctorHome(t))
	t.Setenv("ARCLET_RUN_TESTS", "")
	t.Setenv("ARCLET_DSN", "host=127.0.0.1,db.example.test dbname=arclet user=arclet sslmode=disable")
	cs := doctorChecks(t.Context())
	if c := findCheck(t, cs, "ARCLET_DSN"); c.err != nil || c.info != "loopback TCP" {
		t.Fatal("doctor must report the parsed primary separately from a rejected fallback")
	}
	if c := findCheck(t, cs, "database"); !errors.Is(c.err, engine.ErrInsecureTransport) {
		t.Fatal("database check did not report the fallback transport refusal")
	}
	for _, name := range []string{"server encoding", "schema"} {
		if c := findCheck(t, cs, name); !errors.Is(c.err, errSkipped) {
			t.Fatalf("%s check was not skipped after the transport refusal", name)
		}
	}
}

func TestDoctorDatabase(t *testing.T) {
	pinDoctorEnv(t, doctorHome(t))
	ctx := context.Background()
	t.Setenv("ARCLET_DSN", doctorTestDB(t, false))
	cs := doctorChecks(ctx)
	if c := findCheck(t, cs, "database"); c.err != nil {
		t.Fatalf("reachable database = %v, want OK", c.err)
	}
	if c := findCheck(t, cs, "server encoding"); c.err != nil || !strings.Contains(c.info, "UTF8") {
		t.Fatalf("encoding = (%q, %v), want UTF8", c.info, c.err)
	}
	if c := findCheck(t, cs, "schema"); c.err == nil || !strings.Contains(c.err.Error(), "arclet migrate --plan") {
		t.Fatalf("uninitialized schema = %v, want a migrate hint", c.err)
	}
	t.Setenv("ARCLET_DSN", "postgres://arclet@127.0.0.1:1/none?sslmode=disable")
	cs = doctorChecks(ctx)
	if c := findCheck(t, cs, "database"); c.err == nil {
		t.Fatal("unreachable database accepted")
	}
	for _, name := range []string{"server encoding", "schema"} {
		if c := findCheck(t, cs, name); !errors.Is(c.err, errSkipped) {
			t.Fatalf("%s after a failed connection = %v, want skipped", name, c.err)
		}
	}
	t.Setenv("ARCLET_DSN", doctorTestDB(t, true))
	for _, name := range []string{"database", "server encoding", "schema"} {
		if c := findCheck(t, doctorChecks(ctx), name); c.err != nil {
			t.Fatalf("%s = %v, want OK", name, c.err)
		}
	}
}

func TestDoctorProvider(t *testing.T) {
	pinDoctorEnv(t, t.TempDir())
	ctx := context.Background()
	t.Setenv("ARCLET_DSN", doctorTestDB(t, true))
	home := doctorHome(t)
	t.Setenv("ARCLET_HOME", home)
	if err := secrets.InitKey(home); err != nil {
		t.Fatal(err)
	}
	if c := findCheck(t, doctorChecks(ctx), "provider"); c.err == nil || !strings.Contains(c.err.Error(), "ARCLET_ENDPOINT") {
		t.Fatalf("unset endpoint = %v, want a set-it hint", c.err)
	}
	t.Setenv("ARCLET_ENDPOINT", "http://127.0.0.1:9/v1/chat")
	t.Setenv("ARCLET_MODEL", "fixture")
	t.Setenv("ARCLET_PROVIDER_SECRET", "provider")
	if c := findCheck(t, doctorChecks(ctx), "provider"); c.err == nil || !strings.Contains(c.err.Error(), "ARCLET_ALLOW_PLAINTEXT_SECRET=1") {
		t.Fatalf("plaintext rule = %v, want the opt-in hint", c.err)
	}
	t.Setenv("ARCLET_ALLOW_PLAINTEXT_SECRET", "1")
	cs := doctorChecks(ctx)
	if c := findCheck(t, cs, "provider"); c.err != nil {
		t.Fatalf("opted-in loopback endpoint = %v, want OK", c.err)
	}
	if c := findCheck(t, cs, "provider secret"); c.err == nil {
		t.Fatal("missing stored secret accepted")
	}
	pool, err := engine.Connect(ctx, os.Getenv("ARCLET_DSN"), engine.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	key, err := secrets.ReadKey(home)
	if err != nil {
		t.Fatal(err)
	}
	const token = "doctor-fixture-token-8f14e45fceea167a5a36dedd4bea2543"
	origin, err := secrets.ParseProviderOrigin("http://127.0.0.1:9", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := secrets.Set(ctx, pool, key, "provider", origin, []byte(token)); err != nil {
		t.Fatal(err)
	}
	clear(key)
	pool.Close()
	if c := findCheck(t, doctorChecks(ctx), "provider secret"); c.err != nil {
		t.Fatalf("stored secret = %v, want OK", c.err)
	}
}

func fakeGateway(t *testing.T, home string, status func(http.ResponseWriter, *http.Request)) {
	t.Helper()
	ln, err := net.Listen("unix", filepath.Join(home, "gateway.sock"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /sessions", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[]"))
	})
	if status != nil {
		mux.HandleFunc("GET /status", status)
	}
	server := &http.Server{Handler: mux}
	done := make(chan struct{})
	go func() {
		_ = server.Serve(ln)
		close(done)
	}()
	t.Cleanup(func() {
		server.Close()
		<-done
	})
}

func TestDoctorGateway(t *testing.T) {
	home := doctorHome(t)
	t.Setenv("ARCLET_HOME", home)
	pinDoctorEnv(t, home)
	ctx := context.Background()
	if c := findCheck(t, doctorChecks(ctx), "gateway"); c.err == nil || !strings.Contains(c.err.Error(), "arclet serve") {
		t.Fatalf("no gateway = %v, want a start hint", c.err)
	}
	fakeGateway(t, home, nil)
	if c := findCheck(t, doctorChecks(ctx), "gateway"); c.err != nil {
		t.Fatalf("answering gateway = %v, want OK", c.err)
	}
}

// TestDoctorHealthyRun runs every check on a fully working install and asserts
// the output never carries the DSN, the token or the key bytes.
func TestDoctorHealthyRun(t *testing.T) {
	home := doctorHome(t)
	pinDoctorEnv(t, home)
	ctx := context.Background()
	dsn := doctorTestDB(t, true)
	t.Setenv("ARCLET_DSN", dsn)
	if err := secrets.InitKey(home); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARCLET_ENDPOINT", "http://127.0.0.1:9/v1/chat")
	t.Setenv("ARCLET_MODEL", "fixture")
	t.Setenv("ARCLET_PROVIDER_SECRET", "provider")
	t.Setenv("ARCLET_ALLOW_PLAINTEXT_SECRET", "1")
	pool, err := engine.Connect(ctx, dsn, engine.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	key, err := secrets.ReadKey(home)
	if err != nil {
		t.Fatal(err)
	}
	const token = "doctor-fixture-token-8f14e45fceea167a5a36dedd4bea2543"
	origin, err := secrets.ParseProviderOrigin("http://127.0.0.1:9", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := secrets.Set(ctx, pool, key, "provider", origin, []byte(token)); err != nil {
		t.Fatal(err)
	}
	pool.Close()
	fakeGateway(t, home, nil)
	var out bytes.Buffer
	if err := runDoctor(ctx, &out); err != nil {
		t.Fatalf("doctor on a healthy install = %v, output:\n%s", err, out.String())
	}
	report := out.String()
	if got := strings.Count(report, "OK    "); got != 9 {
		t.Fatalf("doctor printed %d OK lines, want 9:\n%s", got, report)
	}
	if strings.Contains(report, "FAIL") {
		t.Fatalf("doctor printed a failure on a healthy install:\n%s", report)
	}
	for _, secret := range []string{dsn, token, keyHex(t, home)} {
		if strings.Contains(report, secret) {
			t.Fatalf("doctor output carries secret material (%q…)", secret[:12])
		}
	}
	// A broken key must fail the run.
	if err := os.Chmod(filepath.Join(home, "keys", "secret.key"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runDoctor(ctx, &out); err == nil {
		t.Fatalf("doctor accepted a world-readable key:\n%s", out.String())
	}
}

func keyHex(t *testing.T, home string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, "keys", "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", b)
}

func TestStatusHandlerCounts(t *testing.T) {
	dsn := doctorTestDB(t, true)
	pool, err := engine.Connect(context.Background(), dsn, engine.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e := &engine.Engine{Pool: pool, Runtime: "runtime-abc", Lim: engine.DefaultLimits}
	mustExec(t, pool, `INSERT INTO arclet_core.session (id) VALUES ('st-a'), ('st-b')`)
	mustExec(t, pool, `INSERT INTO arclet_core.task (session_id, kind, state, input)
		VALUES ('st-a', 'turn', 'ready', '{"prompt":"canary-prompt"}'),
		       ('st-a', 'turn', 'done', '{"prompt":"canary-prompt"}'),
		       ('st-b', 'turn', 'running', '{"prompt":"canary-prompt"}')`)
	mustExec(t, pool, `INSERT INTO arclet_core.attempt (task_id, attempt_no, runtime_id, lease_generation, state)
		SELECT id, 1, 'r', 1, 'running' FROM arclet_core.task WHERE state = 'running'`)
	mustExec(t, pool, `INSERT INTO arclet_core.schedule (session_id, name, prompt, next_run_at)
		VALUES ('st-a', 's1', 'canary-prompt', clock_timestamp() + interval '1 hour'),
		       ('st-a', 's2', 'canary-prompt', clock_timestamp() + interval '2 hours'),
		       ('st-a', 's3', 'canary-prompt', clock_timestamp() + interval '3 hours')`)
	mustExec(t, pool, `UPDATE arclet_core.schedule SET enabled = false WHERE name = 's3'`)

	rec := httptest.NewRecorder()
	start := time.Now().Add(-90 * time.Second)
	writeStatus(rec, httptest.NewRequest("GET", "/status", nil), e, start)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var rep statusReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Sessions != 2 || rep.RunningAttempts != 1 || rep.EnabledSchedules != 2 {
		t.Fatalf("counts = %+v", rep)
	}
	if rep.Tasks["ready"] != 1 || rep.Tasks["done"] != 1 || rep.Tasks["running"] != 1 {
		t.Fatalf("task states = %+v", rep.Tasks)
	}
	if rep.Runtime != "runtime-abc" || rep.UptimeSeconds < 89 {
		t.Fatalf("identity = %+v", rep)
	}
	if rep.OldestReadySecs <= 0 {
		t.Fatalf("oldest ready age = %v, want a positive age", rep.OldestReadySecs)
	}
	if _, err := time.Parse(time.RFC3339, rep.NextSchedule); err != nil {
		t.Fatalf("next schedule %q: %v", rep.NextSchedule, err)
	}
	if strings.Contains(rec.Body.String(), "canary-prompt") || strings.Contains(rec.Body.String(), "st-a") {
		t.Fatalf("status leaked prompt or session text: %s", rec.Body)
	}
}

func TestStatusPrint(t *testing.T) {
	var out bytes.Buffer
	rep := statusReport{
		Runtime:          "abc123",
		UptimeSeconds:    90,
		Sessions:         3,
		Tasks:            map[string]int{"ready": 1, "done": 7},
		OldestReadySecs:  45,
		RunningAttempts:  1,
		EnabledSchedules: 2,
		NextSchedule:     "2026-11-21T10:00:00Z",
	}
	printStatus(&out, rep)
	want := strings.Join([]string{
		"runtime    abc123",
		"uptime     1m30s",
		"sessions   3",
		"tasks      ready 1, done 7",
		"ready age  45s",
		"attempts   1 running",
		"schedules  2 enabled, next 2026-11-21T10:00:00Z",
		"",
	}, "\n")
	if out.String() != want {
		t.Fatalf("status print:\n%s\nwant:\n%s", out.String(), want)
	}
	out.Reset()
	printStatus(&out, statusReport{Runtime: "abc", UptimeSeconds: 5, OldestReadySecs: -1})
	if strings.Contains(out.String(), "ready age  -1") || !strings.Contains(out.String(), "ready age  none") {
		t.Fatalf("idle status print:\n%s", out.String())
	}
}

// TestStatusCommandNeverLeaks runs `arclet status` against a gateway whose
// /status payload also carries fields the report must never print.
func TestStatusCommandNeverLeaks(t *testing.T) {
	home := doctorHome(t)
	t.Setenv("ARCLET_HOME", home)
	payload, err := json.Marshal(statusReport{
		Runtime: "abc123", UptimeSeconds: 5, Sessions: 1,
		Tasks: map[string]int{"done": 1}, OldestReadySecs: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	leaky := strings.Replace(string(payload), "{", `{"canary_token":"tok-abc123def456","canary_prompt":"canary-prompt",`, 1)
	fakeGateway(t, home, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(leaky))
	})
	client, err := gatewayClient()
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	var out bytes.Buffer
	if err := runStatus(context.Background(), client, &out); err != nil {
		t.Fatal(err)
	}
	report := out.String()
	if !strings.Contains(report, "runtime    abc123") || !strings.Contains(report, "sessions   1") {
		t.Fatalf("status print:\n%s", report)
	}
	for _, secret := range []string{"tok-abc123def456", "canary-prompt"} {
		if strings.Contains(report, secret) {
			t.Fatalf("status output carries %q:\n%s", secret, report)
		}
	}
}

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Shared test helpers. ARCLET_TEST_DSN must point at a PostgreSQL 17+ server
// (URL form) whose user may CREATE DATABASE. Every test gets its own database.

var dbSeq atomic.Int64

func newDB(t *testing.T) string {
	t.Helper()
	dsn := newEmptyDB(t)
	pool, err := Connect(t.Context(), dsn, DefaultLimits)
	must(t, err)
	defer pool.Close()
	_, err = Migrate(t.Context(), pool, false, nil)
	must(t, err)
	return dsn
}

func newEmptyDB(t *testing.T) string {
	t.Helper()
	admin := os.Getenv("ARCLET_TEST_DSN")
	if admin == "" {
		t.Skip("ARCLET_TEST_DSN not set")
	}
	ctx := context.Background()
	name := fmt.Sprintf("s1_%d_%d", os.Getpid(), dbSeq.Add(1))
	c, err := pgx.Connect(ctx, admin)
	must(t, err)
	_, err = c.Exec(ctx, "CREATE DATABASE "+name)
	must(t, err)
	c.Close(ctx)
	dsn, err := WithDatabase(admin, name)
	must(t, err)
	t.Cleanup(func() {
		c, err := pgx.Connect(ctx, admin)
		if err == nil {
			c.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
			c.Close(ctx)
		}
	})
	return dsn
}

// check is must for goroutines other than the test's own (t.Error, not t.Fatal).
func check(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Error(err)
	}
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fastLimits() Limits {
	l := DefaultLimits
	l.LeaseTTL = time.Minute
	return l
}

func newEngine(t testing.TB, dsn, runtime string, lim Limits) *Engine {
	t.Helper()
	pool, err := Connect(context.Background(), dsn, lim)
	must(t, err)
	t.Cleanup(pool.Close)
	e := &Engine{Pool: pool, Runtime: runtime, Lim: lim, Handlers: map[string]Handler{}, Tools: map[string]Tool{}, noRenew: true}
	clearKey, err := e.BindRedaction(context.Background(), make([]byte, 32))
	must(t, err)
	t.Cleanup(clearKey)
	return e
}

func expire(t *testing.T, e *Engine, session string) {
	t.Helper()
	_, err := e.Pool.Exec(context.Background(), `UPDATE arclet_core.lease SET expires_at = clock_timestamp() - interval '1 second' WHERE session_id=$1`, session)
	must(t, err)
}

func q[T any](t testing.TB, e *Engine, sql string, args ...any) T {
	t.Helper()
	var v T
	must(t, e.Pool.QueryRow(context.Background(), sql, args...).Scan(&v))
	return v
}

func rawResult(t testing.TB, e *Engine, id int64) string {
	t.Helper()
	return q[string](t, e, `SELECT coalesce(result::text, '') FROM arclet_core.task WHERE id=$1`, id)
}

func taskState(t testing.TB, e *Engine, id int64) string {
	t.Helper()
	return q[string](t, e, `SELECT state FROM arclet_core.task WHERE id=$1`, id)
}

func crashes(t testing.TB, e *Engine, id int64) int {
	t.Helper()
	return q[int](t, e, `SELECT crash_count FROM arclet_core.task WHERE id=$1`, id)
}

// attempts returns "state,state,..." in attempt order.
func attempts(t testing.TB, e *Engine, id int64) string {
	t.Helper()
	return q[string](t, e, `SELECT coalesce(string_agg(state, ',' ORDER BY attempt_no), '') FROM arclet_core.attempt WHERE task_id=$1`, id)
}

func wantEq[T comparable](t testing.TB, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

// wantJSON compares a task result with the exact expected JSON value.
func wantJSON(t testing.TB, e *Engine, id int64, want string) {
	t.Helper()
	ok := q[bool](t, e, `SELECT result = $2::jsonb FROM arclet_core.task WHERE id=$1`, id, want)
	if !ok {
		t.Fatalf("result = %s, want %s", rawResult(t, e, id), want)
	}
}

// pgWaiting reports whether some backend is waiting on a lock while running sql containing marker.
func pgWaiting(t testing.TB, e *Engine, marker string) bool {
	t.Helper()
	return q[bool](t, e, `SELECT count(*) > 0 FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '%' || $1 || '%' AND pid <> pg_backend_pid()`, marker)
}

func waitFor(t testing.TB, what string, limit time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", limit, what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// blocker holds the session's lease row with the given lock on its own
// connection (no transaction_timeout); release ends the transaction.
func blocker(t *testing.T, e *Engine, session, mode string) func() {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, e.Pool.Config().ConnConfig.Copy())
	must(t, err)
	_, err = c.Exec(ctx, `SET transaction_timeout = 0`)
	must(t, err)
	_, err = c.Exec(ctx, `BEGIN`)
	must(t, err)
	_, err = c.Exec(ctx, `SELECT 1 FROM arclet_core.lease WHERE session_id=$1 FOR `+mode, session)
	must(t, err)
	var once sync.Once
	release := func() { once.Do(func() { c.Close(ctx) }) }
	t.Cleanup(release)
	return release
}

// recorder collects engine trace events.
type event struct {
	at   time.Time
	name string
	n    int
}

type recorder struct {
	mu sync.Mutex
	ev []event
}

func (r *recorder) add(name string, n int) {
	r.mu.Lock()
	r.ev = append(r.ev, event{time.Now(), name, n})
	r.mu.Unlock()
}

func (r *recorder) all(name string) []event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []event
	for _, e := range r.ev {
		if e.name == name {
			out = append(out, e)
		}
	}
	return out
}

func (r *recorder) wait(t testing.TB, name string, after time.Time, limit time.Duration) event {
	t.Helper()
	var got event
	waitFor(t, fmt.Sprintf("event %q", name), limit, func() bool {
		for _, e := range r.all(name) {
			if !e.at.Before(after) {
				got = e
				return true
			}
		}
		return false
	})
	return got
}

// approveHandler: phase 0 sleeps for "approve" (bound to input.bind, optional
// timeout input.until_ms); with input.twice it sleeps again at phase 1; then
// it returns how the last wait ended.
func approveHandler(ctx context.Context, s Step) (Outcome, error) {
	var in struct {
		Twice bool   `json:"twice"`
		Until int64  `json:"until_ms"`
		Bind  string `json:"bind"`
		Empty bool   `json:"bind_empty"` // Bound("")
	}
	json.Unmarshal(s.Input, &in)
	var until time.Time
	if in.Until > 0 {
		until = time.UnixMilli(in.Until)
	}
	if s.Phase == 0 || (s.Phase == 1 && in.Twice) {
		o := Sleep(nil, "approve", until)
		if in.Bind != "" || in.Empty {
			o = o.Bound(in.Bind)
		}
		return o, nil
	}
	return Done(map[string]any{"by": s.WaitResult, "value": s.SignalValue}), nil
}

func errIs(err, target error) bool { return errors.Is(err, target) }

func contains(s, sub string) bool { return strings.Contains(s, sub) }

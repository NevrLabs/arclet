package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ARCLET_TEST_DSN must point at a PostgreSQL 17+ server (URL form) whose user
// may CREATE DATABASE. Every test gets its own database.

var dbSeq atomic.Int64

func newDB(t *testing.T) string {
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
	c, err = pgx.Connect(ctx, dsn)
	must(t, err)
	must(t, c.PgConn().Exec(ctx, Schema).Close())
	c.Close(ctx)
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
	return &Engine{Pool: pool, Runtime: runtime, Lim: lim, Handlers: map[string]Handler{}, Tools: map[string]Tool{}, noRenew: true}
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

func result(t testing.TB, e *Engine, id int64) map[string]any {
	t.Helper()
	var m map[string]any
	must(t, e.Pool.QueryRow(context.Background(), `SELECT result FROM arclet_core.task WHERE id=$1`, id).Scan(&m))
	return m
}

// approve: phase 0 waits for "approve", phase 1 waits for another "approve"
// when input.twice is set, then returns how the last wait ended.
func approveHandler(ctx context.Context, s Step) (Outcome, error) {
	var in struct {
		Twice bool `json:"twice"`
		Until int64 `json:"until_ms"`
	}
	json.Unmarshal(s.Input, &in)
	var until time.Time
	if in.Until > 0 {
		until = time.UnixMilli(in.Until)
	}
	if s.Phase == 0 || (s.Phase == 1 && in.Twice) {
		return Sleep(nil, "approve", until), nil
	}
	return Done(map[string]any{"by": s.WaitResult, "value": s.SignalValue}), nil
}

// ---- admission ----------------------------------------------------------------

func TestAdmission(t *testing.T) {
	e := newEngine(t, newDB(t), "a", fastLimits())
	ctx := context.Background()
	must(t, e.CreateSession(ctx, "s"))
	ids := make([]int64, 20)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := e.Submit(ctx, "s", "req-1", "approve", map[string]int{"x": 1})
			check(t, err)
			ids[i] = id
		}()
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("callers got different tasks: %v", ids)
		}
	}
	if n := q[int64](t, e, `SELECT count(*) FROM arclet_core.task`); n != 1 {
		t.Fatalf("tasks = %d, want 1", n)
	}
	if _, err := e.Submit(ctx, "s", "req-1", "approve", map[string]int{"x": 2}); !errors.Is(err, ErrConflict) {
		t.Fatalf("different payload: err = %v, want conflict", err)
	}
	if _, err := e.Submit(ctx, "s", "", "approve", nil); err == nil {
		t.Fatal("empty request_id accepted")
	}
}

// ---- signals ------------------------------------------------------------------

func TestSignals(t *testing.T) {
	e := newEngine(t, newDB(t), "a", fastLimits())
	e.Handlers["approve"] = approveHandler
	ctx := context.Background()
	must(t, e.CreateSession(ctx, "s"))
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	sig := func(id int64, wait int, v any, want SignalStatus) {
		t.Helper()
		st, err := e.Signal(ctx, id, wait, "approve", v, "test")
		must(t, err)
		if st != want {
			t.Fatalf("signal(task %d, wait %d, %v) = %s, want %s", id, wait, v, st, want)
		}
	}

	t.Run("early", func(t *testing.T) {
		id, _ := e.Submit(ctx, "s", "early", "approve", nil)
		sig(id, 1, "yes", Stored)
		must(t, l.Drive(ctx))
		if r := result(t, e, id); r["by"] != "signal" || r["value"] != "yes" {
			t.Fatalf("result %v", r)
		}
		sig(id, 1, "yes", Duplicate)
		sig(id, 1, "no", Closed)
		sig(id, 5, "late", Closed)
	})
	t.Run("old approval cannot satisfy a new wait", func(t *testing.T) {
		id, _ := e.Submit(ctx, "s", "twice", "approve", map[string]bool{"twice": true})
		must(t, l.Drive(ctx))
		sig(id, 1, "first", Delivered)
		must(t, l.Drive(ctx))
		if st := q[string](t, e, `SELECT state FROM arclet_core.task WHERE id=$1`, id); st != "sleeping" {
			t.Fatalf("state %s, want sleeping on wait 2", st)
		}
		sig(id, 1, "first", Duplicate)
		sig(id, 1, "again", Closed)
		must(t, l.Drive(ctx))
		if st := q[string](t, e, `SELECT state FROM arclet_core.task WHERE id=$1`, id); st != "sleeping" {
			t.Fatalf("old signal woke the new wait: state %s", st)
		}
		sig(id, 2, "second", Delivered)
		must(t, l.Drive(ctx))
		if r := result(t, e, id); r["value"] != "second" {
			t.Fatalf("result %v", r)
		}
	})
	t.Run("not found", func(t *testing.T) { sig(987654, 1, "x", NotFound) })
	t.Run("timeout races signal", func(t *testing.T) {
		wins := map[string]int{}
		for i := 0; i < 20; i++ {
			until := time.Now().Add(50 * time.Millisecond).UnixMilli()
			id, _ := e.Submit(ctx, "s", fmt.Sprintf("race-%d", i), "approve", map[string]int64{"until_ms": until})
			must(t, l.Drive(ctx))
			time.Sleep(80 * time.Millisecond)
			var st SignalStatus
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); st, _ = e.Signal(ctx, id, 1, "approve", "sig", "test") }()
			go func() { defer wg.Done(); check(t, l.Drive(ctx)) }()
			wg.Wait()
			must(t, l.Drive(ctx))
			r := result(t, e, id)
			switch {
			case r["by"] == "signal" && r["value"] == "sig" && st == Delivered:
			case r["by"] == "timeout" && r["value"] == nil && st == Closed:
			default:
				t.Fatalf("inconsistent race: result %v, signal %s", r, st)
			}
			wins[r["by"].(string)]++
		}
		t.Logf("timeout race winners over 20 runs: %v", wins)
	})
}

// ---- leases -------------------------------------------------------------------

func TestLeaseFence(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	noop := func(pgx.Tx) error { return nil }

	t.Run("fence after expiry fails", func(t *testing.T) {
		lim := fastLimits()
		lim.LeaseTTL = 300 * time.Millisecond
		a := newEngine(t, dsn, "a", lim)
		must(t, a.CreateSession(ctx, "exp"))
		l, err := a.Acquire(ctx, "exp")
		must(t, err)
		must(t, l.Commit(ctx, noop))
		time.Sleep(400 * time.Millisecond)
		if err := l.Commit(ctx, noop); !errors.Is(err, ErrFenced) {
			t.Fatalf("commit after expiry: %v", err)
		}
	})

	t.Run("commit waiting on the lease lock across expiry is rejected", func(t *testing.T) {
		lim := fastLimits()
		lim.LeaseTTL = 500 * time.Millisecond
		a := newEngine(t, dsn, "a", lim)
		must(t, a.CreateSession(ctx, "wait"))
		l, err := a.Acquire(ctx, "wait")
		must(t, err)
		unblock := blocker(t, a, "wait")
		start := time.Now()
		done := make(chan error)
		go func() { done <- l.Commit(ctx, noop) }()
		time.Sleep(800 * time.Millisecond)
		unblock()
		err = <-done
		if !errors.Is(err, ErrFenced) {
			t.Fatalf("commit that waited across expiry: err = %v, want fenced", err)
		}
		t.Logf("commit waited %v on the lease lock, then failed the fence", time.Since(start).Round(time.Millisecond))
	})

	t.Run("delayed release from an old owner changes nothing", func(t *testing.T) {
		a, b := newEngine(t, dsn, "a", fastLimits()), newEngine(t, dsn, "b", fastLimits())
		must(t, a.CreateSession(ctx, "rel"))
		la, err := a.Acquire(ctx, "rel")
		must(t, err)
		expire(t, a, "rel")
		lb, err := b.Acquire(ctx, "rel")
		must(t, err)
		must(t, la.Release(ctx))
		must(t, lb.Commit(ctx, noop))
		if owner := q[string](t, a, `SELECT runtime_id FROM arclet_core.lease WHERE session_id='rel'`); owner != "b" {
			t.Fatalf("owner %s", owner)
		}
	})

	t.Run("transaction_timeout cuts a held transaction", func(t *testing.T) {
		lim := fastLimits()
		lim.TxTimeout = 500 * time.Millisecond
		a := newEngine(t, dsn, "a", lim)
		must(t, a.CreateSession(ctx, "tt"))
		l, err := a.Acquire(ctx, "tt")
		must(t, err)
		start := time.Now()
		err = l.Commit(ctx, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, `SELECT pg_sleep(3)`); return err })
		var pe *pgconn.PgError
		if !(errors.As(err, &pe) && pe.Code == "25P04") && !strings.Contains(fmt.Sprint(err), "transaction timeout") {
			t.Fatalf("err = %v, want transaction_timeout (25P04)", err)
		}
		b := newEngine(t, dsn, "b", fastLimits())
		tx, err := b.Pool.Begin(ctx)
		must(t, err)
		_, err = tx.Exec(ctx, `SELECT 1 FROM arclet_core.lease WHERE session_id='tt' FOR UPDATE NOWAIT`)
		must(t, err)
		tx.Rollback(ctx)
		t.Logf("held transaction cut after %v; lease row free", time.Since(start).Round(time.Millisecond))
	})
}

func TestLeaseLockOrders(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	lim := fastLimits()
	lim.LeaseTTL = 300 * time.Millisecond

	t.Run("commit first, then takeover", func(t *testing.T) {
		a, b := newEngine(t, dsn, "a", lim), newEngine(t, dsn, "b", lim)
		must(t, a.CreateSession(ctx, "c1"))
		la, err := a.Acquire(ctx, "c1")
		must(t, err)
		inFn := make(chan struct{})
		var fnDone, takeoverEnd time.Time
		commitErr := make(chan error)
		go func() {
			commitErr <- la.Commit(ctx, func(pgx.Tx) error {
				close(inFn)
				time.Sleep(500 * time.Millisecond) // past expiry, holding FOR SHARE
				fnDone = time.Now()                // before COMMIT is sent
				return nil
			})
		}()
		<-inFn
		time.Sleep(350 * time.Millisecond) // lease now expired
		lb, err := b.Acquire(ctx, "c1")
		takeoverEnd = time.Now()
		must(t, err)
		must(t, <-commitErr)
		if !takeoverEnd.After(fnDone) {
			t.Fatal("takeover committed while the old owner's commit held the fence")
		}
		if err := la.Commit(ctx, func(pgx.Tx) error { return nil }); !errors.Is(err, ErrFenced) {
			t.Fatalf("late commit after takeover: %v", err)
		}
		if lb.Gen != la.Gen+1 {
			t.Fatalf("generations %d -> %d", la.Gen, lb.Gen)
		}
	})

	t.Run("takeover first, then commit", func(t *testing.T) {
		a, b := newEngine(t, dsn, "a", lim), newEngine(t, dsn, "b", lim)
		must(t, a.CreateSession(ctx, "c2"))
		la, err := a.Acquire(ctx, "c2")
		must(t, err)
		time.Sleep(350 * time.Millisecond)
		locked, release := make(chan struct{}), make(chan struct{})
		b.afterLock = func() { close(locked); <-release }
		got := make(chan error)
		go func() { _, err := b.Acquire(ctx, "c2"); got <- err }()
		<-locked
		commitErr := make(chan error)
		go func() { commitErr <- la.Commit(ctx, func(pgx.Tx) error { return nil }) }()
		time.Sleep(200 * time.Millisecond)
		close(release)
		must(t, <-got)
		if err := <-commitErr; !errors.Is(err, ErrFenced) {
			t.Fatalf("commit queued behind a takeover: %v", err)
		}
	})
}

func TestSelfFenceKillsTools(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	lim := fastLimits()
	lim.LeaseTTL = 600 * time.Millisecond
	lim.LockTimeout = 150 * time.Millisecond
	e := newEngine(t, dsn, "a", lim)
	e.noRenew = false
	started := make(chan int)
	toolErr := make(chan error, 1)
	e.Tools["sleeper"] = Tool{Version: 1, Run: func(ctx context.Context, _ json.RawMessage, _ string) (any, error) {
		cmd := exec.CommandContext(ctx, "sleep", "30")
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		started <- cmd.Process.Pid
		err := cmd.Wait()
		toolErr <- err
		return nil, err
	}}
	must(t, e.CreateSession(ctx, "s"))
	_, err := e.Submit(ctx, "s", "r", "tool", map[string]any{"tool": "sleeper"})
	must(t, err)
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	driveErr := make(chan error)
	go func() { driveErr <- l.Drive(ctx) }()
	pid := <-started
	blocker(t, e, "s") // renewals now time out
	start := time.Now()
	select {
	case err := <-toolErr:
		if err == nil || !strings.Contains(err.Error(), "killed") {
			t.Fatalf("tool process %d ended with %v, want killed", pid, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("tool process %d still running 5s after renewals stopped", pid)
	}
	if err := <-driveErr; err == nil {
		t.Fatal("Drive returned nil after losing the lease")
	}
	t.Logf("renewals blocked; tool process %d killed after %v (ttl %v)", pid, time.Since(start).Round(time.Millisecond), lim.LeaseTTL)
}

// ---- attempts and the crash limit ------------------------------------------------

func TestAttemptsReconcile(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	crashes := func(e *Engine, id int64) int { return q[int](t, e, `SELECT crash_count FROM arclet_core.task WHERE id=$1`, id) }

	t.Run("live partitioned old owner", func(t *testing.T) {
		a, b := newEngine(t, dsn, "a", fastLimits()), newEngine(t, dsn, "b", fastLimits())
		started, unblock := make(chan struct{}), make(chan struct{})
		a.Handlers["work"] = func(ctx context.Context, s Step) (Outcome, error) { close(started); <-unblock; return Done("a"), nil }
		must(t, a.CreateSession(ctx, "p"))
		id, _ := a.Submit(ctx, "p", "r", "work", nil)
		la, err := a.Acquire(ctx, "p")
		must(t, err)
		driveErr := make(chan error)
		go func() { driveErr <- la.Drive(ctx) }()
		<-started
		expire(t, a, "p")
		_, err = b.Acquire(ctx, "p")
		must(t, err)
		if c := crashes(a, id); c != 1 {
			t.Fatalf("crash_count %d after takeover, want 1", c)
		}
		close(unblock)
		if err := <-driveErr; !errors.Is(err, ErrFenced) {
			t.Fatalf("old owner's result commit: %v, want fenced", err)
		}
		if c := crashes(a, id); c != 1 {
			t.Fatalf("crash_count %d, want 1", c)
		}
		if st := q[string](t, a, `SELECT state FROM arclet_core.attempt WHERE task_id=$1 AND attempt_no=1`, id); st != "interrupted" {
			t.Fatalf("old attempt %s", st)
		}
	})

	t.Run("same runtime reacquires a new generation", func(t *testing.T) {
		a := newEngine(t, dsn, "a", fastLimits())
		started := make(chan struct{}, 1)
		a.Handlers["work"] = func(ctx context.Context, s Step) (Outcome, error) { started <- struct{}{}; <-ctx.Done(); return Done(nil), nil }
		must(t, a.CreateSession(ctx, "r"))
		id, _ := a.Submit(ctx, "r", "r", "work", nil)
		l1, err := a.Acquire(ctx, "r")
		must(t, err)
		dctx, cancel := context.WithCancel(ctx)
		go l1.Drive(dctx)
		<-started
		cancel()
		time.Sleep(50 * time.Millisecond)
		expire(t, a, "r")
		_, err = a.Acquire(ctx, "r")
		must(t, err)
		expire(t, a, "r")
		_, err = a.Acquire(ctx, "r")
		must(t, err)
		if c := crashes(a, id); c != 1 {
			t.Fatalf("crash_count %d, want 1 (counted once)", c)
		}
	})
}

func TestCrashLimit(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	e := newEngine(t, dsn, "a", fastLimits())
	var runs atomic.Int32
	started := make(chan struct{}, 1)
	e.Handlers["crashy"] = func(ctx context.Context, s Step) (Outcome, error) {
		runs.Add(1)
		started <- struct{}{}
		<-ctx.Done()
		return Done(nil), nil
	}
	e.Handlers["parent"] = func(ctx context.Context, s Step) (Outcome, error) {
		if s.Phase == 0 {
			return Spawn(nil, "crashy", nil), nil
		}
		return Done(map[string]any{"child": s.SignalValue}), nil
	}
	must(t, e.CreateSession(ctx, "s"))
	pid, _ := e.Submit(ctx, "s", "r", "parent", nil)
	for i := 0; i < 5; i++ {
		l, err := e.Acquire(ctx, "s")
		must(t, err)
		dctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { l.Drive(dctx); close(done) }()
		<-started
		cancel()
		<-done
		expire(t, e, "s")
	}
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	must(t, l.Drive(ctx))
	if n := runs.Load(); n != 5 {
		t.Fatalf("handler ran %d times, want 5", n)
	}
	if st := q[string](t, e, `SELECT state FROM arclet_core.task WHERE parent_id=$1`, pid); st != "faulted" {
		t.Fatalf("child state %s", st)
	}
	r := result(t, e, pid)
	if !strings.Contains(fmt.Sprint(r), "restart_limit") {
		t.Fatalf("parent result %v", r)
	}

	t.Run("clean drain is not counted", func(t *testing.T) {
		e := newEngine(t, dsn, "d", fastLimits())
		var read atomic.Int64
		e.Model = &fakeModel{open: func(int) io.ReadCloser { return &stream{chunk: 512, every: 20 * time.Millisecond, total: -1, read: &read} }}
		must(t, e.CreateSession(ctx, "drain"))
		id, _ := e.Submit(ctx, "drain", "r", "model", nil)
		l, err := e.Acquire(ctx, "drain")
		must(t, err)
		go func() {
			for read.Load() < 8<<10 {
				time.Sleep(10 * time.Millisecond)
			}
			l.Drain()
		}()
		must(t, l.Drive(ctx))
		must(t, l.Release(ctx))
		_, err = e.Acquire(ctx, "drain")
		must(t, err)
		if st := q[string](t, e, `SELECT state FROM arclet_core.attempt WHERE task_id=$1`, id); st != "drained" {
			t.Fatalf("attempt %s", st)
		}
		if c := q[int](t, e, `SELECT crash_count FROM arclet_core.task WHERE id=$1`, id); c != 0 {
			t.Fatalf("crash_count %d after a clean drain", c)
		}
	})
}

// ---- tool replay --------------------------------------------------------------

func TestReplayChange(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	cases := []struct {
		name          string
		before, after Tool
		wantRerun     bool
	}{
		{"unsafe then safe", Tool{Version: 1}, Tool{Version: 1, Replay: "safe"}, false},
		{"version change without declared compatibility", Tool{Version: 1, Replay: "safe"}, Tool{Version: 2, Replay: "safe"}, false},
		{"declared compatible, safe both times", Tool{Version: 1, Replay: "safe"},
			Tool{Version: 2, Replay: "safe", CompatibleWith: func(v int) bool { return v == 1 }}, true},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			session := fmt.Sprintf("rp%d", i)
			var keys []string
			var mu sync.Mutex
			started := make(chan struct{}, 1)
			run := func(block bool) func(context.Context, json.RawMessage, string) (any, error) {
				return func(ctx context.Context, _ json.RawMessage, key string) (any, error) {
					mu.Lock()
					keys = append(keys, key)
					mu.Unlock()
					if block {
						started <- struct{}{}
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return "ran", nil
				}
			}
			a, b := newEngine(t, dsn, "a", fastLimits()), newEngine(t, dsn, "b", fastLimits())
			c.before.Run, c.after.Run = run(true), run(false)
			a.Tools["t"], b.Tools["t"] = c.before, c.after
			must(t, a.CreateSession(ctx, session))
			id, _ := a.Submit(ctx, session, "r", "tool", map[string]any{"tool": "t"})
			la, err := a.Acquire(ctx, session)
			must(t, err)
			dctx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() { la.Drive(dctx); close(done) }()
			<-started
			cancel()
			<-done
			expire(t, a, session)
			lb, err := b.Acquire(ctx, session)
			must(t, err)
			must(t, lb.Drive(ctx))
			r := rawResult(t, b, id)
			if c.wantRerun {
				if len(keys) != 2 || keys[0] != keys[1] || !strings.Contains(r, "ran") {
					t.Fatalf("want rerun with the same key: keys %v result %s", keys, r)
				}
			} else if len(keys) != 1 || !strings.Contains(r, "interrupted") {
				t.Fatalf("want interrupted without rerun: keys %v result %s", keys, r)
			}
		})
	}
}

// ---- streaming ----------------------------------------------------------------

type fakeModel struct {
	opens atomic.Int32
	open  func(n int) io.ReadCloser
}

func (m *fakeModel) Open(ctx context.Context, _ json.RawMessage) (io.ReadCloser, error) {
	return m.open(int(m.opens.Add(1))), nil
}

// stream yields chunk bytes every interval; total < 0 means endless.
type stream struct {
	chunk int
	every time.Duration
	total int
	sent  int
	read  *atomic.Int64
}

func (s *stream) Read(p []byte) (int, error) {
	if s.total >= 0 && s.sent >= s.total {
		return 0, io.EOF
	}
	time.Sleep(s.every)
	n := min(s.chunk, len(p))
	if s.total >= 0 {
		n = min(n, s.total-s.sent)
	}
	for i := range p[:n] {
		p[i] = 'x'
	}
	s.sent += n
	if s.read != nil {
		s.read.Add(int64(n))
	}
	return n, nil
}
func (s *stream) Close() error { return nil }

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

func (r *recorder) wait(t *testing.T, name string, after time.Time, limit time.Duration) event {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		for _, e := range r.ev {
			if e.name == name && !e.at.Before(after) {
				r.mu.Unlock()
				return e
			}
		}
		r.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no %q event within %v", name, limit)
	return event{}
}

func (r *recorder) maxN(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := 0
	for _, e := range r.ev {
		if e.name == name && e.n > m {
			m = e.n
		}
	}
	return m
}

// blocker holds the session's lease row FOR UPDATE on its own connection
// (no transaction_timeout), so every fenced commit and renewal waits.
func blocker(t *testing.T, e *Engine, session string) func() {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, e.Pool.Config().ConnConfig.Copy())
	must(t, err)
	_, err = c.Exec(ctx, `SET transaction_timeout = 0`)
	must(t, err)
	_, err = c.Exec(ctx, `BEGIN`)
	must(t, err)
	_, err = c.Exec(ctx, `SELECT 1 FROM arclet_core.lease WHERE session_id=$1 FOR UPDATE`, session)
	must(t, err)
	var once sync.Once
	release := func() { once.Do(func() { c.Close(ctx) }) }
	t.Cleanup(release)
	return release
}

func TestStreamBackpressure(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	e := newEngine(t, dsn, "a", fastLimits()) // ADR defaults: 4 KiB/1 s, 64 KiB/5 s, 128 KiB, 10 s
	rec := &recorder{}
	e.trace = rec.add
	var read atomic.Int64
	m := &fakeModel{open: func(n int) io.ReadCloser {
		if n == 1 {
			return &stream{chunk: 60 << 10, every: 5 * time.Millisecond, total: -1, read: &read}
		}
		return &stream{chunk: 1000, total: 3000}
	}}
	e.Model = m
	must(t, e.CreateSession(ctx, "s"))
	id, _ := e.Submit(ctx, "s", "r", "model", nil)
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	driveErr := make(chan error)
	go func() { driveErr <- l.Drive(ctx) }()

	rec.wait(t, "commit", time.Time{}, 5*time.Second)
	unblock := blocker(t, e, "s")
	blocked := time.Now()
	stop := rec.wait(t, "stop", blocked, 15*time.Second)
	if stop.n < 64<<10 {
		t.Fatalf("read stopped at %d bytes (age threshold?), want the 64 KiB threshold", stop.n)
	}
	time.Sleep(200 * time.Millisecond)
	r1 := read.Load()
	time.Sleep(2 * time.Second)
	if r2 := read.Load(); r2 != r1 {
		t.Fatalf("runtime kept reading after stop: %d -> %d bytes", r1, r2)
	}
	cancel := rec.wait(t, "cancel", stop.at, 20*time.Second)
	after := cancel.at.Sub(stop.at)
	if after < 10*time.Second || after > 10*time.Second+2*e.Lim.LockTimeout+time.Second {
		t.Fatalf("cancelled %v after reading stopped, want 10 s (+ one lock_timeout)", after)
	}
	time.Sleep(2 * time.Second)
	if n := m.opens.Load(); n != 1 {
		t.Fatalf("retry started while storage was blocked (opens = %d)", n)
	}
	unblock()
	must(t, <-driveErr)
	if n := m.opens.Load(); n != 2 {
		t.Fatalf("opens = %d, want 2", n)
	}
	if mx := rec.maxN("buf"); mx > 128<<10 {
		t.Fatalf("uncommitted buffer reached %d bytes, ceiling 128 KiB", mx)
	}
	kinds := q[string](t, e, `SELECT string_agg(kind || ':' || attempt_no, ',' ORDER BY id) FROM arclet_core.entry WHERE task_id=$1`, id)
	if kinds != "aborted:1,answer:2" {
		t.Fatalf("entries %s", kinds)
	}
	if n := q[int64](t, e, `SELECT count(*) FROM arclet_core.outbox`); n != 2 {
		t.Fatalf("outbox rows %d", n)
	}
	t.Logf("stopped reading at %d bytes; max buffer %d bytes; cancelled %v after stop; retry only after storage recovered",
		stop.n, rec.maxN("buf"), after.Round(time.Millisecond))
}

func TestStreamAgeThreshold(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	e := newEngine(t, dsn, "a", fastLimits())
	rec := &recorder{}
	e.trace = rec.add
	e.Model = &fakeModel{open: func(int) io.ReadCloser { return &stream{chunk: 100, every: 100 * time.Millisecond, total: 12000} }}
	must(t, e.CreateSession(ctx, "s"))
	_, _ = e.Submit(ctx, "s", "r", "model", nil)
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	driveErr := make(chan error)
	go func() { driveErr <- l.Drive(ctx) }()
	first := rec.wait(t, "commit", time.Time{}, 5*time.Second)
	unblock := blocker(t, e, "s")
	stop := rec.wait(t, "stop", first.at, 15*time.Second)
	if stop.n >= 64<<10 {
		t.Fatalf("stopped on size (%d bytes), want the 5 s age threshold", stop.n)
	}
	if age := stop.at.Sub(first.at); age < 5*time.Second {
		t.Fatalf("stopped %v after the last commit, want >= 5 s", age)
	}
	unblock()
	rec.wait(t, "commit", stop.at, 10*time.Second)
	must(t, <-driveErr)
	t.Logf("stopped reading on age with %d bytes buffered, %v after the last commit", stop.n, stop.at.Sub(first.at).Round(time.Millisecond))
}

func TestRecoveryIdempotent(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	e := newEngine(t, dsn, "a", fastLimits())
	must(t, e.CreateSession(ctx, "s"))
	id, _ := e.Submit(ctx, "s", "r", "model", nil)
	_, err := e.Pool.Exec(ctx, `INSERT INTO arclet_core.attempt(task_id, attempt_no, runtime_id, lease_generation, state)
		VALUES ($1, 1, 'gone', 0, 'running')`, id)
	must(t, err)
	_, err = e.Pool.Exec(ctx, `UPDATE arclet_core.task SET state='running' WHERE id=$1`, id)
	must(t, err)
	_, err = e.Pool.Exec(ctx, `INSERT INTO arclet_core.live VALUES ($1, 1, 'partial answer')`, id)
	must(t, err)
	for i := 0; i < 2; i++ {
		must(t, pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error { return closeInterrupted(ctx, tx, id, 1) }))
		must(t, pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error { return closeAborted(ctx, tx, id, 1) }))
	}
	if n := q[int64](t, e, `SELECT count(*) FROM arclet_core.entry WHERE kind='aborted'`); n != 1 {
		t.Fatalf("aborted entries %d", n)
	}
	if n := q[int64](t, e, `SELECT count(*) FROM arclet_core.outbox`); n != 1 {
		t.Fatalf("outbox rows %d", n)
	}
	if c := q[int](t, e, `SELECT crash_count FROM arclet_core.task WHERE id=$1`, id); c != 1 {
		t.Fatalf("crash_count %d", c)
	}
}

func TestNotifyLatency(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	e := newEngine(t, dsn, "a", fastLimits())
	must(t, e.CreateSession(ctx, "s"))
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	lc, err := pgx.Connect(ctx, dsn)
	must(t, err)
	defer lc.Close(ctx)
	_, err = lc.Exec(ctx, "LISTEN arclet_session")
	must(t, err)
	var lat []time.Duration
	for i := 0; i < 200; i++ {
		start := time.Now()
		must(t, l.Commit(ctx, func(pgx.Tx) error { return nil }))
		wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := lc.WaitForNotification(wctx)
		cancel()
		must(t, err)
		lat = append(lat, time.Since(start))
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	t.Logf("commit+NOTIFY to LISTEN wake, 200 trials: p50 %v p99 %v max %v",
		lat[100].Round(time.Microsecond), lat[198].Round(time.Microsecond), lat[199].Round(time.Microsecond))
}

// ---- kill -9 recovery -----------------------------------------------------------

func helperRegistry(dir string, block bool) (map[string]Handler, map[string]Tool) {
	tool := func(name, replay string) Tool {
		return Tool{Version: 1, Replay: replay, Run: func(ctx context.Context, _ json.RawMessage, key string) (any, error) {
			f, _ := os.OpenFile(filepath.Join(dir, name+".log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			fmt.Fprintln(f, key)
			f.Close()
			os.WriteFile(filepath.Join(dir, "started"), nil, 0o644)
			if block {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return "ok", nil
		}}
	}
	return map[string]Handler{"approve": approveHandler},
		map[string]Tool{"safe_tool": tool("safe_tool", "safe"), "unsafe_tool": tool("unsafe_tool", "unsafe")}
}

// TestHelperProcess is the child that gets killed; it only runs when invoked by TestKill9.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("ARCLET_HELPER") == "" {
		t.Skip("helper only")
	}
	dir := os.Getenv("ARCLET_HELPER_DIR")
	lim := DefaultLimits
	lim.LeaseTTL = time.Second
	e := newEngine(t, os.Getenv("ARCLET_HELPER_DSN"), "child", lim)
	e.noRenew = false
	e.Handlers, e.Tools = helperRegistry(dir, true)
	e.Model = &fakeModel{open: func(int) io.ReadCloser { return &stream{chunk: 1024, every: 50 * time.Millisecond, total: -1} }}
	ctx := context.Background()
	l, err := e.Acquire(ctx, os.Getenv("ARCLET_HELPER_SESSION"))
	must(t, err)
	_ = l.Drive(ctx)
	os.WriteFile(filepath.Join(dir, "idle"), nil, 0o644)
	select {}
}

func TestKill9(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	cases := []struct {
		name, kind string
		input      any
		ready      func(e *Engine, dir string, id int64) bool
		check      func(t *testing.T, e *Engine, dir string, id int64, liveAtKill string)
	}{
		{"safe tool reruns with the same key", "tool", map[string]string{"tool": "safe_tool"},
			func(_ *Engine, dir string, _ int64) bool { return exists(dir, "started") },
			func(t *testing.T, e *Engine, dir string, id int64, _ string) {
				keys := lines(dir, "safe_tool.log")
				if len(keys) != 2 || keys[0] != keys[1] || !strings.Contains(rawResult(t, e, id), "ok") {
					t.Fatalf("keys %v result %s", keys, rawResult(t, e, id))
				}
			}},
		{"unsafe tool returns interrupted", "tool", map[string]string{"tool": "unsafe_tool"},
			func(_ *Engine, dir string, _ int64) bool { return exists(dir, "started") },
			func(t *testing.T, e *Engine, dir string, id int64, _ string) {
				if keys := lines(dir, "unsafe_tool.log"); len(keys) != 1 || !strings.Contains(rawResult(t, e, id), "interrupted") {
					t.Fatalf("keys %v result %s", keys, rawResult(t, e, id))
				}
			}},
		{"model stream retried, partial kept as aborted", "model", nil,
			func(e *Engine, _ string, id int64) bool {
				var n int
				e.Pool.QueryRow(ctx, `SELECT coalesce(length(text),0) FROM arclet_core.live WHERE task_id=$1`, id).Scan(&n)
				return n >= 8<<10
			},
			func(t *testing.T, e *Engine, _ string, id int64, live string) {
				aborted := q[string](t, e, `SELECT body->>'text' FROM arclet_core.entry WHERE task_id=$1 AND kind='aborted'`, id)
				answer := q[string](t, e, `SELECT body->>'text' FROM arclet_core.entry WHERE task_id=$1 AND kind='answer'`, id)
				if len(live) < 8<<10 || aborted != live || len(answer) != 2000 {
					t.Fatalf("aborted %d bytes (live at kill %d), answer %d bytes", len(aborted), len(live), len(answer))
				}
			}},
		{"approval wait is still waiting", "approve", nil,
			func(_ *Engine, dir string, _ int64) bool { return exists(dir, "idle") },
			func(t *testing.T, e *Engine, _ string, id int64, _ string) {
				if st := q[string](t, e, `SELECT state FROM arclet_core.task WHERE id=$1`, id); st != "sleeping" {
					t.Fatalf("state %s", st)
				}
				if st, _ := e.Signal(ctx, id, 1, "approve", "yes", "test"); st != Delivered {
					t.Fatalf("signal %s", st)
				}
			}},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			session := fmt.Sprintf("kill-%d", i)
			e := newEngine(t, dsn, "parent", fastLimits())
			e.Handlers, e.Tools = helperRegistry(dir, false)
			e.Model = &fakeModel{open: func(int) io.ReadCloser { return &stream{chunk: 1000, total: 2000} }}
			must(t, e.CreateSession(ctx, session))
			id, err := e.Submit(ctx, session, "r", c.kind, c.input)
			must(t, err)

			cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
			cmd.Env = append(os.Environ(), "ARCLET_HELPER=1", "ARCLET_HELPER_DIR="+dir, "ARCLET_HELPER_DSN="+dsn, "ARCLET_HELPER_SESSION="+session)
			out, _ := os.Create(filepath.Join(dir, "child.log"))
			cmd.Stdout, cmd.Stderr = out, out
			must(t, cmd.Start())
			deadline := time.Now().Add(20 * time.Second)
			for !c.ready(e, dir, id) {
				if time.Now().After(deadline) {
					cmd.Process.Kill()
					b, _ := os.ReadFile(filepath.Join(dir, "child.log"))
					t.Fatalf("child never reached the kill point; log:\n%s", b)
				}
				time.Sleep(20 * time.Millisecond)
			}
			must(t, cmd.Process.Kill()) // SIGKILL
			cmd.Wait()
			var live string // committed stream text at the moment of the kill
			e.Pool.QueryRow(ctx, `SELECT text FROM arclet_core.live WHERE task_id=$1`, id).Scan(&live)

			var l *Lease
			for {
				l, err = e.Acquire(ctx, session)
				if !errors.Is(err, ErrLeaseHeld) {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			must(t, err)
			must(t, l.Drive(ctx))
			c.check(t, e, dir, id, live)
			if c.kind == "approve" {
				must(t, l.Drive(ctx))
				if r := result(t, e, id); r["value"] != "yes" {
					t.Fatalf("result %v", r)
				}
			}
			t.Logf("crash_count %d, attempts %s", q[int](t, e, `SELECT crash_count FROM arclet_core.task WHERE id=$1`, id),
				q[string](t, e, `SELECT coalesce(string_agg(state, ',' ORDER BY attempt_no), '') FROM arclet_core.attempt WHERE task_id=$1`, id))
		})
	}
}

func rawResult(t testing.TB, e *Engine, id int64) string {
	return q[string](t, e, `SELECT coalesce(result::text, '') FROM arclet_core.task WHERE id=$1`, id)
}

func exists(dir, name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }

func lines(dir, name string) []string {
	b, _ := os.ReadFile(filepath.Join(dir, name))
	return strings.Fields(string(b))
}

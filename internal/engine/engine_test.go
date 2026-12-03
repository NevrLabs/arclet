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
	"github.com/jackc/pgx/v5/pgxpool"
)

// pgWaitingN counts backends waiting on a lock while running SQL containing marker.
func pgWaitingN(t testing.TB, e *Engine, marker string) int {
	t.Helper()
	// ponytail: matches by SQL text within this test's own database (one per top-level
	// test, subtests sequential); use pg_blocking_pids if tests ever run in parallel.
	return q[int](t, e, `SELECT count(*)::int FROM pg_stat_activity
		WHERE datname = current_database() AND wait_event_type = 'Lock'
		AND query LIKE '%' || $1 || '%' AND pid <> pg_backend_pid()`, marker)
}

// sqlBlocker runs a locking statement in a transaction on its own connection
// and holds it until release.
func sqlBlocker(t *testing.T, e *Engine, sql string, args ...any) func() {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, e.Pool.Config().ConnConfig.Copy())
	must(t, err)
	_, err = c.Exec(ctx, `SET transaction_timeout = 0`)
	must(t, err)
	_, err = c.Exec(ctx, `BEGIN`)
	must(t, err)
	_, err = c.Exec(ctx, sql, args...)
	must(t, err)
	var once sync.Once
	release := func() { once.Do(func() { c.Close(ctx) }) }
	t.Cleanup(release)
	return release
}

func short(ttl time.Duration) Limits {
	l := fastLimits()
	l.LeaseTTL = ttl
	return l
}

func expired(t testing.TB, e *Engine, session string) func() bool {
	return func() bool {
		return q[bool](t, e, `SELECT expires_at <= clock_timestamp() FROM arclet_core.lease WHERE session_id=$1`, session)
	}
}

func writeMarker(name string) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `INSERT INTO arclet_core.session(id) VALUES ($1)`, name)
		return err
	}
}

func visible(t testing.TB, e *Engine, name string) bool {
	return q[bool](t, e, `SELECT exists(SELECT 1 FROM arclet_core.session WHERE id=$1)`, name)
}

const interruptedJSON = `{"interrupted":true,"note":"may have partially run"}`

// ---- admission ----------------------------------------------------------------

func TestAdmission(t *testing.T) {
	const callers = 8
	e := newEngine(t, newDB(t), "a", fastLimits())
	ctx := context.Background()
	cfg := e.Pool.Config()
	cfg.MaxConns = callers + 2 // every submitter plus the polling query
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	must(t, err)
	t.Cleanup(pool.Close)
	e.Pool = pool
	must(t, e.CreateSession(ctx, "s"))
	inHook, release := make(chan struct{}), make(chan struct{})
	e.beforeSubmitCommit = func() { close(inHook); <-release }
	ids := make([]int64, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	call := func(i int) {
		defer wg.Done()
		ids[i], errs[i] = e.Submit(ctx, "s", "req-1", "approve", map[string]int{"x": 1})
	}
	wg.Add(1)
	go call(0)
	<-inHook // caller 0 has written its submission and task but not committed
	for i := 1; i < callers; i++ {
		wg.Add(1)
		go call(i)
	}
	waitFor(t, "the other callers to block on the uncommitted submission", 5*time.Second, func() bool {
		return pgWaitingN(t, e, "INSERT INTO arclet_core.submission") == callers-1
	})
	close(release)
	wg.Wait()
	for i := range ids {
		must(t, errs[i])
		wantEq(t, fmt.Sprintf("task id returned to caller %d", i), ids[i], ids[0])
	}
	wantEq(t, "submission rows", q[int64](t, e, `SELECT count(*) FROM arclet_core.submission WHERE session_id='s' AND request_id='req-1'`), int64(1))
	wantEq(t, "submission task", q[int64](t, e, `SELECT task_id FROM arclet_core.submission WHERE session_id='s' AND request_id='req-1'`), ids[0])
	wantEq(t, "tasks", q[int64](t, e, `SELECT count(*) FROM arclet_core.task`), int64(1))
	if _, err := e.Submit(ctx, "s", "req-1", "approve", map[string]int{"x": 2}); !errors.Is(err, ErrConflict) {
		t.Fatalf("same request_id, different payload: err = %v, want conflict", err)
	}
	if _, err := e.Submit(ctx, "s", "", "approve", nil); err == nil {
		t.Fatal("empty request_id accepted")
	}
	wantEq(t, "tasks after rejected submissions", q[int64](t, e, `SELECT count(*) FROM arclet_core.task`), int64(1))
	wantEq(t, "inbox entries", q[int64](t, e, `SELECT count(*) FROM arclet_core.entry`), int64(1))
	wantEq(t, "inbox for the original request", q[bool](t, e, `SELECT EXISTS (
		SELECT 1 FROM arclet_core.entry WHERE session_id='s' AND task_id=$1 AND attempt_no IS NULL
		AND kind='inbox' AND body = '{"request_id":"req-1","kind":"approve","input":{"x":1}}'::jsonb)`, ids[0]), true)
	wantEq(t, "outbox for the inbox", q[int64](t, e, `SELECT count(*) FROM arclet_core.outbox o
		JOIN arclet_core.entry en ON en.id=o.entry_id WHERE en.task_id=$1 AND en.kind='inbox'`, ids[0]), int64(1))
}

func TestAdmissionRollsBackIfOutboxFails(t *testing.T) {
	e := newEngine(t, newDB(t), "a", fastLimits())
	ctx := context.Background()
	must(t, e.CreateSession(ctx, "s"))
	_, err := e.Pool.Exec(ctx, `ALTER TABLE arclet_core.outbox ADD CONSTRAINT reject_outbox CHECK (false)`)
	must(t, err)
	_, err = e.Submit(ctx, "s", "r", "model", nil)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != "reject_outbox" {
		t.Fatalf("submit error = %v, want outbox constraint failure", err)
	}
	wantEq(t, "no admission rows left after rollback", q[int64](t, e, `SELECT
		(SELECT count(*) FROM arclet_core.submission) + (SELECT count(*) FROM arclet_core.task) +
		(SELECT count(*) FROM arclet_core.entry) + (SELECT count(*) FROM arclet_core.outbox)`), int64(0))
	_, err = e.Pool.Exec(ctx, `ALTER TABLE arclet_core.outbox DROP CONSTRAINT reject_outbox`)
	must(t, err)
	id, err := e.Submit(ctx, "s", "r", "model", nil)
	must(t, err)
	wantEq(t, "retry admitted with inbox and outbox", q[int64](t, e, `SELECT count(*) FROM arclet_core.outbox o
		JOIN arclet_core.entry en ON en.id=o.entry_id JOIN arclet_core.submission s ON s.task_id=en.task_id
		WHERE s.task_id=$1 AND s.request_id='r' AND en.kind='inbox'`, id), int64(1))
}

// ---- signals ------------------------------------------------------------------

func TestSignals(t *testing.T) {
	e := newEngine(t, newDB(t), "a", fastLimits())
	e.Handlers["approve"] = approveHandler
	ctx := context.Background()
	must(t, e.CreateSession(ctx, "s"))
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	sig := func(t *testing.T, id int64, wait int, bind string, v any, want SignalStatus) {
		t.Helper()
		st, err := e.Signal(ctx, "s", "", "test", id, wait, "approve", bind, v)
		must(t, err)
		wantEq(t, fmt.Sprintf("signal(wait %d, bind %q, %v)", wait, bind, v), st, want)
	}
	submit := func(t *testing.T, req string, in any) int64 {
		t.Helper()
		id, err := e.Submit(ctx, "s", req, "approve", in)
		must(t, err)
		return id
	}

	t.Run("early, duplicate, closed, late", func(t *testing.T) {
		id := submit(t, "early", nil)
		sig(t, id, 1, "", "yes", Stored)
		must(t, l.Drive(ctx))
		wantEq(t, "state", taskState(t, e, id), "done")
		wantJSON(t, e, id, `{"by":"signal","value":"yes"}`)
		sig(t, id, 1, "", "yes", Duplicate)
		sig(t, id, 1, "", "no", Closed)
		sig(t, id, 5, "", "late", Closed)
	})
	t.Run("an old approval cannot satisfy a new wait", func(t *testing.T) {
		id := submit(t, "twice", map[string]bool{"twice": true})
		must(t, l.Drive(ctx))
		wantEq(t, "state", taskState(t, e, id), "sleeping")
		sig(t, id, 1, "", "first", Delivered)
		must(t, l.Drive(ctx))
		wantEq(t, "state on the second wait", taskState(t, e, id), "sleeping")
		wantEq(t, "phase", q[int](t, e, `SELECT phase FROM arclet_core.task WHERE id=$1`, id), 2)
		sig(t, id, 1, "", "first", Duplicate)
		sig(t, id, 1, "", "again", Closed)
		must(t, l.Drive(ctx))
		wantEq(t, "state after old signals", taskState(t, e, id), "sleeping")
		sig(t, id, 2, "", "second", Delivered)
		must(t, l.Drive(ctx))
		wantJSON(t, e, id, `{"by":"signal","value":"second"}`)
	})
	t.Run("not found", func(t *testing.T) { sig(t, 987654, 1, "", "x", NotFound) })
	t.Run("approval bound to the argument hash", func(t *testing.T) {
		id := submit(t, "bound", map[string]string{"bind": "h1"})
		must(t, l.Drive(ctx))
		wantEq(t, "state", taskState(t, e, id), "sleeping")
		sig(t, id, 1, "h2", "yes", Rejected)
		sig(t, id, 1, "", "yes", Rejected)
		wantEq(t, "state after wrong hashes", taskState(t, e, id), "sleeping")
		wantEq(t, "stored signals", q[int64](t, e, `SELECT count(*) FROM arclet_core.signal WHERE task_id=$1`, id), int64(0))
		sig(t, id, 1, "h1", "yes", Delivered)
		must(t, l.Drive(ctx))
		wantJSON(t, e, id, `{"by":"signal","value":"yes"}`)
	})
	t.Run("an early approval with the wrong hash is not consumed", func(t *testing.T) {
		id := submit(t, "early-bound", map[string]string{"bind": "h1"})
		sig(t, id, 1, "h2", "wrong", Stored)
		must(t, l.Drive(ctx))
		wantEq(t, "state", taskState(t, e, id), "sleeping")
		wantEq(t, "early wrong signal dropped by the wait", q[int64](t, e, `SELECT count(*) FROM arclet_core.signal WHERE task_id=$1`, id), int64(0))
		sig(t, id, 1, "h2", "wrong", Rejected) // the same resend is rejected, not a duplicate
		sig(t, id, 1, "h1", "right", Delivered)
		must(t, l.Drive(ctx))
		wantJSON(t, e, id, `{"by":"signal","value":"right"}`)
	})
	t.Run("wrong and right early approvals both arrive before the wait", func(t *testing.T) {
		id := submit(t, "early-both", map[string]string{"bind": "h1"})
		sig(t, id, 1, "h2", "wrong", Stored)
		sig(t, id, 1, "h1", "right", Stored)
		sig(t, id, 1, "h1", "right", Duplicate)
		must(t, l.Drive(ctx))
		wantEq(t, "state", taskState(t, e, id), "done")
		wantJSON(t, e, id, `{"by":"signal","value":"right"}`)
	})
	t.Run("Bound with an empty hash faults instead of matching an unbound early signal", func(t *testing.T) {
		id := submit(t, "bound-empty", map[string]bool{"bind_empty": true})
		sig(t, id, 1, "", "unbound", Stored)
		must(t, l.Drive(ctx))
		wantEq(t, "state", taskState(t, e, id), "done")
		wantJSON(t, e, id, `{"error":"bound wait with an empty hash"}`)
	})
	t.Run("an early approval with the right hash is consumed", func(t *testing.T) {
		id := submit(t, "early-good", map[string]string{"bind": "h1"})
		sig(t, id, 1, "h1", "ok", Stored)
		must(t, l.Drive(ctx))
		wantJSON(t, e, id, `{"by":"signal","value":"ok"}`)
	})
}

func TestTimeoutRacesSignal(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	setup := func(t *testing.T, session string) (*Engine, *Lease, int64) {
		t.Helper()
		e := newEngine(t, dsn, "a", fastLimits())
		e.Handlers["approve"] = approveHandler
		must(t, e.CreateSession(ctx, session))
		until := time.Now().Add(300 * time.Millisecond).UnixMilli()
		id, err := e.Submit(ctx, session, "r", "approve", map[string]int64{"until_ms": until})
		must(t, err)
		l, err := e.Acquire(ctx, session)
		must(t, err)
		must(t, l.Drive(ctx))
		wantEq(t, "state before the race", taskState(t, e, id), "sleeping")
		waitFor(t, "the wake time to pass", 2*time.Second, func() bool {
			return q[bool](t, e, `SELECT wake_at <= clock_timestamp() FROM arclet_core.task WHERE id=$1`, id)
		})
		return e, l, id
	}
	signal := func(t *testing.T, e *Engine, session string, id int64) chan SignalStatus {
		out := make(chan SignalStatus, 1)
		go func() {
			st, err := e.Signal(ctx, session, "r", "test", id, 1, "approve", "", "sig")
			check(t, err)
			out <- st
		}()
		return out
	}

	t.Run("signal locks the task first", func(t *testing.T) {
		e, l, id := setup(t, "signal-first")
		inLock, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		e.afterSignalLock = func() { once.Do(func() { close(inLock); <-release }) }
		st := signal(t, e, l.Session, id)
		<-inLock
		drive := make(chan error, 1)
		go func() { drive <- l.Drive(ctx) }()
		waitFor(t, "pick to wait on the task row", 5*time.Second, func() bool { return pgWaitingN(t, e, "wake_at <= clock_timestamp()") > 0 })
		close(release)
		wantEq(t, "signal status", <-st, Delivered)
		must(t, <-drive)
		wantJSON(t, e, id, `{"by":"signal","value":"sig"}`)
	})
	t.Run("timeout locks the task first", func(t *testing.T) {
		e, l, id := setup(t, "timeout-first")
		inLock, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		e.afterPickLock = func() { once.Do(func() { close(inLock); <-release }) }
		drive := make(chan error, 1)
		go func() { drive <- l.Drive(ctx) }()
		<-inLock
		st := signal(t, e, l.Session, id)
		waitFor(t, "the signal to wait on the task row", 5*time.Second, func() bool { return pgWaitingN(t, e, "wait_signal, wait_bind FROM arclet_core.task") > 0 })
		close(release)
		must(t, <-drive)
		wantEq(t, "signal status", <-st, Closed)
		wantJSON(t, e, id, `{"by":"timeout","value":null}`)
	})
}

// ---- leases -------------------------------------------------------------------

func TestLeaseFence(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	noop := func(pgx.Tx) error { return nil }
	// queuedBeforeExpiry proves the scenario: a transaction is waiting on the
	// lease row while the lease is still valid.
	queuedBeforeExpiry := func(t *testing.T, e *Engine, session, sqlMarker string) {
		t.Helper()
		waitFor(t, "a transaction to wait on the lease row", 5*time.Second, func() bool { return pgWaitingN(t, e, sqlMarker) > 0 })
		if expired(t, e, session)() {
			t.Fatal("the lease had already expired when the wait was observed; the scenario did not happen")
		}
	}

	t.Run("fence after expiry fails", func(t *testing.T) {
		a := newEngine(t, dsn, "a", short(300*time.Millisecond))
		must(t, a.CreateSession(ctx, "exp"))
		l, err := a.Acquire(ctx, "exp")
		must(t, err)
		must(t, l.Commit(ctx, noop))
		waitFor(t, "lease expiry", 2*time.Second, expired(t, a, "exp"))
		if err := l.Commit(ctx, writeMarker("m-exp")); !errors.Is(err, ErrFenced) {
			t.Fatalf("commit after expiry: %v", err)
		}
		if visible(t, a, "m-exp") {
			t.Fatal("fenced commit is visible")
		}
	})

	t.Run("commit queued before expiry and granted after it is rejected", func(t *testing.T) {
		a := newEngine(t, dsn, "a", short(time.Second))
		must(t, a.CreateSession(ctx, "c-wait"))
		l, err := a.Acquire(ctx, "c-wait")
		must(t, err)
		unblock := blocker(t, a, "c-wait", "UPDATE")
		done := make(chan error, 1)
		go func() { done <- l.Commit(ctx, writeMarker("m-wait")) }()
		queuedBeforeExpiry(t, a, "c-wait", "FOR SHARE")
		waitFor(t, "lease expiry", 3*time.Second, expired(t, a, "c-wait"))
		unblock()
		if err := <-done; !errors.Is(err, ErrFenced) {
			t.Fatalf("commit that waited across expiry: err = %v, want fenced", err)
		}
		if visible(t, a, "m-wait") {
			t.Fatal("fenced commit is visible")
		}
	})

	t.Run("renewal queued before expiry and granted after it is rejected", func(t *testing.T) {
		a := newEngine(t, dsn, "a", short(time.Second))
		must(t, a.CreateSession(ctx, "r-wait"))
		l, err := a.Acquire(ctx, "r-wait")
		must(t, err)
		unblock := blocker(t, a, "r-wait", "UPDATE")
		done := make(chan error, 1)
		go func() { done <- l.renew(ctx) }()
		queuedBeforeExpiry(t, a, "r-wait", "FOR UPDATE")
		waitFor(t, "lease expiry", 3*time.Second, expired(t, a, "r-wait"))
		unblock()
		if err := <-done; !errors.Is(err, ErrFenced) {
			t.Fatalf("renewal that waited across expiry: err = %v, want fenced", err)
		}
		if !expired(t, a, "r-wait")() {
			t.Fatal("rejected renewal extended the lease")
		}
	})

	t.Run("acquire queued before expiry succeeds after it", func(t *testing.T) {
		a, b := newEngine(t, dsn, "a", short(time.Second)), newEngine(t, dsn, "b", short(time.Second))
		must(t, a.CreateSession(ctx, "a-wait"))
		la, err := a.Acquire(ctx, "a-wait")
		must(t, err)
		unblock := blocker(t, a, "a-wait", "SHARE")
		got := make(chan error, 1)
		var lb *Lease
		go func() {
			var err error
			lb, err = b.Acquire(ctx, "a-wait")
			got <- err
		}()
		queuedBeforeExpiry(t, a, "a-wait", "FOR UPDATE")
		waitFor(t, "lease expiry", 3*time.Second, expired(t, a, "a-wait"))
		unblock()
		must(t, <-got) // with a pre-lock expiry check this returns ErrLeaseHeld
		wantEq(t, "generation", lb.Gen, la.Gen+1)
		wantEq(t, "owner", q[string](t, a, `SELECT runtime_id FROM arclet_core.lease WHERE session_id='a-wait'`), "b")
	})

	t.Run("stale generation of the same runtime is fenced; its delayed release changes nothing", func(t *testing.T) {
		a := newEngine(t, dsn, "a", fastLimits())
		must(t, a.CreateSession(ctx, "gen"))
		l1, err := a.Acquire(ctx, "gen")
		must(t, err)
		expire(t, a, "gen")
		l2, err := a.Acquire(ctx, "gen") // same runtime id, fresh expiry: only the generation differs
		must(t, err)
		if err := l1.Commit(ctx, writeMarker("m-gen")); !errors.Is(err, ErrFenced) {
			t.Fatalf("stale generation commit: %v", err)
		}
		if visible(t, a, "m-gen") {
			t.Fatal("fenced commit is visible")
		}
		must(t, l1.Release(ctx))
		wantEq(t, "owner", q[string](t, a, `SELECT runtime_id FROM arclet_core.lease WHERE session_id='gen'`), "a")
		wantEq(t, "generation", q[int64](t, a, `SELECT generation FROM arclet_core.lease WHERE session_id='gen'`), l2.Gen)
		must(t, l2.Commit(ctx, noop))
	})

	t.Run("acquire needs an existing lease row", func(t *testing.T) {
		a := newEngine(t, dsn, "a", fastLimits())
		if _, err := a.Acquire(ctx, "no-such-session"); !errors.Is(err, ErrNoSession) {
			t.Fatalf("err = %v, want ErrNoSession", err)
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
		took := time.Since(start)
		var pe *pgconn.PgError
		if !(errors.As(err, &pe) && pe.Code == "25P04") && !strings.Contains(fmt.Sprint(err), "transaction timeout") {
			t.Fatalf("err = %v, want transaction_timeout", err)
		}
		if took > 1500*time.Millisecond {
			t.Fatalf("cut after %v, limit 500ms", took)
		}
		b := newEngine(t, dsn, "b", fastLimits())
		tx, err := b.Pool.Begin(ctx)
		must(t, err)
		_, err = tx.Exec(ctx, `SELECT 1 FROM arclet_core.lease WHERE session_id='tt' FOR UPDATE NOWAIT`)
		must(t, err)
		tx.Rollback(ctx)
		t.Logf("held transaction cut after %v (limit 500ms); lease row free", took.Round(time.Millisecond))
	})
}

func TestLeaseLockOrders(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()

	t.Run("a commit holding the fence makes the takeover wait for its COMMIT", func(t *testing.T) {
		a, b := newEngine(t, dsn, "a", short(500*time.Millisecond)), newEngine(t, dsn, "b", short(500*time.Millisecond))
		must(t, a.CreateSession(ctx, "c1"))
		la, err := a.Acquire(ctx, "c1")
		must(t, err)
		inFn, finish := make(chan struct{}), make(chan struct{})
		commitErr := make(chan error, 1)
		go func() {
			commitErr <- la.Commit(ctx, func(tx pgx.Tx) error {
				if err := writeMarker("c1-old")(tx); err != nil {
					return err
				}
				close(inFn)
				<-finish
				return nil
			})
		}()
		<-inFn
		waitFor(t, "lease expiry", 3*time.Second, expired(t, a, "c1"))
		got := make(chan error, 1)
		var lb *Lease
		go func() {
			var err error
			lb, err = b.Acquire(ctx, "c1")
			got <- err
		}()
		waitFor(t, "the takeover to wait on the old commit", 5*time.Second, func() bool { return pgWaitingN(t, a, "FOR UPDATE") > 0 })
		select {
		case err := <-got:
			t.Fatalf("takeover finished while the old commit held the fence: %v", err)
		default:
		}
		close(finish)
		must(t, <-commitErr)
		must(t, <-got)
		if !visible(t, a, "c1-old") {
			t.Fatal("the old owner's commit is not visible")
		}
		wantEq(t, "generation", lb.Gen, la.Gen+1)
		if err := la.Commit(ctx, writeMarker("c1-late")); !errors.Is(err, ErrFenced) {
			t.Fatalf("late commit after takeover: %v", err)
		}
		if visible(t, a, "c1-late") {
			t.Fatal("late commit is visible")
		}
	})

	t.Run("a takeover holding the row fences the queued commit by generation", func(t *testing.T) {
		a := newEngine(t, dsn, "a", short(500*time.Millisecond))
		must(t, a.CreateSession(ctx, "c2"))
		l1, err := a.Acquire(ctx, "c2")
		must(t, err)
		waitFor(t, "lease expiry", 3*time.Second, expired(t, a, "c2"))
		inLock, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		a.afterLock = func() { once.Do(func() { close(inLock); <-release }) }
		got := make(chan error, 1)
		var l2 *Lease
		go func() {
			var err error
			l2, err = a.Acquire(ctx, "c2") // same runtime: owner and fresh expiry will match l1
			got <- err
		}()
		<-inLock
		commitErr := make(chan error, 1)
		go func() { commitErr <- l1.Commit(ctx, writeMarker("c2-old")) }()
		waitFor(t, "the old commit to wait on the takeover", 5*time.Second, func() bool { return pgWaitingN(t, a, "FOR SHARE") > 0 })
		close(release)
		must(t, <-got)
		if err := <-commitErr; !errors.Is(err, ErrFenced) {
			t.Fatalf("commit queued behind a takeover: %v", err)
		}
		if visible(t, a, "c2-old") {
			t.Fatal("fenced commit is visible")
		}
		wantEq(t, "new generation", l2.Gen, l1.Gen+1)
		if expired(t, a, "c2")() {
			t.Fatal("expected a fresh expiry, so that only the generation fenced the commit")
		}
	})
}

// ---- self-fencing -------------------------------------------------------------

type fenceRig struct {
	e        *Engine
	rec      *recorder
	l        *Lease
	acquired time.Time
	toolEnd  chan time.Time
	drive    chan error
}

func startFenceRig(t *testing.T, dsn, session string, lim Limits) *fenceRig {
	t.Helper()
	ctx := context.Background()
	e := newEngine(t, dsn, "a", lim)
	e.noRenew = false
	r := &fenceRig{e: e, rec: &recorder{}, toolEnd: make(chan time.Time, 1), drive: make(chan error, 1)}
	e.trace = r.rec.add
	started := make(chan struct{})
	e.Tools["sleeper"] = Tool{Version: 1, Run: func(ctx context.Context, _ json.RawMessage, _ string) (any, error) {
		cmd := exec.CommandContext(ctx, "sleep", "30")
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		close(started)
		err := cmd.Wait()
		r.toolEnd <- time.Now()
		return nil, err
	}}
	must(t, e.CreateSession(ctx, session))
	_, err := e.Submit(ctx, session, "r", "tool", map[string]any{"tool": "sleeper"})
	must(t, err)
	r.acquired = time.Now()
	r.l, err = e.Acquire(ctx, session)
	must(t, err)
	go func() { r.drive <- r.l.Drive(ctx) }()
	<-started
	return r
}

func (r *fenceRig) assertToolKilled(t *testing.T, fence time.Time) time.Duration {
	t.Helper()
	select {
	case end := <-r.toolEnd:
		return end.Sub(fence)
	case <-time.After(2 * time.Second):
		t.Fatal("tool process still running 2 s after self-fencing")
		return 0
	}
}

func TestSelfFence(t *testing.T) {
	dsn := newDB(t)

	t.Run("renewals keep the lease", func(t *testing.T) {
		// A renewal must finish within ttl/6 of its tick (ttl/2 - ttl/3); 250 ms
		// survives a slow shared CI runner, where 100 ms did not.
		r := startFenceRig(t, dsn, "ok", short(1500*time.Millisecond))
		time.Sleep(3 * time.Second)
		if n := len(r.rec.all("self-fence")); n != 0 {
			t.Fatalf("self-fenced %d times with healthy renewals", n)
		}
		if n := len(r.rec.all("renewed")); n < 4 {
			t.Fatalf("%d renewals in 3 s at ttl/3 = 500 ms", n)
		}
		select {
		case <-r.toolEnd:
			t.Fatal("tool stopped while the lease was healthy")
		default:
		}
		must(t, r.l.Release(context.Background()))
		r.assertToolKilled(t, time.Now())
	})

	t.Run("one failed renewal fences at once", func(t *testing.T) {
		lim := short(6 * time.Second) // renew at 2 s, ttl/2 = 3 s
		lim.LockTimeout = 150 * time.Millisecond
		r := startFenceRig(t, dsn, "fail-once", lim)
		time.Sleep(time.Until(r.acquired.Add(1500 * time.Millisecond)))
		unblock := blocker(t, r.e, "fail-once", "UPDATE")
		fence := r.rec.wait(t, "self-fence", r.acquired, 4*time.Second)
		unblock() // storage recovers right away; the fence must stand
		starts := r.rec.all("renew-start")
		wantEq(t, "renewals started before the fence", len(starts), 1)
		if d := fence.at.Sub(starts[0].at); d < 150*time.Millisecond || d > 700*time.Millisecond {
			t.Fatalf("fenced %v after the renewal started, want lock_timeout (150 ms) + overhead", d)
		}
		if !fence.at.Before(r.acquired.Add(3 * time.Second)) {
			t.Fatal("fenced only at ttl/2, not on the failed renewal")
		}
		kill := r.assertToolKilled(t, fence.at)
		err := <-r.drive
		if err == nil || !strings.Contains(err.Error(), "lease renewal failed") {
			t.Fatalf("Drive returned %v", err)
		}
		if r.l.Ctx().Err() == nil {
			t.Fatal("lease context not cancelled")
		}
		t.Logf("renewal failed at +%v; fenced %v after it started; tool killed %v after the fence",
			starts[0].at.Sub(r.acquired).Round(time.Millisecond), fence.at.Sub(starts[0].at).Round(time.Millisecond), kill.Round(time.Millisecond))
	})

	t.Run("a renewal hanging past ttl/2 fences at ttl/2", func(t *testing.T) {
		lim := short(3 * time.Second) // renew at 1 s, ttl/2 = 1.5 s
		lim.LockTimeout = 5 * time.Second
		r := startFenceRig(t, dsn, "hang", lim)
		time.Sleep(time.Until(r.acquired.Add(500 * time.Millisecond)))
		unblock := blocker(t, r.e, "hang", "UPDATE")
		fence := r.rec.wait(t, "self-fence", r.acquired, 4*time.Second)
		at := fence.at.Sub(r.acquired)
		if at < 1500*time.Millisecond || at > 1800*time.Millisecond {
			t.Fatalf("fenced at +%v, want ttl/2 = 1.5 s", at)
		}
		wantEq(t, "renewals started", len(r.rec.all("renew-start")), 1)
		kill := r.assertToolKilled(t, fence.at)
		unblock() // the hung renewal may now complete; it must not revive the lease
		time.Sleep(300 * time.Millisecond)
		for _, ev := range r.rec.all("renewed") {
			if ev.at.After(fence.at) {
				t.Fatal("renewed after self-fencing")
			}
		}
		err := <-r.drive
		if err == nil || !strings.Contains(err.Error(), "ttl/2") {
			t.Fatalf("Drive returned %v", err)
		}
		t.Logf("renewal hung from +1 s; fenced at +%v; tool killed %v after the fence", at.Round(time.Millisecond), kill.Round(time.Millisecond))
	})
}

// ---- attempts and the crash limit ------------------------------------------------

func TestAttemptsReconcile(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()

	t.Run("live partitioned old owner", func(t *testing.T) {
		a, b := newEngine(t, dsn, "a", fastLimits()), newEngine(t, dsn, "b", fastLimits())
		started, unblock := make(chan struct{}), make(chan struct{})
		a.Handlers["work"] = func(ctx context.Context, s Step) (Outcome, error) { close(started); <-unblock; return Done("a"), nil }
		b.Handlers["work"] = func(ctx context.Context, s Step) (Outcome, error) { return Done("b"), nil }
		must(t, a.CreateSession(ctx, "p"))
		id, err := a.Submit(ctx, "p", "r", "work", nil)
		must(t, err)
		la, err := a.Acquire(ctx, "p")
		must(t, err)
		driveErr := make(chan error, 1)
		go func() { driveErr <- la.Drive(ctx) }()
		<-started
		wantEq(t, "attempts while running", attempts(t, a, id), "running")
		expire(t, a, "p")
		lb, err := b.Acquire(ctx, "p")
		must(t, err)
		wantEq(t, "attempts after takeover", attempts(t, a, id), "interrupted")
		wantEq(t, "crash count after takeover", crashes(t, a, id), 1)
		close(unblock) // the old owner is still alive and tries to commit its result
		if err := <-driveErr; !errors.Is(err, ErrFenced) {
			t.Fatalf("old owner's result commit: %v, want fenced", err)
		}
		wantEq(t, "attempts after the old owner's commit", attempts(t, a, id), "interrupted")
		wantEq(t, "crash count", crashes(t, a, id), 1)
		must(t, lb.Drive(ctx))
		wantEq(t, "attempts", attempts(t, a, id), "interrupted,done")
		wantJSON(t, a, id, `"b"`)
	})

	t.Run("same runtime reacquiring closes its attempt once", func(t *testing.T) {
		a := newEngine(t, dsn, "a", fastLimits())
		started := make(chan struct{}, 1)
		a.Handlers["work"] = func(ctx context.Context, s Step) (Outcome, error) {
			started <- struct{}{}
			<-ctx.Done()
			return Done(nil), nil
		}
		must(t, a.CreateSession(ctx, "r"))
		id, err := a.Submit(ctx, "r", "r", "work", nil)
		must(t, err)
		l1, err := a.Acquire(ctx, "r")
		must(t, err)
		dctx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- l1.Drive(dctx) }()
		<-started
		cancel()
		<-done
		wantEq(t, "attempts", attempts(t, a, id), "running")
		for i := 1; i <= 2; i++ {
			expire(t, a, "r")
			_, err = a.Acquire(ctx, "r")
			must(t, err)
			wantEq(t, fmt.Sprintf("attempts after reacquisition %d", i), attempts(t, a, id), "interrupted")
			wantEq(t, fmt.Sprintf("crash count after reacquisition %d", i), crashes(t, a, id), 1)
		}
	})
}

func TestCrashLimit(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "a", fastLimits())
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
		return Done(map[string]any{"by": s.WaitResult, "child": s.SignalValue}), nil
	}
	must(t, e.CreateSession(ctx, "s"))
	pid, err := e.Submit(ctx, "s", "r", "parent", nil)
	must(t, err)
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
	wantEq(t, "handler runs", runs.Load(), int32(5))
	cid := q[int64](t, e, `SELECT id FROM arclet_core.task WHERE parent_id=$1`, pid)
	wantEq(t, "child state", taskState(t, e, cid), "faulted")
	wantEq(t, "child attempts", attempts(t, e, cid), "interrupted,interrupted,interrupted,interrupted,interrupted")
	wantJSON(t, e, cid, `{"error":"restart_limit"}`)
	wantEq(t, "parent state", taskState(t, e, pid), "done")
	wantJSON(t, e, pid, `{"by":"child","child":{"error":"restart_limit"}}`)
}

// ---- drain --------------------------------------------------------------------

func TestDrain(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()

	t.Run("a drain requested while pick waits on a row starts nothing", func(t *testing.T) {
		e := newEngine(t, dsn, "a", fastLimits())
		var ran atomic.Int32
		e.Tools["t"] = Tool{Version: 1, Run: func(context.Context, json.RawMessage, string) (any, error) { ran.Add(1); return "ok", nil }}
		must(t, e.CreateSession(ctx, "d1"))
		id, err := e.Submit(ctx, "d1", "r", "tool", map[string]any{"tool": "t"})
		must(t, err)
		l, err := e.Acquire(ctx, "d1")
		must(t, err)
		release := sqlBlocker(t, e, `SELECT 1 FROM arclet_core.task WHERE id=$1 FOR UPDATE`, id)
		drive := make(chan error, 1)
		go func() { drive <- l.Drive(ctx) }()
		waitFor(t, "pick to wait on the task row", 5*time.Second, func() bool { return pgWaitingN(t, e, "wake_at <= clock_timestamp()") > 0 })
		l.Drain()
		release()
		must(t, <-drive)
		wantEq(t, "tool runs", ran.Load(), int32(0))
		wantEq(t, "attempts", attempts(t, e, id), "")
		wantEq(t, "state", taskState(t, e, id), "ready")
	})

	t.Run("drain mid-stream flushes the tail, keeps the crash count, then resumes", func(t *testing.T) {
		e := newEngine(t, dsn, "a", fastLimits())
		rec := &recorder{}
		e.trace = rec.add
		e.Model = &fakeModel{open: func(n int) io.ReadCloser {
			if n == 1 { // 8 KiB (checkpointed), then a 1,000-byte tail, then nothing
				return &scripted{chunks: []int{8 << 10, 1000}}
			}
			return &stream{chunk: 1000, total: 3000}
		}}
		must(t, e.CreateSession(ctx, "d2"))
		id, err := e.Submit(ctx, "d2", "r", "model", json.RawMessage(`{"messages":[{"role":"user","content":"fixture"}]}`))
		must(t, err)
		_, err = e.Pool.Exec(ctx, `UPDATE arclet_core.task SET crash_count = 2 WHERE id=$1`, id)
		must(t, err)
		l, err := e.Acquire(ctx, "d2")
		must(t, err)
		drive := make(chan error, 1)
		go func() { drive <- l.Drive(ctx) }()
		first := rec.wait(t, "commit", time.Time{}, 5*time.Second)
		wantEq(t, "first checkpoint bytes", first.n, 8<<10)
		// The tail is read while the first checkpoint commits or just after it;
		// either way it is buffered and not yet checkpointed (4 KiB / 1 s not reached).
		waitFor(t, "the tail to be buffered", 5*time.Second, func() bool {
			for _, ev := range rec.all("buf") {
				if ev.n == 8<<10+1000 || (ev.n == 1000 && !ev.at.Before(first.at)) {
					return true
				}
			}
			return false
		})
		l.Drain()
		must(t, <-drive)
		drained := rec.all("drained")
		wantEq(t, "drain events", len(drained), 1)
		wantEq(t, "bytes flushed by the drain", drained[0].n, 1000)
		live := q[string](t, e, `SELECT text FROM arclet_core.live WHERE task_id=$1 AND attempt_no=1`, id)
		wantEq(t, "persisted partial bytes", len(live), 8<<10+1000)
		wantEq(t, "attempts after drain", attempts(t, e, id), "drained")
		wantEq(t, "crash count after drain", crashes(t, e, id), 2)
		wantEq(t, "state after drain", taskState(t, e, id), "ready")
		must(t, l.Release(ctx))
		l2, err := e.Acquire(ctx, "d2")
		must(t, err)
		must(t, l2.Drive(ctx))
		wantEq(t, "attempts", attempts(t, e, id), "drained,done")
		wantEq(t, "crash count", crashes(t, e, id), 2)
		wantEq(t, "entries", q[string](t, e, `SELECT string_agg(kind || ':' || attempt_no, ',' ORDER BY id) FROM arclet_core.entry WHERE task_id=$1`, id), "aborted:1,answer:2")
		wantEq(t, "aborted text = drained partial", q[string](t, e, `SELECT body->>'text' FROM arclet_core.entry WHERE task_id=$1 AND kind='aborted'`, id), live)
	})
}

// scripted yields the given chunk sizes, then blocks until the call is cancelled.
type scripted struct {
	chunks []int
	ctx    context.Context
}

func (s *scripted) Read(p []byte) (int, error) {
	if len(s.chunks) == 0 {
		<-s.ctx.Done()
		return 0, s.ctx.Err()
	}
	n := min(s.chunks[0], len(p))
	s.chunks = s.chunks[1:]
	for i := range p[:n] {
		p[i] = 'x'
	}
	return n, nil
}

func (s *scripted) Close() error { return nil }

// ---- tool replay --------------------------------------------------------------

func TestReplay(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	compat1 := func(v int) bool { return v == 1 }
	cases := []struct {
		name      string
		before    Tool
		after     *Tool // nil: the tool no longer exists
		wantRerun bool
	}{
		{"safe tool reruns", Tool{Version: 1, Replay: "safe"}, &Tool{Version: 1, Replay: "safe"}, true},
		{"unsafe tool returns interrupted", Tool{Version: 1}, &Tool{Version: 1}, false},
		{"unsafe then safe", Tool{Version: 1}, &Tool{Version: 1, Replay: "safe"}, false},
		{"safe then unsafe", Tool{Version: 1, Replay: "safe"}, &Tool{Version: 1}, false},
		{"version change without declared compatibility", Tool{Version: 1, Replay: "safe"}, &Tool{Version: 2, Replay: "safe"}, false},
		{"declared compatible, safe both times", Tool{Version: 1, Replay: "safe"}, &Tool{Version: 2, Replay: "safe", CompatibleWith: compat1}, true},
		{"tool removed", Tool{Version: 1, Replay: "safe"}, nil, false},
		{"HTTP MCP safe tool never reruns", Tool{Version: 1, Replay: "safe", MCPNoReplay: true}, &Tool{Version: 1, Replay: "safe", MCPNoReplay: true}, false},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			session := fmt.Sprintf("rp%d", i)
			var mu sync.Mutex
			var calls []string
			effects := map[string]bool{} // the tool's effect, keyed by operation key
			run := func(_ context.Context, _ json.RawMessage, key string) (any, error) {
				mu.Lock()
				defer mu.Unlock()
				calls = append(calls, key)
				effects[key] = true
				return "ran", nil
			}
			a, b := newEngine(t, dsn, "a", fastLimits()), newEngine(t, dsn, "b", fastLimits())
			before := c.before
			before.Run = run
			a.Tools["t"] = before
			if c.after != nil {
				after := *c.after
				after.Run = run
				b.Tools["t"] = after
			}
			ran, proceed := make(chan struct{}), make(chan struct{})
			a.afterTool = func() { close(ran); <-proceed }
			must(t, a.CreateSession(ctx, session))
			id, err := a.Submit(ctx, session, "r", "tool", map[string]any{"tool": "t"})
			must(t, err)
			key := fmt.Sprintf("%s:%d", session, id)
			la, err := a.Acquire(ctx, session)
			must(t, err)
			dctx, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- la.Drive(dctx) }()
			<-ran    // the effect happened
			cancel() // and its result commit is lost
			close(proceed)
			<-done
			wantEq(t, "attempts after the lost result", attempts(t, a, id), "running")
			expire(t, a, session)
			lb, err := b.Acquire(ctx, session)
			must(t, err)
			must(t, lb.Drive(ctx))
			wantEq(t, "attempts", attempts(t, b, id), "interrupted,done")
			wantEq(t, "crash count", crashes(t, b, id), 1)
			mu.Lock()
			defer mu.Unlock()
			wantEq(t, "first operation key", calls[0], key)
			if c.wantRerun {
				wantEq(t, "invocations", len(calls), 2)
				wantEq(t, "rerun operation key", calls[1], key)
				wantJSON(t, b, id, `"ran"`)
			} else {
				wantEq(t, "invocations", len(calls), 1)
				wantJSON(t, b, id, interruptedJSON)
			}
			wantEq(t, "distinct keyed effects", len(effects), 1)
		})
	}
}

// ---- streaming ----------------------------------------------------------------

type fakeModel struct {
	opens    atomic.Int32
	mu       sync.Mutex
	openAt   []time.Time
	cancelAt []time.Time
	open     func(n int) io.ReadCloser
}

func (m *fakeModel) Open(ctx context.Context, _ json.RawMessage) (io.ReadCloser, error) {
	n := int(m.opens.Add(1))
	m.mu.Lock()
	m.openAt = append(m.openAt, time.Now())
	m.mu.Unlock()
	go func() {
		<-ctx.Done()
		m.mu.Lock()
		m.cancelAt = append(m.cancelAt, time.Now())
		m.mu.Unlock()
	}()
	rc := m.open(n)
	switch s := rc.(type) {
	case *stream:
		s.ctx = ctx
	case *scripted:
		s.ctx = ctx
	}
	return rc, nil
}

func (m *fakeModel) times() (open, cancel []time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]time.Time(nil), m.openAt...), append([]time.Time(nil), m.cancelAt...)
}

// stream yields chunk bytes every interval. total < 0: endless. hang: after
// total bytes, block until the call is cancelled instead of returning EOF.
type stream struct {
	chunk  int
	every  time.Duration
	total  int
	hang   bool
	sent   int
	ctx    context.Context
	reqs   *atomic.Int64 // read requests
	maxReq *atomic.Int64 // largest requested buffer
}

func (s *stream) Read(p []byte) (int, error) {
	if s.reqs != nil {
		s.reqs.Add(1)
	}
	if s.maxReq != nil {
		for old := s.maxReq.Load(); int64(len(p)) > old && !s.maxReq.CompareAndSwap(old, int64(len(p))); old = s.maxReq.Load() {
		}
	}
	if s.total >= 0 && s.sent >= s.total {
		if s.hang {
			<-s.ctx.Done()
			return 0, s.ctx.Err()
		}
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
	return n, nil
}

func (s *stream) Close() error { return nil }

func TestStreamThresholds(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	// gatedRun starts a model call whose checkpoint commits wait on gate.
	gatedRun := func(t *testing.T, session string, s *stream) (*Engine, *recorder, *Lease, chan struct{}, chan error) {
		t.Helper()
		e := newEngine(t, dsn, "a", fastLimits()) // default limits
		rec := &recorder{}
		e.trace = rec.add
		gate := make(chan struct{})
		e.beforeCheckpoint = func() { <-gate }
		e.Model = &fakeModel{open: func(int) io.ReadCloser { return s }}
		must(t, e.CreateSession(ctx, session))
		_, err := e.Submit(ctx, session, "r", "model", json.RawMessage(`{"messages":[{"role":"user","content":"fixture"}]}`))
		must(t, err)
		l, err := e.Acquire(ctx, session)
		must(t, err)
		drive := make(chan error, 1)
		go func() { drive <- l.Drive(ctx) }()
		return e, rec, l, gate, drive
	}
	noReadsAfter := func(t *testing.T, rec *recorder, at time.Time) {
		t.Helper()
		for _, ev := range rec.all("read") {
			if ev.at.After(at) {
				t.Fatalf("read requested %v after reading stopped", ev.at.Sub(at))
			}
		}
	}

	t.Run("size: reads stop at exactly 64 KiB", func(t *testing.T) {
		var reqs, maxReq atomic.Int64
		_, rec, l, gate, drive := gatedRun(t, "size", &stream{chunk: 16 << 10, every: 2 * time.Millisecond, total: -1, reqs: &reqs, maxReq: &maxReq})
		stop := rec.wait(t, "stop", time.Time{}, 5*time.Second)
		wantEq(t, "uncommitted bytes at the stop", stop.n, 64<<10)
		time.Sleep(500 * time.Millisecond)
		noReadsAfter(t, rec, stop.at)
		wantEq(t, "provider reads", reqs.Load(), int64(4))
		wantEq(t, "largest read buffer", maxReq.Load(), int64(64<<10))
		opened := time.Now()
		close(gate)
		rec.wait(t, "read", opened, 5*time.Second) // reading resumes once a checkpoint commits
		l.Drain()
		must(t, <-drive)
	})

	t.Run("ceiling: a chunk may overshoot, the buffer stays under 128 KiB", func(t *testing.T) {
		var reqs, maxReq atomic.Int64
		_, rec, l, gate, drive := gatedRun(t, "ceiling", &stream{chunk: 60 << 10, every: 2 * time.Millisecond, total: -1, reqs: &reqs, maxReq: &maxReq})
		stop := rec.wait(t, "stop", time.Time{}, 5*time.Second)
		wantEq(t, "uncommitted bytes at the stop", stop.n, 120<<10)
		time.Sleep(500 * time.Millisecond)
		noReadsAfter(t, rec, stop.at)
		wantEq(t, "provider reads", reqs.Load(), int64(2))
		wantEq(t, "largest read buffer", maxReq.Load(), int64(64<<10))
		for _, ev := range rec.all("buf") {
			if ev.n > 128<<10 {
				t.Fatalf("uncommitted buffer reached %d bytes", ev.n)
			}
		}
		close(gate)
		l.Drain()
		must(t, <-drive)
	})

	t.Run("age: reads stop 5 s after the oldest uncommitted byte", func(t *testing.T) {
		e, rec, _, gate, drive := gatedRun(t, "age", &stream{chunk: 100, every: 100 * time.Millisecond, total: 6000})
		stop := rec.wait(t, "stop", time.Time{}, 10*time.Second)
		age := rec.all("stop-age-ms")[0].n
		if age < 5000 || age > 5200 {
			t.Fatalf("stopped when the oldest uncommitted byte was %d ms old, want 5000", age)
		}
		if stop.n >= 64<<10 {
			t.Fatalf("stopped on size (%d bytes)", stop.n)
		}
		time.Sleep(time.Second)
		noReadsAfter(t, rec, stop.at)
		close(gate)
		must(t, <-drive)
		wantEq(t, "answer bytes", q[int](t, e, `SELECT length(body->>'text') FROM arclet_core.entry WHERE kind='answer'`), 6000)
		t.Logf("stopped reading with %d bytes buffered, oldest %d ms old", stop.n, age)
	})
}

func TestStreamCancelDeadline(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "a", fastLimits()) // default limits: cancel 10 s after reading stopped
	rec := &recorder{}
	e.trace = rec.add
	gate := make(chan struct{})
	e.beforeCheckpoint = func() { <-gate }
	m := &fakeModel{open: func(n int) io.ReadCloser {
		if n == 1 {
			return &stream{chunk: 16 << 10, every: 2 * time.Millisecond, total: -1}
		}
		return &stream{chunk: 1000, total: 3000}
	}}
	e.Model = m
	must(t, e.CreateSession(ctx, "s"))
	id, err := e.Submit(ctx, "s", "r", "model", json.RawMessage(`{"messages":[{"role":"user","content":"fixture"}]}`))
	must(t, err)
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	drive := make(chan error, 1)
	go func() { drive <- l.Drive(ctx) }()

	stop := rec.wait(t, "stop", time.Time{}, 5*time.Second) // 64 KiB; the 16 KiB checkpoint is held at the gate
	time.Sleep(time.Until(stop.at.Add(9500 * time.Millisecond)))
	unblock := blocker(t, e, "s", "UPDATE")
	time.Sleep(time.Until(stop.at.Add(9900 * time.Millisecond)))
	close(gate) // the checkpoint starts just before the deadline...
	waitFor(t, "the checkpoint to wait on the lease row", 2*time.Second, func() bool { return pgWaitingN(t, e, "FOR SHARE") > 0 })
	time.Sleep(time.Until(stop.at.Add(10300 * time.Millisecond)))
	storageBack := time.Now()
	unblock() // ...and commits after it
	must(t, <-drive)

	cancel := rec.all("cancel")
	wantEq(t, "cancellations", len(cancel), 1)
	if d := cancel[0].at.Sub(stop.at); d < 10*time.Second || d > 10*time.Second+150*time.Millisecond {
		t.Fatalf("cancelled %v after reading stopped, want 10 s", d)
	}
	opens, cancels := m.times()
	if d := cancels[0].Sub(stop.at); d < 10*time.Second || d > 10*time.Second+150*time.Millisecond {
		t.Fatalf("the provider saw the cancel %v after reading stopped, want 10 s", d)
	}
	wantEq(t, "opens", len(opens), 2)
	interrupted := rec.wait(t, "interrupted", time.Time{}, time.Second)
	if !opens[1].After(storageBack) || !opens[1].After(interrupted.at) {
		t.Fatal("the retry opened before storage accepted a commit")
	}
	wantEq(t, "attempts", attempts(t, e, id), "interrupted,done")
	wantEq(t, "crash count", crashes(t, e, id), 1)
	wantEq(t, "entries", q[string](t, e, `SELECT string_agg(kind || ':' || attempt_no, ',' ORDER BY id) FROM arclet_core.entry WHERE task_id=$1`, id), "aborted:1,answer:2")
	wantEq(t, "aborted bytes (the late checkpoint)", q[int](t, e, `SELECT length(body->>'text') FROM arclet_core.entry WHERE task_id=$1 AND kind='aborted'`, id), 16<<10)
	wantEq(t, "stream outbox rows", q[int64](t, e, `SELECT count(*) FROM arclet_core.outbox o
		JOIN arclet_core.entry en ON en.id=o.entry_id WHERE en.task_id=$1 AND en.kind IN ('aborted','answer')`, id), int64(2))
	t.Logf("engine cancel %v and fake-model context cancelled %v after the stop; blocker released %v after the stop; retry opened %v after the blocker was released",
		cancel[0].at.Sub(stop.at).Round(time.Millisecond), cancels[0].Sub(stop.at).Round(time.Millisecond),
		storageBack.Sub(stop.at).Round(time.Millisecond), opens[1].Sub(storageBack).Round(time.Millisecond))
}

func TestStreamProgressResetsDeadline(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "a", fastLimits()) // default limits: 64 KiB / 5 s, cancel 10 s after the stop
	rec := &recorder{}
	e.trace = rec.add
	tokens := make(chan struct{}) // each checkpoint commit waits for one token
	e.beforeCheckpoint = func() { <-tokens }
	m := &fakeModel{open: func(int) io.ReadCloser { return &stream{chunk: 16 << 10, every: 2 * time.Millisecond, total: 96 << 10} }}
	e.Model = m
	must(t, e.CreateSession(ctx, "s"))
	id, err := e.Submit(ctx, "s", "r", "model", json.RawMessage(`{"messages":[{"role":"user","content":"fixture"}]}`))
	must(t, err)
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	drive := make(chan error, 1)
	go func() { drive <- l.Drive(ctx) }()

	stop1 := rec.wait(t, "stop", time.Time{}, 5*time.Second)
	wantEq(t, "bytes at the first stop", stop1.n, 64<<10)
	time.Sleep(time.Until(stop1.at.Add(9900 * time.Millisecond)))
	tokens <- struct{}{} // the first checkpoint (16 KiB) commits just before the deadline...
	c1 := rec.wait(t, "commit", stop1.at, 2*time.Second)
	if !c1.at.Before(stop1.at.Add(10 * time.Second)) {
		t.Fatalf("first checkpoint committed %v after the stop; the scenario needs it before 10 s", c1.at.Sub(stop1.at))
	}
	// ...but the remaining 48 KiB are older than 5 s, so reading stays stopped
	// under a fresh deadline. The second checkpoint is held past the old one.
	stop2 := rec.wait(t, "stop", c1.at, time.Second)
	wantEq(t, "bytes at the second stop", stop2.n, 48<<10)
	time.Sleep(time.Until(stop1.at.Add(11 * time.Second)))
	tokens <- struct{}{}
	close(tokens) // later checkpoints pass
	must(t, <-drive)
	wantEq(t, "cancellations", len(rec.all("cancel")), 0)
	wantEq(t, "opens", m.opens.Load(), int32(1))
	wantEq(t, "attempts", attempts(t, e, id), "done")
	wantEq(t, "answer bytes", q[int](t, e, `SELECT length(body->>'text') FROM arclet_core.entry WHERE task_id=$1 AND kind='answer'`, id), 96<<10)
	t.Logf("loop received the first checkpoint's success %v after the stop; fresh stop %v after that; second checkpoint released 11 s after the first stop; no cancellation",
		c1.at.Sub(stop1.at).Round(time.Millisecond), stop2.at.Sub(c1.at).Round(time.Millisecond))
}

func TestStreamQueuedCommitBeatsDeadline(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "a", fastLimits()) // default limits: cancel 10 s after the stop
	rec := &recorder{}
	e.trace = rec.add
	tokens := make(chan struct{})
	e.beforeCheckpoint = func() { <-tokens }
	published := make(chan time.Time, 8)
	e.afterCommitPublish = func() { published <- time.Now() }
	hold, parked := make(chan chan struct{}, 1), make(chan struct{})
	e.streamTick = func() {
		select {
		case r := <-hold:
			close(parked)
			<-r
		default:
		}
	}
	m := &fakeModel{open: func(int) io.ReadCloser { return &stream{chunk: 16 << 10, every: 2 * time.Millisecond, total: 96 << 10} }}
	e.Model = m
	must(t, e.CreateSession(ctx, "s"))
	id, err := e.Submit(ctx, "s", "r", "model", json.RawMessage(`{"messages":[{"role":"user","content":"fixture"}]}`))
	must(t, err)
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	drive := make(chan error, 1)
	go func() { drive <- l.Drive(ctx) }()

	stop := rec.wait(t, "stop", time.Time{}, 5*time.Second)
	time.Sleep(time.Until(stop.at.Add(9500 * time.Millisecond)))
	resume := make(chan struct{})
	hold <- resume
	<-parked             // the stream loop is parked before its clock sample
	tokens <- struct{}{} // the first checkpoint commits and its result is handed to the loop...
	var handed time.Time
	select {
	case handed = <-published:
	case <-time.After(time.Second):
		t.Fatal("checkpoint result not published within 1 s")
	}
	if !handed.Before(stop.at.Add(10 * time.Second)) {
		t.Fatalf("checkpoint result published %v after the stop; the scenario needs it before 10 s", handed.Sub(stop.at))
	}
	wantEq(t, "committed bytes", q[int](t, e, `SELECT length(text) FROM arclet_core.live WHERE task_id=$1`, id), 16<<10)
	time.Sleep(time.Until(stop.at.Add(10200 * time.Millisecond)))
	released := time.Now()
	close(resume) // ...and the loop samples the clock past the deadline with that success queued
	close(tokens)
	must(t, <-drive)
	wantEq(t, "cancellations", len(rec.all("cancel")), 0)
	wantEq(t, "opens", m.opens.Load(), int32(1))
	wantEq(t, "attempts", attempts(t, e, id), "done")
	wantEq(t, "answer bytes", q[int](t, e, `SELECT length(body->>'text') FROM arclet_core.entry WHERE task_id=$1 AND kind='answer'`, id), 96<<10)
	t.Logf("post-publication hook sampled %v after the stop; test released the parked loop %v after the stop with the result queued; no cancellation",
		handed.Sub(stop.at).Round(time.Millisecond), released.Sub(stop.at).Round(time.Millisecond))
}

func TestStreamCancelDoesNotHangOnCheckpoint(t *testing.T) {
	ctx := context.Background()
	lim := fastLimits()
	lim.CancelAfter = time.Second
	e := newEngine(t, newDB(t), "a", lim)
	rec := &recorder{}
	e.trace = rec.add
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	e.beforeCheckpoint = func() { <-gate } // the checkpoint never returns while the test runs
	e.Model = &fakeModel{open: func(int) io.ReadCloser { return &stream{chunk: 16 << 10, every: 2 * time.Millisecond, total: -1} }}
	must(t, e.CreateSession(ctx, "s"))
	id, err := e.Submit(ctx, "s", "r", "model", json.RawMessage(`{"messages":[{"role":"user","content":"fixture"}]}`))
	must(t, err)
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	dctx, cancelDrive := context.WithCancel(ctx)
	drive := make(chan error, 1)
	go func() { drive <- l.Drive(dctx) }()
	rec.wait(t, "cancel", time.Time{}, 5*time.Second) // model cancelled; now joining the stuck checkpoint
	cancelDrive()                                     // e.g. lost lease or shutdown
	select {
	case err := <-drive:
		if err == nil {
			t.Fatal("Drive returned nil")
		}
	case <-time.After(time.Second):
		t.Fatal("Drive still blocked on the checkpoint 1 s after its context was cancelled")
	}
	wantEq(t, "attempts", attempts(t, e, id), "running") // left for reconciliation, no retry started
}

func TestRecoveryRunsTwice(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	a := newEngine(t, dsn, "a", fastLimits())
	rec := &recorder{}
	a.trace = rec.add
	a.Model = &fakeModel{open: func(int) io.ReadCloser { return &stream{chunk: 5000, every: time.Millisecond, total: 5000, hang: true} }}
	must(t, a.CreateSession(ctx, "rec"))
	id, err := a.Submit(ctx, "rec", "r", "model", json.RawMessage(`{"messages":[{"role":"user","content":"fixture"}]}`))
	must(t, err)
	la, err := a.Acquire(ctx, "rec")
	must(t, err)
	dctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- la.Drive(dctx) }()
	rec.wait(t, "commit", time.Time{}, 5*time.Second)
	cancel() // the runtime stops; attempt 1 stays running with 5,000 bytes committed
	<-done
	wantEq(t, "attempts", attempts(t, a, id), "running")
	for i, runtime := range []string{"b", "c"} {
		expire(t, a, "rec")
		_, err := newEngine(t, dsn, runtime, fastLimits()).Acquire(ctx, "rec")
		must(t, err)
		wantEq(t, fmt.Sprintf("aborted entries after recovery %d", i+1), q[int64](t, a, `SELECT count(*) FROM arclet_core.entry WHERE task_id=$1 AND kind='aborted'`, id), int64(1))
		wantEq(t, fmt.Sprintf("outbox rows for it after recovery %d", i+1), q[int64](t, a,
			`SELECT count(*) FROM arclet_core.outbox o JOIN arclet_core.entry en ON en.id = o.entry_id WHERE en.task_id=$1 AND en.kind='aborted'`, id), int64(1))
		wantEq(t, "outbox rows", q[int64](t, a, `SELECT count(*) FROM arclet_core.outbox`), int64(2)) // inbox + aborted
		wantEq(t, "crash count", crashes(t, a, id), 1)
		wantEq(t, "attempts", attempts(t, a, id), "interrupted")
	}
	wantEq(t, "aborted bytes", q[int](t, a, `SELECT length(body->>'text') FROM arclet_core.entry WHERE task_id=$1 AND kind='aborted'`, id), 5000)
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
	t.Logf("commit start -> LISTEN wake, 200 trials, same host: p50 %v p99 %v max %v",
		lat[100].Round(time.Microsecond), lat[198].Round(time.Microsecond), lat[199].Round(time.Microsecond))
}

// ---- kill -9 recovery -----------------------------------------------------------

func appendLine(path, line string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		panic(err)
	}
	fmt.Fprintln(f, line)
	f.Close()
}

func touch(dir, name string) { os.WriteFile(filepath.Join(dir, name), nil, 0o644) }

func exists(dir, name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }

func lines(dir, name string) []string {
	b, _ := os.ReadFile(filepath.Join(dir, name))
	return strings.Fields(string(b))
}

// helperRegistry: tools log their operation key; in mode "block" they then
// wait to be killed, otherwise they succeed.
func helperRegistry(dir, mode string) (map[string]Handler, map[string]Tool) {
	tool := func(name, replay string) Tool {
		return Tool{Version: 1, Replay: replay, Run: func(ctx context.Context, _ json.RawMessage, key string) (any, error) {
			appendLine(filepath.Join(dir, name+".log"), key)
			touch(dir, "started")
			if mode == "block" {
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
	dir, mode := os.Getenv("ARCLET_HELPER_DIR"), os.Getenv("ARCLET_HELPER_MODE")
	lim := DefaultLimits
	lim.LeaseTTL = time.Second
	e := newEngine(t, os.Getenv("ARCLET_HELPER_DSN"), "child", lim)
	e.noRenew = false
	e.Handlers, e.Tools = helperRegistry(dir, mode)
	if mode == "succeed" { // the effect happened; die before the result commit
		e.afterTool = func() { touch(dir, "succeeded"); select {} }
	}
	e.Model = &fakeModel{open: func(int) io.ReadCloser { return &stream{chunk: 1024, every: 50 * time.Millisecond, total: -1} }}
	ctx := context.Background()
	l, err := e.Acquire(ctx, os.Getenv("ARCLET_HELPER_SESSION"))
	must(t, err)
	_ = l.Drive(ctx)
	touch(dir, "idle")
	select {}
}

func TestKill9(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	type tc struct {
		name, kind, mode, ready string
		input                   any
		check                   func(t *testing.T, e *Engine, l *Lease, dir, key string, id int64, liveAtKill string)
	}
	toolCase := func(name, tool, mode, ready string, rerun bool) tc {
		return tc{name, "tool", mode, ready, map[string]string{"tool": tool},
			func(t *testing.T, e *Engine, l *Lease, dir, key string, id int64, _ string) {
				must(t, l.Drive(ctx))
				keys := lines(dir, tool+".log")
				if rerun {
					wantEq(t, "invocations", len(keys), 2)
					wantEq(t, "rerun key", keys[1], key)
					wantJSON(t, e, id, `"ok"`)
				} else {
					wantEq(t, "invocations", len(keys), 1)
					wantJSON(t, e, id, interruptedJSON)
				}
				wantEq(t, "first key", keys[0], key)
				wantEq(t, "attempts", attempts(t, e, id), "interrupted,done")
				wantEq(t, "crash count", crashes(t, e, id), 1)
			}}
	}
	cases := []tc{
		toolCase("safe tool killed mid-run reruns with the same key", "safe_tool", "block", "started", true),
		toolCase("unsafe tool killed mid-run returns interrupted", "unsafe_tool", "block", "started", false),
		toolCase("safe tool succeeded, result commit lost: reruns with the same key", "safe_tool", "succeed", "succeeded", true),
		toolCase("unsafe tool succeeded, result commit lost: interrupted", "unsafe_tool", "succeed", "succeeded", false),
		{"model stream retried, partial kept as aborted", "model", "block", "", json.RawMessage(`{"messages":[{"role":"user","content":"fixture"}]}`),
			func(t *testing.T, e *Engine, l *Lease, _, _ string, id int64, live string) {
				must(t, l.Drive(ctx))
				if len(live) < 8<<10 {
					t.Fatalf("only %d bytes committed at the kill", len(live))
				}
				wantEq(t, "aborted text = committed text at kill", q[string](t, e, `SELECT body->>'text' FROM arclet_core.entry WHERE task_id=$1 AND kind='aborted'`, id), live)
				wantEq(t, "answer bytes", q[int](t, e, `SELECT length(body->>'text') FROM arclet_core.entry WHERE task_id=$1 AND kind='answer'`, id), 2000)
				wantEq(t, "attempts", attempts(t, e, id), "interrupted,done")
				wantEq(t, "crash count", crashes(t, e, id), 1)
			}},
		{"approval wait is still waiting", "approve", "block", "idle", nil,
			func(t *testing.T, e *Engine, l *Lease, _, _ string, id int64, _ string) {
				must(t, l.Drive(ctx))
				wantEq(t, "state", taskState(t, e, id), "sleeping")
				st, err := e.Signal(ctx, l.Session, "r", "test", id, 1, "approve", "", "yes")
				must(t, err)
				wantEq(t, "signal", st, Delivered)
				must(t, l.Drive(ctx))
				wantJSON(t, e, id, `{"by":"signal","value":"yes"}`)
				wantEq(t, "attempts", attempts(t, e, id), "done,done")
				wantEq(t, "crash count", crashes(t, e, id), 0)
			}},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			session := fmt.Sprintf("kill-%d", i)
			e := newEngine(t, dsn, "parent", fastLimits())
			e.Handlers, e.Tools = helperRegistry(dir, "succeed")
			e.Model = &fakeModel{open: func(int) io.ReadCloser { return &stream{chunk: 1000, total: 2000} }}
			must(t, e.CreateSession(ctx, session))
			id, err := e.Submit(ctx, session, "r", c.kind, c.input)
			must(t, err)
			key := fmt.Sprintf("%s:%d", session, id)
			ready := func() bool {
				if c.ready != "" {
					return exists(dir, c.ready)
				}
				var n int
				e.Pool.QueryRow(ctx, `SELECT coalesce(length(text), 0) FROM arclet_core.live WHERE task_id=$1`, id).Scan(&n)
				return n >= 8<<10
			}

			cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
			cmd.Env = append(os.Environ(), "ARCLET_HELPER=1", "ARCLET_HELPER_DIR="+dir, "ARCLET_HELPER_MODE="+c.mode,
				"ARCLET_HELPER_DSN="+dsn, "ARCLET_HELPER_SESSION="+session)
			out, _ := os.Create(filepath.Join(dir, "child.log"))
			cmd.Stdout, cmd.Stderr = out, out
			must(t, cmd.Start())
			deadline := time.Now().Add(20 * time.Second)
			for !ready() {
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
			c.check(t, e, l, dir, key, id, live)
		})
	}
}

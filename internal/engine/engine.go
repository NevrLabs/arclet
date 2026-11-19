// Package engine is spike S1 of ADR 0001: the durable task engine on Postgres
// (P2) with leases and fences (P3). Scope is the S1 pass conditions only.
package engine

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var Schema string

// Limits are the ADR 0001 defaults (unmeasured); tests shorten some.
type Limits struct {
	LeaseTTL        time.Duration
	LockTimeout     time.Duration
	TxTimeout       time.Duration
	RestartLimit    int
	CheckpointBytes int
	CheckpointEvery time.Duration
	StopBytes       int
	StopAge         time.Duration
	ChunkMax        int
	CancelAfter     time.Duration
}

var DefaultLimits = Limits{
	LeaseTTL: 30 * time.Second, LockTimeout: 2 * time.Second, TxTimeout: 10 * time.Second,
	RestartLimit: 5, CheckpointBytes: 4 << 10, CheckpointEvery: time.Second,
	StopBytes: 64 << 10, StopAge: 5 * time.Second, ChunkMax: 64 << 10, CancelAfter: 10 * time.Second,
}

var (
	ErrFenced    = errors.New("lease fence failed")
	ErrLeaseHeld = errors.New("lease held by another runtime")
	ErrConflict  = errors.New("request_id reused with a different payload")
)

// Connect opens a pool whose every transaction runs under lock_timeout and
// transaction_timeout (PostgreSQL 17+).
func Connect(ctx context.Context, dsn string, lim Limits) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.RuntimeParams["lock_timeout"] = strconv.FormatInt(lim.LockTimeout.Milliseconds(), 10)
	cfg.ConnConfig.RuntimeParams["transaction_timeout"] = strconv.FormatInt(lim.TxTimeout.Milliseconds(), 10)
	return pgxpool.NewWithConfig(ctx, cfg)
}

// WithDatabase returns dsn (URL form) pointing at database name.
func WithDatabase(dsn, name string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", err
	}
	u.Path = "/" + name
	return u.String(), nil
}

type Engine struct {
	Pool     *pgxpool.Pool
	Runtime  string
	Lim      Limits
	Handlers map[string]Handler
	Tools    map[string]Tool
	Model    Model

	noRenew   bool              // tests: no background renewal
	trace     func(string, int) // tests: stream events
	afterLock func()            // tests: pause inside Acquire after the row lock
}

func (e *Engine) tr(ev string, n int) {
	if e.trace != nil {
		e.trace(ev, n)
	}
}

// ---- handlers -------------------------------------------------------------

type Handler func(ctx context.Context, s Step) (Outcome, error)

type Step struct {
	TaskID      int64
	SessionID   string
	Phase       int
	Input       json.RawMessage
	Checkpoint  json.RawMessage
	WaitResult  string // "", "signal", "timeout", "child"
	SignalValue json.RawMessage
}

type outKind int

const (
	outNext outKind = iota
	outDone
	outSleep
	outSpawn
)

type Outcome struct {
	kind       outKind
	checkpoint json.RawMessage
	result     json.RawMessage
	signal     string
	until      *time.Time
	childKind  string
	childInput json.RawMessage
}

func mustJSON(v any) json.RawMessage {
	if raw, ok := v.(json.RawMessage); ok && raw != nil {
		return raw
	}
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// Next commits cp and continues with the next phase.
func Next(cp any) Outcome { return Outcome{kind: outNext, checkpoint: mustJSON(cp)} }

// Done ends the task with res.
func Done(res any) Outcome { return Outcome{kind: outDone, result: mustJSON(res)} }

// Sleep commits cp and waits for signal or until (zero = no timeout). The wait
// id is the phase the task resumes at.
func Sleep(cp any, signal string, until time.Time) Outcome {
	o := Outcome{kind: outSleep, checkpoint: mustJSON(cp), signal: signal}
	if !until.IsZero() {
		o.until = &until
	}
	return o
}

// Spawn commits cp, starts a child task and waits for its result.
func Spawn(cp any, kind string, input any) Outcome {
	return Outcome{kind: outSpawn, checkpoint: mustJSON(cp), childKind: kind, childInput: mustJSON(input)}
}

// ---- sessions and admission -------------------------------------------------

func (e *Engine) CreateSession(ctx context.Context, id string) error {
	_, err := e.Pool.Exec(ctx, `WITH s AS (INSERT INTO arclet_core.session(id) VALUES ($1) ON CONFLICT DO NOTHING RETURNING id)
		INSERT INTO arclet_core.lease(session_id) SELECT id FROM s`, id)
	return err
}

// Submit admits a task exactly once per (session, requestID).
func (e *Engine) Submit(ctx context.Context, session, requestID, kind string, input any) (int64, error) {
	if requestID == "" {
		return 0, errors.New("request_id is required")
	}
	raw := mustJSON(input)
	h := sha256.Sum256(append([]byte(kind+"\x00"), raw...))
	var id int64
	err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT nextval('arclet_core.task_id_seq')`).Scan(&id); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO arclet_core.submission(session_id, request_id, payload_hash, task_id)
			VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, session, requestID, h[:], id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			_, err = tx.Exec(ctx, `INSERT INTO arclet_core.task(id, session_id, kind, input) VALUES ($1,$2,$3,$4)`, id, session, kind, raw)
			return err
		}
		var prev []byte
		if err := tx.QueryRow(ctx, `SELECT payload_hash, task_id FROM arclet_core.submission WHERE session_id=$1 AND request_id=$2`,
			session, requestID).Scan(&prev, &id); err != nil {
			return err
		}
		if string(prev) != string(h[:]) {
			return ErrConflict
		}
		return nil
	})
	return id, err
}

// ---- leases (P3) -------------------------------------------------------------

type Lease struct {
	e        *Engine
	Session  string
	Gen      int64
	ctx      context.Context
	cancel   context.CancelCauseFunc
	draining atomic.Bool
}

func ms(d time.Duration) int64 { return d.Milliseconds() }

// lockLease locks the lease row, then evaluates the ownership check in a
// SECOND statement. One statement is not enough: PostgreSQL computes the
// select list before waiting for the row lock and does not recompute it when
// the row was only locked, not updated, so clock_timestamp() would predate
// the lock (found by spike S1).
func lockLease(ctx context.Context, tx pgx.Tx, mode, session, runtime string, gen int64) (bool, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM arclet_core.lease WHERE session_id=$1 FOR `+mode, session); err != nil {
		return false, err
	}
	var ok bool
	err := tx.QueryRow(ctx, `SELECT coalesce(runtime_id = $2 AND generation = $3 AND expires_at > clock_timestamp(), false)
		FROM arclet_core.lease WHERE session_id=$1`, session, runtime, gen).Scan(&ok)
	return ok, err
}

// Acquire takes the session's lease if it is free, released or expired, and
// reconciles attempts of older generations in the same transaction.
func (e *Engine) Acquire(ctx context.Context, session string) (*Lease, error) {
	var gen int64
	err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM arclet_core.lease WHERE session_id=$1 FOR UPDATE`, session); err != nil {
			return err
		}
		var holder *string
		var expired bool
		if err := tx.QueryRow(ctx, `SELECT runtime_id, coalesce(expires_at < clock_timestamp(), true)
			FROM arclet_core.lease WHERE session_id=$1`, session).Scan(&holder, &expired); err != nil {
			return err
		}
		if e.afterLock != nil {
			e.afterLock()
		}
		if holder != nil && !expired {
			return ErrLeaseHeld
		}
		if err := tx.QueryRow(ctx, `UPDATE arclet_core.lease SET runtime_id=$2, generation=generation+1,
			expires_at=clock_timestamp() + $3::bigint * interval '1 millisecond'
			WHERE session_id=$1 RETURNING generation`, session, e.Runtime, ms(e.Lim.LeaseTTL)).Scan(&gen); err != nil {
			return err
		}
		return e.reconcile(ctx, tx, session, gen)
	})
	if err != nil {
		return nil, err
	}
	lctx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	l := &Lease{e: e, Session: session, Gen: gen, ctx: lctx, cancel: cancel}
	if !e.noRenew {
		go l.keep()
	}
	return l, nil
}

func (e *Engine) reconcile(ctx context.Context, tx pgx.Tx, session string, gen int64) error {
	rows, _ := tx.Query(ctx, `SELECT a.task_id, a.attempt_no FROM arclet_core.attempt a
		JOIN arclet_core.task t ON t.id = a.task_id
		WHERE t.session_id=$1 AND a.state='running' AND a.lease_generation < $2 ORDER BY a.task_id`, session, gen)
	stale, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]int64, error) {
		var a [2]int64
		return a, r.Scan(&a[0], &a[1])
	})
	if err != nil {
		return err
	}
	for _, a := range stale {
		if err := closeInterrupted(ctx, tx, a[0], int(a[1])); err != nil {
			return err
		}
	}
	return nil
}

// closeInterrupted closes a running attempt as one crash and turns its stream,
// if any, into an aborted entry. Repeating it changes nothing.
func closeInterrupted(ctx context.Context, tx pgx.Tx, taskID int64, attempt int) error {
	tag, err := tx.Exec(ctx, `UPDATE arclet_core.attempt SET state='interrupted'
		WHERE task_id=$1 AND attempt_no=$2 AND state='running'`, taskID, attempt)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE arclet_core.task SET crash_count = crash_count + 1,
		state = CASE WHEN state='running' THEN 'ready' ELSE state END WHERE id=$1`, taskID); err != nil {
		return err
	}
	return closeAborted(ctx, tx, taskID, attempt)
}

// closeAborted writes the attempt's committed partial stream as an aborted
// transcript entry plus its outbox row, at most once.
func closeAborted(ctx context.Context, tx pgx.Tx, taskID int64, attempt int) error {
	_, err := tx.Exec(ctx, `WITH e AS (
		INSERT INTO arclet_core.entry(session_id, task_id, attempt_no, kind, body)
		SELECT t.session_id, l.task_id, l.attempt_no, 'aborted', jsonb_build_object('text', l.text)
		FROM arclet_core.live l JOIN arclet_core.task t ON t.id = l.task_id
		WHERE l.task_id=$1 AND l.attempt_no=$2
		ON CONFLICT DO NOTHING RETURNING id)
		INSERT INTO arclet_core.outbox(entry_id) SELECT id FROM e`, taskID, attempt)
	return err
}

// Ctx is cancelled when the lease is lost (self-fencing) or released.
func (l *Lease) Ctx() context.Context { return l.ctx }

// Commit runs fn in one transaction that first passes the lease fence.
func (l *Lease) Commit(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, l.e.Pool, func(tx pgx.Tx) error {
		ok, err := lockLease(ctx, tx, "SHARE", l.Session, l.e.Runtime, l.Gen)
		if err != nil {
			return err
		}
		if !ok {
			return ErrFenced
		}
		if err := fn(tx); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `SELECT pg_notify('arclet_session', $1)`, l.Session)
		return err
	})
}

func (l *Lease) renew(ctx context.Context) error {
	return pgx.BeginFunc(ctx, l.e.Pool, func(tx pgx.Tx) error {
		ok, err := lockLease(ctx, tx, "UPDATE", l.Session, l.e.Runtime, l.Gen)
		if err != nil {
			return err
		}
		if !ok {
			return ErrFenced
		}
		_, err = tx.Exec(ctx, `UPDATE arclet_core.lease SET expires_at = clock_timestamp() + $2::bigint * interval '1 millisecond'
			WHERE session_id=$1`, l.Session, ms(l.e.Lim.LeaseTTL))
		return err
	})
}

// keep renews at ttl/3 and self-fences when renewal is refused or ttl/2
// passes without a successful renewal.
func (l *Lease) keep() {
	ttl := l.e.Lim.LeaseTTL
	t := time.NewTicker(ttl / 3)
	defer t.Stop()
	last := time.Now()
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-t.C:
		}
		rctx, cancel := context.WithTimeout(l.ctx, ttl/3)
		err := l.renew(rctx)
		cancel()
		switch {
		case err == nil:
			last = time.Now()
		case errors.Is(err, ErrFenced):
			l.cancel(ErrFenced)
			return
		case time.Since(last) >= ttl/2:
			l.cancel(fmt.Errorf("lease not renewed for ttl/2: %w", err))
			return
		}
	}
}

// Release gives the lease up; a delayed release from an old owner matches nothing.
func (l *Lease) Release(ctx context.Context) error {
	l.cancel(errors.New("released"))
	_, err := l.e.Pool.Exec(ctx, `UPDATE arclet_core.lease SET runtime_id=NULL, generation=generation+1
		WHERE session_id=$1 AND runtime_id=$2 AND generation=$3`, l.Session, l.e.Runtime, l.Gen)
	return err
}

// Drain asks Drive to stop after the current task; a running model stream
// commits its checkpoint and its attempt as drained (not a crash).
func (l *Lease) Drain() { l.draining.Store(true) }

// ---- running tasks (P2) ---------------------------------------------------------

type task struct {
	id, attemptID int64
	parent        *int64
	kind          string
	phase, crash  int
	attempt       int
	input, cp     []byte
	sigval        []byte
	waitResult    *string
	faulted       bool
}

// Drive runs the session's ready and due tasks until none is left, the lease
// is lost or a drain completes.
func (l *Lease) Drive(ctx context.Context) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop := context.AfterFunc(l.ctx, func() { cancel(context.Cause(l.ctx)) })
	defer stop()
	for !l.draining.Load() {
		t, err := l.pick(ctx)
		if err != nil {
			return errOr(ctx, err)
		}
		if t == nil {
			return nil
		}
		if t.faulted {
			continue
		}
		if err := l.run(ctx, t); err != nil {
			return errOr(ctx, err)
		}
	}
	return nil
}

func errOr(ctx context.Context, err error) error {
	if c := context.Cause(ctx); c != nil {
		return c
	}
	return err
}

func (l *Lease) pick(ctx context.Context) (*task, error) {
	var t *task
	err := l.Commit(ctx, func(tx pgx.Tx) error {
		t = nil
		var x task
		var state string
		var sigval []byte
		err := tx.QueryRow(ctx, `SELECT id, parent_id, kind, phase, crash_count, input, checkpoint, signal_value, wait_result, state
			FROM arclet_core.task WHERE session_id=$1
			AND (state='ready' OR (state='sleeping' AND wake_at <= clock_timestamp()))
			ORDER BY id LIMIT 1 FOR UPDATE`, l.Session).Scan(
			&x.id, &x.parent, &x.kind, &x.phase, &x.crash, &x.input, &x.cp, &sigval, &x.waitResult, &state)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		x.sigval = sigval
		t = &x
		if state == "sleeping" { // due: the timeout wins this race
			to := "timeout"
			x.waitResult, x.sigval = &to, nil
			if _, err := tx.Exec(ctx, `UPDATE arclet_core.task SET wait_result='timeout', signal_value=NULL WHERE id=$1`, x.id); err != nil {
				return err
			}
		}
		if x.crash >= l.e.Lim.RestartLimit {
			x.faulted = true
			res := json.RawMessage(`{"error":"restart_limit"}`)
			if _, err := tx.Exec(ctx, `UPDATE arclet_core.task SET state='faulted', result=$2 WHERE id=$1`, x.id, res); err != nil {
				return err
			}
			return settleParent(ctx, tx, x.parent, res)
		}
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(attempt_no), 0) + 1 FROM arclet_core.attempt WHERE task_id=$1`, x.id).Scan(&x.attempt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO arclet_core.attempt(task_id, attempt_no, runtime_id, lease_generation, state)
			VALUES ($1,$2,$3,$4,'running')`, x.id, x.attempt, l.e.Runtime, l.Gen); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE arclet_core.task SET state='running' WHERE id=$1`, x.id)
		return err
	})
	return t, err
}

func settleParent(ctx context.Context, tx pgx.Tx, parent *int64, res json.RawMessage) error {
	if parent == nil {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE arclet_core.task SET state='ready', wait_result='child', signal_value=$2
		WHERE id=$1 AND state='waiting'`, *parent, res)
	return err
}

func (l *Lease) run(ctx context.Context, t *task) error {
	var out Outcome
	var err error
	switch t.kind {
	case "model":
		return l.runModel(ctx, t)
	case "tool":
		if out, err = l.runTool(ctx, t); err != nil {
			return err // fence or storage, not a tool result
		}
	default:
		h, ok := l.e.Handlers[t.kind]
		if !ok {
			out = Done(map[string]string{"error": "unknown task kind " + t.kind})
			break
		}
		s := Step{TaskID: t.id, SessionID: l.Session, Phase: t.phase, Input: t.input, Checkpoint: t.cp, SignalValue: t.sigval}
		if t.waitResult != nil {
			s.WaitResult = *t.waitResult
		}
		out, err = h(ctx, s)
	}
	if ctx.Err() != nil {
		return context.Cause(ctx) // attempt stays running; the next owner counts it
	}
	if err != nil {
		out = Done(map[string]string{"error": err.Error()})
	}
	return l.finish(ctx, t, out, nil)
}

func (l *Lease) finish(ctx context.Context, t *task, out Outcome, extra func(pgx.Tx) error) error {
	return l.Commit(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE arclet_core.attempt SET state='done' WHERE task_id=$1 AND attempt_no=$2`, t.id, t.attempt); err != nil {
			return err
		}
		if extra != nil {
			if err := extra(tx); err != nil {
				return err
			}
		}
		var err error
		switch out.kind {
		case outDone:
			if _, err = tx.Exec(ctx, `UPDATE arclet_core.task SET state='done', result=$2 WHERE id=$1`, t.id, out.result); err == nil {
				err = settleParent(ctx, tx, t.parent, out.result)
			}
		case outNext:
			_, err = tx.Exec(ctx, `UPDATE arclet_core.task SET phase=phase+1, checkpoint=$2, crash_count=0, state='ready',
				wait_result=NULL, signal_value=NULL WHERE id=$1`, t.id, out.checkpoint)
		case outSpawn:
			if _, err = tx.Exec(ctx, `INSERT INTO arclet_core.task(session_id, parent_id, kind, input) VALUES ($1,$2,$3,$4)`,
				l.Session, t.id, out.childKind, out.childInput); err == nil {
				_, err = tx.Exec(ctx, `UPDATE arclet_core.task SET phase=phase+1, checkpoint=$2, crash_count=0, state='waiting',
					wait_result=NULL, signal_value=NULL WHERE id=$1`, t.id, out.checkpoint)
			}
		case outSleep:
			wait := t.phase + 1
			if _, err = tx.Exec(ctx, `UPDATE arclet_core.task SET phase=$2, checkpoint=$3, crash_count=0, state='sleeping',
				wait_signal=$4, wake_at=$5, wait_result=NULL, signal_value=NULL WHERE id=$1`,
				t.id, wait, out.checkpoint, out.signal, out.until); err == nil {
				// a signal that arrived before the sleep is consumed now
				_, err = tx.Exec(ctx, `UPDATE arclet_core.task t SET state='ready', wait_result='signal', signal_value=s.value
					FROM arclet_core.signal s WHERE t.id=$1 AND s.task_id=$1 AND s.wait_id=$2 AND s.name=$3`, t.id, wait, out.signal)
			}
		}
		return err
	})
}

// ---- signals ------------------------------------------------------------------

type SignalStatus string

const (
	Delivered SignalStatus = "delivered" // woke the matching wait
	Stored    SignalStatus = "stored"    // early: kept for the matching wait
	Duplicate SignalStatus = "duplicate"
	Closed    SignalStatus = "closed"
	NotFound  SignalStatus = "not_found"
)

// Signal delivers (taskID, waitID, name). Delivery, timeout and wake are
// serialized on the task row; the first transition wins.
func (e *Engine) Signal(ctx context.Context, taskID int64, waitID int, name string, value any, sender string) (SignalStatus, error) {
	raw := mustJSON(value)
	var st SignalStatus
	err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		var session, state string
		var phase int
		var waitSig *string
		err := tx.QueryRow(ctx, `SELECT session_id, state, phase, wait_signal FROM arclet_core.task WHERE id=$1 FOR UPDATE`,
			taskID).Scan(&session, &state, &phase, &waitSig)
		if errors.Is(err, pgx.ErrNoRows) {
			st = NotFound
			return nil
		}
		if err != nil {
			return err
		}
		var same bool
		err = tx.QueryRow(ctx, `SELECT value = $4::jsonb FROM arclet_core.signal WHERE task_id=$1 AND wait_id=$2 AND name=$3`,
			taskID, waitID, name, raw).Scan(&same)
		if err == nil {
			st = Closed
			if same {
				st = Duplicate
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		sleepingHere := phase == waitID && state == "sleeping" && waitSig != nil && *waitSig == name
		switch {
		case state == "done" || state == "faulted", phase > waitID, phase == waitID && !sleepingHere:
			st = Closed
			return nil
		case sleepingHere:
			st = Delivered
			if _, err := tx.Exec(ctx, `UPDATE arclet_core.task SET state='ready', wait_result='signal', signal_value=$2 WHERE id=$1`,
				taskID, raw); err != nil {
				return err
			}
		default:
			st = Stored
		}
		if _, err := tx.Exec(ctx, `INSERT INTO arclet_core.signal(task_id, wait_id, name, value, sender) VALUES ($1,$2,$3,$4,$5)`,
			taskID, waitID, name, raw, sender); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `SELECT pg_notify('arclet_session', $1)`, session)
		return err
	})
	return st, err
}

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---- tools (P2 "Tool calls and replay") ------------------------------------

// Tool is a registered tool. Replay defaults to unsafe. A tool with a
// Schema (JSON Schema of its arguments) is offered to the model in turns.
type Tool struct {
	Version        int
	Replay         string // "safe" or anything else = unsafe
	CompatibleWith func(stored int) bool
	Run            func(ctx context.Context, args json.RawMessage, opKey string) (any, error)
	Description    string
	Schema         json.RawMessage
}

func (t Tool) replay() string {
	if t.Replay == "safe" {
		return "safe"
	}
	return "unsafe"
}

var interrupted = map[string]any{"interrupted": true, "note": "may have partially run"}

// runTool commits the intent before running. After an interrupted attempt it
// reruns only if the stored and current declarations are safe and the version
// is the same or declared compatible; otherwise — including when the tool no
// longer exists — it returns "interrupted". The returned error is
// infrastructure only (fence, storage).
func (l *Lease) runTool(ctx context.Context, t *task) (Outcome, error) {
	var in struct {
		Tool string          `json:"tool"`
		Args json.RawMessage `json:"args"`
	}
	if err := json.Unmarshal(t.input, &in); err != nil {
		return Done(map[string]string{"error": "bad tool input"}), nil
	}
	tool, known := l.e.Tools[in.Tool]
	opKey := fmt.Sprintf("%s:%d", l.Session, t.id)
	var storedVer int
	var storedReplay string
	err := l.e.Pool.QueryRow(ctx, `SELECT tool_version, replay FROM arclet_core.intent WHERE task_id=$1`, t.id).Scan(&storedVer, &storedReplay)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if !known {
			return Done(map[string]string{"error": "unknown tool " + in.Tool}), nil
		}
		if err := l.Commit(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO arclet_core.intent(task_id, tool, tool_version, replay, args, op_key)
				VALUES ($1,$2,$3,$4,$5,$6)`, t.id, in.Tool, tool.Version, tool.replay(), nullJSON(in.Args), opKey)
			return err
		}); err != nil {
			return Outcome{}, err
		}
	case err != nil:
		return Outcome{}, err
	default: // an earlier attempt may have run it
		if !known {
			return Done(interrupted), nil
		}
		compatible := tool.Version == storedVer || (tool.CompatibleWith != nil && tool.CompatibleWith(storedVer))
		if !(storedReplay == "safe" && tool.replay() == "safe" && compatible) {
			return Done(interrupted), nil
		}
	}
	res, err := tool.Run(ctx, in.Args, opKey)
	if ctx.Err() != nil {
		return Outcome{}, context.Cause(ctx)
	}
	if err != nil {
		return Done(map[string]string{"error": err.Error()}), nil
	}
	if l.e.afterTool != nil {
		l.e.afterTool()
	}
	return Done(res), nil
}

func nullJSON(b json.RawMessage) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage("null")
	}
	return b
}

// ---- model calls and streaming (P2) -------------------------------------------

// Model opens a streaming call. The runtime reads with buffers of exactly
// Limits.ChunkMax bytes and cancels ctx to cancel the call. A stream that
// ends with tool calls also implements ToolCaller.
type Model interface {
	Open(ctx context.Context, input json.RawMessage) (io.ReadCloser, error)
}

// ToolCaller reports the tool calls of a completed stream (a JSON array of
// {"id","type","function":{"name","arguments"}}), or nil. Called only after
// Read returned io.EOF.
type ToolCaller interface {
	ToolCalls() json.RawMessage
}

func (l *Lease) runModel(ctx context.Context, t *task) error { return l.streamModel(ctx, t, nil) }

// streamModel streams one model call. Checkpoint commits run in the background so
// that the read-stop and cancel deadlines are enforced by timers, never by the
// storage operation they bound. A completed stream with tool calls ends the
// attempt with onCalls(text, calls); without onCalls they are an error result.
func (l *Lease) streamModel(ctx context.Context, t *task, onCalls func(string, json.RawMessage) Outcome) error {
	lim := l.e.Lim
	mctx, cancelModel := context.WithCancel(ctx)
	defer cancelModel()
	st, err := l.e.Model.Open(mctx, t.input)
	if err != nil {
		return l.finish(ctx, t, Done(map[string]string{"error": err.Error()}), nil)
	}
	l.e.tr("open", 0)
	type chunk struct {
		b   []byte
		err error
	}
	req := make(chan struct{}, 1)
	got := make(chan chunk, 1)
	go func() { // one outstanding read at a time, only when asked
		defer st.Close()
		for {
			select {
			case <-req:
			case <-mctx.Done():
				return
			}
			b := make([]byte, lim.ChunkMax)
			n, err := st.Read(b)
			select {
			case got <- chunk{b[:n], err}:
			case <-mctx.Done():
				return
			}
		}
	}()

	type piece struct {
		n  int
		at time.Time
	}
	var (
		all        strings.Builder // committed text
		pending    []byte          // uncommitted bytes, oldest first
		pieces     []piece         // arrival time per chunk in pending
		stoppedAt  time.Time
		reading    bool // a read request is outstanding
		eof        bool
		streamErr  error
		inflight   bool // a checkpoint commit is running
		inK, inN   int
		retryAfter time.Time
		commitRes  = make(chan commitDone, 1)
		// pubMu orders a checkpoint result's publication against the loop's clock
		// sample: a result timed before that sample is already in commitRes.
		pubMu sync.Mutex
	)
	startCommit := func() {
		inflight, inK, inN = true, len(pieces), len(pending)
		data := string(pending)
		l.e.tr("commit-start", inN)
		go func() {
			if l.e.beforeCheckpoint != nil {
				l.e.beforeCheckpoint()
			}
			err := l.Commit(ctx, func(tx pgx.Tx) error {
				running, err := taskRunning(ctx, tx, t.id)
				if err != nil || !running {
					return err // Already stopped; don't append more provisional text.
				}
				_, err = tx.Exec(ctx, `INSERT INTO arclet_core.live(task_id, attempt_no, text) VALUES ($1,$2,$3)
					ON CONFLICT (task_id, attempt_no) DO UPDATE SET text = live.text || EXCLUDED.text`, t.id, t.attempt, data)
				return err
			})
			pubMu.Lock()
			commitRes <- commitDone{err, time.Now()} // buffered; one checkpoint in flight
			pubMu.Unlock()
			if l.e.afterCommitPublish != nil {
				l.e.afterCommitPublish()
			}
		}()
	}

	// onCommit applies a finished checkpoint; exit means return err.
	onCommit := func(res commitDone) (exit bool, err error) {
		inflight = false
		switch {
		case res.err == nil:
			all.Write(pending[:inN])
			pending = append([]byte(nil), pending[inN:]...)
			pieces = append([]piece(nil), pieces[inK:]...)
			// Progress made in time ends the stop; if the remaining backlog is
			// still over a threshold, the loop top starts a fresh deadline.
			// A result timestamped at or after the deadline does not count.
			if !stoppedAt.IsZero() && res.at.Before(stoppedAt.Add(lim.CancelAfter)) {
				stoppedAt = time.Time{}
			}
			l.e.tr("commit", inN)
		case errors.Is(res.err, ErrFenced) || ctx.Err() != nil:
			return true, errOr(ctx, res.err)
		default:
			retryAfter = time.Now().Add(100 * time.Millisecond)
			l.e.tr("commit-fail", inN)
		}
		return false, nil
	}

	for {
		if l.e.streamTick != nil {
			l.e.streamTick()
		}
		pubMu.Lock()
		now := time.Now()
		var queued *commitDone
		if inflight && !stoppedAt.IsZero() && !now.Before(stoppedAt.Add(lim.CancelAfter)) {
			select {
			case res := <-commitRes:
				queued = &res
			default:
			}
		}
		pubMu.Unlock()
		if queued != nil {
			// This result was published before the clock sample. onCommit
			// clears the stop only for a success timestamped before the deadline.
			if exit, err := onCommit(*queued); exit {
				return err
			}
			continue
		}
		// No timely success was published; do not wait for an in-flight
		// checkpoint before cancelling the model.
		if !stoppedAt.IsZero() && !now.Before(stoppedAt.Add(lim.CancelAfter)) {
			cancelModel()
			l.e.tr("cancel", len(pending))
			if inflight { // a late success stays in live and becomes part of the aborted entry
				select {
				case <-commitRes:
				case <-ctx.Done(): // lost lease or shutdown: the attempt stays running for reconciliation
					return context.Cause(ctx)
				}
			}
			return l.interruptSelf(ctx, t)
		}
		var oldest time.Time
		if len(pieces) > 0 {
			oldest = pieces[0].at
		}
		stopped := len(pending) >= lim.StopBytes || (!oldest.IsZero() && now.Sub(oldest) >= lim.StopAge)
		switch {
		case stopped && stoppedAt.IsZero():
			stoppedAt = now
			l.e.tr("stop", len(pending))
			l.e.tr("stop-age-ms", int(now.Sub(oldest).Milliseconds()))
		case !stopped:
			stoppedAt = time.Time{}
		}

		if l.draining.Load() && !inflight {
			cancelModel()
			if err := l.Commit(ctx, func(tx pgx.Tx) error {
				running, err := taskRunning(ctx, tx, t.id)
				if err != nil || !running {
					return err // Stop won; never make the task runnable again.
				}
				if len(pending) > 0 {
					if _, err := tx.Exec(ctx, `INSERT INTO arclet_core.live(task_id, attempt_no, text) VALUES ($1,$2,$3)
						ON CONFLICT (task_id, attempt_no) DO UPDATE SET text = live.text || EXCLUDED.text`, t.id, t.attempt, string(pending)); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(ctx, `UPDATE arclet_core.attempt SET state='drained' WHERE task_id=$1 AND attempt_no=$2`, t.id, t.attempt); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE arclet_core.task SET state='ready' WHERE id=$1`, t.id); err != nil {
					return err
				}
				return closeAborted(ctx, tx, t.id, t.attempt)
			}); err != nil {
				return err
			}
			l.e.tr("drained", len(pending))
			return nil
		}

		if !stopped && !reading && !eof && !l.draining.Load() {
			req <- struct{}{}
			reading = true
			l.e.tr("read", lim.ChunkMax)
		}
		streamDone := eof && !reading
		if !inflight && len(pending) > 0 && !now.Before(retryAfter) &&
			(len(pending) >= lim.CheckpointBytes || now.Sub(oldest) >= lim.CheckpointEvery || streamDone || stopped) {
			startCommit()
		}
		if streamDone && len(pending) == 0 && !inflight {
			if streamErr != nil {
				return l.finish(ctx, t, Done(map[string]string{"error": streamErr.Error()}), func(tx pgx.Tx) error {
					return closeAborted(ctx, tx, t.id, t.attempt)
				})
			}
			if tc, ok := st.(ToolCaller); ok {
				if calls := tc.ToolCalls(); calls != nil {
					if onCalls == nil {
						return l.finish(ctx, t, Done(map[string]string{"error": "tool calls are unsupported here"}), nil)
					}
					return l.finish(ctx, t, onCalls(all.String(), calls), nil)
				}
			}
			return l.finish(ctx, t, Done(map[string]string{"text": all.String()}), func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `WITH e AS (
					INSERT INTO arclet_core.entry(session_id, task_id, attempt_no, kind, body)
					VALUES ($1,$2,$3,'answer', jsonb_build_object('text', $4::text))
					ON CONFLICT DO NOTHING RETURNING id)
					INSERT INTO arclet_core.outbox(entry_id) SELECT id FROM e`, l.Session, t.id, t.attempt, all.String())
				return err
			})
		}

		// Sleep until the next deadline or event; the 100 ms cap is how a Drain
		// request is noticed while the stream is idle.
		next := now.Add(100 * time.Millisecond)
		at := func(d time.Time) { // past deadlines were acted on above (or wait for the commit in flight)
			if d.After(now) && d.Before(next) {
				next = d
			}
		}
		if !oldest.IsZero() {
			at(oldest.Add(lim.CheckpointEvery))
			at(oldest.Add(lim.StopAge))
		}
		if !stoppedAt.IsZero() {
			at(stoppedAt.Add(lim.CancelAfter))
		}
		if !inflight && len(pending) > 0 {
			at(retryAfter)
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case c := <-got:
			reading = false
			if len(c.b) > 0 {
				pending = append(pending, c.b...)
				pieces = append(pieces, piece{len(c.b), time.Now()})
				l.e.tr("buf", len(pending))
			}
			if c.err != nil {
				eof = true
				if c.err != io.EOF {
					streamErr = c.err
				}
			}
		case res := <-commitRes:
			if exit, err := onCommit(res); exit {
				timer.Stop()
				return err
			}
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return context.Cause(ctx)
		}
		timer.Stop()
	}
}

type commitDone struct {
	err error
	at  time.Time // worker timestamp at publication, not the DB commit time
}

// interruptSelf closes this runtime's own attempt as interrupted once storage
// accepts a commit again. Until then the task cannot be picked, so no retry
// can start.
func (l *Lease) interruptSelf(ctx context.Context, t *task) error {
	for {
		err := l.Commit(ctx, func(tx pgx.Tx) error { return closeInterrupted(ctx, tx, t.id, t.attempt) })
		if err == nil {
			l.e.tr("interrupted", 0)
			return nil
		}
		if errors.Is(err, ErrFenced) || ctx.Err() != nil {
			return errOr(ctx, err)
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

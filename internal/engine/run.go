package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---- tools (P2 "Tool calls and replay") ------------------------------------

// Tool is a registered tool. Replay defaults to unsafe.
type Tool struct {
	Version        int
	Replay         string // "safe" or anything else = unsafe
	CompatibleWith func(stored int) bool
	Run            func(ctx context.Context, args json.RawMessage, opKey string) (any, error)
}

func (t Tool) replay() string {
	if t.Replay == "safe" {
		return "safe"
	}
	return "unsafe"
}

// runTool commits the intent before running. After an interrupted attempt it
// reruns only if the stored and current declarations are safe and the version
// is the same or declared compatible; otherwise it returns "interrupted".
// The returned error is infrastructure only (fence, storage).
func (l *Lease) runTool(ctx context.Context, t *task) (Outcome, error) {
	var in struct {
		Tool string          `json:"tool"`
		Args json.RawMessage `json:"args"`
	}
	if err := json.Unmarshal(t.input, &in); err != nil {
		return Done(map[string]string{"error": "bad tool input"}), nil
	}
	tool, ok := l.e.Tools[in.Tool]
	if !ok {
		return Done(map[string]string{"error": "unknown tool " + in.Tool}), nil
	}
	opKey := fmt.Sprintf("%s:%d", l.Session, t.id)
	var storedVer int
	var storedReplay string
	err := l.e.Pool.QueryRow(ctx, `SELECT tool_version, replay FROM arclet_core.intent WHERE task_id=$1`, t.id).Scan(&storedVer, &storedReplay)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if err := l.Commit(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO arclet_core.intent(task_id, tool, tool_version, replay, args, op_key)
				VALUES ($1,$2,$3,$4,$5,$6)`, t.id, in.Tool, tool.Version, tool.replay(), nullJSON(in.Args), opKey)
			return err
		}); err != nil {
			return Outcome{}, err
		}
	case err != nil:
		return Outcome{}, err
	default:
		compatible := tool.Version == storedVer || (tool.CompatibleWith != nil && tool.CompatibleWith(storedVer))
		if !(storedReplay == "safe" && tool.replay() == "safe" && compatible) {
			return Done(map[string]any{"interrupted": true, "note": "may have partially run"}), nil
		}
	}
	res, err := tool.Run(ctx, in.Args, opKey)
	if ctx.Err() != nil {
		return Outcome{}, context.Cause(ctx)
	}
	if err != nil {
		return Done(map[string]string{"error": err.Error()}), nil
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

// Model opens a streaming call. Reads return at most len(p) bytes, which the
// runtime sets to Limits.ChunkMax.
type Model interface {
	Open(ctx context.Context, input json.RawMessage) (io.ReadCloser, error)
}

func (l *Lease) runModel(ctx context.Context, t *task) error {
	lim := l.e.Lim
	mctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st, err := l.e.Model.Open(mctx, t.input)
	if err != nil {
		return l.finish(ctx, t, Done(map[string]string{"error": err.Error()}), nil)
	}
	l.e.tr("open", 0)
	type chunk struct {
		b   []byte
		err error
	}
	req := make(chan struct{})
	got := make(chan chunk)
	go func() {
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

	var all strings.Builder
	var buf []byte
	var bufSince, stoppedAt time.Time
	pending, eof := false, false
	var streamErr error
	tick := time.NewTicker(lim.CheckpointEvery / 4)
	defer tick.Stop()

	flush := func(tx pgx.Tx) error {
		if len(buf) == 0 {
			return nil
		}
		_, err := tx.Exec(ctx, `INSERT INTO arclet_core.live(task_id, attempt_no, text) VALUES ($1,$2,$3)
			ON CONFLICT (task_id, attempt_no) DO UPDATE SET text = live.text || EXCLUDED.text`, t.id, t.attempt, string(buf))
		return err
	}
	committed := func() {
		l.e.tr("commit", len(buf))
		all.Write(buf)
		buf, stoppedAt = buf[:0], time.Time{}
	}

	for {
		if l.draining.Load() {
			cancel()
			if err := l.Commit(ctx, func(tx pgx.Tx) error {
				if err := flush(tx); err != nil {
					return err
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
			committed()
			return nil
		}

		var age time.Duration
		if len(buf) > 0 {
			age = time.Since(bufSince)
		}
		stopped := len(buf) >= lim.StopBytes || age >= lim.StopAge
		if stopped && stoppedAt.IsZero() {
			stoppedAt = time.Now()
			l.e.tr("stop", len(buf))
		}
		if !stopped && !pending && !eof {
			select {
			case req <- struct{}{}:
				pending = true
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		}
		done := eof && !pending
		if len(buf) >= lim.CheckpointBytes || age >= lim.CheckpointEvery || (done && len(buf) > 0) {
			if err := l.Commit(ctx, flush); err == nil {
				committed()
			} else {
				if errors.Is(err, ErrFenced) || ctx.Err() != nil {
					return errOr(ctx, err)
				}
				if !stoppedAt.IsZero() && time.Since(stoppedAt) >= lim.CancelAfter {
					cancel()
					l.e.tr("cancel", len(buf))
					return l.interruptSelf(ctx, t)
				}
			}
		}
		if done && len(buf) == 0 {
			if streamErr != nil {
				return l.finish(ctx, t, Done(map[string]string{"error": streamErr.Error()}), func(tx pgx.Tx) error {
					return closeAborted(ctx, tx, t.id, t.attempt)
				})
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
		select {
		case c := <-got:
			pending = false
			if len(c.b) > 0 {
				if len(buf) == 0 {
					bufSince = time.Now()
				}
				buf = append(buf, c.b...)
				l.e.tr("buf", len(buf))
			}
			if c.err != nil {
				eof = true
				if c.err != io.EOF {
					streamErr = c.err
				}
			}
		case <-tick.C:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// interruptSelf closes this runtime's own attempt as interrupted once storage
// accepts a commit again. Until then no retry can start.
func (l *Lease) interruptSelf(ctx context.Context, t *task) error {
	for {
		err := l.Commit(ctx, func(tx pgx.Tx) error { return closeInterrupted(ctx, tx, t.id, t.attempt) })
		if err == nil || errors.Is(err, ErrFenced) || ctx.Err() != nil {
			return errOr(ctx, err)
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

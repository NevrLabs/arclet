package engine

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"
)

func TestCancelTurnTool(t *testing.T) {
	for _, mode := range []string{"queued", "picked", "running", "takeover"} {
		t.Run(mode, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
			defer stop()
			dsn := newDB(t)
			e, other := newEngine(t, dsn, "worker", fastLimits()), newEngine(t, dsn, "other", fastLimits())
			var calls atomic.Int32
			started := make(chan struct{})
			tool := schemaTool("safe", func(work context.Context, _ json.RawMessage, _ string) (any, error) {
				if calls.Add(1) == 1 && (mode == "running" || mode == "takeover") {
					close(started)
					<-work.Done()
					return nil, work.Err()
				}
				return "ran", nil
			})
			e.Tools["t"], other.Tools["t"] = tool, tool
			e.Model = &toolModel{step: oneRound(callJSON("c1", "t", "{}"))}
			must(t, e.CreateSession(ctx, "s"))
			id, err := e.SubmitTurn(ctx, "s", "r", "first", "")
			must(t, err)
			l, err := e.Acquire(ctx, "s")
			must(t, err)
			// Advance the real turn through its model step and durable child spawn,
			// stopping before Drive can pick the child.
			for range 2 {
				parent, err := l.pick(ctx)
				must(t, err)
				if parent == nil || parent.id != id {
					t.Fatal("turn was not picked")
				}
				must(t, l.runAdmission(ctx, parent))
			}
			child := q[int64](t, e, `SELECT id FROM arclet_core.task WHERE parent_id=$1`, id)
			var picked *task
			var drive chan error
			if mode == "picked" {
				picked, err = l.pick(ctx)
				must(t, err)
				if picked == nil || picked.id != child {
					t.Fatal("tool was not picked")
				}
			} else if mode == "running" || mode == "takeover" {
				work, interrupt := context.WithCancel(ctx)
				defer interrupt()
				drive = make(chan error, 1)
				go func() { drive <- l.Drive(work) }()
				select {
				case <-started:
				case <-ctx.Done():
					t.Fatal("tool did not start")
				}
				if mode == "takeover" {
					interrupt()
					wantEq(t, "interrupted Drive", <-drive, context.Canceled)
					wantEq(t, "unsettled attempt", attempts(t, e, child), "running")
					expire(t, e, "s")
				}
			}
			must(t, other.Cancel(ctx, "s", "r"))
			count := int32(0)
			wantAttempts := ""
			switch mode {
			case "picked":
				// Bypass the polling wrapper to prove the fenced start check itself.
				must(t, l.run(ctx, picked))
				wantAttempts = "done"
			case "running":
				select {
				case err := <-drive:
					must(t, err)
				case <-time.After(time.Second):
					t.Error("Stop did not cancel the running tool context")
				}
				count, wantAttempts = 1, "done"
			case "takeover":
				l, err = other.Acquire(ctx, "s")
				must(t, err)
				count, wantAttempts = 1, "done"
			}
			if mode != "running" {
				must(t, l.Drive(ctx))
			}
			if got := calls.Load(); got != count {
				t.Errorf("tool invocations = %d, want %d", got, count)
			}
			wantJSON(t, e, id, `{"cancelled":true}`)
			wantJSON(t, e, child, `{"cancelled":true}`)
			wantEq(t, "attempts", attempts(t, e, child), wantAttempts)
			wantEq(t, "no crash charged", crashes(t, e, child), 0)
			wantEq(t, "intents", q[int32](t, e, `SELECT count(*)::int FROM arclet_core.intent WHERE task_id=$1`, child), count)
			wantEq(t, "provider requests", e.Model.(*toolModel).requests(), 1)
			wantEq(t, "no answer", q[int](t, e, `SELECT count(*)::int FROM arclet_core.entry WHERE task_id=$1 AND kind='answer'`, id), 0)
		})
	}
}

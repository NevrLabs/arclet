package engine

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestEditorResultFinish(t *testing.T) {
	const projection = `{"providers":[{"label":"B3 finish fixture"}]}`
	for _, mode := range []string{"waiting", "cancel_first", "no_wait"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			dsn := newDB(t)
			e, other := newEngine(t, dsn, "worker", fastLimits()), newEngine(t, dsn, "other", fastLimits())
			must(t, e.CreateSession(ctx, "s"))
			rootID, err := e.SubmitTurn(ctx, "s", "r", "first", "")
			must(t, err)
			l, err := e.Acquire(ctx, "s")
			must(t, err)
			root, err := l.pick(ctx)
			must(t, err)
			if root == nil || root.id != rootID {
				t.Fatal("fixture root was not picked")
			}
			must(t, l.finish(ctx, root, Spawn(turnState{Steps: 1}, "tool", toolInput{
				Tool: "orchestrator_capabilities", Args: json.RawMessage(`{}`),
			}), nil))
			child, err := l.pick(ctx)
			must(t, err)
			if child == nil || child.kind != "tool" || child.parent == nil || *child.parent != rootID || child.attempt != 1 {
				t.Fatal("fixture editor child was not picked")
			}
			wantEq(t, "root waiting", taskState(t, e, rootID), "waiting")
			wantEq(t, "child running", taskState(t, e, child.id), "running")
			wantEq(t, "child attempt running", attempts(t, e, child.id), "running")

			switch mode {
			case "cancel_first":
				must(t, other.Cancel(ctx, "s", "r"))
			case "no_wait":
				// Isolate the parent guard: Cancel already closes the child,
				// whereas this fixture leaves its picked attempt running.
				_, err := other.Pool.Exec(ctx, `UPDATE arclet_core.task SET state='ready' WHERE id=$1`, rootID)
				must(t, err)
			}
			// Inject only the synthetic outcome, not a tool registration or call.
			err = l.finish(ctx, child, Done(json.RawMessage(projection)), nil)
			if mode != "no_wait" {
				must(t, err)
			}
			signal := q[string](t, other, `SELECT coalesce(signal_value::text,'') FROM arclet_core.task WHERE id=$1`, rootID)
			switch mode {
			case "waiting":
				wantJSON(t, other, child.id, projection)
				wantEq(t, "root woken", taskState(t, other, rootID), "ready")
				wantEq(t, "root received projection", q[bool](t, other, `SELECT $1::jsonb = $2::jsonb`, signal, projection), true)
				wantEq(t, "child attempt settled", attempts(t, other, child.id), "done")
			case "cancel_first":
				wantJSON(t, other, rootID, `{"cancelled":true}`)
				wantJSON(t, other, child.id, `{"cancelled":true}`)
				wantEq(t, "child attempt closed", attempts(t, other, child.id), "done")
			case "no_wait":
				wantEq(t, "root unchanged", taskState(t, other, rootID), "ready")
				if q[bool](t, other, `SELECT coalesce(result = $2::jsonb,false) FROM arclet_core.task WHERE id=$1`, child.id, projection) {
					t.Error("editor finish stored a projection without its waiting root")
				}
			}
			if mode != "waiting" {
				wantEq(t, "no parent signal", signal, "")
			}
			wantEq(t, "no committed answer", q[int](t, other, `SELECT count(*)::int FROM arclet_core.entry WHERE task_id=$1 AND kind='answer'`, rootID), 0)
		})
	}
}

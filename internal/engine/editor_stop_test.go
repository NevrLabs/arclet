package engine

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestCancelSettledEditorResult(t *testing.T) {
	const (
		editor     = "orchestrator_capabilities"
		label      = "B3 fixture provider"
		projection = `{"providers":[{"label":"B3 fixture provider","canRunChildTask":true}]}`
	)
	for _, mode := range []string{"signal", "checkpoint_after_takeover"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			dsn := newDB(t)
			e, other := newEngine(t, dsn, "worker", fastLimits()), newEngine(t, dsn, "other", fastLimits())
			must(t, e.CreateSession(ctx, "s"))
			root, err := e.SubmitTurn(ctx, "s", "r", "first", "")
			must(t, err)
			l, err := e.Acquire(ctx, "s")
			must(t, err)

			// Start at the durable child-finish boundary. No editor authority or
			// transport is needed to test how Cancel treats a settled result.
			seedChild := func(name string) int64 {
				in := mustJSON(toolInput{Tool: name, Args: json.RawMessage(`{}`)})
				return q[int64](t, e, `INSERT INTO arclet_core.task(session_id,parent_id,kind,state,input,result)
					VALUES ('s',$1,'tool','done',$2::jsonb,$3::jsonb) RETURNING id`, root, string(in), projection)
			}
			ordinary, child := seedChild("ordinary"), seedChild(editor)
			_, err = e.Pool.Exec(ctx, `INSERT INTO arclet_core.attempt(task_id,attempt_no,runtime_id,lease_generation,state)
				VALUES ($1,1,'worker',$3,'done'), ($1,2,'worker',$3,'done'), ($2,1,'worker',$3,'done')`, root, child, l.Gen)
			must(t, err)
			_, err = e.Pool.Exec(ctx, `INSERT INTO arclet_core.intent(task_id,tool,tool_version,replay,args,op_key)
				VALUES ($1,$2,1,'unsafe','{}','s:' || $1::bigint::text)`, child, editor)
			must(t, err)
			rawCalls := json.RawMessage("[" + callJSON("editor", editor, "{}") + "]")
			st := turnState{Steps: 1, Msgs: []message{{Role: "assistant", ToolCalls: rawCalls}}}
			must(t, json.Unmarshal(rawCalls, &st.Pending))
			_, err = e.Pool.Exec(ctx, `UPDATE arclet_core.task SET phase=2, state='ready', checkpoint=$2::jsonb,
				wait_result='child', signal_value=$3::jsonb WHERE id=$1`, root, string(mustJSON(st)), projection)
			must(t, err)
			wantJSON(t, e, child, projection)
			wantEq(t, "settled child woke root with projection", q[bool](t, e, `SELECT coalesce(signal_value=$2::jsonb,false)
				FROM arclet_core.task WHERE id=$1`, root, projection), true)

			step := 1
			if mode == "checkpoint_after_takeover" {
				e.Model = &toolModel{step: func([]wireMsg) (string, string) {
					return "", "[" + callJSON("next", "ordinary", "{}") + "]"
				}}
				picked, err := l.pick(ctx)
				must(t, err)
				if picked == nil || picked.id != root {
					t.Fatal("woken root was not picked")
				}
				must(t, l.runAdmission(ctx, picked))
				wantEq(t, "projection moved to checkpoint", q[bool](t, e, `SELECT signal_value IS NULL AND
					strpos(checkpoint::text,$2)>0 FROM arclet_core.task WHERE id=$1`, root, label), true)
				expire(t, e, "s")
				next, err := other.Acquire(ctx, "s")
				must(t, err)
				if next.Gen <= l.Gen {
					t.Fatal("lease did not advance on takeover")
				}
				l = next
				step = 2
			}

			intent := func() string {
				return q[string](t, other, `SELECT to_jsonb(i)::text FROM arclet_core.intent i WHERE task_id=$1`, child)
			}
			before := intent()
			must(t, other.Cancel(ctx, "s", "r"))
			must(t, other.Cancel(ctx, "s", "r"))
			picked, err := l.pick(ctx)
			must(t, err)
			if picked != nil {
				t.Fatalf("cancelled admission left runnable work: %d", picked.id)
			}
			wantJSON(t, other, root, `{"cancelled":true}`)
			wantJSON(t, other, ordinary, projection)
			wantEq(t, "completed child state", taskState(t, other, child), "done")
			wantEq(t, "completed child attempts", attempts(t, other, child), "done")
			wantEq(t, "immutable child intent", intent(), before)
			wantEq(t, "displayed step", q[int](t, other, `SELECT coalesce((checkpoint->>'steps')::int,0)
				FROM arclet_core.task WHERE id=$1`, root), step)
			wantEq(t, "no committed answer or answer outbox", q[int](t, other, `SELECT count(*)::int
				FROM arclet_core.entry e LEFT JOIN arclet_core.outbox o ON o.entry_id=e.id
				WHERE e.task_id=$1 AND e.kind='answer'`, root), 0)
			if !q[bool](t, other, `SELECT signal_value IS NULL AND wait_result IS NULL AND
				strpos(checkpoint::text,$2)=0 FROM arclet_core.task WHERE id=$1`, root, label) {
				t.Error("winning Cancel retained the editor signal or checkpoint")
			}
			wantJSON(t, other, child, `{"discarded":"parent_cancelled"}`)
		})
	}
}

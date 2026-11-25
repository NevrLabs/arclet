package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestEditorSpawnOnly(t *testing.T) {
	for _, later := range []bool{false, true} {
		name := "declared_batch"
		if later {
			name = "later_batch_reuses_id"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			dsn := newDB(t)
			e := newEngine(t, dsn, "worker", fastLimits())
			read := newEngine(t, dsn, "observer", fastLimits())
			must(t, e.CreateSession(ctx, "s"))
			root, err := e.SubmitTurn(ctx, "s", "r", "spawn fixture", "")
			must(t, err)
			lease, err := e.Acquire(ctx, "s")
			must(t, err)
			defer lease.Release(ctx)

			deadline := time.Now().Add(30 * time.Second)
			e.EditorReady = func(_ context.Context, session string, id int64) time.Time {
				if session == "s" && id == root {
					return deadline
				}
				return time.Time{}
			}
			e.EditorDeclarationCurrent = func(session string, id int64, original time.Time) bool {
				return session == "s" && id == root && original.Equal(deadline) && time.Now().Before(deadline)
			}
			e.Tools["echo"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
				return "ordinary", nil
			})
			e.Tools[editorToolName] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
				t.Error("reserved registry entry executed")
				return nil, nil
			})
			batch := []string{callJSON("shared", "echo", "{}")}
			if !later {
				batch = append(batch, callJSON("editor-a", editorToolName, "{}"), callJSON("editor-b", editorToolName, "{}"))
			}
			model := &toolModel{}
			model.step = func(_ []wireMsg) (string, string) {
				switch model.requests() {
				case 1:
					return "", "[" + strings.Join(batch, ",") + "]"
				case 2:
					if later {
						return "", "[" + callJSON("shared", editorToolName, "{}") + "]"
					}
				}
				return "finished", ""
			}
			e.Model = model

			run := func(id int64, phase, attempt int) {
				t.Helper()
				picked, err := lease.pick(ctx)
				must(t, err)
				if picked == nil || picked.id != id || picked.phase != phase || picked.attempt != attempt {
					t.Fatalf("did not pick task %d at phase %d attempt %d", id, phase, attempt)
				}
				must(t, lease.runAdmission(ctx, picked))
			}
			reservedChildren := func() int {
				return q[int](t, read, `SELECT count(*)::int FROM arclet_core.task
					WHERE parent_id=$1 AND session_id='s' AND kind='tool' AND input->>'tool'=$2`, root, editorToolName)
			}
			run(root, 0, 1)
			wantEq(t, "first model request", model.requests(), 1)
			declared := make(map[string]int)
			for _, tool := range model.reqs[0].Tools {
				declared[tool.Function.Name]++
			}
			wantEq(t, "declared reserved tool", declared[editorToolName], 1)
			wantEq(t, "declared ordinary tool", declared["echo"], 1)
			wantEq(t, "no reserved child at Next", reservedChildren(), 0)
			run(root, 1, 2)
			ordinary := q[int64](t, read, `SELECT id FROM arclet_core.task
				WHERE parent_id=$1 AND input->>'tool'='echo'`, root)
			run(ordinary, 0, 1)
			wantJSON(t, read, ordinary, `"ordinary"`)
			if !time.Now().Before(deadline) {
				t.Fatal("fixture custody expired before the spawn decision")
			}
			run(root, 2, 3)
			wantChildren := 1
			if later {
				wantChildren = 0
				wantEq(t, "later model request", model.requests(), 2)
				for _, tool := range model.reqs[1].Tools {
					if tool.Function.Name == editorToolName {
						t.Fatal("later model request declared the reserved tool")
					}
				}
				run(root, 3, 4)
			}
			if !time.Now().Before(deadline) {
				t.Fatal("fixture custody expired during the spawn decision")
			}
			wantEq(t, "reserved children before the next pick", reservedChildren(), wantChildren)
			wantCalls := []string{"editor-a", "editor-b"}
			if later {
				wantCalls = []string{"shared"}
				wantEq(t, "no lease receipt for a later undeclared batch", lease.editorChild, int64(0))
			} else {
				stored := q[int64](t, read, `SELECT id FROM arclet_core.task
					WHERE parent_id=$1 AND session_id='s' AND kind='tool' AND input->>'tool'=$2`, root, editorToolName)
				wantEq(t, "lease receipt identifies the committed child", lease.editorChild, stored)
				wantEq(t, "no reserved intent before the next pick", q[int](t, read,
					`SELECT count(*)::int FROM arclet_core.intent WHERE task_id=$1`, stored), 0)
				wantEq(t, "parent waits before child pick", taskState(t, read, root), "waiting")
				wantEq(t, "inert direct child input", q[bool](t, read, `SELECT EXISTS (
					SELECT 1 FROM arclet_core.task WHERE parent_id=$1 AND session_id='s' AND kind='tool'
					AND state='ready' AND input->>'tool'=$2 AND input->'args'='{}'::jsonb
					AND (input->>'reply_bytes')::int > 0)`, root, editorToolName), true)
			}
			must(t, lease.Drive(ctx))
			wantEq(t, "no second editor child", reservedChildren(), wantChildren)
			// Intent-only: an eligible spawned child records an intent and
			// settles known-not-started; a denied pending call keeps the
			// paired refusal. Order the intent set deterministically.
			wantEq(t, "deterministic intent set", q[string](t, read, `SELECT coalesce(string_agg(i.tool, ',' ORDER BY i.tool), '')
				FROM arclet_core.intent i JOIN arclet_core.task c ON i.task_id=c.id WHERE c.parent_id=$1`, root),
				map[bool]string{false: "echo,orchestrator_capabilities", true: "echo"}[later])
			var notStarted, refused []string
			for _, msg := range model.reqs[model.requests()-1].Messages {
				if msg.Role != "tool" {
					continue
				}
				if canonical(msg.Content) == `{"error":"editor tool not started"}` {
					notStarted = append(notStarted, msg.ToolCallID)
				} else if canonical(msg.Content) == `{"error":"tool not offered"}` {
					refused = append(refused, msg.ToolCallID)
				}
			}
			wantStarted, wantRefused := []string{}, wantCalls
			if !later {
				wantStarted, wantRefused = []string{"editor-a"}, []string{"editor-b"}
			}
			wantEq(t, "known-not-started by call ID", strings.Join(notStarted, ","), strings.Join(wantStarted, ","))
			wantEq(t, "paired reserved refusals", strings.Join(refused, ","), strings.Join(wantRefused, ","))
			wantJSON(t, read, root, `{"text":"finished"}`)
		})
	}
}

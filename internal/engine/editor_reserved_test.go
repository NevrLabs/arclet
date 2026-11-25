package engine

import (
	"context"
	"encoding/json"
	"testing"
)

func TestReservedEditorTool(t *testing.T) {
	for _, mode := range []string{"fresh", "checkpoint", "direct"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			e := newEngine(t, newDB(t), "worker", fastLimits())
			var editorCalls, ordinaryCalls int
			reserved := schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
				editorCalls++
				return "fixture", nil
			})
			e.Tools[editorToolName] = reserved
			e.Tools["ordinary"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
				ordinaryCalls++
				return "ok", nil
			})
			call := callJSON("editor", editorToolName, "{}")
			model := &toolModel{step: oneRound(call, callJSON("control", "ordinary", "{}"))}
			e.Model = model
			must(t, e.CreateSession(ctx, "s"))
			var id int64
			var err error
			if mode == "direct" {
				id, err = e.Submit(ctx, "s", "r", "tool", toolInput{Tool: editorToolName, Args: json.RawMessage(`{}`)})
			} else {
				id, err = e.SubmitTurn(ctx, "s", "r", "first", "")
			}
			must(t, err)
			if mode == "checkpoint" {
				// Resume a pending call whose old ordinary fingerprint still matches.
				raw := json.RawMessage("[" + call + "]")
				st := turnState{Steps: 1, Msgs: []message{{Role: "assistant", ToolCalls: raw}},
					Offered: map[string]string{editorToolName: reserved.authority()}}
				must(t, json.Unmarshal(raw, &st.Pending))
				_, err := e.Pool.Exec(ctx, `UPDATE arclet_core.task SET phase=1, checkpoint=$2 WHERE id=$1`, id, mustJSON(st))
				must(t, err)
			}
			lease, err := e.Acquire(ctx, "s")
			must(t, err)
			must(t, lease.Drive(ctx))
			if mode != "direct" {
				for _, request := range model.reqs {
					for _, tool := range request.Tools {
						if tool.Function.Name == editorToolName {
							t.Error("ordinary registry declared the reserved tool")
						}
					}
				}
				wantEq(t, "ordinary control invocations", ordinaryCalls, map[string]int{"fresh": 1, "checkpoint": 0}[mode])
				if n := q[int](t, e, `SELECT count(*)::int FROM arclet_core.task WHERE parent_id=$1 AND input->>'tool'=$2`, id, editorToolName); n != 0 {
					t.Error("ordinary authority spawned a reserved child")
				}
			}
			if editorCalls != 0 || q[int](t, e, `SELECT count(*)::int FROM arclet_core.intent WHERE tool=$1`, editorToolName) != 0 {
				t.Error("ordinary authority started or recorded intent for the reserved tool")
			}
			switch mode {
			case "fresh":
				wantJSON(t, e, id, `{"text":"editor={\"error\":\"tool not offered\"};control=\"ok\""}`)
			case "checkpoint":
				wantJSON(t, e, id, `{"text":"editor={\"error\":\"tool not offered\"}"}`)
			case "direct":
				wantJSON(t, e, id, `{"error":"unknown tool orchestrator_capabilities"}`)
			}
		})
	}
}

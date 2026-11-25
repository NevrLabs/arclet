package engine

import (
	"context"
	"encoding/json"
	"testing"
)

func TestEditorModelArguments(t *testing.T) {
	for _, tc := range []struct {
		name, args string
		valid      bool
	}{
		{"extra", `{"search":"fixture marker"}`, false},
		{"spaced", `{ }`, false},
		{"null", `null`, false},
		{"canonical", `{}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			e := newEngine(t, newDB(t), "worker", fastLimits())
			const ordinaryArgs = `{"control":true}`
			calls := 0
			e.Tools["ordinary"] = schemaTool("safe", func(_ context.Context, args json.RawMessage, _ string) (any, error) {
				calls++
				if canonical(string(args)) != ordinaryArgs {
					t.Error("ordinary arguments changed")
				}
				return "ok", nil
			})
			model := &toolModel{step: oneRound(callJSON("editor", editorToolName, tc.args), callJSON("control", "ordinary", ordinaryArgs))}
			e.Model = model
			must(t, e.CreateSession(ctx, "s"))
			id, err := e.SubmitTurn(ctx, "s", "r", "first", "")
			must(t, err)
			lease, err := e.Acquire(ctx, "s")
			must(t, err)
			must(t, lease.Drive(ctx))
			if tc.valid {
				wantJSON(t, e, id, `{"text":"editor={\"error\":\"tool not offered\"};control=\"ok\""}`)
				wantEq(t, "ordinary invocations", calls, 1)
				return
			}
			wantEq(t, "no phase advance or persisted argument checkpoint", q[bool](t, e, `SELECT phase=0 AND checkpoint='null'::jsonb
				FROM arclet_core.task WHERE id=$1`, id), true)
			wantJSON(t, e, id, `{"error":"invalid tool calls from model"}`)
			wantEq(t, "model requests", model.requests(), 1)
			wantEq(t, "ordinary invocations", calls, 0)
			wantEq(t, "no child", q[int](t, e, `SELECT count(*)::int FROM arclet_core.task WHERE parent_id=$1`, id), 0)
			wantEq(t, "no intent", q[int](t, e, `SELECT count(*)::int FROM arclet_core.intent`), 0)
			wantEq(t, "no committed answer", q[int](t, e, `SELECT count(*)::int FROM arclet_core.entry WHERE task_id=$1 AND kind='answer'`, id), 0)
		})
	}
}

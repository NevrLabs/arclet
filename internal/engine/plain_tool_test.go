package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestPlainToolRegistration(t *testing.T) {
	const name = "local_probe"
	for _, mode := range []string{"duplicate", "standalone", "valid", "unsafe_local", "unsafe_mcp_without_validator"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			e := newEngine(t, newDB(t), "plain", fastLimits())
			calls, validations := 0, 0
			tool := schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
				calls++
				return "ran", nil
			})
			tool.TurnOnly = true
			tool.ValidateArgs = func(raw json.RawMessage) bool {
				validations++
				_, ok := InputFields(raw)
				return ok
			}
			if mode == "unsafe_local" || mode == "unsafe_mcp_without_validator" {
				tool.Replay = "unsafe"
			}
			if mode == "unsafe_mcp_without_validator" {
				tool.ValidateArgs = nil
				must(t, e.SetMCPTools(map[string]Tool{name: tool}))
			} else {
				e.Tools[name] = tool
			}
			must(t, e.CreateSession(ctx, "s"))
			l, err := e.Acquire(ctx, "s")
			must(t, err)
			defer func() { must(t, l.Release(ctx)) }()

			if mode == "standalone" {
				id, err := e.Submit(ctx, "s", "r", "tool", toolInput{Tool: name, Args: json.RawMessage(`{}`)})
				must(t, err)
				must(t, l.Drive(ctx))
				wantEq(t, "standalone invocations", calls, 0)
				wantJSON(t, e, id, `{"error":"unknown tool local_probe"}`)
				return
			}

			args := `{"x":1}`
			if mode == "duplicate" {
				args = `{"x":1,"x":2}`
			}
			model := &toolModel{step: oneRound(callJSON("c", name, args))}
			e.Model = model
			id := submitContextTurn(t, e, l, "r", "probe", "")
			approval, err := e.PendingApproval(ctx, "s", "r")
			must(t, err)
			switch mode {
			case "duplicate":
				wantEq(t, "children for duplicate raw keys", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE parent_id=$1`, id), 0)
				wantEq(t, "duplicate invocations", calls, 0)
				wantEq(t, "raw arguments rejected by the tool validator", validations, 1)
				// The fake model can emit arguments the HTTP adapter would reject.
				// They cannot be safely projected into the next model request.
				wantJSON(t, e, id, `{"error":"redaction_unavailable"}`)
			case "unsafe_mcp_without_validator":
				wantEq(t, "MCP waits for approval", approval != nil, true)
				wantEq(t, "MCP invocations before approval", calls, 0)
			default:
				wantEq(t, "local waits for approval", approval != nil, false)
				wantEq(t, "local invocations", calls, 1)
				wantJSON(t, e, id, `{"text":"c=\"ran\""}`)
			}
		})
	}
}

func TestPlainToolReplyLimit(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "plain", fastLimits())
	must(t, e.CreateSession(ctx, "s"))
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	defer func() { must(t, l.Release(ctx)) }()

	const limit = 128
	output := strings.Repeat("\"", 48)
	stored := q[string](t, e, `SELECT $1::jsonb::text`, contextJSON(t, output))
	encoded := len(contextJSON(t, stored))
	if len(stored) > limit || encoded <= limit {
		t.Fatal("fixture must exceed only the encoded limit")
	}
	tool := schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) { return output, nil })
	tool.ReplyLimit = limit
	e.Tools["bounded_probe"] = tool
	e.Model = &toolModel{step: oneRound(callJSON("c", "bounded_probe", `{}`))}
	id := submitContextTurn(t, e, l, "r", "probe", "")
	wantJSON(t, e, id, `{"text":"c={\"error\":\"tool result exceeds context budget\"}"}`)
	child := q[int64](t, e, `SELECT id FROM arclet_core.task WHERE parent_id=$1 AND kind='tool'`, id)
	wantJSON(t, e, child, `{"error":"tool result exceeds context budget"}`)
	wantEq(t, "omission events", q[int](t, e, `SELECT count(*) FROM arclet_core.context_event
		WHERE root_task_id=$1 AND disposition='tool_result_omitted' AND reason='reply_bound'
		AND (details->>'bytes')::int=$2 AND (details->>'limit')::int=$3 AND details->>'call_digest'=$4`, id, encoded, limit, callDigest("c")), 1)
}

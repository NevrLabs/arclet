package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

func fixtureToolRule(t *testing.T, e *Engine, pattern, decision string) {
	t.Helper()
	must(t, e.SetSessionToolRule(t.Context(), "s", pattern, decision))
}

func TestSessionToolPolicyDeniedAndScoped(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "policy", fastLimits())
	calls := 0
	tool := schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
		calls++
		return "ran", nil
	})
	for _, name := range []string{"read_file", "read_history", "read_hidden", "search"} {
		e.Tools[name] = tool
	}
	must(t, e.CreateSession(ctx, "s"))
	must(t, e.CreateSession(ctx, "other"))
	fixtureToolRule(t, e, "*", "denied")
	fixtureToolRule(t, e, "read_*", "approved")
	fixtureToolRule(t, e, "read_h*", "denied")
	fixtureToolRule(t, e, "read_history", "approved")
	fixtureToolRule(t, e, "read_file", "denied")
	for _, tc := range []struct {
		session, offered, result string
		calls                    int
	}{
		{"s", "read_history", `{"error":"tool not offered"}`, 0},
		{"other", "read_file,read_hidden,read_history,search", `"ran"`, 1},
	} {
		model := &toolModel{step: oneRound(callJSON("c", "read_file", "{}"))}
		e.Model = model
		id, err := e.SubmitTurn(ctx, tc.session, "r", "probe", "")
		must(t, err)
		l, err := e.Acquire(ctx, tc.session)
		must(t, err)
		must(t, l.Drive(ctx))
		must(t, l.Release(ctx))
		var offered string
		for _, d := range model.reqs[0].Tools {
			if offered != "" {
				offered += ","
			}
			offered += d.Function.Name
		}
		wantEq(t, "declared tools", offered, tc.offered)
		wantJSON(t, e, id, fmt.Sprintf(`{"text":%q}`, "c="+tc.result))
		wantEq(t, "invocations", calls, tc.calls)
		wantEq(t, "intents", q[int](t, e, `SELECT count(*) FROM arclet_core.intent`), tc.calls)
	}
}

func TestSessionToolPolicyDurableWait(t *testing.T) {
	for _, mode := range []string{"restart", "offer_ask_then_allow", "forged_child_authority", "spawn_approved_then_ask", "spawn_approved_then_deny", "deny_after_allow", "timeout", "changed_args", "approved_lost_result", "allowed_lost_result", "builtin_ask"} {
		t.Run(mode, func(t *testing.T) {
			const args = `{"label":"original"}`
			name := "mcp__fixture__probe"
			if mode == "builtin_ask" {
				name = "read_file"
			}
			ctx, dsn := t.Context(), newDB(t)
			a := newEngine(t, dsn, "before", fastLimits())
			calls := 0
			tool := schemaTool("unsafe", func(context.Context, json.RawMessage, string) (any, error) {
				calls++
				return "ran", nil
			})
			tool.ValidateArgs = func(json.RawMessage) bool { return true }
			tool.Scope = "fixture peer catalog"
			install := func(e *Engine) {
				if mode == "builtin_ask" {
					builtin := tool
					builtin.ValidateArgs, builtin.Replay = nil, "safe"
					e.Tools[name] = builtin
				} else {
					must(t, e.SetMCPTools(map[string]Tool{name: tool}))
				}
				e.Model = &toolModel{step: oneRound(callJSON("c", name, args))}
			}
			install(a)
			must(t, a.CreateSession(ctx, "s"))
			if mode == "builtin_ask" {
				fixtureToolRule(t, a, name, "ask")
			}
			if mode == "approved_lost_result" || mode == "spawn_approved_then_ask" || mode == "spawn_approved_then_deny" {
				fixtureToolRule(t, a, name, "approved")
			}
			id, err := a.SubmitTurn(ctx, "s", "r", "probe", "")
			must(t, err)
			l, err := a.Acquire(ctx, "s")
			must(t, err)
			for i := range 2 {
				p, err := l.pick(ctx)
				must(t, err)
				if p == nil || p.id != id {
					t.Fatal("turn not picked")
				}
				must(t, l.runAdmission(ctx, p))
				if i == 0 && (mode == "offer_ask_then_allow" || mode == "forged_child_authority") {
					fixtureToolRule(t, a, name, "approved")
				}
			}
			if mode == "forged_child_authority" {
				// The child must match the root's persisted ask offer, not just the live registry.
				tag, err := a.Pool.Exec(ctx, `UPDATE arclet_core.task SET input=jsonb_set(input,'{authority}',
					to_jsonb(substr(input->>'authority',5))) WHERE kind='tool' AND input->>'authority' LIKE 'ask:%'`)
				must(t, err)
				wantEq(t, "forged children", tag.RowsAffected(), int64(1))
				must(t, l.Drive(ctx))
				wantEq(t, "forged invocations", calls, 0)
				wantEq(t, "forged intents", q[int](t, a, `SELECT count(*) FROM arclet_core.intent`), 0)
				wantJSON(t, a, id, `{"text":"c={\"error\":\"tool not offered\"}"}`)
				return
			}
			if mode == "spawn_approved_then_deny" {
				fixtureToolRule(t, a, name, "denied")
				must(t, l.Drive(ctx))
				wantEq(t, "invocations after deny", calls, 0)
				wantEq(t, "intents after deny", q[int](t, a, `SELECT count(*) FROM arclet_core.intent`), 0)
				wantJSON(t, a, id, `{"text":"c={\"error\":\"tool not offered\"}"}`)
				model := a.Model.(*toolModel)
				wantEq(t, "next-step declarations", len(model.reqs[1].Tools), 0)
				return
			}
			if mode == "spawn_approved_then_ask" {
				fixtureToolRule(t, a, name, "ask")
			}
			restart := func() {
				expire(t, a, "s")
				a = newEngine(t, dsn, "after", fastLimits())
				install(a)
				l, err = a.Acquire(ctx, "s")
				must(t, err)
			}
			if mode != "approved_lost_result" {
				must(t, l.Drive(ctx))
				wantEq(t, "invocations before approval", calls, 0)
				wantEq(t, "intents before approval", q[int](t, a, `SELECT count(*) FROM arclet_core.intent`), 0)
				raw, err := a.PendingApproval(ctx, "s", "r")
				must(t, err)
				if raw == nil {
					t.Fatal("no durable tool approval")
				}
				var d approvalDescriptor
				must(t, json.Unmarshal(raw, &d))
				if mode == "restart" {
					restart()
					after, err := a.PendingApproval(ctx, "s", "r")
					must(t, err)
					wantEq(t, "approval across takeover", string(after), string(raw))
				}
				if mode == "timeout" {
					_, err := a.Pool.Exec(ctx, `UPDATE arclet_core.task SET wake_at=clock_timestamp()-interval '1 second' WHERE id=$1`, d.Task)
					must(t, err)
					_, err = a.Pool.Exec(ctx, `UPDATE arclet_core.task SET checkpoint=jsonb_set(checkpoint,'{approval,deadline}',to_jsonb(wake_at)) WHERE id=$1`, d.Task)
					must(t, err)
					must(t, l.Drive(ctx))
					wantJSON(t, a, id, `{"text":"c={\"error\":\"approval_expired\"}"}`)
					wantEq(t, "expired invocations", calls, 0)
					return
				}
				st, err := a.Signal(ctx, "s", "r", "fixture", d.Task, d.Wait, d.Name, d.Bind, "allow_once")
				must(t, err)
				wantEq(t, "approval receipt", st, Delivered)
				if mode == "deny_after_allow" {
					fixtureToolRule(t, a, name, "denied")
					must(t, l.Drive(ctx))
					wantEq(t, "revoked invocations", calls, 0)
					wantEq(t, "revoked intents", q[int](t, a, `SELECT count(*) FROM arclet_core.intent`), 0)
					wantJSON(t, a, id, `{"text":"c={\"error\":\"tool not offered\"}"}`)
					return
				}
				if mode == "changed_args" {
					_, err := a.Pool.Exec(ctx, `UPDATE arclet_core.task SET input=jsonb_set(input,'{args,label}','"changed"') WHERE id=$1`, d.Task)
					must(t, err)
					must(t, l.Drive(ctx))
					wantEq(t, "changed invocations", calls, 0)
					wantEq(t, "changed intents", q[int](t, a, `SELECT count(*) FROM arclet_core.intent`), 0)
					return
				}
			}
			result := `"ran"`
			if mode == "approved_lost_result" || mode == "allowed_lost_result" {
				p, err := l.pick(ctx)
				must(t, err)
				if p == nil || p.kind != "tool" {
					t.Fatal("tool not picked for intent")
				}
				out, err := l.runTool(ctx, p) // dispatch, but leave the result uncommitted
				must(t, err)
				wantEq(t, "fresh result", string(out.result), result)
				wantEq(t, "invocations before crash", calls, 1)
				restart()
				result = canonical(interruptedResult)
			}
			must(t, l.Drive(ctx))
			wantEq(t, "total invocations", calls, 1)
			wantReplay := "unsafe"
			if mode == "builtin_ask" {
				wantReplay = "safe"
			}
			wantEq(t, "intent replay", q[string](t, a, `SELECT replay FROM arclet_core.intent`), wantReplay)
			wantJSON(t, a, id, fmt.Sprintf(`{"text":%q}`, "c="+result))
		})
	}
}

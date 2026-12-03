package engine

import (
	"context"
	"encoding/json"
	"testing"
)

// Use a plain local registration to exercise the real policy independently of
// Linux sandbox qualification. The live test separately uses the real shell.
func TestShellPolicy(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "shell-policy", fastLimits())
	calls := 0
	e.Tools["shell"] = schemaTool("unsafe", func(context.Context, json.RawMessage, string) (any, error) {
		calls++
		return "ran", nil
	})
	must(t, e.CreateSession(ctx, "s"))
	e.Model = &toolModel{step: oneRound(callJSON("c", "shell", `{"command":"echo hi"}`))}
	_, err := e.SubmitTurn(ctx, "s", "r", "probe", "")
	must(t, err)
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	must(t, l.Drive(ctx))
	if calls != 0 {
		t.Fatalf("shell ran %d time(s) without approval", calls)
	}
	wantEq(t, "intents before approval", q[int](t, e, `SELECT count(*) FROM arclet_core.intent`), 0)
	raw, err := e.PendingApproval(ctx, "s", "r")
	must(t, err)
	if raw == nil {
		t.Fatal("no durable shell approval")
	}
	var d approvalDescriptor
	must(t, json.Unmarshal(raw, &d))
	st, err := e.Signal(ctx, "s", "r", "fixture", d.Task, d.Wait, d.Name, d.Bind, "allow_once")
	must(t, err)
	wantEq(t, "approval receipt", st, Delivered)
	must(t, l.Drive(ctx))
	wantEq(t, "invocations after approval", calls, 1)
}

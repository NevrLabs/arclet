package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

// fixturePlanTool stands in for the registered update_plan built-in: the census
// decides by name, and this package cannot import internal/tools.
func fixturePlanTool(runs *int) Tool {
	return Tool{Version: 1, Replay: "safe", Description: "d", Schema: json.RawMessage(`{"type":"object"}`),
		Scope: "arclet:update_plan/v1", Run: func(context.Context, json.RawMessage, string) (any, error) {
			*runs++
			return map[string]bool{"ok": true}, nil
		}}
}

func TestPlanToolFitsUnderDeclarationCap(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "plan-cap", fastLimits())
	must(t, e.CreateSession(ctx, "s"))
	var runs int
	fixtures := 0
	addFixtures := func(n int) {
		for fixtures < n {
			e.Tools[fmt.Sprintf("fixture_%02d", fixtures)] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
				return "ran", nil
			})
			fixtures++
		}
	}
	// 30 ordinary fixtures + the editor reservation + one MCP declaration is
	// the pre-G13 exact cap: without the plan tool, 32.
	addFixtures(30)
	e.Tools[PlanToolName] = fixturePlanTool(&runs)
	mcp := map[string]Tool{"mcp_fixture": schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
		runs++
		return "mcp ran", nil
	})}
	must(t, e.SetMCPTools(mcp))
	if _, ok := e.mcpSnapshot()["mcp_fixture"]; !ok {
		t.Fatal("the MCP source was rejected at the declaration cap")
	}
	rules, err := sessionToolRules(ctx, e.Pool, "s")
	must(t, err)
	// The census includes the editor reservation; the editor declaration itself
	// is only present when a turn declares it, so the wire list is 31 here.
	decls, offered := e.toolDecls(ctx, "s", false, rules)
	wantEq(t, "declarations at the cap", len(decls), 31)
	if _, ok := offered[PlanToolName]; ok {
		t.Fatal("the plan tool displaced an existing declaration at the cap")
	}
	if _, ok := offered["mcp_fixture"]; !ok {
		t.Fatal("the MCP source was not offered at the cap")
	}
	// The source still dispatches at the cap.
	e.Model = &toolModel{step: oneRound(callJSON("c", "mcp_fixture", "{}"))}
	_, err = e.SubmitTurn(ctx, "s", "r", "probe", "")
	must(t, err)
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	must(t, l.Drive(ctx))
	must(t, l.Release(ctx))
	wantEq(t, "mcp calls", runs, 1)

	// One free slot: the plan is offered exactly once.
	delete(e.Tools, "fixture_29")
	decls, offered = e.toolDecls(ctx, "s", false, rules)
	wantEq(t, "declarations with one free slot", len(decls), 31)
	wantEq(t, "plan offers", countName(decls, PlanToolName), 1)
	if _, ok := offered[PlanToolName]; !ok {
		t.Fatal("the plan tool was not offered with a free slot")
	}

	// A session denied rule removes it.
	must(t, e.SetSessionToolRule(ctx, "s", PlanToolName, ToolDenied))
	rules, err = sessionToolRules(ctx, e.Pool, "s")
	must(t, err)
	_, offered = e.toolDecls(ctx, "s", false, rules)
	if _, ok := offered[PlanToolName]; ok {
		t.Fatal("a denied rule did not remove the plan tool")
	}
}

// countName counts declarations of one tool name.
func countName(decls []any, name string) int {
	n := 0
	for _, d := range decls {
		if fn, ok := d.(map[string]any)["function"].(map[string]any); ok && fn["name"] == name {
			n++
		}
	}
	return n
}

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestMCPRegistryRejectsStaleChildAuthority(t *testing.T) {
	for _, removed := range []bool{false, true} {
		t.Run(fmt.Sprintf("removed=%t", removed), func(t *testing.T) {
			const name = "mcp__fixture__probe"
			ctx := t.Context()
			e := newEngine(t, newDB(t), "registry", fastLimits())
			calls := 0
			old := schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
				calls++
				return "old", nil
			})
			old.ValidateArgs = func(json.RawMessage) bool { return true }
			old.Scope = "old peer catalog"
			next := old // Same declaration and version; only the catalog digest changes.
			next.Scope = "new peer catalog"
			next.Run = func(context.Context, json.RawMessage, string) (any, error) {
				calls++
				return "new", nil
			}
			must(t, e.SetMCPTools(map[string]Tool{name: old}))
			model := &toolModel{step: oneRound(callJSON("c1", name, "{}"))}
			e.Model = model
			must(t, e.CreateSession(ctx, "s"))
			id, err := e.SubmitTurn(ctx, "s", "r", "probe", "")
			must(t, err)
			l, err := e.Acquire(ctx, "s")
			must(t, err)
			for range 2 { // Commit the model's offer, then spawn the tool child.
				p, err := l.pick(ctx)
				must(t, err)
				if p == nil || p.id != id {
					t.Fatal("turn not picked")
				}
				must(t, l.runAdmission(ctx, p))
			}
			wantEq(t, "offered tool", model.reqs[0].Tools[0].Function.Name, name)
			wantEq(t, "spawned child authority", q[string](t, e, `SELECT input->>'authority' FROM arclet_core.task WHERE parent_id=$1`, id), old.authority())
			if removed {
				must(t, e.SetMCPTools(nil))
			} else {
				must(t, e.SetMCPTools(map[string]Tool{name: next}))
			}
			must(t, l.Drive(ctx))
			wantEq(t, "tool invocations", calls, 0)
			wantEq(t, "committed intents", q[int](t, e, `SELECT count(*) FROM arclet_core.intent`), 0)
			wantJSON(t, e, id, `{"text":"c1={\"error\":\"tool not offered\"}"}`)
			_, offered := e.toolDecls(t.Context(), "", true, sessionPolicy{})
			want := ""
			if !removed {
				want = next.authority()
			}
			wantEq(t, "next offer authority", offered[name], want)
		})
	}
}

func TestMCPRegistryWithdrawnCallSettlesInterrupted(t *testing.T) {
	const name = "mcp__fixture__probe"
	ctx := t.Context()
	e := newEngine(t, newDB(t), "registry", fastLimits())
	tool := schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
		return nil, ErrMCPWithdrawn // the source was withdrawn before the pipe write
	})
	tool.ValidateArgs = func(json.RawMessage) bool { return true }
	tool.Scope = "peer catalog"
	must(t, e.SetMCPTools(map[string]Tool{name: tool}))
	e.Model = &toolModel{step: oneRound(callJSON("c1", name, "{}"))}
	must(t, e.CreateSession(ctx, "s"))
	id, err := e.SubmitTurn(ctx, "s", "r", "probe", "")
	must(t, err)
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	must(t, l.Drive(ctx))
	wantEq(t, "committed intents", q[int](t, e, `SELECT count(*) FROM arclet_core.intent`), 1)
	wantJSON(t, e, id, `{"text":"c1=`+strings.ReplaceAll(interruptedJSON, `"`, `\"`)+`"}`)
}

func TestMCPRegistryDeclarationBoundsAndCollisions(t *testing.T) {
	tool := schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) { return nil, nil })
	e := &Engine{Tools: map[string]Tool{"builtin": tool}}
	next := make(map[string]Tool)
	for i := range 30 {
		next[fmt.Sprintf("tool-%02d", i)] = tool
	}
	must(t, e.SetMCPTools(next))
	decls, _ := e.toolDecls(t.Context(), "", true, sessionPolicy{})
	wantEq(t, "ordinary declarations", len(decls), 31)
	for _, name := range []string{"builtin", editorToolName, "write_file"} {
		if err := e.SetMCPTools(map[string]Tool{name: tool}); err == nil || err.Error() != "mcp tool alias collision" {
			t.Fatalf("collision on %q not rejected: %v", name, err)
		}
	}
	tooMany := make(map[string]Tool)
	for i := range 31 {
		tooMany[fmt.Sprintf("tool-%02d", i)] = tool
	}
	if err := e.SetMCPTools(tooMany); err == nil {
		t.Fatal("editor slot was not reserved")
	}
	tool.Description = strings.Repeat("d", 32<<10)
	if err := e.SetMCPTools(map[string]Tool{"tool-00": tool}); err == nil {
		t.Fatal("oversize MCP declarations accepted")
	}
	decls, _ = e.toolDecls(t.Context(), "", true, sessionPolicy{})
	wantEq(t, "failed swaps left registry intact", len(decls), 31)
}

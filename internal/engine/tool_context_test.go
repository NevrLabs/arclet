package engine

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const turnBudget = 65536

func contextJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	must(t, err)
	return string(b)
}

func submitContextTurn(t *testing.T, e *Engine, l *Lease, request, prompt, skill string) int64 {
	t.Helper()
	id, err := e.SubmitTurn(t.Context(), l.Session, request, prompt, skill)
	must(t, err)
	must(t, l.Drive(t.Context()))
	return id
}

func wantContextBudgetRefusal(t *testing.T, e *Engine, id int64, reason string, events int) {
	t.Helper()
	wantJSON(t, e, id, `{"error":"context_budget_exceeded"}`)
	wantEq(t, "terminal state", taskState(t, e, id), "done")
	wantEq(t, "context events", q[int](t, e, `SELECT count(*)::int FROM arclet_core.context_event WHERE root_task_id=$1`, id), events)
	wantEq(t, "budget refusal reason", q[string](t, e, `SELECT reason FROM arclet_core.context_event
		WHERE root_task_id=$1 AND task_id=$1 AND disposition='context_budget_exceeded'`, id), reason)
	wantEq(t, "no answer entry", q[int](t, e, `SELECT count(*)::int FROM arclet_core.entry WHERE task_id=$1 AND kind='answer'`, id), 0)
}

func TestTurnContextBoundary(t *testing.T) {
	// Keep the legacy case names. None reaches its tool-exchange boundary:
	// even the first historical pair is too large to retain verbatim.
	for _, name := range []string{"one byte under", "exactly full", "full refuses another exchange"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			e := newEngine(t, newDB(t), "a", fastLimits())
			must(t, e.CreateSession(ctx, "s"))
			l, err := e.Acquire(ctx, "s")
			must(t, err)
			defer func() { must(t, l.Release(ctx)) }()

			oldAnswer := strings.Repeat("<界", 7400) // 29,600 UTF-8 bytes, 66,600 escaped content bytes
			model := &toolModel{step: func(msgs []wireMsg) (string, string) {
				if msgs[len(msgs)-1].Content == "old" {
					return oldAnswer, ""
				}
				return "unexpected model request", "[" + callJSON("c界", "echo", `{"path":"é<"}`) + "]"
			}}
			e.Model = model
			old := submitContextTurn(t, e, l, "old", "old", "")
			wantJSON(t, e, old, contextJSON(t, map[string]string{"text": oldAnswer}))
			recent := submitContextTurn(t, e, l, "recent", "recent", "")
			wantContextBudgetRefusal(t, e, recent, "protected_suffix", 1)
			submitContextTurn(t, e, l, "note", `/remember note "界`, "")

			runs := 0
			e.Tools["echo"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
				runs++
				return "unexpected tool execution", nil
			})
			id := submitContextTurn(t, e, l, "target", `prompt\\界`, `skill<界`)
			wantContextBudgetRefusal(t, e, id, "protected_suffix", 1)
			wantEq(t, "model rounds including old answer", model.requests(), 1)
			wantEq(t, "tool runs", runs, 0)
			wantEq(t, "child rows", q[int](t, e, `SELECT count(*)::int FROM arclet_core.task WHERE parent_id IN ($1,$2)`, recent, id), 0)
		})
	}
}

func TestTurnContextMandatoryOverflow(t *testing.T) {
	e := newEngine(t, newDB(t), "a", fastLimits())
	ctx := t.Context()
	must(t, e.CreateSession(ctx, "s"))
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	defer func() { must(t, l.Release(ctx)) }()
	model := &toolModel{step: func([]wireMsg) (string, string) { return "unexpected", "" }}
	e.Model = model
	id := submitContextTurn(t, e, l, "r", strings.Repeat("<", 11000), "")
	wantEq(t, "model rounds", model.requests(), 0)
	wantJSON(t, e, id, `{"error":"context_budget_exceeded"}`)
}

func TestTurnContextDropsHistoryForTools(t *testing.T) {
	e := newEngine(t, newDB(t), "a", fastLimits())
	ctx := t.Context()
	must(t, e.CreateSession(ctx, "s"))
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	defer func() { must(t, l.Release(ctx)) }()
	oldAnswer := strings.Repeat("a", 25000)
	newAnswer := strings.Repeat("b", 1000)
	e.Model = &toolModel{step: func(msgs []wireMsg) (string, string) {
		if msgs[len(msgs)-1].Content == "old" {
			return oldAnswer, ""
		}
		return newAnswer, ""
	}}
	submitContextTurn(t, e, l, "old", "old", "")
	submitContextTurn(t, e, l, "new", "new", "")
	submitContextTurn(t, e, l, "note", "/remember note", "")
	output := strings.Repeat("c", 42000)
	calls := "[" + callJSON("c", "echo", "{}") + "]"
	e.Tools["echo"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) { return output, nil })
	model := &toolModel{step: func(msgs []wireMsg) (string, string) {
		if msgs[len(msgs)-1].Role == "user" {
			return "", calls
		}
		return "done", ""
	}}
	e.Model = model
	id := submitContextTurn(t, e, l, "r", "go", "skill")
	// The tool reply fits on its own, but the two prior pairs no longer fit
	// alongside it. Both are protected: there is no prefix to compact.
	wantContextBudgetRefusal(t, e, id, "protected_suffix", 2)
	wantEq(t, "model rounds", model.requests(), 1)
	want := []wireMsg{
		{Role: "system", Content: "skill"},
		{Role: "user", Content: "Saved session note:\nnote\n\nold"},
		{Role: "assistant", Content: oldAnswer},
		{Role: "user", Content: "new"},
		{Role: "assistant", Content: newAnswer},
		{Role: "user", Content: "go"},
	}
	if got := model.reqs[0].Messages; !reflect.DeepEqual(got, want) {
		t.Errorf("initial context: %d messages; want skill, both complete pairs with the note on the oldest, then prompt", len(got))
	}
	wantEq(t, "child rows", q[int](t, e, `SELECT count(*)::int FROM arclet_core.task WHERE parent_id=$1`, id), 1)
	child := q[int64](t, e, `SELECT id FROM arclet_core.task WHERE parent_id=$1 AND kind='tool' AND state='done'`, id)
	wantJSON(t, e, child, contextJSON(t, output))
}

func TestTurnContextOversizeChild(t *testing.T) {
	for _, name := range []string{"success", "error", "would consume sibling space", "expands in jsonb"} {
		t.Run(name, func(t *testing.T) {
			e := newEngine(t, newDB(t), "a", fastLimits())
			ctx := t.Context()
			must(t, e.CreateSession(ctx, "s"))
			l, err := e.Acquire(ctx, "s")
			must(t, err)
			defer func() { must(t, l.Release(ctx)) }()
			const marker = "giant child content"
			// The result fits as stored JSON, but not as a JSON string inside the messages array.
			output := marker + strings.Repeat("界\n\"", 8400)
			if name == "would consume sibling space" {
				firstOnly := []wireMsg{
					{Role: "user", Content: "go"},
					{Role: "assistant", Content: "looking", ToolCalls: json.RawMessage("[" + callJSON("first", "big", "{}") + "," + callJSON("second", "small", "{}") + "]")},
					{Role: "tool", ToolCallID: "first", Content: `"` + marker + `"`},
				}
				output = marker + strings.Repeat("z", turnBudget-len(contextJSON(t, firstOnly)))
			}
			e.Tools["big"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
				switch name {
				case "error":
					return nil, errors.New(output)
				case "expands in jsonb":
					// PostgreSQL expands the number to 66,001 digits, not 7 bytes.
					return json.RawMessage(`{"marker":"` + marker + `","n":1e66000}`), nil
				}
				return output, nil
			})
			e.Tools["small"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) { return "ok", nil })
			model := &toolModel{step: oneRound(callJSON("first", "big", "{}"), callJSON("second", "small", "{}"))}
			e.Model = model
			id := submitContextTurn(t, e, l, "r", "go", "")
			if leaked := q[int](t, e, `SELECT count(*)::int FROM arclet_core.task WHERE (id=$1 OR parent_id=$1)
				AND (strpos(coalesce(result::text,''), $2)>0 OR strpos(coalesce(checkpoint::text,''), $2)>0 OR strpos(coalesce(signal_value::text,''), $2)>0)`, id, marker); leaked != 0 {
				t.Errorf("oversized child payload persisted in %d task rows", leaked)
			}
			wantEq(t, "model rounds", model.requests(), 2)
			got := model.reqs[1].Messages
			if size := len(contextJSON(t, got)); size > turnBudget || len(got) != 4 {
				t.Fatalf("context: %d bytes and %d messages, want <=%d bytes and all four messages", size, len(got), turnBudget)
			}
			wantEq(t, "first reply ID", got[2].ToolCallID, "first")
			wantEq(t, "first reply", canonical(got[2].Content), `{"error":"tool result exceeds context budget"}`)
			wantEq(t, "sibling reply ID", got[3].ToolCallID, "second")
			wantEq(t, "sibling result", got[3].Content, `"ok"`)
			child := q[int64](t, e, `SELECT min(id) FROM arclet_core.task WHERE parent_id=$1`, id)
			wantJSON(t, e, child, `{"error":"tool result exceeds context budget"}`)
		})
	}
}

func TestTurnContextLegacyAndDirectResults(t *testing.T) {
	for _, name := range []string{"pending legacy child", "stored legacy reply", "direct"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			e := newEngine(t, newDB(t), "a", fastLimits())
			must(t, e.CreateSession(ctx, "s"))
			l, err := e.Acquire(ctx, "s")
			must(t, err)
			defer func() { must(t, l.Release(ctx)) }()
			output := strings.Repeat("x", turnBudget+1)
			e.Tools["echo"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) { return output, nil })
			if name == "direct" {
				id, err := e.Submit(ctx, "s", "r", "tool", map[string]any{"tool": "echo", "args": map[string]any{}})
				must(t, err)
				must(t, l.Drive(ctx))
				if rawResult(t, e, id) != contextJSON(t, output) {
					t.Fatal("trusted direct result changed")
				}
				return
			}
			model := &toolModel{step: oneRound(callJSON("c", "echo", "{}"))}
			e.Model = model
			id, err := e.SubmitTurn(ctx, "s", "r", "go", "")
			must(t, err)
			for range 2 { // checkpoint the call, then spawn its child
				p, err := l.pick(ctx)
				must(t, err)
				if p == nil || p.id != id {
					t.Fatal("turn not picked")
				}
				must(t, l.runAdmission(ctx, p))
			}
			child := q[int64](t, e, `UPDATE arclet_core.task SET input=input-'reply_bytes' WHERE parent_id=$1 RETURNING id`, id)
			if name == "stored legacy reply" {
				p, err := l.pick(ctx)
				must(t, err)
				if p == nil || p.id != child {
					t.Fatal("child not picked")
				}
				must(t, l.finish(ctx, p, Done(output), nil))
			}
			must(t, l.Drive(ctx))
			wantEq(t, "model rounds", model.requests(), 2)
			wantEq(t, "tool reply", canonical(model.reqs[1].Messages[2].Content), `{"error":"tool result exceeds context budget"}`)
			if name == "stored legacy reply" {
				if rawResult(t, e, child) != contextJSON(t, output) {
					t.Fatal("legacy result row rewritten")
				}
			} else {
				wantJSON(t, e, child, `{"error":"tool result exceeds context budget"}`)
			}
		})
	}
}

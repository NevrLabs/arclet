package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceApprovalModeAskAndAcceptEdits(t *testing.T) {
	for _, target := range []string{"new", "existing"} {
		t.Run(target, func(t *testing.T) {
			ctx := t.Context()
			var file string
			var acknowledged, renamed int
			e, root, _ := newWorkspaceWriteTestEngine(t, true, func(_ context.Context, event, _ string) error {
				switch event {
				case "intent_ack":
					acknowledged++
					if target == "new" {
						if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("file exists before intent acknowledgment: %v", err)
						}
					} else {
						before, err := os.ReadFile(file)
						must(t, err)
						wantEq(t, "pre-image at acknowledgment", string(before), "before")
					}
				case "renamed":
					renamed++
					wantEq(t, "acknowledgment before rename", acknowledged, 1)
				}
				return nil
			})
			file = filepath.Join(root, "note.txt")
			name, args := "write_file", `{"path":"note.txt","content":"after"}`
			if target == "existing" {
				must(t, os.WriteFile(file, []byte("before"), 0600))
				name, args = "edit_file", `{"path":"note.txt","old_string":"before","new_string":"after"}`
			}
			must(t, e.CreateSession(ctx, "s"))
			e.Model = &toolModel{step: oneRound(callJSON("c", name, args))}
			_, err := e.SubmitTurn(ctx, "s", "r", "write note", "")
			must(t, err)
			l, err := e.Acquire(ctx, "s")
			must(t, err)
			must(t, l.Drive(ctx))
			must(t, l.Release(ctx))
			data, err := os.ReadFile(file)
			must(t, err)
			wantEq(t, "target content", string(data), "after")
			wantEq(t, "renames", renamed, 1)
			wantEq(t, "joined intent and undo", q[int](t, e, `SELECT count(*) FROM arclet_core.intent JOIN arclet_core.workspace_undo USING (op_key)`), 1)
			wantEq(t, "write never parked", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE kind='tool' AND phase<>0`), 0)
		})
	}
}

func TestWorkspaceModeExplicitRulesAtWriteFences(t *testing.T) {
	for _, scenario := range []string{"sticky-review", "before-intent", "before-start", "approved-before-start"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			manual := scenario != "before-start"
			var e *Engine
			var armed bool
			var hits, renames int
			intentCount := func() int { return q[int](t, e, `SELECT count(*) FROM arclet_core.intent`) }
			e, root, _ := newWorkspaceWriteTestEngine(t, true, func(_ context.Context, event, _ string) error {
				if event == "renamed" {
					renames++
				}
				if armed && (scenario == "before-intent" && event == "before_lock" || strings.HasSuffix(scenario, "before-start") && event == "before_start") {
					hits++
					if scenario == "before-intent" {
						wantEq(t, "intents at tightening", intentCount(), 0)
					} else {
						wantEq(t, "intents at tightening", intentCount(), 1)
					}
					fixtureToolRule(t, e, "edit_file", ToolDenied)
				}
				return nil
			})
			file := filepath.Join(root, "note.txt")
			must(t, os.WriteFile(file, []byte("before"), 0600))
			must(t, e.CreateSession(ctx, "s"))
			if manual {
				fixtureToolRule(t, e, "edit_file", ToolAsk)
			}
			l, id := workspaceTurn(t, e, "s", "r", "edit_file", `{"path":"note.txt","old_string":"before","new_string":"after"}`)
			defer func() { must(t, l.Release(ctx)) }()
			if scenario == "sticky-review" {
				// Commit the model's ask offer, then loosen the rule before dispatch.
				p, err := l.pick(ctx)
				must(t, err)
				if p == nil || p.id != id {
					t.Fatal("root not picked")
				}
				must(t, l.runAdmission(ctx, p))
				fixtureToolRule(t, e, "edit_file", ToolApproved)
			}
			if manual {
				must(t, l.Drive(ctx))
				raw, err := e.PendingApproval(ctx, "s", "r")
				must(t, err)
				if !writeReviewAllows(raw) {
					t.Fatalf("no complete workspace approval: %s", raw)
				}
				wantEq(t, "intent before approval", intentCount(), 0)
				before, err := os.ReadFile(file)
				must(t, err)
				wantEq(t, "target before approval", string(before), "before")
				wantEq(t, "rename before approval", renames, 0)
				var d approvalDescriptor
				must(t, json.Unmarshal(raw, &d))
				st, err := e.Signal(ctx, "s", "r", "fixture", d.Task, d.Wait, d.Name, d.Bind+"wrong", "allow_once")
				must(t, err)
				wantEq(t, "wrong binding", st, Rejected)
				again, err := e.PendingApproval(ctx, "s", "r")
				must(t, err)
				wantEq(t, "same wait after inexact decision", string(again), string(raw))
				st, err = e.Signal(ctx, "s", "r", "fixture", d.Task, d.Wait, d.Name, d.Bind, "allow_once")
				must(t, err)
				wantEq(t, "exact approval receipt", st, Delivered)
			}
			armed = true
			must(t, l.Drive(ctx))
			data, err := os.ReadFile(file)
			must(t, err)
			want, result, wantIntents, wantRenames, wantHits := "before", `{"error":"workspace_effect_unconfirmed","interrupted":true}`, 1, 0, 1
			if scenario == "sticky-review" {
				want, result, wantRenames, wantHits = "after", `{"status":"written"}`, 1, 0
			} else if scenario == "before-intent" {
				result, wantIntents = `{"error":"tool not offered"}`, 0
			}
			wantJSON(t, e, workspaceChild(t, e, id), result)
			wantEq(t, "target", string(data), want)
			wantEq(t, "intents", intentCount(), wantIntents)
			wantEq(t, "renames", renames, wantRenames)
			wantEq(t, "tightening hook", hits, wantHits)
		})
	}
}

func TestShellUnreviewableEvenWithAllowRule(t *testing.T) {
	for _, length := range []int{2, 1000} {
		ctx := t.Context()
		e := newEngine(t, newDB(t), "shell-review", fastLimits())
		calls := 0
		e.Tools["shell"] = schemaTool("unsafe", func(context.Context, json.RawMessage, string) (any, error) {
			calls++
			return "ran", nil
		})
		must(t, e.CreateSession(ctx, "s"))
		fixtureToolRule(t, e, "shell", ToolApproved)
		args := `{"command":"echo ` + strings.Repeat("x", length) + `"}`
		e.Model = &toolModel{step: oneRound(callJSON("c", "shell", args))}
		id, err := e.SubmitTurn(ctx, "s", "r", "probe", "")
		must(t, err)
		l, err := e.Acquire(ctx, "s")
		must(t, err)
		must(t, l.Drive(ctx))
		must(t, l.Release(ctx))
		want, result := 0, `{"text":"c={\"error\":\"command not fully reviewable\"}"}`
		if length == 2 {
			want, result = 1, `{"text":"c=\"ran\""}`
		}
		wantEq(t, "shell invocations", calls, want)
		wantEq(t, "shell intents", q[int](t, e, `SELECT count(*) FROM arclet_core.intent`), want)
		wantEq(t, "shell never parked", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE kind='tool' AND phase<>0`), 0)
		wantJSON(t, e, id, result)
	}
}

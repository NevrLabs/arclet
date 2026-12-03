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

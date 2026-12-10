package engine

// S28b-1 acceptance orders (docs/plans/patch-tool-design.md §12). The patch
// tool stays unregistered until slice c, so every order drives the internal
// hook (Lease.runWorkspaceWrite) with a hand-authored waiting root, exactly as
// design §11 scopes b-1 ("reachable only via an internal test hook").
import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NevrLabs/arclet/internal/workspace"
)

const patchFixture = `*** Begin Patch
*** Update File: a.txt
@@
-a-before
+a-after
*** Update File: b.txt
@@
-b-before
+b-after
*** Add File: c.txt
+c-add
*** End Patch
`

// patchHarness authors a waiting root that offers exactly one patch call,
// spawns the tool child, and drives it through the internal write hook.
type patchHarness struct {
	e       *Engine
	rootDir string
	rootID  int64
	childID int64
	lease   *Lease
	child   *task
	in      toolInput
	renames int
}

func patchArgs(t *testing.T, text string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"patch": text})
	must(t, err)
	return raw
}

func newPatchHarness(t *testing.T, patch json.RawMessage, observe func(context.Context, string, string) error) *patchHarness {
	t.Helper()
	h := &patchHarness{}
	inner := func(ctx context.Context, event, value string) error {
		if event == "renamed" {
			h.renames++
		}
		if observe != nil {
			return observe(ctx, event, value)
		}
		return nil
	}
	h.e, h.rootDir, _ = newWorkspaceWriteTestEngine(t, true, inner)
	tool := Tool{Version: 1, Replay: "unsafe",
		Description: "Apply a multi-file patch after journaling.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"patch":{"type":"string"}},"required":["patch"],"additionalProperties":false}`),
		Scope:       h.e.Workspace.Scope}
	h.e.Tools["patch"] = tool
	auth := writeAuthority(tool)
	callID := "patch-call-1"
	ctx := t.Context()
	must(t, h.e.CreateSession(ctx, "s"))
	rootID, err := h.e.SubmitTurn(ctx, "s", "r", "apply patch", "")
	must(t, err)
	h.rootID = rootID
	l, err := h.e.Acquire(ctx, "s")
	must(t, err)
	h.lease = l
	root, err := l.pick(ctx)
	must(t, err)
	if root == nil || root.id != rootID {
		t.Fatal("fixture root was not picked")
	}
	call := toolCall{ID: callID}
	call.Function.Name = "patch"
	call.Function.Arguments = string(patch)
	must(t, l.finish(ctx, root, Spawn(turnState{Steps: 1,
		Offered: map[string]string{"patch": auth},
		Pending: []toolCall{call},
	}, "tool", toolInput{
		Tool: "patch", Call: callDigest(callID), Args: patch, Authority: auth,
	}), nil))
	child, err := l.pick(ctx)
	must(t, err)
	if child == nil || child.kind != "tool" || child.parent == nil || *child.parent != rootID {
		t.Fatal("fixture patch child was not picked")
	}
	h.child = child
	h.childID = child.id
	if err := json.Unmarshal(child.input, &h.in); err != nil {
		t.Fatalf("decode child input: %v", err)
	}
	return h
}

// drive runs the internal hook on the current child. It never Release-fails a
// crashed attempt: the caller decides which errors are expected.
func (h *patchHarness) drive(t *testing.T, ctx context.Context) error {
	t.Helper()
	err := h.lease.runWorkspaceWrite(ctx, h.child, h.in, false)
	if rerr := h.lease.Release(t.Context()); rerr != nil && err == nil {
		err = rerr
	}
	return err
}

// redrive takes a fresh lease, re-picks the interrupted child, and drives the
// hook again (the crash-recovery entry).
func (h *patchHarness) redrive(t *testing.T, observe func(context.Context, string, string) error) error {
	t.Helper()
	if observe != nil {
		h.e.writeObserve = observe
	}
	l, err := h.e.Acquire(t.Context(), "s")
	must(t, err)
	h.lease = l
	child, err := l.pick(t.Context())
	must(t, err)
	if child == nil || child.id != h.childID {
		t.Fatal("patch child was not re-picked")
	}
	h.child = child
	if err := json.Unmarshal(child.input, &h.in); err != nil {
		t.Fatalf("decode child input: %v", err)
	}
	return h.drive(t, t.Context())
}

func (h *patchHarness) seed(t *testing.T, name, content string) string {
	t.Helper()
	target := filepath.Join(h.rootDir, name)
	if content != "" {
		must(t, os.WriteFile(target, []byte(content), 0600))
	}
	return target
}

func assertNoStageFiles(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	must(t, err)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), workspace.StagePrefix) {
			t.Fatalf("stage file left behind: %s", entry.Name())
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	return string(data)
}

func patchIntentCount(t *testing.T, e *Engine) int {
	t.Helper()
	return q[int](t, e, `SELECT count(*) FROM arclet_core.intent WHERE tool='patch' AND workspace_order IS NOT NULL`)
}

// The S28b1-1 order: one approved auto patch over three files (two updates,
// one add) commits one intent, one header row, three file rows, three renames,
// and lands applied with the post stamps written only at settlement.
func TestPatchEngineApplyJournal(t *testing.T) {
	var settledStampsChecked bool
	var h *patchHarness
	h = newPatchHarness(t, patchArgs(t, patchFixture), func(_ context.Context, event, _ string) error {
		if event == "renamed" && !settledStampsChecked {
			settledStampsChecked = true
			wantEq(t, "post stamps before settlement", q[int](t, h.e,
				`SELECT count(*) FROM arclet_core.workspace_patch_file WHERE post_stamp IS NOT NULL`), 0)
			wantEq(t, "stage identities recorded before any rename", q[int](t, h.e,
				`SELECT count(*) FROM arclet_core.workspace_patch_file WHERE apply_stage IS NOT NULL`), 3)
		}
		return nil
	})
	fileA := h.seed(t, "a.txt", "a-before\n")
	fileB := h.seed(t, "b.txt", "b-before\n")
	fileC := h.seed(t, "c.txt", "")

	must(t, h.drive(t, t.Context()))

	wantEq(t, "committed patch intents for request", patchIntentCount(t, h.e), 1)
	wantEq(t, "patch header rows", q[int](t, h.e, `SELECT count(*) FROM arclet_core.workspace_patch`), 1)
	wantEq(t, "patch file rows", q[int](t, h.e, `SELECT count(*) FROM arclet_core.workspace_patch_file`), 3)
	wantEq(t, "header disposition", q[string](t, h.e,
		`SELECT disposition FROM arclet_core.workspace_patch`), "applied")
	wantEq(t, "header root_path", q[string](t, h.e,
		`SELECT coalesce(root_path,'') FROM arclet_core.workspace_patch`), h.e.Workspace.Path)
	wantEq(t, "header scope", q[string](t, h.e,
		`SELECT root_scope FROM arclet_core.workspace_patch`), h.e.Workspace.Scope)
	wantEq(t, "header install scope", q[string](t, h.e,
		`SELECT install_scope FROM arclet_core.workspace_patch`), h.e.standing.scope)
	wantEq(t, "attribution source", q[string](t, h.e,
		`SELECT approval_source FROM arclet_core.intent WHERE tool='patch'`), approvalSourceModeAcceptEdits)
	wantEq(t, "settled post stamps", q[int](t, h.e,
		`SELECT count(*) FROM arclet_core.workspace_patch_file WHERE post_stamp IS NOT NULL`), 3)
	wantEq(t, "renames", h.renames, 3)
	assertNoStageFiles(t, h.rootDir)
	wantEq(t, "a after", readFile(t, fileA), "a-after\n")
	wantEq(t, "b after", readFile(t, fileB), "b-after\n")
	wantEq(t, "c after", readFile(t, fileC), "c-add\n")
	wantJSON(t, h.e, h.childID, `{"status":"written","files":3}`)
	wantEq(t, "root settled", taskState(t, h.e, h.rootID), "done")
}

// Control (passes on unchanged bytes): the same fixture shape driven through
// edit_file auto-writes one file with one intent and one joined undo row.
func TestPatchEngineControlEditFileAuto(t *testing.T) {
	var renamed int
	e, root, _ := newWorkspaceWriteTestEngine(t, true, func(_ context.Context, event, _ string) error {
		if event == "renamed" {
			renamed++
		}
		return nil
	})
	target := filepath.Join(root, "note.txt")
	must(t, os.WriteFile(target, []byte("before\n"), 0600))
	e.Model = &toolModel{step: oneRound(callJSON("c1", "edit_file", `{"path":"note.txt","old_string":"before","new_string":"after"}`))}
	must(t, e.CreateSession(t.Context(), "s"))
	id, err := e.SubmitTurn(t.Context(), "s", "r", "edit note", "")
	must(t, err)
	l, err := e.Acquire(t.Context(), "s")
	must(t, err)
	must(t, l.Drive(t.Context()))
	must(t, l.Release(t.Context()))
	wantEq(t, "control target content", readFile(t, target), "after\n")
	wantEq(t, "control renames", renamed, 1)
	child := q[int64](t, e, `SELECT id FROM arclet_core.task WHERE parent_id=$1 AND kind='tool'`, id)
	wantEq(t, "control joined intent and undo",
		q[int](t, e, `SELECT count(*) FROM arclet_core.intent JOIN arclet_core.workspace_undo USING (op_key) WHERE i.task_id=$1`, child), 1)
}

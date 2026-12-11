package engine

// S28b-1 acceptance orders (docs/plans/patch-tool-design.md §12). The patch
// tool stays unregistered until slice c, so every order drives the internal
// hook (Lease.runWorkspaceWrite) with a hand-authored waiting root, exactly as
// design §11 scopes b-1 ("reachable only via an internal test hook").
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// redriveReadback drives the hook in readback-only mode on a fresh lease.
func (h *patchHarness) redriveReadback(t *testing.T) error {
	t.Helper()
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
	err = h.lease.runWorkspaceWrite(t.Context(), h.child, h.in, true)
	if rerr := h.lease.Release(t.Context()); rerr != nil && err == nil {
		err = rerr
	}
	return err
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
	wantEq(t, "root woken with the result", taskState(t, h.e, h.rootID), "ready")
	wantEq(t, "root holds the patch result", q[bool](t, h.e,
		`SELECT signal_value = '{"status":"written","files":3}'::jsonb FROM arclet_core.task WHERE id=$1`, h.rootID), true)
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
		q[int](t, e, `SELECT count(*) FROM arclet_core.intent JOIN arclet_core.workspace_undo USING (op_key)
			WHERE arclet_core.intent.task_id=$1`, child), 1)
}

// S28b1-1, first clause: any entry-level failure refuses the WHOLE patch with
// zero filesystem writes, zero intents, and zero staged temp files.
func TestPatchEngineValidateRefusesBeforeWrite(t *testing.T) {
	for _, tc := range []struct {
		name, patch, want string
		seedC             string
	}{
		{"hunk_miss_on_third_entry", "*** Begin Patch\n*** Update File: a.txt\n@@\n-a-before\n+a-after\n*** Add File: c.txt\n+c-add\n*** Update File: b.txt\n@@\n-wrong\n+fixed\n*** End Patch\n", `{"error":"patch_hunk_not_found","file":3,"hunk":2}`, ""},
		{"target_exists_on_second_entry", "*** Begin Patch\n*** Update File: a.txt\n@@\n-a-before\n+a-after\n*** Add File: c.txt\n+c-add\n*** Update File: b.txt\n@@\n-b-before\n+b-after\n*** End Patch\n", `{"error":"patch_target_exists","file":2}`, "already\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPatchHarness(t, patchArgs(t, tc.patch), nil)
			fileA := h.seed(t, "a.txt", "a-before\n")
			fileB := h.seed(t, "b.txt", "b-before\n")
			fileC := h.seed(t, "c.txt", tc.seedC)
			must(t, h.drive(t, t.Context()))
			wantJSON(t, h.e, h.childID, tc.want)
			wantEq(t, "a untouched", readFile(t, fileA), "a-before\n")
			wantEq(t, "b untouched", readFile(t, fileB), "b-before\n")
			if tc.seedC == "" {
				if _, err := os.Stat(fileC); !os.IsNotExist(err) {
					t.Fatalf("c.txt was created by a refused patch: %v", err)
				}
			} else {
				wantEq(t, "c untouched", readFile(t, fileC), tc.seedC)
			}
			wantEq(t, "zero patch intents", patchIntentCount(t, h.e), 0)
			wantEq(t, "zero patch rows", q[int](t, h.e, `SELECT count(*) FROM arclet_core.workspace_patch`), 0)
			assertNoStageFiles(t, h.rootDir)
		})
	}
}

// S28b1-2: crash barriers. Each kill point converges under a fresh lease to
// exactly three renames total, none repeated, with post-images rebuilt from
// the immutable task input.
func TestPatchEngineCrashReconcile(t *testing.T) {
	for _, point := range []string{"after_intent", "after_rename1", "after_renames"} {
		t.Run(point, func(t *testing.T) {
			ctx := t.Context()
			driveCtx, loseDrive := context.WithCancelCause(ctx)
			defer loseDrive(nil)
			lost := errors.New("injected loss of patch attempt")
			killed := 0
			var h *patchHarness
			h = newPatchHarness(t, patchArgs(t, patchFixture), func(_ context.Context, event, _ string) error {
				hit := event == "intent_ack" && point == "after_intent" ||
					event == "before_dirsync" && point == "after_renames" ||
					event == "renamed" && point == "after_rename1" && h.renames == 1
				if hit && killed == 0 {
					killed++
					loseDrive(lost)
					return lost
				}
				return nil
			})
			fileA := h.seed(t, "a.txt", "a-before\n")
			fileB := h.seed(t, "b.txt", "b-before\n")
			fileC := h.seed(t, "c.txt", "")
			if err := h.drive(t, driveCtx); !errors.Is(err, lost) {
				t.Fatalf("injected loss = %v, want the lost drive error", err)
			}
			wantEq(t, "renames at the crash point", h.renames, map[string]int{"after_intent": 0, "after_rename1": 1, "after_renames": 3}[point])
			wantEq(t, "journal pending at the crash point", q[string](t, h.e,
				`SELECT disposition FROM arclet_core.workspace_patch`), "pending")
			wantEq(t, "stage identities recorded before any rename on recovery", q[int](t, h.e,
				`SELECT count(*) FROM arclet_core.workspace_patch_file WHERE apply_stage IS NOT NULL`),
				map[string]int{"after_intent": 0, "after_rename1": 3, "after_renames": 3}[point])
			must(t, h.redrive(t, nil))
			wantJSON(t, h.e, h.childID, `{"status":"written","files":3}`)
			wantEq(t, "three renames total, none repeated", h.renames, 3)
			wantEq(t, "applied after recovery", q[string](t, h.e,
				`SELECT disposition FROM arclet_core.workspace_patch`), "applied")
			wantEq(t, "crash count", crashes(t, h.e, h.childID), 1)
			wantEq(t, "a recovered", readFile(t, fileA), "a-after\n")
			wantEq(t, "b recovered", readFile(t, fileB), "b-after\n")
			wantEq(t, "c recovered", readFile(t, fileC), "c-add\n")
			assertNoStageFiles(t, h.rootDir)
		})
	}
}

// S28b1-2, conflict state: a third image under a pending journal stops the
// reconcile with workspace_conflict, no compensation write, journal pending.
func TestPatchEngineCrashConflict(t *testing.T) {
	for _, mode := range []string{"third_bytes", "same_bytes_new_inode", "post_bytes_new_inode"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			driveCtx, loseDrive := context.WithCancelCause(ctx)
			defer loseDrive(nil)
			lost := errors.New("injected loss of patch attempt")
			var h *patchHarness
			h = newPatchHarness(t, patchArgs(t, patchFixture), func(_ context.Context, event, _ string) error {
				if event == "intent_ack" && mode != "post_bytes_new_inode" ||
					event == "renamed" && mode == "post_bytes_new_inode" && h.renames == 1 {
					loseDrive(lost)
					return lost
				}
				return nil
			})
			fileA := h.seed(t, "a.txt", "a-before\n")
			fileB := h.seed(t, "b.txt", "b-before\n")
			fileC := h.seed(t, "c.txt", "")
			if err := h.drive(t, driveCtx); !errors.Is(err, lost) {
				t.Fatalf("injected loss = %v, want the lost drive error", err)
			}
			switch mode {
			case "third_bytes":
				must(t, os.WriteFile(fileB, []byte("third-party\n"), 0600))
			case "same_bytes_new_inode":
				tmp := fileB + ".third"
				must(t, os.WriteFile(tmp, []byte("b-before\n"), 0600))
				must(t, os.Rename(tmp, fileB))
			case "post_bytes_new_inode":
				// The renamed file carries the post bytes under a foreign
				// inode: equal bytes are not our rename without the recorded
				// stage identity.
				tmp := fileA + ".third"
				must(t, os.WriteFile(tmp, []byte("a-after\n"), 0600))
				must(t, os.Chmod(tmp, 0600))
				must(t, os.Rename(tmp, fileA))
			}
			must(t, h.redrive(t, nil))
			wantJSON(t, h.e, h.childID, `{"error":"workspace_conflict","interrupted":true}`)
			wantEq(t, "journal stays pending", q[string](t, h.e,
				`SELECT disposition FROM arclet_core.workspace_patch`), "pending")
			wantEq(t, "no further renames", h.renames, map[string]int{"third_bytes": 0, "same_bytes_new_inode": 0, "post_bytes_new_inode": 1}[mode])
			wantEq(t, "a untouched", readFile(t, fileA), map[string]string{"third_bytes": "a-before\n", "same_bytes_new_inode": "a-before\n", "post_bytes_new_inode": "a-after\n"}[mode])
			wantEq(t, "c untouched", func() string {
				if _, err := os.Stat(fileC); !os.IsNotExist(err) {
					t.Fatalf("c.txt exists after a conflicted reconcile: %v", err)
				}
				return ""
			}(), "")
		})
	}
}

// S28b1-2: a tampered task.input re-derives post-images that cannot equal the
// plan digests; the reconcile refuses with workspace_conflict, no write.
func TestPatchEngineTamperedInput(t *testing.T) {
	ctx := t.Context()
	driveCtx, loseDrive := context.WithCancelCause(ctx)
	defer loseDrive(nil)
	lost := errors.New("injected loss of patch attempt")
	h := newPatchHarness(t, patchArgs(t, patchFixture), func(_ context.Context, event, _ string) error {
		if event == "intent_ack" {
			loseDrive(lost)
			return lost
		}
		return nil
	})
	fileA := h.seed(t, "a.txt", "a-before\n")
	h.seed(t, "b.txt", "b-before\n")
	h.seed(t, "c.txt", "")
	if err := h.drive(t, driveCtx); !errors.Is(err, lost) {
		t.Fatalf("injected loss = %v, want the lost drive error", err)
	}
	tampered := patchArgs(t, strings.Replace(patchFixture, "a-after", "a-TAMPERED", 1))
	if _, err := h.e.Pool.Exec(ctx, `UPDATE arclet_core.task SET input=jsonb_set(input,'{args}',$2::jsonb) WHERE id=$1`,
		h.childID, string(tampered)); err != nil {
		t.Fatalf("tamper task input: %v", err)
	}
	must(t, h.redrive(t, nil))
	wantJSON(t, h.e, h.childID, `{"error":"workspace_conflict","interrupted":true}`)
	wantEq(t, "journal stays pending", q[string](t, h.e,
		`SELECT disposition FROM arclet_core.workspace_patch`), "pending")
	wantEq(t, "no renames", h.renames, 0)
	wantEq(t, "a untouched", readFile(t, fileA), "a-before\n")
}

// S28b1-2, readback: a readback-only drive verifies the committed intent,
// never renames, and reports the interrupted marker; a real replay settles.
func TestPatchEngineReadbackOnly(t *testing.T) {
	ctx := t.Context()
	driveCtx, loseDrive := context.WithCancelCause(ctx)
	defer loseDrive(nil)
	lost := errors.New("injected loss of patch attempt")
	h := newPatchHarness(t, patchArgs(t, patchFixture), func(_ context.Context, event, _ string) error {
		if event == "intent_ack" {
			loseDrive(lost)
			return lost
		}
		return nil
	})
	fileA := h.seed(t, "a.txt", "a-before\n")
	h.seed(t, "b.txt", "b-before\n")
	h.seed(t, "c.txt", "")
	if err := h.drive(t, driveCtx); !errors.Is(err, lost) {
		t.Fatalf("injected loss = %v, want the lost drive error", err)
	}
	if err := h.redriveReadback(t); err != nil {
		t.Fatalf("readback drive: %v", err)
	}
	wantJSON(t, h.e, h.childID, interruptedResult)
	wantEq(t, "no renames on readback", h.renames, 0)
	wantEq(t, "journal stays pending", q[string](t, h.e,
		`SELECT disposition FROM arclet_core.workspace_patch`), "pending")
	wantEq(t, "a untouched by readback", readFile(t, fileA), "a-before\n")
	wantEq(t, "child settled by the readback", taskState(t, h.e, h.childID), "done")
}

// S28b1-2: an injected directory-sync failure leaves the patch never written.
func TestPatchEngineDirSyncFailure(t *testing.T) {
	syncErr := errors.New("injected directory sync failure")
	var injected bool
	h := newPatchHarness(t, patchArgs(t, patchFixture), func(_ context.Context, event, _ string) error {
		if event == "before_dirsync" && !injected {
			injected = true
			return syncErr
		}
		return nil
	})
	h.seed(t, "a.txt", "a-before\n")
	h.seed(t, "b.txt", "b-before\n")
	h.seed(t, "c.txt", "")
	must(t, h.drive(t, t.Context()))
	wantJSON(t, h.e, h.childID, `{"error":"workspace_effect_unconfirmed","interrupted":true}`)
	wantEq(t, "renames happened but never settled", h.renames, 3)
	wantEq(t, "journal stays pending", q[string](t, h.e,
		`SELECT disposition FROM arclet_core.workspace_patch`), "pending")
	// Recheck F1: readback-only with every entry already applied SETTLES -
	// the journal must not stay pending while the model sees success. The
	// child is terminal after the interrupted apply, so exercise the exact
	// readback-only settlement on its recorded input.
	// The interrupted apply settled the child task; re-queue it so the
	// fence's state CAS admits the readback-only settlement drive.
	if _, err := h.e.Pool.Exec(t.Context(), `UPDATE arclet_core.task SET state='ready' WHERE id=$1`, h.childID); err != nil {
		t.Fatalf("re-queue the child: %v", err)
	}
	l, err := h.e.Acquire(t.Context(), "s")
	if err != nil {
		t.Fatalf("re-acquire: %v", err)
	}
	err = l.runWorkspaceWrite(t.Context(), h.child, h.in, true)
	if rerr := l.Release(t.Context()); rerr != nil && err == nil {
	if rerr := l.Release(t.Context()); rerr != nil && err == nil {
		err = rerr
	}
	if err != nil {
		t.Fatalf("readback-only settlement drive: %v", err)
	}
	wantJSON(t, h.e, h.childID, `{"status":"written","files":3}`)
	wantEq(t, "renames stay at three", h.renames, 3)
	wantEq(t, "journal settled applied", q[string](t, h.e,
		`SELECT disposition FROM arclet_core.workspace_patch`), "applied")
	wantEq(t, "patch settled", q[bool](t, h.e,
		`SELECT settled_at IS NOT NULL FROM arclet_core.workspace_patch`), true)
	wantEq(t, "every file row stamped", q[int](t, h.e,
		`SELECT count(*) FROM arclet_core.workspace_patch_file f
		 JOIN arclet_core.intent i USING (op_key) WHERE i.task_id=$1 AND f.post_stamp IS NOT NULL`, h.childID), 3)
}

// §7.6, b-1 room extension: the patch counts 1 + N rows against the install
// budget shared with the single-file journal; over budget refuses before any
// intent.
func TestPatchEngineJournalRoom(t *testing.T) {
	h := newPatchHarness(t, patchArgs(t, patchFixture), nil)
	if _, err := h.e.Pool.Exec(t.Context(), `WITH t AS (INSERT INTO arclet_core.task (session_id,kind,state)
		SELECT 's','tool','done' FROM generate_series(1,1021) RETURNING id)
		INSERT INTO arclet_core.intent (task_id,tool,tool_version,replay,args,op_key)
		SELECT id,'write_file',1,'unsafe','{}'::jsonb,'room:'||id::text FROM t`); err != nil {
		t.Fatalf("seed budget tasks: %v", err)
	}
	if _, err := h.e.Pool.Exec(t.Context(), `INSERT INTO arclet_core.workspace_undo
		(op_key,install_scope,root_scope,path,pre_absent,post_sha256)
		SELECT i.op_key,$1,$2,'x',true,repeat('a',64)
		FROM arclet_core.intent i WHERE i.op_key LIKE 'room:%'`,
		h.e.standing.scope, h.e.Workspace.Scope); err != nil {
		t.Fatalf("seed budget rows: %v", err)
	}
	h.seed(t, "a.txt", "a-before\n")
	h.seed(t, "b.txt", "b-before\n")
	h.seed(t, "c.txt", "")
	must(t, h.drive(t, t.Context()))
	wantJSON(t, h.e, h.childID, `{"error":"patch_journal_unavailable"}`)
	wantEq(t, "zero patch intents", patchIntentCount(t, h.e), 0)
	wantEq(t, "zero patch rows", q[int](t, h.e, `SELECT count(*) FROM arclet_core.workspace_patch`), 0)
}

// The disposition lifecycle and its CHECK shapes: pending -> applied lands at
// settlement; restoring/restored/abandoned shapes are enforceable; the
// settled-at rules hold.
func TestPatchEngineDispositionLifecycle(t *testing.T) {
	h := newPatchHarness(t, patchArgs(t, patchFixture), nil)
	fileA := h.seed(t, "a.txt", "a-before\n")
	h.seed(t, "b.txt", "b-before\n")
	h.seed(t, "c.txt", "")
	must(t, h.drive(t, t.Context()))
	key := fmt.Sprintf("s:%d", h.childID)
	header := func(disposition string, settled bool) error {
		_, err := h.e.Pool.Exec(t.Context(), `UPDATE arclet_core.workspace_patch
			SET disposition=$2, settled_at=CASE WHEN $3 THEN clock_timestamp() ELSE NULL END WHERE op_key=$1`, key, disposition, settled)
		return err
	}
	if err := header("applied", true); err != nil {
		t.Fatalf("applied shape refused: %v", err)
	}
	if err := header("restoring", false); err != nil {
		t.Fatalf("restoring shape refused: %v", err)
	}
	if err := header("abandoned", false); err == nil {
		t.Fatal("abandoned without settled_at must violate the header CHECK")
	}
	if err := header("abandoned", true); err != nil {
		t.Fatalf("abandoned shape refused: %v", err)
	}
	if err := header("pending", true); err == nil {
		t.Fatal("pending with settled_at must violate the header CHECK")
	}
	if err := header("applied", true); err != nil {
		t.Fatalf("applied shape refused: %v", err)
	}
	if _, err := h.e.Pool.Exec(t.Context(), `UPDATE arclet_core.workspace_patch_file
		SET post_stamp=NULL WHERE op_key=$1 AND kind='add'`, key); err != nil {
		t.Fatalf("clearing a post stamp before settlement refused wrongly: %v", err)
	}
	if _, err := h.e.Pool.Exec(t.Context(), `UPDATE arclet_core.workspace_patch_file
		SET post_stamp='stamp', apply_stage=NULL WHERE op_key=$1 AND kind='add'`, key); err == nil {
		t.Fatal("post_stamp without apply_stage must violate the file CHECK")
	}
	if _, err := h.e.Pool.Exec(t.Context(), `UPDATE arclet_core.workspace_patch_file
		SET restore_stage='stage' WHERE op_key=$1 AND kind='add'`, key); err == nil {
		t.Fatal("restore_stage on an absent pre-image must violate the file CHECK")
	}
	wantEq(t, "file intact after the probes", readFile(t, fileA), "a-after\n")
}

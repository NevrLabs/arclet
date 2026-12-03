package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/NevrLabs/arclet/internal/workspace"
)

func TestWorkspaceWritePins(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "write-pins", fastLimits())
	fixture, root, _ := workspaceBindingFixture(t)
	e.Workspace = fixture.Workspace
	closeRoot, err := e.RegisterWorkspaceWrites(root, func() bool { return true }, nil)
	must(t, err)
	t.Cleanup(func() { must(t, closeRoot()) })
	// Keep real root registration and file access; only the logical scope is fixed.
	tool := e.Tools["edit_file"]
	tool.Scope = "workspace-write-pins"
	tool.write.scope = tool.Scope
	e.Tools["edit_file"] = tool

	target := filepath.Join(root, "note.txt")
	must(t, os.WriteFile(target, []byte("alpha\nbefore\nomega\n"), 0600))
	must(t, os.Chmod(target, 0600))
	// No standing-memory install binding: the journal path falls back to approval.
	drive := func(t *testing.T, session, args string) (int64, *Lease) {
		t.Helper()
		e.Model = &toolModel{step: oneRound(callJSON("c", "edit_file", args))}
		must(t, e.CreateSession(ctx, session))
		id, err := e.SubmitTurn(ctx, session, "r", "edit note", "")
		must(t, err)
		l, err := e.Acquire(ctx, session)
		must(t, err)
		must(t, l.Drive(ctx))
		return id, l
	}

	t.Run("approval", func(t *testing.T) {
		id, l := drive(t, "valid", `{"path":"note.txt","old_string":"before","new_string":"after"}`)
		authority := q[string](t, e, `SELECT checkpoint #>> '{offered,edit_file}' FROM arclet_core.task WHERE id=$1`, id)
		raw, err := e.PendingApproval(ctx, "valid", "r")
		must(t, err)
		var d approvalDescriptor
		must(t, json.Unmarshal(raw, &d))
		wantEq(t, "offered authority", authority, "5dca62fc043bcfddc2f8cd708a97c9e8f356cd486f933defaa3bf725c673ddbf")
		const review = `{"tool":"edit_file","action":"edit","target":"note.txt","prior_bytes":19,"result_bytes":18,"edit_count":1,"mode":384,"diff":"--- a/note.txt\n+++ b/note.txt\n@@ -1,3 +1,3 @@\n alpha\n-before\n+after\n omega\n","review_complete":true}`
		// PostgreSQL reorders JSONB keys; the projected text inside the diff stays exact.
		wantEq(t, "review envelope", canonical(string(d.Review)), canonical(review))
		const fingerprints = `{"expected_matches":1,"new_string":{"length":5,"sha256":"f39592393ef0859cb196a52693d2cea00fb2df784b3c04ae54aa7cadb8e562f8"},"old_string":{"length":6,"sha256":"6db7d803e74f1ffa7d8f5adc0bf95b3e15bf4c8373fffadf546227cc6c6742cb"}}`
		wantEq(t, "plan argument fingerprints", q[bool](t, e,
			`SELECT checkpoint #> '{approval_operation,args}' = $2::jsonb FROM arclet_core.task WHERE id=$1`, d.Task, fingerprints), true)

		var p workspace.WritePlan
		operation := q[string](t, e, `SELECT (checkpoint->'approval_operation')::text FROM arclet_core.task WHERE id=$1`, d.Task)
		must(t, json.Unmarshal([]byte(operation), &p))
		wantEq(t, "committed bind", d.Bind, p.Bind())
		// Rebind the same plan with fixed filesystem IDs so the digest is portable.
		p.Parent = [2]uint64{11, 22}
		p.Pre.UID, p.Pre.GID, p.Post.UID, p.Post.GID = 33, 44, 33, 44
		wantEq(t, "normalized review bind", p.Bind(), "a3da7851754e12bbfce12c51cd16e845b6b1e723b2ed8ff6e05a8bb74063da30")

		st, err := e.Signal(ctx, "valid", "r", "reviewer", d.Task, d.Wait, d.Name, d.Bind, "allow_once")
		must(t, err)
		wantEq(t, "approval receipt", st, Delivered)
		must(t, l.Drive(ctx))
		wantJSON(t, e, d.Task, `{"status":"written"}`)
		got, err := os.ReadFile(target)
		must(t, err)
		wantEq(t, "edited bytes", string(got), "alpha\nafter\nomega\n")
	})
	t.Run("refusal", func(t *testing.T) {
		id, _ := drive(t, "invalid", `{"path":"note.txt","old_string":"","new_string":"after"}`)
		wantJSON(t, e, id, `{"text":"c={\"error\":\"workspace_invalid_args\"}"}`)
		wantEq(t, "refusal spawned no child", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE parent_id=$1`, id), 0)
	})
}

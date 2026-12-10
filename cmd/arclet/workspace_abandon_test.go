package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceAbandon(t *testing.T) {
	f := newWorkspaceACP(t)
	client, stop := f.start()
	p := connectACPPeer(t, f.ctx, client)
	session := f.open(p, 2, f.a).Result.SessionID
	f.prompt(p, 3, session, "edit", false)
	var key, applyStage, postStamp string
	var child int64
	stepMust(t, f.db.QueryRow(f.ctx, `SELECT u.op_key, i.task_id, u.apply_stage, u.post_stamp
		FROM arclet_core.workspace_undo u JOIN arclet_core.intent i USING (op_key)
		JOIN arclet_core.task c ON c.id=i.task_id
		WHERE c.session_id=$1 AND u.disposition='applied'`, session).Scan(&key, &child, &applyStage, &postStamp))
	stop()

	target := filepath.Join(f.a, "same.txt")
	beforeBytes, err := os.ReadFile(target)
	stepMust(t, err)
	beforeInfo, err := os.Stat(target)
	stepMust(t, err)
	assertUntouched := func() {
		t.Helper()
		got, err := os.ReadFile(target)
		stepMust(t, err)
		if string(got) != string(beforeBytes) {
			t.Fatalf("abandon changed file bytes to %q, want %q", got, beforeBytes)
		}
		info, err := os.Stat(target)
		stepMust(t, err)
		if !os.SameFile(beforeInfo, info) || !info.ModTime().Equal(beforeInfo.ModTime()) {
			t.Fatal("abandon replaced or rewrote the target file")
		}
	}

	stepMust(t, execWorkspaceSQL(f, `UPDATE arclet_core.workspace_undo
		SET disposition='pending', apply_stage=NULL, post_stamp=NULL, settled_at=NULL
		WHERE op_key=$1`, key))
	stepMust(t, execWorkspaceSQL(f, `UPDATE arclet_core.task SET state='running' WHERE id=$1`, child))
	if err := run(f.ctx, []string{"workspace", "abandon", key}, nil, io.Discard); err == nil {
		t.Fatal("workspace abandon succeeded while the owning tool task was still running")
	}
	assertUntouched()
	var disposition string
	stepMust(t, f.db.QueryRow(f.ctx, `SELECT disposition FROM arclet_core.workspace_undo WHERE op_key=$1`, key).Scan(&disposition))
	if disposition != "pending" {
		t.Fatalf("running-task refusal disposition = %q, want pending", disposition)
	}

	stepMust(t, execWorkspaceSQL(f, `UPDATE arclet_core.task SET state='done', result='{"cancelled":true}' WHERE id=$1`, child))
	// The pending journal row blocks the target through the live gateway.
	client, stop = f.start()
	p = connectACPPeer(t, f.ctx, client)
	res, _ := workspaceRPC(p, 30, "session/load", session, f.a)
	if res.Error != nil {
		t.Fatalf("could not reload pending session: %+v", res.Error)
	}
	f.prompt(p, 31, session, "edit again", false)
	if result := f.result(session, "write_file"); !strings.Contains(result, "workspace_write_in_progress") {
		t.Fatalf("pending journal row did not block the write: %s", result)
	}
	// abandon is an exclusive-lock CLI verb: the gateway must be down.
	stop()

	var out strings.Builder
	abandonErr := run(f.ctx, []string{"workspace", "abandon", key}, nil, &out)
	if abandonErr != nil {
		t.Fatalf("workspace abandon: %v", abandonErr)
	}
	wantOutput := "abandoned " + key + ": clears the block, not the effect; files already renamed stay as they are\n"
	if out.String() != wantOutput {
		t.Fatalf("workspace abandon output = %q, want %q", out.String(), wantOutput)
	}
	assertUntouched()
	// faulted admission shares the done path: reset, re-abandon as faulted,
	// then restore the abandoned state the rest of the test expects.
	stepMust(t, execWorkspaceSQL(f, `UPDATE arclet_core.workspace_undo
		SET disposition='pending', apply_stage=NULL, post_stamp=NULL, settled_at=NULL
		WHERE op_key=$1`, key))
	stepMust(t, execWorkspaceSQL(f, `UPDATE arclet_core.task SET state='faulted', result='{"error":"restart_limit"}' WHERE id=$1`, child))
	var faulted strings.Builder
	if err := run(f.ctx, []string{"workspace", "abandon", key}, nil, &faulted); err != nil {
		t.Fatalf("faulted workspace abandon: %v", err)
	}
	if faulted.String() != wantOutput {
		t.Fatalf("faulted abandon output = %q, want %q", faulted.String(), wantOutput)
	}
	assertUntouched()
	var settled, evidence, nullStages bool
	stepMust(t, f.db.QueryRow(f.ctx, `SELECT disposition, settled_at IS NOT NULL, pre_bytes IS NOT NULL,
		apply_stage IS NULL AND post_stamp IS NULL FROM arclet_core.workspace_undo WHERE op_key=$1`, key).
		Scan(&disposition, &settled, &evidence, &nullStages))
	if disposition != "abandoned" || !settled || !evidence || !nullStages {
		t.Fatalf("abandoned row = disposition %q settled %t evidence %t null stages %t", disposition, settled, evidence, nullStages)
	}

	stepMust(t, execWorkspaceSQL(f, `UPDATE arclet_core.workspace_undo SET apply_stage=$2, post_stamp=$3 WHERE op_key=$1`, key, applyStage, postStamp))
	if err := run(f.ctx, []string{"workspace", "undo", key}, nil, io.Discard); err == nil {
		t.Fatal("undo of an abandoned workspace write succeeded")
	}
	assertUntouched()
	stepMust(t, f.db.QueryRow(f.ctx, `SELECT disposition FROM arclet_core.workspace_undo WHERE op_key=$1`, key).Scan(&disposition))
	if disposition != "abandoned" {
		t.Fatalf("undo refusal disposition = %q, want abandoned", disposition)
	}

	client, stop = f.start()
	p = connectACPPeer(t, f.ctx, client)
	res, _ = workspaceRPC(p, 40, "session/load", session, f.a)
	if res.Error != nil {
		t.Fatalf("could not reload abandoned session: %+v", res.Error)
	}
	f.prompt(p, 32, session, "edit again", false)
	if result := f.result(session, "write_file"); result != `{"status": "written"}` {
		t.Fatalf("fresh abandoned row still blocked writes: %s", result)
	}
	var fresh int
	stepMust(t, f.db.QueryRow(f.ctx, `SELECT count(*) FROM arclet_core.workspace_undo WHERE op_key=$1`, key).Scan(&fresh))
	if fresh != 1 {
		t.Fatalf("fresh abandoned row pruned early = %d, want 1", fresh)
	}
	stepMust(t, execWorkspaceSQL(f, `UPDATE arclet_core.workspace_undo
		SET settled_at=clock_timestamp() - interval '31 days' WHERE op_key=$1`, key))
	f.prompt(p, 33, session, "edit", false)
	if result := f.result(session, "write_file"); result != `{"status": "written"}` {
		t.Fatalf("write after abandon did not clear the overlap block: %s", result)
	}
	var rows int
	stepMust(t, f.db.QueryRow(f.ctx, `SELECT count(*) FROM arclet_core.workspace_undo WHERE op_key=$1`, key).Scan(&rows))
	if rows != 0 {
		t.Fatalf("abandoned rows surviving the 30-day prune = %d, want 0", rows)
	}
	// The row is now gone: a rowless FAULTED task (the state the faulted
	// re-abandon left behind) with the real fault result must still not
	// block the scope - this is the regression for the faulted-expiry hole.
	stepMust(t, execWorkspaceSQL(f, `UPDATE arclet_core.task SET result='{"error":"restart_limit"}' WHERE id=$1`, child))
	f.prompt(p, 34, session, "edit again", false)
	if result := f.result(session, "write_file"); result != `{"status": "written"}` {
		t.Fatalf("rowless faulted task blocked the write after prune: %s", result)
	}
	got, err := os.ReadFile(target)
	stepMust(t, err)
	if string(got) != "edited again" {
		t.Fatalf("post-abandon write bytes = %q, want edited again", got)
	}
}

func execWorkspaceSQL(f *workspaceACPFixture, sql string, args ...any) error {
	_, err := f.db.Exec(f.ctx, sql, args...)
	return err
}

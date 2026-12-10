package engine

// Order S28b0-1: migration 0024 applied to a POPULATED workspace_undo table
// leaves every pre-existing row intact and enforces the new CHECK.
import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestWorkspaceAbandonedMigrationKeepsRows(t *testing.T) {
	ctx := context.Background()
	pool, err := Connect(ctx, newEmptyDB(t), fastLimits())
	must(t, err)
	defer pool.Close()
	// Pre-0024 schema: migrations 0..22 (0000..0023).
	must(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for i := range 23 {
			data := migrationBytes(i)
			if _, err := tx.Exec(ctx, string(data), pgx.QueryExecModeSimpleProtocol); err != nil {
				return err
			}
			if i == 0 {
				if _, err := tx.Exec(ctx, createLedger); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO arclet_core.schema_version VALUES ($1,$2)`, i+1, callDigest(string(data))); err != nil {
				return err
			}
		}
		return nil
	}))
	if _, err := pool.Exec(ctx, `INSERT INTO arclet_core.session(id) VALUES ('abandon-mig')`); err != nil {
		t.Fatalf("seed session: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO arclet_core.lease(session_id) VALUES ('abandon-mig')`); err != nil {
		t.Fatalf("seed lease: %v", err)
	}
	var taskID int64
	if err := pool.QueryRow(ctx, `INSERT INTO arclet_core.task(session_id,kind,state) VALUES ('abandon-mig','tool','done') RETURNING id`).Scan(&taskID); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	sha := strings.Repeat("a", 64)
	scope := strings.Repeat("b", 64)
	type row struct {
		key, disposition string
		settled          bool
		stages           string
	}
	rows := []row{
		{"abandon-mig:p1", "pending", false, ""},
		{"abandon-mig:a1", "applied", true, "st:1"},
		{"abandon-mig:r1", "restoring", false, "st:2"},
		{"abandon-mig:d1", "restored", true, "st:3"},
	}
	for _, r := range rows {
		var rowTask int64
		if err := pool.QueryRow(ctx, `INSERT INTO arclet_core.task(session_id,kind,state) VALUES ('abandon-mig','tool','done') RETURNING id`).Scan(&rowTask); err != nil {
			t.Fatalf("seed task for %s: %v", r.key, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO arclet_core.intent(task_id,tool,tool_version,replay,args,op_key)
			VALUES ($1,'write_file',1,'unsafe','{}'::jsonb,$2)`, rowTask, r.key); err != nil {
			t.Fatalf("seed %s (%s, settled=%t, stages=%s): %v", r.key, r.disposition, r.settled, r.stages, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO arclet_core.workspace_undo
			(op_key,install_scope,root_scope,path,pre_absent,post_sha256,apply_stage,post_stamp,settled_at,disposition)
			VALUES ($2,$3,'abandon-mig-root','same.txt',true,$1,
			CASE WHEN $4::text IS NULL THEN NULL ELSE $4::text END,
			CASE WHEN $4::text IS NULL THEN NULL ELSE 'st:post:'||$4::text END,
			CASE WHEN $5::boolean THEN clock_timestamp() ELSE NULL END,
			$6)`, sha, r.key, scope, nullIfEmpty(r.stages), r.settled, r.disposition); err != nil {
			t.Fatalf("seed %s (%s, settled=%t, stages=%s): %v", r.key, r.disposition, r.settled, r.stages, err)
		}
	}
	// Apply 0024 on the populated table.
	data := migrationBytes(23)
	if _, err := pool.Exec(ctx, string(data), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("apply migration 0024: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO arclet_core.schema_version VALUES (24,$1)`, callDigest(string(data))); err != nil {
		t.Fatalf("record migration 0024: %v", err)
	}
	var count int
	must(t, pool.QueryRow(ctx, `SELECT count(*) FROM arclet_core.workspace_undo`).Scan(&count))
	if count != len(rows) {
		t.Fatalf("migration 0024 lost rows: %d remain, want %d", count, len(rows))
	}
	for _, r := range rows {
		var got string
		must(t, pool.QueryRow(ctx, `SELECT disposition FROM arclet_core.workspace_undo WHERE op_key=$1`, r.key).Scan(&got))
		if got != r.disposition {
			t.Fatalf("row %s disposition = %q, want %q", r.key, got, r.disposition)
		}
	}
	// The new CHECK admits abandoned-with-settlement and refuses abandoned-without.
	if _, err := pool.Exec(ctx, `INSERT INTO arclet_core.intent(task_id,tool,tool_version,replay,args,op_key)
		VALUES ($1,'write_file',1,'unsafe','{}'::jsonb,'abandon-mig:ab1')`, taskID); err != nil {
		t.Fatalf("seed abandoned-admit intent: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO arclet_core.workspace_undo
		(op_key,install_scope,root_scope,path,pre_absent,post_sha256,settled_at,disposition)
		VALUES ('abandon-mig:ab1',$1,'abandon-mig-root','other.txt',true,$2,now(),'abandoned')`, scope, sha); err != nil {
		t.Fatalf("seed abandoned row: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO arclet_core.workspace_undo
		(op_key,install_scope,root_scope,path,pre_absent,post_sha256,disposition)
		VALUES ('abandon-mig:ab2',$1,'abandon-mig-root','other2.txt',true,$2,'abandoned')`, scope, sha); err == nil {
		t.Fatal("abandoned row without settled_at was admitted by the new CHECK")
	}
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

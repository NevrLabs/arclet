package engine

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestSessionWorkspaceBindingIsImmutable(t *testing.T) {
	e := newEngine(t, newDB(t), "workspace-schema", fastLimits())
	ctx := t.Context()
	const pin = `{"mode":"cwd","path":"/project/a","dev":"18446744073709551615","ino":"2","scope":"fixture-a"}`
	exec := func(sql string, args ...any) error {
		_, err := e.Pool.Exec(ctx, sql, args...)
		return err
	}
	must(t, e.CreateSession(ctx, "legacy"))
	must(t, e.CreateSession(ctx, "invalid"))
	const update = `UPDATE arclet_core.session SET workspace_binding=$2::jsonb WHERE id=$1`
	const insert = `INSERT INTO arclet_core.session(id,workspace_binding) VALUES ($1,$2::jsonb)`
	must(t, exec(update, "legacy", pin))
	must(t, exec(update, "legacy", pin))
	must(t, exec(insert, "disabled", `{"mode":"disabled"}`))
	refuses := func(err error, message string) {
		t.Helper()
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "23514" || (pg.Message != message && pg.ConstraintName != message) {
			t.Fatalf("expected %s; got %v", message, err)
		}
	}
	for _, value := range []any{nil, `{"mode":"disabled"}`, `{"mode":"cwd","path":"/project/b","dev":"18446744073709551615","ino":"2","scope":"fixture-a"}`} {
		refuses(exec(update, "legacy", value), "session workspace binding is immutable")
	}
	for _, value := range []string{`null`, `[]`, `{"mode":"other"}`, `{"mode":"disabled","path":"/project"}`, `{"mode":"cwd","path":"/project"}`, `{"mode":"cwd","path":"/project/..","dev":"1","ino":"2","scope":"fixture"}`, `{"mode":"cwd","path":"/project","dev":"18446744073709551616","ino":"2","scope":"fixture"}`} {
		refuses(exec(update, "invalid", value), "session_workspace_binding_shape")
		refuses(exec(insert, "invalid-insert", value), "session_workspace_binding_shape")
	}
	wantEq(t, "original workspace", q[string](t, e, `SELECT workspace_binding->>'path' FROM arclet_core.session WHERE id='legacy'`), "/project/a")
}

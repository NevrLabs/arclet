package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestSkillNameSelectionAndReplay(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "skill-name-fixture", fastLimits())
	name := "A_z-09" + strings.Repeat("x", 58)
	body := "# Selected skill"
	must(t, e.SetSessionSkill(ctx, "chat", "skill:"+name, &body, true))
	id, err := e.SubmitTurn(ctx, "chat", "req", "hello", "fallback skill")
	must(t, err)
	stored := q[[]byte](t, e, `SELECT input FROM arclet_core.task WHERE id=$1`, id)
	pin, ok := checkedSkillSnapshot(stored)
	if !ok || pin.Name != name || pin.Body != body {
		t.Fatal("admission did not preserve the exact selected name and body for replay")
	}

	for _, invalid := range []string{"", name + "x", "Mixed.Case", "café"} {
		if err := e.SetSessionSkill(ctx, "chat", "skill:"+invalid, &body, true); !errors.Is(err, ErrSkillSnapshotInvalid) {
			t.Errorf("selection for %q: got %v, want skill_snapshot_invalid", invalid, err)
		}
		p := skillPin{Version: 1, Name: invalid, Body: body}
		// A correct digest isolates the name policy from the integrity check.
		input := mustJSON(map[string]skillSnapshot{"skill_snapshot": {skillPin: p, Digest: p.digest()}})
		if _, ok := checkedSkillSnapshot(input); ok {
			t.Errorf("replay accepted invalid name %q despite checking a valid digest", invalid)
		}

		// Exercise the issued check constraint independently of SetSessionSkill.
		_, err := e.Pool.Exec(ctx, `UPDATE arclet_core.session_skill SET name=$1 WHERE session_id='chat'`, invalid)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.TableName != "session_skill" {
			t.Fatalf("stored name %q: want session_skill check violation, got %v", invalid, err)
		}
	}
	value, err := e.SessionSkillValue(ctx, "chat")
	must(t, err)
	if value != "skill:"+name {
		t.Fatal("refused selection changed the previously committed skill")
	}
}

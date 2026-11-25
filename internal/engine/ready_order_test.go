package engine

import (
	"fmt"
	"slices"
	"testing"
)

func TestReadySessionsOrdersByParentAtBatchLimit(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "ordering", fastLimits())
	must(t, e.CreateSession(ctx, "old-turn"))
	parent := q[int64](t, e, `INSERT INTO arclet_core.task(session_id, kind, state)
		VALUES ('old-turn', 'turn', 'waiting') RETURNING id`)

	_, err := e.Pool.Exec(ctx, `WITH sessions AS (
		INSERT INTO arclet_core.session(id)
		SELECT 'other-' || i FROM generate_series(1, 256) AS n(i) RETURNING id
	), leases AS (INSERT INTO arclet_core.lease(session_id) SELECT id FROM sessions)
	INSERT INTO arclet_core.task(session_id, kind)
	SELECT 'other-' || i, 'turn' FROM generate_series(1, 256) AS n(i) ORDER BY i`)
	must(t, err)
	_, err = e.Pool.Exec(ctx, `INSERT INTO arclet_core.task(session_id, kind, parent_id)
		VALUES ('old-turn', 'tool', $1), ('old-turn', 'turn', NULL)`, parent)
	must(t, err)

	got, err := e.ReadySessions(ctx)
	must(t, err)
	wantEq(t, "ready batch size", len(got), 256)
	want := []string{"old-turn"}
	for i := 1; i < 256; i++ {
		want = append(want, fmt.Sprintf("other-%d", i))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ready batch first=%s last=%s includes old-turn=%t; want exact parent-first batch ending at other-255", got[0], got[len(got)-1], slices.Contains(got, "old-turn"))
	}
}

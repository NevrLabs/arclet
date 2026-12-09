package engine

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestSessionReasoningCatalogPin(t *testing.T) {
	ctx := t.Context()
	pool, err := Connect(ctx, newEmptyDB(t), fastLimits())
	must(t, err)
	defer pool.Close()
	for i := range migrations {
		if _, err := pool.Exec(ctx, string(migrationBytes(i)), pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("migration %s: %v", migrationFile(i), err)
		}
	}
	var fingerprint string
	must(t, pool.QueryRow(ctx, catalogSQL).Scan(&fingerprint))
	t.Fatalf("session reasoning catalog pin %s", fingerprint)
}

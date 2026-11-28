package engine

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type readinessTrace func(context.Context, pgx.TraceQueryStartData)

func (f readinessTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	f(ctx, q)
	return ctx
}

func (readinessTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestSearchSchemaReadiness(t *testing.T) {
	e := newEngine(t, newDB(t), "search-readiness-fixture", fastLimits())
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	home := t.TempDir()
	must(t, os.Chmod(home, 0700))
	must(t, e.BindStandingMemory(ctx, home, nil))
	must(t, e.CreateSession(ctx, "s"))
	id, err := e.SubmitTurn(ctx, "s", "req", "readinessneedle", "")
	must(t, err)

	// Search must reuse its snapshot connection for readiness. The fixture's
	// separate pool can still hold the ledger lock while the reader waits.
	cfg := e.Pool.Config()
	cfg.MinConns, cfg.MaxConns = 0, 1
	var intervened bool
	arm := false
	cfg.ConnConfig.Tracer = readinessTrace(func(ctx context.Context, q pgx.TraceQueryStartData) {
		if !arm || intervened || !strings.Contains(q.SQL, "FROM arclet_core.standing_memory WHERE singleton") {
			return
		}
		// Readiness has already inspected the current ledger. Publish a
		// pending ledger and a different, still-matchable excerpt together.
		intervened = true
		tag, err := e.Pool.Exec(ctx, `WITH pending AS (
			DELETE FROM arclet_core.schema_version
			WHERE version=(SELECT max(version) FROM arclet_core.schema_version)
			RETURNING version
		) UPDATE arclet_core.task
		SET input=jsonb_set(input, '{prompt}', to_jsonb('readinessneedle changed'::text))
		WHERE id=$1 AND EXISTS (SELECT 1 FROM pending)`, id)
		must(t, err)
		wantEq(t, "number of updated turns after ledger change", tag.RowsAffected(), int64(1))
	})
	reader, err := pgxpool.NewWithConfig(ctx, cfg)
	must(t, err)
	defer reader.Close()
	search := func() ([]SearchHit, error) {
		return SearchHistory(ctx, reader, home, "readinessneedle", "s", 1)
	}
	wantHit := func() {
		t.Helper()
		hits, err := search()
		must(t, err)
		if len(hits) != 1 || hits[0].Session != "s" || hits[0].Request != "req" {
			t.Fatalf("search did not find the seeded turn: %v", hits)
		}
	}
	must(t, SchemaReady(ctx, e.Pool))
	wantHit()

	// Hold the ledger, not the search tables, so the timeout happens during readiness.
	lock, err := e.Pool.Begin(ctx)
	must(t, err)
	defer lock.Rollback(context.WithoutCancel(ctx))
	_, err = lock.Exec(ctx, `LOCK arclet_core.schema_version IN ACCESS EXCLUSIVE MODE`)
	must(t, err)
	hits, err := search()
	if !errors.Is(err, ErrSearchTimeout) || ctx.Err() != nil || len(hits) != 0 {
		t.Fatalf("held ledger: want statement timeout and no hits, got %v, %v", hits, err)
	}
	must(t, lock.Rollback(ctx))
	wantHit()

	// A current-length but invalid ledger must keep the inspector's diagnostic.
	version := len(migrations)
	var checksum string
	must(t, e.Pool.QueryRow(ctx, `SELECT checksum FROM arclet_core.schema_version WHERE version=$1`, version).Scan(&checksum))
	badChecksum := strings.Repeat("0", 64)
	if checksum == badChecksum {
		badChecksum = strings.Repeat("1", 64)
	}
	tag, err := e.Pool.Exec(ctx, `UPDATE arclet_core.schema_version SET checksum=$1 WHERE version=$2`, badChecksum, version)
	must(t, err)
	wantEq(t, "checksum rows changed", tag.RowsAffected(), int64(1))
	badLedger := "Arclet migration " + migrationFile(version-1) + " checksum mismatch; restore or use the matching binary"
	if err := SchemaReady(ctx, e.Pool); err == nil || err.Error() != badLedger {
		t.Fatalf("SchemaReady for bad checksum: got %v, want %q", err, badLedger)
	}
	hits, err = search()
	if err == nil || err.Error() != badLedger || len(hits) != 0 {
		t.Fatalf("search for bad checksum: got %v, %v; want no hits and %q", hits, err, badLedger)
	}
	_, err = e.Pool.Exec(ctx, `UPDATE arclet_core.schema_version SET checksum=$1 WHERE version=$2`, checksum, version)
	must(t, err)

	arm = true
	hits, err = search()
	must(t, err)
	if !intervened || len(hits) != 1 || hits[0].Session != "s" || hits[0].Request != "req" || hits[0].Excerpt != "readinessneedle" {
		t.Fatalf("in-flight search must keep the ready snapshot and original excerpt: intervened=%t, hits=%v", intervened, hits)
	}
	const pending = "Arclet schema is not ready; run arclet migrate --plan, then arclet migrate (or arclet init for a new install)"
	if err := SchemaReady(ctx, e.Pool); err == nil || err.Error() != pending {
		t.Fatalf("SchemaReady for pending ledger: got %v, want %q", err, pending)
	}
	hits, err = search()
	if err == nil || err.Error() != pending || len(hits) != 0 {
		t.Fatalf("search for pending ledger: got %v, %v; want no hits and %q", hits, err, pending)
	}
}

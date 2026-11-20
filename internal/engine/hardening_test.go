package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestConnectTransport(t *testing.T) {
	t.Setenv("PGSERVICE", "")
	t.Setenv("PGSSLMODE", "")
	t.Setenv("PGSSLROOTCERT", "")
	for _, tc := range []struct {
		name, dsn string
		wantError bool
	}{
		{"unix", "postgres://arclet@/arclet?host=/no-server&sslmode=disable", false},
		{"localhost", "host=localhost sslmode=disable", false},
		{"loopback-v4", "host=127.0.0.2 sslmode=disable", false},
		{"loopback-v6", "postgres://arclet@[::1]/arclet?sslmode=disable", false},
		{"mapped-loopback", "host=::ffff:127.0.0.1 sslmode=disable", false},
		{"remote-default", "host=db.example.invalid", true},
		{"remote-disable", "postgres://arclet@192.0.2.1/arclet?sslmode=disable", true},
		{"remote-require", "host=db.example.invalid sslmode=require", true},
		{"remote-allow", "host=db.example.invalid sslmode=allow", true},
		{"remote-verify-ca", "host=db.example.invalid sslmode=verify-ca", false},
		{"remote-verify-full", "postgres://arclet@db.example.invalid/arclet?sslmode=verify-full", false},
		{"remote-fallback", "host=/no-server,db.example.invalid,127.0.0.1 sslmode=prefer", true},
		{"verified-fallback", "host=/no-server,db.example.invalid sslmode=verify-full", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Zero minimum connections: inspect the policy without dialing PostgreSQL.
			dsn := tc.dsn + " pool_min_conns=0 pool_min_idle_conns=0"
			if strings.HasPrefix(tc.dsn, "postgres://") {
				dsn = tc.dsn + "&pool_min_conns=0&pool_min_idle_conns=0"
			}
			pool, err := Connect(context.Background(), dsn, DefaultLimits)
			if pool != nil {
				pool.Close()
			}
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "verify-full or verify-ca") {
					t.Errorf("expected verified TLS policy refusal, got %v", err)
				}
			} else if err != nil {
				t.Errorf("expected configuration to parse: %v", err)
			}
		})
	}
}

func TestConnectPinsSearchPath(t *testing.T) {
	e := newEngine(t, newDB(t)+"&search_path=public", "a", fastLimits())
	wantEq(t, "search_path", q[string](t, e, `SHOW search_path`), "pg_catalog")
}

func TestReadySessionsBound(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "a", fastLimits())
	// Sessions created in descending name order: the oldest work belongs to
	// the alphabetically last session, which an alphabetical cap would starve.
	_, err := e.Pool.Exec(ctx, `WITH sessions AS (
		INSERT INTO arclet_core.session(id) SELECT 's-' || i FROM generate_series(399, 100, -1) AS n(i) RETURNING id
	), leases AS (INSERT INTO arclet_core.lease(session_id) SELECT id FROM sessions)
	INSERT INTO arclet_core.task(session_id, kind) SELECT 's-' || i, 'turn' FROM generate_series(399, 100, -1) AS n(i)`)
	must(t, err)
	ids, err := e.ReadySessions(ctx)
	must(t, err)
	wantEq(t, "ready batch size", len(ids), 256)
	wantEq(t, "oldest ready work first", ids[0], "s-399")
	wantEq(t, "last ready session in batch", ids[len(ids)-1], "s-144")
}

func TestTaskHistoryIndex(t *testing.T) {
	e := newEngine(t, newDB(t), "a", fastLimits())
	wantEq(t, "history index", q[bool](t, e, `SELECT EXISTS (
		SELECT 1 FROM pg_indexes WHERE schemaname='arclet_core' AND tablename='task'
		AND indexdef LIKE '% (session_id, kind, id)')`), true)
}

func TestSubmissionRequestIDConstraint(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "a", fastLimits())
	must(t, e.CreateSession(ctx, "s"))
	for _, id := range []string{"abc_123-XYZ", "sched-42--123", strings.Repeat("a", 64)} {
		_, err := e.Submit(ctx, "s", id, "test", nil)
		must(t, err)
	}
	for _, id := range []string{"two words", "with/slash", "hermes:42", strings.Repeat("a", 65)} {
		_, err := e.Submit(ctx, "s", id, "test", nil)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Errorf("request %q: want check violation, got %v", id, err)
		}
	}
}

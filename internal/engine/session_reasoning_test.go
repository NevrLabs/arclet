package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type sessionReasoningRegistry struct{}

func (r sessionReasoningRegistry) Default() ModelChoice {
	return ModelChoice{ProviderID: "test", ModelID: "qualified"}
}

func (r sessionReasoningRegistry) Lookup(choice ModelChoice) (ModelTarget, error) {
	if choice.ProviderID != "test" {
		return ModelTarget{}, ErrUnknownProvider
	}
	target := ModelTarget{Wire: "openai-chat", Origin: "fixture", ContextTokens: defaultContextTokens}
	switch choice.ModelID {
	case "qualified":
		target.Reasoning = &ReasoningSpec{Efforts: []string{"low", "high"}, MaxCompletionTokens: 8192}
		return target, nil
	case "plain":
		return target, nil
	}
	return ModelTarget{}, ErrUnknownModel
}

func reasoningEffortRow(t *testing.T, e *Engine, session string) string {
	t.Helper()
	var effort string
	err := e.Pool.QueryRow(context.Background(), `SELECT effort FROM arclet_core.session_reasoning WHERE session_id=$1`, session).Scan(&effort)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	must(t, err)
	return effort
}

func TestSessionReasoningCRUDAndSnapshotRead(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "reasoning-crud", fastLimits())
	e.ModelRegistry = sessionReasoningRegistry{}

	must(t, e.SetSessionReasoning(ctx, "a", "high"))
	wantEq(t, "stored effort", reasoningEffortRow(t, e, "a"), "high")
	saved, effective, effort, err := e.SessionModel(ctx, "a")
	must(t, err)
	if saved != nil || effective == nil || *effective != (ModelChoice{ProviderID: "test", ModelID: "qualified"}) || effort != "high" {
		t.Fatalf("one-snapshot view = saved %+v effective %+v effort %q", saved, effective, effort)
	}
	must(t, e.SetSessionReasoning(ctx, "a", "low"))
	wantEq(t, "updated effort", reasoningEffortRow(t, e, "a"), "low")
	must(t, e.SetSessionReasoning(ctx, "a", "default"))
	wantEq(t, "cleared effort", reasoningEffortRow(t, e, "a"), "")
	must(t, e.SetSessionReasoning(ctx, "a", "default"))
	// M3 (review): the pure clear is idempotent - a session that never
	// existed has nothing to clear, so this is a no-op success.
	if err := e.SetSessionReasoning(ctx, "missing", "default"); err != nil {
		t.Fatalf("default clear on a missing session = %v", err)
	}
	if err := e.SetSessionReasoning(ctx, "a", "ultra"); !errors.Is(err, ErrReasoningUnsupported) {
		t.Fatalf("unlisted effort = %v", err)
	}
	must(t, e.SetSessionModel(ctx, "a", ModelChoice{ProviderID: "test", ModelID: "plain"}))
	if err := e.SetSessionReasoning(ctx, "a", "high"); !errors.Is(err, ErrReasoningUnsupported) {
		t.Fatalf("effort on unqualified model = %v", err)
	}
}

func TestSessionReasoningResetsOnlyOnSelectorChange(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "reasoning-reset", fastLimits())
	e.ModelRegistry = sessionReasoningRegistry{}
	qualified := ModelChoice{ProviderID: "test", ModelID: "qualified"}
	plain := ModelChoice{ProviderID: "test", ModelID: "plain"}

	must(t, e.SetSessionReasoning(ctx, "a", "high"))
	wantEq(t, "precondition effort", reasoningEffortRow(t, e, "a"), "high")
	must(t, e.SetSessionModel(ctx, "a", qualified))
	wantEq(t, "inherit to explicit reset", reasoningEffortRow(t, e, "a"), "")

	must(t, e.SetSessionReasoning(ctx, "a", "high"))
	wantEq(t, "precondition explicit effort", reasoningEffortRow(t, e, "a"), "high")
	must(t, e.SetSessionModel(ctx, "a", qualified))
	wantEq(t, "unchanged explicit selector preserves", reasoningEffortRow(t, e, "a"), "high")
	must(t, e.SetSessionModel(ctx, "a", plain))
	wantEq(t, "explicit selector change resets", reasoningEffortRow(t, e, "a"), "")

	must(t, e.ResetSessionModel(ctx, "a"))
	must(t, e.SetSessionReasoning(ctx, "a", "high"))
	wantEq(t, "precondition inherited effort", reasoningEffortRow(t, e, "a"), "high")
	must(t, e.ResetSessionModel(ctx, "a"))
	wantEq(t, "inherit to inherit preserves", reasoningEffortRow(t, e, "a"), "high")
}

// Sibling of the reasoning lock proof: the pre-existing writeSessionModel
// admission lock must itself be load-bearing (review finding M1 - the invalid
// probe that removed it passed, so nothing else catches its removal).
func TestSessionModelWriteWaitsForAdmissionLock(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "reasoning-lock", fastLimits())
	e.ModelRegistry = sessionReasoningRegistry{}
	must(t, e.CreateSession(ctx, "locked"))
	must(t, e.SetSessionModel(ctx, "locked", ModelChoice{ProviderID: "test", ModelID: "qualified"}))

	tx, err := e.Pool.Begin(ctx)
	must(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	var blocker int
	must(t, tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
	_, err = tx.Exec(ctx, `SELECT 1 FROM arclet_core.session WHERE id=$1 FOR NO KEY UPDATE`, "locked")
	must(t, err)
	done := make(chan error, 1)
	go func() {
		done <- e.SetSessionModel(ctx, "locked", ModelChoice{ProviderID: "test", ModelID: "plain"})
	}()
	const blocking = `SELECT count(*) > 0 FROM pg_stat_activity activity
		WHERE activity.pid <> $1 AND activity.wait_event_type='Lock' AND $1 = ANY(pg_blocking_pids(activity.pid))`
	waitFor(t, "session-model write blocked behind the admission lock", 2*time.Second, func() bool {
		var waiting bool
		return e.Pool.QueryRow(ctx, blocking, blocker).Scan(&waiting) == nil && waiting
	})
	select {
	case err := <-done:
		t.Fatalf("session-model write completed while the admission lock was held: %v", err)
	default:
	}
	must(t, tx.Rollback(ctx))
	must(t, <-done)
	saved, _, _, err := e.SessionModel(ctx, "locked")
	must(t, err)
	wantEq(t, "write after release", *saved, ModelChoice{ProviderID: "test", ModelID: "plain"})
}

func TestSessionReasoningWriteWaitsForAdmissionLock(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "reasoning-lock", fastLimits())
	e.ModelRegistry = sessionReasoningRegistry{}
	must(t, e.CreateSession(ctx, "locked"))
	must(t, e.SetSessionReasoning(ctx, "locked", "high"))
	wantEq(t, "lock precondition row", reasoningEffortRow(t, e, "locked"), "high")

	tx, err := e.Pool.Begin(ctx)
	must(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	var blocker int
	must(t, tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
	_, err = tx.Exec(ctx, `SELECT 1 FROM arclet_core.session WHERE id=$1 FOR NO KEY UPDATE`, "locked")
	must(t, err)
	done := make(chan error, 1)
	go func() {
		done <- e.SetSessionReasoning(ctx, "locked", "default")
	}()
	const blocking = `SELECT count(*) > 0 FROM pg_stat_activity activity
		WHERE activity.pid <> $1 AND activity.wait_event_type='Lock' AND $1 = ANY(pg_blocking_pids(activity.pid))`
	waitFor(t, "reasoning write blocked behind the admission lock", 2*time.Second, func() bool {
		var waiting bool
		return e.Pool.QueryRow(ctx, blocking, blocker).Scan(&waiting) == nil && waiting
	})
	select {
	case err := <-done:
		t.Fatalf("reasoning write completed while the admission lock was held: %v", err)
	default:
	}
	must(t, tx.Rollback(ctx))
	must(t, <-done)
	wantEq(t, "write after release", reasoningEffortRow(t, e, "locked"), "")
}

type noLookupReasoningRegistry struct {
	sessionReasoningRegistry
	lookups *int
}

func (r noLookupReasoningRegistry) Lookup(choice ModelChoice) (ModelTarget, error) {
	*r.lookups++
	return ModelTarget{}, errors.New("lookup must not run")
}

func TestSessionReasoningDefaultClearDoesNotConsultCatalog(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "reasoning-clear", fastLimits())
	e.ModelRegistry = sessionReasoningRegistry{}
	must(t, e.SetSessionModel(ctx, "a", ModelChoice{ProviderID: "test", ModelID: "plain"}))
	lookups := 0
	e.ModelRegistry = noLookupReasoningRegistry{sessionReasoningRegistry{}, &lookups}
	must(t, e.SetSessionReasoning(ctx, "a", "default"))
	wantEq(t, "catalog lookups during pure clear", lookups, 0)
}

func TestSessionReasoningMigrationUpgrade(t *testing.T) {
	ctx := t.Context()
	pool, err := Connect(ctx, newEmptyDB(t), fastLimits())
	must(t, err)
	defer pool.Close()
	e := &Engine{Pool: pool, Runtime: "reasoning-migration", Lim: fastLimits()}
	must(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for i := range 21 {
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
		_, err := tx.Exec(ctx, `INSERT INTO arclet_core.session(id) VALUES ('reasoning-legacy');
			INSERT INTO arclet_core.lease(session_id) VALUES ('reasoning-legacy');
			INSERT INTO arclet_core.session_model(session_id,provider_id,model_id) VALUES ('reasoning-legacy','test','qualified');
			INSERT INTO arclet_core.entry(session_id,kind,body) VALUES ('reasoning-legacy','user','{"text":"keep"}');`, pgx.QueryExecModeSimpleProtocol)
		return err
	}))
	steps, err := Migrate(ctx, pool, false, nil)
	must(t, err)
	wantEq(t, "migration steps", strings.Join(steps, ","), "apply 0022_session_reasoning.sql,apply 0023_delivery_lineage.sql,apply 0024_workspace_abandoned.sql,apply 0025_workspace_patch.sql")
	wantEq(t, "legacy model row", q[string](t, e, `SELECT provider_id || ':' || model_id FROM arclet_core.session_model WHERE session_id='reasoning-legacy'`), "test:qualified")
	wantEq(t, "legacy history", q[string](t, e, `SELECT body->>'text' FROM arclet_core.entry WHERE session_id='reasoning-legacy'`), "keep")
	wantEq(t, "current catalog", q[string](t, e, catalogSQL), currentCatalog)
}

package engine

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/secrets"
)

func TestEditorDeclarationSameLeaseRetry(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "worker", fastLimits())
	must(t, e.CreateSession(ctx, "s"))
	root, err := e.SubmitTurn(ctx, "s", "r", "retry fixture", "")
	must(t, err)
	lease, err := e.Acquire(ctx, "s")
	must(t, err)
	defer lease.Release(ctx)
	first, err := lease.pick(ctx)
	must(t, err)
	if first == nil || first.id != root || first.phase != 0 || first.attempt != 1 {
		t.Fatal("expected original running phase-zero attempt")
	}
	deadline := time.Now().Add(10 * time.Second)
	lookups := 0
	e.EditorReady = func(_ context.Context, session string, id int64) time.Time {
		lookups++
		wantEq(t, "claim session", session, "s")
		wantEq(t, "claim root", id, root)
		return deadline
	}
	must(t, lease.claimEditor(ctx, first))
	wantEq(t, "retained claim", lease.editorRoot, root)
	wantEq(t, "original deadline", lease.editorDeadline, deadline)
	// Keep the source of live custody available so a missing attempt check
	// cannot pass by falling through an unwired gateway callback.
	checks := 0
	e.EditorDeclarationCurrent = func(session string, id int64, original time.Time) bool {
		checks++
		return session == "s" && id == root && original.Equal(deadline)
	}
	must(t, lease.interruptSelf(ctx, first))
	retry, err := lease.pick(ctx)
	must(t, err)
	if retry == nil || retry.id != root || retry.phase != 0 || retry.attempt != 2 {
		t.Fatal("same lease did not pick a same-phase retry")
	}
	opens := 0
	e.Model = fixtureModel(func(_ context.Context, input json.RawMessage) (io.ReadCloser, error) {
		opens++
		var req toolReq
		if err := json.Unmarshal(input, &req); err != nil {
			return nil, err
		}
		wantEq(t, "retry model declarations", len(req.Tools), 0)
		return io.NopCloser(strings.NewReader("retry fixture answer")), nil
	})
	must(t, lease.runAdmission(ctx, retry))
	wantEq(t, "holder lookups", lookups, 1)
	wantEq(t, "retry declaration checks", checks, 0)
	wantEq(t, "retry opens", opens, 1)
	wantJSON(t, e, root, `{"text":"retry fixture answer"}`)
	wantEq(t, "running retry used original generation", q[bool](t, e, `SELECT EXISTS (
		SELECT 1 FROM arclet_core.attempt WHERE task_id=$1 AND attempt_no=2 AND lease_generation=$2 AND state='done'
	)`, root, lease.Gen), true)
}

func TestEditorDeclarationLostAfterEstimateContinuesOrdinary(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "worker", fastLimits())
	// The re-encoded request is built from unprojected messages, so it must be
	// projected again before it leaves: a stored value in the prompt proves it.
	const canary = "fixture-hidden-value"
	origin, err := secrets.ParseProviderOrigin("https://example.com", false)
	must(t, err)
	must(t, secrets.Set(ctx, e.Pool, make([]byte, 32), "fixture", origin, []byte(canary)))
	must(t, e.CreateSession(ctx, "s"))
	root, err := e.SubmitTurn(ctx, "s", "r", "post-receipt custody fixture "+canary, "")
	must(t, err)
	lease, err := e.Acquire(ctx, "s")
	must(t, err)
	defer lease.Release(ctx)
	picked, err := lease.pick(ctx)
	must(t, err)
	if picked == nil || picked.id != root || picked.phase != 0 || picked.attempt != 1 {
		t.Fatal("expected original running phase-zero attempt")
	}
	deadline := time.Now().Add(30 * time.Second)
	e.EditorReady = func(_ context.Context, session string, id int64) time.Time {
		if session == "s" && id == root {
			return deadline
		}
		return time.Time{}
	}
	must(t, lease.claimEditor(ctx, picked))
	checks := 0
	e.EditorDeclarationCurrent = func(session string, id int64, original time.Time) bool {
		checks++
		return session == "s" && id == root && original.Equal(deadline) && checks <= 3 && time.Now().Before(deadline)
	}
	e.Tools["echo"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
		return "ordinary", nil
	})
	model := &toolModel{step: func([]wireMsg) (string, string) { return "finished", "" }}
	e.Model = model
	must(t, lease.runAdmission(ctx, picked))
	wantEq(t, "custody checks", checks, 4)
	wantEq(t, "model requests", model.requests(), 1)
	for _, tool := range model.reqs[0].Tools {
		if tool.Function.Name == editorToolName {
			t.Fatal("post-receipt custody loss still sent the editor declaration")
		}
	}
	for _, m := range model.reqs[0].Messages {
		if strings.Contains(m.Content, canary) {
			t.Fatal("post-receipt re-projection sent a stored value to the provider")
		}
	}
	wantJSON(t, e, root, `{"text":"finished"}`)
	wantEq(t, "root crashes", crashes(t, e, root), 0)
	wantEq(t, "committed dispatch estimates", q[int](t, e, `SELECT count(*)::int FROM arclet_core.context_event
		WHERE session_id='s' AND root_task_id=$1 AND disposition='context_estimated'`, root), 1)
}

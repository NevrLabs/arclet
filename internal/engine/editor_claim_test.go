package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestEditorFirstAttemptClaim(t *testing.T) {
	ctx := t.Context()
	dsn := newDB(t)
	e := newEngine(t, dsn, "first", fastLimits())
	other := newEngine(t, dsn, "second", fastLimits())
	for _, tc := range []string{"exact", "retry", "takeover", "cancel"} {
		t.Run(tc, func(t *testing.T) {
			must(t, e.CreateSession(ctx, tc))
			root, err := e.SubmitTurn(ctx, tc, "r", "hello", "")
			must(t, err)
			lease, err := e.Acquire(ctx, tc)
			must(t, err)
			defer lease.Release(ctx)
			picked, err := lease.pick(ctx)
			must(t, err)
			if picked == nil || picked.id != root || picked.attempt != 1 || picked.phase != 0 {
				t.Fatal("did not pick the exact root's first attempt")
			}
			if tc == "retry" {
				must(t, lease.interruptSelf(ctx, picked))
				picked, err = lease.pick(ctx)
				must(t, err)
				if picked == nil || picked.id != root || picked.attempt != 2 || picked.phase != 0 {
					t.Fatal("did not pick the exact root's same-phase retry")
				}
			}
			deadline := time.Now().Add(10 * time.Second)
			var calls, opens int
			e.EditorReady = func(_ context.Context, session string, id int64) time.Time {
				calls++
				wantEq(t, "claim session", session, tc)
				wantEq(t, "claim root", id, root)
				switch tc {
				case "takeover":
					expire(t, other, tc)
					newLease, err := other.Acquire(ctx, tc)
					must(t, err)
					defer newLease.Release(ctx)
				case "cancel":
					must(t, other.Cancel(ctx, tc, "r"))
				}
				return deadline
			}
			e.Model = fixtureModel(func(context.Context, json.RawMessage) (io.ReadCloser, error) {
				opens++
				return io.NopCloser(strings.NewReader("fixture answer")), nil
			})
			err = lease.runAdmission(ctx, picked)
			if tc == "takeover" {
				if !errors.Is(err, ErrFenced) {
					t.Fatalf("takeover: expected fence, got %v", err)
				}
			} else {
				must(t, err)
			}
			wantCalls, wantOpens := 1, 0
			if tc == "retry" {
				wantCalls = 0
			}
			if tc == "retry" || tc == "exact" {
				wantOpens = 1
			}
			wantEq(t, "holder lookups", calls, wantCalls)
			wantEq(t, "provider opens", opens, wantOpens)
			wantRoot, wantDeadline := int64(0), time.Time{}
			if tc == "exact" {
				wantRoot, wantDeadline = root, deadline
			}
			wantEq(t, "claimed root", lease.editorRoot, wantRoot)
			wantEq(t, "claim deadline", lease.editorDeadline, wantDeadline)
		})
	}
}

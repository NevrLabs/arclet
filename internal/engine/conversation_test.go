package engine

import (
	"context"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"
)

type testMessage struct{ Role, Content string }

func TestConversationSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	dsn := newDB(t)
	a := newEngine(t, dsn, "a", fastLimits())
	must(t, a.CreateSession(ctx, "chat"))
	a.Model = recordingModel(t, []testMessage{{"user", "first"}}, "one")
	id, err := a.Submit(ctx, "chat", "req1", TurnKind, "first")
	must(t, err)
	lease, err := a.Acquire(ctx, "chat")
	must(t, err)
	must(t, lease.Drive(ctx))
	must(t, lease.Release(ctx))
	wantJSON(t, a, id, `{"text":"one"}`)

	// Admit the next turn before reopening. The new worker must reconstruct
	// the actual ordered context and run this already-accepted request once.
	next, err := a.Submit(ctx, "chat", "req2", TurnKind, "second")
	must(t, err)
	a.Pool.Close()
	b := newEngine(t, dsn, "b", fastLimits())
	b.Model = recordingModel(t, []testMessage{{"user", "first"}, {"assistant", "one"}, {"user", "second"}}, "two")
	ids, err := b.ReadySessions(ctx)
	must(t, err)
	if !reflect.DeepEqual(ids, []string{"chat"}) {
		t.Fatalf("ready sessions = %v", ids)
	}
	lease, err = b.Acquire(ctx, "chat")
	must(t, err)
	must(t, lease.Drive(ctx))
	must(t, lease.Release(ctx))
	wantJSON(t, b, next, `{"text":"two"}`)
	retry, err := b.Submit(ctx, "chat", "req2", TurnKind, "second")
	must(t, err)
	wantEq(t, "original task", retry, next)
	wantEq(t, "one model attempt", attempts(t, b, next), "done")
	ids, err = b.ReadySessions(ctx)
	must(t, err)
	wantEq(t, "no active sessions", len(ids), 0)
}

func TestAdmittedTurnKeepsSkillOnRetry(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "a", fastLimits())
	must(t, e.CreateSession(ctx, "chat"))
	id, err := e.SubmitTurn(ctx, "chat", "req", "hello", "original skill")
	must(t, err)
	duplicate, err := e.SubmitTurn(ctx, "chat", "req", "hello", "edited skill")
	must(t, err)
	wantEq(t, "same admission", duplicate, id)
	e.Model = recordingModel(t, []testMessage{{"system", "original skill"}, {"user", "hello"}}, "answer")
	lease, err := e.Acquire(ctx, "chat")
	must(t, err)
	must(t, lease.Drive(ctx))
	must(t, lease.Release(ctx))
	wantJSON(t, e, id, `{"text":"answer"}`)
}

type fixtureModel func(context.Context, json.RawMessage) (io.ReadCloser, error)

func (f fixtureModel) Open(ctx context.Context, input json.RawMessage) (io.ReadCloser, error) {
	return f(ctx, input)
}

func recordingModel(t *testing.T, want []testMessage, response string) fixtureModel {
	t.Helper()
	return func(_ context.Context, input json.RawMessage) (io.ReadCloser, error) {
		var got struct{ Messages []testMessage }
		must(t, json.Unmarshal(input, &got))
		if !reflect.DeepEqual(got.Messages, want) {
			t.Errorf("messages = %#v, want %#v", got.Messages, want)
		}
		return io.NopCloser(strings.NewReader(response)), nil
	}
}

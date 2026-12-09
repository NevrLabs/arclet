package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/jackc/pgx/v5"
)

func reasoningWireBody(t *testing.T, pin engine.ReasoningPin) map[string]json.RawMessage {
	t.Helper()
	bodies := make(chan map[string]json.RawMessage, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("reasoning wire body decode: %v", err)
			return
		}
		bodies <- body
		w.Header().Set("Content-Type", "text/event-stream")
	}))
	t.Cleanup(server.Close)
	client := Client{Endpoint: server.URL, Model: "fixture"}
	ctx := engine.WithModelReasoning(t.Context(), pin)
	stream, err := client.Open(ctx, json.RawMessage(`{"messages":[{"role":"user","content":"pin"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	stream.Close()
	return <-bodies
}

func TestReasoningWireFields(t *testing.T) {
	body := reasoningWireBody(t, engine.ReasoningPin{MaxCompletionTokens: 8192, Effort: "high"})
	if len(body) != 5 || string(body["reasoning_effort"]) != `"high"` || string(body["max_completion_tokens"]) != `8192` {
		t.Fatalf("qualified explicit wire body = %v", body)
	}

	body = reasoningWireBody(t, engine.ReasoningPin{MaxCompletionTokens: 8192})
	if len(body) != 4 || string(body["max_completion_tokens"]) != `8192` {
		t.Fatalf("qualified default wire body = %v", body)
	}
	if _, ok := body["reasoning_effort"]; ok {
		t.Fatalf("default effort leaked onto the wire: %v", body)
	}
}

func TestReasoningWireInvalidPinSendsNothing(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls++
	}))
	t.Cleanup(server.Close)
	client := Client{Endpoint: server.URL, Model: "fixture"}
	ctx := engine.WithModelReasoning(t.Context(), engine.ReasoningPin{})
	_, err := client.Open(ctx, json.RawMessage(`{"messages":[{"role":"user","content":"pin"}]}`))
	if err == nil || errors.Is(err, engine.ErrContextBudget) || calls != 0 {
		t.Fatalf("invalid pin outcome: err=%v calls=%d", err, calls)
	}
}

type reasoningCaptureModel struct {
	ctx context.Context
}

func (m *reasoningCaptureModel) Open(ctx context.Context, input json.RawMessage) (io.ReadCloser, error) {
	m.ctx = ctx
	return io.NopCloser(strings.NewReader("done")), nil
}

type reasoningCaptureRegistry struct {
	opener engine.Model
}

func (r reasoningCaptureRegistry) Default() engine.ModelChoice {
	return engine.ModelChoice{ProviderID: "test", ModelID: "qualified"}
}

func (r reasoningCaptureRegistry) Lookup(choice engine.ModelChoice) (engine.ModelTarget, error) {
	if choice.ProviderID != "test" {
		return engine.ModelTarget{}, engine.ErrUnknownProvider
	}
	if choice.ModelID != "qualified" {
		return engine.ModelTarget{}, engine.ErrUnknownModel
	}
	return engine.ModelTarget{
		Wire:          "openai-chat",
		Origin:        "fixture",
		ContextTokens: engine.MinContextTokens,
		Opener:        r.opener,
		Reasoning: &engine.ReasoningSpec{
			Efforts:             []string{"high"},
			MaxCompletionTokens: 8192,
		},
	}, nil
}

func newReasoningCaptureEngine(t *testing.T, opener engine.Model) *engine.Engine {
	t.Helper()
	admin := os.Getenv("ARCLET_TEST_DSN")
	if admin == "" {
		t.Skip("ARCLET_TEST_DSN not set")
	}
	ctx := context.Background()
	name := fmt.Sprintf("s1_openai_reasoning_%d", time.Now().UnixNano())
	c, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		c.Close(ctx)
		t.Fatal(err)
	}
	c.Close(ctx)
	t.Cleanup(func() {
		c, err := pgx.Connect(ctx, admin)
		if err == nil {
			c.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
			c.Close(ctx)
		}
	})
	dsn, err := engine.WithDatabase(admin, name)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := engine.Connect(ctx, dsn, engine.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := engine.Migrate(ctx, pool, false, nil); err != nil {
		t.Fatal(err)
	}
	e := &engine.Engine{Pool: pool, Runtime: "reasoning-recheck", Lim: engine.DefaultLimits}
	clearKey, err := e.BindRedaction(ctx, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(clearKey)
	e.ModelRegistry = reasoningCaptureRegistry{opener: opener}
	return e
}

func TestReasoningWireRecheckUsesPinnedContext(t *testing.T) {
	ctx := t.Context()
	model := &reasoningCaptureModel{}
	e := newReasoningCaptureEngine(t, model)
	if err := e.CreateSession(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	if err := e.SetSessionReasoning(ctx, "s", "high"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SubmitTurn(ctx, "s", "capture", "small prompt", ""); err != nil {
		t.Fatal(err)
	}
	lease, err := e.Acquire(ctx, "s")
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Drive(ctx); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if model.ctx == nil {
		t.Fatal("capture opener did not run")
	}
	pin, ok := engine.ModelReasoning(model.ctx)
	if !ok || pin.MaxCompletionTokens != 8192 || pin.Effort != "high" {
		t.Fatalf("captured pin = %+v, %t", pin, ok)
	}

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}))
	t.Cleanup(server.Close)
	client := Client{Endpoint: server.URL, Model: "fixture"}
	oversized := `{"messages":[{"role":"user","content":` + strconv.Quote(strings.Repeat("x", engine.MinContextTokens)) + `}]}`
	_, err = client.Open(model.ctx, json.RawMessage(oversized))
	if !errors.Is(err, engine.ErrContextBudget) || calls.Load() != 0 {
		t.Fatalf("over-budget pinned recheck: err=%v calls=%d", err, calls.Load())
	}
}

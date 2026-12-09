package openai

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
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

package openai

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
)

func TestNamedResponsesText(t *testing.T) {
	for _, tc := range []struct {
		name, end string
		want      string
	}{
		{"complete", `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"pong"}]}]}}` + "\n\n", ""},
		{"truncated", "", io.ErrUnexpectedEOF.Error()},
		{"incomplete", `data: {"type":"response.incomplete","response":{"status":"incomplete"}}` + "\n\n", "openai: response incomplete"},
		{"refusal", `data: {"type":"response.refusal.done","refusal":"private-response"}` + "\n\n", "openai: response refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts atomic.Int32
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				if r.Method != "POST" || r.URL.RequestURI() != "/v1/responses" {
					t.Error("unexpected Responses route")
				}
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error("invalid request body")
				}
				if len(body) != 4 || string(body["model"]) != `"fixture"` || string(body["store"]) != "false" || string(body["stream"]) != "true" || string(body["input"]) != `[{"role":"developer","content":"be brief"},{"role":"user","content":"ping"}]` {
					t.Error("Responses request fields do not match")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"pong\"}\n\n"+tc.end)
			}))
			defer peer.Close()
			choice := engine.ModelChoice{ProviderID: "direct", ModelID: "fixture"}
			registry, err := NewModelRegistry(t.Context(), nil, nil, false, choice, []NamedProvider{{
				ID: "direct", Wire: "openai-responses", BaseURL: peer.URL + "/v1", Models: []NamedModel{{ID: "fixture", Label: "Fixture", ContextTokens: engine.MinContextTokens}},
			}})
			if err != nil {
				t.Fatal("named Responses route unavailable:", err)
			}
			target, err := registry.Lookup(choice)
			if err != nil || target.Wire != "openai-responses" || target.Origin != peer.URL || posts.Load() != 0 {
				t.Fatal("incorrect Responses target or eager model call")
			}
			for _, input := range []string{
				`{"messages":[{"role":"user","content":"ping"}],"tools":[{"type":"function","function":{"name":"fixture"}}]}`,
				`{"messages":[{"role":"user","content":[{"type":"text","text":"ping"}]}]}`,
			} {
				s, err := target.Opener.Open(t.Context(), json.RawMessage(input))
				if s != nil {
					s.Close()
				}
				if err == nil || posts.Load() != 0 {
					t.Fatal("unsupported Responses input did not fail before POST")
				}
			}
			s, err := target.Opener.Open(t.Context(), json.RawMessage(`{"messages":[{"role":"system","content":"be brief"},{"role":"user","content":"ping"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			got, err := io.ReadAll(s)
			if string(got) != "pong" || posts.Load() != 1 || (tc.want == "" && err != nil) || (tc.want != "" && (err == nil || err.Error() != tc.want)) {
				t.Fatal("incorrect streamed text, terminal result, or request count")
			}
			finish, ok := s.(interface{ FinishedText() bool })
			if !ok || finish.FinishedText() != (tc.want == "") {
				t.Fatal("incorrect completed-text classification")
			}
		})
	}
}

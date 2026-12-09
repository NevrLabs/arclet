package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/NevrLabs/arclet/internal/openai"
)

func reasoningCatalogFixture(provider, wire, reasoning string) string {
	key := ""
	if reasoning != "" {
		key = `,"reasoning":` + reasoning
	}
	return fmt.Sprintf(`{"default":{"provider":%q,"model":"fixture"},"providers":[{"id":%q,"wire":%q,"base_url":"http://127.0.0.1:9","models":[{"id":"fixture","label":"Fixture","context_tokens":8192%s}]}]}`,
		provider, provider, wire, key)
}

func decodeReasoningCatalog(t *testing.T, raw string) ([]openai.NamedProvider, modelCatalog, bool) {
	t.Helper()
	providers, catalog, ok := decodeModelCatalog(json.RawMessage(raw))
	if !ok {
		return nil, modelCatalog{}, false
	}
	return providers, catalog, true
}

func reasoningRegistryAccepted(t *testing.T, raw string) bool {
	providers, catalog, ok := decodeModelCatalog(json.RawMessage(raw))
	if !ok {
		return false
	}
	_, err := openai.NewModelRegistry(t.Context(), nil, nil, false, catalog.Default.choice(), providers)
	return err == nil
}

func TestReasoningConfigCatalogAndRegistry(t *testing.T) {
	for _, provider := range []string{"native", "stellarc-gate"} {
		t.Run(provider, func(t *testing.T) {
			raw := reasoningCatalogFixture(provider, "openai-chat", `{"efforts":["low","high"],"max_completion_tokens":8192}`)
			providers, catalog, ok := decodeReasoningCatalog(t, raw)
			if !ok {
				t.Fatal("qualified catalog did not decode")
			}
			entry := catalog.Providers[0].Models[0]
			if entry.Reasoning == nil || !slices.Equal(entry.Reasoning.Efforts, []string{"low", "high"}) {
				t.Fatalf("public reasoning entry = %+v", entry.Reasoning)
			}
			registry, err := openai.NewModelRegistry(t.Context(), nil, nil, false, catalog.Default.choice(), providers)
			if err != nil {
				t.Fatal("qualified catalog did not register:", err)
			}
			target, err := registry.Lookup(catalog.Default.choice())
			if err != nil || target.Reasoning == nil || target.Reasoning.MaxCompletionTokens != 8192 ||
				!slices.Equal(target.Reasoning.Efforts, []string{"low", "high"}) {
				t.Fatalf("registered reasoning target = %+v, %v", target.Reasoning, err)
			}
		})
	}

	valid := `{"efforts":["low"],"max_completion_tokens":8192}`
	for _, tc := range []struct {
		name      string
		wire      string
		reasoning string
	}{
		{"null", "openai-chat", `null`},
		{"array", "openai-chat", `[]`},
		{"empty efforts", "openai-chat", `{"efforts":[],"max_completion_tokens":8192}`},
		{"duplicate effort", "openai-chat", `{"efforts":["low","low"],"max_completion_tokens":8192}`},
		{"uppercase effort", "openai-chat", `{"efforts":["HIGH"],"max_completion_tokens":8192}`},
		{"unrecognized effort", "openai-chat", `{"efforts":["ultra"],"max_completion_tokens":8192}`},
		{"default effort", "openai-chat", `{"efforts":["default"],"max_completion_tokens":8192}`},
		{"unknown field", "openai-chat", `{"efforts":["low"],"max_completion_tokens":8192,"extra":true}`},
		{"missing cap", "openai-chat", `{"efforts":["low"]}`},
		{"cap zero", "openai-chat", `{"efforts":["low"],"max_completion_tokens":0}`},
		{"cap too large", "openai-chat", `{"efforts":["low"],"max_completion_tokens":262145}`},
		{"cap fractional", "openai-chat", `{"efforts":["low"],"max_completion_tokens":1.5}`},
		{"cap string", "openai-chat", `{"efforts":["low"],"max_completion_tokens":"4096"}`},
		{"responses wire", "openai-responses", valid},
	} {
		t.Run("reject "+tc.name, func(t *testing.T) {
			if reasoningRegistryAccepted(t, reasoningCatalogFixture("native", tc.wire, tc.reasoning)) {
				t.Fatal("invalid reasoning catalog was accepted")
			}
		})
	}

	for _, tc := range []struct {
		name      string
		reasoning string
	}{
		{"cap one", `{"efforts":["low"],"max_completion_tokens":1}`},
		{"cap ceiling", `{"efforts":["low"],"max_completion_tokens":262144}`},
		{"all efforts", `{"efforts":["none","minimal","low","medium","high","xhigh","max"],"max_completion_tokens":8192}`},
	} {
		t.Run("accept "+tc.name, func(t *testing.T) {
			if !reasoningRegistryAccepted(t, reasoningCatalogFixture("native", "openai-chat", tc.reasoning)) {
				t.Fatal("boundary reasoning catalog was refused")
			}
		})
	}
}

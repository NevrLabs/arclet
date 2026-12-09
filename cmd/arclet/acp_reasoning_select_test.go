package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type acpReasoningConfigChoice struct {
	Value string
	Name  string
}

type acpReasoningConfigOption struct {
	ID           string
	Name         string
	Category     string
	Type         string
	CurrentValue string
	Options      []acpReasoningConfigChoice
}

func acpReasoningFakeClient(t *testing.T, qualified bool) *http.Client {
	t.Helper()
	base := (&acpFakeGateway{}).client(t)
	inner := base.Transport
	base.Transport = tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && r.URL.Path == "/model/input-capabilities" {
			header := http.Header{}
			header.Set(modelPickerHeader, "1")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     header,
				Body:       io.NopCloser(strings.NewReader(`{"image":false,"text_file":false}`)),
			}, nil
		}
		if strings.HasPrefix(r.URL.Path, "/models/session/") {
			if r.Method == http.MethodPut {
				return &http.Response{
					StatusCode: http.StatusUnprocessableEntity,
					Body:       io.NopCloser(strings.NewReader(`{"code":"reasoning_unsupported","message":"Reasoning effort is not supported by the selected model"}`)),
				}, nil
			}
			if r.Method != http.MethodGet {
				t.Errorf("unexpected model gateway method %s", r.Method)
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
			}
			model := "plain"
			reasoning := ""
			if qualified {
				model = "qualified"
				reasoning = `,"reasoning":{"efforts":["low","medium","high"]}`
			}
			view := `{"default":{"provider":"direct","model":"` + model + `"},` +
				`"providers":[{"id":"direct","models":[{"id":"` + model + `","label":"Fixture","context_tokens":8192` + reasoning + `}]}],` +
				`"effective":{"provider":"direct","model":"` + model + `"},"status":"inherited"}`
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(view))}, nil
		}
		return inner.RoundTrip(r)
	})
	return base
}

func acpReasoningConfigOptions(t *testing.T, frame []byte) []acpReasoningConfigOption {
	t.Helper()
	var reply struct {
		Error  json.RawMessage
		Result struct {
			ConfigOptions []acpReasoningConfigOption
		}
	}
	if err := json.Unmarshal(frame, &reply); err != nil {
		t.Fatalf("invalid config reply: %v: %s", err, frame)
	}
	if reply.Error != nil {
		t.Fatalf("session config reply was an error: %s", frame)
	}
	return reply.Result.ConfigOptions
}

func acpReasoningOption(options []acpReasoningConfigOption, id string) *acpReasoningConfigOption {
	for i := range options {
		if options[i].ID == id {
			return &options[i]
		}
	}
	return nil
}

func startACPReasoningFixture(t *testing.T, qualified bool) (*acpPeer, string, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	p := connectACPPeer(t, ctx, acpReasoningFakeClient(t, qualified))
	p.write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]string{"cwd": "/"}})
	frame := p.until(2)[0]
	var opened struct {
		Result struct {
			SessionID string
		}
	}
	if err := json.Unmarshal(frame, &opened); err != nil || !validID(opened.Result.SessionID) {
		t.Fatalf("session/new failed: %v: %s", err, frame)
	}
	return p, opened.Result.SessionID, frame
}

func TestACPReasoningThoughtLevelSelect(t *testing.T) {
	t.Run("controls model select present and unqualified omits reasoning", func(t *testing.T) {
		_, _, frame := startACPReasoningFixture(t, false)
		options := acpReasoningConfigOptions(t, frame)
		if acpReasoningOption(options, modelConfigID) == nil {
			t.Fatalf("control failed: missing model select: %s", frame)
		}
		if acpReasoningOption(options, "arclet_reasoning") != nil {
			t.Fatalf("control failed: unqualified model advertised reasoning: %s", frame)
		}
	})

	t.Run("qualified model select", func(t *testing.T) {
		_, _, frame := startACPReasoningFixture(t, true)
		options := acpReasoningConfigOptions(t, frame)
		option := acpReasoningOption(options, "arclet_reasoning")
		if option == nil {
			t.Fatalf("ACP reasoning: missing thought_level select for qualified model: %s", frame)
		}
		choices := []acpReasoningConfigChoice{
			{Value: "default", Name: "Default"},
			{Value: "low", Name: "low"},
			{Value: "medium", Name: "medium"},
			{Value: "high", Name: "high"},
		}
		if option.Name != "Reasoning" || option.Type != "select" || option.Category != "thought_level" ||
			option.CurrentValue != "default" || len(option.Options) != len(choices) {
			t.Fatalf("wrong reasoning select: %+v in %s", option, frame)
		}
		for i := range choices {
			if option.Options[i] != choices[i] {
				t.Fatalf("reasoning choice %d = %+v, want %+v", i, option.Options[i], choices[i])
			}
		}
	})

	t.Run("forced set on unqualified refused", func(t *testing.T) {
		p, session, _ := startACPReasoningFixture(t, false)
		params := map[string]string{
			"sessionId": session,
			"configId":  "arclet_reasoning",
			"value":     "high",
		}
		p.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "session/set_config_option",
			"params":  params,
		})
		frame := p.until(3)[0]
		var reply struct {
			Error *struct {
				Code    int
				Message string
				Data    map[string]string
			}
		}
		if err := json.Unmarshal(frame, &reply); err != nil {
			t.Fatalf("invalid forced-set reply: %v: %s", err, frame)
		}
		if reply.Error == nil || reply.Error.Code != -32602 ||
			reply.Error.Message != "Reasoning effort is not supported by the selected model" ||
			reply.Error.Data["code"] != "reasoning_unsupported" {
			t.Fatalf("forced reasoning set on an unqualified model was not refused explicitly: %s", frame)
		}
	})
}

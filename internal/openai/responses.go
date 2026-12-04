package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/engine"
)

// responsesClient opens stateless, text-only Responses requests. Tool and
// structured-input support need separate round-trip tests before being enabled.
type responsesClient struct {
	client  Client
	resolve func(context.Context) (string, error)
}

func (o responsesClient) Open(ctx context.Context, input json.RawMessage) (io.ReadCloser, error) {
	var in struct {
		Messages []message `json:"messages"`
		Tools    []tool    `json:"tools"`
	}
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	badInput := errors.New("openai: invalid Responses text input")
	if !utf8.Valid(input) || !json.Valid(input) || decoder.Decode(&in) != nil || len(in.Messages) == 0 {
		return nil, badInput
	}
	unsupported := errors.New("openai: Responses route supports text only")
	if len(in.Tools) != 0 {
		return nil, unsupported
	}
	for i := range in.Messages {
		m := &in.Messages[i]
		if !validMessage(*m) {
			return nil, badInput
		}
		var text *string
		if m.Role == "tool" || len(m.ToolCalls) != 0 || json.Unmarshal(m.Content, &text) != nil || text == nil {
			return nil, unsupported
		}
		if strings.ContainsRune(*text, 0) {
			return nil, badInput
		}
		if m.Role == "system" {
			m.Role = "developer"
		}
		m.Content, _ = json.Marshal(*text)
	}
	if err := engine.RecheckModelContext(ctx, in.Messages, in.Tools); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(struct {
		Model  string    `json:"model"`
		Store  bool      `json:"store"`
		Stream bool      `json:"stream"`
		Input  []message `json:"input"`
	}{Model: o.client.Model, Store: false, Stream: true, Input: in.Messages})
	if err != nil {
		return nil, badInput
	}
	endpoint, err := ParseEndpoint(o.client.Endpoint)
	if err != nil {
		return nil, err
	}
	if o.resolve != nil {
		key, err := o.resolve(ctx)
		if err != nil {
			return nil, err
		}
		o.client.APIKey = key
	}
	s, err := o.client.openSSE(ctx, endpoint, payload)
	if err != nil {
		return nil, err
	}
	var text strings.Builder
	s.decode = func(data []byte) (string, error) {
		part, err := decodeResponseText(data, &text)
		if err == io.EOF {
			s.finishReason = "stop"
		}
		return part, err
	}
	return s, nil
}

func decodeResponseText(data []byte, text *strings.Builder) (string, error) {
	var event struct {
		Type     string `json:"type"`
		Delta    string `json:"delta"`
		Response *struct {
			Status string `json:"status"`
			Output []struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				Status  string `json:"status"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
		} `json:"response"`
	}
	invalid := errors.New("openai: invalid Responses stream event")
	if !utf8.Valid(data) || json.Unmarshal(data, &event) != nil {
		return "", invalid
	}
	switch event.Type {
	case "response.output_text.delta":
		if strings.ContainsRune(event.Delta, 0) {
			return "", invalid
		}
		if len(event.Delta) > maxCompletionBytes-text.Len() {
			return "", errors.New("openai: completion too large")
		}
		text.WriteString(event.Delta)
		return event.Delta, nil
	case "response.completed":
		if event.Response == nil || event.Response.Status != "completed" || text.Len() == 0 {
			return "", invalid
		}
		remaining := text.String()
		for _, item := range event.Response.Output {
			if item.Type == "reasoning" {
				continue
			}
			if item.Type != "message" || item.Role != "assistant" || item.Status != "completed" {
				return "", errors.New("openai: unsupported Responses output")
			}
			for _, part := range item.Content {
				if part.Type == "refusal" {
					return "", errors.New("openai: response refused")
				}
				var match bool
				if remaining, match = strings.CutPrefix(remaining, part.Text); part.Type != "output_text" || !match {
					return "", invalid
				}
			}
		}
		if remaining != "" {
			return "", invalid
		}
		return "", io.EOF
	case "response.incomplete":
		return "", errors.New("openai: response incomplete")
	case "response.refusal.delta", "response.refusal.done":
		return "", errors.New("openai: response refused")
	case "error", "response.failed":
		return "", errors.New("openai: provider error")
	case "response.created", "response.in_progress", "response.output_item.added", "response.output_item.done",
		"response.content_part.added", "response.content_part.done", "response.output_text.done",
		"response.output_text.annotation.added", "response.reasoning_summary_part.added",
		"response.reasoning_summary_part.done", "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done":
		return "", nil
	default:
		return "", errors.New("openai: unsupported Responses stream event")
	}
}

// Package openai adapts OpenAI-compatible chat completions to a text stream.
package openai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
)

// Client uses a full chat-completions URL and an optional caller-supplied bearer key.
type Client struct {
	Endpoint     string
	APIKey       string
	Model        string
	InputProfile *engine.InputProfile
}

var httpClient = func() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil // do not consult environment proxy settings or credentials
	return &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}()

type message struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  []ToolCall      `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
}

// ToolCall is one function call requested by the model, in wire form.
type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type tool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
	} `json:"function"`
}

const (
	maxToolCalls  = 4        // per model step
	maxArgBytes   = 16 << 10 // per call
	maxIDBytes    = 256
	maxNameBytes  = 64
	maxToolsInput = 32
)

func validCall(c ToolCall) bool {
	return c.Type == "function" && c.ID != "" && len(c.ID) <= maxIDBytes && !strings.ContainsRune(c.ID, 0) &&
		c.Function.Name != "" && len(c.Function.Name) <= maxNameBytes && !strings.ContainsRune(c.Function.Name, 0) &&
		validArguments(c.Function.Arguments)
}

// Arguments later become raw jsonb. JSON syntax alone permits escapes that
// PostgreSQL rejects: NUL and unpaired UTF-16 surrogates.
func validArguments(args string) bool {
	if len(args) > maxArgBytes || !utf8.ValidString(args) || !json.Valid([]byte(args)) {
		return false
	}
	for {
		i := strings.IndexByte(args, '\\')
		if i < 0 {
			return true
		}
		if args[i+1] != 'u' {
			args = args[i+2:]
			continue
		}
		// json.Valid guarantees a complete escape with four hex digits.
		n, _ := strconv.ParseUint(args[i+2:i+6], 16, 16)
		args = args[i+6:]
		switch {
		case n == 0 || n >= 0xDC00 && n <= 0xDFFF:
			return false
		case n >= 0xD800 && n <= 0xDBFF:
			if !strings.HasPrefix(args, `\u`) {
				return false
			}
			low, _ := strconv.ParseUint(args[2:6], 16, 16)
			if low < 0xDC00 || low > 0xDFFF {
				return false
			}
			args = args[6:]
		}
	}
}

func validMessage(m message) bool {
	if m.Content == nil {
		return false
	}
	switch m.Role {
	case "system", "user":
		return m.ToolCalls == nil && m.ToolCallID == ""
	case "assistant":
		for _, c := range m.ToolCalls {
			if !validCall(c) {
				return false
			}
		}
		return len(m.ToolCalls) <= maxToolCalls && m.ToolCallID == ""
	case "tool":
		return m.ToolCalls == nil && m.ToolCallID != "" && len(m.ToolCallID) <= maxIDBytes
	}
	return false
}

func ParseEndpoint(raw string) (secrets.ProviderEndpoint, error) {
	e, err := secrets.ParseProviderEndpoint(raw)
	if err != nil || (e.Scheme() == "http" && e.RequiresCredential()) {
		return secrets.ProviderEndpoint{}, errors.New("openai: invalid endpoint (HTTPS or loopback HTTP required)")
	}
	return e, nil
}

func RequiresCredential(raw string) (bool, error) {
	e, err := ParseEndpoint(raw)
	return err == nil && e.RequiresCredential(), err
}

// Open starts one request. The returned reader emits text only; EOF means a
// complete [DONE] event was received. Close cancels even a blocked Read.
func (c Client) Open(ctx context.Context, input json.RawMessage) (io.ReadCloser, error) {
	u, err := ParseEndpoint(c.Endpoint)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(c.Model) == "" {
		return nil, errors.New("openai: model required")
	}
	var in struct {
		Messages []message `json:"messages"`
		Tools    []tool    `json:"tools"`
	}
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.DisallowUnknownFields()
	badInput := errors.New("openai: invalid text messages input")
	if !utf8.Valid(input) || !json.Valid(input) || dec.Decode(&in) != nil || len(in.Messages) == 0 || len(in.Tools) > maxToolsInput {
		return nil, badInput
	}
	checkedParts := false
	for i := range in.Messages {
		m := &in.Messages[i]
		if len(m.Content) > 0 && m.Content[0] == '[' {
			if !checkedParts {
				if err := engine.CheckModelParts(ctx, c.InputProfile, c.Endpoint, c.Model, input); err != nil {
					return nil, err
				}
				checkedParts = true
			}
			if m.Role != "user" {
				return nil, badInput
			}
		} else {
			// Keep the old string normalization (including JSON escaping).
			var text *string
			if json.Unmarshal(m.Content, &text) != nil || text == nil {
				return nil, badInput
			}
			m.Content, _ = json.Marshal(*text)
		}
		if !validMessage(*m) {
			return nil, badInput
		}
	}
	for _, t := range in.Tools {
		if t.Type != "function" || t.Function.Name == "" || len(t.Function.Name) > maxNameBytes {
			return nil, badInput
		}
	}
	// The request carries only normalized messages and validated declarations.
	payload, err := json.Marshal(struct {
		Model    string    `json:"model"`
		Stream   bool      `json:"stream"`
		Messages []message `json:"messages"`
		Tools    []tool    `json:"tools,omitempty"`
	}{c.Model, true, in.Messages, in.Tools})
	if err != nil {
		return nil, badInput
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.URL(), bytes.NewReader(payload))
	if err != nil {
		cancel()
		return nil, errors.New("openai: invalid request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	if err := engine.RecheckModelContext(ctx, in.Messages, in.Tools); err != nil {
		cancel()
		return nil, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		ctxErr := ctx.Err()
		cancel()
		if ctxErr != nil {
			return nil, ctxErr
		}
		return nil, errors.New("openai: request failed")
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || mediaType != "text/event-stream" || err != nil {
		cancel()
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("openai: HTTP %d", resp.StatusCode)
		}
		return nil, errors.New("openai: expected text/event-stream")
	}
	return &stream{ctx: ctx, cancel: cancel, body: resp.Body, reader: bufio.NewReader(resp.Body), firstLine: true, remaining: maxCompletionBytes}, nil
}

const (
	maxEventBytes      = 64 << 10
	maxCompletionBytes = 64 << 10
)

var errEventTooLarge = errors.New("openai: stream event too large")

type stream struct {
	ctx          context.Context
	cancel       context.CancelFunc
	body         io.ReadCloser
	reader       *bufio.Reader
	closeOnce    sync.Once
	firstLine    bool
	skipLF       bool
	pending      string
	remaining    int
	terminal     error
	calls        []ToolCall
	finishReason string
}

// FinishedText reports a normal text finish after Read returned EOF. A
// [DONE] frame alone, or a transport EOF without [DONE], is not a text finish.
func (s *stream) FinishedText() bool {
	return s.terminal == io.EOF && s.finishReason == "stop"
}

// ToolCalls returns the completed tool calls as a JSON array of wire
// objects, or nil. Valid only after Read returned io.EOF.
func (s *stream) ToolCalls() json.RawMessage {
	if s.terminal != io.EOF || len(s.calls) == 0 {
		return nil
	}
	b, _ := json.Marshal(s.calls)
	return b
}

func (s *stream) Close() error {
	s.closeOnce.Do(func() {
		s.cancel()
		s.body.Close()
	})
	return nil
}

func (s *stream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for s.terminal == nil {
		if err := s.ctx.Err(); err != nil {
			s.terminal = err
			break
		}
		if s.pending != "" {
			n := copy(p, s.pending)
			s.pending = s.pending[n:]
			return n, nil
		}
		s.pending, s.terminal = s.next()
		if len(s.pending) > s.remaining {
			s.pending = ""
			s.terminal = errors.New("openai: completion too large")
		}
		s.remaining -= len(s.pending)
	}
	s.Close()
	return 0, s.terminal
}

// next consumes complete SSE frames only, counting even ignored fields toward
// the per-frame limit. No background reader runs ahead of the caller.
func (s *stream) next() (string, error) {
	var data, line []byte
	var event string
	for size := 0; ; {
		b, err := s.reader.ReadByte()
		if err != nil {
			if ctxErr := s.ctx.Err(); ctxErr != nil {
				return "", ctxErr
			}
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return "", io.ErrUnexpectedEOF
			}
			return "", errors.New("openai: stream read failed")
		}
		if s.skipLF {
			s.skipLF = false
			if b == '\n' {
				continue
			}
		}
		size++
		if size > maxEventBytes {
			return "", errEventTooLarge
		}
		if b != '\r' && b != '\n' {
			line = append(line, b)
			continue
		}
		s.skipLF = b == '\r'
		if s.firstLine {
			s.firstLine = false
			line = bytes.TrimPrefix(line, []byte("\ufeff"))
		}
		if len(line) == 0 {
			if event == "error" {
				return "", errors.New("openai: provider error")
			}
			if len(data) != 0 {
				return s.decodeEvent(data[:len(data)-1])
			}
			size, event = 0, ""
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "data":
			data = append(data, value...)
			data = append(data, '\n')
		case "event":
			event = string(value)
		}
		line = line[:0]
	}
}

var errBadCall = errors.New("openai: invalid tool call")

// callDelta is one streamed fragment of a tool call; fragments with the same
// index are concatenated.
type callDelta struct {
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func (s *stream) decodeEvent(data []byte) (string, error) {
	if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
		return "", s.finishCalls()
	}
	var chunk struct {
		Error   json.RawMessage `json:"error"`
		Choices []*struct {
			Index        int    `json:"index"`
			FinishReason string `json:"finish_reason"`
			Delta        struct {
				Content      string          `json:"content"`
				ToolCalls    []callDelta     `json:"tool_calls"`
				FunctionCall json.RawMessage `json:"function_call"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if !utf8.Valid(data) || json.Unmarshal(data, &chunk) != nil {
		return "", errors.New("openai: invalid stream event")
	}
	if nonNull(chunk.Error) {
		return "", errors.New("openai: provider error")
	}
	if chunk.Choices == nil {
		return "", errors.New("openai: invalid stream event")
	}
	if len(chunk.Choices) == 0 { // optional usage frame
		return "", nil
	}
	if s.finishReason != "" {
		return "", errors.New("openai: choice after finish")
	}
	// ponytail: one completion; add explicit choice routing if requesting more.
	choice := chunk.Choices[0]
	if choice == nil {
		return "", errors.New("openai: invalid stream event")
	}
	if len(chunk.Choices) != 1 || choice.Index != 0 {
		return "", errors.New("openai: expected a single completion")
	}
	if nonNull(choice.Delta.FunctionCall) || choice.FinishReason == "function_call" {
		return "", errors.New("openai: legacy function calls are unsupported")
	}
	for _, d := range choice.Delta.ToolCalls {
		if d.Index == nil || *d.Index < 0 || *d.Index > len(s.calls) {
			return "", errBadCall
		}
		if *d.Index == maxToolCalls {
			return "", errors.New("openai: too many tool calls")
		}
		if *d.Index == len(s.calls) {
			s.calls = append(s.calls, ToolCall{})
		}
		c := &s.calls[*d.Index]
		if !merge(&c.ID, d.ID) || !merge(&c.Type, d.Type) || !merge(&c.Function.Name, d.Function.Name) {
			return "", errBadCall
		}
		if c.Function.Arguments += d.Function.Arguments; len(c.Function.Arguments) > maxArgBytes {
			return "", errors.New("openai: tool call arguments too large")
		}
	}
	switch choice.FinishReason {
	case "", "stop", "tool_calls":
		s.finishReason = choice.FinishReason
	default:
		return "", errors.New("openai: completion did not finish normally")
	}
	if strings.ContainsRune(choice.Delta.Content, 0) {
		return "", errors.New("openai: invalid stream event")
	}
	return choice.Delta.Content, nil
}

// merge sets an identity field once; a later fragment must repeat it exactly.
func merge(dst *string, v string) bool {
	if v == "" || *dst == v {
		return true
	}
	if *dst != "" {
		return false
	}
	*dst = v
	return true
}

// finishCalls validates the accumulated tool calls at [DONE].
func (s *stream) finishCalls() error {
	if (s.finishReason == "tool_calls") != (len(s.calls) > 0) {
		return errBadCall
	}
	seen := make(map[string]bool, len(s.calls))
	for i := range s.calls {
		c := &s.calls[i]
		if c.Type == "" {
			c.Type = "function"
		}
		if c.Function.Arguments == "" {
			c.Function.Arguments = "{}"
		}
		if seen[c.ID] || !validCall(*c) {
			return errBadCall
		}
		seen[c.ID] = true
	}
	return io.EOF
}

func nonNull(raw json.RawMessage) bool {
	return len(raw) != 0 && !bytes.Equal(raw, []byte("null"))
}

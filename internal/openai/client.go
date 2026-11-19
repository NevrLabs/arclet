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
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Client uses a full chat-completions URL and an optional caller-supplied bearer key.
type Client struct {
	Endpoint string
	APIKey   string
	Model    string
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
	Role    string  `json:"role"`
	Content *string `json:"content"`
}

func endpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && loopback(u.Hostname()))) {
		return nil, errors.New("openai: invalid endpoint (HTTPS or loopback HTTP required)")
	}
	return u, nil
}

func RequiresCredential(raw string) (bool, error) {
	u, err := endpoint(raw)
	return err == nil && !loopback(u.Hostname()), err
}

// Open starts one request. The returned reader emits text only; EOF means a
// complete [DONE] event was received. Close cancels even a blocked Read.
func (c Client) Open(ctx context.Context, input json.RawMessage) (io.ReadCloser, error) {
	u, err := endpoint(c.Endpoint)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(c.Model) == "" {
		return nil, errors.New("openai: model required")
	}
	var in struct {
		Messages []message `json:"messages"`
	}
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.DisallowUnknownFields()
	badInput := errors.New("openai: invalid text messages input")
	if !json.Valid(input) || dec.Decode(&in) != nil || len(in.Messages) == 0 {
		return nil, badInput
	}
	for _, m := range in.Messages {
		if m.Content == nil || (m.Role != "system" && m.Role != "user" && m.Role != "assistant") {
			return nil, badInput
		}
	}
	// The request contains only JSON strings, booleans and a slice of messages.
	payload, _ := json.Marshal(struct {
		Model    string    `json:"model"`
		Stream   bool      `json:"stream"`
		Messages []message `json:"messages"`
	}{c.Model, true, in.Messages})

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(payload))
	if err != nil {
		cancel()
		return nil, errors.New("openai: invalid request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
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

func loopback(host string) bool {
	ip, err := netip.ParseAddr(host)
	return strings.EqualFold(host, "localhost") || (err == nil && ip.Zone() == "" && ip.Unmap().IsLoopback())
}

const (
	maxEventBytes      = 64 << 10
	maxCompletionBytes = 64 << 10
)

var errEventTooLarge = errors.New("openai: stream event too large")

type stream struct {
	ctx       context.Context
	cancel    context.CancelFunc
	body      io.ReadCloser
	reader    *bufio.Reader
	closeOnce sync.Once
	firstLine bool
	skipLF    bool
	pending   string
	remaining int
	terminal  error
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
				return decodeEvent(data[:len(data)-1])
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

func decodeEvent(data []byte) (string, error) {
	if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
		return "", io.EOF
	}
	var chunk struct {
		Error   json.RawMessage `json:"error"`
		Choices []*struct {
			Index        int    `json:"index"`
			FinishReason string `json:"finish_reason"`
			Delta        struct {
				Content      string            `json:"content"`
				ToolCalls    []json.RawMessage `json:"tool_calls"`
				FunctionCall json.RawMessage   `json:"function_call"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &chunk) != nil {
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
	// ponytail: one completion; add explicit choice routing if requesting more.
	choice := chunk.Choices[0]
	if choice == nil {
		return "", errors.New("openai: invalid stream event")
	}
	if len(chunk.Choices) != 1 || choice.Index != 0 {
		return "", errors.New("openai: expected a single completion")
	}
	if len(choice.Delta.ToolCalls) > 0 || nonNull(choice.Delta.FunctionCall) ||
		choice.FinishReason == "tool_calls" || choice.FinishReason == "function_call" {
		return "", errors.New("openai: tool calls are unsupported")
	}
	if choice.FinishReason != "" && choice.FinishReason != "stop" {
		return "", errors.New("openai: completion did not finish normally")
	}
	if strings.ContainsRune(choice.Delta.Content, 0) {
		return "", errors.New("openai: invalid stream event")
	}
	return choice.Delta.Content, nil
}

func nonNull(raw json.RawMessage) bool {
	return len(raw) != 0 && !bytes.Equal(raw, []byte("null"))
}

package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	input = `{"messages":[{"role":"user","content":"private-prompt"}]}`
	key   = "fake-credential"
	text  = "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n"
	done  = "data: [DONE]\n\n"
)

func fixture(t *testing.T, handler http.HandlerFunc) Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return Client{Endpoint: srv.URL + "/custom/chat/completions?fixture=1", APIKey: key, Model: "fixture"}
}

func openStream(t *testing.T, c Client, ctx context.Context, input string) io.ReadCloser {
	t.Helper()
	s, err := c.Open(ctx, json.RawMessage(input))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestWire(t *testing.T) {
	const ordered = `[{"role":"system","content":"be brief"},{"role":"user","content":"first"},{"role":"assistant","content":"second"},{"role":"user","content":"third"}]`
	const messages = `{"messages":` + ordered + `}`
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.RequestURI() != "/custom/chat/completions?fixture=1" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.RequestURI())
		}
		if r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != "text/event-stream" {
			t.Error("unexpected request headers")
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if len(body) != 3 || string(body["model"]) != `"fixture"` || string(body["stream"]) != "true" || string(body["messages"]) != ordered {
			t.Errorf("unexpected request body: %s", body)
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		fmt.Fprint(w, "\ufeff: keepalive\r\n\r\n"+"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\r\n\r\n"+text+
			"event: message\rdata:{\"choices\":[\rdata: {\"delta\":{\"content\":\" world\"}}]}\r\r"+
			"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
			"data: {\"choices\":[],\"usage\":{}}\n\n"+done)
	})
	s := openStream(t, c, t.Context(), messages)
	var got strings.Builder
	buf := make([]byte, 2)
	for {
		n, err := s.Read(buf)
		got.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if got.String() != "hello world" {
		t.Fatalf("got %q", got.String())
	}
}

func TestStreamFailures(t *testing.T) {
	for _, tc := range []struct {
		name, tail, want string
		truncated        bool
	}{
		{"missing DONE", "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n", "unexpected EOF", true},
		{"undelimited DONE", "data: [DONE]\n", "unexpected EOF", true},
		{"provider error", "data: {\"error\":{\"message\":\"private-response\"}}\n\n" + done, "provider error", false},
		{"named error", "event: error\ndata: private-response\n\n" + done, "provider error", false},
		{"malformed", "data: private-response\n\n" + done, "invalid stream event", false},
		{"null choice", "data: {\"choices\":[null]}\n\n" + done, "invalid stream event", false},
		{"NUL text", "data: {\"choices\":[{\"delta\":{\"content\":\"\\u0000\"}}]}\n\n" + done, "invalid stream event", false},
		{"tool delta", "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"function\":{\"name\":\"private-response\"}}]}}]}\n\n" + done, "tool calls", false},
		{"legacy delta", "data: {\"choices\":[{\"delta\":{\"function_call\":{}}}]}\n\n" + done, "tool calls", false},
		{"tool finish", "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n" + done, "tool calls", false},
		{"token limit", "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"length\"}]}\n\n" + done, "did not finish", false},
		{"oversize line", "data: " + strings.Repeat("x", 128<<10) + "\n\n" + done, "event too large", false},
		{"oversize multiline", strings.Repeat("data: x\n", 16<<10) + "\n" + done, "event too large", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, text+tc.tail)
			})
			s := openStream(t, c, t.Context(), input)
			got, err := io.ReadAll(s)
			if string(got) != "hello" || err == nil || !strings.Contains(err.Error(), tc.want) || errors.Is(err, io.ErrUnexpectedEOF) != tc.truncated {
				t.Fatalf("got %q, %v", got, err)
			}
			if strings.Contains(err.Error(), "private-response") {
				t.Fatal("provider response leaked in error")
			}
		})
	}
}

func TestOpenFailures(t *testing.T) {
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			w.Header().Set("Location", "/followed")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case "/followed":
			t.Error("followed redirect")
		case "/bad-content-type":
			w.Header().Set("Content-Type", "application/json")
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
		fmt.Fprint(w, "private-response "+key)
	})
	base := strings.Split(c.Endpoint, "/custom/")[0]
	for _, tc := range []struct{ name, url, input, want string }{
		{"redirect", base + "/redirect", input, "HTTP 307"},
		{"status", base + "/private-url", input, "HTTP 401"},
		{"media type", base + "/bad-content-type", input, "text/event-stream"},
		{"external HTTP", "http://not-local.invalid/private-url", input, "endpoint"},
		{"userinfo", strings.Replace(base, "://", "://"+key+"@", 1), input, "endpoint"},
		{"invalid role", base, `{"messages":[{"role":"tool","content":"private-prompt"}]}`, "input"},
		{"invalid content", base, `{"messages":[{"role":"user","content":null}]}`, "input"},
		{"unexpected options", base, `{"messages":[{"role":"user","content":"private-prompt"}],"tools":[]}`, "input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := c
			client.Endpoint = tc.url
			s, err := client.Open(t.Context(), json.RawMessage(tc.input))
			if s != nil {
				s.Close()
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q error, got %v", tc.want, err)
			}
			for _, secret := range []string{key, "private-prompt", "private-response", "private-url"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatal("sensitive data leaked in error")
				}
			}
		})
	}
}

func TestCompletionTextBound(t *testing.T) {
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		chunk, _ := json.Marshal(strings.Repeat("a", 8<<10))
		for range 9 {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s}}]}\n\n", chunk)
		}
		fmt.Fprint(w, done)
	})
	got, err := io.ReadAll(openStream(t, c, t.Context(), input))
	if len(got) != 64<<10 || err == nil || !strings.Contains(err.Error(), "completion too large") {
		t.Fatalf("got %d bytes, %v", len(got), err)
	}
}

func TestStopStream(t *testing.T) {
	for _, method := range []string{"cancel", "close"} {
		t.Run(method, func(t *testing.T) {
			stopped := make(chan struct{})
			release := make(chan struct{})
			c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, text)
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					close(stopped)
				case <-release:
				}
			})
			defer close(release)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := openStream(t, c, ctx, input)
			buf := make([]byte, 5)
			if _, err := io.ReadFull(s, buf); err != nil || string(buf) != "hello" {
				t.Fatalf("expected text before stream completion, got %q, %v", buf, err)
			}
			result := make(chan error, 1)
			go func() {
				_, err := s.Read(buf)
				result <- err
			}()
			if method == "close" {
				go s.Close()
			} else {
				cancel()
			}
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("read: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("read did not stop")
			}
			select {
			case <-stopped:
			case <-time.After(3 * time.Second):
				t.Fatal("request did not stop")
			}
		})
	}
}

package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
)

func editorHTTPFixture(t *testing.T, model modelOpener) (*engine.Engine, *http.Client) {
	t.Helper()
	pool, err := engine.Connect(t.Context(), doctorTestDB(t, true), engine.DefaultLimits)
	stepMust(t, err)
	t.Cleanup(pool.Close)
	t.Setenv("ARCLET_HOME", doctorHome(t))
	stepMust(t, secrets.InitKey(os.Getenv("ARCLET_HOME")))
	t.Setenv("ARCLET_SKILL", "")
	e := &engine.Engine{Pool: pool, Runtime: "editor-fixture", Lim: engine.DefaultLimits, Model: model}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, e) }()
	t.Cleanup(func() { cancel(); stepMust(t, <-done) })
	path, err := socketPath(false)
	stepMust(t, err)
	stepWait(t, "fixture gateway socket", func() bool {
		c, err := net.Dial("unix", path)
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	})
	client, err := gatewayClient()
	stepMust(t, err)
	t.Cleanup(client.CloseIdleConnections)
	return e, client
}

func TestEditorAdmissionHTTP(t *testing.T) {
	e, client := editorHTTPFixture(t, func(context.Context, json.RawMessage) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("fixture answer")), nil
	})
	pool, ctx := e.Pool, t.Context()

	const a = "0123456789abcdef0123456789abcdef" // synthetic header value
	const b = "fedcba9876543210fedcba9876543210"
	for _, tc := range []struct {
		name, request, prompt string
		headers               []string
		status                int
		accepted              bool
	}{
		{"plain", "plain", "hello", nil, 202, false},
		{"plain_duplicate", "plain", "hello", []string{a}, 202, false},
		{"tokened_winner", "tokened", "hello", []string{a}, 202, true},
		{"same_token_duplicate", "tokened", "hello", []string{a}, 202, false},
		{"other_token_duplicate", "tokened", "hello", []string{b}, 202, false},
		{"conflict", "tokened", "different", []string{b}, 409, false},
		{"repeated_header", "repeat", "hello", []string{a, b}, 400, false},
		{"malformed_header", "malformed", "hello", []string{"not-hex"}, 400, false},
		{"memory_command", "memory", "/memory", []string{b}, 202, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := json.Marshal(turn{Request: tc.request, Prompt: tc.prompt})
			stepMust(t, err)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://arclet/session/s", strings.NewReader(string(payload)))
			stepMust(t, err)
			for _, value := range tc.headers {
				req.Header.Add("Arclet-Editor-Token", value)
			}
			res, err := client.Do(req)
			stepMust(t, err)
			defer res.Body.Close()
			if res.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", res.StatusCode, tc.status)
			}
			if tc.status != http.StatusAccepted {
				return
			}
			var ack struct {
				turn
				EditorAccepted *bool `json:"editorAccepted"`
			}
			stepMust(t, json.NewDecoder(res.Body).Decode(&ack))
			if ack.Request != tc.request || ack.State != "accepted" {
				t.Fatal("admission acknowledgment changed")
			}
			if tc.accepted && (ack.EditorAccepted == nil || !*ack.EditorAccepted) || !tc.accepted && ack.EditorAccepted != nil {
				t.Fatalf("editorAccepted presence or value is wrong; want marker=%t", tc.accepted)
			}
		})
	}
	var count int
	var input string
	stepMust(t, pool.QueryRow(ctx, `SELECT count(*) FROM arclet_core.submission WHERE session_id='s'`).Scan(&count))
	stepMust(t, pool.QueryRow(ctx, `SELECT t.input->>'prompt' FROM arclet_core.task t JOIN arclet_core.submission s ON s.task_id=t.id
		WHERE s.session_id='s' AND s.request_id='tokened'`).Scan(&input))
	if count != 3 || input != `hello` {
		t.Fatal("unexpected durable admissions or token changed the stored input")
	}
}

func TestEditorHolderHTTP(t *testing.T) {
	e, client := editorHTTPFixture(t, func(ctx context.Context, _ json.RawMessage) (io.ReadCloser, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	const token = "0123456789abcdef0123456789abcdef" // synthetic
	const other = "fedcba9876543210fedcba9876543210"
	call := func(t *testing.T, method, path, body string, status int, tokens ...string) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, "http://arclet"+path, strings.NewReader(body))
		stepMust(t, err)
		for _, value := range tokens {
			req.Header.Add(editorTokenHeader, value)
		}
		res, err := client.Do(req)
		stepMust(t, err)
		defer res.Body.Close()
		if res.StatusCode != status {
			t.Fatalf("status = %d, want %d", res.StatusCode, status)
		}
		b, err := io.ReadAll(res.Body)
		stepMust(t, err)
		return string(b)
	}
	ack := call(t, http.MethodPost, "/session/s", `{"request":"owned","prompt":"hello"}`, 202, token)
	if !strings.Contains(ack, `"editorAccepted":true`) {
		t.Fatal("original insert did not acknowledge staging")
	}
	call(t, http.MethodPost, "/session/s", `{"request":"plain","prompt":"hello"}`, 202)
	call(t, http.MethodPost, "/session/s", `{"request":"plain","prompt":"hello"}`, 202, token)
	// Wait for the first pick, not for the model (which needs confirmation).
	stepWait(t, "picked holder test root", func() bool {
		var running bool
		stepMust(t, e.Pool.QueryRow(t.Context(), `SELECT t.state='running' FROM arclet_core.submission s
			JOIN arclet_core.task t ON t.id=s.task_id WHERE s.session_id='s' AND s.request_id='owned'`).Scan(&running))
		return running
	})
	const path = "/session/s/owned/live?attempt=1&offset=0"
	plain := call(t, http.MethodGet, path, "", 200)
	if got := call(t, http.MethodGet, path, "", 200, token); got != plain {
		t.Fatal("GET with token changed the text snapshot")
	}
	for _, tc := range []struct {
		name, path, body string
		status           int
		tokens           []string
	}{
		{"missing", path, "", 404, nil},
		{"wrong", path, "", 404, []string{other}},
		{"plain_duplicate", "/session/s/plain/live", "", 404, []string{token}},
		{"foreign_session", "/session/foreign/owned/live", "", 404, []string{token}},
		{"repeated", path, "", 400, []string{token, other}},
		{"body", path, " ", 400, []string{token}},
		{"cursor", "/session/s/owned/live?offset=1", "", 400, []string{token}},
		{"holder", path, "", 200, []string{token}},
		{"holder_repeat", path, "", 200, []string{token}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := call(t, http.MethodPost, tc.path, tc.body, tc.status, tc.tokens...)
			if tc.status == 200 && (got != plain || strings.Contains(got, `"editorCall"`)) {
				t.Fatal("holder POST did not return the ordinary text snapshot")
			}
			if tc.status == 404 && got != "404 page not found\n" {
				t.Fatal("holder refusal was distinguishable")
			}
		})
	}
	stepMust(t, e.Cancel(t.Context(), "s", "owned"))
	t.Run("cancelled", func(t *testing.T) {
		call(t, http.MethodPost, path, "", 404, token)
	})
}

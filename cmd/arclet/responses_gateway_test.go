package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestResponsesGateway(t *testing.T) {
	t.Setenv("ARCLET_DSN", doctorTestDB(t, false))
	home := doctorHome(t)
	t.Setenv("ARCLET_HOME", home)
	t.Setenv("ARCLET_ALLOW_PLAINTEXT_SECRET", "1")
	t.Setenv("ARCLET_WORKSPACE", "")
	t.Setenv("ARCLET_WORKSPACE_WRITE", "0")
	t.Setenv("ARCLET_MEMORY_WRITE", "0")
	t.Setenv("ARCLET_SESSION_SEARCH", "0")
	t.Setenv("ARCLET_SKILL", "")
	for _, key := range []string{"ARCLET_ENDPOINT", "ARCLET_MODEL", "ARCLET_PROVIDER_SECRET", "ARCLET_MCP_STDIO"} {
		t.Setenv(key, "") // Save the prior value before clearing presence-sensitive settings.
		stepMust(t, os.Unsetenv(key))
	}

	const token = "fixture-responses-bearer"
	var posts, redirects atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirects.Add(1)
	}))
	t.Cleanup(sink.Close)
	complete := make(chan struct{})
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := posts.Add(1)
		if r.Method != "POST" || r.URL.RequestURI() != "/v1/responses" || r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("wrong route or credential")
		}
		var body struct {
			Model  string `json:"model"`
			Store  *bool  `json:"store"`
			Stream bool   `json:"stream"`
			Input  []struct {
				Role, Content string
			} `json:"input"`
		}
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		if d.Decode(&body) != nil || body.Model != "fixture" || body.Store == nil || *body.Store || !body.Stream || len(body.Input) == 0 || body.Input[len(body.Input)-1].Role != "user" || body.Input[len(body.Input)-1].Content != "ping" {
			t.Error("unexpected Responses payload")
		}
		if n > 1 {
			http.Redirect(w, r, sink.URL, http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"response.output_text.delta","delta":"pong"}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			return
		case <-complete:
		}
		fmt.Fprint(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"pong"}]}]}}`+"\n\n")
	}))
	t.Cleanup(peer.Close)

	catalog := filepath.Join(home, "models.json")
	stepMust(t, os.WriteFile(catalog, fmt.Appendf(nil, `{"default":{"provider":"direct","model":"fixture"},"providers":[{"id":"direct","wire":"openai-responses","base_url":%q,"secret_name":"fixture","models":[{"id":"fixture","label":"Fixture","context_tokens":8192}]}]}`, peer.URL+"/v1"), 0600))
	t.Setenv("ARCLET_MODELS", catalog)
	stepMust(t, databaseCommand(t.Context(), "init"))
	stepMust(t, secretsCommand(t.Context(), []string{"set", "fixture", "--origin", peer.URL}, strings.NewReader(token), io.Discard))

	start := func() func() {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		var serveErr error
		go func() {
			defer close(done)
			serveErr = databaseCommand(ctx, "serve")
		}()
		stop := func() { cancel(); <-done; stepMust(t, serveErr) }
		t.Cleanup(stop)
		path, err := socketPath(false)
		stepMust(t, err)
		stepWait(t, "gateway socket", func() bool {
			select {
			case <-done:
				t.Fatal("gateway stopped before listening:", serveErr)
			default:
			}
			conn, err := net.Dial("unix", path)
			if err != nil {
				return false
			}
			conn.Close()
			return true
		})
		return stop
	}
	stop := start()
	client, err := gatewayClient()
	stepMust(t, err)
	defer client.CloseIdleConnections()
	if posts.Load() != 0 {
		t.Fatal("startup made an inference request")
	}

	call := func(method, path, body string, status int, dst any) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, "http://arclet"+path, strings.NewReader(body))
		stepMust(t, err)
		res, err := client.Do(req)
		stepMust(t, err)
		defer res.Body.Close()
		if res.StatusCode != status {
			t.Fatalf("%s %s: HTTP %d, want %d", method, path, res.StatusCode, status)
		}
		stepMust(t, json.NewDecoder(res.Body).Decode(dst))
	}
	var ack, saved turn
	call(http.MethodPost, "/session/pilot", `{"request":"first","prompt":"ping"}`, http.StatusAccepted, &ack)
	if ack.Request != "first" || ack.State != "accepted" {
		t.Fatal("unexpected admission reply")
	}
	stepWait(t, "visible draft before provider completion", func() bool {
		var live liveTurn
		call(http.MethodGet, "/session/pilot/first/live", "", http.StatusOK, &live)
		if live.State == "faulted" || live.State == "done" {
			t.Fatalf("turn settled before draft: %s", live.State)
		}
		return live.State == "running" && live.Text == "pong"
	})
	close(complete)
	stepWait(t, "committed Responses history", func() bool {
		saved = turn{}
		call(http.MethodGet, "/session/pilot/first", "", http.StatusOK, &saved)
		if saved.State == "faulted" {
			t.Fatal("Responses turn faulted")
		}
		return saved.State == "done"
	})
	if saved.Request != "first" || saved.Prompt != "ping" || saved.Text != "pong" || posts.Load() != 1 {
		t.Fatal("wrong durable answer or inference count")
	}

	call(http.MethodPost, "/session/pilot", `{"request":"redirected","prompt":"ping"}`, http.StatusAccepted, &ack)
	stepWait(t, "redirect refusal", func() bool {
		saved = turn{}
		call(http.MethodGet, "/session/pilot/redirected", "", http.StatusOK, &saved)
		return saved.State == "done" || saved.State == "faulted"
	})
	if saved.State != "done" || saved.Error != "openai: HTTP 307" || saved.Text != "" || posts.Load() != 2 || redirects.Load() != 0 {
		t.Fatalf("redirect did not settle as HTTP 307 without an answer: state=%s posts=%d redirects=%d", saved.State, posts.Load(), redirects.Load())
	}

	var status sessionStatus
	call(http.MethodGet, "/session/pilot/status", "", http.StatusOK, &status)
	if status.Model != "direct:fixture" || status.Tools != 0 {
		t.Errorf("Responses session status: model=%q tools=%d, want direct:fixture and zero tools", status.Model, status.Tools)
	}

	stop()
	client.CloseIdleConnections()
	stepMust(t, os.Unsetenv("ARCLET_MODELS"))
	t.Setenv("ARCLET_ENDPOINT", peer.URL+"/v1/chat/completions")
	t.Setenv("ARCLET_MODEL", "fixture")
	start()
	call(http.MethodPost, "/session/legacy/workspace", fmt.Sprintf(`{"cwd":%q}`, home), http.StatusOK, new(workspaceStatus))
	status = sessionStatus{}
	call(http.MethodGet, "/session/legacy/status", "", http.StatusOK, &status)
	if status.Model != "" || status.Tools <= 0 {
		t.Errorf("legacy session status: model=%q tools=%d, want no named model and a positive tool count", status.Model, status.Tools)
	}
	if posts.Load() != 2 {
		t.Error("status checks sent a provider request")
	}
}

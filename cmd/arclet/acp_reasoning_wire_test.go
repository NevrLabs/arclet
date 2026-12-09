package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestACPReasoningWirePin(t *testing.T) {
	dsn := doctorTestDB(t, false)
	t.Setenv("ARCLET_DSN", dsn)
	home := doctorHome(t)
	t.Setenv("ARCLET_HOME", home)
	t.Setenv("ARCLET_WORKSPACE", "")
	t.Setenv("ARCLET_WORKSPACE_WRITE", "0")
	t.Setenv("ARCLET_MEMORY_WRITE", "0")
	t.Setenv("ARCLET_SESSION_SEARCH", "0")
	t.Setenv("ARCLET_SKILL", "")
	for _, key := range []string{"ARCLET_ENDPOINT", "ARCLET_MODEL", "ARCLET_PROVIDER_SECRET", "ARCLET_MCP_STDIO"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var bodies []map[string]json.RawMessage
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.RequestURI() != "/v1/chat/completions" {
			t.Errorf("unexpected provider request: %s %s", r.Method, r.URL.RequestURI())
			http.Error(w, "unexpected route", http.StatusNotFound)
			return
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("provider body decode: %v", err)
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"wired\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(provider.Close)

	catalogPath := filepath.Join(home, "models.json")
	writeReasoningGatewayCatalog(t, catalogPath, provider.URL+"/v1", []string{"low", "medium", "high"})
	t.Setenv("ARCLET_MODELS", catalogPath)
	if err := databaseCommand(t.Context(), "init"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var serveErr error
	go func() {
		defer close(done)
		serveErr = databaseCommand(ctx, "serve")
	}()
	stop := func() {
		cancel()
		<-done
		if serveErr != nil {
			t.Fatal(serveErr)
		}
	}
	t.Cleanup(stop)
	path, err := socketPath(false)
	if err != nil {
		t.Fatal(err)
	}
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
	client, err := gatewayClient()
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()

	p, session, _ := openReasoningGatewaySession(t, client)
	frame := setReasoningGatewayConfig(t, p, 3, session, "arclet_reasoning", "high")
	requireReasoningSelect(t, acpReasoningConfigOptions(t, frame), "high")
	p.prompt(4, session)
	frames := p.until(4)
	if !bytes.Contains(frames[0], []byte(`"stopReason":"end_turn"`)) {
		t.Fatalf("prompt did not finish: %s", frames[0])
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("provider requests = %d, want 1", len(bodies))
	}
	if _, ok := bodies[0]["reasoning_effort"]; !ok {
		t.Fatalf("ACP reasoning: provider request missing reasoning_effort for pinned qualified model")
	}
	if string(bodies[0]["reasoning_effort"]) != `"high"` {
		t.Fatalf("reasoning_effort = %s, want high", bodies[0]["reasoning_effort"])
	}
	if string(bodies[0]["max_completion_tokens"]) != `8192` {
		t.Fatalf("max_completion_tokens = %s, want 8192", bodies[0]["max_completion_tokens"])
	}
}

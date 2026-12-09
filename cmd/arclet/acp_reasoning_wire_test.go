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
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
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
	status := http.StatusOK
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
		currentStatus := status
		mu.Unlock()
		if currentStatus != http.StatusOK {
			http.Error(w, "reasoning rejected", currentStatus)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"wired\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(provider.Close)
	bodyAt := func(i int) map[string]json.RawMessage {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(bodies) <= i {
			t.Fatalf("provider requests = %d, want at least %d", len(bodies), i+1)
		}
		return bodies[i]
	}
	bodyCount := func() int {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		return len(bodies)
	}
	setProviderStatus := func(next int) {
		t.Helper()
		mu.Lock()
		status = next
		mu.Unlock()
	}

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
	db, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())

	p, session, _ := openReasoningGatewaySession(t, client)
	frame := setReasoningGatewayConfig(t, p, 3, session, "arclet_reasoning", "high")
	requireReasoningSelect(t, acpReasoningConfigOptions(t, frame), "high")
	p.prompt(4, session)
	frames := p.until(4)
	if !bytes.Contains(frames[0], []byte(`"stopReason":"end_turn"`)) {
		t.Fatalf("prompt did not finish: %s", frames[0])
	}
	if bodyCount() != 1 {
		t.Fatalf("provider requests = %d, want 1", bodyCount())
	}
	body := bodyAt(0)
	if _, ok := body["reasoning_effort"]; !ok {
		t.Fatalf("ACP reasoning: provider request missing reasoning_effort for pinned qualified model")
	}
	if string(body["reasoning_effort"]) != `"high"` {
		t.Fatalf("reasoning_effort = %s, want high", body["reasoning_effort"])
	}
	if string(body["max_completion_tokens"]) != `8192` {
		t.Fatalf("max_completion_tokens = %s, want 8192", body["max_completion_tokens"])
	}

	p, session, _ = openReasoningGatewaySession(t, client)
	p.prompt(3, session)
	frames = p.until(3)
	if !bytes.Contains(frames[0], []byte(`"stopReason":"end_turn"`)) {
		t.Fatalf("default prompt did not finish: %s", frames[0])
	}
	if bodyCount() != 2 {
		t.Fatalf("provider requests after default prompt = %d, want 2", bodyCount())
	}
	body = bodyAt(1)
	if string(body["max_completion_tokens"]) != `8192` {
		t.Fatalf("default max_completion_tokens = %s, want 8192", body["max_completion_tokens"])
	}
	if _, ok := body["reasoning_effort"]; ok {
		t.Fatalf("default effort leaked onto the wire: %s", body["reasoning_effort"])
	}

	p, session, _ = openReasoningGatewaySession(t, client)
	frame = setReasoningGatewayConfig(t, p, 3, session, modelConfigID, "direct:plain")
	if acpReasoningOption(acpReasoningConfigOptions(t, frame), "arclet_reasoning") != nil {
		t.Fatalf("unqualified model still shows reasoning: %s", frame)
	}
	p.prompt(4, session)
	frames = p.until(4)
	if !bytes.Contains(frames[0], []byte(`"stopReason":"end_turn"`)) {
		t.Fatalf("unqualified prompt did not finish: %s", frames[0])
	}
	if bodyCount() != 3 {
		t.Fatalf("provider requests after unqualified prompt = %d, want 3", bodyCount())
	}
	body = bodyAt(2)
	if _, ok := body["reasoning_effort"]; ok {
		t.Fatalf("unqualified v1 pin leaked reasoning_effort: %s", body["reasoning_effort"])
	}
	if _, ok := body["max_completion_tokens"]; ok {
		t.Fatalf("unqualified v1 pin leaked max_completion_tokens: %s", body["max_completion_tokens"])
	}

	p, session, _ = openReasoningGatewaySession(t, client)
	frame = setReasoningGatewayConfig(t, p, 3, session, "arclet_reasoning", "high")
	requireReasoningSelect(t, acpReasoningConfigOptions(t, frame), "high")
	_, err = db.Exec(t.Context(), `INSERT INTO arclet_core.session_model(session_id,provider_id,model_id) VALUES ($1,'direct','plain')
		ON CONFLICT (session_id) DO UPDATE SET provider_id='direct',model_id='plain'`, session)
	if err != nil {
		t.Fatal(err)
	}
	var beforeSubmissions, beforeTasks, beforeEntries int
	if err := db.QueryRow(t.Context(), `SELECT
		(SELECT count(*)::int FROM arclet_core.submission WHERE session_id=$1),
		(SELECT count(*)::int FROM arclet_core.task WHERE session_id=$1),
		(SELECT count(*)::int FROM arclet_core.entry WHERE session_id=$1)`, session).Scan(&beforeSubmissions, &beforeTasks, &beforeEntries); err != nil {
		t.Fatal(err)
	}
	beforeProvider := bodyCount()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://arclet/session/"+session,
		strings.NewReader(`{"request":"stale-admission","prompt":"prompt"}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var refusal map[string]string
	if err := json.NewDecoder(res.Body).Decode(&refusal); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnprocessableEntity || refusal["code"] != "reasoning_unsupported" ||
		refusal["message"] != "Reasoning effort is not supported by the selected model" {
		t.Fatalf("stale admission refusal = HTTP %d %v", res.StatusCode, refusal)
	}
	var afterSubmissions, afterTasks, afterEntries int
	if err := db.QueryRow(t.Context(), `SELECT
		(SELECT count(*)::int FROM arclet_core.submission WHERE session_id=$1),
		(SELECT count(*)::int FROM arclet_core.task WHERE session_id=$1),
		(SELECT count(*)::int FROM arclet_core.entry WHERE session_id=$1)`, session).Scan(&afterSubmissions, &afterTasks, &afterEntries); err != nil {
		t.Fatal(err)
	}
	if beforeSubmissions != afterSubmissions || beforeTasks != afterTasks || beforeEntries != afterEntries {
		t.Fatalf("refused admission changed rows: before %d/%d/%d after %d/%d/%d",
			beforeSubmissions, beforeTasks, beforeEntries, afterSubmissions, afterTasks, afterEntries)
	}
	var effort string
	if err := db.QueryRow(t.Context(), `SELECT effort FROM arclet_core.session_reasoning WHERE session_id=$1`, session).Scan(&effort); err != nil || effort != "high" {
		t.Fatalf("saved effort after refused admission = %q, %v", effort, err)
	}
	if bodyCount() != beforeProvider {
		t.Fatalf("refused admission reached the provider: before %d after %d", beforeProvider, bodyCount())
	}

	p, session, _ = openReasoningGatewaySession(t, client)
	frame = setReasoningGatewayConfig(t, p, 3, session, "arclet_reasoning", "high")
	requireReasoningSelect(t, acpReasoningConfigOptions(t, frame), "high")
	setProviderStatus(http.StatusBadRequest)
	p.prompt(4, session)
	frames = p.until(4)
	setProviderStatus(http.StatusOK)
	if !bytes.Contains(frames[0], []byte(`"error"`)) || !bytes.Contains(frames[0], []byte(`Turn failed`)) {
		t.Fatalf("provider 4xx prompt did not fail at ACP: %s", frames[0])
	}
	if bodyCount() != 4 {
		t.Fatalf("provider 4xx requests = %d, want exactly one retried-less request in this turn", bodyCount())
	}
	body = bodyAt(3)
	if string(body["reasoning_effort"]) != `"high"` || string(body["max_completion_tokens"]) != `8192` {
		t.Fatalf("provider 4xx request lost reasoning pin: %v", body)
	}
}

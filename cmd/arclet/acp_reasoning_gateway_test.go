package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
)

type reasoningGatewayProbe struct {
	base  http.RoundTripper
	calls atomic.Int32
}

func (p *reasoningGatewayProbe) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/models" || strings.HasPrefix(r.URL.Path, "/models/") {
		p.calls.Add(1)
	}
	return p.base.RoundTrip(r)
}

func writeReasoningGatewayCatalog(t *testing.T, path, baseURL string, efforts []string) {
	t.Helper()
	encoded, err := json.Marshal(efforts)
	stepMust(t, err)
	raw := fmt.Sprintf(`{"default":{"provider":"direct","model":"qualified"},"providers":[{"id":"direct","wire":"openai-chat","base_url":%q,"models":[`+
		`{"id":"qualified","label":"Qualified","context_tokens":8192,"reasoning":{"efforts":%s,"max_completion_tokens":8192}},`+
		`{"id":"plain","label":"Plain","context_tokens":8192}]}]}`, baseURL, encoded)
	stepMust(t, os.WriteFile(path, []byte(raw), 0600))
}

func openReasoningGatewaySession(t *testing.T, client *http.Client) (*acpPeer, string, []acpReasoningConfigOption) {
	t.Helper()
	p := connectACPPeer(t, t.Context(), client)
	p.write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]string{"cwd": "/"}})
	frame := p.until(2)[0]
	var opened struct {
		Result struct {
			SessionID string
		}
	}
	stepMust(t, json.Unmarshal(frame, &opened))
	if !validID(opened.Result.SessionID) {
		t.Fatalf("session/new failed: %s", frame)
	}
	return p, opened.Result.SessionID, acpReasoningConfigOptions(t, frame)
}

func loadReasoningGatewaySession(t *testing.T, client *http.Client, session string) (*acpPeer, []acpReasoningConfigOption) {
	t.Helper()
	p := connectACPPeer(t, t.Context(), client)
	p.load(2, session)
	return p, acpReasoningConfigOptions(t, p.until(2)[0])
}

func setReasoningGatewayConfig(t *testing.T, p *acpPeer, id int, session, option, value string) []byte {
	t.Helper()
	params := map[string]string{
		"sessionId": session,
		"configId":  option,
		"value":     value,
	}
	p.write(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "session/set_config_option",
		"params":  params,
	})
	return p.until(id)[0]
}

func reasoningSetError(t *testing.T, frame []byte) (int, string, string) {
	t.Helper()
	var reply struct {
		Error *struct {
			Code    int
			Message string
			Data    map[string]string
		}
	}
	stepMust(t, json.Unmarshal(frame, &reply))
	if reply.Error == nil {
		return 0, "", ""
	}
	return reply.Error.Code, reply.Error.Message, reply.Error.Data["code"]
}

func requireReasoningRefusal(t *testing.T, frame []byte) {
	t.Helper()
	code, message, data := reasoningSetError(t, frame)
	if code != -32602 || message != "Reasoning effort is not supported by the selected model" || data != "reasoning_unsupported" {
		t.Fatalf("wrong reasoning refusal: %s", frame)
	}
}

func requireReasoningSelect(t *testing.T, options []acpReasoningConfigOption, current string) *acpReasoningConfigOption {
	t.Helper()
	option := acpReasoningOption(options, "arclet_reasoning")
	if option == nil {
		t.Fatalf("missing reasoning select in %+v", options)
	}
	if option.CurrentValue != current {
		t.Fatalf("reasoning current = %q, want %q in %+v", option.CurrentValue, current, option)
	}
	return option
}

func requireModelAndSkillSelects(t *testing.T, options []acpReasoningConfigOption) {
	t.Helper()
	if acpReasoningOption(options, modelConfigID) == nil || acpReasoningOption(options, skillConfigID) == nil {
		t.Fatalf("model or skill select missing in %+v", options)
	}
}

func reasoningChoice(option *acpReasoningConfigOption, value string) (string, bool) {
	for _, choice := range option.Options {
		if choice.Value == value {
			return choice.Name, true
		}
	}
	return "", false
}

func TestACPReasoningGateway(t *testing.T) {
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
		stepMust(t, os.Unsetenv(key))
	}

	var providerCalls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		providerCalls.Add(1)
		http.Error(w, "unexpected provider call", http.StatusInternalServerError)
	}))
	t.Cleanup(provider.Close)
	catalogPath := filepath.Join(home, "models.json")
	writeReasoningGatewayCatalog(t, catalogPath, provider.URL, []string{"low", "medium", "high"})
	t.Setenv("ARCLET_MODELS", catalogPath)
	stepMust(t, databaseCommand(t.Context(), "init"))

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
	db, err := pgx.Connect(t.Context(), dsn)
	stepMust(t, err)
	defer db.Close(t.Context())
	rowEffort := func(session string) string {
		t.Helper()
		var effort string
		err := db.QueryRow(t.Context(), `SELECT effort FROM arclet_core.session_reasoning WHERE session_id=$1`, session).Scan(&effort)
		if err == pgx.ErrNoRows {
			return ""
		}
		stepMust(t, err)
		return effort
	}

	t.Run("real chain select set readback reset and refusals", func(t *testing.T) {
		p, session, options := openReasoningGatewaySession(t, client)
		requireModelAndSkillSelects(t, options)
		option := requireReasoningSelect(t, options, "default")
		for i, value := range []string{"default", "low", "medium", "high"} {
			if len(option.Options) <= i || option.Options[i].Value != value {
				t.Fatalf("reasoning choice %d missing %q in %+v", i, value, option.Options)
			}
		}
		if rowEffort(session) != "" {
			t.Fatalf("new session already had a reasoning row")
		}

		frame := setReasoningGatewayConfig(t, p, 3, session, "arclet_reasoning", "high")
		options = acpReasoningConfigOptions(t, frame)
		requireModelAndSkillSelects(t, options)
		requireReasoningSelect(t, options, "high")
		if got := rowEffort(session); got != "high" {
			t.Fatalf("reasoning row after high = %q", got)
		}

		_, loaded := loadReasoningGatewaySession(t, client, session)
		requireReasoningSelect(t, loaded, "high")

		frame = setReasoningGatewayConfig(t, p, 4, session, modelConfigID, "direct:plain")
		options = acpReasoningConfigOptions(t, frame)
		requireModelAndSkillSelects(t, options)
		if acpReasoningOption(options, "arclet_reasoning") != nil {
			t.Fatalf("unqualified model still shows reasoning: %s", frame)
		}
		if got := rowEffort(session); got != "" {
			t.Fatalf("selector change did not reset reasoning row: %q", got)
		}

		frame = setReasoningGatewayConfig(t, p, 5, session, modelConfigID, "direct:qualified")
		options = acpReasoningConfigOptions(t, frame)
		requireReasoningSelect(t, options, "default")

		frame = setReasoningGatewayConfig(t, p, 6, session, modelConfigID, "direct:plain")
		acpReasoningConfigOptions(t, frame)
		frame = setReasoningGatewayConfig(t, p, 7, session, "arclet_reasoning", "high")
		requireReasoningRefusal(t, frame)
		if got := rowEffort(session); got != "" {
			t.Fatalf("forced unqualified set wrote a row: %q", got)
		}
		frame = setReasoningGatewayConfig(t, p, 8, session, "arclet_reasoning", "default")
		options = acpReasoningConfigOptions(t, frame)
		if acpReasoningOption(options, "arclet_reasoning") != nil {
			t.Fatalf("hidden unqualified clear advertised reasoning: %s", frame)
		}
		if got := rowEffort(session); got != "" {
			t.Fatalf("idempotent clear wrote a row: %q", got)
		}

		frame = setReasoningGatewayConfig(t, p, 9, session, modelConfigID, "direct:qualified")
		acpReasoningConfigOptions(t, frame)
		frame = setReasoningGatewayConfig(t, p, 10, session, "arclet_reasoning", "ultra")
		requireReasoningRefusal(t, frame)
		if got := rowEffort(session); got != "" {
			t.Fatalf("unlisted effort wrote a row: %q", got)
		}
		frame = setReasoningGatewayConfig(t, p, 11, session, "arclet_reasoning", "high")
		requireReasoningSelect(t, acpReasoningConfigOptions(t, frame), "high")
		if got := rowEffort(session); got != "high" {
			t.Fatalf("stale-scenario precondition row = %q", got)
		}
	})

	t.Run("stale effort remains visible but cannot be set", func(t *testing.T) {
		var session string
		stepMust(t, db.QueryRow(t.Context(), `SELECT session_id FROM arclet_core.session_reasoning`).Scan(&session))
		stop()
		writeReasoningGatewayCatalog(t, catalogPath, provider.URL, []string{"low", "medium"})
		stop = start()
		client.CloseIdleConnections()
		client, err = gatewayClient()
		stepMust(t, err)

		p, options := loadReasoningGatewaySession(t, client, session)
		option := requireReasoningSelect(t, options, "high")
		if name, ok := reasoningChoice(option, "high"); !ok || name != "high (unavailable)" {
			t.Fatalf("stale high choice = %q, %t in %+v", name, ok, option.Options)
		}
		if name, ok := reasoningChoice(option, "default"); !ok || name != "Default" {
			t.Fatalf("default choice missing after stale narrowing: %+v", option.Options)
		}
		frame := setReasoningGatewayConfig(t, p, 3, session, "arclet_reasoning", "high")
		requireReasoningRefusal(t, frame)
		if got := rowEffort(session); got != "high" {
			t.Fatalf("refused stale set changed the row: %q", got)
		}
		frame = setReasoningGatewayConfig(t, p, 4, session, "arclet_reasoning", "default")
		requireReasoningSelect(t, acpReasoningConfigOptions(t, frame), "default")
		if got := rowEffort(session); got != "" {
			t.Fatalf("default did not clear the stale row: %q", got)
		}
	})

	t.Run("legacy route refuses at ingress without models calls", func(t *testing.T) {
		stop()
		t.Setenv("ARCLET_MODELS", "")
		stepMust(t, os.Unsetenv("ARCLET_MODELS"))
		t.Setenv("ARCLET_ENDPOINT", provider.URL+"/v1/chat/completions")
		t.Setenv("ARCLET_MODEL", "fixture")
		stop = start()
		client.CloseIdleConnections()
		client, err = gatewayClient()
		stepMust(t, err)
		probe := &reasoningGatewayProbe{base: client.Transport}
		client.Transport = probe

		p, session, options := openReasoningGatewaySession(t, client)
		if acpReasoningOption(options, "arclet_reasoning") != nil {
			t.Fatal("legacy route advertised a reasoning select")
		}
		frame := setReasoningGatewayConfig(t, p, 3, session, "arclet_reasoning", "high")
		requireReasoningRefusal(t, frame)
		frame = setReasoningGatewayConfig(t, p, 4, session, "arclet_reasoning", "default")
		options = acpReasoningConfigOptions(t, frame)
		if acpReasoningOption(options, "arclet_reasoning") != nil {
			t.Fatalf("legacy default reply advertised reasoning: %s", frame)
		}
		if calls := probe.calls.Load(); calls != 0 {
			t.Fatalf("legacy reasoning route made %d /models calls", calls)
		}
	})
	if providerCalls.Load() != 0 {
		t.Fatalf("reasoning configuration reached the provider %d times", providerCalls.Load())
	}
}

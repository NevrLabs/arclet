package main

import (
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
	"time"

	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/NevrLabs/arclet/internal/tools"
)

func registryHTTPConfig(t *testing.T, endpoint, secret string) string {
	t.Helper()
	cfg := map[string]any{"url": endpoint, "revision": "v1", "tools": map[string]string{"probe": "safe"}}
	if secret != "" {
		cfg["secret"] = secret
	}
	raw, err := json.Marshal(cfg)
	stepMust(t, err)
	return string(raw)
}

type registryHTTPFixture struct {
	t                      *testing.T
	bearer, mode, protocol string
	sse                    bool
	inits, lists, calls    atomic.Int32
}

func (f *registryHTTPFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	t := f.t
	if r.Method != http.MethodPost || r.URL.Path != "/mcp" || r.Header.Get("Content-Type") != "application/json" ||
		r.Header.Get("Accept") != "application/json, text/event-stream" || r.Header.Get("Authorization") != f.bearer {
		t.Error("incorrect MCP request endpoint, negotiation or authorization")
	}
	var req struct {
		JSONRPC string
		ID      int
		Method  string
		Params  json.RawMessage
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.JSONRPC != "2.0" || (req.ID == 0) != (req.Method == "notifications/initialized") {
		t.Error("incorrect MCP request envelope")
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var result any
	var notify bool
	if req.Method == "initialize" {
		n := f.inits.Add(1)
		var init struct{ ProtocolVersion string }
		if r.Header.Get("Mcp-Session-Id") != "" || r.Header.Get("MCP-Protocol-Version") != "" ||
			json.Unmarshal(req.Params, &init) != nil || init.ProtocolVersion != "2025-11-25" {
			t.Error("initialize used the wrong protocol or stale session headers")
		}
		w.Header().Set("Mcp-Session-Id", fmt.Sprintf("s%d", n))
		result = map[string]any{"protocolVersion": f.protocol, "serverInfo": map[string]string{"name": "fixture", "version": "1"},
			"capabilities": map[string]any{"tools": map[string]bool{"listChanged": f.mode == "notify"}}}
	} else {
		n := f.inits.Load()
		if r.Header.Get("Mcp-Session-Id") != fmt.Sprintf("s%d", n) || r.Header.Get("MCP-Protocol-Version") != f.protocol {
			t.Error("request didn't echo current MCP session and negotiated protocol")
		}
		switch req.Method {
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
			return
		case "tools/list":
			count := f.lists.Add(1)
			description := "old"
			if n > 1 || f.mode == "notify" && count > 1 {
				description = "new"
			}
			result = map[string]any{"tools": []any{map[string]any{"name": "probe", "description": description,
				"inputSchema": json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)}}}
		case "tools/call":
			var args struct {
				Name      string
				Arguments map[string]any
			}
			if json.Unmarshal(req.Params, &args) != nil || args.Name != "probe" || args.Arguments == nil || len(args.Arguments) != 0 {
				t.Error("incorrect tools/call arguments")
			}
			f.calls.Add(1)
			switch f.mode {
			case "drop":
				c, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error("could not drop fixture connection")
					return
				}
				c.Close()
				return
			case "unconfirmed":
				w.WriteHeader(http.StatusBadGateway)
				return
			case "timeout":
				<-r.Context().Done()
				return
			case "expired":
				if n == 1 {
					w.WriteHeader(http.StatusNotFound)
					return
				}
			case "notify":
				notify = f.calls.Load() == 1
			}
			result = json.RawMessage(`{"content":[{"type":"text","text":"ran"}]}`)
		default:
			t.Errorf("unexpected method %q", req.Method)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}
	frame, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	if err != nil {
		t.Error("could not encode fixture reply")
		return
	}
	if f.sse {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": heartbeat\r\n\r\nevent: message\r\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\r\n\r\n")
		if notify {
			fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\n")
		}
		fmt.Fprintf(w, "data: {\ndata: %s\n\n", frame[1:])
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(frame)
}

func TestToolSourceHTTPCalls(t *testing.T) {
	for _, tc := range []struct{ mode, protocol, settlement string }{
		{"json", "2025-11-25", `["ran"]`},
		{"sse", "2026-07-28", `["ran"]`},
		{"drop", "2025-11-25", `"interrupted": true`},
		{"refused", "2025-11-25", `"mcp_unavailable"`},
		{"unconfirmed", "2025-11-25", `"interrupted": true`},
		{"timeout", "2025-11-25", `"interrupted": true`},
		{"expired", "2025-11-25", `"interrupted": true`},
		{"notify", "2025-11-25", `["ran"]`},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			dsn := registryDB(t)
			f := &registryHTTPFixture{t: t, mode: tc.mode, protocol: tc.protocol, sse: tc.mode == "sse" || tc.mode == "notify"}
			s := httptest.NewServer(f)
			t.Cleanup(s.Close)
			var name string
			if tc.mode == "json" {
				name = "fixture-token"
				f.bearer = "Bearer synthetic-token"
				t.Setenv("ARCLET_ALLOW_PLAINTEXT_SECRET", "1")
				stepMust(t, secrets.InitKey(os.Getenv("ARCLET_HOME")))
				stepMust(t, secretsCommand(t.Context(), []string{"set", name, "--origin", s.URL}, strings.NewReader("synthetic-token"), io.Discard))
			}
			config := registryHTTPConfig(t, s.URL+"/mcp", name)
			requireRegistryCLI(t, "saved; applies at next start\n", config, "add", "fixture")
			requireRegistryCLI(t, "fixture\thttp\n", "", "list")
			client, steps := registryGateway(t, dsn)
			registrySubmit(t, client, "http-call")
			first := registryStep(t, steps, "old")
			if tc.mode == "refused" {
				s.Close()
				conn, err := net.Dial("tcp", s.Listener.Addr().String())
				if err == nil {
					conn.Close()
					t.Fatal("fixture endpoint still accepts connections")
				}
			}
			first.reply <- registryCall{strings.NewReader("")}
			if tc.mode == "expired" || tc.mode == "notify" {
				stepWait(t, "HTTP source re-listed its catalog", func() bool { return f.lists.Load() == 2 })
				// Serialize behind the notification/session refresh before the next separate turn.
				requireRegistryCLI(t, "fixture: ok (1 tools)\n", "", "refresh")
				select {
				case step := <-steps:
					registryFinish(t, client, step, "http-call", tc.settlement)
				case <-time.After(8 * time.Second):
					t.Fatal("call did not settle")
				}
				wantInits := int32(1)
				if tc.mode == "expired" {
					wantInits++
				}
				if f.inits.Load() != wantInits || f.calls.Load() != 1 {
					t.Fatalf("before fresh offer: %d inits, %d calls", f.inits.Load(), f.calls.Load())
				}
				registrySubmit(t, client, "fresh")
				registryStep(t, steps, "new").reply <- registryCall{strings.NewReader("")}
				registryFinish(t, client, registryStep(t, steps, "new"), "fresh", `["ran"]`)
				if f.calls.Load() != 2 || f.lists.Load() != 2 {
					t.Fatalf("after fresh offer: %d lists, %d calls", f.lists.Load(), f.calls.Load())
				}
				return
			}
			registryFinish(t, client, registryStep(t, steps, "old"), "http-call", tc.settlement)
			wantCalls := int32(1)
			if tc.mode == "refused" {
				wantCalls = 0
			}
			if f.calls.Load() != wantCalls || f.inits.Load() != 1 || f.lists.Load() != 1 {
				t.Fatalf("unexpected traffic: %d initializes, %d lists, %d calls", f.inits.Load(), f.lists.Load(), f.calls.Load())
			}
		})
	}
}

func TestToolSourceHTTPRefusals(t *testing.T) {
	t.Run("invalid-config", func(t *testing.T) {
		for _, endpoint := range []string{"http://example.test/mcp", "https://u:p@example.test/mcp", "https://example.test/mcp#", "https://example.test/mcp?key=x"} {
			err := tools.ValidateMCPConfig("fixture", []byte(registryHTTPConfig(t, endpoint, "")))
			if err == nil || err.Error() != "invalid MCP tool source config" {
				t.Fatal("unsafe endpoint wasn't refused generically")
			}
		}
		if err := tools.ValidateMCPConfig("fixture", []byte(registryHTTPConfig(t, "https://example.test/mcp", ""))); err != nil {
			t.Fatalf("valid HTTPS endpoint was not accepted: %v", err)
		}
	})
	// 303 is followed as a bodyless GET even without GetBody, so only CheckRedirect stops it.
	for _, mode := range []string{"other-origin", "redirect", "see-other"} {
		t.Run(mode, func(t *testing.T) {
			dsn := registryDB(t)
			t.Setenv("ARCLET_ALLOW_PLAINTEXT_SECRET", "1")
			stepMust(t, secrets.InitKey(os.Getenv("ARCLET_HOME")))
			var target, requests atomic.Int32
			destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				target.Add(1)
				w.WriteHeader(http.StatusBadRequest)
			}))
			defer destination.Close()
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Header.Get("Authorization") != "Bearer synthetic-token" {
					t.Error("bound request had no expected bearer")
				}
				status := http.StatusTemporaryRedirect
				if mode == "see-other" {
					status = http.StatusSeeOther
				}
				http.Redirect(w, r, destination.URL+"/mcp", status)
			}))
			defer origin.Close()
			bind, wantRequests, want := origin.URL, int32(1), "fixture: mcp initialize refused\n"
			if mode == "other-origin" {
				bind, wantRequests, want = destination.URL, 0, "fixture: mcp secret unavailable\n"
			}
			stepMust(t, secretsCommand(t.Context(), []string{"set", "fixture-token", "--origin", bind}, strings.NewReader("synthetic-token"), io.Discard))
			registryGateway(t, dsn)
			requireRegistryCLI(t, want, registryHTTPConfig(t, origin.URL+"/mcp", "fixture-token"), "add", "fixture")
			if requests.Load() != wantRequests || target.Load() != 0 {
				t.Fatalf("unexpected HTTP traffic: %d at source, %d at redirect target", requests.Load(), target.Load())
			}
		})
	}
}

func TestToolSourceStdioListChanged(t *testing.T) {
	for _, next := range []string{"old", "new"} {
		t.Run(next, func(t *testing.T) {
			dsn := registryDB(t)
			dir := t.TempDir()
			trace := filepath.Join(dir, "trace")
			client, steps := registryGateway(t, dsn)
			const ok = "fixture: ok (1 tools)\n"
			requireRegistryCLI(t, ok, registryConfig(t, dir, trace, "old", "notify"), "add", "fixture")
			registrySubmit(t, client, "pending")
			first := registryStep(t, steps, "old")
			stepMust(t, os.WriteFile(trace+".new", []byte(next), 0600))
			stepMust(t, os.Rename(trace+".new", trace+".notify"))
			stepWait(t, "stdio source re-listed after notification", func() bool {
				data, _ := os.ReadFile(trace)
				return strings.Count(string(data), "list ") == 2
			})
			requireRegistryCLI(t, ok, "", "refresh")
			first.reply <- registryCall{strings.NewReader("")}
			want, wantTrace := "tool not offered", "start old\nlist old\nlist "+next+"\n"
			if next == "old" {
				want, wantTrace = `["ran"]`, wantTrace+"call old\n"
			}
			registryFinish(t, client, registryStep(t, steps, next), "pending", want)
			data, err := os.ReadFile(trace)
			stepMust(t, err)
			if string(data) != wantTrace {
				t.Fatalf("peer restarted or stale offer executed: %q", data)
			}
		})
	}
}

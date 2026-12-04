package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/NevrLabs/arclet/internal/tools"
)

const registryAlias = "mcp__fixture__probe"

func init() {
	if len(os.Args) != 5 || os.Args[1] != "arclet-registry-fixture" {
		return
	}
	description, trace, mode := os.Args[2], os.Args[3], os.Args[4]
	if mode == "fail" {
		os.Exit(1)
	}
	f, err := os.OpenFile(trace, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		os.Exit(2)
	}
	fmt.Fprintln(f, "start "+description)
	scanner := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	var wire sync.Mutex
	send := func(frame map[string]any) {
		wire.Lock()
		defer wire.Unlock()
		if out.Encode(frame) != nil {
			os.Exit(2)
		}
	}
	if mode == "notify" {
		go func() {
			for range time.Tick(10 * time.Millisecond) {
				if _, err := os.Stat(trace + ".notify"); err == nil {
					send(map[string]any{"jsonrpc": "2.0", "method": "notifications/tools/list_changed"})
					return
				}
			}
		}()
	}
	for scanner.Scan() {
		var req struct {
			ID     int
			Method string
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			os.Exit(2)
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-06-18", "serverInfo": map[string]string{"name": "fixture", "version": "1"}, "capabilities": map[string]any{"tools": map[string]bool{"listChanged": mode == "notify"}}}
		case "notifications/initialized":
			continue
		case "tools/list":
			if mode == "notify" {
				if changed, err := os.ReadFile(trace + ".notify"); err == nil {
					description = string(changed)
				}
				fmt.Fprintln(f, "list "+description)
			}
			decl := map[string]any{"name": "probe", "description": description,
				"inputSchema": json.RawMessage(`{"type":"object","properties":{"label":{"type":"string"}},"additionalProperties":false}`)}
			if mode == "mutates" {
				decl["annotations"] = map[string]bool{"readOnlyHint": false}
			}
			if mode == "redaction-key" {
				decl["inputSchema"] = json.RawMessage(`{"type":"object","properties":{"sample/foo":{"type":"string"}},"additionalProperties":false}`)
			}
			result = map[string]any{"tools": []any{decl}}
		case "tools/call":
			fmt.Fprintln(f, "call "+description)
			if mode == "block" {
				continue // Keep reading until Arclet closes stdin; never answer this call.
			}
			result = json.RawMessage(`{"content":[{"type":"text","text":"ran"}]}`)
		default:
			os.Exit(2)
		}
		send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}
	os.Exit(0)
}

func registryConfig(t *testing.T, dir, trace, description, mode string) string {
	t.Helper()
	exe, err := os.Executable()
	stepMust(t, err)
	raw, err := json.Marshal(map[string]any{"command": exe, "cwd": dir,
		"args": []string{"arclet-registry-fixture", description, trace, mode}, "revision": "v1", "tools": map[string]string{"probe": "safe"}})
	stepMust(t, err)
	return string(raw)
}

func registryCLI(t *testing.T, input string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := run(t.Context(), append([]string{"tools"}, args...), strings.NewReader(input), &out)
	return out.String(), err
}

func requireRegistryCLI(t *testing.T, want, input string, args ...string) {
	t.Helper()
	got, err := registryCLI(t, input, args...)
	stepMust(t, err)
	if got != want {
		t.Fatalf("tools %v: %q, want %q", args, got, want)
	}
}

func registryDB(t *testing.T) string {
	t.Helper()
	dsn := doctorTestDB(t, true)
	t.Setenv("ARCLET_DSN", dsn)
	t.Setenv("ARCLET_HOME", doctorHome(t))
	t.Setenv("ARCLET_SKILL", "")
	return dsn
}

func TestToolSourceCLIRoundTrip(t *testing.T) {
	dsn := registryDB(t)
	dir := t.TempDir()
	config := registryConfig(t, dir, filepath.Join(dir, "trace"), "old", "")
	const deferred = "saved; applies at next start\n"
	requireRegistryCLI(t, deferred, config, "add", "fixture")
	requireRegistryCLI(t, "fixture\tstdio\n", "", "list")
	for _, tc := range []struct{ name, config string }{
		{"BAD", config}, {strings.Repeat("x", 33), config},
		{"fixture", `{"server":"wrong",` + config[1:]},
		{"fixture", `{"revision":"dupe",` + config[1:]},
		{"fixture", strings.Replace(config, `"safe"`, `"invalid"`, 1)},
		{"fixture", config + ` {}`},
	} {
		if _, err := registryCLI(t, tc.config, "add", tc.name); err == nil || !strings.Contains(err.Error(), "invalid") {
			t.Fatalf("invalid source %q was not refused at validation: %v", tc.name, err)
		}
	}
	pool, err := engine.Connect(t.Context(), dsn, engine.DefaultLimits)
	stepMust(t, err)
	defer pool.Close()
	var unchanged bool
	stepMust(t, pool.QueryRow(t.Context(), `SELECT config = $1::jsonb FROM arclet_core.tool_source WHERE name='fixture'`, config).Scan(&unchanged))
	if !unchanged {
		t.Fatal("refused add changed the source")
	}
	requireRegistryCLI(t, deferred, "", "rm", "fixture")
	requireRegistryCLI(t, "", "", "list")
}

type registryModelStep struct {
	request declarationRequest
	reply   chan io.ReadCloser
}

type registryCall struct{ *strings.Reader }

func (registryCall) Close() error { return nil }
func (registryCall) ToolCalls() json.RawMessage {
	return json.RawMessage(`[{"id":"probe","type":"function","function":{"name":"` + registryAlias + `","arguments":"{}"}}]`)
}

func registryGateway(t *testing.T, dsn string) (*http.Client, <-chan registryModelStep) {
	t.Helper()
	pool, err := engine.Connect(t.Context(), dsn, engine.DefaultLimits)
	stepMust(t, err)
	t.Cleanup(pool.Close)
	stepMust(t, secrets.InitKey(os.Getenv("ARCLET_HOME")))
	steps := make(chan registryModelStep)
	e := &engine.Engine{Pool: pool, Runtime: "registry-fixture", Lim: engine.DefaultLimits,
		Model: modelOpener(func(ctx context.Context, raw json.RawMessage) (io.ReadCloser, error) {
			s := registryModelStep{reply: make(chan io.ReadCloser, 1)}
			if err := json.Unmarshal(raw, &s.request); err != nil {
				return nil, err
			}
			select {
			case steps <- s:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			select {
			case reply := <-s.reply:
				return reply, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, e) }()
	t.Cleanup(func() { cancel(); stepMust(t, <-done) })
	path, err := socketPath(false)
	stepMust(t, err)
	stepWait(t, "registry gateway socket", func() bool {
		c, err := net.Dial("unix", path)
		if err != nil {
			return false
		}
		c.Close()
		return true
	})
	client, err := gatewayClient()
	stepMust(t, err)
	t.Cleanup(client.CloseIdleConnections)
	return client, steps
}

func registryStep(t *testing.T, steps <-chan registryModelStep, description string) registryModelStep {
	t.Helper()
	select {
	case s := <-steps:
		want := map[string]string{"session_start": "", "session_send": "", "session_read": "", "update_plan": ""}
		if description != "" {
			want[registryAlias] = description
		}
		for _, tool := range s.request.Tools {
			name := tool.Function.Name
			desc, ok := want[name]
			if !ok || desc != "" && desc != tool.Function.Description {
				t.Fatalf("unexpected declaration %q, want fixture description %q", name, description)
			}
			delete(want, name)
		}
		if len(want) == 0 {
			return s
		}
		t.Fatalf("offered %+v, want fixture description %q", s.request.Tools, description)
	case <-time.After(8 * time.Second):
		t.Fatal("model step did not arrive")
	}
	return registryModelStep{}
}

func registrySubmit(t *testing.T, client *http.Client, id string) {
	t.Helper()
	stepMust(t, exchange(t.Context(), client, http.MethodPost, "http://arclet/session/registry", &turn{Request: id, Prompt: id}, new(turn)))
}

func registryFinish(t *testing.T, client *http.Client, s registryModelStep, id, result string) {
	t.Helper()
	last := s.request.Messages[len(s.request.Messages)-1]
	if last.Role != "tool" || last.ToolCallID != "probe" || !strings.Contains(last.Content, result) {
		t.Fatalf("wrong tool settlement: %+v, want %q", last, result)
	}
	s.reply <- io.NopCloser(strings.NewReader("finished"))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got, err := waitTurn(ctx, client, "http://arclet/session/registry", id)
	stepMust(t, err)
	if got.Text != "finished" {
		t.Fatalf("turn did not finish: %+v", got)
	}
}

func TestToolSourceRefreshLiveSession(t *testing.T) {
	dsn := registryDB(t)
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace")
	client, steps := registryGateway(t, dsn)
	registrySubmit(t, client, "add-live")
	first := registryStep(t, steps, "")
	const ok = "fixture: ok (1 tools)\n"
	requireRegistryCLI(t, ok, registryConfig(t, dir, trace, "old", ""), "add", "fixture")
	requireRegistryCLI(t, ok, "", "refresh")
	first.reply <- registryCall{strings.NewReader("")}
	registryFinish(t, client, registryStep(t, steps, "old"), "add-live", "tool not offered")

	registrySubmit(t, client, "change-live")
	old := registryStep(t, steps, "old")
	requireRegistryCLI(t, ok, registryConfig(t, dir, trace, "new", "block"), "add", "fixture")
	old.reply <- registryCall{strings.NewReader("")}
	registryFinish(t, client, registryStep(t, steps, "new"), "change-live", "tool not offered")
	data, err := os.ReadFile(trace)
	stepMust(t, err)
	if string(data) != "start old\nstart new\n" {
		t.Fatalf("refresh restarted unchanged source or ran a stale call: %q", data)
	}

	registrySubmit(t, client, "remove-live")
	registryStep(t, steps, "new").reply <- registryCall{strings.NewReader("")}
	stepWait(t, "peer received call", func() bool {
		data, _ := os.ReadFile(trace)
		return strings.Contains(string(data), "call new\n")
	})
	requireRegistryCLI(t, "no tool sources\n", "", "rm", "fixture")
	registryFinish(t, client, registryStep(t, steps, ""), "remove-live", `"interrupted": true`)
}

func TestToolSourceWithdrawBeforeSend(t *testing.T) {
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace")
	ctx := t.Context()
	peer, added, err := tools.StartMCPSource(ctx, ctx, "fixture", []byte(registryConfig(t, dir, trace, "old", "")), nil)
	stepMust(t, err)
	defer peer.Close()
	// The window between Withdraw and the snapshot swap: a child may still reach Run.
	peer.Withdraw()
	if _, err := added[registryAlias].Run(ctx, json.RawMessage(`{}`), "op"); !errors.Is(err, engine.ErrMCPWithdrawn) {
		t.Fatalf("call after withdraw: %v, want ErrMCPWithdrawn", err)
	}
	stepMust(t, peer.Close())
	data, err := os.ReadFile(trace)
	stepMust(t, err)
	if string(data) != "start old\n" {
		t.Fatalf("withdrawn source received a call: %q", data)
	}
}

func TestToolSourceFailureIsolated(t *testing.T) {
	dsn := registryDB(t)
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace")
	const deferred = "saved; applies at next start\n"
	requireRegistryCLI(t, deferred, registryConfig(t, dir, trace, "broken", "fail"), "add", "broken")
	requireRegistryCLI(t, deferred, registryConfig(t, dir, trace, "healthy", ""), "add", "fixture")
	client, steps := registryGateway(t, dsn)
	requireRegistryCLI(t, "broken: mcp initialize refused\nfixture: ok (1 tools)\n", "", "refresh")
	registrySubmit(t, client, "healthy")
	registryStep(t, steps, "healthy").reply <- registryCall{strings.NewReader("")}
	registryFinish(t, client, registryStep(t, steps, "healthy"), "healthy", `["ran"]`)
}

package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
)

func TestSessionToolPolicyCLI(t *testing.T) {
	dsn := registryDB(t)
	pool, err := engine.Connect(t.Context(), dsn, engine.DefaultLimits)
	stepMust(t, err)
	defer pool.Close()
	e := &engine.Engine{Pool: pool}
	stepMust(t, e.CreateSession(t.Context(), "s"))
	stepMust(t, e.CreateSession(t.Context(), "other"))
	requireRegistryCLI(t, "", "", "allow", "s", "read_file")
	requireRegistryCLI(t, "", "", "deny", "s", "*")
	requireRegistryCLI(t, "", "", "ask", "s", "read_*")
	requireRegistryCLI(t, "* denied\nread_* ask\nread_file approved\n", "", "rules", "s")
	requireRegistryCLI(t, "", "", "rules", "other")
	for _, tc := range [][]string{
		{"allow", "missing", "read_file"}, {"rules", "missing"}, {"unrule", "missing", "*"},
		{"deny", "bad/session", "*"}, {"unrule", "s", "re*ad"}, {"ask", "s", "**"},
		{"ask", "s", ""}, {"deny", "s", strings.Repeat("a", 65)},
	} {
		if _, err := registryCLI(t, "", tc...); err == nil {
			t.Fatalf("invalid command accepted: %v", tc)
		}
	}
	requireRegistryCLI(t, "", "", "deny", "s", "read_file")
	requireRegistryCLI(t, "", "", "unrule", "s", "read_*")
	requireRegistryCLI(t, "* denied\nread_file denied\n", "", "rules", "s")
}

type policyRegistryCall struct{ *strings.Reader }

func (policyRegistryCall) Close() error { return nil }
func (policyRegistryCall) ToolCalls() json.RawMessage {
	args, _ := json.Marshal(map[string]string{"label": "before\u202eafter" + strings.Repeat("x", 1024) + "not-in-preview"})
	b, _ := json.Marshal([]any{map[string]any{"id": "probe", "type": "function", "function": map[string]string{"name": registryAlias, "arguments": string(args)}}})
	return b
}

func TestSessionToolPolicyMCPACP(t *testing.T) {
	for _, mode := range []string{"allow_once", "reject_once"} {
		t.Run(mode, func(t *testing.T) {
			dsn := registryDB(t)
			t.Setenv("ARCLET_ACP_WRITE_REVIEW", "1")
			dir := t.TempDir()
			trace := filepath.Join(dir, "trace")
			config := strings.Replace(registryConfig(t, dir, trace, "unsafe fixture", "mutates"), `"safe"`, `"unsafe"`, 1)
			requireRegistryCLI(t, "saved; applies at next start\n", config, "add", "fixture")
			client, steps := registryGateway(t, dsn)
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			p, session := startACP(t, ctx, client)
			p.prompt(3, session)
			registryStep(t, steps, "unsafe fixture").reply <- policyRegistryCall{strings.NewReader("")}
			var permission struct {
				ID     json.RawMessage
				Method string
				Params struct {
					Options  []struct{ Kind, OptionID string }
					ToolCall struct {
						Title   string
						Content []struct{ Content struct{ Text string } }
					}
				}
			}
			for permission.Method != "session/request_permission" {
				permission.Method = ""
				stepMust(t, json.Unmarshal(stepFrame(t, p), &permission))
			}
			call := permission.Params.ToolCall
			if !strings.Contains(call.Title, registryAlias) || len(call.Content) != 1 {
				t.Fatalf("invalid permission prompt: %+v", call)
			}
			preview := call.Content[0].Content.Text
			if !strings.Contains(preview, `\u202e`) || strings.ContainsRune(preview, '\u202e') ||
				len(preview) > 1024 || strings.Contains(preview, "not-in-preview") {
				t.Fatal("arguments preview not escaped and bounded")
			}
			data, err := os.ReadFile(trace)
			stepMust(t, err)
			if string(data) != "start unsafe fixture\n" {
				t.Fatalf("peer received a call before approval: %q", data)
			}
			optionID := ""
			for _, opt := range permission.Params.Options {
				if opt.Kind == mode {
					optionID = opt.OptionID
				}
			}
			if optionID == "" {
				t.Fatalf("%s not offered", mode)
			}
			p.write(map[string]any{"jsonrpc": "2.0", "id": permission.ID, "result": map[string]any{
				"outcome": map[string]string{"outcome": "selected", "optionId": optionID},
			}})
			next := registryStep(t, steps, "unsafe fixture")
			last := next.request.Messages[len(next.request.Messages)-1]
			want, wantTrace := `{"error": "approval_denied"}`, "start unsafe fixture\n"
			if mode == "allow_once" {
				want, wantTrace = `["ran"]`, wantTrace+"call unsafe fixture\n"
			}
			if last.Role != "tool" || last.ToolCallID != "probe" || last.Content != want {
				t.Fatalf("wrong tool settlement: %+v, want %s", last, want)
			}
			next.reply <- io.NopCloser(strings.NewReader("finished"))
			if reply := p.until(3)[0]; !strings.Contains(string(reply), `"stopReason":"end_turn"`) {
				t.Fatalf("turn did not finish: %s", reply)
			}
			data, err = os.ReadFile(trace)
			stepMust(t, err)
			if string(data) != wantTrace {
				t.Fatalf("peer trace: %q, want %q", data, wantTrace)
			}
		})
	}
}

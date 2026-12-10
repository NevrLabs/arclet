package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/jackc/pgx/v5/pgxpool"
)

type workspaceACPFixture struct {
	*testing.T
	db                *pgxpool.Pool
	ctx               context.Context
	defaultRoot, a, b string
	allowed           string
	mu                sync.Mutex
	replies           []string
}

func newWorkspaceACP(t *testing.T) *workspaceACPFixture {
	t.Helper()
	dsn := registryDB(t)
	stepMust(t, secrets.InitKey(os.Getenv("ARCLET_HOME")))
	db, err := engine.Connect(t.Context(), dsn, engine.DefaultLimits)
	stepMust(t, err)
	t.Cleanup(db.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	t.Cleanup(cancel)
	f := &workspaceACPFixture{T: t, db: db, ctx: ctx, defaultRoot: t.TempDir(), allowed: filepath.Join(t.TempDir(), "allowed")}
	f.a, f.b = filepath.Join(f.allowed, "a"), filepath.Join(f.allowed, "b")
	for root, marker := range map[string]string{f.a: "project-A", f.b: "project-B", f.defaultRoot: "default-marker"} {
		stepMust(t, os.MkdirAll(root, 0700))
		f.write(root, "same.txt", marker)
		f.write(root, marker+".txt", marker)
	}
	t.Setenv("ARCLET_WORKSPACE", f.defaultRoot)
	t.Setenv("ARCLET_WORKSPACE_ROOTS", f.allowed)
	t.Setenv("ARCLET_WORKSPACE_WRITE", "1")
	t.Setenv("ARCLET_MODEL", "fixture")
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Tools    []struct{ Function struct{ Name string } }
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) == 0 {
			w.WriteHeader(400)
			return
		}
		last := req.Messages[len(req.Messages)-1]
		w.Header().Set("Content-Type", "text/event-stream")
		if last.Role == "user" {
			name, args := "read_file", `{"path":"same.txt"}`
			var prompt string
			_ = json.Unmarshal(last.Content, &prompt)
			switch prompt {
			case "enumerate":
				name, args = "list_dir", `{}`
			case "find":
				name, args = "search", `{"path":"same.txt","pattern":"project-"}`
			case "edit":
				name, args = "write_file", `{"path":"same.txt","content":"edited"}`
			case "edit again":
				name, args = "write_file", `{"path":"same.txt","content":"edited again"}`
			case "edit masked value":
				name, args = "write_file", `{"path":"same.txt","content":"[REDACTED:secret]"}`
			case "policy edit", "policy edit control":
				name, args = "edit_file", `{"path":"same.txt","old_string":"project-B","new_string":"changed-B"}`
				if prompt == "policy edit" {
					args = `{"path":"same.txt","old_string":"project-A","new_string":"changed-A"}`
				}
				offered := false
				for _, d := range req.Tools {
					offered = offered || d.Function.Name == name
				}
				if offered != (prompt == "policy edit control") {
					t.Errorf("edit_file offer for %s = %t", prompt, offered)
				}
			case "test default":
				name, args = "run_tests", `{"name":"probe"}`
				offered := false
				for _, d := range req.Tools {
					offered = offered || d.Function.Name == name
				}
				if !offered {
					t.Error("run_tests was not offered in legacy configuration")
				}
			case "plan", "plan replace", "plan bad", "plan large":
				name = "update_plan"
				switch prompt {
				case "plan":
					args = `{"entries":[{"content":"Read the brief","status":"completed"},` +
						`{"content":"Implement the projection","status":"in_progress","priority":"high"}]}`
				case "plan replace":
					args = `{"entries":[{"content":"Ship it","status":"pending","priority":"low"}]}`
				case "plan bad":
					args = `{"entries":[{"content":"Bad","status":"done"}],"extra":true}`
				case "plan large":
					args = largePlanArgs(29)
				}
				offered := false
				for _, d := range req.Tools {
					offered = offered || d.Function.Name == name
				}
				if !offered {
					t.Error("update_plan was not offered")
				}
			}
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"fixture\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%q}}]}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n", name, args)
		} else {
			f.mu.Lock()
			f.replies = append(f.replies, string(last.Content))
			f.mu.Unlock()
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"fixture complete\"}}]}\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(provider.Close)
	t.Setenv("ARCLET_ENDPOINT", provider.URL)
	profile, err := json.Marshal(engine.InputProfile{Version: engine.PartsVersion, Endpoint: provider.URL, Model: "fixture", Wire: engine.ChatPartsWire, TextFile: true})
	stepMust(t, err)
	t.Setenv("ARCLET_MODEL_INPUT_PROFILE", string(profile))
	return f
}

func (f *workspaceACPFixture) write(root, name, content string) {
	f.Helper()
	stepMust(f.T, os.WriteFile(filepath.Join(root, name), []byte(content), 0600))
}

func (f *workspaceACPFixture) start() (*http.Client, func()) {
	f.Helper()
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan error, 1)
	go func() { done <- run(ctx, []string{"serve"}, nil, io.Discard) }()
	stop := func() {
		if cancel != nil {
			cancel()
			cancel = nil
			stepMust(f.T, <-done)
		}
	}
	f.Cleanup(stop)
	client, err := gatewayClient()
	stepMust(f.T, err)
	f.Cleanup(client.CloseIdleConnections)
	stepWait(f.T, "workspace gateway startup", func() bool {
		select {
		case err := <-done:
			cancel()
			cancel = nil
			f.Fatalf("gateway startup: %v", err)
		default:
		}
		var sessions []string
		return exchange(ctx, client, http.MethodGet, "http://arclet/sessions", nil, &sessions) == nil
	})
	return client, stop
}

type workspaceRPCReply struct {
	Error *struct {
		Code    int
		Message string
	}
	Result struct {
		SessionID string
		Meta      map[string]json.RawMessage `json:"_meta"`
	}
}

func workspaceRPC(p *acpPeer, id int, method, session, cwd string) (workspaceRPCReply, [][]byte) {
	p.t.Helper()
	params := map[string]string{"cwd": cwd}
	if session != "" {
		params["sessionId"] = session
	}
	p.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	frames := p.until(id)
	var reply workspaceRPCReply
	stepMust(p.t, json.Unmarshal(frames[0], &reply))
	return reply, frames[1:]
}

func (f *workspaceACPFixture) open(p *acpPeer, id int, cwd string) workspaceRPCReply {
	f.Helper()
	res, _ := workspaceRPC(p, id, "session/new", "", cwd)
	if res.Error != nil || !validID(res.Result.SessionID) {
		f.Fatalf("new workspace session: %+v", res)
	}
	return res
}

func (f *workspaceACPFixture) prompt(p *acpPeer, id int, session, text string, structured bool) string {
	f.Helper()
	blocks := []map[string]any{{"type": "text", "text": text}}
	if structured {
		blocks = append(blocks, map[string]any{"type": "resource", "resource": map[string]string{"uri": "file:///fixture.txt", "mimeType": "text/plain", "text": "fixture"}})
	}
	p.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": "session/prompt", "params": map[string]any{"sessionId": session, "prompt": blocks}})
	reply := p.until(id)[0]
	if !strings.Contains(string(reply), `"stopReason":"end_turn"`) {
		f.Fatalf("prompt did not complete: %s", reply)
	}
	return string(reply)
}

func (f *workspaceACPFixture) result(session, tool string) string {
	f.Helper()
	var result string
	stepMust(f.T, f.db.QueryRow(f.ctx, `SELECT result::text FROM arclet_core.task WHERE session_id=$1 AND kind='tool' AND input->>'tool'=$2 ORDER BY id DESC LIMIT 1`, session, tool).Scan(&result))
	return result
}

// toolReplies is what the model was told after a tool call, in request order.
func (f *workspaceACPFixture) toolReplies() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.replies...)
}

func (f *workspaceACPFixture) pin(session string) string {
	f.Helper()
	var value string
	stepMust(f.T, f.db.QueryRow(f.ctx, `SELECT coalesce(workspace_binding::text,'') FROM arclet_core.session WHERE id=$1`, session).Scan(&value))
	return value
}

func TestACPSessionWorkspaceIsolatesTwoProjects(t *testing.T) {
	f := newWorkspaceACP(t)
	client, _ := f.start()
	p := connectACPPeer(t, f.ctx, client)
	a := f.open(p, 2, f.a).Result.SessionID
	b := f.open(p, 3, f.b).Result.SessionID
	f.prompt(p, 4, a, "read", false)
	f.prompt(p, 5, b, "read", true)
	aRead, bRead := f.result(a, "read_file"), f.result(b, "read_file")
	if !strings.Contains(aRead, "project-A") || !strings.Contains(bRead, "project-B") {
		t.Fatalf("cwd ignored: read A=%s B=%s", aRead, bRead)
	}
	for _, s := range []struct{ id, root, marker string }{{a, f.a, "project-A"}, {b, f.b, "project-B"}} {
		f.prompt(p, 6, s.id, "enumerate", false)
		f.prompt(p, 7, s.id, "find", false)
		if !strings.Contains(f.result(s.id, "list_dir"), s.marker+".txt") || !strings.Contains(f.result(s.id, "search"), s.marker) || !strings.Contains(f.pin(s.id), s.root) {
			t.Fatal("list/search or durable pin did not use cwd")
		}
	}
}

func TestACPSessionWorkspaceDeniedDoesNotFallBack(t *testing.T) {
	f := newWorkspaceACP(t)
	client, _ := f.start()
	p := connectACPPeer(t, f.ctx, client)
	prefix := f.allowed + "-sibling"
	link := filepath.Join(f.allowed, "outside")
	good := filepath.Join(f.allowed, "inside")
	git := filepath.Join(f.a, ".GiT")
	for _, dir := range []string{prefix, git} {
		stepMust(t, os.Mkdir(dir, 0700))
	}
	stepMust(t, os.Symlink(f.defaultRoot, link))
	stepMust(t, os.Symlink(f.a, good))
	for _, cwd := range []string{f.defaultRoot, prefix, link, os.Getenv("ARCLET_HOME"), f.db.Config().ConnConfig.Host, git} {
		res := f.open(p, 2, cwd)
		f.prompt(p, 3, res.Result.SessionID, "read", false)
		f.prompt(p, 4, res.Result.SessionID, "edit", false)
		var intents int
		stepMust(t, f.db.QueryRow(f.ctx, `SELECT count(*) FROM arclet_core.intent i JOIN arclet_core.task c ON c.id=i.task_id WHERE c.session_id=$1`, res.Result.SessionID).Scan(&intents))
		meta := string(res.Result.Meta["arclet.dev/workspace"])
		if intents != 0 || !strings.Contains(meta, `"mode":"disabled"`) || strings.Contains(meta, "/") {
			t.Fatalf("denied cwd fell back or lacked safe status: intents=%d status=%q", intents, meta)
		}
	}
	s := f.open(p, 5, good).Result.SessionID
	f.prompt(p, 6, s, "read", false)
	if !strings.Contains(f.result(s, "read_file"), "project-A") {
		t.Fatal("approved symlink did not resolve to project A")
	}
}

func TestACPSessionWorkspaceRejectsMalformedStartupPolicy(t *testing.T) {
	f := newWorkspaceACP(t)
	for _, list := range []string{f.a + ":", "relative", f.a + "/missing", filepath.Join(f.a, "same.txt")} {
		t.Setenv("ARCLET_WORKSPACE_ROOTS", list)
		ctx, cancel := context.WithTimeout(f.ctx, 500*time.Millisecond)
		err := run(ctx, []string{"serve"}, nil, io.Discard)
		cancel()
		if err == nil || !strings.Contains(err.Error(), "ARCLET_WORKSPACE_ROOTS") || strings.Contains(err.Error(), list) {
			t.Errorf("malformed roots policy did not produce a safe startup refusal: %v", err)
		}
	}
}

func TestACPSessionWorkspaceLoadPreservesPin(t *testing.T) {
	f := newWorkspaceACP(t)
	client, stop := f.start()
	p := connectACPPeer(t, f.ctx, client)
	a := f.open(p, 2, f.a).Result.SessionID
	disabled := f.open(p, 3, f.defaultRoot).Result.SessionID
	f.prompt(p, 4, a, "read", false)
	f.prompt(p, 5, disabled, "read", false)
	e := &engine.Engine{Pool: f.db}
	stepMust(t, e.CreateSession(f.ctx, "legacy"))
	stop()
	client, stop = f.start()
	load := func(id, cwd string, wantCode int) {
		t.Helper()
		p := connectACPPeer(t, f.ctx, client)
		res, before := workspaceRPC(p, 2, "session/load", id, cwd)
		code := 0
		if res.Error != nil {
			code = res.Error.Code
		}
		if code != wantCode || wantCode != 0 && len(before) != 0 {
			t.Errorf("workspace load: error=%+v history frames=%d, want code=%d", res.Error, len(before), wantCode)
		}
	}
	load(a, f.a, 0)
	load(a, f.b, -32003)
	load(disabled, f.a, 0)
	legacyPeer := connectACPPeer(t, f.ctx, client)
	legacy, _ := workspaceRPC(legacyPeer, 2, "session/load", "legacy", f.b)
	if legacy.Error != nil || string(legacy.Result.Meta[acpWorkspaceMetaKey]) != `{"mode":"default"}` {
		t.Errorf("legacy load lacked default compatibility marker: error=%+v meta=%s", legacy.Error, legacy.Result.Meta[acpWorkspaceMetaKey])
	}
	if f.pin("legacy") != "" || !strings.Contains(f.pin(disabled), "disabled") {
		t.Error("load changed legacy or disabled workspace authority")
	}
	f.prompt(legacyPeer, 3, "legacy", "read", false)
	if !strings.Contains(f.result("legacy", "read_file"), "default-marker") {
		t.Error("legacy first turn did not use the default root")
	}
	stepMust(t, os.Rename(f.a, f.a+"-moved"))
	load(a, f.a, -32603) // The missing path cannot be verified.
	stepMust(t, os.Mkdir(f.a, 0700))
	f.write(f.a, "same.txt", "replacement")
	load(a, f.a, -32003) // The path resolves to a different pin.
	p = connectACPPeer(t, f.ctx, client)
	replacement := f.open(p, 2, f.a).Result.SessionID
	f.prompt(p, 3, replacement, "read", false)
	if !strings.Contains(f.result(replacement, "read_file"), "replacement") {
		t.Error("a fresh session did not bind the replacement root")
	}
	stop()
	t.Setenv("ARCLET_WORKSPACE_ROOTS", f.b)
	client, _ = f.start()
	load(replacement, f.a, -32003)
}

func TestACPSessionWorkspaceVerificationFailure(t *testing.T) {
	f := newWorkspaceACP(t)
	client, _ := f.start()
	p := connectACPPeer(t, f.ctx, client)
	bound := f.open(p, 2, f.a).Result.SessionID
	stepMust(t, os.Rename(f.allowed, f.allowed+"-away"))
	stepMust(t, os.MkdirAll(f.a, 0700)) // The path resolves, but the startup anchor no longer matches.
	res, updates := workspaceRPC(p, 3, "session/new", "", f.a)
	if res.Error == nil || res.Error.Code != -32603 || len(updates) != 0 {
		t.Errorf("unverifiable anchor did not refuse admission: error=%+v updates=%d", res.Error, len(updates))
	}
	var sessions int
	stepMust(t, f.db.QueryRow(f.ctx, `SELECT count(*) FROM arclet_core.session`).Scan(&sessions))
	if sessions != 1 {
		t.Errorf("verification failure persisted a session: count=%d", sessions)
	}
	loader := connectACPPeer(t, f.ctx, client)
	res, updates = workspaceRPC(loader, 2, "session/load", bound, f.a)
	if res.Error == nil || res.Error.Code != -32603 || len(updates) != 0 {
		t.Errorf("unverifiable anchor did not return a retryable load error: error=%+v updates=%d", res.Error, len(updates))
	}
	denied := f.open(p, 4, f.defaultRoot)
	if meta := string(denied.Result.Meta[acpWorkspaceMetaKey]); meta != `{"mode":"disabled","reason":"policy"}` || !strings.Contains(f.pin(denied.Result.SessionID), `"disabled"`) {
		t.Errorf("outside cwd did not persist a policy-disabled binding: %s", meta)
	}
}

func TestACPSessionWorkspaceStatusUsesDurablePin(t *testing.T) {
	f := newWorkspaceACP(t)
	client, _ := f.start()
	p := connectACPPeer(t, f.ctx, client)
	for _, tc := range []struct{ cwd, workspace string }{{f.defaultRoot, "disabled"}, {f.a, "cwd (" + f.a + ")"}} {
		s := f.open(p, 2, tc.cwd).Result.SessionID
		p.write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/prompt", "params": map[string]any{
			"sessionId": s, "prompt": []map[string]string{{"type": "text", "text": "/status"}},
		}})
		frames := p.until(3)
		var text strings.Builder
		for _, u := range sessionUpdates(t, frames[1:]) {
			if u.Params.Update.Kind == "agent_message_chunk" {
				text.WriteString(u.Params.Update.Content.Text)
			}
		}
		if !strings.Contains(text.String(), "workspace: "+tc.workspace+"\n") || tc.workspace == "disabled" && strings.Contains(text.String(), tc.cwd) {
			t.Errorf("status did not report the durable workspace %q: %s", tc.workspace, text.String())
		}
	}
}

func TestACPSessionWorkspaceLostCreateReply(t *testing.T) {
	f := newWorkspaceACP(t)
	client, _ := f.start()
	var lostID string
	drop := &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
		resp, err := client.Transport.RoundTrip(r)
		if err != nil || r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/workspace") {
			return resp, err
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("workspace creation returned HTTP %d", resp.StatusCode)
		}
		lostID = strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/session/"), "/workspace")
		return nil, io.ErrUnexpectedEOF
	})}
	p := connectACPPeer(t, f.ctx, drop)
	res, updates := workspaceRPC(p, 2, "session/new", "", f.a)
	if res.Error == nil || len(updates) != 0 || !validID(lostID) {
		t.Fatal("lost reply exposed a session or did not reach committed creation")
	}
	pin := f.pin(lostID)
	if !strings.Contains(pin, f.a) {
		t.Fatal("lost reply left no durable project pin")
	}
	var leases int
	stepMust(t, f.db.QueryRow(f.ctx, `SELECT count(*) FROM arclet_core.lease WHERE session_id=$1`, lostID).Scan(&leases))
	if leases != 1 {
		t.Fatal("lost reply left no unique lease")
	}
	var status workspaceStatus
	err := exchangeEditor(f.ctx, client, http.MethodPost, "http://arclet/session/"+lostID+"/workspace", workspaceSelection{f.b}, &status, "", http.StatusOK)
	if !errors.Is(err, gatewayStatus(http.StatusConflict)) || f.pin(lostID) != pin {
		t.Fatalf("conflicting create retried against the original pin: %v", err)
	}
	p = connectACPPeer(t, f.ctx, client)
	res, _ = workspaceRPC(p, 2, "session/load", lostID, f.a)
	if res.Error != nil {
		t.Fatalf("could not load committed creation: %+v", res.Error)
	}
	f.prompt(p, 3, lostID, "read", false)
	if !strings.Contains(f.result(lostID, "read_file"), "project-A") {
		t.Fatal("reconnect did not use the original pin")
	}
}

func TestWorkspaceUndoUsesOperationRoot(t *testing.T) {
	f := newWorkspaceACP(t)
	// Start with A as compatibility default so RED produces an actual A operation.
	t.Setenv("ARCLET_WORKSPACE", f.a)
	client, stop := f.start()
	p := connectACPPeer(t, f.ctx, client)
	s := f.open(p, 2, f.a).Result.SessionID
	f.prompt(p, 3, s, "edit", false)
	var key string
	stepMust(t, f.db.QueryRow(f.ctx, `SELECT u.op_key FROM arclet_core.workspace_undo u JOIN arclet_core.intent i USING (op_key) JOIN arclet_core.task c ON c.id=i.task_id WHERE c.session_id=$1 AND u.disposition='applied'`, s).Scan(&key))
	stop()
	t.Setenv("ARCLET_WORKSPACE", f.b)
	if err := run(f.ctx, []string{"workspace", "undo", key}, nil, io.Discard); err != nil {
		t.Fatalf("undo used the current default instead of the operation root: %v", err)
	}
	for root, want := range map[string]string{f.a: "project-A", f.b: "project-B"} {
		got, err := os.ReadFile(filepath.Join(root, "same.txt"))
		stepMust(t, err)
		if string(got) != want {
			t.Errorf("undo changed the wrong target: %q, want %q", got, want)
		}
	}
}

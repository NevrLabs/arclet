package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestACPLoadReplayAndContinue(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	const session = "hermes-imported"
	g := &acpFakeGateway{admitted: http.StatusAccepted, live: []map[string]any{{"state": "done", "text": "new reply"}}}
	p, _ := startACP(t, ctx, acpHistoryGateway(t, g, session, `{"turns":[
		{"request":"hermes:7","state":"done","text":"Hermes tool: archived"},
		{"request":"old-1","prompt":"first question","state":"done","text":"first reply"},
		{"request":"old-2","prompt":"second question","state":"done","text":"second reply"}
	]}`))
	p.load(3, session)
	frames := p.until(3)
	if !bytes.Contains(frames[0], []byte(`"arclet.dev/loadedSession":`)) {
		t.Fatalf("session/load failed: %s", frames[0])
	}
	want := []string{
		"agent_message_chunk:[hermes:7] Hermes tool: archived",
		"user_message_chunk:first question", "agent_message_chunk:first reply",
		"user_message_chunk:second question", "agent_message_chunk:second reply",
	}
	if got := p.replayed(session, frames[1:]); !reflect.DeepEqual(got, want) {
		t.Fatalf("replay = %q; want %q", got, want)
	}
	p.load(4, session)
	if frames := p.until(4); len(frames) != 1 || !bytes.Contains(frames[0], []byte(`"error"`)) {
		t.Fatalf("duplicate load replayed history or succeeded: %q", frames)
	}
	p.prompt(5, session)
	frames = p.until(5)
	if !bytes.Contains(frames[0], []byte(`"stopReason":"end_turn"`)) ||
		!reflect.DeepEqual(p.replayed(session, frames[1:]), []string{"agent_message_chunk:new reply"}) {
		t.Fatalf("prompt after load: %q", frames)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.posts) != 1 {
		t.Fatalf("want only the new prompt admitted, got %q", g.posts)
	}
}

func TestACPLoadUnknownDoesNotOpenSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	g := &acpFakeGateway{}
	p, _ := startACP(t, ctx, acpHistoryGateway(t, g, "known", `{"turns":[]}`))
	p.load(3, "missing")
	if frames := p.until(3); len(frames) != 1 || !bytes.Contains(frames[0], []byte(`"code":-32002`)) {
		t.Fatalf("want resource not found for missing session, got %q", frames)
	}
	p.prompt(4, "missing")
	if frames := p.until(4); len(frames) != 1 || !bytes.Contains(frames[0], []byte(`"unknown ACP session"`)) {
		t.Fatalf("unknown session was opened: %q", frames)
	}
	p.load(5, "known")
	if frames := p.until(5); !bytes.Contains(frames[0], []byte(`"arclet.dev/loadedSession":`)) {
		t.Fatalf("known session with empty history must load: %q", frames)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.posts) != 0 {
		t.Fatalf("unexpected admission: %q", g.posts)
	}
}

func TestACPLoadUnresolvedBlocksPrompt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	g := &acpFakeGateway{}
	p, _ := startACP(t, ctx, acpHistoryGateway(t, g, "busy", `{"turns":[
		{"request":"pending-id","prompt":"admitted prompt","state":"running","text":"not canonical"},
		{"request":"cancelled-id","prompt":"cancelled prompt","state":"cancelled"}
	]}`))
	p.load(3, "busy")
	frames := p.until(3)
	if !bytes.Contains(frames[0], []byte(`"arclet.dev/turn":{"sessionId":"busy","requestId":"pending-id"}`)) {
		t.Fatalf("load must surface original recovery ID: %q", frames[0])
	}
	want := []string{"user_message_chunk:admitted prompt", "user_message_chunk:cancelled prompt"}
	if got := p.replayed("busy", frames[1:]); !reflect.DeepEqual(got, want) {
		t.Fatalf("pending or cancelled work replayed noncanonical text: %q", got)
	}
	p.prompt(4, "busy")
	if frames := p.until(4); len(frames) != 1 || !bytes.Contains(frames[0], []byte(`"requestId":"pending-id"`)) ||
		!bytes.Contains(frames[0], []byte(`"error"`)) {
		t.Fatalf("prompt should be refused with the original request ID: %q", frames)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.posts) != 0 {
		t.Fatalf("unresolved session admitted work: %q", g.posts)
	}
}

func TestACPLoadPartialReplayRequiresReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	g := &acpFakeGateway{}
	// The fixture serves page one but returns 404 for the continuation.
	row := `{"request":"old","prompt":"saved prompt","state":"done"}`
	page := `{"turns":[` + strings.Repeat(row+",", historyPageSize-1) + row + `],"nextCursor":"native:8"}`
	p, _ := startACP(t, ctx, acpHistoryGateway(t, g, "partial", page))
	p.load(3, "partial")
	frames := p.until(3)
	if len(frames) != 1+historyPageSize || !bytes.Contains(frames[0], []byte(`"code":-32603`)) ||
		!bytes.Contains(frames[0], []byte(`reopen on a fresh connection`)) {
		t.Fatalf("want partial replay then internal error, got %q", frames)
	}
	p.load(4, "partial")
	if frames := p.until(4); len(frames) != 1 || !bytes.Contains(frames[0], []byte(`ACP session already open or loading`)) {
		t.Fatalf("repeat load should refuse without replay: %q", frames)
	}
	p.prompt(5, "partial")
	if frames := p.until(5); len(frames) != 1 || !bytes.Contains(frames[0], []byte(`Session history has not finished loading`)) {
		t.Fatalf("prompt should refuse after partial replay: %q", frames)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.posts) != 0 {
		t.Fatalf("partial replay admitted work: %q", g.posts)
	}
}

func TestACPLoadRejectsOversizedHistoryPage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	row := `{"request":"old","prompt":"saved prompt","state":"done"}`
	page := `{"turns":[` + strings.Repeat(row+",", historyPageSize) + row + `]}`
	p, _ := startACP(t, ctx, acpHistoryGateway(t, &acpFakeGateway{}, "oversized", page))
	p.load(3, "oversized")
	if frames := p.until(3); len(frames) != 1 || !bytes.Contains(frames[0], []byte(`"code":-32603`)) ||
		!bytes.Contains(frames[0], []byte(`Invalid session history page`)) {
		t.Fatalf("want internal error without replay, got %q", frames)
	}
}

func TestACPLoadAndListRequireRequestID(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var reads atomic.Int32
	client := &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
		if resp := workspaceFixtureReceipt(r); resp != nil {
			return resp, nil
		}
		if r.Method == http.MethodGet && (r.URL.Path == "/skills" || strings.HasPrefix(r.URL.Path, "/skills/")) {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/model/input-capabilities") {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
		reads.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`[]`))}, nil
	})}
	p, _ := startACP(t, ctx, client)
	for _, method := range []string{"session/load", "session/list"} {
		params := map[string]string{"cwd": "/", "sessionId": "existing"}
		p.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
		p.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params, "id": nil})
	}
	p.write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "initialize", "params": map[string]int{"protocolVersion": 1}})
	frames := p.until(3)
	if len(frames) != 1 || !bytes.Contains(frames[0], []byte(`"loadSession":true`)) ||
		!bytes.Contains(frames[0], []byte(`"list":{}`)) || reads.Load() != 0 {
		t.Fatalf("expected advertised request-only load/list, got %q and %d gateway calls", frames, reads.Load())
	}
}

func acpHistoryGateway(t *testing.T, g *acpFakeGateway, session, page string) *http.Client {
	client := g.client(t)
	other := client.Transport
	client.Transport = tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
		if resp := workspaceFixtureReceipt(r); resp != nil {
			return resp, nil
		}
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/history/page") {
			if r.Method == http.MethodPost && r.URL.Path != "/session/"+session && !strings.HasSuffix(r.URL.Path, "/workspace/check") {
				t.Errorf("unexpected gateway write: %s", r.URL.Path)
			}
			return other.RoundTrip(r)
		}
		status, body := http.StatusNotFound, ""
		if r.URL.RequestURI() == "/session/"+session+"/history/page" {
			status, body = http.StatusOK, page
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	return client
}

func (p *acpPeer) load(id int, session string) {
	p.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": "session/load", "params": map[string]string{"sessionId": session, "cwd": "/"}})
}

func (p *acpPeer) prompt(id int, session string) {
	p.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": "session/prompt", "params": map[string]any{
		"sessionId": session, "prompt": []map[string]string{{"type": "text", "text": "new prompt"}}}})
}

func (p *acpPeer) replayed(session string, frames [][]byte) []string {
	p.t.Helper()
	var updates []string
	for _, frame := range frames {
		var n struct {
			Method string
			Params struct {
				SessionID string
				Update    struct {
					Kind    string `json:"sessionUpdate"`
					Content struct{ Type, Text string }
				}
			}
		}
		if json.Unmarshal(frame, &n) != nil || n.Method != "session/update" || n.Params.SessionID != session {
			p.t.Fatalf("unexpected update: %s", frame)
		}
		// Session metadata and the context meter are not transcript text.
		if n.Params.Update.Kind == "session_info_update" || n.Params.Update.Kind == "available_commands_update" ||
			n.Params.Update.Kind == "usage_update" {
			continue
		}
		if n.Params.Update.Content.Type != "text" {
			p.t.Fatalf("unexpected update: %s", frame)
		}
		updates = append(updates, n.Params.Update.Kind+":"+n.Params.Update.Content.Text)
	}
	return updates
}

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// A Stop read after prompt N+1's frame but before N+1 is reserved (here: N's
// terminal reply is still being written) must target N+1, not finished N.
func TestACPStopTargetsNewestPrompt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &acpPilot{ctx: ctx, client: &http.Client{}, initialized: true, sessions: map[acp.SessionId]*acpSession{}}
	state := &acpSession{request: "turn-n", arrival: 1, received: 2, posted: make(chan struct{})}
	a.sessions["s"] = state
	params, _ := json.Marshal(acp.CancelNotification{SessionId: "s"})
	a.markStop(params)
	if state.stopAt != 2 {
		t.Fatalf("Stop targeted arrival %d, want the newest prompt (2)", state.stopAt)
	}
	state.request, state.posted, state.stopped = "", nil, nil // N's terminal write completed
	if _, refusal := a.reserveTurn(ctx, "s", 2, make(chan struct{})); refusal != nil {
		t.Fatal(refusal)
	}
	if state.stopped == nil {
		t.Fatal("prompt N+1 was reserved without its pending Stop")
	}
}

func TestACPStopDoesNotTargetLoadedTurn(t *testing.T) {
	for _, phase := range []string{"loading", "loaded"} {
		t.Run(phase, func(t *testing.T) {
			ctx, stop := context.WithCancelCause(context.Background())
			defer stop(nil)
			g := &acpFakeGateway{}
			state := &acpSession{loading: phase == "loading", request: "pending-id"}
			pilot := &acpPilot{ctx: ctx, client: g.client(t), initialized: true, sessions: map[acp.SessionId]*acpSession{"busy": state}}
			ready := make(chan struct{})
			close(ready)
			in := strings.NewReader(`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"busy"}}` + "\n")
			stream := &acpStreams{ctx: ctx, stop: stop, in: bufio.NewReader(in), ready: ready, pilot: pilot}
			if n, err := stream.Read(make([]byte, 1)); n != 0 || err != io.EOF {
				t.Fatalf("cancel notification escaped ingress: %d bytes, %v", n, err)
			}
			// A nil admission channel would hide an incorrectly scheduled Stop
			// from the gateway. Assert it was not scheduled at all.
			g.mu.Lock()
			defer g.mu.Unlock()
			if state.stopped != nil || len(g.cancels) != 0 {
				t.Fatalf("Stop targeted a recovered turn: scheduled=%t, cancels=%q", state.stopped != nil, g.cancels)
			}
		})
	}
}

type acpFakeGateway struct {
	mu       sync.Mutex
	posts    []string
	cancels  []string
	release  chan struct{}
	admitted int
	live     []map[string]any
}

func (g *acpFakeGateway) client(t *testing.T) *http.Client {
	return &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
		if resp := workspaceFixtureReceipt(r); resp != nil {
			return resp, nil
		}
		if r.Method == http.MethodGet && (r.URL.Path == "/skills" || strings.HasPrefix(r.URL.Path, "/skills/")) {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		reply := func(status int, v any) (*http.Response, error) {
			data, _ := json.Marshal(v)
			return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(data))}, nil
		}
		path := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		switch {
		case r.Method == http.MethodPost && len(path) == 2:
			var tr turn
			if err := json.NewDecoder(r.Body).Decode(&tr); err != nil {
				return nil, err
			}
			g.mu.Lock()
			g.posts = append(g.posts, tr.Request)
			g.mu.Unlock()
			if g.release != nil {
				<-g.release
			}
			tr.State = "accepted"
			return reply(g.admitted, tr)
		case r.Method == http.MethodPost && len(path) == 4 && path[3] == "cancel":
			g.mu.Lock()
			g.cancels = append(g.cancels, path[2])
			g.mu.Unlock()
			return reply(http.StatusOK, turn{Request: path[2], State: "cancelled"})
		case r.Method == http.MethodGet && len(path) == 4 && path[3] == "live":
			g.mu.Lock()
			defer g.mu.Unlock()
			next := map[string]any{"state": "running", "attempt": 1}
			if slices.Contains(g.cancels, path[2]) {
				// Stop reads the terminal snapshot after the cancel receipt.
				next = map[string]any{"state": "cancelled"}
			} else if len(g.live) > 0 && slices.Contains(g.posts, path[2]) {
				// Scripted rows belong to admitted turns, not history replay reads.
				next, g.live = g.live[0], g.live[1:]
			}
			next["request"] = path[2]
			return reply(http.StatusOK, next)
		case r.Method == http.MethodGet && len(path) == 3 && path[2] == "status":
			// No estimator in this fake: the meter reports nothing.
			return reply(http.StatusOK, sessionStatus{})
		case r.Method == http.MethodGet && len(path) == 4 && path[2] == "state" && path[3] == "plan":
			// No plan in this fake: replay nothing.
			return reply(http.StatusOK, map[string]any{"entries": []any{}})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/model/input-capabilities"):
			return reply(http.StatusNotFound, nil)
		}
		t.Errorf("unexpected gateway call %s %s", r.Method, r.URL.Path)
		return reply(http.StatusNotFound, nil)
	})}
}

// Test-only receipt for protocol tests whose subject is not workspace policy.
func workspaceFixtureReceipt(r *http.Request) *http.Response {
	if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/session/") && strings.HasSuffix(r.URL.Path, "/approval-mode") {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"mode":"accept-edits"}`))}
	}
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/session/") ||
		!strings.HasSuffix(r.URL.Path, "/workspace") && !strings.HasSuffix(r.URL.Path, "/workspace/check") {
		return nil
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}
}

type acpPeer struct {
	t    *testing.T
	send *json.Encoder
	recv *bufio.Reader
}

func startACP(t *testing.T, ctx context.Context, client *http.Client) (*acpPeer, string) {
	t.Helper()
	p := connectACPPeer(t, ctx, client)
	p.write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]string{"cwd": "/"}})
	var opened struct {
		Result struct{ SessionID string }
	}
	if err := json.Unmarshal(p.until(2)[0], &opened); err != nil || !validID(opened.Result.SessionID) {
		t.Fatalf("session/new failed: %v", err)
	}
	return p, opened.Result.SessionID
}

func connectACPPeer(t *testing.T, ctx context.Context, client *http.Client) *acpPeer {
	t.Helper()
	in, peerIn := io.Pipe()
	peerOut, out := io.Pipe()
	closeAll := func() { peerIn.Close(); peerOut.Close(); in.Close(); out.Close() }
	t.Cleanup(closeAll)
	// io.Pipe has no deadlines: fail fast instead of hanging the test binary.
	stop := context.AfterFunc(ctx, closeAll)
	t.Cleanup(func() { stop() })
	go runACP(ctx, client, in, out, io.Discard)
	p := &acpPeer{t: t, send: json.NewEncoder(peerIn), recv: bufio.NewReader(peerOut)}
	p.write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]int{"protocolVersion": 1}})
	p.until(1)
	return p
}

func (p *acpPeer) write(v any) {
	p.t.Helper()
	if err := p.send.Encode(v); err != nil {
		p.t.Fatal(err)
	}
}

// until reads frames until the response with id; it returns that response
// first, then the notifications that preceded it in order.
func (p *acpPeer) until(id int) [][]byte {
	p.t.Helper()
	var before [][]byte
	for {
		line, err := p.recv.ReadBytes('\n')
		if err != nil {
			p.t.Fatalf("waiting for response %d: %v", id, err)
		}
		var m struct {
			ID *int `json:"id"`
		}
		if json.Unmarshal(line, &m) == nil && m.ID != nil && *m.ID == id {
			return append([][]byte{line}, before...)
		}
		before = append(before, line)
	}
}

// Stop that arrives before the admission POST returns is applied to that same
// request ID once the POST returns, also when the admission outcome is
// unknown, and never causes a second admission.
func TestACPStopBeforeAdmissionAcknowledgment(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{{"admitted", http.StatusAccepted}, {"admission unknown", http.StatusServiceUnavailable}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			g := &acpFakeGateway{release: make(chan struct{}), admitted: tc.status}
			p, session := startACP(t, ctx, g.client(t))
			p.write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/prompt", "params": map[string]any{
				"sessionId": session, "prompt": []map[string]string{{"type": "text", "text": "slow"}}}})
			for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				g.mu.Lock()
				n := len(g.posts)
				g.mu.Unlock()
				if n == 1 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("admission POST never started")
				}
			}
			p.write(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]string{"sessionId": session}})
			// A request-form cancel is answered with an error (not dropped);
			// its reply also proves the notification above was read first.
			p.write(map[string]any{"jsonrpc": "2.0", "id": 9, "method": "session/cancel", "params": map[string]string{"sessionId": session}})
			if reply := p.until(9)[0]; !bytes.Contains(reply, []byte(`"error"`)) {
				t.Fatalf("request-form session/cancel: %s", reply)
			}
			close(g.release)
			response := p.until(3)[0]
			var res struct {
				Result struct{ StopReason string }
			}
			if json.Unmarshal(response, &res) != nil || res.Result.StopReason != "cancelled" {
				t.Fatalf("prompt response %s, want stopReason cancelled", response)
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if len(g.posts) != 1 || len(g.cancels) != 1 || g.cancels[0] != g.posts[0] {
				t.Fatalf("posts %q cancels %q: want one admission and one cancel of that exact ID", g.posts, g.cancels)
			}
		})
	}
}

// When the committed reply does not extend the streamed text, ACP labels the
// replacement and sends the full committed reply.
func TestACPCommittedReplyReplacesDivergentPreview(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	g := &acpFakeGateway{admitted: http.StatusAccepted, live: []map[string]any{
		{"state": "running", "attempt": 1, "text": "draft"},
		{"state": "done", "attempt": 1, "text": "final answer"},
	}}
	p, session := startACP(t, ctx, g.client(t))
	p.write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/prompt", "params": map[string]any{
		"sessionId": session, "prompt": []map[string]string{{"type": "text", "text": "q"}}}})
	frames := p.until(3)
	var texts []string
	for _, f := range frames[1:] {
		var n struct {
			Params struct {
				Update struct {
					Kind    string `json:"sessionUpdate"`
					Content struct{ Text string }
				}
			}
		}
		if json.Unmarshal(f, &n) == nil && n.Params.Update.Kind == "agent_message_chunk" {
			texts = append(texts, n.Params.Update.Content.Text)
		}
	}
	if len(texts) != 3 || texts[0] != "draft" || !strings.Contains(texts[1], "Committed reply replaces") || texts[2] != "final answer" {
		t.Fatalf("ACP text updates %q: want draft, replacement label, full committed reply", texts)
	}
	if !bytes.Contains(frames[0], []byte(`"stopReason":"end_turn"`)) {
		t.Fatalf("final response %s", frames[0])
	}
}

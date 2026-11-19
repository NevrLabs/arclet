package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"

	"github.com/NevrLabs/arclet/internal/engine"
	acp "github.com/coder/acp-go-sdk"
)

const (
	maxACPSessions   = 128
	maxACPFrameBytes = 128 * 1024 // Includes the newline.
	acpTurnMetaKey   = "arclet.dev/turn"
)

type acpTurnRef struct {
	Session acp.SessionId `json:"sessionId"`
	Request string        `json:"requestId"`
}

type acpPilot struct {
	ctx    context.Context
	client *http.Client
	conn   *acp.Connection

	// ponytail: serialize admission checks with terminal writes across sessions.
	// Shutdown never takes this lock: the peer may have stopped reading.
	replyMu     sync.Mutex
	mu          sync.Mutex
	initialized bool
	sessions    map[acp.SessionId]string // empty = idle; otherwise the active or unresolved request ID
}

func runACP(ctx context.Context, client *http.Client, in io.Reader, out, diagnostic io.Writer) error {
	life, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	// Follow only the fixed gateway route; a redirect must not resubmit a POST.
	gateway := *client
	gateway.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	pilot := acpPilot{ctx: life, client: &gateway, sessions: make(map[acp.SessionId]string)}
	ready := make(chan struct{})
	streams := &acpStreams{ctx: life, stop: stop, in: bufio.NewReaderSize(in, maxACPFrameBytes), out: out, ready: ready, pilot: &pilot}
	pilot.conn = acp.NewConnection(pilot.handle, streams, streams)
	// NewConnection starts reading immediately. Gate its first Read until the
	// connection is published and the SDK's raw-input diagnostics are disabled.
	pilot.conn.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	close(ready)
	select {
	case <-life.Done():
	case <-pilot.conn.Done():
	}
	// Stop admission before reading the outstanding IDs. Prompt registers an
	// ID under the same lock before making any HTTP call.
	cause := context.Cause(life)
	stop(nil)
	pilot.mu.Lock()
	defer pilot.mu.Unlock()
	for session, request := range pilot.sessions {
		if request != "" {
			fmt.Fprintf(diagnostic, "Check this turn with `arclet history %s %s`. Do not resend an unresolved prompt.\n", session, request)
		}
	}
	if ctx.Err() != nil || errors.Is(cause, io.EOF) {
		return nil
	}
	return cause
}

// The CLI owns the streams. EOF or shutdown ends the client wait, not durable
// work. The SDK ignores response-write errors, so surface stream failures here.
type acpStreams struct {
	ctx   context.Context
	stop  context.CancelCauseFunc
	in    *bufio.Reader
	out   io.Writer
	ready <-chan struct{}
	frame []byte
	pilot *acpPilot
}

func (s *acpStreams) Read(p []byte) (int, error) {
	<-s.ready
	if len(p) == 0 {
		return 0, nil
	}
	for len(s.frame) == 0 {
		if err := s.ctx.Err(); err != nil {
			return 0, err
		}
		line, err := s.in.ReadSlice('\n')
		switch {
		case errors.Is(err, bufio.ErrBufferFull) || len(line) > maxACPFrameBytes:
			err = errors.New("ACP frame exceeds 128 KiB")
		case err != nil && !errors.Is(err, io.EOF):
			err = errors.New("ACP input read failed")
		}
		if err != nil {
			s.stop(err)
			return 0, err
		}
		// v0.20 dispatches requests and notifications to the same callback.
		// Only pass request-only methods through with a usable response ID.
		var envelope struct {
			Version string          `json:"jsonrpc"`
			Method  string          `json:"method"`
			ID      json.RawMessage `json:"id"`
		}
		if json.Unmarshal(line, &envelope) != nil {
			continue
		}
		switch envelope.Method {
		case acp.AgentMethodInitialize, acp.AgentMethodSessionNew, acp.AgentMethodSessionPrompt:
			if len(envelope.ID) == 0 || envelope.Version != "2.0" || !strings.ContainsRune(`"-0123456789`, rune(envelope.ID[0])) {
				continue
			}
		}
		s.frame = line
	}
	n := copy(p, s.frame)
	s.frame = s.frame[n:]
	return n, nil
}

func (s *acpStreams) Write(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	// The pinned SDK writes one complete message per call and has no
	// response-written callback. Only a terminal reply carries this marker.
	var message struct {
		Result acp.PromptResponse `json:"result"`
	}
	var ref acpTurnRef
	terminal := json.Unmarshal(p, &message) == nil && message.Result.StopReason == acp.StopReasonEndTurn &&
		json.Unmarshal(message.Result.Meta[acpTurnMetaKey], &ref) == nil && ref.Request != ""
	if terminal {
		s.pilot.replyMu.Lock()
		defer s.pilot.replyMu.Unlock()
	}
	n, err := s.out.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	if err != nil {
		s.stop(errors.New("ACP output write failed"))
		return n, err
	}
	if terminal {
		s.pilot.mu.Lock()
		if s.pilot.sessions[ref.Session] == ref.Request {
			s.pilot.sessions[ref.Session] = ""
		}
		s.pilot.mu.Unlock()
	}
	return n, nil
}

func (a *acpPilot) handle(ctx context.Context, method string, params json.RawMessage) (any, *acp.RequestError) {
	switch method {
	case acp.AgentMethodInitialize, acp.AgentMethodSessionNew, acp.AgentMethodSessionPrompt:
	default:
		return nil, acp.NewMethodNotFound(method)
	}
	if ctx.Err() != nil || a.ctx.Err() != nil {
		return nil, acp.NewInvalidRequest("ACP connection or request ended")
	}
	a.mu.Lock()
	initialized := a.initialized
	a.mu.Unlock()
	if !initialized && method != acp.AgentMethodInitialize {
		return nil, acp.NewInvalidRequest("initialize first")
	}
	switch method {
	case acp.AgentMethodInitialize:
		var req acp.InitializeRequest
		if json.Unmarshal(params, &req) != nil || req.ProtocolVersion <= 0 {
			return nil, acp.NewInvalidParams("positive protocolVersion required")
		}
		a.mu.Lock()
		a.initialized = true
		a.mu.Unlock()
		return acp.InitializeResponse{ProtocolVersion: acp.ProtocolVersionNumber, AuthMethods: []acp.AuthMethod{}}, nil
	case acp.AgentMethodSessionNew:
		return a.newSession(params)
	default:
		return a.prompt(ctx, params)
	}
}

func (a *acpPilot) newSession(params json.RawMessage) (any, *acp.RequestError) {
	// Project only the fields we validate. Do not decode or retain the offered
	// MCP descriptors (including unknown transports), config, or directories.
	var req struct {
		Cwd          string           `json:"cwd"`
		SystemPrompt *json.RawMessage `json:"systemPrompt"`
	}
	if json.Unmarshal(params, &req) != nil || !filepath.IsAbs(req.Cwd) {
		return nil, acp.NewInvalidParams("absolute cwd required")
	}
	if req.SystemPrompt != nil {
		return nil, acp.NewInvalidParams("system prompt overrides are not supported")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// ponytail: cap lifetime sessions; add session/close if clients need reuse.
	if len(a.sessions) >= maxACPSessions {
		return nil, acp.NewInvalidRequest("ACP session limit reached")
	}
	id := acp.SessionId(newID())
	a.sessions[id] = ""
	return acp.NewSessionResponse{SessionId: id}, nil
}

func (a *acpPilot) prompt(ctx context.Context, params json.RawMessage) (any, *acp.RequestError) {
	var req acp.PromptRequest
	if json.Unmarshal(params, &req) != nil {
		return nil, acp.NewInvalidParams("expected a session ID and text prompt blocks")
	}
	var text strings.Builder
	for i, block := range req.Prompt {
		if block.Text == nil {
			return nil, acp.NewInvalidParams("only text prompt blocks are supported")
		}
		if i > 0 {
			text.WriteByte('\n')
		}
		if len(block.Text.Text) > engine.MaxPromptBytes-text.Len() {
			return nil, acp.NewInvalidParams("prompt exceeds the gateway limit")
		}
		text.WriteString(block.Text.Text)
	}
	prompt := text.String()
	if strings.TrimSpace(prompt) == "" || strings.ContainsRune(prompt, 0) {
		return nil, acp.NewInvalidParams("prompt must be nonempty text without NUL")
	}
	if engine.PromptKind(prompt) != engine.TurnKind {
		return nil, acp.NewInvalidParams("gateway commands are not supported")
	}

	work, stop := context.WithCancel(ctx)
	defer stop()
	unhook := context.AfterFunc(a.ctx, stop)
	defer unhook()
	request, refusal := a.reserveTurn(work, req.SessionId)
	if refusal != nil {
		return nil, refusal
	}

	base := "http://arclet/session/" + string(req.SessionId)
	var accepted turn
	if err := exchange(work, a.client, http.MethodPost, base, &turn{Request: request, Prompt: prompt}, &accepted); err != nil || accepted.Request != request || accepted.State != "accepted" {
		// ponytail: leave unresolved sessions blocked; use CLI history to
		// recover until ACP can reconcile by request ID. Never issue another POST.
		return nil, acpTurnError("Turn admission unknown; do not resend", req.SessionId, request)
	}
	result, err := waitTurn(work, a.client, base, request)
	if err != nil || result.Request != request {
		return nil, acpTurnError("Turn result unconfirmed; do not resend", req.SessionId, request)
	}
	if result.State != "done" || result.Error != "" {
		// Keep the recovery ID if the only result would be an RPC error
		// whose delivery the SDK does not acknowledge.
		return nil, acpTurnError("Turn failed; check history before continuing", req.SessionId, request)
	}
	// The SDK writes synchronously before sending the handler's prompt response.
	if err := a.conn.SendNotification(work, acp.ClientMethodSessionUpdate, acp.SessionNotification{
		SessionId: req.SessionId,
		Update:    acp.UpdateAgentMessageText(result.Text),
	}); err != nil {
		return nil, acpTurnError("Turn committed but its reply could not be delivered", req.SessionId, request)
	}
	ref, err := json.Marshal(acpTurnRef{Session: req.SessionId, Request: request})
	if err != nil {
		return nil, acpTurnError("Turn committed but its reply could not be encoded", req.SessionId, request)
	}
	return acp.PromptResponse{
		StopReason: acp.StopReasonEndTurn,
		Meta:       acp.Meta{acpTurnMetaKey: ref},
	}, nil
}

func (a *acpPilot) reserveTurn(ctx context.Context, session acp.SessionId) (string, *acp.RequestError) {
	a.replyMu.Lock()
	defer a.replyMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	pending, ok := a.sessions[session]
	if !ok {
		return "", acp.NewInvalidParams("unknown ACP session")
	}
	if pending != "" {
		return "", acpTurnError("Session has an active or unresolved turn", session, pending)
	}
	if ctx.Err() != nil || a.ctx.Err() != nil {
		return "", acp.NewInvalidRequest("ACP connection or request ended")
	}
	request := newID()
	a.sessions[session] = request
	return request, nil
}

func acpTurnError(message string, session acp.SessionId, request string) *acp.RequestError {
	return acp.NewRequestError(-32603, message+" (request "+request+")", map[string]string{
		"sessionId": string(session),
		"requestId": request,
	})
}

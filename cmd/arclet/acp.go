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
	"unicode/utf8"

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
	sessions    map[acp.SessionId]*acpSession
}

type acpSession struct {
	request  string // empty = idle; otherwise active or unresolved
	arrival  uint64 // wire order of the last reserved prompt
	received uint64 // most recent prompt frame, possibly not dispatched yet
	stopAt   uint64 // wire order of the specific prompt that Stop targeted
	posted   <-chan struct{}
	stopped  <-chan acpStopResult
}

type acpStopResult struct {
	turn turn
	err  error
}

func runACP(ctx context.Context, client *http.Client, in io.Reader, out, diagnostic io.Writer) error {
	life, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	// Follow only the fixed gateway route; a redirect must not resubmit a POST.
	gateway := *client
	gateway.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	pilot := acpPilot{ctx: life, client: &gateway, sessions: make(map[acp.SessionId]*acpSession)}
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
	for session, state := range pilot.sessions {
		if request := state.request; request != "" {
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
	ctx     context.Context
	stop    context.CancelCauseFunc
	in      *bufio.Reader
	out     io.Writer
	ready   <-chan struct{}
	frame   []byte
	arrival uint64
	pilot   *acpPilot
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
			Params  json.RawMessage `json:"params"`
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
		switch envelope.Method {
		case acp.AgentMethodSessionCancel:
			// Capture the exact target at ingress, not when an SDK handler
			// happens to run. A delayed notification must not Stop the next prompt.
			if len(envelope.ID) == 0 {
				if envelope.Version == "2.0" {
					s.pilot.markStop(envelope.Params)
				}
				continue // ACP session/cancel is a notification.
			}
			// The request form falls through so the SDK answers it with an
			// error instead of leaving the client waiting.
		case acp.AgentMethodSessionPrompt:
			var params struct {
				SessionID acp.SessionId   `json:"sessionId"`
				Prompt    json.RawMessage `json:"prompt"`
				Arrival   uint64          `json:"_arcletArrival"`
			}
			if json.Unmarshal(envelope.Params, &params) != nil {
				envelope.Params = nil
				line, _ = json.Marshal(envelope)
				line = append(line, '\n')
				break
			}
			s.arrival++
			params.Arrival = s.arrival // server-owned; never trust the wire value
			s.pilot.mu.Lock()
			if state := s.pilot.sessions[params.SessionID]; state != nil {
				state.received = s.arrival
			}
			s.pilot.mu.Unlock()
			envelope.Params, _ = json.Marshal(params)
			line, _ = json.Marshal(envelope)
			line = append(line, '\n')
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
	terminal := json.Unmarshal(p, &message) == nil && (message.Result.StopReason == acp.StopReasonEndTurn || message.Result.StopReason == acp.StopReasonCancelled) &&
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
		if state := s.pilot.sessions[ref.Session]; state != nil && state.request == ref.Request {
			state.request, state.posted, state.stopped = "", nil, nil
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
	a.sessions[id] = &acpSession{}
	return acp.NewSessionResponse{SessionId: id}, nil
}

func (a *acpPilot) prompt(ctx context.Context, params json.RawMessage) (any, *acp.RequestError) {
	var req acp.PromptRequest
	var ingress struct {
		Arrival uint64 `json:"_arcletArrival"`
	}
	if json.Unmarshal(params, &req) != nil || json.Unmarshal(params, &ingress) != nil || ingress.Arrival == 0 {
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
	posted := make(chan struct{})
	request, refusal := a.reserveTurn(work, req.SessionId, ingress.Arrival, posted)
	if refusal != nil {
		return nil, refusal
	}

	base := "http://arclet/session/" + string(req.SessionId)
	var accepted turn
	admitErr := exchange(work, a.client, http.MethodPost, base, &turn{Request: request, Prompt: prompt}, &accepted)
	close(posted)
	if admitErr != nil || accepted.Request != request || accepted.State != "accepted" {
		// An explicit Stop can reconcile the exact ID, not admit another one.
		if a.stopResult(req.SessionId) == nil {
			return nil, acpTurnError("Turn admission unknown; do not resend", req.SessionId, request)
		}
	}
	result, err := a.stream(work, req.SessionId, base, request)
	if err != nil {
		return nil, acpTurnError("Turn result unconfirmed; do not resend", req.SessionId, request)
	}
	reason := acp.StopReasonEndTurn
	if result.State == "cancelled" {
		reason = acp.StopReasonCancelled
	} else if result.State != "done" || result.Error != "" {
		// Keep the recovery ID if the only result would be an RPC error
		// whose delivery the SDK does not acknowledge.
		return nil, acpTurnError("Turn failed; check history before continuing", req.SessionId, request)
	}
	ref, err := json.Marshal(acpTurnRef{Session: req.SessionId, Request: request})
	if err != nil {
		return nil, acpTurnError("Turn committed but its reply could not be encoded", req.SessionId, request)
	}
	return acp.PromptResponse{
		StopReason: reason,
		Meta:       acp.Meta{acpTurnMetaKey: ref},
	}, nil
}

func (a *acpPilot) markStop(params json.RawMessage) {
	var req acp.CancelNotification
	if json.Unmarshal(params, &req) != nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if state := a.sessions[req.SessionId]; a.initialized && state != nil {
		if state.request != "" {
			a.startStop(req.SessionId, state)
		}
		// A newer prompt frame may not have been reserved yet: either its
		// handler has not run, or the previous terminal reply is still being
		// written. Stop targets that newest prompt when it is reserved.
		if state.received > state.arrival {
			state.stopAt = state.received
		}
	}
}

// startStop is called with mu held. Use the exact reservation, independently
// of ACP stdout and only after its admission POST has returned.
func (a *acpPilot) startStop(session acp.SessionId, state *acpSession) {
	if state.stopped != nil {
		return
	}
	result := make(chan acpStopResult, 1)
	state.stopped = result
	posted, request := state.posted, state.request
	go func() {
		select {
		case <-posted:
			base := "http://arclet/session/" + string(session)
			t, err := cancelTurn(a.ctx, a.client, base, request)
			result <- acpStopResult{t, err}
		case <-a.ctx.Done():
		}
	}()
}

func (a *acpPilot) stopResult(session acp.SessionId) <-chan acpStopResult {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[session].stopped
}

func (a *acpPilot) stream(ctx context.Context, session acp.SessionId, base, request string) (turn, error) {
	update := func(u acp.SessionUpdate) error {
		return a.conn.SendNotification(ctx, acp.ClientMethodSessionUpdate, acp.SessionNotification{SessionId: session, Update: u})
	}
	var cursor liveCursor
	for {
		var live liveTurn
		var err error
		if stopped := a.stopResult(session); stopped != nil {
			select {
			case result := <-stopped:
				live.turn, err = result.turn, result.err
				live.Attempt = cursor.attempt
			case <-ctx.Done():
				return turn{}, ctx.Err()
			}
		} else {
			live, err = pollLive(ctx, a.client, base, request, cursor)
		}
		if err != nil {
			return turn{}, err
		}
		delta, reset := cursor.update(live)
		if reset && live.State != "cancelled" {
			if err := update(acp.UpdateAgentThoughtText("Arclet retried the turn. Earlier text was provisional; waiting for the committed reply.")); err != nil {
				return turn{}, err
			}
		}
		if live.terminal() {
			if live.State == "done" && live.Error == "" {
				// ACP cannot retract text. A matching prefix is sent only once;
				// a divergent answer is a separate, explicitly labelled reply.
				tail, same := strings.CutPrefix(live.Text, cursor.text)
				if !same {
					if err := update(acp.UpdateAgentMessageText("\n\n[Committed reply replaces the provisional text above]\n")); err != nil {
						return turn{}, err
					}
				}
				if err := acpTextChunks(tail, func(chunk string) error { return update(acp.UpdateAgentMessageText(chunk)) }); err != nil {
					return turn{}, err
				}
			}
			return live.turn, nil
		}
		if delta != "" {
			if err := update(acp.UpdateAgentMessageText(delta)); err != nil {
				return turn{}, err
			}
		}
		if err := waitLivePoll(ctx); err != nil {
			return turn{}, err
		}
	}
}

// Keep outbound frames below the same 128 KiB cap even with JSON escaping.
func acpTextChunks(text string, send func(string) error) error {
	for text != "" {
		i := min(len(text), 4096)
		for i < len(text) && i > 0 && !utf8.RuneStart(text[i]) {
			i--
		}
		if i == 0 { // invalid UTF-8 prefix; never loop on an empty chunk
			i = min(len(text), 4096)
		}
		if err := send(text[:i]); err != nil {
			return err
		}
		text = text[i:]
	}
	return nil
}

func (a *acpPilot) reserveTurn(ctx context.Context, session acp.SessionId, arrival uint64, posted <-chan struct{}) (string, *acp.RequestError) {
	a.replyMu.Lock()
	defer a.replyMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	state := a.sessions[session]
	if state == nil {
		return "", acp.NewInvalidParams("unknown ACP session")
	}
	if state.request != "" {
		return "", acpTurnError("Session has an active or unresolved turn", session, state.request)
	}
	if arrival <= state.arrival {
		return "", acp.NewInvalidRequest("ACP prompt arrived before the last admitted prompt")
	}
	if ctx.Err() != nil || a.ctx.Err() != nil {
		return "", acp.NewInvalidRequest("ACP connection or request ended")
	}
	request := newID()
	state.request, state.arrival, state.posted, state.stopped = request, arrival, posted, nil
	if state.stopAt == arrival {
		a.startStop(session, state)
	}
	return request, nil
}

func acpTurnError(message string, session acp.SessionId, request string) *acp.RequestError {
	return acp.NewRequestError(-32603, message+" (request "+request+")", map[string]string{
		"sessionId": string(session),
		"requestId": request,
	})
}

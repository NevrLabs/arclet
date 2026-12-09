package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/memory"
	"github.com/NevrLabs/arclet/internal/workspace"
	acp "github.com/coder/acp-go-sdk"
)

const (
	maxACPSessions   = 128
	maxACPFrameBytes = 128 * 1024 // Includes the newline.
	acpTurnMetaKey   = "arclet.dev/turn"
	acpLoadMetaKey   = "arclet.dev/loadedSession"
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
	inputHint   inputCapabilities
	modelPicker bool
	sessions    map[acp.SessionId]*acpSession
	cleanup     sync.WaitGroup // Add only under mu while the connection is live
	relaying    bool
	mcpSend     *acpMCPSend // stays occupied until the SDK send actually returns
	permission  *acpPermission
}

type acpSession struct {
	loading           bool // open or replay in progress, until the response is written
	modeWriting       bool
	modeUnknown       bool
	request           string // empty = no active or unresolved turn
	arrival           uint64 // wire order of the last reserved prompt
	received          uint64 // most recent prompt frame, possibly not dispatched yet
	stopAt            uint64 // wire order of the specific prompt that Stop targeted
	posted            <-chan struct{}
	refused           bool // confirmed typed admission refusal for this reservation
	stopped           <-chan acpStopResult
	created           bool   // session/new on this pipe, never a history-only load
	title             string // first admitted prompt, announced after the first committed reply
	titled            bool   // the title was announced, or replayed from history
	recoveredApproval bool   // this exact loaded request had a validated workspace review
	stopApproval      context.CancelFunc
	editorOffered     bool // usable only after loading clears on the open response write
	editorToken       string
	stopEditor        context.CancelFunc
	plan              string // last plan displayed on this ACP session
	contextEvent      int64  // highest context receipt emitted on this ACP stream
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
	cause := context.Cause(life)
	stop(nil)
	pilot.closeConnection(diagnostic)
	if ctx.Err() != nil || errors.Is(cause, io.EOF) {
		return nil
	}
	return cause
}

// The connection is already cancelled. Snapshot under mu, never replyMu:
// the peer can have a terminal write blocked on stdout.
func (a *acpPilot) closeConnection(diagnostic io.Writer) {
	type pending struct {
		acpTurnRef
		token string
	}
	a.mu.Lock()
	var turns []pending
	for session, state := range a.sessions {
		state.editorOffered = false
		if state.stopEditor != nil {
			state.stopEditor()
		}
		if state.request != "" {
			p := pending{acpTurnRef: acpTurnRef{Session: session, Request: state.request}}
			if state.stopped == nil {
				p.token = state.editorToken
			}
			turns = append(turns, p)
		}
		state.editorToken = ""
	}
	a.mu.Unlock()

	// ponytail: one shared second for serial best-effort revokes; a stalled
	// socket can exhaust it, in which case remaining entries expire in place.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), time.Second)
	for _, p := range turns {
		if p.token == "" || ctx.Err() != nil {
			continue
		}
		a.revokeEditor(ctx, p.acpTurnRef, p.token)
	}
	cancel()
	a.cleanup.Wait()
	for _, p := range turns {
		fmt.Fprintf(diagnostic, "Check this turn with `arclet history %s %s`. Do not resend an unresolved prompt.\n", p.Session, p.Request)
	}
}

func (a *acpPilot) revokeEditor(ctx context.Context, ref acpTurnRef, token string) {
	endpoint := "http://arclet/session/" + string(ref.Session) + "/" + ref.Request + "/editor/revoke"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return
	}
	req.Header.Set(editorTokenHeader, token)
	a.mu.Lock()
	state := a.sessions[ref.Session]
	current := state != nil && state.request == ref.Request && state.stopped == nil
	a.mu.Unlock()
	if current && ctx.Err() == nil {
		if resp, err := a.client.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}
}

// Forget custody once, with independent cleanup only for unconfirmed delivery.
func (a *acpPilot) disableEditor(ref acpTurnRef, token string, revoke bool) {
	a.mu.Lock()
	state := a.sessions[ref.Session]
	if token == "" || a.ctx.Err() != nil || state == nil || state.request != ref.Request || state.editorToken != token || state.stopped != nil {
		a.mu.Unlock()
		return
	}
	state.stopEditor()
	state.editorToken, state.stopEditor = "", nil
	if revoke {
		a.cleanup.Add(1)
	}
	a.mu.Unlock()
	if revoke {
		defer a.cleanup.Done()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), time.Second)
		defer cancel()
		a.revokeEditor(ctx, ref, token)
	}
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
		case errors.Is(err, io.EOF) && len(line) != 0:
			err = errors.New("partial ACP frame")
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
		if !utf8.Valid(line) || !json.Valid(line) || !bytes.HasPrefix(bytes.TrimSpace(line), []byte("{")) {
			err := errors.New("invalid ACP frame")
			s.stop(err)
			return 0, err
		}
		if !uniqueEditorFields(line) || json.Unmarshal(line, &envelope) != nil {
			continue
		}
		if envelope.Method == "" {
			if reply := s.pilot.matchPermissionReply(line); reply != nil {
				line = reply
			} else if len(envelope.ID) == 0 || envelope.ID[0] == '"' || !s.pilot.matchMCPReply(line) {
				// Workspace permission IDs are strings; SDK/MCP IDs are numeric.
				continue
			}
		}
		switch envelope.Method {
		case acp.AgentMethodInitialize, acp.AgentMethodSessionNew, acp.AgentMethodSessionLoad, acp.AgentMethodSessionList, acp.AgentMethodSessionPrompt, acp.AgentMethodSessionSetConfigOption:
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
				Strict    bool            `json:"_arcletStrict"`
			}
			if json.Unmarshal(envelope.Params, &params) != nil {
				envelope.Params = nil
				line, _ = json.Marshal(envelope)
				line = append(line, '\n')
				break
			}
			fields, ok := engine.InputFields(envelope.Params)
			params.Strict = ok && fields["sessionId"] != nil && fields["prompt"] != nil &&
				(len(fields) == 2 || len(fields) == 3 && fields["_meta"] != nil)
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
	// response-written callback. Only our responses carry these markers.
	var message struct {
		Version string            `json:"jsonrpc"`
		Method  string            `json:"method,omitempty"`
		ID      json.RawMessage   `json:"id,omitempty"`
		Params  json.RawMessage   `json:"params,omitempty"`
		Result  json.RawMessage   `json:"result,omitempty"`
		Error   *acp.RequestError `json:"error,omitempty"`
	}
	if json.Unmarshal(p, &message) != nil {
		err := errors.New("invalid ACP output frame")
		s.stop(err)
		return 0, err
	}
	// The SDK serializes Write calls. Only our scoped permission withdrawal
	// is forwarded; the SDK's generic cancellation notifications are not.
	if len(p) > maxACPFrameBytes && message.Method == acp.ClientMethodSessionUpdate {
		return 0, errors.New("ACP update exceeds 128 KiB")
	}
	if message.Method == acp.ProtocolMethodCancelRequest && !s.pilot.permissionWithdrawal(message.Params) {
		return len(p), nil
	}
	if strings.HasPrefix(message.Method, "mcp/") &&
		(len(p) > maxACPFrameBytes || !s.pilot.beginMCPWrite(message.Method, message.Params, message.ID)) {
		return 0, errors.New("ACP MCP frame refused")
	}
	wire := p
	if message.Method == acp.ClientMethodSessionRequestPermission {
		if len(p) > maxACPFrameBytes {
			return 0, errors.New("ACP permission frame refused")
		}
		id := s.pilot.beginPermissionWrite(message.Params, message.ID)
		if id == "" {
			return 0, errors.New("ACP permission frame refused")
		}
		if id != string(message.ID) {
			message.ID = json.RawMessage(id)
			wire, _ = json.Marshal(message)
			wire = append(wire, '\n')
			if len(wire) > maxACPFrameBytes {
				return 0, errors.New("ACP permission frame refused")
			}
		}
	}
	var ref acpTurnRef
	var loaded acp.SessionId
	var result acp.PromptResponse
	decoded := json.Unmarshal(message.Result, &result) == nil
	terminal := decoded && (result.StopReason == acp.StopReasonEndTurn || result.StopReason == acp.StopReasonCancelled) &&
		json.Unmarshal(result.Meta[acpTurnMetaKey], &ref) == nil && ref.Request != ""
	load := decoded && json.Unmarshal(result.Meta[acpLoadMetaKey], &loaded) == nil && loaded != ""
	refused := false
	if message.Error != nil && message.Error.Code == -32602 {
		var data acpInputRefusal
		if json.Unmarshal(message.Error.Data, &data) == nil && data.Request != "" {
			_, modelRefused := modelRefusalForCode(data.Code)
			if modelRefused || inputRefusalStatus(data.Reason) != 0 {
				ref, refused = data.acpTurnRef, true
			}
		}
	}
	var modeSession acp.SessionId
	modeData := result.Meta
	if message.Error != nil {
		_ = json.Unmarshal(message.Error.Data, &modeData)
	}
	modeReply := json.Unmarshal(modeData[modeReplyKey], &modeSession) == nil && modeSession != ""
	if terminal || refused || load || modeReply {
		s.pilot.replyMu.Lock()
		defer s.pilot.replyMu.Unlock()
	}
	n, err := s.out.Write(wire)
	if err == nil && n != len(wire) {
		err = io.ErrShortWrite
	}
	if err != nil {
		s.stop(errors.New("ACP output write failed"))
		return min(n, len(p)), err
	}
	if message.Method == acp.ClientMethodSessionRequestPermission {
		s.pilot.mu.Lock()
		s.pilot.permission.sent = true // The sender is still inside this Write.
		s.pilot.mu.Unlock()
	}
	if terminal || refused || load || modeReply {
		s.pilot.mu.Lock()
		if modeReply {
			if state := s.pilot.sessions[modeSession]; state != nil {
				state.modeWriting = false
			}
		} else if terminal || refused {
			if state := s.pilot.sessions[ref.Session]; state != nil && state.request == ref.Request && (!refused || state.refused) {
				state.request, state.posted, state.stopped, state.stopEditor, state.editorToken = "", nil, nil, nil, ""
			}
		} else if state := s.pilot.sessions[loaded]; state != nil && state.loading {
			state.loading = false
			if !state.created && state.request != "" && s.ctx.Err() == nil {
				go s.pilot.recoverApproval(acpTurnRef{Session: loaded, Request: state.request})
			}
		}
		s.pilot.mu.Unlock()
	}
	return len(p), nil
}

func (a *acpPilot) handle(ctx context.Context, method string, params json.RawMessage) (any, *acp.RequestError) {
	switch method {
	case acp.AgentMethodInitialize, acp.AgentMethodSessionNew, acp.AgentMethodSessionLoad, acp.AgentMethodSessionList, acp.AgentMethodSessionPrompt, acp.AgentMethodSessionSetConfigOption:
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
		hint, picker := a.readInputHint(ctx)
		a.mu.Lock()
		a.initialized, a.inputHint, a.modelPicker = true, hint, picker
		a.mu.Unlock()
		return acp.InitializeResponse{
			ProtocolVersion: acp.ProtocolVersionNumber,
			AuthMethods:     []acp.AuthMethod{},
			AgentCapabilities: acp.AgentCapabilities{
				LoadSession:         true,
				PromptCapabilities:  acp.PromptCapabilities{Image: hint.Image, EmbeddedContext: hint.TextFile},
				McpCapabilities:     acp.McpCapabilities{Acp: true},
				SessionCapabilities: acp.SessionCapabilities{List: &acp.SessionListCapabilities{}},
			},
		}, nil
	case acp.AgentMethodSessionNew:
		return a.newSession(ctx, params)
	case acp.AgentMethodSessionSetConfigOption:
		return a.setSessionConfig(ctx, params)
	case acp.AgentMethodSessionLoad:
		return a.loadSession(ctx, params)
	case acp.AgentMethodSessionList:
		return a.listSessions(ctx, params)
	default:
		return a.prompt(ctx, params)
	}
}

const skillConfigID = "arclet_skill"

func acpSkillConfig(v skillView) []acp.SessionConfigOption {
	choices := acp.SessionConfigSelectOptionsUngrouped{
		{Value: "inherit", Name: "Inherit"},
		{Value: "off", Name: "Off"},
	}
	for _, s := range v.Skills {
		choice := acp.SessionConfigSelectOption{Value: acp.SessionConfigValueId("skill:" + s.Name), Name: s.Name}
		if s.Description != "" {
			choice.Description = &s.Description
		}
		choices = append(choices, choice)
	}
	if name, named := strings.CutPrefix(v.Value, "skill:"); named && v.Status == skillStale {
		choices = append(choices, acp.SessionConfigSelectOption{Value: acp.SessionConfigValueId(v.Value), Name: name, Description: &v.Status})
	}
	config := &acp.SessionConfigOptionSelect{
		Id: skillConfigID, Name: "Skill", Type: "select", CurrentValue: acp.SessionConfigValueId(v.Value),
		Options: acp.SessionConfigSelectOptions{Ungrouped: &choices},
	}
	if v.CatalogError != "" {
		description := "Skill catalog unavailable (" + v.CatalogError + ")"
		config.Description = &description
	}
	return []acp.SessionConfigOption{{Select: config}}
}

func (a *acpPilot) readSkillConfig(ctx context.Context, session string) []acp.SessionConfigOption {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	v, err := skillGateway(ctx, a.client, session, nil)
	if err != nil {
		v.CatalogError = skillUnavailable
		if errors.Is(err, gatewayStatus(http.StatusUnprocessableEntity)) {
			v.CatalogError = skillCatalogCap
		}
	}
	if v.Value == "" {
		v.Value = "inherit"
	}
	return acpSkillConfig(v)
}

const modelConfigID = "model"
const reasoningConfigID = "arclet_reasoning"

func acpModelConfig(v modelView) acp.SessionConfigOption {
	choices := acp.SessionConfigSelectOptionsUngrouped{{Value: "inherit", Name: "Inherit"}}
	for _, p := range v.Providers {
		for _, m := range p.Models {
			choices = append(choices, acp.SessionConfigSelectOption{
				Value: acp.SessionConfigValueId((modelPair{p.ID, m.ID}).value()), Name: p.ID + " / " + m.Label,
			})
		}
	}
	current := acp.SessionConfigValueId("inherit")
	if v.Saved != nil {
		current = acp.SessionConfigValueId(v.Saved.value())
		if v.Status == "unavailable" {
			choices = append(choices, acp.SessionConfigSelectOption{Value: current, Name: v.Saved.Provider + " / " + v.Saved.Model + " (unavailable)"})
		}
	}
	return acp.SessionConfigOption{Select: &acp.SessionConfigOptionSelect{
		Id: modelConfigID, Name: "Model", Type: "select", CurrentValue: current,
		Category: acp.Ptr(acp.SessionConfigOptionCategoryModel), Options: acp.SessionConfigSelectOptions{Ungrouped: &choices},
	}}
}

func acpReasoningConfig(view modelView) *acp.SessionConfigOption {
	if view.Effective == nil {
		return nil
	}
	entry := view.Entry(*view.Effective)
	if entry.Reasoning == nil {
		return nil
	}
	choices := acp.SessionConfigSelectOptionsUngrouped{
		{Value: "default", Name: "Default"},
	}
	current := acp.SessionConfigValueId("default")
	listed := false
	for _, effort := range entry.Reasoning.Efforts {
		choices = append(choices, acp.SessionConfigSelectOption{Value: acp.SessionConfigValueId(effort), Name: effort})
		listed = listed || view.ReasoningEffort == effort
	}
	if view.ReasoningEffort != "" {
		current = acp.SessionConfigValueId(view.ReasoningEffort)
		if !listed {
			choices = append(choices, acp.SessionConfigSelectOption{
				Value: acp.SessionConfigValueId(view.ReasoningEffort),
				Name:  view.ReasoningEffort + " (unavailable)",
			})
		}
	}
	description := "applies from the next prompt; changing the model resets it to the provider default"
	return &acp.SessionConfigOption{Select: &acp.SessionConfigOptionSelect{
		Id: reasoningConfigID, Name: "Reasoning", Type: "select", CurrentValue: current,
		Category: acp.Ptr(acp.SessionConfigOptionCategoryThoughtLevel), Options: acp.SessionConfigSelectOptions{Ungrouped: &choices},
		Description: &description,
	}}
}

// Supply the view returned by a successful write instead of reading it again.
func modelOrReasoningError(err error, badRequest, unconfirmed string) *acp.RequestError {
	var refusal modelRefusal
	if errors.As(err, &refusal) {
		return acp.NewRequestError(-32602, refusal.Message, map[string]string{"code": refusal.Code})
	}
	if errors.Is(err, gatewayStatus(http.StatusBadRequest)) {
		return acp.NewInvalidParams(badRequest)
	}
	return acp.NewInternalError(unconfirmed)
}


func (a *acpPilot) sessionConfig(ctx context.Context, session string, skill []acp.SessionConfigOption, model *modelView, mode string) ([]acp.SessionConfigOption, *acp.RequestError) {
	if mode == "" {
		var err error
		mode, err = a.approvalMode(ctx, session, "")
		if errors.Is(err, gatewayStatus(http.StatusNotFound)) {
			return nil, acp.NewRequestError(-32002, "Resource not found", nil)
		}
		if err != nil {
			return nil, acp.NewInternalError("Approval mode unavailable")
		}
	}
	if skill == nil {
		skill = a.readSkillConfig(ctx, session)
	}
	a.mu.Lock()
	named := a.modelPicker
	a.mu.Unlock()
	if !named {
		return append(skill, acpModeConfig(mode)), nil
	}
	if model == nil {
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		v, err := modelGateway(ctx, a.client, session, nil)
		if errors.Is(err, gatewayStatus(http.StatusNotFound)) && session != "" {
			return nil, acp.NewRequestError(-32002, "Resource not found", nil)
		}
		if err != nil {
			return nil, acp.NewInternalError("Model selection unavailable")
		}
		model = &v
	}
	config := append(skill, acpModelConfig(*model))
	if reasoning := acpReasoningConfig(*model); reasoning != nil {
		config = append(config, *reasoning)
	}
	return append(config, acpModeConfig(mode)), nil
}

func (a *acpPilot) setSessionConfig(ctx context.Context, params json.RawMessage) (any, *acp.RequestError) {
	fields, ok := engine.InputFields(params)
	var session, option, value string
	if !ok || len(fields) != 3 || !engine.InputString(fields["sessionId"], &session) || !validID(session) ||
		!engine.InputString(fields["configId"], &option) || !engine.InputString(fields["value"], &value) {
		return nil, acp.NewInvalidParams("Expected sessionId, configId, and a valid skill value")
	}
	if option == "mode" {
		return a.setApprovalMode(ctx, acp.SessionId(session), value)
	}
	a.replyMu.Lock()
	a.mu.Lock()
	state := a.sessions[acp.SessionId(session)]
	loading := state != nil && state.loading
	modelOption := a.modelPicker && option == modelConfigID
	reasoningOption := option == reasoningConfigID
	named := a.modelPicker
	a.mu.Unlock()
	a.replyMu.Unlock()
	if state == nil || !modelOption && !reasoningOption && option != skillConfigID {
		return nil, acp.NewRequestError(-32002, "Resource not found", nil)
	}
	if !modelOption && !reasoningOption && !skillValueOK(value) {
		return nil, acp.NewInvalidParams("Expected sessionId, configId, and a valid skill value")
	}
	if loading {
		return nil, acp.NewInvalidRequest("Session history has not finished loading")
	}
	var model *modelView
	var skill []acp.SessionConfigOption
	modelError := func(err error, badRequest string) *acp.RequestError { // used by the model arm only
		return modelOrReasoningError(err, badRequest, "Model change unconfirmed; read back before retrying")
	}
	reasoningError := func(err error, badRequest string) *acp.RequestError {
		return modelOrReasoningError(err, badRequest, "Reasoning change unconfirmed; read back before retrying")
	}
	if reasoningOption {
		if !named {
			if value != "default" {
				return nil, acp.NewRequestError(-32602, engine.ErrReasoningUnsupported.Error(), map[string]string{"code": "reasoning_unsupported"})
			}
		} else {
			v, err := modelGateway(ctx, a.client, session, &modelUpdate{ReasoningEffort: value})
			if err != nil {
				return nil, reasoningError(err, "Reasoning selection refused")
			}
			model = &v
		}
	} else if modelOption {
		update := modelUpdate{Inherit: value == "inherit"}
		if !update.Inherit {
			provider, id, split := strings.Cut(value, ":")
			if !split || !(modelPair{provider, id}).valid() {
				return nil, acp.NewInvalidParams("Expected inherit or provider:model")
			}
			update.Provider, update.Model = provider, id
		}
		v, err := modelGateway(ctx, a.client, session, &update)
		if update.Inherit && errors.Is(err, gatewayStatus(http.StatusNotFound)) {
			// A new ACP session has no gateway row until the first set or prompt.
			v, err = modelGateway(ctx, a.client, "", nil)
		}
		if err != nil {
			return nil, modelError(err, "Model selection refused")
		}
		model = &v
	} else {
		v, err := skillGateway(ctx, a.client, session, &skillUpdate{Value: value})
		if err != nil {
			if errors.Is(err, gatewayStatus(http.StatusBadRequest)) || errors.Is(err, gatewayStatus(http.StatusNotFound)) ||
				errors.Is(err, gatewayStatus(http.StatusUnprocessableEntity)) {
				return nil, acp.NewInvalidParams("Skill selection refused")
			}
			return nil, acp.NewInternalError("Skill change unconfirmed; read back before retrying")
		}
		skill = acpSkillConfig(v)
	}
	config, err := a.sessionConfig(ctx, session, skill, model, "")
	if err != nil {
		return nil, err
	}
	return acp.SetSessionConfigOptionResponse{ConfigOptions: config}, nil
}

func (a *acpPilot) readInputHint(ctx context.Context) (inputCapabilities, bool) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://arclet/model/input-capabilities", nil)
	if err != nil {
		return inputCapabilities{}, false
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return inputCapabilities{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return inputCapabilities{}, false
	}
	fields, ok := readInputReply(resp.Body)
	var hint inputCapabilities
	if !ok || len(fields) != 2 || !inputBool(fields["image"], &hint.Image) || !inputBool(fields["text_file"], &hint.TextFile) {
		return inputCapabilities{}, false
	}
	return hint, resp.Header.Get(modelPickerHeader) == "1"
}

func readInputReply(r io.Reader) (map[string]json.RawMessage, bool) {
	const limit = 1024
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || len(body) > limit {
		return nil, false
	}
	return engine.InputFields(body)
}

// Retain only whether this connection supplied the one pinned ACP offer.
// Ignore other transports; never keep their config or credentials.
func editorOffer(params, rawOffers json.RawMessage) bool {
	var servers []json.RawMessage
	if json.Unmarshal(rawOffers, &servers) != nil || len(servers) == 0 || !uniqueEditorFields(params) {
		return false
	}
	found := false
	for _, raw := range servers {
		var fields map[string]json.RawMessage
		if !uniqueEditorFields(raw) || json.Unmarshal(raw, &fields) != nil {
			return false
		}
		var transport string
		if json.Unmarshal(fields["type"], &transport) != nil || transport != "acp" {
			continue
		}
		var name, id string
		if found || len(fields) != 3 || json.Unmarshal(fields["name"], &name) != nil ||
			json.Unmarshal(fields["serverId"], &id) != nil || name != "t3-code" || id != "t3-code" {
			return false
		}
		found = true
	}
	return found
}

func (a *acpPilot) newSession(ctx context.Context, params json.RawMessage) (any, *acp.RequestError) {
	var req struct {
		Cwd          string           `json:"cwd"`
		SystemPrompt *json.RawMessage `json:"systemPrompt"`
		MCPServers   json.RawMessage  `json:"mcpServers"`
	}
	if json.Unmarshal(params, &req) != nil || !filepath.IsAbs(req.Cwd) {
		return nil, acp.NewInvalidParams("absolute cwd required")
	}
	if req.SystemPrompt != nil {
		return nil, acp.NewInvalidParams("system prompt overrides are not supported")
	}
	a.mu.Lock()
	// ponytail: cap lifetime sessions; add session/close if clients need reuse.
	if len(a.sessions) >= maxACPSessions {
		a.mu.Unlock()
		return nil, acp.NewInvalidRequest("ACP session limit reached")
	}
	id := acp.SessionId(newID())
	offered := editorOffer(params, req.MCPServers)
	state := &acpSession{loading: true, editorOffered: offered}
	a.sessions[id] = state
	a.mu.Unlock()
	meta, refusal := a.workspace(ctx, id, req.Cwd, false)
	var config []acp.SessionConfigOption
	if refusal == nil {
		config, refusal = a.sessionConfig(ctx, string(id), nil, nil, "")
	}
	a.mu.Lock()
	if refusal != nil {
		delete(a.sessions, id)
		a.mu.Unlock()
		return nil, refusal
	}
	state.created = true
	a.mu.Unlock()
	result := acp.NewSessionResponse{SessionId: id, ConfigOptions: config, Meta: acp.Meta{}}
	if meta != nil {
		result.Meta[acpWorkspaceMetaKey] = meta
	}
	result.Meta[acpLoadMetaKey], _ = json.Marshal(id)
	if err := a.announceCommands(ctx, id); err != nil {
		a.mu.Lock()
		delete(a.sessions, id)
		a.mu.Unlock()
		return nil, acp.NewInternalError("Cannot announce session commands")
	}
	return result, nil
}

func (a *acpPilot) loadSession(ctx context.Context, params json.RawMessage) (any, *acp.RequestError) {
	var req struct {
		Meta         acp.Meta         `json:"_meta"`
		SessionID    acp.SessionId    `json:"sessionId"`
		Cwd          string           `json:"cwd"`
		SystemPrompt *json.RawMessage `json:"systemPrompt"`
		MCPServers   json.RawMessage  `json:"mcpServers"`
	}
	if json.Unmarshal(params, &req) != nil || !validID(string(req.SessionID)) || !filepath.IsAbs(req.Cwd) {
		return nil, acp.NewInvalidParams("valid sessionId and absolute cwd required")
	}
	if req.SystemPrompt != nil {
		return nil, acp.NewInvalidParams("system prompt overrides are not supported")
	}
	compacted := false
	if raw, set := req.Meta["arcletContextView"]; set {
		var view string
		if json.Unmarshal(raw, &view) != nil || view != compactedHistoryView {
			return nil, acp.NewInvalidParams("invalid arcletContextView")
		}
		compacted = true
	}
	result := acp.LoadSessionResponse{Meta: acp.Meta{}}
	a.mu.Lock()
	if a.sessions[req.SessionID] != nil {
		a.mu.Unlock()
		return nil, acp.NewInvalidRequest("ACP session already open or loading")
	}
	if len(a.sessions) >= maxACPSessions || a.ctx.Err() != nil || ctx.Err() != nil {
		a.mu.Unlock()
		return nil, acp.NewInvalidRequest("ACP session limit reached or connection ended")
	}
	state := &acpSession{loading: true, editorOffered: editorOffer(params, req.MCPServers)}
	a.sessions[req.SessionID] = state
	a.mu.Unlock()

	// A partial replay cannot be retracted. Do not replay it again on the
	// same connection; a fresh connection starts with a clean transcript.
	keep := false
	defer func() {
		if !keep {
			a.mu.Lock()
			delete(a.sessions, req.SessionID)
			a.mu.Unlock()
		}
	}()
	work, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	unhook := context.AfterFunc(a.ctx, stop)
	defer unhook()
	meta, refusal := a.workspace(work, req.SessionID, req.Cwd, true)
	if refusal != nil {
		return nil, refusal
	}
	if meta != nil {
		result.Meta[acpWorkspaceMetaKey] = meta
	}
	config, refusal := a.sessionConfig(work, string(req.SessionID), nil, nil, "")
	if refusal != nil {
		return nil, refusal
	}
	result.ConfigOptions = config
	base := "http://arclet/session/" + string(req.SessionID) + "/history/page"
	var revision int64
	var first turn
	haveFirst := false
	for cursor := ""; ; {
		endpoint := base
		query := url.Values{}
		if compacted {
			query.Set("view", compactedHistoryView)
		}
		if cursor != "" {
			query.Set("after", cursor)
		}
		if len(query) != 0 {
			endpoint += "?" + query.Encode()
		}
		var page historyPage
		if err := exchange(work, a.client, http.MethodGet, endpoint, nil, &page); err != nil {
			if cursor == "" && errors.Is(err, gatewayStatus(http.StatusNotFound)) {
				return nil, acp.NewRequestError(-32002, "Resource not found", nil)
			}
			return nil, acp.NewInternalError("Cannot read session history; reopen on a fresh connection")
		}
		_, native, id, _ := historyCursorForView(cursor, compacted)
		nextRevision, nextNative, nextID, valid := historyCursorForView(page.NextCursor, compacted)
		if page.Turns == nil || len(page.Turns) > historyPageSize || !valid || (page.NextCursor != "" &&
			(len(page.Turns) != historyPageSize || native && !nextNative || native == nextNative && nextID <= id)) {
			return nil, acp.NewInternalError("Invalid session history page")
		}
		if !haveFirst && len(page.Turns) != 0 {
			first, haveFirst = page.Turns[0], true
		}
		if compacted {
			if page.Revision == nil || *page.Revision < 0 ||
				cursor != "" && (*page.Revision != revision || page.Summary != "") ||
				cursor == "" && ((*page.Revision > 0) != (page.Summary != "")) ||
				nextRevision != nil && *nextRevision != *page.Revision {
				return nil, acp.NewInternalError("Invalid compacted history revision")
			}
			revision = *page.Revision
			if page.Summary != "" {
				keep = true
				err := acpTextChunks(display(page.Summary), func(chunk string) error {
					update := acp.UpdateAgentMessageText(chunk)
					update.AgentMessageChunk.MessageId = acp.Ptr(acp.MessageId(fmt.Sprintf("context:%d", revision)))
					return a.sessionUpdate(work, req.SessionID, update)
				})
				if err != nil {
					return nil, acp.NewInternalError("Session history replay interrupted; reopen on a fresh connection")
				}
			}
		} else if page.Revision != nil || page.Summary != "" {
			return nil, acp.NewInternalError("Invalid canonical history page")
		}
		for _, t := range page.Turns {
			if !t.terminal() && result.Meta[acpTurnMetaKey] == nil {
				if !validNativeRequest(t.Request) {
					return nil, acp.NewInternalError("Invalid pending request ID in session history")
				}
				a.mu.Lock()
				state.request = t.Request
				a.mu.Unlock()
				result.Meta[acpTurnMetaKey], _ = json.Marshal(acpTurnRef{Session: req.SessionID, Request: t.Request})
				keep = true
			}
		}
		for _, t := range page.Turns {
			keep = true
			if err := a.replayTurn(work, req.SessionID, t); err != nil {
				return nil, acp.NewInternalError("Session history replay interrupted; reopen on a fresh connection")
			}
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	title := ""
	if haveFirst {
		title = turnTitle(first)
	}
	a.mu.Lock()
	state.title, state.titled = title, title != ""
	a.mu.Unlock()
	if err := a.announceCommands(work, req.SessionID); err != nil {
		return nil, acp.NewInternalError("Session history replay interrupted; reopen on a fresh connection")
	}
	if title != "" {
		if err := a.announceTitle(work, req.SessionID, title); err != nil {
			return nil, acp.NewInternalError("Session history replay interrupted; reopen on a fresh connection")
		}
	}
	// ACP plans are session state, not transcript: replay the latest one once,
	// after history and title. Like the context meter, a missing or invalid
	// plan is advisory and never fails load.
	var plan struct {
		Entries []engine.PlanEntry `json:"entries"`
	}
	if err := exchange(work, a.client, http.MethodGet, "http://arclet/session/"+string(req.SessionID)+"/state/plan", nil, &plan); err == nil {
		if err := a.announcePlan(work, req.SessionID, plan.Entries); err != nil {
			return nil, acp.NewInternalError("Session history replay interrupted; reopen on a fresh connection")
		}
	}
	keep = true
	result.Meta[acpLoadMetaKey], _ = json.Marshal(req.SessionID)
	return result, nil
}

func (a *acpPilot) replayTurn(ctx context.Context, session acp.SessionId, t turn) error {
	send := func(text string, user bool) error {
		return acpTextChunks(text, func(chunk string) error {
			var update acp.SessionUpdate
			if user {
				update = acp.UpdateUserMessageText(chunk)
				update.UserMessageChunk.MessageId = acp.Ptr(acp.MessageId("user:" + t.Request))
			} else {
				update = acp.UpdateAgentMessageText(chunk)
				update.AgentMessageChunk.MessageId = acp.Ptr(acp.MessageId("agent:" + t.Request))
			}
			return a.sessionUpdate(ctx, session, update)
		})
	}
	if line, ok := hermesLine(t); ok {
		return send(line, false)
	}
	if t.Parts != nil || t.PartsVersion != nil {
		parts, _, refusal := engine.DecodeInputParts(t.PartsVersion, t.Parts)
		if refusal != nil || t.Prompt != "" {
			return errors.New("invalid structured history")
		}
		for i, part := range parts {
			if part.Type == "text" && part.Text != "" {
				if err := send(part.Text, true); err != nil {
					return err
				}
				continue
			}
			update := acp.UpdateUserMessageText(part.Text)
			chunk := update.UserMessageChunk
			chunk.MessageId = acp.Ptr(acp.MessageId("user:" + t.Request))
			switch part.Type {
			case "image":
				chunk.Content = acp.ContentBlock{Image: &acp.ContentBlockImage{Type: "image", Data: part.Data, MimeType: part.MIME}}
			case "text_file":
				chunk.Content = acp.ContentBlock{Resource: &acp.ContentBlockResource{Type: "resource", Resource: acp.EmbeddedResourceResource{
					TextResourceContents: &acp.TextResourceContents{MimeType: &part.MIME, Text: part.Text, Uri: fmt.Sprintf("urn:arclet:attachment:%d", i)},
				}}}
			}
			if err := a.sessionUpdate(ctx, session, update); err != nil {
				return err
			}
		}
	} else if err := send(display(t.Prompt), true); err != nil {
		return err
	}
	if validNativeRequest(t.Request) {
		if err := a.replayToolCards(ctx, acpTurnRef{Session: session, Request: t.Request}, !t.terminal()); err != nil {
			return err
		}
	}
	if t.terminal() && t.Error != "" {
		return send("[Arclet error] "+display(t.Error), false)
	}
	if t.State == "done" {
		return send(display(t.Text), false)
	}
	return nil
}

func (a *acpPilot) listSessions(ctx context.Context, params json.RawMessage) (any, *acp.RequestError) {
	var req acp.ListSessionsRequest
	if (len(params) != 0 && json.Unmarshal(params, &req) != nil) ||
		(req.Cwd != nil && !filepath.IsAbs(*req.Cwd)) || (req.Cursor != nil && !validID(*req.Cursor)) || req.Archived != nil {
		return nil, acp.NewInvalidParams("expected an absolute cwd and valid cursor; archive filtering is not supported")
	}
	// Arclet history is install-wide, not bound to a workspace. Report the
	// requested cwd as display context only, not as filesystem authority.
	cwd, after := string(filepath.Separator), ""
	if req.Cwd != nil {
		cwd = *req.Cwd
	}
	if req.Cursor != nil {
		after = *req.Cursor
	}
	read := func(after string) ([]listedSession, error) {
		var page []listedSession
		err := exchange(ctx, a.client, http.MethodGet, "http://arclet/sessions?lineage=1&after="+url.QueryEscape(after), nil, &page)
		if len(page) > sessionPageSize {
			return nil, errors.New("invalid session list")
		}
		for _, s := range page {
			if !validID(s.ID) || s.ID == after || (s.Parent != "" && !validID(s.Parent)) || len(s.Title) > sessionTitleBytes {
				return nil, errors.New("invalid session ID")
			}
		}
		return page, err
	}
	list, err := read(after)
	if err != nil {
		return nil, acp.NewInternalError("Cannot list gateway sessions")
	}
	result := acp.ListSessionsResponse{Sessions: make([]acp.SessionInfo, 0, len(list))}
	for _, s := range list {
		info := acp.SessionInfo{SessionId: acp.SessionId(s.ID), Cwd: cwd}
		if title := sessionTitle(s.Title); title != "" {
			info.Title = acp.Ptr(title)
		}
		result.Sessions = append(result.Sessions, info)
	}
	if len(list) == sessionPageSize {
		last := list[len(list)-1].ID
		next, err := read(last)
		if err != nil {
			return nil, acp.NewInternalError("Cannot list gateway sessions")
		}
		if len(next) != 0 {
			result.NextCursor = &last
		}
	}
	return result, nil
}

func (a *acpPilot) prompt(ctx context.Context, params json.RawMessage) (any, *acp.RequestError) {
	var ingress struct {
		Arrival   uint64            `json:"_arcletArrival"`
		Strict    bool              `json:"_arcletStrict"`
		Prompt    []json.RawMessage `json:"prompt"`
		SessionID acp.SessionId     `json:"sessionId"`
	}
	if json.Unmarshal(params, &ingress) != nil || ingress.Arrival == 0 {
		return nil, acp.NewInvalidParams("expected a session ID and prompt blocks")
	}
	structured := false
	for _, raw := range ingress.Prompt {
		var tag struct{ Type string }
		if json.Unmarshal(raw, &tag) != nil || tag.Type != "text" {
			structured = true
			break
		}
	}
	var parts []engine.InputPart
	var prompt string
	if structured {
		if !ingress.Strict {
			return nil, inputRPCRefusal(acpTurnRef{}, &engine.InputRefusal{Reason: engine.InputInvalid})
		}
		var refusal *engine.InputRefusal
		parts, refusal = a.promptParts(ingress.Prompt)
		if refusal != nil {
			return nil, inputRPCRefusal(acpTurnRef{}, refusal)
		}
	} else {
		var refusal *acp.RequestError
		prompt, refusal = textPrompt(params)
		if refusal != nil {
			return nil, refusal
		}
		if strings.TrimSpace(prompt) == statusCommand {
			return a.statusTurn(ctx, ingress.SessionID)
		}
	}

	work, stop := context.WithCancel(ctx)
	defer stop()
	unhook := context.AfterFunc(a.ctx, stop)
	defer unhook()
	posted := make(chan struct{})
	session := ingress.SessionID
	request, refusal := a.reserveTurn(work, session, ingress.Arrival, posted)
	if refusal != nil {
		return nil, refusal
	}
	a.rememberTitle(session, promptTitle(prompt, parts))

	base := "http://arclet/session/" + string(session)
	ref := acpTurnRef{Session: session, Request: request}
	editor, token := a.editorPollContext(work, session, request)
	if token != "" && !a.editorCurrent(editor, ref, token) {
		token = ""
	}
	var accepted struct {
		turn
		EditorAccepted json.RawMessage `json:"editorAccepted"`
	}
	var admitErr error
	var rejected *engine.InputRefusal
	if structured {
		body := struct {
			Request string             `json:"request"`
			Version int                `json:"parts_version"`
			Parts   []engine.InputPart `json:"parts"`
		}{request, engine.PartsVersion, parts}
		var raw json.RawMessage
		raw, rejected, admitErr = a.postParts(work, base, request, token, body)
		if admitErr == nil && rejected == nil {
			admitErr = json.Unmarshal(raw, &accepted)
		}
	} else {
		status := 0 // preserve the text-only gateway contract
		if token != "" {
			status = http.StatusAccepted
		}
		admitErr = exchangeEditor(work, a.client, http.MethodPost, base, &turn{Request: request, Prompt: prompt}, &accepted, token, status)
		_ = errors.As(admitErr, &rejected)
	}
	if rejected != nil {
		a.mu.Lock()
		if state := a.sessions[session]; state != nil && state.request == request {
			state.refused = true
			if state.stopEditor != nil {
				state.stopEditor()
			}
			state.stopEditor, state.editorToken = nil, ""
		}
		a.mu.Unlock()
	}
	close(posted)
	if rejected != nil {
		return nil, inputRPCRefusal(ref, rejected)
	}
	admitted := admitErr == nil && accepted.Request == request && accepted.State == "accepted"
	// An explicit Stop can reconcile the exact ID, not admit another one.
	if !admitted || string(accepted.EditorAccepted) != "true" {
		a.disableEditor(ref, token, !admitted)
		token = ""
	}
	if !admitted && a.stopResult(session) == nil {
		return nil, acpTurnError("Turn admission unknown; do not resend", session, request)
	}
	result, err := a.stream(work, session, base, request, editor, token, admitted)
	if err != nil {
		return nil, acpTurnError("Turn result unconfirmed; do not resend", session, request)
	}
	reason := acp.StopReasonEndTurn
	if result.State == "cancelled" {
		reason = acp.StopReasonCancelled
	} else if result.Error == "approval_denied" || result.Error == "approval_expired" {
		return nil, acpTurnError(result.Error, session, request)
	} else if result.State != "done" || result.Error != "" {
		// Keep the recovery ID if the only result would be an RPC error
		// whose delivery the SDK does not acknowledge.
		return nil, acpTurnError("Turn failed; check history before continuing", session, request)
	}
	if reason == acp.StopReasonEndTurn {
		if err := a.announceFirstTitle(work, session); err != nil {
			return nil, acpTurnError("Turn committed but its title could not be sent", session, request)
		}
	}
	// Context pressure is metered from durable receipts during the live stream;
	// there is no separate end-of-turn estimate.
	encodedRef, err := json.Marshal(ref)
	if err != nil {
		return nil, acpTurnError("Turn committed but its reply could not be encoded", session, request)
	}
	return acp.PromptResponse{
		StopReason: reason,
		Meta:       acp.Meta{acpTurnMetaKey: encodedRef},
	}, nil
}

func textPrompt(params json.RawMessage) (string, *acp.RequestError) {
	var req acp.PromptRequest
	if json.Unmarshal(params, &req) != nil {
		return "", acp.NewInvalidParams("expected a session ID and text prompt blocks")
	}
	var text strings.Builder
	for i, block := range req.Prompt {
		if block.Text == nil {
			return "", acp.NewInvalidParams("only text prompt blocks are supported")
		}
		if i > 0 {
			text.WriteByte('\n')
		}
		if len(block.Text.Text) > engine.MaxPromptBytes-text.Len() {
			return "", acp.NewInvalidParams("prompt exceeds the gateway limit")
		}
		text.WriteString(block.Text.Text)
	}
	prompt := text.String()
	if strings.TrimSpace(prompt) == "" || strings.ContainsRune(prompt, 0) {
		return "", acp.NewInvalidParams("prompt must be nonempty text without NUL")
	}
	if engine.PromptKind(prompt) != engine.TurnKind {
		return "", acp.NewInvalidParams("gateway commands are not supported")
	}

	return prompt, nil
}

type acpInputRefusal struct {
	acpTurnRef
	engine.InputRefusal
	Code string `json:"code,omitempty"`
}

func inputRPCRefusal(ref acpTurnRef, refusal *engine.InputRefusal) *acp.RequestError {
	if model, ok := modelRefusalForCode(refusal.Reason); ok {
		return acp.NewRequestError(-32602, model.Message, struct {
			acpTurnRef
			Code string `json:"code"`
		}{ref, model.Code})
	}
	message := "Structured input refused"
	if refusal.Reason == engine.ErrSkillSnapshotInvalid.Error() {
		message = "Skill selection is invalid"
	}
	return acp.NewRequestError(-32602, message, acpInputRefusal{acpTurnRef: ref, InputRefusal: *refusal})
}

func (a *acpPilot) promptParts(raw []json.RawMessage) ([]engine.InputPart, *engine.InputRefusal) {
	if len(raw) > engine.MaxInputParts {
		return nil, &engine.InputRefusal{Reason: engine.InputTooLarge}
	}
	a.mu.Lock()
	hint := a.inputHint
	a.mu.Unlock()
	parts := make([]engine.InputPart, 0, len(raw))
	for i, block := range raw {
		fields, ok := engine.InputFields(block)
		var part engine.InputPart
		if !ok || !engine.InputString(fields["type"], &part.Type) {
			return nil, &engine.InputRefusal{Reason: engine.InputInvalid, Block: &i}
		}
		switch part.Type {
		case "text":
			ok = len(fields) == 2 && engine.InputString(fields["text"], &part.Text)
		case "image":
			ok = len(fields) == 3 && engine.InputString(fields["mimeType"], &part.MIME) && engine.InputString(fields["data"], &part.Data)
		case "resource":
			resource, valid := engine.InputFields(fields["resource"])
			var uri string
			ok = len(fields) == 2 && valid && len(resource) == 3 && engine.InputString(resource["uri"], &uri) &&
				uri != "" && len(uri) <= 256 && strings.IndexFunc(uri, unicode.IsControl) < 0 &&
				engine.InputString(resource["mimeType"], &part.MIME) && engine.InputString(resource["text"], &part.Text)
			part.Type = "text_file"
		default:
			ok = false
		}
		if !ok {
			return nil, &engine.InputRefusal{Reason: engine.InputInvalid, Block: &i}
		}
		parts = append(parts, part)
	}
	if _, refusal := engine.ValidateInputParts(parts); refusal != nil {
		return nil, refusal
	}
	for i, part := range parts {
		if part.Type == "image" && !hint.Image || part.Type == "text_file" && !hint.TextFile {
			return nil, &engine.InputRefusal{Reason: engine.InputUnsupported, Block: &i}
		}
	}
	return parts, nil
}

func (a *acpPilot) postParts(ctx context.Context, endpoint, request, token string, body any) (json.RawMessage, *engine.InputRefusal, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set(editorTokenHeader, token)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	invalid := errors.New("invalid structured admission reply")
	fields, ok := readInputReply(resp.Body)
	var matched, reason string
	if !ok || !engine.InputString(fields["request"], &matched) || matched != request {
		return nil, nil, invalid
	}
	if resp.StatusCode == http.StatusAccepted {
		raw, err := json.Marshal(fields)
		return raw, nil, err
	}
	if refusal := readModelAdmissionRefusal(fields, request, resp.StatusCode); refusal != nil {
		return nil, refusal, nil
	}
	if !engine.InputString(fields["reason"], &reason) || inputRefusalStatus(reason) != resp.StatusCode {
		return nil, nil, invalid
	}
	refusal := &engine.InputRefusal{Reason: reason}
	if idx := fields["blockIndex"]; idx != nil {
		i, err := strconv.Atoi(string(idx))
		if err != nil || i < 0 || i > engine.MaxInputParts || len(fields) != 3 {
			return nil, nil, invalid
		}
		refusal.Block = &i
	} else if len(fields) != 2 {
		return nil, nil, invalid
	}
	return nil, refusal, nil
}

// The poll shares the prompt lifetime but Stop must not cancel admission.
func (a *acpPilot) editorPollContext(work context.Context, session acp.SessionId, request string) (context.Context, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	state := a.sessions[session]
	if state == nil || state.request != request || !state.editorOffered || state.stopped != nil || work.Err() != nil || a.ctx.Err() != nil {
		return nil, ""
	}
	var secret [16]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, ""
	}
	ctx, cancel := context.WithTimeout(work, editorAdmissionWindow)
	state.editorToken = hex.EncodeToString(secret[:])
	state.stopEditor = cancel
	return ctx, state.editorToken
}

func (a *acpPilot) markStop(params json.RawMessage) {
	var req acp.CancelNotification
	if json.Unmarshal(params, &req) != nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if state := a.sessions[req.SessionId]; a.initialized && state != nil {
		if state.request != "" && state.posted != nil {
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
	if state.stopped != nil || a.ctx.Err() != nil {
		return
	}
	result := make(chan acpStopResult, 1)
	state.stopped = result
	if state.stopEditor != nil {
		state.stopEditor()
	}
	if state.stopApproval != nil {
		state.stopApproval()
	}
	posted, request := state.posted, state.request
	// A captured Stop keeps its own budget across EOF, including the admission wait.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), 10*time.Second)
	a.cleanup.Add(1)
	go func() {
		defer a.cleanup.Done()
		defer cancel()
		select {
		case <-posted:
			a.mu.Lock()
			refused := state.refused || state.request != request
			a.mu.Unlock()
			if refused {
				return
			}
			base := "http://arclet/session/" + string(session)
			t, err := cancelTurn(ctx, a.client, base, request)
			result <- acpStopResult{t, err}
		case <-ctx.Done():
			result <- acpStopResult{err: ctx.Err()}
		}
	}()
}

func (a *acpPilot) stopResult(session acp.SessionId) <-chan acpStopResult {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[session].stopped
}

func (a *acpPilot) sessionUpdate(ctx context.Context, session acp.SessionId, update acp.SessionUpdate) error {
	return a.conn.SendNotification(ctx, acp.ClientMethodSessionUpdate, acp.SessionNotification{SessionId: session, Update: update})
}

func contextUsageUpdate(sample contextSample) acp.SessionUpdate {
	meta := acp.Meta{
		"arclet.dev/contextEstimate": json.RawMessage("true"),
		"arclet.dev/contextStage":    json.RawMessage(strconv.Quote(sample.Stage)),
	}
	if sample.Stage == "compacted" {
		meta["arclet.dev/contextRevision"] = json.RawMessage(strconv.FormatInt(sample.Revision, 10))
	}
	return acp.SessionUpdate{UsageUpdate: &acp.SessionUsageUpdate{
		Meta: meta,
		Used: sample.Used,
		Size: sample.Size,
	}}
}

func validContextSample(sample contextSample) bool {
	if sample.ID <= 0 || sample.Used < 0 || sample.Size <= 0 {
		return false
	}
	if sample.Stage == "admitted" {
		return sample.Revision == 0
	}
	return sample.Stage == "compacted" && sample.Revision > 0
}

// announceContext emits every newly committed receipt once on this ACP stream.
// The cursor is stream state so approval recovery does not repeat a sample.
func (a *acpPilot) announceContext(ctx context.Context, session acp.SessionId, samples []contextSample) error {
	for _, sample := range samples {
		if !validContextSample(sample) {
			return errors.New("invalid context estimate snapshot")
		}
		a.mu.Lock()
		state := a.sessions[session]
		if state == nil {
			a.mu.Unlock()
			return nil
		}
		if sample.ID <= state.contextEvent {
			a.mu.Unlock()
			continue
		}
		state.contextEvent = sample.ID
		a.mu.Unlock()
		if err := a.sessionUpdate(ctx, session, contextUsageUpdate(sample)); err != nil {
			return err
		}
	}
	return nil
}

// acpPlanEntries projects the ledger's plan onto the ACP entry shape.
func acpPlanEntries(entries []engine.PlanEntry) []acp.PlanEntry {
	out := make([]acp.PlanEntry, len(entries))
	for i, entry := range entries {
		out[i] = acp.PlanEntry{
			Content:  entry.Content,
			Priority: acp.PlanEntryPriority(entry.Priority),
			Status:   acp.PlanEntryStatus(entry.Status),
		}
	}
	return out
}

// announcePlan emits a plan once per distinct content on this ACP session,
// across turns, load and approval recovery. Invalid data is dropped.
// ponytail: a plan is state, not an event log. The latest committed plan per
// poll is emitted, so an intermediate plan that lives shorter than one poll
// may be skipped.
func (a *acpPilot) announcePlan(ctx context.Context, session acp.SessionId, entries []engine.PlanEntry) error {
	if !engine.ValidPlan(entries) {
		return nil
	}
	body, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	a.mu.Lock()
	state := a.sessions[session]
	seen := state != nil && state.plan == string(body)
	if state != nil && !seen {
		state.plan = string(body)
	}
	a.mu.Unlock()
	if seen {
		return nil
	}
	return a.sessionUpdate(ctx, session, acp.UpdatePlan(acpPlanEntries(entries)...))
}

func (a *acpPilot) stream(ctx context.Context, session acp.SessionId, base, request string, editor context.Context, token string, admitted bool) (turn, error) {
	ref := acpTurnRef{Session: session, Request: request}
	var approval *acpApprovalWatch
	if admitted {
		approval = a.watchApproval(ctx, ref, base, false)
	}
	return a.streamTurn(ctx, ref, base, editor, token, approval)
}

func (a *acpPilot) streamTurn(ctx context.Context, ref acpTurnRef, base string, editor context.Context, token string, approval *acpApprovalWatch) (turn, error) {
	if approval != nil {
		defer approval.close()
	}
	session, request := ref.Session, ref.Request
	update := func(u acp.SessionUpdate) error { return a.sessionUpdate(ctx, session, u) }
	cards := make(acpToolCards)
	if recovered, ok := replayedToolCards.LoadAndDelete(acpCardHandoff{a, ref}); ok {
		cards = recovered.(acpToolCards)
	}
	var cursor liveCursor
	for {
		var live liveTurn
		var err error
		if stopped := a.stopResult(session); stopped != nil {
			select {
			case result := <-stopped:
				err = result.err
				if err == nil {
					// The cancel receipt confirms the root only. Read the child
					// verdicts from the exact terminal live snapshot before replying.
					live, err = pollLive(ctx, a.client, base, request, cursor)
					if err == nil && (!live.terminal() || live.State != result.turn.State) {
						err = errors.New("gateway did not return the confirmed Stop snapshot")
					}
				}
			case <-ctx.Done():
				return turn{}, ctx.Err()
			}
		} else if token != "" && a.editorCurrent(editor, ref, token) {
			var snapshot acpEditorLive
			err = exchangeEditor(editor, a.client, http.MethodPost, cursor.endpoint(base, request), nil, &snapshot, token, http.StatusOK)
			if err != nil || snapshot.Request != request || snapshot.terminal() || !a.editorCurrent(editor, ref, token) {
				a.disableEditor(ref, token, err != nil || editorTimeLive(editor))
				token = ""
				continue // Recheck Stop before falling back to GET on the same ID.
			}
			if snapshot.call != nil {
				held := token
				token = "" // The take is spent before the gateway writes it.
				callID := snapshot.callID()
				if callID != "" {
					a.relayEditor(editor, ref, base, held, callID)
				}
				a.disableEditor(ref, held, callID == "")
				if callID == "" || a.stopResult(session) != nil {
					continue
				}
			}
			live = snapshot.liveTurn
		} else {
			a.disableEditor(ref, token, false)
			token = ""
			live, err = pollLive(ctx, a.client, base, request, cursor)
		}
		if err != nil {
			return turn{}, err
		}
		if live.terminal() && approval != nil {
			approval.close()
		}
		if err := a.announceContext(ctx, session, live.Context); err != nil {
			return turn{}, err
		}
		if err := cards.emit(live, update); err != nil {
			return turn{}, err
		}
		// ACP replaces the whole plan; only a change is projected, before the
		// turn's final reply.
		if err := a.announcePlan(ctx, session, live.Plan); err != nil {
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
		if approval != nil {
			if err := approval.poll(live.State); err != nil && a.stopResult(session) == nil {
				if approval.pinned == nil {
					return turn{}, err
				}
				if err := update(acp.UpdateAgentThoughtText("Approval decision unconfirmed; checking the original turn.")); err != nil {
					return turn{}, err
				}
			}
		}
		if err := waitLivePoll(ctx); err != nil {
			return turn{}, err
		}
	}
}

// A written load response grants one snapshot, not an admission or editor
// capability. A miss leaves the loaded turn reserved for history recovery.
func (a *acpPilot) recoverApproval(ref acpTurnRef) {
	base := "http://arclet/session/" + string(ref.Session)
	w := a.watchApproval(a.ctx, ref, base, true)
	if w == nil {
		return
	}
	defer w.close()
	view := w.pending()
	if view == nil {
		return
	}
	if _, _, ok := view.fullReview(); !ok {
		return
	}
	w.pinned = view
	posted := make(chan struct{})
	close(posted) // The original admission already committed.
	a.mu.Lock()
	state := a.sessions[ref.Session]
	if a.ctx.Err() != nil || state.request != ref.Request || state.stopped != nil {
		a.mu.Unlock()
		return
	}
	state.recoveredApproval, state.posted = true, posted
	a.mu.Unlock()

	result, err := a.streamTurn(a.ctx, ref, base, nil, "", w)
	if err != nil {
		return
	}
	if result.Error != "" && result.State != "cancelled" {
		if err := acpTextChunks("[Arclet error] "+display(result.Error), func(chunk string) error {
			return a.sessionUpdate(a.ctx, ref.Session, acp.UpdateAgentMessageText(chunk))
		}); err != nil {
			return
		}
	}
	a.mu.Lock()
	if a.ctx.Err() == nil && state.request == ref.Request {
		state.request, state.posted, state.stopped, state.stopApproval, state.recoveredApproval = "", nil, nil, nil, false
	}
	a.mu.Unlock()
}

// One dedicated HTTP connection per watched turn. It is never pooled, and
// losing it retires the offer rather than reopening or replaying a decision.
type acpApprovalWatch struct {
	pilot     *acpPilot
	ctx       context.Context
	cancel    context.CancelFunc
	ref       acpTurnRef
	base      string
	transport *unixGatewayTransport
	conn      *http.ClientConn
	client    http.Client
	last      approvalAnswer
	pinned    *approvalView // recovered: never follow a different wait
	offer     *acpPermission
}

func (a *acpPilot) watchApproval(ctx context.Context, ref acpTurnRef, base string, recovered bool) *acpApprovalWatch {
	transport, ok := a.client.Transport.(*unixGatewayTransport)
	if !ok {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	state := a.sessions[ref.Session]
	if state == nil || state.created == recovered || state.loading || state.request != ref.Request || state.stopped != nil || ctx.Err() != nil {
		return nil
	}
	work, cancel := context.WithCancel(ctx)
	state.stopApproval = cancel
	return &acpApprovalWatch{pilot: a, ctx: work, cancel: cancel, ref: ref, base: base, transport: transport}
}

func (w *acpApprovalWatch) retire() {
	if w.offer != nil {
		w.offer.cancel()
		w.offer = nil
	}
}

func (w *acpApprovalWatch) close() {
	w.cancel()
	w.retire()
	if w.conn != nil {
		_ = w.conn.Close()
		w.conn = nil
	}
}

func (w *acpApprovalWatch) exchange(ctx context.Context, method, endpoint string, body []byte) (int, []byte, error) {
	var input io.Reader
	if len(body) != 0 {
		input = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, input)
	if err != nil {
		return 0, nil, err
	}
	if len(body) != 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := w.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, approvalResponseLimit+1))
	if len(raw) > approvalResponseLimit {
		return 0, nil, errors.New("oversize approval response")
	}
	return res.StatusCode, raw, err
}

func (w *acpApprovalWatch) pending() *approvalView {
	if w.ctx.Err() != nil {
		return nil
	}
	if w.conn == nil {
		ctx, cancel := context.WithTimeout(w.ctx, 2*time.Second)
		conn, err := w.transport.NewClientConn(ctx, "http", "arclet:80")
		cancel()
		if err != nil {
			w.close()
			return nil
		}
		w.conn = conn
		w.client = http.Client{Transport: conn, Timeout: 2 * time.Second, CheckRedirect: w.pilot.client.CheckRedirect}
		if status, _, err := w.exchange(w.ctx, http.MethodPost, w.base+"/approval/open", nil); err != nil || status != http.StatusNoContent {
			w.close()
			return nil
		}
	}
	endpoint := w.base + "/" + w.ref.Request + "/approval"
	status, raw, err := w.exchange(w.ctx, http.MethodGet, endpoint, nil)
	if err != nil || (status != http.StatusOK && status != http.StatusNotFound) {
		w.close()
		return nil
	}
	var view approvalView
	if status != http.StatusOK || json.Unmarshal(raw, &view) != nil || !view.valid(w.ref.Request) {
		return nil
	}
	return &view
}

func (w *acpApprovalWatch) poll(state string) error {
	var view *approvalView
	if state == "sleeping" || state == "waiting" {
		view = w.pending()
	}
	if w.pinned != nil && (view == nil || view.approvalAnswer != w.pinned.approvalAnswer ||
		!view.Deadline.Equal(w.pinned.Deadline) || !bytes.Equal(view.Review, w.pinned.Review)) {
		w.close()
		return nil
	}
	if view == nil {
		w.retire()
		return nil
	}
	if w.pinned != nil {
		view = w.pinned
	}
	if view.approvalAnswer != w.last {
		w.retire()
		w.offer = w.pilot.offerApproval(w.ctx, w.ref, w.conn, *view)
		if w.offer != nil {
			w.last = view.approvalAnswer
		}
		return nil
	}
	p := w.offer
	if p == nil {
		return nil
	}
	select {
	case option := <-p.done:
		defer w.retire()
		if option == "" || !w.pilot.permissionCurrent(p) {
			return nil
		}
		answer := w.last
		answer.Option = option
		body, _ := json.Marshal(answer)
		endpoint := w.base + "/" + w.ref.Request + "/approval"
		status, raw, err := w.exchange(p.ctx, http.MethodPost, endpoint, body)
		if status == http.StatusConflict || status == http.StatusNotFound {
			return nil
		}
		var receipt struct{ Status string }
		if err != nil || status != http.StatusOK || json.Unmarshal(raw, &receipt) != nil ||
			(receipt.Status != string(engine.Delivered) && receipt.Status != string(engine.Duplicate)) {
			return errors.New("approval decision unconfirmed")
		}
	default:
	}
	return nil
}

func (v approvalView) valid(request string) bool {
	if v.Request != request || v.taskID() == 0 || v.Option != "" || !time.Now().Before(v.Deadline) {
		return false
	}
	if _, _, ok := v.fullReview(); ok {
		return true
	}
	var review map[string]string
	if json.Unmarshal(v.Review, &review) != nil || len(review) != 2 {
		return false
	}
	for _, key := range []string{"tool", "target"} {
		s := review[key]
		if strings.TrimSpace(s) == "" || len(s) > 256 || strings.ContainsRune(s, utf8.RuneError) || strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			return false
		}
	}
	return true
}

func (v approvalView) workspaceReview() (r workspace.WriteReview, ok bool) {
	fields := acpEditorObject(v.Review)
	if len(fields) != 9 {
		return r, false
	}
	for _, key := range []string{"tool", "action", "target", "prior_bytes", "result_bytes", "edit_count", "mode", "diff", "review_complete"} {
		if fields[key] == nil || (key != "prior_bytes" && string(fields[key]) == "null") {
			return r, false
		}
	}
	ok = json.Unmarshal(v.Review, &r) == nil && r.Valid()
	return r, ok
}

type approvalText struct{ title, text string }

func (v approvalView) fullReview() (approvalText, bool, bool) {
	if r, ok := v.workspaceReview(); ok {
		prior := "absent"
		if r.PriorBytes != nil {
			prior = strconv.FormatInt(*r.PriorBytes, 10) + " bytes"
		}
		return approvalText{fmt.Sprintf("%s: %s %s (%s → %d bytes, %d edits, mode %04o; expires %s)",
			r.Tool, r.Action, r.Target, prior, r.ResultBytes, r.Matches, r.Mode, v.Deadline.UTC().Format(time.RFC3339)), r.Diff}, r.Complete, true
	}
	fields := acpEditorObject(v.Review)
	var call engine.ToolCallReview
	if len(fields) == 2 && fields["tool"] != nil && fields["args_preview"] != nil &&
		json.Unmarshal(v.Review, &call) == nil && call.Valid() {
		return approvalText{fmt.Sprintf("%s (expires %s)", call.Tool, v.Deadline.UTC().Format(time.RFC3339)), call.ArgsPreview}, true, true
	}
	var r memory.MemoryReview
	if len(fields) == 6 && fields["review_complete"] != nil && string(fields["review_complete"]) != "null" &&
		json.Unmarshal(v.Review, &r) == nil && r.Valid() {
		for _, key := range []string{"tool", "action", "kind", "id", "text"} {
			if fields[key] == nil {
				return approvalText{}, false, false
			}
		}
		return approvalText{fmt.Sprintf("memory: %s %s #%s (expires %s)", r.Action, r.Kind, r.ID, v.Deadline.UTC().Format(time.RFC3339)), r.Text}, r.Complete, true
	}
	return approvalText{}, false, false
}

// Mutable correlation fields are guarded by acpPilot.mu; no lock spans I/O.
type acpPermission struct {
	ctx         context.Context
	cancel      context.CancelFunc
	ref         acpTurnRef
	conn        *http.ClientConn
	params      json.RawMessage
	allow, deny string
	sent        bool
	id, sdkID   string // encoded wire ID and SDK-local ID
	withdrawing bool
	selected    string
	done        chan string
}

// approvalCard builds one session/request_permission frame for a full review.
// Some clients render only the tool-call title (T3 does), so a complete review
// is repeated there; the content block still carries it for text-rendering
// peers. Allow is offered only when the title holds the whole review and the
// operator attested the peer, and the review is never truncated: an incomplete
// or unframeable review is header-only and Reject-only.
func approvalCard(session acp.SessionId, options []acp.PermissionOption, id acp.ToolCallId, review approvalText, complete, attest bool) (json.RawMessage, bool) {
	card := func(options []acp.PermissionOption, title string) json.RawMessage {
		params, _ := json.Marshal(map[string]any{"sessionId": session, "options": options, "toolCall": map[string]any{
			"toolCallId": id, "title": title, "content": []any{map[string]any{
				"type": "content", "content": map[string]string{"type": "text", "text": review.text},
			}},
		}})
		return params
	}
	title := review.title + "\n\n" + review.text
	if !complete || len(card(options, title))+1 > maxACPFrameBytes {
		title = review.title
	}
	if complete && title != review.title && attest {
		return card(options, title), true
	}
	params := card(options[1:], title)
	if len(params)+1 > maxACPFrameBytes {
		return nil, false // fail closed: no frame the output guard would refuse
	}
	return params, false
}

func (a *acpPilot) offerApproval(ctx context.Context, ref acpTurnRef, conn *http.ClientConn, v approvalView) *acpPermission {
	ctx, cancel := context.WithDeadline(ctx, v.Deadline)
	p := &acpPermission{ctx: ctx, cancel: cancel, ref: ref, conn: conn, allow: "allow:" + newID(), deny: "reject:" + newID(), done: make(chan string, 1)}
	call := acp.ToolCallUpdate{ToolCallId: acp.ToolCallId("approval:" + v.Task + ":" + strconv.Itoa(v.Wait))}
	options := []acp.PermissionOption{
		{Kind: acp.PermissionOptionKindAllowOnce, Name: "Allow once", OptionId: acp.PermissionOptionId(p.allow)},
		{Kind: acp.PermissionOptionKindRejectOnce, Name: "Reject once", OptionId: acp.PermissionOptionId(p.deny)},
	}
	if review, complete, ok := v.fullReview(); ok {
		// The SDK restarts its numeric IDs on each pipe. Use a separate wire
		// ID so even a stale request ID paired with a fresh option is refused.
		p.id = `"arclet-permission:` + newID() + `"`
		// Operator attests this launched peer renders the entire review before selection.
		params, offered := approvalCard(ref.Session, options, call.ToolCallId, review, complete, os.Getenv("ARCLET_ACP_WRITE_REVIEW") == "1")
		if params == nil {
			cancel()
			return nil
		}
		p.params = params
		if !offered {
			p.allow = ""
		}
	} else {
		var inert map[string]string
		_ = json.Unmarshal(v.Review, &inert)
		call.Title = acp.PatchSet(fmt.Sprintf("%q on %q", inert["tool"], inert["target"]))
		p.params, _ = json.Marshal(acp.RequestPermissionRequest{SessionId: ref.Session, ToolCall: call, Options: options})
	}
	a.mu.Lock()
	if a.permission != nil || !a.permissionCurrentLocked(p) {
		a.mu.Unlock()
		cancel()
		return nil
	}
	a.permission = p
	a.mu.Unlock()
	// ponytail: one outstanding permission send per pipe. Cancellation
	// revokes reply authority without joining or replacing a blocked writer.
	go func() {
		_, err := acp.SendRequest[json.RawMessage](a.conn, p.ctx, acp.ClientMethodSessionRequestPermission, p.params)
		a.mu.Lock()
		option := ""
		if err == nil && a.permissionCurrentLocked(p) {
			option = p.selected
		}
		// The SDK queues cancels for its local (numeric) IDs. Send only our
		// own scoped withdrawal, using the wire ID of an unanswered write.
		var withdraw string
		if p.sent && p.id != "" && p.id != p.sdkID && p.ctx.Err() != nil && a.ctx.Err() == nil {
			p.withdrawing = true
			withdraw = p.id
		}
		a.mu.Unlock()
		if withdraw != "" {
			_ = a.conn.SendNotification(a.ctx, acp.ProtocolMethodCancelRequest, map[string]json.RawMessage{"requestId": json.RawMessage(withdraw)})
		}
		a.mu.Lock()
		a.permission = nil
		a.mu.Unlock()
		p.done <- option
	}()
	return p
}

func (a *acpPilot) permissionCurrent(p *acpPermission) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.permissionCurrentLocked(p)
}

func (a *acpPilot) permissionCurrentLocked(p *acpPermission) bool {
	state := a.sessions[p.ref.Session]
	return a.ctx.Err() == nil && state != nil && (state.created || state.recoveredApproval) && !state.loading && state.request == p.ref.Request &&
		state.stopped == nil && editorTimeLive(p.ctx) && p.conn.Err() == nil
}

func (a *acpPilot) beginPermissionWrite(params, id json.RawMessage) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.permission
	if p == nil || p.sdkID != "" || len(id) == 0 || !bytes.Equal(params, p.params) || !a.permissionCurrentLocked(p) {
		return ""
	}
	p.sdkID = string(id)
	if p.id == "" {
		p.id = p.sdkID // Inert A3 uses the SDK wire encoding unchanged.
	}
	return p.id
}

func (a *acpPilot) permissionWithdrawal(params json.RawMessage) bool {
	fields := acpEditorObject(params)
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.permission
	return p != nil && p.withdrawing && len(fields) == 1 && p.id == string(fields["requestId"])
}

func (a *acpPilot) matchPermissionReply(line []byte) []byte {
	var frame map[string]json.RawMessage
	if json.Unmarshal(line, &frame) != nil || len(frame) != 3 || string(frame["jsonrpc"]) != `"2.0"` || len(frame["id"]) == 0 {
		return nil
	}
	result := acpEditorObject(frame["result"])
	outcome := acpEditorObject(result["outcome"])
	kind, id := acpEditorString(outcome["outcome"]), acpEditorString(outcome["optionId"])
	if len(result) != 1 || !(kind == "cancelled" && len(outcome) == 1 || kind == "selected" && len(outcome) == 2 && id != "") {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.permission
	if p == nil || p.sdkID == "" || p.id != string(frame["id"]) || !a.permissionCurrentLocked(p) {
		return nil
	}
	if kind == "selected" {
		switch id {
		case p.allow:
			p.selected = approvalAllow
		case p.deny:
			p.selected = approvalDeny
		default:
			return nil
		}
	}
	if p.id != p.sdkID {
		frame["id"] = json.RawMessage(p.sdkID)
		line, _ = json.Marshal(frame)
		line = append(line, '\n')
	}
	p.id = ""
	return line
}

const (
	acpEditorTool        = "orchestrator_capabilities"
	acpMCPVersion        = "2025-06-18"
	acpEditorNotStarted  = `{"error":"editor tool not started"}`
	acpEditorRejected    = `{"error":"editor result rejected"}`
	acpEditorInterrupted = `{"interrupted":true,"note":"may have partially run"}`
)

// Only the holder's POST response can carry a take. Measure the received
// member, including its key, separator and padding, before decoding the call.
type acpEditorLive struct {
	liveTurn
	call json.RawMessage
}

func (s *acpEditorLive) UnmarshalJSON(raw []byte) error {
	if err := json.Unmarshal(raw, &s.liveTurn); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	_, _ = dec.Token() // exchangeEditor already checked the complete object.
	for first := true; dec.More(); first = false {
		start := dec.InputOffset()
		key, _ := dec.Token()
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return err
		}
		if key == "editorCall" {
			end := dec.InputOffset()
			tail := raw[end:]
			next := bytes.TrimLeft(tail, " 	\r\n")
			span := end - start + int64(len(tail)-len(next))
			if first && len(next) > 0 && next[0] == ',' {
				span++
			}
			if span > editorCallAdditionLimit {
				return errors.New("editor call addition exceeds limit")
			}
			s.call = value
			break
		}
	}
	return nil
}

func (s acpEditorLive) callID() string {
	switch s.State {
	case "ready", "running", "waiting", "sleeping":
	default:
		return ""
	}
	var id string
	fields := acpEditorObject(s.call)
	// The model call ID is private to the gateway, which excludes it when
	// minting this separate wire ID. It is not part of a holder snapshot.
	if len(fields) != 3 || json.Unmarshal(fields["callId"], &id) != nil || !editorHexID(id) ||
		acpEditorString(fields["tool"]) != acpEditorTool || string(fields["arguments"]) != `"{}"` {
		return ""
	}
	return id
}

func editorTimeLive(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ok && ctx.Err() == nil && time.Now().Before(deadline)
}

func (a *acpPilot) editorCurrent(ctx context.Context, ref acpTurnRef, token string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.editorCurrentLocked(ctx, ref, token)
}

func (a *acpPilot) editorCurrentLocked(ctx context.Context, ref acpTurnRef, token string) bool {
	state := a.sessions[ref.Session]
	return token != "" && a.ctx.Err() == nil && state != nil && state.request == ref.Request &&
		state.editorToken == token && state.stopped == nil && editorTimeLive(ctx)
}

// All mutable send fields are protected by acpPilot.mu, never held over I/O.
type acpMCPSend struct {
	ctx          context.Context
	ref          acpTurnRef
	token        string
	method       string
	params       json.RawMessage
	notification bool
	begun        bool
	id           string // exact encoded ID of the one reply we can accept
	peerError    bool
}

func (a *acpPilot) beginMCPWrite(method string, params, id json.RawMessage) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.mcpSend
	if s == nil || s.begun || s.method != method || !bytes.Equal(s.params, params) ||
		s.notification != (len(id) == 0) || !a.editorCurrentLocked(s.ctx, s.ref, s.token) {
		return false
	}
	s.begun, s.id = true, string(id)
	return true
}

func (a *acpPilot) matchMCPReply(line []byte) bool {
	// The reader already checked syntax and uniqueness. Require exact keys:
	// a method value of null or "" must not look like a reply to the SDK.
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(line, &fields)
	failure := fields["error"]
	if len(fields) != 3 || string(fields["jsonrpc"]) != `"2.0"` || len(fields["id"]) == 0 ||
		(fields["result"] == nil) == (failure == nil) {
		return false
	}
	if failure != nil {
		obj := acpEditorObject(failure)
		var code *int
		var message *string
		if json.Unmarshal(obj["code"], &code) != nil || code == nil || json.Unmarshal(obj["message"], &message) != nil || message == nil {
			return false
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.mcpSend
	if s == nil || s.id != string(fields["id"]) || !a.editorCurrentLocked(s.ctx, s.ref, s.token) {
		return false
	}
	s.id, s.peerError = "", failure != nil
	return true
}

type acpMCPStatus int

const (
	acpMCPUnknown acpMCPStatus = iota
	acpMCPSkipped
	acpMCPPeerError
	acpMCPOK
)

type acpMCPReply struct {
	status acpMCPStatus
	value  json.RawMessage
}

func (a *acpPilot) mcpStep(editor context.Context, ref acpTurnRef, token, method string, params json.RawMessage, notification bool, ceiling time.Duration) acpMCPReply {
	ctx, cancel := context.WithTimeout(editor, ceiling)
	defer cancel()
	s := &acpMCPSend{ctx: ctx, ref: ref, token: token, method: method, params: params, notification: notification}
	a.mu.Lock()
	if a.mcpSend != nil || !a.editorCurrentLocked(ctx, ref, token) {
		a.mu.Unlock()
		return acpMCPReply{status: acpMCPSkipped}
	}
	a.mcpSend = s
	a.mu.Unlock()

	// ponytail: one outstanding SDK send on the connection. The waiter can
	// leave a blocked writer behind, but cannot make room for a second one.
	done := make(chan acpMCPReply, 1)
	go func() {
		var reply acpMCPReply
		var err error
		if notification {
			err = a.conn.SendNotification(ctx, method, params)
		} else {
			reply.value, err = acp.SendRequest[json.RawMessage](a.conn, ctx, method, params)
		}
		a.mu.Lock()
		switch {
		case !s.begun:
			reply.status = acpMCPSkipped
		case !a.editorCurrentLocked(ctx, ref, token):
			reply = acpMCPReply{}
		case err == nil:
			reply.status = acpMCPOK
		case s.peerError:
			reply.status = acpMCPPeerError
		}
		a.mcpSend = nil
		a.mu.Unlock()
		done <- reply
	}()

	var reply acpMCPReply
	select {
	case reply = <-done:
	case <-ctx.Done():
	case <-a.ctx.Done():
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.editorCurrentLocked(ctx, ref, token) {
		s.id = "" // Release reply authority, not the occupied writer slot.
		if !s.begun {
			return acpMCPReply{status: acpMCPSkipped}
		}
		return acpMCPReply{}
	}
	return reply
}

func (r acpMCPReply) preInvocationFailure() string {
	if r.status == acpMCPUnknown {
		return acpEditorInterrupted
	}
	return acpEditorNotStarted
}

func (a *acpPilot) relayEditor(ctx context.Context, ref acpTurnRef, base, token, callID string) {
	post := func(body string) { a.postEditorResult(ctx, ref, base, token, callID, body) }
	a.mu.Lock()
	if a.relaying || a.mcpSend != nil {
		a.mu.Unlock()
		post(acpEditorNotStarted)
		return
	}
	a.relaying = true
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.relaying = false
		a.mu.Unlock()
	}()

	connect := a.mcpStep(ctx, ref, token, "mcp/connect", json.RawMessage(`{"serverId":"t3-code"}`), false, 5*time.Second)
	connection := acpEditorObject(connect.value)["connectionId"]
	if connect.status != acpMCPOK || acpEditorString(connection) == "" {
		post(connect.preInvocationFailure())
		return
	}
	defer func() {
		params, _ := json.Marshal(map[string]json.RawMessage{"connectionId": connection})
		a.mcpStep(ctx, ref, token, "mcp/disconnect", params, false, time.Second)
	}()
	message := func(method string, params json.RawMessage, notify bool) acpMCPReply {
		body, _ := json.Marshal(struct {
			ConnectionID json.RawMessage `json:"connectionId"`
			Method       string          `json:"method"`
			Params       json.RawMessage `json:"params,omitempty"`
		}{connection, method, params})
		return a.mcpStep(ctx, ref, token, "mcp/message", body, notify, 5*time.Second)
	}

	init := message("initialize", json.RawMessage(`{"protocolVersion":"`+acpMCPVersion+`","capabilities":{},"clientInfo":{"name":"arclet","version":"1"}}`), false)
	info := acpEditorObject(init.value)
	caps, server := acpEditorObject(info["capabilities"]), acpEditorObject(info["serverInfo"])
	if init.status != acpMCPOK || acpEditorString(info["protocolVersion"]) != acpMCPVersion ||
		acpEditorObject(caps["tools"]) == nil || acpEditorString(server["name"]) == "" || acpEditorString(server["version"]) == "" {
		post(init.preInvocationFailure())
		return
	}
	initialized := message("notifications/initialized", nil, true)
	if initialized.status != acpMCPOK {
		post(initialized.preInvocationFailure())
		return
	}
	list := message("tools/list", nil, false)
	if list.status != acpMCPOK || !listsEditorTool(list.value) {
		post(list.preInvocationFailure())
		return
	}
	call := message("tools/call", json.RawMessage(`{"name":"`+acpEditorTool+`","arguments":{}}`), false)
	switch call.status {
	case acpMCPOK:
		post(projectACPEditorResult(call.value))
	case acpMCPSkipped:
		post(acpEditorNotStarted)
	default:
		// An outer error cannot distinguish a failed tool from lost delivery.
		post(acpEditorInterrupted)
	}
}

func acpEditorObject(raw json.RawMessage) map[string]json.RawMessage {
	var obj map[string]json.RawMessage
	if uniqueEditorFields(raw) {
		_ = json.Unmarshal(raw, &obj)
	}
	return obj
}

func acpEditorString(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

func listsEditorTool(raw json.RawMessage) bool {
	var tools []json.RawMessage
	if json.Unmarshal(acpEditorObject(raw)["tools"], &tools) != nil {
		return false
	}
	found := false
	for _, tool := range tools {
		name := acpEditorString(acpEditorObject(tool)["name"])
		if name == "" {
			return false
		}
		found = found || name == acpEditorTool
	}
	return found
}

func projectACPEditorResult(raw json.RawMessage) string {
	obj := acpEditorObject(raw)
	if flag := obj["isError"]; flag != nil && string(flag) != "false" {
		return acpEditorRejected
	}
	var rows []json.RawMessage
	if json.Unmarshal(acpEditorObject(obj["structuredContent"])["providers"], &rows) != nil || rows == nil {
		return acpEditorRejected
	}
	type provider struct {
		Label           string `json:"label"`
		CanRunChildTask bool   `json:"canRunChildTask"`
	}
	providers := make([]provider, 0, len(rows))
	for _, raw := range rows {
		row := acpEditorObject(raw)
		label, flag := acpEditorString(row["displayName"]), string(row["canRunChildTask"])
		if editorLabel.MatchString(label) && !strings.HasSuffix(label, " ") && (flag == "true" || flag == "false") {
			providers = append(providers, provider{label, flag == "true"})
		}
	}
	body, _ := json.Marshal(struct {
		Providers []provider `json:"providers"`
	}{providers})
	if len(body) > engine.EditorResultLimit {
		return acpEditorRejected
	}
	return string(body)
}

func (a *acpPilot) postEditorResult(ctx context.Context, ref acpTurnRef, base, token, callID, body string) {
	endpoint := base + "/" + ref.Request + "/editor/result/" + callID
	// ponytail: one in-memory retry, with the same bytes and no recovery journal.
	for range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
		if err != nil {
			return
		}
		req.GetBody = nil // Only the explicit retry below may resend this body.
		req.Header.Set(editorTokenHeader, token)
		req.Header.Set("Content-Type", "application/json")
		if !a.editorCurrent(ctx, ref, token) {
			return
		}
		resp, err := a.client.Do(req)
		if err != nil {
			continue
		}
		var ackErr error
		if resp.StatusCode == http.StatusNoContent {
			var extra [1]byte
			// Clean EOF is the only accepted 204 ACK; any byte or other read
			// error is unexpected (implementation review F1).
			if n, readErr := resp.Body.Read(extra[:]); n != 0 || readErr != nil && readErr != io.EOF {
				ackErr = io.ErrUnexpectedEOF
			}
		}
		_ = resp.Body.Close()
		if !a.editorCurrent(ctx, ref, token) {
			return
		}
		switch resp.StatusCode {
		case http.StatusNoContent:
			if ackErr != nil && ackErr != io.EOF {
				continue // Transport loss while reading the ACK.
			}
		case http.StatusConflict:
			log.Print("editor result receipt conflict")
		case http.StatusBadRequest:
			log.Print("gateway rejected editor result")
		case http.StatusNotFound:
			// Retirement ends custody, but does not say whether a send won.
			a.disableEditor(ref, token, false)
		}
		return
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
	if state.loading {
		return "", acp.NewInvalidRequest("Session history has not finished loading")
	}
	if state.modeWriting || state.modeUnknown {
		return "", acp.NewInvalidRequest("Approval mode is changing or needs a fresh load")
	}
	if arrival <= state.arrival {
		return "", acp.NewInvalidRequest("ACP prompt arrived before the last admitted prompt")
	}
	if ctx.Err() != nil || a.ctx.Err() != nil {
		return "", acp.NewInvalidRequest("ACP connection or request ended")
	}
	request := newID()
	state.request, state.arrival, state.posted, state.stopped, state.refused = request, arrival, posted, nil, false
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

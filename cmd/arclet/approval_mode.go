package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	acp "github.com/coder/acp-go-sdk"
)

const modeReplyKey = "arclet.dev/modeReply"

type approvalMode struct {
	Mode string `json:"mode"`
}

func serveApprovalMode(e *engine.Engine, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("session")
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128))
	var mode string
	if !validID(id) || r.URL.RawQuery != "" || r.URL.ForceQuery || err != nil {
		http.Error(w, "invalid approval mode request", http.StatusBadRequest)
		return
	}
	if r.Method == http.MethodPut {
		fields, ok := engine.InputFields(body)
		if !ok || len(fields) != 1 || !engine.InputString(fields["mode"], &mode) || !engine.ValidApprovalMode(mode) {
			http.Error(w, "invalid approval mode", http.StatusBadRequest)
			return
		}
		mode, err = e.SetSessionApprovalMode(r.Context(), id, mode)
	} else if r.Method == http.MethodGet && len(body) == 0 {
		mode, err = e.SessionApprovalMode(r.Context(), id)
	} else {
		http.Error(w, "invalid approval mode request", http.StatusBadRequest)
		return
	}
	switch {
	case errors.Is(err, engine.ErrSessionNotFound):
		http.Error(w, "session not found", http.StatusNotFound)
	case errors.Is(err, engine.ErrApprovalModeBusy):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		http.Error(w, "approval mode unavailable", http.StatusServiceUnavailable)
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(approvalMode{mode})
	}
}

func (a *acpPilot) approvalMode(ctx context.Context, session, mode string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	method := http.MethodGet
	var body any
	if mode != "" {
		method, body = http.MethodPut, approvalMode{mode}
	}
	var reply approvalMode
	err := exchangeEditor(ctx, a.client, method, "http://arclet/session/"+session+"/approval-mode", body, &reply, "", http.StatusOK)
	if err == nil && !engine.ValidApprovalMode(reply.Mode) {
		err = errors.New("invalid approval mode reply")
	}
	return reply.Mode, err
}

func acpModeConfig(mode string) acp.SessionConfigOption {
	choices := acp.SessionConfigSelectOptionsUngrouped{
		{Value: engine.ApprovalAsk, Name: "Ask"}, {Value: engine.ApprovalAcceptEdits, Name: "Accept workspace edits"},
	}
	return acp.SessionConfigOption{Select: &acp.SessionConfigOptionSelect{
		Id: "mode", Name: "Approval mode", Type: "select", CurrentValue: acp.SessionConfigValueId(mode),
		Category: acp.Ptr(acp.SessionConfigOptionCategoryMode), Options: acp.SessionConfigSelectOptions{Ungrouped: &choices},
	}}
}

func (a *acpPilot) setApprovalMode(ctx context.Context, session acp.SessionId, value string) (any, *acp.RequestError) {
	if !engine.ValidApprovalMode(value) {
		return nil, acp.NewInvalidParams("Expected ask or accept-edits")
	}
	a.replyMu.Lock()
	a.mu.Lock()
	state := a.sessions[session]
	if state != nil && !state.loading && state.request == "" && !state.modeWriting && !state.modeUnknown {
		state.modeWriting = true
	} else if state != nil {
		a.mu.Unlock()
		a.replyMu.Unlock()
		return nil, acp.NewInvalidRequest("Session is busy or needs a fresh load")
	}
	a.mu.Unlock()
	a.replyMu.Unlock()
	if state == nil {
		return nil, acp.NewRequestError(-32002, "Resource not found", nil)
	}
	fail := func(code int, message string, unknown bool) (any, *acp.RequestError) {
		a.mu.Lock()
		state.modeUnknown = unknown
		a.mu.Unlock()
		return nil, acp.NewRequestError(code, message, map[string]acp.SessionId{modeReplyKey: session})
	}
	mode, err := a.approvalMode(ctx, string(session), value)
	switch {
	case errors.Is(err, gatewayStatus(http.StatusConflict)):
		return fail(-32600, "Approval mode is busy; retry after the turn", false)
	case errors.Is(err, gatewayStatus(http.StatusNotFound)):
		return fail(-32002, "Resource not found", false)
	case errors.Is(err, gatewayStatus(http.StatusBadRequest)):
		return fail(-32602, "Approval mode refused", false)
	case err != nil:
		mode, err = a.approvalMode(a.ctx, string(session), "")
		if err != nil {
			return fail(-32603, "Approval mode change unconfirmed; reconnect and load", true)
		}
	}
	config, refusal := a.sessionConfig(ctx, string(session), nil, nil, mode)
	if refusal != nil {
		return fail(-32603, "Cannot confirm approval mode configuration; reconnect and load", true)
	}
	id, _ := json.Marshal(session)
	return acp.SetSessionConfigOptionResponse{ConfigOptions: config, Meta: acp.Meta{modeReplyKey: id}}, nil
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/reviewtext"
	acp "github.com/coder/acp-go-sdk"
)

const (
	// statusCommand is answered on the session; it never admits a model turn.
	statusCommand = "/status"
	// titleRunes bounds a session title, ellipsis included.
	titleRunes = 60
	// sessionTitleBytes bounds the first prompt the gateway returns for a title.
	sessionTitleBytes = 4096
)

// sessionStatus feeds the ACP context meter and /status. used and size are the
// A6 estimator's numbers (one token per compact JSON byte plus framing): an
// estimate, not a tokenizer count, and no cost fields.
type sessionStatus struct {
	Used  int    `json:"used"`
	Size  int    `json:"size"`
	Tools int    `json:"tools"`
	Model string `json:"model,omitempty"`

	WorkspaceMode string `json:"workspace_mode,omitempty"`
	WorkspacePath string `json:"workspace_path,omitempty"`
}

// sessionTitle is the deterministic session title: the first prompt collapsed
// to one trimmed line of at most 60 runes. There is no model call.
func sessionTitle(raw string) string {
	line := strings.Join(strings.Fields(raw), " ")
	runes := []rune(line)
	if len(runes) <= titleRunes {
		return line
	}
	return strings.TrimRight(string(runes[:titleRunes-1]), " ") + "…"
}

// promptTitle derives the title from the prompt the turn was admitted with.
func promptTitle(prompt string, parts []engine.InputPart) string {
	if len(parts) == 0 {
		return sessionTitle(prompt)
	}
	var text []string
	for _, part := range parts {
		if part.Type == "text" {
			text = append(text, part.Text)
		}
	}
	return sessionTitle(strings.Join(text, " "))
}

// turnTitle is the same derivation over a stored transcript entry.
func turnTitle(t turn) string {
	if t.Parts != nil || t.PartsVersion != nil {
		parts, _, refusal := engine.DecodeInputParts(t.PartsVersion, t.Parts)
		if refusal != nil || t.Prompt != "" {
			return ""
		}
		return promptTitle("", parts)
	}
	return sessionTitle(t.Prompt)
}

// rememberTitle keeps the first admitted prompt of a session/new. A refused
// prompt never reaches here, so it cannot title the session.
func (a *acpPilot) rememberTitle(session acp.SessionId, title string) {
	if title == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if state := a.sessions[session]; state != nil && state.created && state.title == "" {
		state.title = title
	}
}

func (a *acpPilot) announceTitle(ctx context.Context, session acp.SessionId, title string) error {
	return a.sessionUpdate(ctx, session, acp.SessionUpdate{
		SessionInfoUpdate: &acp.SessionSessionInfoUpdate{Title: acp.PatchSet(title)},
	})
}

// announceFirstTitle sends the title once, after the first committed reply.
func (a *acpPilot) announceFirstTitle(ctx context.Context, session acp.SessionId) error {
	a.mu.Lock()
	state := a.sessions[session]
	title := ""
	if state != nil && state.created && !state.titled && state.title != "" {
		title, state.titled = state.title, true
	}
	a.mu.Unlock()
	if title == "" {
		return nil
	}
	return a.announceTitle(ctx, session, title)
}

func (a *acpPilot) announceCommands(ctx context.Context, session acp.SessionId) error {
	return a.sessionUpdate(ctx, session, acp.SessionUpdate{
		AvailableCommandsUpdate: &acp.SessionAvailableCommandsUpdate{AvailableCommands: []acp.AvailableCommand{{
			Name:        "status",
			Description: "Show Arclet session status",
		}}},
	})
}

func (a *acpPilot) readSessionStatus(ctx context.Context, session acp.SessionId) (sessionStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var status sessionStatus
	err := exchange(ctx, a.client, http.MethodGet, "http://arclet/session/"+string(session)+"/status", nil, &status)
	if err == nil && (status.Used < 0 || status.Size < 0 || status.Tools < 0) {
		err = errors.New("invalid session status")
	}
	return status, err
}

// announceUsage meters context after a turn. The meter is advisory: a missing
// or invalid reading never fails a committed turn.
func (a *acpPilot) announceUsage(ctx context.Context, session acp.SessionId) error {
	status, err := a.readSessionStatus(ctx, session)
	if err != nil || status.Used <= 0 || status.Used > status.Size {
		return nil
	}
	return a.sessionUpdate(ctx, session, acp.SessionUpdate{
		UsageUpdate: &acp.SessionUsageUpdate{Used: int64(status.Used), Size: int64(status.Size)},
	})
}

// statusTurn answers /status locally. Nothing is admitted and nothing is
// written to the transcript.
func (a *acpPilot) statusTurn(ctx context.Context, session acp.SessionId) (any, *acp.RequestError) {
	a.replyMu.Lock()
	a.mu.Lock()
	state := a.sessions[session]
	loading := false
	if state != nil {
		loading = state.loading
	}
	a.mu.Unlock()
	a.replyMu.Unlock()
	if state == nil {
		return nil, acp.NewInvalidParams("unknown ACP session")
	}
	if loading {
		return nil, acp.NewInvalidRequest("Session history has not finished loading")
	}
	if ctx.Err() != nil || a.ctx.Err() != nil {
		return nil, acp.NewInvalidRequest("ACP connection or request ended")
	}
	if err := a.sessionUpdate(ctx, session, acp.UpdateAgentMessageText(a.statusText(ctx, session))); err != nil {
		return nil, acp.NewInternalError("Cannot write the session status")
	}
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

func (a *acpPilot) statusText(ctx context.Context, session acp.SessionId) string {
	contextMeter, tools, model, workspace := "unavailable", "unavailable", "unset", "unavailable"
	if status, err := a.readSessionStatus(ctx, session); err == nil {
		contextMeter = fmt.Sprintf("%d / %d tokens (estimate)", status.Used, status.Size)
		tools = strconv.Itoa(status.Tools)
		if status.Model != "" {
			model = status.Model
		}
		if status.WorkspaceMode != "" {
			workspace = status.WorkspaceMode
			if status.WorkspacePath != "" {
				path, _ := reviewtext.Escape(status.WorkspacePath, 4096*6)
				workspace += " (" + path + ")"
			}
		}
	}
	return fmt.Sprintf("Arclet session %s\nmodel: %s | workspace: %s\ncontext: %s | tools: %s\n", session, model, workspace, contextMeter, tools)
}

// GET /session/{session}/status serves the context meter and /status. It is
// read-only and reports the estimator's numbers, never cost.
func readSessionStatus(w http.ResponseWriter, r *http.Request, e *engine.Engine) {
	session := r.PathValue("session")
	if !validID(session) || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.Error(w, "invalid session status request", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	used, size := e.ContextUsage(session)
	var effective *engine.ModelChoice
	if e.ModelRegistry != nil {
		var err error
		_, effective, err = e.SessionModel(ctx, session)
		if err != nil {
			http.Error(w, "cannot read session status", http.StatusServiceUnavailable)
			return
		}
	}
	tools, err := e.SessionToolCount(ctx, session, effective)
	if err != nil {
		http.Error(w, "cannot read session status", http.StatusServiceUnavailable)
		return
	}
	mode, path, err := e.SessionWorkspaceStatus(ctx, session)
	if err != nil {
		http.Error(w, "cannot read session status", http.StatusServiceUnavailable)
		return
	}
	status := sessionStatus{Used: used, Size: size, Tools: tools, WorkspaceMode: mode, WorkspacePath: path}
	if effective != nil {
		status.Model = effective.ProviderID + ":" + effective.ModelID
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(status)
}

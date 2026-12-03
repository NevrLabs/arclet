package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/tools"
	acp "github.com/coder/acp-go-sdk"
	"github.com/jackc/pgx/v5"
)

const acpWorkspaceMetaKey = "arclet.dev/workspace"

type workspaceSelection struct {
	Cwd string `json:"cwd"`
}

type workspaceStatus struct {
	Mode   string `json:"mode,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func configureSessionWorkspaces(e *engine.Engine, home string) (bool, error) {
	root, roots, flag := os.Getenv("ARCLET_WORKSPACE"), os.Getenv("ARCLET_WORKSPACE_ROOTS"), os.Getenv("ARCLET_WORKSPACE_WRITE")
	if flag != "" && flag != "0" && flag != "1" || flag == "1" && root == "" && roots == "" {
		return false, errors.New("ARCLET_WORKSPACE_WRITE must be 0 or 1 and requires ARCLET_WORKSPACE or ARCLET_WORKSPACE_ROOTS when enabled")
	}
	config := e.Pool.Config()
	open, err := tools.WorkspacePolicy(roots, home, runTestsSockets(&config.ConnConfig.Config))
	if err != nil {
		return false, err
	}
	var binding engine.WorkspaceBinding
	if root != "" {
		_, b, closeRoot, err := open(root, false)
		if err != nil {
			return false, errors.New("cannot verify ARCLET_WORKSPACE directory or its separation from ARCLET_HOME and PostgreSQL sockets")
		}
		closeRoot()
		binding = b
	}
	writes := flag != "0" && (root != "" || roots != "")
	e.ConfigureSessionWorkspaces(tools.ReadDefinitions(), binding, roots != "", open, writes)
	return writes, nil
}

func serveSessionWorkspace(e *engine.Engine, check bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("session")
		var req workspaceSelection
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
		dec.DisallowUnknownFields()
		if !validID(id) || dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || !filepath.IsAbs(req.Cwd) || len(req.Cwd) > 4096 {
			http.Error(w, "invalid session workspace request", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		var err error
		var status workspaceStatus
		if check {
			status.Mode, err = e.CheckWorkspaceSession(ctx, id, req.Cwd)
			if status.Mode == "disabled" {
				status.Reason = "policy"
			}
		} else {
			status.Reason, err = e.CreateWorkspaceSession(ctx, id, req.Cwd)
			if status.Reason != "" {
				status.Mode = "disabled"
			}
		}
		switch {
		case errors.Is(err, pgx.ErrNoRows) && check:
			http.Error(w, "session not found", http.StatusNotFound)
		case errors.Is(err, engine.ErrWorkspaceRefused), errors.Is(err, engine.ErrConflict):
			http.Error(w, "session workspace refused", http.StatusConflict)
		case err != nil:
			http.Error(w, "cannot verify session workspace", http.StatusServiceUnavailable)
		default:
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(status)
		}
	}
}

func (a *acpPilot) workspace(ctx context.Context, session acp.SessionId, cwd string, check bool) (json.RawMessage, *acp.RequestError) {
	endpoint := "http://arclet/session/" + string(session) + "/workspace"
	if check {
		endpoint += "/check"
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	unhook := context.AfterFunc(a.ctx, cancel)
	defer unhook()
	var status workspaceStatus
	if err := exchangeEditor(ctx, a.client, http.MethodPost, endpoint, workspaceSelection{cwd}, &status, "", http.StatusOK); err != nil {
		if check && errors.Is(err, gatewayStatus(http.StatusNotFound)) {
			return nil, acp.NewRequestError(-32002, "Resource not found", nil)
		}
		if errors.Is(err, gatewayStatus(http.StatusConflict)) {
			return nil, acp.NewRequestError(-32003, "Session workspace refused", nil)
		}
		return nil, acp.NewInternalError("Cannot verify session workspace")
	}
	if status == (workspaceStatus{}) {
		return nil, nil
	}
	if !(check && status == (workspaceStatus{Mode: "default"})) &&
		!(status.Mode == "disabled" && (status.Reason == "policy" || status.Reason == "missing")) {
		return nil, acp.NewInternalError("Invalid session workspace status")
	}
	raw, _ := json.Marshal(status)
	return raw, nil
}

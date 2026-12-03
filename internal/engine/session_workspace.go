package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/NevrLabs/arclet/internal/workspace"
	"github.com/jackc/pgx/v5"
)

// WorkspaceOpen implements the operator's startup policy and opens scoped read tools.
type WorkspaceOpen func(path string, cwd bool) (map[string]Tool, WorkspaceBinding, func() error, error)

type sessionWorkspace struct {
	Mode  string `json:"mode"`
	Path  string `json:"path,omitempty"`
	Dev   string `json:"dev,omitempty"`
	Ino   string `json:"ino,omitempty"`
	Scope string `json:"scope,omitempty"`
}

var ErrWorkspaceRefused = errors.New("session workspace refused")
var ErrWorkspaceUnverified = errors.New("cannot verify session workspace")

func (b WorkspaceBinding) pin(mode string) sessionWorkspace {
	if b.Root != nil && b.Path != "" && b.Scope != "" {
		if id, ok := b.Root.Sys().(*syscall.Stat_t); ok {
			return sessionWorkspace{mode, b.Path, strconv.FormatUint(uint64(id.Dev), 10), strconv.FormatUint(uint64(id.Ino), 10), b.Scope}
		}
	}
	return sessionWorkspace{Mode: "disabled"}
}

func workspacePin(ctx context.Context, q contextQuery, session string) (sessionWorkspace, error) {
	var pin sessionWorkspace
	var raw []byte
	if err := q.QueryRow(ctx, `SELECT workspace_binding FROM arclet_core.session WHERE id=$1`, session).Scan(&raw); err != nil {
		return pin, err
	}
	if len(raw) != 0 && json.Unmarshal(raw, &pin) != nil {
		return pin, ErrWorkspaceRefused
	}
	return pin, nil
}

func (e *Engine) ConfigureSessionWorkspaces(definitions map[string]Tool, fallback WorkspaceBinding, cwd bool, open WorkspaceOpen, writes bool) {
	e.Workspace, e.workspaceOpen, e.workspaceCWD = fallback, open, cwd
	if e.Tools == nil {
		e.Tools = make(map[string]Tool)
	}
	for name, tool := range definitions {
		e.Tools[name] = tool
	}
	if writes {
		e.workspaceWrites = func() bool { return true }
		e.registerWriteDefinitions()
	}
}

// CreateWorkspaceSession is create-only. The lease and initial authority are
// committed in the same statement, even if the ACP peer loses its reply.
func (e *Engine) CreateWorkspaceSession(ctx context.Context, session, cwd string) (string, error) {
	pin, reason := e.Workspace.pin("default"), ""
	if e.workspaceCWD {
		_, binding, closeRoot, err := e.workspaceOpen(cwd, true)
		switch {
		case errors.Is(err, ErrWorkspaceRefused):
			pin, reason = sessionWorkspace{Mode: "disabled"}, "policy"
		case err != nil:
			return "", err
		default:
			closeRoot()
			pin = binding.pin("cwd")
			if pin.Mode != "cwd" {
				return "", ErrWorkspaceUnverified
			}
		}
	} else if pin.Mode == "disabled" {
		reason = "missing"
	} else if _, _, closeRoot, err := e.openWorkspace(pin); err != nil {
		return "", err
	} else {
		closeRoot()
	}
	created, err := insertSession(ctx, e.Pool, session, nil, mustJSON(pin))
	if err == nil && !created {
		err = ErrConflict
	}
	return reason, err
}

// SessionWorkspaceStatus reports the stored pin without granting tool authority.
// A legacy NULL pin has no path; its next turn will choose compatibility mode.
func (e *Engine) SessionWorkspaceStatus(ctx context.Context, session string) (mode, path string, err error) {
	pin, err := workspacePin(ctx, e.Pool, session)
	if err == nil && pin.Mode == "" {
		return "default", "", nil
	}
	return pin.Mode, pin.Path, err
}

func (e *Engine) CheckWorkspaceSession(ctx context.Context, session, cwd string) (string, error) {
	pin, err := workspacePin(ctx, e.Pool, session)
	if err != nil {
		return "", err
	}
	switch pin.Mode {
	case "":
		return "default", nil // legacy history only; the next admission initializes compatibility mode
	case "disabled":
		return "disabled", nil
	case "cwd":
		if e.workspaceOpen == nil {
			return "", ErrWorkspaceRefused
		}
		_, binding, closeRoot, err := e.workspaceOpen(cwd, true)
		if err != nil {
			return "", err
		}
		defer closeRoot()
		if binding.pin("cwd") != pin {
			return "", ErrWorkspaceRefused
		}
		return "", nil
	default:
		_, _, closeRoot, err := e.openWorkspace(pin)
		if err != nil {
			return "", err
		}
		closeRoot()
		return "", nil
	}
}

func (e *Engine) initWorkspace(ctx context.Context, tx pgx.Tx, session string) error {
	// A child with a missing or uninitialized parent pin can never choose
	// the operator default. JSONB copies the parent's exact stored value.
	_, err := tx.Exec(ctx, `UPDATE arclet_core.session s SET workspace_binding=CASE WHEN s.parent_id IS NULL THEN $2::jsonb
		ELSE coalesce((SELECT p.workspace_binding FROM arclet_core.session p WHERE p.id=s.parent_id), '{"mode":"disabled"}'::jsonb) END
		WHERE s.id=$1 AND s.workspace_binding IS NULL`, session, mustJSON(e.Workspace.pin("default")))
	return err
}

func (e *Engine) openWorkspace(pin sessionWorkspace) (map[string]Tool, WorkspaceBinding, func() error, error) {
	if pin.Mode != "cwd" && pin.Mode != "default" || pin.Mode == "default" && e.Workspace.pin("default") != pin {
		return nil, WorkspaceBinding{}, nil, ErrWorkspaceRefused
	}
	if e.workspaceOpen == nil {
		// Embedded registrations can only use their single explicit root.
		b := e.Workspace
		path, err := filepath.EvalSymlinks(pin.Path)
		info, statErr := os.Stat(pin.Path)
		if err == nil && statErr == nil && path == pin.Path && b.pin(pin.Mode) == pin && os.SameFile(b.Root, info) {
			return e.Tools, b, func() error { return nil }, nil
		}
		return nil, WorkspaceBinding{}, nil, ErrWorkspaceRefused
	}
	tools, binding, closeRoot, err := e.workspaceOpen(pin.Path, pin.Mode == "cwd")
	if err != nil {
		return nil, WorkspaceBinding{}, nil, err
	}
	if binding.pin(pin.Mode) != pin || pin.Mode == "default" && binding.Mount != e.Workspace.Mount {
		closeRoot()
		return nil, WorkspaceBinding{}, nil, ErrWorkspaceRefused
	}
	return tools, binding, closeRoot, nil
}

func readWorkspaceTool(name string) bool {
	return name == "read_file" || name == "list_dir" || name == "search"
}

func (e *Engine) scopedTool(name string) bool {
	return workspace.IsWrite(name) || name == runTestsName && e.runTests != nil || name == shellName && e.shell != nil ||
		readWorkspaceTool(name) && (e.workspaceOpen != nil || e.Workspace.Root != nil)
}

func (e *Engine) isStartupWorkspace(binding WorkspaceBinding) bool {
	pin := binding.pin("default")
	return pin.Mode == "default" && pin == e.Workspace.pin("default") && binding.Mount == e.Workspace.Mount
}

// lookupSessionTool uses the same verifier for offers, dispatch, approvals and
// projections. The cleanup belongs to the caller even when no tool was found.
func (e *Engine) lookupSessionTool(ctx context.Context, q contextQuery, session, name string, tool Tool, known, mcp bool) (Tool, WorkspaceBinding, func() error) {
	noop := func() error { return nil }
	if !known || mcp || !e.scopedTool(name) {
		return tool, WorkspaceBinding{}, noop
	}
	pin, err := workspacePin(ctx, q, session)
	if err != nil {
		return Tool{}, WorkspaceBinding{}, noop
	}
	reads, binding, closeRoot, err := e.openWorkspace(pin)
	if err != nil || (name == runTestsName || name == shellName) && !e.isStartupWorkspace(binding) {
		if closeRoot != nil {
			closeRoot()
		}
		return Tool{}, WorkspaceBinding{}, noop
	}
	switch {
	case readWorkspaceTool(name):
		tool = reads[name]
	case workspace.IsWrite(name):
		if !e.workspaceWriteEnabled() {
			closeRoot()
			return Tool{}, WorkspaceBinding{}, noop
		}
		_, closeWriter, err := e.openWorkspaceWriter(binding)
		if err != nil {
			closeRoot()
			return Tool{}, WorkspaceBinding{}, noop
		}
		closeWriter()
		tool.Scope = binding.Scope
	}
	return tool, binding, closeRoot
}

// The caller must resolve the built-in registration and workspace first.
func workspacePolicy(ctx context.Context, q contextQuery, session string, in toolInput, tool Tool) (string, error) {
	p, err := sessionToolRules(ctx, q, session)
	if err != nil {
		return "", err
	}
	decision := toolDecision(p, in.Tool, tool, false)
	if decision == ToolApproved && strings.HasPrefix(in.Authority, askOffer) {
		decision = ToolAsk
	}
	return decision, nil
}

func (e *Engine) sessionTool(ctx context.Context, q contextQuery, session, name string) (Tool, bool, bool, WorkspaceBinding, func() error) {
	t, known, mcp := e.registeredTool(name)
	t, binding, done := e.lookupSessionTool(ctx, q, session, name, t, known, mcp)
	return t, known && (t.Schema != nil || !e.scopedTool(name)), mcp, binding, done
}

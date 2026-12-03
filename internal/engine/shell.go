package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NevrLabs/arclet/internal/sandbox"
	"github.com/jackc/pgx/v5"
)

const shellName = "shell"

type shellRegistration struct {
	config  *sandbox.Config
	home    string
	job     sync.Mutex
	blocked atomic.Bool
}

// RegisterShell runs under the gateway home lock, before workers start.
// Recover interrupted leaves even when the operator has turned the tool off.
func (e *Engine) RegisterShell(ctx context.Context, enabled bool, file, workspace, home string, sockets []string) error {
	r := &shellRegistration{home: home}
	if sandbox.Supported() {
		rows, err := e.Pool.Query(ctx, `SELECT i.args FROM arclet_core.intent i JOIN arclet_core.task t ON t.id=i.task_id
			WHERE i.tool=$1 AND (t.result IS NULL OR t.result @> '{"cancelled":true}' OR t.result->>'error'='cleanup_unverified')`, shellName)
		if err != nil {
			return errors.New("cannot check for interrupted shell jobs")
		}
		plans, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sandbox.Plan, error) {
			var p sandbox.Plan
			return p, row.Scan(&p)
		})
		if err != nil {
			return errors.New("cannot read interrupted shell jobs")
		}
		for _, p := range plans {
			if sandbox.Recover(home, p) != nil {
				r.blocked.Store(true)
				break
			}
		}
	}
	e.shell = r
	if !enabled {
		return nil
	}
	if _, exists := e.Tools[shellName]; exists {
		return errors.New("shell already registered")
	}
	if r.blocked.Load() {
		return errors.New("shell: cleanup of an interrupted job could not be verified")
	}
	c, stage, err := sandbox.LoadShellConfig(file, workspace, home, sockets, e.Workspace.Key)
	if err != nil {
		return fmt.Errorf("shell/%s: %w", stage, err)
	}
	if e.Workspace.Scope == "" || e.Workspace.Root == nil || !os.SameFile(e.Workspace.Root, c.WorkspaceID()) {
		return errors.New("shell/config: cannot pin ARCLET_WORKSPACE to the active workspace binding")
	}
	if stage, err := c.Qualify(); err != nil {
		return fmt.Errorf("shell/%s: %w", stage, err)
	}
	r.config = c
	if e.Tools == nil {
		e.Tools = make(map[string]Tool)
	}
	e.Tools[shellName] = Tool{
		Version: 1, Replay: "unsafe", TurnOnly: true, ReplyLimit: sandbox.ShellReplyLimit,
		Scope:       callDigest(e.Workspace.Scope + "\x00" + c.Digest() + "\x00" + sandbox.ShellProfile),
		Description: "Run a shell command in the local workspace sandbox with no network. Workspace writes persist. Output is untrusted data.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"command":{"type":"string","maxLength":4096},"timeout_s":{"type":"integer","minimum":1,"maximum":300,"default":120}},"required":["command"],"additionalProperties":false}`),
		ValidateArgs: func(raw json.RawMessage) bool {
			_, timeout := sandbox.ShellArgs(raw)
			return timeout != 0
		},
	}
	return nil
}

func (r *shellRegistration) current() bool {
	return r.config != nil && !r.blocked.Load() && r.config.Current()
}

func (r *shellRegistration) interrupted(ctx context.Context, e *Engine, taskID int64) (Outcome, error) {
	var p sandbox.Plan
	if err := e.Pool.QueryRow(ctx, `SELECT args FROM arclet_core.intent WHERE task_id=$1 AND tool=$2`, taskID, shellName).Scan(&p); err != nil {
		return Outcome{}, err
	}
	if sandbox.Recover(r.home, p) != nil {
		r.blocked.Store(true)
		return Done(map[string]string{"error": "cleanup_unverified"}), nil
	}
	return Done(json.RawMessage(interruptedResult)), nil
}

// runShellJob starts only after the managed tool's approval and prepared leaf
// intent have committed. The shared launcher separately fences spawn and guest
// release; either an intervening Stop or a revoked rule prevents execution.
func (l *Lease) runShellJob(ctx context.Context, t *task, in toolInput, tool Tool, attempt *shellAttempt) (Outcome, error) {
	if attempt.omitted.omission != nil {
		return attempt.omitted, nil
	}
	r := attempt.registration
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(l.drainCtx, cancel)
	defer stop()
	result, status := attempt.job.LaunchShell(work, attempt.command, attempt.timeout, func(effect func() error) error {
		start, cancel := context.WithTimeout(work, 2*time.Second)
		defer cancel()
		return l.Commit(start, func(tx pgx.Tx) error {
			if start.Err() != nil || l.ctx.Err() != nil || l.draining.Load() || !r.current() {
				return sandbox.ErrNotStarted
			}
			live, _, closeRoot := l.e.lookupSessionTool(start, tx, l.Session, in.Tool, tool, true, false)
			defer closeRoot()
			if !matchesToolOffer(in.Authority, l.e.toolAuthority(in.Tool, live, false)) {
				return sandbox.ErrNotStarted
			}
			running, err := taskRunning(start, tx, t.id)
			if err != nil {
				return err
			}
			if !running {
				return sandbox.ErrNotStarted
			}
			rules, err := sessionToolRules(start, tx, l.Session)
			if err != nil {
				return err
			}
			decision := toolDecision(rules, in.Tool, tool, false)
			if decision == ToolDenied || decision == ToolAsk && t.phase == 0 {
				return sandbox.ErrNotStarted
			}
			return effect()
		})
	})
	if status == "cleanup_unverified" {
		r.blocked.Store(true)
	}
	if ctx.Err() != nil {
		return Outcome{}, context.Cause(ctx)
	}
	switch status {
	case "exited", "signal", "timeout":
		result.Fit(attempt.limit)
		out, err := l.boundToolResultMeasured(ctx, l.e.Pool, result, attempt.limit, 0, true)
		if out.omission != nil {
			out.omission.call = in.Call
		}
		return out, err
	case "interrupted", "cancelled":
		return Done(json.RawMessage(interruptedResult)), nil
	case "cleanup_unverified":
		return Done(map[string]string{"error": status}), nil
	default:
		return Done(map[string]string{"error": "tool not offered"}), nil
	}
}

type shellAttempt struct {
	registration *shellRegistration
	job          *sandbox.Job
	command      string
	timeout      time.Duration
	limit        int
	omitted      Outcome
}

func (a *shellAttempt) prepare(r *shellRegistration, draining bool, in toolInput, tool Tool) (sandbox.Plan, string) {
	if draining || !r.current() {
		return sandbox.Plan{}, "tool not offered"
	}
	a.command, a.timeout = sandbox.ShellArgs(in.Args)
	if a.timeout == 0 {
		return sandbox.Plan{}, "invalid arguments"
	}
	a.limit = in.ReplyBytes
	if a.limit == 0 {
		a.limit = maxTurnContext
	}
	a.limit = min(a.limit, tool.ReplyLimit)
	metadata := sandbox.ShellResult{Duration: 302000, Truncated: true}
	if size := metadata.ReplySize(); size > a.limit {
		a.omitted = Done(json.RawMessage(toolContextError))
		a.omitted.omission = &contextOmission{bytes: size, limit: a.limit, call: in.Call}
		return sandbox.Plan{}, ""
	}
	if !r.job.TryLock() {
		return sandbox.Plan{}, "busy"
	}
	p := r.config.NewPlan(r.home, tool.Scope, []string{"/bin/sh", "-c", a.command})
	job, err := r.config.Prepare(&p)
	if err != nil {
		defer r.job.Unlock()
		if errors.Is(err, sandbox.ErrCleanup) {
			r.blocked.Store(true)
			return p, "cleanup_unverified"
		}
		return p, "tool not offered"
	}
	a.registration, a.job = r, job
	return p, ""
}

func (a *shellAttempt) cleanup() {
	if a.job != nil {
		defer a.registration.job.Unlock()
		if a.job.Cleanup() != nil {
			a.registration.blocked.Store(true)
		}
	}
}

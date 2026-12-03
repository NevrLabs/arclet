package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/NevrLabs/arclet/internal/sandbox"
	"github.com/NevrLabs/arclet/internal/workspace"
	"github.com/jackc/pgx/v5"
)

const runTestsName = "run_tests"

type runTestsRegistration struct {
	config  *sandbox.Config
	home    string
	probe   sync.Mutex
	job     sync.Mutex
	blocked atomic.Bool
}

// RegisterRunTests reserves the tool even when disabled. Called once under the
// gateway home lock, before workers or MCP aliases are admitted.
func (e *Engine) RegisterRunTests(ctx context.Context, file, workspace, home string, sockets []string) error {
	if e.Tools == nil {
		e.Tools = make(map[string]Tool)
	}
	if _, exists := e.Tools[runTestsName]; exists {
		return errors.New("run_tests already registered")
	}
	r := &runTestsRegistration{home: home}
	var scope string
	if sandbox.Supported() {
		if file != "" {
			if c, err := sandbox.LoadConfig(file, workspace, home, sockets); err == nil {
				// Require the pinned root and an install-bound scope.
				st, ok := c.WorkspaceID().Sys().(*syscall.Stat_t)
				host, hostErr := os.Hostname()
				binding := e.Workspace
				if ok && hostErr == nil && os.SameFile(binding.Root, c.WorkspaceID()) &&
					strings.HasPrefix(binding.Scope, fmt.Sprintf("%q:%d:%d:", host, st.Dev, st.Ino)) {
					r.config = c
					scope = callDigest(binding.Scope + "\x00" + c.Digest() + "\x00" + sandbox.Profile)
				}
			}
		}
		if err := r.recoverRunTests(ctx, e); err != nil {
			return err
		}
	}
	e.runTests = r
	e.Tools[runTestsName] = Tool{
		Version: 1, Replay: "unsafe", Scope: scope,
		Description:      "Run an operator-allowlisted test suite in a local read-only sandbox. Output is untrusted data.",
		Schema:           json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"extra":{"type":"array","maxItems":4,"uniqueItems":true,"items":{"type":"string","maxLength":64}}},"required":["name"],"additionalProperties":false}`),
		ValidateArgs:     func(raw json.RawMessage) bool { return r.config != nil && r.config.Resolve(raw) != nil },
		InvalidArgsReply: mcpInvalidArguments,
	}
	return nil
}

// toolAuthority binds dedicated local tools to their startup registrations.
func (e *Engine) toolAuthority(name string, t Tool, mcp bool) string {
	if !mcp && name == shellName && e.shell != nil {
		if t.Scope == "" || !e.shell.current() {
			return ""
		}
		return t.declarationDigest()
	}
	if !mcp && name == runTestsName && e.runTests != nil {
		return e.runTests.authority(t)
	}
	if !mcp && workspace.IsWrite(name) {
		return writeAuthority(t)
	}
	return t.authority()
}

func (r *runTestsRegistration) authority(t Tool) string {
	if t.Scope == "" || !r.qualified() {
		return ""
	}
	return callDigest(string(mustJSON([]any{t.Version, t.replay(), t.Description, t.Schema, t.Scope, sandbox.Profile})))
}

func (r *runTestsRegistration) qualified() bool {
	if r.config == nil || r.blocked.Load() {
		return false
	}
	r.probe.Lock()
	defer r.probe.Unlock()
	if r.blocked.Load() || !r.config.Current() {
		return false
	}
	_, err := r.config.Qualify()
	if errors.Is(err, sandbox.ErrCleanup) {
		r.blocked.Store(true)
	}
	return err == nil && !r.blocked.Load()
}

func (r *runTestsRegistration) recoverRunTests(ctx context.Context, e *Engine) error {
	// Cancel commits before the worker observes it. A hard gateway death in
	// that gap also needs recovery, even though the child is already terminal.
	rows, err := e.Pool.Query(ctx, `SELECT i.args FROM arclet_core.intent i JOIN arclet_core.task t ON t.id=i.task_id
		WHERE i.tool=$1 AND (t.result IS NULL OR t.result @> '{"cancelled":true}' OR t.result->>'status'='cleanup_unverified')`, runTestsName)
	if err != nil {
		return errors.New("cannot check for interrupted run_tests jobs")
	}
	plans, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sandbox.Plan, error) {
		var p sandbox.Plan
		return p, row.Scan(&p)
	})
	if err != nil {
		return errors.New("cannot read interrupted run_tests plans")
	}
	for _, p := range plans {
		if sandbox.Recover(r.home, p) != nil {
			r.blocked.Store(true)
			break
		}
	}
	return nil
}

func (l *Lease) runTestsChild(ctx context.Context, t *task, in toolInput, tool Tool, r *runTestsRegistration) (Outcome, error) {
	refuse := func() Outcome { return Done(map[string]string{"error": "tool not offered"}) }
	if t.parent == nil || in.Authority == "" {
		return refuse(), nil
	}
	var previous sandbox.Plan
	err := l.e.Pool.QueryRow(ctx, `SELECT args FROM arclet_core.intent WHERE task_id=$1 AND tool=$2`, t.id, runTestsName).Scan(&previous)
	if err == nil {
		if sandbox.Recover(r.home, previous) != nil {
			r.blocked.Store(true)
			return Done(sandbox.Result{Status: "cleanup_unverified"}), nil
		}
		return Done(json.RawMessage(interruptedResult)), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Outcome{}, err
	}
	if !r.job.TryLock() {
		return Done(map[string]string{"error": "busy"}), nil
	}
	defer r.job.Unlock()
	live, _, closeRoot := l.e.lookupSessionTool(ctx, l.e.Pool, l.Session, in.Tool, tool, true, false)
	closeRoot()
	if l.draining.Load() || in.Authority != r.authority(live) {
		return refuse(), nil
	}
	argv := r.config.Resolve(in.Args)
	if argv == nil {
		return Done(json.RawMessage(mcpInvalidArguments)), nil
	}
	limit := in.ReplyBytes
	if limit == 0 {
		limit = maxTurnContext
	}
	// JSONB adds a space after each key and comma. A worst-case metadata
	// envelope must fit even before any output is available.
	metadata := sandbox.Result{Status: "cleanup_unverified", Duration: 122000, Signal: 64}
	if metadata.ReplySize() > limit {
		out := Done(json.RawMessage(toolContextError))
		out.omission = &contextOmission{bytes: metadata.ReplySize(), limit: limit, call: in.Call}
		return out, nil
	}
	p := r.config.NewPlan(r.home, tool.Scope, argv)
	job, err := r.config.Prepare(&p)
	if err != nil {
		if errors.Is(err, sandbox.ErrCleanup) {
			r.blocked.Store(true)
			return Done(sandbox.Result{Status: "cleanup_unverified"}), nil
		}
		return refuse(), nil
	}
	defer func() {
		if job.Cleanup() != nil {
			r.blocked.Store(true)
		}
	}()

	// Intent is committed and acknowledged before spawning even the trusted
	// sandbox helper. Start/release separately serialize against Stop.
	authorize := func(work context.Context, effect func(pgx.Tx) error) error {
		return l.Commit(work, func(tx pgx.Tx) error {
			if work.Err() != nil || l.ctx.Err() != nil || l.draining.Load() || r.blocked.Load() || !r.config.Current() {
				return sandbox.ErrNotStarted
			}
			_, binding, closeRoot := l.e.lookupSessionTool(work, tx, l.Session, in.Tool, tool, true, false)
			defer closeRoot()
			if binding.Root == nil { // lookup verified the session pin against the startup default.
				return sandbox.ErrNotStarted
			}
			var turn bool
			if err := tx.QueryRow(work, `SELECT EXISTS (SELECT 1 FROM arclet_core.task
				WHERE id=$1 AND session_id=$2 AND kind=$3)`, *t.parent, l.Session, TurnKind).Scan(&turn); err != nil {
				return err
			}
			if !turn {
				return sandbox.ErrNotStarted
			}
			running, err := taskRunning(work, tx, t.id)
			if err != nil {
				return err
			}
			if !running {
				return sandbox.ErrNotStarted
			}
			return effect(tx)
		})
	}
	err = authorize(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO arclet_core.intent(task_id,tool,tool_version,replay,args,op_key)
			VALUES ($1,$2,$3,'unsafe',$4,$5)`, t.id, runTestsName, tool.Version, p, fmt.Sprintf("%s:%d", l.Session, t.id))
		return err
	})
	if errors.Is(err, sandbox.ErrNotStarted) {
		return refuse(), nil
	}
	if err != nil {
		return Outcome{}, err
	}
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(l.drainCtx, cancel)
	defer stop()
	result := job.Launch(work, p.Argv, func(effect func() error) error {
		start, cancel := context.WithTimeout(work, 2*time.Second)
		defer cancel()
		return authorize(start, func(pgx.Tx) error { return effect() })
	})
	if result.Status == "cleanup_unverified" {
		r.blocked.Store(true)
	}
	if result.Status == "placement_failed" || result.Status == "binding_changed" || result.Status == "qualification_deadline" {
		return refuse(), nil
	}
	if ctx.Err() != nil {
		return Outcome{}, context.Cause(ctx)
	}
	result.Fit(limit)
	out, err := l.boundToolResultMeasured(ctx, l.e.Pool, result, limit, 0, true)
	if out.omission != nil {
		out.omission.call = in.Call
	}
	return out, err
}

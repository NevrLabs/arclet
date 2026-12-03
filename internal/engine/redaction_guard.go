package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/NevrLabs/arclet/internal/redact"
	"github.com/NevrLabs/arclet/internal/sandbox"
	"github.com/NevrLabs/arclet/internal/workspace"
	"github.com/jackc/pgx/v5"
)

// A marker is never authority to start an effect. A durable intent is only
// authority to verify or retire the work that an earlier attempt started.
func (l *Lease) refuseToolPlaceholder(ctx context.Context, t *task, in toolInput) error {
	out := Done(json.RawMessage(redact.PlaceholderReply))
	var priorWrite bool
	err := l.Commit(ctx, func(tx pgx.Tx) error {
		running, err := taskRunning(ctx, tx, t.id)
		if err != nil || !running {
			return err
		}
		var tool, replay, key string
		var raw json.RawMessage
		err = tx.QueryRow(ctx, `SELECT tool,replay,op_key,args FROM arclet_core.intent WHERE task_id=$1`, t.id).Scan(&tool, &replay, &key, &raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out = Done(json.RawMessage(interruptedResult))
		priorWrite = workspace.IsWrite(in.Tool)
		if priorWrite {
			return nil // workspace recovery verifies its own intent and lease fences
		}
		switch tool {
		case shellName, runTestsName:
			var home, profile string
			if tool == shellName && l.e.shell != nil {
				home, profile = l.e.shell.home, sandbox.ShellProfile
			}
			if tool == runTestsName && l.e.runTests != nil {
				home, profile = l.e.runTests.home, sandbox.Profile
			}
			current, err := leaseCurrent(ctx, tx, l.Session, l.e.Runtime, l.Gen)
			if err != nil {
				return err
			}
			if !current || ctx.Err() != nil || l.ctx.Err() != nil {
				return errOr(ctx, ErrFenced)
			}
			var plan sandbox.Plan
			if home == "" || replay != "unsafe" || key != fmt.Sprintf("%s:%d", l.Session, t.id) ||
				json.Unmarshal(raw, &plan) != nil || plan.Profile != profile || sandbox.Recover(home, plan) != nil {
				if tool == shellName {
					if l.e.shell != nil {
						l.e.shell.blocked.Store(true)
					}
					out = writeError("cleanup_unverified", false)
				} else {
					if l.e.runTests != nil {
						l.e.runTests.blocked.Store(true)
					}
					out = Done(sandbox.Result{Status: "cleanup_unverified"})
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if priorWrite {
		return l.runWorkspaceWrite(ctx, t, in, true)
	}
	return l.finish(ctx, t, out, nil)
}

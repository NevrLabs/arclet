package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/jackc/pgx/v5"
)

func fixtureWorkspacePin(t *testing.T, e *Engine, session, mode, root, scope string) {
	t.Helper()
	pin := map[string]string{"mode": mode}
	if mode != "disabled" {
		info, err := os.Stat(root)
		must(t, err)
		st := info.Sys().(*syscall.Stat_t)
		pin["path"], pin["scope"] = root, scope
		pin["dev"], pin["ino"] = fmt.Sprint(uint64(st.Dev)), fmt.Sprint(uint64(st.Ino))
	}
	_, err := e.Pool.Exec(t.Context(), `UPDATE arclet_core.session SET workspace_binding=$2::jsonb WHERE id=$1 AND workspace_binding IS NULL`, session, mustJSON(pin))
	must(t, err)
}

func workspaceTurn(t *testing.T, e *Engine, session, request, tool, args string) (*Lease, int64) {
	t.Helper()
	e.Model = &toolModel{step: func(msgs []wireMsg) (string, string) {
		if msgs[len(msgs)-1].Role == "user" {
			return "", "[" + callJSON("c", tool, args) + "]"
		}
		return "finished", ""
	}}
	id, err := e.SubmitTurn(t.Context(), session, request, tool, "")
	must(t, err)
	l, err := e.Acquire(t.Context(), session)
	must(t, err)
	return l, id
}

func workspaceChild(t *testing.T, e *Engine, id int64) int64 {
	t.Helper()
	return q[int64](t, e, `SELECT id FROM arclet_core.task WHERE parent_id=$1 AND kind='tool'`, id)
}

func TestSessionWorkspaceReadIntentRejectsOtherRoot(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(fmt.Sprintf("replace=%t", replace), func(t *testing.T) {
			ctx := t.Context()
			e := newEngine(t, newDB(t), "read-replay", fastLimits())
			fixture, root, _ := workspaceBindingFixture(t)
			e.Workspace = fixture.Workspace
			must(t, os.WriteFile(filepath.Join(root, "same.txt"), []byte("A"), 0600))
			readRoot, err := os.OpenRoot(root)
			must(t, err)
			t.Cleanup(func() { must(t, readRoot.Close()) })
			calls := 0
			read := schemaTool("safe", func(ctx context.Context, _ json.RawMessage, _ string) (any, error) {
				calls++
				data, err := readRoot.ReadFile("same.txt")
				return string(data), err
			})
			read.Scope = e.Workspace.Scope
			e.Tools["read_file"] = read
			must(t, e.CreateSession(ctx, "a"))
			fixtureWorkspacePin(t, e, "a", "cwd", root, read.Scope)
			l, id := workspaceTurn(t, e, "a", "r", "read_file", `{"path":"same.txt"}`)
			drive, cancel := context.WithCancelCause(ctx)
			lost := errors.New("lost read settlement")
			e.afterTool = func() { cancel(lost) }
			if err := l.Drive(drive); !errors.Is(err, lost) {
				t.Fatalf("read fixture missed committed intent: %v", err)
			}
			must(t, l.Release(ctx))
			child := workspaceChild(t, e, id)
			const intent = `SELECT op_key FROM arclet_core.intent WHERE task_id=$1`
			key := q[string](t, e, intent, child)
			if replace {
				moved := filepath.Join(t.TempDir(), "moved")
				must(t, os.Rename(root, moved))
				must(t, os.Mkdir(root, 0700))
				must(t, os.WriteFile(filepath.Join(root, "same.txt"), []byte("B"), 0600))
			}
			e.afterTool = nil
			subagentDrive(t, e, "a")
			wantEq(t, "same intent", q[string](t, e, intent, child), key)
			if replace {
				wantEq(t, "dispatches after replacing physical root", calls, 1)
				wantJSON(t, e, child, interruptedJSON)
			} else {
				wantEq(t, "same-root replay", calls, 2)
				wantJSON(t, e, child, `"A"`)
			}
		})
	}
}

func TestSessionWorkspaceWriteReplayKeepsOriginalRoot(t *testing.T) {
	for _, point := range []string{"intent_ack", "renamed"} {
		t.Run(point, func(t *testing.T) {
			ctx := t.Context()
			drive, cancel := context.WithCancelCause(ctx)
			lost := errors.New("lost write attempt")
			var events []string
			e, root, _ := newWorkspaceWriteTestEngine(t, true, func(_ context.Context, event, _ string) error {
				events = append(events, event)
				if event == point {
					cancel(lost)
					return lost
				}
				return nil
			})
			must(t, e.CreateSession(ctx, "a"))
			fixtureWorkspacePin(t, e, "a", "cwd", root, e.Workspace.Scope)
			l, id := workspaceTurn(t, e, "a", "r", "write_file", `{"path":"same.txt","content":"A"}`)
			if err := l.Drive(drive); !errors.Is(err, lost) {
				t.Fatalf("fixture missed %s: %v", point, err)
			}
			must(t, l.Release(ctx))
			child := workspaceChild(t, e, id)
			const journal = `SELECT disposition FROM arclet_core.workspace_undo JOIN arclet_core.intent USING (op_key) WHERE task_id=$1`
			wantEq(t, "committed journal", q[string](t, e, journal, child), "pending")
			must(t, os.Rename(root, filepath.Join(t.TempDir(), "moved")))
			must(t, os.Mkdir(root, 0700))
			target := filepath.Join(root, "same.txt")
			must(t, os.WriteFile(target, []byte("B"), 0600))
			events = nil
			subagentDrive(t, e, "a")
			wantEq(t, "journal still unresolved", q[string](t, e, journal, child), "pending")
			data, err := os.ReadFile(target)
			must(t, err)
			wantEq(t, "replacement unmodified", string(data), "B")
			if len(events) != 0 {
				t.Errorf("stale root reached writer boundaries %v; refuse before opening/locking writer", events)
			}
			wantJSON(t, e, child, `{"error":"workspace_effect_unconfirmed","interrupted":true}`)
		})
	}
}

func TestSessionWorkspaceChildInheritsBinding(t *testing.T) {
	for _, mode := range []string{"cwd", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			dsn := newDB(t)
			e := newEngine(t, dsn, "child-workspace", fastLimits())
			fixture, root, _ := workspaceBindingFixture(t)
			e.Workspace = fixture.Workspace
			must(t, os.WriteFile(filepath.Join(root, "same.txt"), []byte("project-A"), 0600))
			calls := 0
			read := schemaTool("safe", func(_ context.Context, _ json.RawMessage, _ string) (any, error) {
				calls++
				data, err := os.ReadFile(filepath.Join(root, "same.txt"))
				return string(data), err
			})
			read.Scope = e.Workspace.Scope
			e.Tools["read_file"] = read
			subagentTools(t, e)
			must(t, e.CreateSession(ctx, "parent"))
			fixtureWorkspacePin(t, e, "parent", mode, root, e.Workspace.Scope)
			_, err := e.SubmitTurn(ctx, "parent", "first", "fixture", "")
			must(t, err)
			child, err := e.submitChild(ctx, "parent", "workspace", sessionStart, childArgs{Prompt: "read fixture"}, nil)
			must(t, err)
			var receipt struct{ Session string }
			must(t, json.Unmarshal(mustJSON(child), &receipt))
			const query = `SELECT coalesce(workspace_binding::text,'') FROM arclet_core.session WHERE id=$1`
			parentPin := q[string](t, e, query, "parent")
			wantEq(t, "child bound at creation to parent", q[string](t, e, query, receipt.Session), parentPin)
			worker := newEngine(t, dsn, "restarted-child-worker", fastLimits())
			worker.Workspace, worker.Tools = e.Workspace, e.Tools
			worker.Model = &toolModel{step: oneRound(callJSON("c", "read_file", `{"path":"same.txt"}`))}
			subagentDrive(t, worker, receipt.Session)
			l, id := workspaceTurn(t, worker, receipt.Session, "second", "read_file", `{"path":"same.txt"}`)
			defer l.Release(ctx)
			must(t, l.Drive(ctx))
			wantEq(t, "child's binding after follow-up", q[string](t, e, query, receipt.Session), parentPin)
			if mode == "cwd" {
				wantEq(t, "first and later child dispatches", calls, 2)
				wantJSON(t, e, workspaceChild(t, e, id), `"project-A"`)
			} else {
				wantEq(t, "disabled child dispatches", calls, 0)
			}
		})
	}
}

func TestWorkspaceNestedRootsShareWriteFence(t *testing.T) {
	ctx := t.Context()
	drive, cancel := context.WithCancelCause(ctx)
	lost := errors.New("unsettled ancestor intent")
	e, root, home := newWorkspaceWriteTestEngine(t, true, func(_ context.Context, event, _ string) error {
		if event == "intent_ack" {
			cancel(lost)
			return lost
		}
		return nil
	})
	inner := filepath.Join(root, "descendant")
	must(t, os.Mkdir(inner, 0700))
	must(t, e.CreateSession(ctx, "a"))
	fixtureWorkspacePin(t, e, "a", "cwd", root, e.Workspace.Scope)
	la, ida := workspaceTurn(t, e, "a", "r", "write_file", `{"path":"descendant/same.txt","content":"A"}`)
	if err := la.Drive(drive); !errors.Is(err, lost) {
		t.Fatalf("fixture missed ancestor intent: %v", err)
	}
	must(t, la.Release(ctx))
	a := workspaceChild(t, e, ida)
	wantEq(t, "ancestor intent pending", q[string](t, e, `SELECT disposition FROM arclet_core.workspace_undo JOIN arclet_core.intent USING (op_key) WHERE task_id=$1`, a), "pending")
	// The predecessor can configure only one root per engine; use the same DB
	// and install with a second engine to reach its actual overlap predicate.
	b := &Engine{Pool: e.Pool, Runtime: "descendant", Lim: fastLimits(), noRenew: true, standing: e.standing}
	clearKey, err := b.BindRedaction(ctx, e.redactKey)
	must(t, err)
	defer clearKey()
	rootInfo, err := os.Stat(inner)
	must(t, err)
	homeInfo, err := os.Stat(home)
	must(t, err)
	host, err := os.Hostname()
	must(t, err)
	r, h := rootInfo.Sys().(*syscall.Stat_t), homeInfo.Sys().(*syscall.Stat_t)
	b.Workspace = WorkspaceBinding{Root: rootInfo, Path: inner, Scope: fmt.Sprintf("%q:%d:%d:%d:%d", host, r.Dev, r.Ino, h.Dev, h.Ino)}
	b.ConfigureSessionWorkspaces(nil, b.Workspace, false, nil, true)
	must(t, b.CreateSession(ctx, "b"))
	fixtureWorkspacePin(t, b, "b", "cwd", inner, b.Workspace.Scope)
	lb, idb := workspaceTurn(t, b, "b", "r", "write_file", `{"path":"same.txt","content":"B"}`)
	must(t, lb.Drive(ctx))
	must(t, lb.Release(ctx))
	child := workspaceChild(t, b, idb)
	if result := rawResult(t, b, child); !strings.Contains(result, "workspace_write_in_progress") {
		t.Errorf("descendant ignored unresolved ancestor intent: %s", result)
	}
	wantEq(t, "no descendant intent", q[int](t, b, `SELECT count(*) FROM arclet_core.intent WHERE task_id=$1`, child), 0)
	_, err = os.Stat(filepath.Join(inner, "same.txt"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("descendant wrote before ancestor settled: %v", err)
	}

	// Use the shipping single-engine dispatcher for the install mutex. The
	// held lock represents another root's active write/settlement window.
	ancestor := e.Workspace
	e.workspaceOpen = func(path string, _ bool) (map[string]Tool, WorkspaceBinding, func() error, error) {
		for _, binding := range []WorkspaceBinding{ancestor, b.Workspace} {
			if binding.Path == path {
				return nil, binding, func() error { return nil }, nil
			}
		}
		return nil, WorkspaceBinding{}, nil, ErrWorkspaceRefused
	}
	e.workspaceWriteLock.Lock()
	func() {
		defer e.workspaceWriteLock.Unlock()
		lb, id := workspaceTurn(t, e, "b", "held", "write_file", `{"path":"same.txt","content":"B"}`)
		defer lb.Release(ctx)
		must(t, lb.Drive(ctx))
		if got := rawResult(t, e, workspaceChild(t, e, id)); !strings.Contains(got, "workspace_lock_unavailable") {
			t.Fatalf("descendant did not take the install lock: %s", got)
		}
	}()
	e.writeObserve = nil
	la, err = e.Acquire(ctx, "a")
	must(t, err)
	must(t, la.Drive(ctx))
	must(t, la.Release(ctx))
	wantJSON(t, e, a, `{"status":"written"}`)
	lb, idb = workspaceTurn(t, e, "b", "after", "write_file", `{"path":"same.txt","content":"B"}`)
	must(t, lb.Drive(ctx))
	must(t, lb.Release(ctx))
	wantJSON(t, e, workspaceChild(t, e, idb), `{"status":"written"}`)
	if err := e.UndoWorkspaceWrite(ctx, home, fmt.Sprintf("a:%d", a), a); !errors.Is(err, errUndoRefused) {
		t.Fatalf("superseded ancestor undo: %v", err)
	}
}

func TestSessionWorkspaceMigrationAndCLIDefault(t *testing.T) {
	ctx := t.Context()
	pool, err := Connect(ctx, newEmptyDB(t), fastLimits())
	must(t, err)
	defer pool.Close()
	e := &Engine{Pool: pool, Runtime: "workspace-compat", Lim: fastLimits()}
	must(t, pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		for i := range 17 {
			data := migrationBytes(i)
			if _, err := tx.Exec(ctx, string(data), pgx.QueryExecModeSimpleProtocol); err != nil {
				return err
			}
			if i == 0 {
				if _, err := tx.Exec(ctx, createLedger); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO arclet_core.schema_version VALUES ($1,$2)`, i+1, callDigest(string(data))); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO arclet_core.session(id) VALUES ('legacy');
			INSERT INTO arclet_core.lease(session_id) VALUES ('legacy');
			INSERT INTO arclet_core.entry(session_id,kind,body) VALUES ('legacy','user','{"text":"keep"}');`, pgx.QueryExecModeSimpleProtocol)
		return err
	}))
	wantEq(t, "0017 catalog", q[string](t, e, catalogSQL), "66ab66853ee1820add5c27b25905717b0bcbd70f956dd86cfbd6c9f277b876e7")
	steps, err := Migrate(ctx, e.Pool, false, nil)
	must(t, err)
	wantEq(t, "upgrade applied 0018 through 0022", strings.Join(steps, ","), "apply 0018_session_workspace.sql,apply 0019_session_approval_mode.sql,apply 0020_intent_approval_attribution.sql,apply 0021_context_estimate.sql,apply 0022_session_reasoning.sql,apply 0023_delivery_lineage.sql,apply 0024_workspace_abandoned.sql,apply 0025_workspace_patch.sql")
	wantEq(t, "legacy approval default", q[string](t, e, `SELECT approval_mode FROM arclet_core.session WHERE id='legacy'`), ApprovalAcceptEdits)
	wantEq(t, "legacy history", q[string](t, e, `SELECT body->>'text' FROM arclet_core.entry WHERE session_id='legacy'`), "keep")
	fixture, root, _ := workspaceBindingFixture(t)
	e.Workspace = fixture.Workspace
	const query = `SELECT coalesce(workspace_binding::text,'') FROM arclet_core.session WHERE id=$1`
	wantEq(t, "legacy session has no inferred pin", q[string](t, e, query, "legacy"), "")
	_, err = e.SubmitTurn(ctx, "legacy", "r", "ordinary turn", "")
	must(t, err)
	pin := q[string](t, e, query, "legacy")
	if !strings.Contains(pin, `"default"`) || !strings.Contains(pin, root) {
		t.Errorf("ordinary admission left default unbound: %q", pin)
	}
	off := &Engine{Pool: e.Pool, Runtime: "no-workspace", Lim: fastLimits()}
	must(t, off.CreateSession(ctx, "no-root"))
	_, err = off.SubmitTurn(ctx, "no-root", "r", "ordinary turn", "")
	must(t, err)
	if !strings.Contains(q[string](t, e, query, "no-root"), `"disabled"`) {
		t.Error("ordinary admission did not pin disabled without a configured default")
	}
	_, err = off.SubmitTurn(ctx, "legacy", "next", "ordinary turn", "")
	must(t, err)
	wantEq(t, "changed default did not redirect binding", q[string](t, e, query, "legacy"), pin)
}

func TestSessionWorkspaceApprovalRefusesDrift(t *testing.T) {
	ctx := t.Context()
	e, root, _ := newWorkspaceWriteTestEngine(t, false, nil)
	must(t, e.CreateSession(ctx, "a"))
	fixtureWorkspacePin(t, e, "a", "cwd", root, e.Workspace.Scope)
	must(t, os.WriteFile(filepath.Join(root, "same.txt"), []byte("before"), 0600))
	l, id := workspaceTurn(t, e, "a", "r", "edit_file", `{"path":"same.txt","old_string":"before","new_string":"after"}`)
	defer l.Release(ctx)
	must(t, l.Drive(ctx))
	raw, err := e.PendingApproval(ctx, "a", "r")
	must(t, err)
	var d approvalDescriptor
	must(t, json.Unmarshal(raw, &d))
	must(t, os.Rename(root, filepath.Join(t.TempDir(), "moved")))
	must(t, os.Mkdir(root, 0700))
	if got, err := e.PendingApproval(ctx, "a", "r"); err == nil && len(got) != 0 {
		t.Error("pending approval retained write authority after root drift")
	}
	st, err := e.Signal(ctx, "a", "r", "reviewer", d.Task, d.Wait, d.Name, d.Bind, "allow_once")
	if err == nil && st == Delivered {
		t.Error("approval granted after root drift")
	}
	must(t, pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		cards, _, err := e.ReadToolCards(ctx, tx, "a", "r", id, true)
		must(t, err)
		wantEq(t, "display-only edit card count", len(cards), 1)
		for _, card := range cards {
			if len(card.Locations) != 0 || card.Diff != nil {
				t.Error("tool card projected stale workspace authority")
			}
		}
		return nil
	}))
}

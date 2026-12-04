package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/memory"
)

// Implementation-review fixes (REQUIRED 1, 2, 3, 5). Each arm pins one guard
// at the level that now owns it: the approval publication boundary, the
// delegated-admission edge, the new-row branch and the argument validator.

// TestScheduleFiredTurnMemoryRefused is REQUIRED 1's blocker: the standing
// memory producer parks through its own path, so the boundary itself must
// refuse, not each caller.
func TestScheduleFiredTurnMemoryRefused(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "sched-memory", fastLimits())
	home := t.TempDir()
	must(t, os.Chmod(home, 0700))
	must(t, e.BindStandingMemory(ctx, home, func() bool { return true }))
	must(t, e.RegisterScheduleTools())
	must(t, e.CreateSession(ctx, "s"))
	const seeded = `[{"id":"42","kind":"memory","text":"old target"}]`
	_, err := e.Pool.Exec(ctx, `UPDATE arclet_core.standing_memory SET revision=1, entries=$1::jsonb`, seeded)
	must(t, err)
	id, err := e.AddSchedule(ctx, "s", "cli", "sched probe", "", "UTC", ptr(time.Now().Add(-time.Minute)))
	must(t, err)
	scheduleCall(t, e, memory.ToolName, `{"action":"replace","kind":"memory","match":"target","text":"updated"}`)
	wantEq(t, "admitted", fireNow(t, e, id), 1)
	drainTurn(t, e, "s")
	root := q[int64](t, e, `SELECT task_id FROM arclet_core.submission WHERE request_id LIKE 'sched-%'`)
	wantEq(t, "sleeping tasks", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE state='sleeping'`), 0)
	wantEq(t, "approval descriptors", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE checkpoint ? 'approval'`), 0)
	wantEq(t, "intents", scheduleIntents(t, e), 0)
	wantEq(t, "memory unchanged", q[bool](t, e, `SELECT revision=1 AND entries=$1::jsonb FROM arclet_core.standing_memory`, seeded), true)
	wantEq(t, "refusal", q[bool](t, e, `SELECT result::text LIKE '%approval unavailable in a scheduled turn%' FROM arclet_core.task
		WHERE parent_id=$1 AND kind='tool'`, root), true)
	wantEq(t, "root completed", q[string](t, e, `SELECT state FROM arclet_core.task WHERE id=$1`, root), "done")
}

// TestScheduleApprovalOriginFailsClosed is REQUIRED 1's read-failure arm: the
// origin lookup runs in the publication transaction and a failure never
// publishes a wait.
func TestScheduleApprovalOriginFailsClosed(t *testing.T) {
	e, root, _ := newWorkspaceWriteTestEngine(t, true, func(context.Context, string, string) error { return nil })
	must(t, e.RegisterScheduleTools())
	must(t, e.CreateSession(t.Context(), "s"))
	_, err := e.SetSessionApprovalMode(t.Context(), "s", "ask")
	must(t, err)
	id, err := e.AddSchedule(t.Context(), "s", "cli", "sched probe", "", "UTC", ptr(time.Now().Add(-time.Minute)))
	must(t, err)
	e.firedLookup = func(context.Context, contextQuery, int64) (bool, error) {
		return false, errors.New("origin read failed")
	}
	scheduleCall(t, e, "write_file", `{"path":"note.txt","content":"scheduled"}`)
	wantEq(t, "admitted", fireNow(t, e, id), 1)
	drainTurn(t, e, "s")
	if _, err := os.Stat(filepath.Join(root, "note.txt")); !os.IsNotExist(err) {
		t.Fatalf("an unattended write applied while the origin read failed: %v", err)
	}
	wantEq(t, "sleeping tasks", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE state='sleeping'`), 0)
	wantEq(t, "approval descriptors", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE checkpoint ? 'approval'`), 0)
	wantEq(t, "neutral refusal", q[bool](t, e, `SELECT result = '{"error":"approval unavailable"}'::jsonb FROM arclet_core.task
		WHERE parent_id=(SELECT task_id FROM arclet_core.submission WHERE request_id LIKE 'sched-%') AND kind='tool'`), true)
}

// TestScheduleOriginSQLFailureRefuses is F1: the origin read is isolated in a
// savepoint, so a statement that really aborts in PostgreSQL still commits the
// refusal and the parent wake, with no wait.
func TestScheduleOriginSQLFailureRefuses(t *testing.T) {
	e, root, _ := newWorkspaceWriteTestEngine(t, true, func(context.Context, string, string) error { return nil })
	must(t, e.RegisterScheduleTools())
	must(t, e.CreateSession(t.Context(), "s"))
	_, err := e.SetSessionApprovalMode(t.Context(), "s", "ask")
	must(t, err)
	var aborted atomic.Bool
	e.firedLookup = func(ctx context.Context, q contextQuery, task int64) (bool, error) {
		if aborted.CompareAndSwap(false, true) {
			var n int
			return false, q.QueryRow(ctx, `SELECT 1/0`).Scan(&n)
		}
		return false, nil
	}
	scheduleCall(t, e, "write_file", `{"path":"note.txt","content":"human"}`)
	id, l := scheduleTurn(t, e, "s", "r", "write it")
	must(t, l.Release(t.Context()))
	if _, err := os.Stat(filepath.Join(root, "note.txt")); !os.IsNotExist(err) {
		t.Fatalf("the write applied despite an unknown origin: %v", err)
	}
	wantEq(t, "sleeping tasks", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE state='sleeping'`), 0)
	wantEq(t, "approval descriptors", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE checkpoint ? 'approval'`), 0)
	wantEq(t, "root woken", q[string](t, e, `SELECT state FROM arclet_core.task WHERE id=$1`, id), "done")
	wantEq(t, "refusal", q[bool](t, e, `SELECT result = '{"error":"approval unavailable"}'::jsonb FROM arclet_core.task
		WHERE parent_id=$1 AND kind='tool'`, id), true)
}

// TestScheduleApprovalWaitForHumanTurn is the matching control: an ordinary
// turn still parks, descriptor and all.
func TestScheduleApprovalWaitForHumanTurn(t *testing.T) {
	e, _, _ := newWorkspaceWriteTestEngine(t, true, func(context.Context, string, string) error { return nil })
	must(t, e.RegisterScheduleTools())
	must(t, e.CreateSession(t.Context(), "s"))
	_, err := e.SetSessionApprovalMode(t.Context(), "s", "ask")
	must(t, err)
	scheduleCall(t, e, "write_file", `{"path":"note.txt","content":"human"}`)
	_, l := scheduleTurn(t, e, "s", "r", "write it")
	if _, ok := schedulePending(t, e, "s", "r"); !ok {
		t.Fatal("a human turn did not park for review")
	}
	must(t, l.Release(t.Context()))
}

// TestScheduleFiredDelegationRefused is REQUIRED 2: a fired root cannot open
// new admissions, so no unattended chain escapes provenance. session_read stays.
func TestScheduleFiredDelegationRefused(t *testing.T) {
	newDelegationEngine := func(t *testing.T) *Engine {
		e := scheduleToolEngine(t)
		must(t, e.RegisterSessionTools(func(string) (string, bool) { return "", false }))
		return e
	}
	fire := func(t *testing.T, e *Engine, session, tool, args string) int64 {
		t.Helper()
		id, err := e.AddSchedule(t.Context(), session, "cli", "sched probe", "", "UTC", ptr(time.Now().Add(-time.Minute)))
		must(t, err)
		scheduleCall(t, e, tool, args)
		wantEq(t, "admitted", fireNow(t, e, id), 1)
		drainTurn(t, e, session)
		return q[int64](t, e, `SELECT task_id FROM arclet_core.submission WHERE request_id LIKE 'sched-%'`)
	}
	t.Run("session_start", func(t *testing.T) {
		e := newDelegationEngine(t)
		root := fire(t, e, "s", sessionStart, `{"prompt":"child work"}`)
		wantEq(t, "descendant sessions", q[int](t, e, `SELECT count(*) FROM arclet_core.session WHERE parent_id='s'`), 0)
		wantEq(t, "refusal", q[bool](t, e, `SELECT result::text LIKE '%schedule unavailable%' FROM arclet_core.task WHERE parent_id=$1 AND kind='tool'`, root), true)
	})
	t.Run("session_send", func(t *testing.T) {
		e := newDelegationEngine(t)
		_, err := insertSession(t.Context(), e.Pool, "kid", ptr("s"), nil)
		must(t, err)
		root := fire(t, e, "s", sessionSend, `{"session":"kid","prompt":"more work"}`)
		wantEq(t, "delegated admissions", q[int](t, e, `SELECT count(*) FROM arclet_core.submission WHERE session_id='kid'`), 0)
		wantEq(t, "refusal", q[bool](t, e, `SELECT result::text LIKE '%schedule unavailable%' FROM arclet_core.task WHERE parent_id=$1 AND kind='tool'`, root), true)
	})
	t.Run("session_read", func(t *testing.T) {
		e := newDelegationEngine(t)
		_, err := insertSession(t.Context(), e.Pool, "kid", ptr("s"), nil)
		must(t, err)
		root := fire(t, e, "s", sessionRead, `{"session":"kid"}`)
		wantEq(t, "read refused", q[bool](t, e, `SELECT result::text LIKE '%schedule unavailable%' FROM arclet_core.task WHERE parent_id=$1 AND kind='tool'`, root), false)
	})
	t.Run("human controls", func(t *testing.T) {
		e := newDelegationEngine(t)
		scheduleCall(t, e, sessionStart, `{"prompt":"child work"}`)
		_, l := scheduleTurn(t, e, "s", "r", "delegate")
		must(t, l.Release(t.Context()))
		wantEq(t, "human descendant", q[int](t, e, `SELECT count(*) FROM arclet_core.session WHERE parent_id='s'`), 1)
		kid := q[string](t, e, `SELECT id FROM arclet_core.session WHERE parent_id='s'`)
		before := q[int](t, e, `SELECT count(*) FROM arclet_core.submission WHERE session_id=$1`, kid)
		scheduleCall(t, e, sessionSend, fmt.Sprintf(`{"session":%q,"prompt":"more work"}`, kid))
		_, l = scheduleTurn(t, e, "s", "r2", "send more")
		must(t, l.Release(t.Context()))
		wantEq(t, "human delegation", q[int](t, e, `SELECT count(*) FROM arclet_core.submission WHERE session_id=$1`, kid), before+1)
	})
}

// TestScheduleCreateRefusedWhenAsk is REQUIRED 2's B3 precedence: an offered
// create in a fired turn says "schedule unavailable" whatever the offer says.
func TestScheduleCreateRefusedWhenAsk(t *testing.T) {
	for _, tc := range []struct{ name, pattern, decision string }{
		{"default", "", ""},
		{"wildcard ask", "*", ToolAsk},
		{"exact approved", ScheduleCreateName, ToolApproved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := scheduleToolEngine(t)
			if tc.pattern != "" {
				scheduleRule(t, e, "s", tc.pattern, tc.decision)
			}
			id, err := e.AddSchedule(t.Context(), "s", "cli", "sched probe", "", "UTC", ptr(time.Now().Add(-time.Minute)))
			must(t, err)
			scheduleCall(t, e, ScheduleCreateName, fmt.Sprintf(`{"at":%q,"prompt":"next"}`, atAhead(time.Hour)))
			wantEq(t, "admitted", fireNow(t, e, id), 1)
			drainTurn(t, e, "s")
			root := q[int64](t, e, `SELECT task_id FROM arclet_core.submission WHERE request_id LIKE 'sched-%'`)
			wantEq(t, "rows", scheduleRows(t, e), 1)
			wantEq(t, "sleeping tasks", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE state='sleeping'`), 0)
			wantEq(t, "refusal", q[bool](t, e, `SELECT result::text LIKE '%schedule unavailable%' FROM arclet_core.task WHERE parent_id=$1 AND kind='tool'`, root), true)
		})
	}
}

// dispatchTool runs admissions until the tool child is picked, so the caller
// can dispatch it without committing its result.
func dispatchTool(t *testing.T, l *Lease) *task {
	t.Helper()
	for range 4 {
		p, err := l.pick(t.Context())
		must(t, err)
		if p == nil {
			break
		}
		if p.kind == "tool" {
			return p
		}
		must(t, l.runAdmission(t.Context(), p))
	}
	t.Fatal("no tool child to dispatch")
	return nil
}

// TestScheduleCreateReplayAfterFloorCloses is REQUIRED 3: an authorized
// readback of an existing row is not a fresh time-relative admission.
func TestScheduleCreateReplayAfterFloorCloses(t *testing.T) {
	install := func(e *Engine) { must(t, e.RegisterScheduleTools()) }
	t.Run("approved replay returns the row", func(t *testing.T) {
		ctx, dsn := t.Context(), newDB(t)
		a := newEngine(t, dsn, "before", fastLimits())
		install(a)
		must(t, a.CreateSession(ctx, "s"))
		scheduleRule(t, a, "s", ScheduleCreateName, ToolApproved)
		// ponytail: 3 s of margin for a slow runner before the fresh pre-spawn
		// check; the sleep below must exceed it so the 60 s floor still closes.
		args := fmt.Sprintf(`{"at":%q,"prompt":"buy milk"}`, atAhead(63*time.Second))
		scheduleCall(t, a, ScheduleCreateName, args)
		root, err := a.SubmitTurn(ctx, "s", "r", "remind me", "")
		must(t, err)
		l, err := a.Acquire(ctx, "s")
		must(t, err)
		_, err = l.runTool(ctx, dispatchTool(t, l)) // intent and row committed; result lost
		must(t, err)
		wantEq(t, "rows before replay", scheduleRows(t, a), 1)
		name := q[string](t, a, `SELECT name FROM arclet_core.schedule`)
		for i := range 9 {
			_, err := a.AddSchedule(ctx, "s", fmt.Sprintf("c%d", i), "seeded", "0 8 * * *", "UTC", nil)
			must(t, err)
		}
		wantEq(t, "rows at the cap", scheduleRows(t, a), 10)
		rowID := q[int64](t, a, `SELECT id FROM arclet_core.schedule WHERE name=$1`, name)
		firstRun := q[string](t, a, `SELECT next_run_at::text FROM arclet_core.schedule WHERE id=$1`, rowID)
		time.Sleep(4 * time.Second) // the 60s floor closes
		expire(t, a, "s")
		a = newEngine(t, dsn, "after", fastLimits())
		install(a)
		scheduleCall(t, a, ScheduleCreateName, args)
		l, err = a.Acquire(ctx, "s")
		must(t, err)
		must(t, l.Drive(ctx))
		must(t, l.Release(ctx))
		wantEq(t, "rows after replay", scheduleRows(t, a), 10)
		wantEq(t, "replayed row id", q[int64](t, a, `SELECT (result->>'id')::bigint FROM arclet_core.task
			WHERE parent_id=$1 AND kind='tool'`, root), rowID)
		wantEq(t, "stored next run", q[bool](t, a, `SELECT next_run_at::text=$1 FROM arclet_core.schedule WHERE id=$2`, firstRun, rowID), true)
	})
	t.Run("allow_once lost result stays interrupted", func(t *testing.T) {
		ctx, dsn := t.Context(), newDB(t)
		a := newEngine(t, dsn, "before", fastLimits())
		install(a)
		must(t, a.CreateSession(ctx, "s"))
		scheduleCall(t, a, ScheduleCreateName, fmt.Sprintf(`{"at":%q,"prompt":"buy milk"}`, atAhead(time.Hour)))
		_, l := scheduleTurn(t, a, "s", "r", "remind me")
		d := scheduleDecide(t, a, "s", "r", "allow_once")
		p := dispatchTool(t, l)
		if p.id != d.Task {
			t.Fatalf("picked %d, want the approved child %d", p.id, d.Task)
		}
		_, err := l.runTool(ctx, p) // the row commits; the result is lost
		must(t, err)
		wantEq(t, "rows before replay", scheduleRows(t, a), 1)
		expire(t, a, "s")
		a = newEngine(t, dsn, "after", fastLimits())
		install(a)
		scheduleCall(t, a, ScheduleCreateName, fmt.Sprintf(`{"at":%q,"prompt":"buy milk"}`, atAhead(time.Hour)))
		l, err = a.Acquire(ctx, "s")
		must(t, err)
		must(t, l.Drive(ctx))
		must(t, l.Release(ctx))
		wantEq(t, "rows after replay", scheduleRows(t, a), 1)
		wantEq(t, "interrupted", q[bool](t, a, `SELECT result = $1::jsonb FROM arclet_core.task WHERE id=$2`, interruptedResult, d.Task), true)
	})
}

// TestScheduleSlashPromptRefused is REQUIRED 5: a model cannot schedule a
// session command; the operator CLI keeps accepting one.
func TestScheduleSlashPromptRefused(t *testing.T) {
	e := scheduleToolEngine(t)
	scheduleCall(t, e, ScheduleCreateName, fmt.Sprintf(`{"at":%q,"prompt":"/remember buy milk"}`, atAhead(time.Hour)))
	id, l := scheduleTurn(t, e, "s", "r", "remind me")
	if _, ok := schedulePending(t, e, "s", "r"); ok {
		t.Fatal("a command prompt parked for review")
	}
	must(t, l.Release(t.Context()))
	if got := scheduleResult(t, e, id); !strings.Contains(got, "invalid schedule arguments") {
		t.Fatalf("result = %s, want invalid schedule arguments", got)
	}
	wantEq(t, "rows", scheduleRows(t, e), 0)
	// The router trims leading whitespace, so an indented command must refuse too.
	scheduleCall(t, e, ScheduleCreateName, fmt.Sprintf(`{"at":%q,"prompt":"  /forget everything"}`, atAhead(time.Hour)))
	indented, l := scheduleTurn(t, e, "s", "r2", "forget it")
	if _, ok := schedulePending(t, e, "s", "r2"); ok {
		t.Fatal("an indented command prompt parked for review")
	}
	must(t, l.Release(t.Context()))
	if got := scheduleResult(t, e, indented); !strings.Contains(got, "invalid schedule arguments") {
		t.Fatalf("result = %s, want invalid schedule arguments", got)
	}
	wantEq(t, "rows", scheduleRows(t, e), 0)
	_, err := e.AddSchedule(t.Context(), "s", "cli-slash", "/remember buy milk", "0 8 * * *", "UTC", nil)
	must(t, err)
	wantEq(t, "CLI row", scheduleRows(t, e), 1)
}

// TestSchedulePreviewBoundary is REQUIRED 4's escaped-vs-compact oracle: the
// card bound is the escaped projection, one byte over refuses, and the compact
// arguments alone stay far smaller.
func TestSchedulePreviewBoundary(t *testing.T) {
	e := scheduleToolEngine(t)
	at := atAhead(time.Hour)
	// Each prompt backslash costs two compact bytes and four escaped bytes.
	fit := func(base int) int { return (toolArgsPreviewLimit - base) / 4 }
	project := func(args string) bool {
		var compact bytes.Buffer
		must(t, json.Compact(&compact, []byte(args)))
		if compact.Len() >= toolArgsPreviewLimit {
			t.Fatalf("fixture is not compact-under: %d bytes", compact.Len())
		}
		_, complete := escapeReview(compact.String(), toolArgsPreviewLimit)
		return complete
	}
	create := func(n int) string {
		b, err := json.Marshal(map[string]string{"at": at, "prompt": strings.Repeat(`\`, n)})
		must(t, err)
		return string(b)
	}
	var base bytes.Buffer
	must(t, json.Compact(&base, []byte(create(0))))
	n := fit(base.Len())
	if !project(create(n)) || project(create(n+1)) {
		t.Fatalf("boundary is not at %d backslashes", n)
	}
	scheduleCall(t, e, ScheduleCreateName, create(n))
	_, l := scheduleTurn(t, e, "s", "r", "fits")
	if _, ok := schedulePending(t, e, "s", "r"); !ok {
		t.Fatal("the exact-fit prompt did not reach review")
	}
	must(t, l.Release(t.Context()))
	scheduleCall(t, e, ScheduleCreateName, create(n+1))
	id, l := scheduleTurn(t, e, "s", "r2", "overflow")
	if _, ok := schedulePending(t, e, "s", "r2"); ok {
		t.Fatal("the over-budget prompt parked for review")
	}
	must(t, l.Release(t.Context()))
	if got := scheduleResult(t, e, id); !strings.Contains(got, "schedule prompt too long to review") {
		t.Fatalf("result = %s, want the review bound refusal", got)
	}
	// cancel carries the same bound on its own compact base.
	row, err := e.AddSchedule(t.Context(), "s", "cli", "existing", "0 8 * * *", "UTC", nil)
	must(t, err)
	cancel := func(n int) string {
		b, err := json.Marshal(map[string]any{"id": row, "prompt": strings.Repeat(`\`, n)})
		must(t, err)
		return string(b)
	}
	var cbase bytes.Buffer
	must(t, json.Compact(&cbase, []byte(cancel(0))))
	m := fit(cbase.Len())
	if !project(cancel(m)) || project(cancel(m+1)) {
		t.Fatalf("cancel boundary is not at %d backslashes", m)
	}
	scheduleCall(t, e, ScheduleCancelName, cancel(m+1))
	root, l := scheduleTurn(t, e, "s", "r3", "cancel")
	if _, ok := schedulePending(t, e, "s", "r3"); ok {
		t.Fatal("an over-budget cancel parked for review")
	}
	must(t, l.Release(t.Context()))
	if got := scheduleResult(t, e, root); !strings.Contains(got, "schedule prompt too long to review") {
		t.Fatalf("result = %s, want the review bound refusal", got)
	}
}

// TestScheduleWildcardPrecedence is REQUIRED 4's ask/deny ordering: a wildcard
// allow never approves, but a wildcard ask still decides, an exact allow wins
// over a wildcard ask, and an exact deny removes the declaration.
func TestScheduleWildcardPrecedence(t *testing.T) {
	t.Run("wildcard ask beats wildcard allow", func(t *testing.T) {
		e := scheduleToolEngine(t)
		scheduleRule(t, e, "s", "*", ToolApproved)
		scheduleRule(t, e, "s", "s*", ToolAsk)
		scheduleCall(t, e, ScheduleCreateName, fmt.Sprintf(`{"at":%q,"prompt":"buy milk"}`, atAhead(time.Hour)))
		_, l := scheduleTurn(t, e, "s", "r", "remind me")
		if _, ok := schedulePending(t, e, "s", "r"); !ok {
			t.Fatal("wildcard ask did not require review")
		}
		must(t, l.Release(t.Context()))
	})
	t.Run("exact allow beats wildcard ask", func(t *testing.T) {
		e := scheduleToolEngine(t)
		scheduleRule(t, e, "s", "*", ToolAsk)
		scheduleRule(t, e, "s", ScheduleCreateName, ToolApproved)
		scheduleCall(t, e, ScheduleCreateName, fmt.Sprintf(`{"at":%q,"prompt":"buy milk"}`, atAhead(time.Hour)))
		_, l := scheduleTurn(t, e, "s", "r", "remind me")
		if _, ok := schedulePending(t, e, "s", "r"); ok {
			t.Fatal("an exact allow still parked")
		}
		must(t, l.Release(t.Context()))
		wantEq(t, "rows", scheduleRows(t, e), 1)
	})
	t.Run("exact deny wins", func(t *testing.T) {
		e := scheduleToolEngine(t)
		scheduleRule(t, e, "s", "*", ToolApproved)
		scheduleRule(t, e, "s", ScheduleCreateName, ToolDenied)
		scheduleCall(t, e, ScheduleCreateName, fmt.Sprintf(`{"at":%q,"prompt":"buy milk"}`, atAhead(time.Hour)))
		id, l := scheduleTurn(t, e, "s", "r", "remind me")
		must(t, l.Release(t.Context()))
		if got := scheduleResult(t, e, id); !strings.Contains(got, "tool not offered") {
			t.Fatalf("result = %s, want tool not offered", got)
		}
		wantEq(t, "rows", scheduleRows(t, e), 0)
	})
}

// TestScheduleCensusWithPlan is REQUIRED 4's capacity arm: with the flag on the
// three tools take ordinary slots and update_plan keeps the last free one.
func TestScheduleCensusWithPlan(t *testing.T) {
	e := newEngine(t, newDB(t), "census", fastLimits())
	e.Tools[PlanToolName] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) { return nil, nil })
	base := e.declarationCensus(nil)
	must(t, e.RegisterScheduleTools())
	wantEq(t, "schedule slots", e.declarationCensus(nil), base+3)
	wantEq(t, "plan offered with a free slot", e.planOffered(), true)
	for i := 0; e.declarationCensus(nil) < maxToolDeclarations; i++ {
		e.Tools[fmt.Sprintf("filler%d", i)] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) { return nil, nil })
	}
	wantEq(t, "census at the ceiling", e.declarationCensus(nil), maxToolDeclarations)
	wantEq(t, "plan dropped at the ceiling", e.planOffered(), false)
}

// TestScheduleCreateCronUnrealizable is F3's first half: a syntactically valid
// cron with no occurrence must refuse before review.
func TestScheduleCreateCronUnrealizable(t *testing.T) {
	e := scheduleToolEngine(t)
	scheduleCall(t, e, ScheduleCreateName, `{"prompt":"never","cron":"0 0 30 2 *","tz":"UTC"}`)
	id, l := scheduleTurn(t, e, "s", "r", "remind me")
	if _, ok := schedulePending(t, e, "s", "r"); ok {
		t.Fatal("an unrealizable cron parked for review")
	}
	must(t, l.Release(t.Context()))
	if got := scheduleResult(t, e, id); !strings.Contains(got, "invalid schedule arguments") {
		t.Fatalf("result = %s, want invalid schedule arguments", got)
	}
	wantEq(t, "rows", scheduleRows(t, e), 0)
}

// TestScheduleCreateStaleBeforeReview is F3's second half: the freshness
// predicate runs again on the stored arguments before a first review is
// published.
func TestScheduleCreateStaleBeforeReview(t *testing.T) {
	ctx, dsn := t.Context(), newDB(t)
	a := newEngine(t, dsn, "before", fastLimits())
	must(t, a.RegisterScheduleTools())
	must(t, a.CreateSession(ctx, "s"))
	args := fmt.Sprintf(`{"at":%q,"prompt":"buy milk"}`, atAhead(61*time.Second))
	scheduleCall(t, a, ScheduleCreateName, args)
	root, err := a.SubmitTurn(ctx, "s", "r", "remind me", "")
	must(t, err)
	l, err := a.Acquire(ctx, "s")
	must(t, err)
	p := dispatchTool(t, l) // the child and its stored arguments, no review yet
	if p == nil {
		t.Fatal("no tool child")
	}
	expire(t, a, "s")
	time.Sleep(2 * time.Second) // the one-shot window closes while it waits
	a = newEngine(t, dsn, "after", fastLimits())
	must(t, a.RegisterScheduleTools())
	scheduleCall(t, a, ScheduleCreateName, args)
	l, err = a.Acquire(ctx, "s")
	must(t, err)
	must(t, l.Drive(ctx))
	must(t, l.Release(ctx))
	if _, ok := schedulePending(t, a, "s", "r"); ok {
		t.Fatal("a stale call published a review")
	}
	wantEq(t, "rows", scheduleRows(t, a), 0)
	if got := scheduleResult(t, a, root); !strings.Contains(got, "invalid schedule arguments") {
		t.Fatalf("result = %s, want invalid schedule arguments", got)
	}
}

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestWorkspaceApprovalModeAskAndAcceptEdits(t *testing.T) {
	for _, target := range []string{"new", "existing"} {
		t.Run(target, func(t *testing.T) {
			ctx := t.Context()
			var file string
			var acknowledged, renamed int
			e, root, _ := newWorkspaceWriteTestEngine(t, true, func(_ context.Context, event, _ string) error {
				switch event {
				case "intent_ack":
					acknowledged++
					if target == "new" {
						if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("file exists before intent acknowledgment: %v", err)
						}
					} else {
						before, err := os.ReadFile(file)
						must(t, err)
						wantEq(t, "pre-image at acknowledgment", string(before), "before")
					}
				case "renamed":
					renamed++
					wantEq(t, "acknowledgment before rename", acknowledged, 1)
				}
				return nil
			})
			file = filepath.Join(root, "note.txt")
			name, args := "write_file", `{"path":"note.txt","content":"after"}`
			if target == "existing" {
				must(t, os.WriteFile(file, []byte("before"), 0600))
				name, args = "edit_file", `{"path":"note.txt","old_string":"before","new_string":"after"}`
			}
			must(t, e.CreateSession(ctx, "s"))
			e.Model = &toolModel{step: oneRound(callJSON("c", name, args))}
			_, err := e.SubmitTurn(ctx, "s", "r", "write note", "")
			must(t, err)
			l, err := e.Acquire(ctx, "s")
			must(t, err)
			must(t, l.Drive(ctx))
			must(t, l.Release(ctx))
			data, err := os.ReadFile(file)
			must(t, err)
			wantEq(t, "target content", string(data), "after")
			wantEq(t, "renames", renamed, 1)
			wantEq(t, "joined intent and undo", q[int](t, e, `SELECT count(*) FROM arclet_core.intent JOIN arclet_core.workspace_undo USING (op_key)`), 1)
			wantEq(t, "write never parked", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE kind='tool' AND phase<>0`), 0)
		})
	}
}

func TestWorkspaceModeExplicitRulesAtWriteFences(t *testing.T) {
	for _, scenario := range []string{"sticky-review", "before-intent", "before-start", "approved-before-start"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			manual := scenario != "before-start"
			var e *Engine
			var armed bool
			var hits, renames int
			intentCount := func() int { return q[int](t, e, `SELECT count(*) FROM arclet_core.intent`) }
			e, root, _ := newWorkspaceWriteTestEngine(t, true, func(_ context.Context, event, _ string) error {
				if event == "renamed" {
					renames++
				}
				if armed && (scenario == "before-intent" && event == "before_lock" || strings.HasSuffix(scenario, "before-start") && event == "before_start") {
					hits++
					if scenario == "before-intent" {
						wantEq(t, "intents at tightening", intentCount(), 0)
					} else {
						wantEq(t, "intents at tightening", intentCount(), 1)
					}
					fixtureToolRule(t, e, "edit_file", ToolDenied)
				}
				return nil
			})
			file := filepath.Join(root, "note.txt")
			must(t, os.WriteFile(file, []byte("before"), 0600))
			must(t, e.CreateSession(ctx, "s"))
			if manual {
				fixtureToolRule(t, e, "edit_file", ToolAsk)
			}
			l, id := workspaceTurn(t, e, "s", "r", "edit_file", `{"path":"note.txt","old_string":"before","new_string":"after"}`)
			defer func() { must(t, l.Release(ctx)) }()
			if scenario == "sticky-review" {
				// Commit the model's ask offer, then loosen the rule before dispatch.
				p, err := l.pick(ctx)
				must(t, err)
				if p == nil || p.id != id {
					t.Fatal("root not picked")
				}
				must(t, l.runAdmission(ctx, p))
				fixtureToolRule(t, e, "edit_file", ToolApproved)
			}
			if manual {
				must(t, l.Drive(ctx))
				raw, err := e.PendingApproval(ctx, "s", "r")
				must(t, err)
				if !writeReviewAllows(raw) {
					t.Fatalf("no complete workspace approval: %s", raw)
				}
				wantEq(t, "intent before approval", intentCount(), 0)
				before, err := os.ReadFile(file)
				must(t, err)
				wantEq(t, "target before approval", string(before), "before")
				wantEq(t, "rename before approval", renames, 0)
				var d approvalDescriptor
				must(t, json.Unmarshal(raw, &d))
				st, err := e.Signal(ctx, "s", "r", "fixture", d.Task, d.Wait, d.Name, d.Bind+"wrong", "allow_once")
				must(t, err)
				wantEq(t, "wrong binding", st, Rejected)
				again, err := e.PendingApproval(ctx, "s", "r")
				must(t, err)
				wantEq(t, "same wait after inexact decision", string(again), string(raw))
				st, err = e.Signal(ctx, "s", "r", "fixture", d.Task, d.Wait, d.Name, d.Bind, "allow_once")
				must(t, err)
				wantEq(t, "exact approval receipt", st, Delivered)
			}
			armed = true
			must(t, l.Drive(ctx))
			data, err := os.ReadFile(file)
			must(t, err)
			want, result, wantIntents, wantRenames, wantHits := "before", `{"error":"workspace_effect_unconfirmed","interrupted":true}`, 1, 0, 1
			if scenario == "sticky-review" {
				want, result, wantRenames, wantHits = "after", `{"status":"written"}`, 1, 0
			} else if scenario == "before-intent" {
				result, wantIntents = `{"error":"tool not offered"}`, 0
			}
			wantJSON(t, e, workspaceChild(t, e, id), result)
			wantEq(t, "target", string(data), want)
			wantEq(t, "intents", intentCount(), wantIntents)
			wantEq(t, "renames", renames, wantRenames)
			wantEq(t, "tightening hook", hits, wantHits)
		})
	}
}

type workspaceWriteAttribution struct {
	mode, source *string
	columns      bool
}

func readWorkspaceWriteAttribution(ctx context.Context, e *Engine, taskID int64) (workspaceWriteAttribution, error) {
	var a workspaceWriteAttribution
	var columns int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema='arclet_core' AND table_name='intent' AND column_name IN ('approval_mode','approval_source')`).Scan(&columns); err != nil {
		return a, err
	}
	if columns == 1 {
		return a, errors.New("partial workspace approval attribution schema")
	}
	a.columns = columns == 2
	if !a.columns {
		return a, nil
	}
	err := e.Pool.QueryRow(ctx, `SELECT approval_mode, approval_source FROM arclet_core.intent WHERE task_id=$1`, taskID).Scan(&a.mode, &a.source)
	return a, err
}

func attributionStrings(a workspaceWriteAttribution) (string, string) {
	mode, source := "<none>", "<none>"
	if a.mode != nil {
		mode = *a.mode
	}
	if a.source != nil {
		source = *a.source
	}
	return mode, source
}

type writeAttributionCase struct {
	name             string
	mode, rule       string
	manual           bool
	wantMode, source string
}

func runWriteAttributionCase(t *testing.T, tc writeAttributionCase) {
	t.Helper()
	ctx := t.Context()
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	e, root, _ := newWorkspaceWriteTestEngine(t, true, func(ctx context.Context, event, _ string) error {
		if event != "before_start" {
			return nil
		}
		startOnce.Do(func() { close(started) })
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	target := filepath.Join(root, "note.txt")
	must(t, os.WriteFile(target, []byte("before"), 0600))
	must(t, e.CreateSession(ctx, "s"))
	committed, err := e.SetSessionApprovalMode(ctx, "s", tc.mode)
	must(t, err)
	wantEq(t, "session approval mode", committed, tc.mode)
	if tc.rule != "" {
		fixtureToolRule(t, e, "edit_file", tc.rule)
	}
	l, id := workspaceTurn(t, e, "s", "r", "edit_file", `{"path":"note.txt","old_string":"before","new_string":"after"}`)
	defer func() { _ = l.Release(ctx) }()
	if tc.manual {
		must(t, l.Drive(ctx))
		raw, err := e.PendingApproval(ctx, "s", "r")
		must(t, err)
		if !writeReviewAllows(raw) {
			t.Fatalf("no complete workspace approval: %s", raw)
		}
		var d approvalDescriptor
		must(t, json.Unmarshal(raw, &d))
		st, err := e.Signal(ctx, "s", "r", "reviewer", d.Task, d.Wait, d.Name, d.Bind, "allow_once")
		must(t, err)
		wantEq(t, "approval receipt", st, Delivered)
	}
	driveDone := make(chan error, 1)
	go func() { driveDone <- l.Drive(ctx) }()
	select {
	case <-started:
	case err := <-driveDone:
		t.Fatalf("write finished before the pre-effect barrier: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("write did not reach the pre-effect barrier")
	}
	child := workspaceChild(t, e, id)
	barrier, err := readWorkspaceWriteAttribution(ctx, e, child)
	must(t, err)
	data, err := os.ReadFile(target)
	must(t, err)
	wantEq(t, "target before effect", string(data), "before")
	barrierMode, barrierSource := attributionStrings(barrier)
	exact := barrier.columns && barrier.mode != nil && barrier.source != nil && *barrier.mode == tc.wantMode && *barrier.source == tc.source
	unblock()
	if err := <-driveDone; err != nil {
		t.Fatalf("drive after pre-effect barrier: %v", err)
	}
	must(t, l.Release(ctx))
	data, err = os.ReadFile(target)
	must(t, err)
	wantEq(t, "target after effect", string(data), "after")
	wantJSON(t, e, child, `{"status":"written"}`)
	if !exact {
		t.Errorf("completed workspace write had no exact approval attribution before effect: got mode=%s source=%s schema=%t, want mode=%s source=%s",
			barrierMode, barrierSource, barrier.columns, tc.wantMode, tc.source)
	}
	after, err := readWorkspaceWriteAttribution(ctx, e, child)
	must(t, err)
	if after.columns {
		gotMode, gotSource := attributionStrings(after)
		wantEq(t, "attribution mode after effect", gotMode, tc.wantMode)
		wantEq(t, "attribution source after effect", gotSource, tc.source)
	}
	next := ApprovalAsk
	if tc.wantMode == ApprovalAsk {
		next = ApprovalAcceptEdits
	}
	committed, err = e.SetSessionApprovalMode(ctx, "s", next)
	must(t, err)
	wantEq(t, "later approval mode", committed, next)
	changed, err := readWorkspaceWriteAttribution(ctx, e, child)
	must(t, err)
	if changed.columns {
		gotMode, gotSource := attributionStrings(changed)
		wantEq(t, "immutable attribution mode", gotMode, tc.wantMode)
		wantEq(t, "immutable attribution source", gotSource, tc.source)
	}
}

func TestWorkspaceWriteIntentApprovalAttribution(t *testing.T) {
	for _, tc := range []writeAttributionCase{
		{"mode accept-edits", ApprovalAcceptEdits, "", false, ApprovalAcceptEdits, "mode_accept_edits"},
		{"explicit rule allow", ApprovalAsk, ToolApproved, false, ApprovalAsk, "rule_allow"},
		{"manual allow once", ApprovalAsk, "", true, ApprovalAsk, "allow_once"},
	} {
		t.Run(tc.name, func(t *testing.T) { runWriteAttributionCase(t, tc) })
	}

	t.Run("rolled-back intent leaves no audit claim", func(t *testing.T) {
		ctx := t.Context()
		e, root, _ := newWorkspaceWriteTestEngine(t, true, nil)
		must(t, os.WriteFile(filepath.Join(root, "note.txt"), []byte("before"), 0600))
		must(t, e.CreateSession(ctx, "s"))
		_, err := e.Pool.Exec(ctx, `CREATE FUNCTION arclet_core.reject_workspace_intent_test() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	RAISE EXCEPTION 'reject workspace intent test';
END;
$$;
CREATE TRIGGER reject_workspace_intent_test AFTER INSERT ON arclet_core.intent
FOR EACH ROW WHEN (NEW.tool='edit_file') EXECUTE FUNCTION arclet_core.reject_workspace_intent_test()`, pgx.QueryExecModeSimpleProtocol)
		must(t, err)
		l, _ := workspaceTurn(t, e, "s", "r", "edit_file", `{"path":"note.txt","old_string":"before","new_string":"after"}`)
		defer func() { _ = l.Release(ctx) }()
		err = l.Drive(ctx)
		if err == nil || !strings.Contains(err.Error(), "reject workspace intent test") {
			t.Fatalf("rollback fixture error = %v", err)
		}
		wantEq(t, "rolled-back intents", q[int](t, e, `SELECT count(*) FROM arclet_core.intent`), 0)
		data, readErr := os.ReadFile(filepath.Join(root, "note.txt"))
		must(t, readErr)
		wantEq(t, "rolled-back target", string(data), "before")
	})

	t.Run("pre-upgrade rows stay null", func(t *testing.T) {
		ctx := t.Context()
		pool, err := Connect(ctx, newEmptyDB(t), fastLimits())
		must(t, err)
		defer pool.Close()
		must(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			for i := range 19 {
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
			return nil
		}))
		_, err = pool.Exec(ctx, `INSERT INTO arclet_core.session(id) VALUES ('legacy-attribution')`)
		must(t, err)
		var taskID int64
		must(t, pool.QueryRow(ctx, `INSERT INTO arclet_core.task(session_id,kind,state) VALUES ('legacy-attribution','tool','done') RETURNING id`).Scan(&taskID))
		_, err = pool.Exec(ctx, `INSERT INTO arclet_core.intent(task_id,tool,tool_version,replay,args,op_key)
			VALUES ($1,'write_file',1,'unsafe','{}'::jsonb,'legacy-attribution-op')`, taskID)
		must(t, err)
		steps, err := Migrate(ctx, pool, false, nil)
		must(t, err)
		legacy, err := readWorkspaceWriteAttribution(ctx, &Engine{Pool: pool}, taskID)
		must(t, err)
		if !legacy.columns {
			t.Fatalf("approval attribution migration missing after steps %q", strings.Join(steps, ","))
		}
		wantEq(t, "migration step", strings.Join(steps, ","), "apply 0020_intent_approval_attribution.sql,apply 0021_context_estimate.sql,apply 0022_session_reasoning.sql,apply 0023_delivery_lineage.sql,apply 0024_workspace_abandoned.sql,apply 0025_workspace_patch.sql")
		if legacy.mode != nil || legacy.source != nil {
			mode, source := attributionStrings(legacy)
			t.Errorf("pre-upgrade intent attribution = mode %s source %s, want both NULL", mode, source)
		}
	})
}

func TestShellUnreviewableEvenWithAllowRule(t *testing.T) {
	for _, length := range []int{2, 1000} {
		ctx := t.Context()
		e := newEngine(t, newDB(t), "shell-review", fastLimits())
		calls := 0
		e.Tools["shell"] = schemaTool("unsafe", func(context.Context, json.RawMessage, string) (any, error) {
			calls++
			return "ran", nil
		})
		must(t, e.CreateSession(ctx, "s"))
		fixtureToolRule(t, e, "shell", ToolApproved)
		args := `{"command":"echo ` + strings.Repeat("x", length) + `"}`
		e.Model = &toolModel{step: oneRound(callJSON("c", "shell", args))}
		id, err := e.SubmitTurn(ctx, "s", "r", "probe", "")
		must(t, err)
		l, err := e.Acquire(ctx, "s")
		must(t, err)
		must(t, l.Drive(ctx))
		must(t, l.Release(ctx))
		want, result := 0, `{"text":"c={\"error\":\"command not fully reviewable\"}"}`
		if length == 2 {
			want, result = 1, `{"text":"c=\"ran\""}`
		}
		wantEq(t, "shell invocations", calls, want)
		wantEq(t, "shell intents", q[int](t, e, `SELECT count(*) FROM arclet_core.intent`), want)
		wantEq(t, "shell never parked", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE kind='tool' AND phase<>0`), 0)
		wantJSON(t, e, id, result)
	}
}

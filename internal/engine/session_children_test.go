package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func subagentTools(t *testing.T, e *Engine) {
	t.Helper()
	must(t, e.RegisterSessionTools(func(name string) (string, bool) {
		return "explicit skill", name == "selected"
	}))
	for _, name := range []string{"session_start", "session_send", "session_read"} {
		wantEq(t, name+" replay policy", e.Tools[name].Replay, "safe")
	}
}

func subagentRun(t *testing.T, e *Engine, tool, key string, args any) ([]byte, error) {
	t.Helper()
	fn := e.Tools[tool].Run
	if fn == nil {
		t.Fatalf("%s not registered", tool)
	}
	value, err := fn(t.Context(), mustJSON(args), key)
	return mustJSON(value), err
}

func subagentStart(t *testing.T, e *Engine, key string, args map[string]string) string {
	t.Helper()
	data, err := subagentRun(t, e, "session_start", key, args)
	must(t, err)
	var result struct{ Session string }
	must(t, json.Unmarshal(data, &result))
	if result.Session == "" {
		t.Fatal("session_start did not return a child ID")
	}
	return result.Session
}

func subagentDrive(t *testing.T, e *Engine, session string) {
	t.Helper()
	lease, err := e.Acquire(t.Context(), session)
	must(t, err)
	defer lease.Release(t.Context())
	must(t, lease.Drive(t.Context()))
}

func TestSubagentSessionAsync(t *testing.T) {
	dsn := newDB(t)
	e := newEngine(t, dsn, "parent-worker", fastLimits())
	subagentTools(t, e)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	must(t, e.CreateSession(ctx, "parent"))
	must(t, e.SetSessionToolRule(ctx, "parent", "session_start", "approved"))
	childID := make(chan string, 1)
	parent := make(chan error, 1)
	e.Model = fixtureModel(func(ctx context.Context, raw json.RawMessage) (io.ReadCloser, error) {
		var req toolReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		last := req.Messages[len(req.Messages)-1]
		if last.Role == "tool" {
			var result struct{ Session string }
			if err := json.Unmarshal([]byte(last.Content), &result); err != nil || result.Session == "" {
				return nil, fmt.Errorf("parent got no child ID: %s", last.Content)
			}
			childID <- result.Session
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return callStream{Reader: strings.NewReader(""), calls: json.RawMessage("[" + callJSON("start", "session_start", `{"prompt":"independent work"}`) + "]")}, nil
	})
	_, err := e.SubmitTurn(ctx, "parent", "go", "delegate", "")
	must(t, err)
	lease, err := e.Acquire(ctx, "parent")
	must(t, err)
	go func() { parent <- lease.Drive(ctx) }()
	defer func() {
		cancel()
		<-parent
		must(t, lease.Release(t.Context()))
	}()
	var child string
	select {
	case child = <-childID:
	case <-ctx.Done():
		t.Fatal("parent did not receive the child ID before the child ran")
	}
	wantEq(t, "child parent", q[string](t, e, `SELECT parent_id FROM arclet_core.session WHERE id=$1`, child), "parent")
	worker := newEngine(t, dsn, "child-worker", fastLimits())
	worker.Model = recordingModel(t, []testMessage{{"user", "independent work"}}, "independent reply")
	subagentDrive(t, worker, child)
	wantEq(t, "child's committed answer", q[string](t, e, `SELECT result->>'text' FROM arclet_core.task WHERE session_id=$1`, child), "independent reply")
}

type subagentRegistry struct{ opener Model }

func (r subagentRegistry) Default() ModelChoice { return ModelChoice{"test", "default"} }
func (r subagentRegistry) Lookup(c ModelChoice) (ModelTarget, error) {
	if c.ProviderID != "test" || (c.ModelID != "default" && c.ModelID != "other") {
		return ModelTarget{}, ErrUnknownModel
	}
	return ModelTarget{Wire: c.ModelID, Origin: "fixture", ContextTokens: defaultContextTokens, Opener: r.opener}, nil
}

func TestSubagentSessionConfigurationAndReplay(t *testing.T) {
	e := newEngine(t, newDB(t), "worker", fastLimits())
	subagentTools(t, e)
	ctx := t.Context()
	e.ModelRegistry = subagentRegistry{recordingModel(t, nil, "unused")}
	e.Skill = "global skill"
	must(t, e.SetSessionModel(ctx, "parent", ModelChoice{"test", "other"}))
	parentSkill := "parent skill"
	must(t, e.SetSessionSkill(ctx, "parent", "skill:parent", &parentSkill, true))
	must(t, e.SetSessionToolRule(ctx, "parent", "*", "denied"))

	args := map[string]string{"prompt": "first"}
	child := subagentStart(t, e, "parent:1", args)
	wantEq(t, "replayed session ID", subagentStart(t, e, "parent:1", args), child)
	wantEq(t, "one child after start replay", q[int](t, e, `SELECT count(*)::int FROM arclet_core.session WHERE parent_id='parent'`), 1)
	wantEq(t, "one submission after start replay", q[int](t, e, `SELECT count(*)::int FROM arclet_core.submission WHERE session_id=$1 AND report`, child), 1)
	wantEq(t, "default model pin", q[string](t, e, `SELECT input->'model_selection'->>'model_id' FROM arclet_core.task WHERE session_id=$1`, child), "default")
	wantEq(t, "global skill", q[string](t, e, `SELECT input->>'skill' FROM arclet_core.task WHERE session_id=$1`, child), "global skill")
	rules, err := e.SessionToolRules(ctx, child)
	must(t, err)
	wantEq(t, "inherited rules", len(rules), 0)

	explicit := subagentStart(t, e, "parent:2", map[string]string{"prompt": "second", "model": "test:other", "skill": "selected"})
	wantEq(t, "explicit model", q[string](t, e, `SELECT input->'model_selection'->>'model_id' FROM arclet_core.task WHERE session_id=$1`, explicit), "other")
	wantEq(t, "explicit skill", q[string](t, e, `SELECT input->'skill_snapshot'->>'body' FROM arclet_core.task WHERE session_id=$1`, explicit), "explicit skill")
	for i, settings := range []map[string]string{
		{"prompt": "invalid", "model": "test:unknown"},
		{"prompt": "invalid", "model": "other"},
		{"prompt": "invalid", "skill": "unknown"},
		{"prompt": "invalid", "skill": "../selected"},
	} {
		_, err := subagentRun(t, e, "session_start", fmt.Sprintf("parent:%d", i+3), settings)
		if err == nil || strings.Contains(err.Error(), "unknown") || strings.Contains(err.Error(), "selected") {
			t.Fatalf("expected generic model/skill refusal, got %v", err)
		}
	}
	wantEq(t, "invalid starts create nothing", q[int](t, e, `SELECT count(*)::int FROM arclet_core.session WHERE parent_id='parent'`), 2)

	send := map[string]string{"session": child, "prompt": "follow up"}
	first, err := subagentRun(t, e, "session_send", "parent:8", send)
	must(t, err)
	again, err := subagentRun(t, e, "session_send", "parent:8", send)
	must(t, err)
	wantEq(t, "send replay result", string(again), string(first))
	wantEq(t, "one extra submission after send replay", q[int](t, e, `SELECT count(*)::int FROM arclet_core.submission WHERE session_id=$1 AND report`, child), 2)
}

func TestSubagentSessionDepthAndOwnership(t *testing.T) {
	e := newEngine(t, newDB(t), "worker", fastLimits())
	subagentTools(t, e)
	ctx := t.Context()
	must(t, e.CreateSession(ctx, "parent"))
	must(t, e.CreateSession(ctx, "other"))
	child := subagentStart(t, e, "parent:1", map[string]string{"prompt": "first"})
	other := subagentStart(t, e, "other:2", map[string]string{"prompt": "other"})
	if _, err := subagentRun(t, e, "session_start", child+":3", map[string]string{"prompt": "grandchild"}); err != errChildDepth {
		t.Fatalf("depth refusal = %v", err)
	}
	for _, pair := range [][2]string{{"grandchild", child}, {"self-parent", "self-parent"}} {
		_, err := e.Pool.Exec(ctx, `INSERT INTO arclet_core.session(id,parent_id) VALUES ($1,$2)`, pair[0], pair[1])
		var dbErr *pgconn.PgError
		if !errors.As(err, &dbErr) || (dbErr.Code != "23514" && dbErr.Code != "23503") {
			t.Fatalf("database accepted invalid ancestry or failed for another reason: %v", err)
		}
	}
	for _, target := range []string{"parent", "other", other, "missing"} {
		for _, tool := range []string{"session_send", "session_read"} {
			args := map[string]string{"session": target}
			if tool == "session_send" {
				args["prompt"] = "not authorized"
			}
			if _, err := subagentRun(t, e, tool, "parent:4", args); err != errNotOwnChild {
				t.Fatalf("%s ownership refusal for %s = %v", tool, target, err)
			}
		}
	}
	wantEq(t, "other child's submissions", q[int](t, e, `SELECT count(*)::int FROM arclet_core.submission WHERE session_id=$1`, other), 1)
}

func TestSubagentSessionReports(t *testing.T) {
	for _, outcome := range []string{"done", "failed", "cancelled"} {
		t.Run(outcome, func(t *testing.T) {
			dsn := newDB(t)
			e := newEngine(t, dsn, "worker", fastLimits())
			ctx := t.Context()
			must(t, e.CreateSession(ctx, "parent"))
			_, err := insertSession(ctx, e.Pool, "child", new("parent"), nil)
			must(t, err)
			id, err := e.SubmitTurn(ctx, "child", "request", "work", "")
			must(t, err)
			_, err = e.Pool.Exec(ctx, `UPDATE arclet_core.submission SET report=true WHERE task_id=$1`, id)
			must(t, err)
			e.Model = recordingModel(t, []testMessage{{"user", "work"}}, "child reply")
			switch outcome {
			case "done":
				// Leave the old lease in place, as if the worker died after COMMIT.
				lease, err := e.Acquire(ctx, "child")
				must(t, err)
				must(t, lease.Drive(ctx))
			case "failed":
				_, err := e.Pool.Exec(ctx, `UPDATE arclet_core.task SET crash_count=$2 WHERE id=$1`, id, e.Lim.RestartLimit)
				must(t, err)
				subagentDrive(t, e, "child")
			case "cancelled":
				must(t, e.Cancel(ctx, "child", "request"))
			}
			wantReport := func() {
				wantEq(t, "exactly one committed parent report", q[int](t, e, `SELECT count(*)::int FROM arclet_core.submission WHERE session_id='parent'`), 1)
				text := q[string](t, e, `SELECT t.input->>'prompt' FROM arclet_core.submission s JOIN arclet_core.task t ON t.id=s.task_id WHERE s.session_id='parent' AND s.request_id='child:child:request' AND NOT s.report AND t.kind='turn'`)
				intro, payload, ok := strings.Cut(text, "\n")
				if !ok || !strings.Contains(strings.ToLower(intro), "data") {
					t.Fatalf("report is not framed as data: %q", text)
				}
				var report struct {
					Session   string `json:"child_session"`
					Request   string `json:"request_id"`
					Outcome   string `json:"outcome"`
					Reply     string `json:"reply"`
					Truncated bool   `json:"truncated"`
				}
				must(t, json.Unmarshal([]byte(payload), &report))
				wantEq(t, "reported session", report.Session, "child")
				wantEq(t, "reported request", report.Request, "request")
				wantEq(t, "reported outcome", report.Outcome, outcome)
				if outcome == "done" {
					wantEq(t, "reported reply", report.Reply, "child reply")
				}
				wantEq(t, "short reply not truncated", report.Truncated, false)
			}
			wantReport()
			expire(t, e, "child")
			worker := newEngine(t, dsn, "replacement", fastLimits())
			subagentDrive(t, worker, "child")
			must(t, worker.Cancel(ctx, "child", "request"))
			wantReport()
		})
	}
}

func TestSubagentSessionSteeringReadAndTruncation(t *testing.T) {
	e := newEngine(t, newDB(t), "worker", fastLimits())
	subagentTools(t, e)
	ctx := t.Context()
	must(t, e.CreateSession(ctx, "parent"))
	child := subagentStart(t, e, "parent:1", map[string]string{"prompt": "long reply"})
	const size = 16 << 10
	reply := strings.Repeat("é", size/2) + "tail"
	e.Model = fixtureModel(func(_ context.Context, raw json.RawMessage) (io.ReadCloser, error) {
		var req toolReq
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if req.Messages[len(req.Messages)-1].Content == "human steering" {
			return io.NopCloser(strings.NewReader("steered")), nil
		}
		return io.NopCloser(strings.NewReader(reply)), nil
	})
	subagentDrive(t, e, child)
	_, err := e.SubmitTurn(ctx, child, "human", "human steering", "")
	must(t, err)
	subagentDrive(t, e, child)
	wantEq(t, "no parent report for steering", q[int](t, e, `SELECT count(*)::int FROM arclet_core.submission WHERE session_id='parent'`), 1)
	text := q[string](t, e, `SELECT input->>'prompt' FROM arclet_core.task WHERE session_id='parent'`)
	_, payload, _ := strings.Cut(text, "\n")
	var report struct {
		Reply     string
		Truncated bool
	}
	must(t, json.Unmarshal([]byte(payload), &report))
	wantEq(t, "reply truncation marker", report.Truncated, true)
	wantEq(t, "report reply size", len(report.Reply), size)
	wantEq(t, "report reply prefix", report.Reply, reply[:size])
	e.Model = recordingModel(t, []testMessage{{"user", text}}, "report received")
	subagentDrive(t, e, "parent")
	wantEq(t, "parent report processed", q[string](t, e, `SELECT result->>'text' FROM arclet_core.task WHERE session_id='parent'`), "report received")

	cursor := ""
	var transcript strings.Builder
	for i := range 20 {
		args := map[string]any{"session": child, "limit": 1}
		if cursor != "" {
			args["cursor"] = cursor
		}
		data, err := subagentRun(t, e, "session_read", "parent:2", args)
		must(t, err)
		if len(data) > size {
			t.Fatalf("session_read page has %d encoded bytes", len(data))
		}
		var page struct {
			Entries []struct{ Text string }
			Next    string `json:"next_cursor"`
		}
		must(t, json.Unmarshal(data, &page))
		wantEq(t, "read limit enforced", len(page.Entries), 1)
		transcript.WriteString(page.Entries[0].Text)
		if page.Next == "" {
			if i == 0 || !strings.Contains(transcript.String(), reply) || !strings.Contains(transcript.String(), "human steeringsteered") {
				t.Fatal("read did not page through the complete child transcript")
			}
			return
		}
		if cursor == page.Next {
			t.Fatal("non-advancing session_read cursor")
		}
		cursor = page.Next
	}
	t.Fatal("session_read did not terminate")
}

func TestSubagentSessionFormerTaskKindIsOrdinary(t *testing.T) {
	e := newEngine(t, newDB(t), "worker", fastLimits())
	must(t, e.CreateSession(t.Context(), "session"))
	e.Handlers["subagent"] = func(context.Context, Step) (Outcome, error) { return Done("ordinary"), nil }
	id, err := e.Submit(t.Context(), "session", "request", "subagent", nil)
	if err != nil {
		t.Fatalf("former subagent kind should be an ordinary task: %v", err)
	}
	subagentDrive(t, e, "session")
	wantJSON(t, e, id, `"ordinary"`)
}

type defaultOnlyRegistry struct{ subagentRegistry }

func (r defaultOnlyRegistry) Lookup(c ModelChoice) (ModelTarget, error) {
	if c.ModelID != "default" {
		return ModelTarget{}, ErrUnknownModel
	}
	return r.subagentRegistry.Lookup(c)
}

// A parent that can no longer admit turns must not wedge its child's finish.
func TestSubagentSessionParentAdmissionFailure(t *testing.T) {
	e := newEngine(t, newDB(t), "worker", fastLimits())
	ctx := t.Context()
	registry := subagentRegistry{recordingModel(t, []testMessage{{"user", "work"}}, "child reply")}
	e.ModelRegistry = registry
	must(t, e.CreateSession(ctx, "parent"))
	must(t, e.SetSessionModel(ctx, "parent", ModelChoice{"test", "other"}))
	_, err := insertSession(ctx, e.Pool, "child", new("parent"), nil)
	must(t, err)
	id, err := e.SubmitTurn(ctx, "child", "request", "work", "")
	must(t, err)
	_, err = e.Pool.Exec(ctx, `UPDATE arclet_core.submission SET report=true WHERE task_id=$1`, id)
	must(t, err)
	e.ModelRegistry = defaultOnlyRegistry{registry} // the parent's pinned model left the catalog
	subagentDrive(t, e, "child")
	wantEq(t, "child finished", q[string](t, e, `SELECT state || ':' || coalesce(result->>'text','') FROM arclet_core.task WHERE id=$1`, id), "done:child reply")
	wantEq(t, "report skipped", q[int](t, e, `SELECT count(*)::int FROM arclet_core.submission WHERE session_id='parent'`), 0)
}

// Only the engine may create reports and supply the caller's identity.
func TestSubagentSessionFrontDoorCannotForge(t *testing.T) {
	e := newEngine(t, newDB(t), "worker", fastLimits())
	subagentTools(t, e)
	ctx := t.Context()
	must(t, e.CreateSession(ctx, "parent"))
	if _, err := e.SubmitTurn(ctx, "parent", "child:x:y", "fake report", ""); err == nil {
		t.Fatal("front door admitted a reserved child report request ID")
	}
	id, err := e.Submit(ctx, "parent", "direct", "tool", toolInput{Tool: sessionStart, Args: json.RawMessage(`{"prompt":"x"}`)})
	must(t, err)
	subagentDrive(t, e, "parent")
	wantJSON(t, e, id, `{"error":"unknown tool session_start"}`)
	wantEq(t, "no child from a direct tool task", q[int](t, e, `SELECT count(*)::int FROM arclet_core.session WHERE parent_id='parent'`), 0)
}

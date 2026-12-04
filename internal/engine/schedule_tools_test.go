package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// G12 (docs/plans/schedule-tool-design.md v1.2): model-visible schedules.
// Every test drives the real turn loop with a scripted model and a disposable
// PostgreSQL. The tools are registered by the startup path; these tests call
// the same registration directly.

func scheduleToolEngine(t *testing.T) *Engine {
	t.Helper()
	e := newEngine(t, newDB(t), "sched", fastLimits())
	must(t, e.RegisterScheduleTools())
	must(t, e.CreateSession(t.Context(), "s"))
	return e
}

func scheduleRule(t *testing.T, e *Engine, session, pattern, decision string) {
	t.Helper()
	must(t, e.SetSessionToolRule(t.Context(), session, pattern, decision))
}

// scheduleTurn submits one turn, drives it to its first stop and returns the
// root id and the held lease.
func scheduleTurn(t *testing.T, e *Engine, session, request, prompt string) (int64, *Lease) {
	t.Helper()
	id, err := e.SubmitTurn(t.Context(), session, request, prompt, "")
	must(t, err)
	l, err := e.Acquire(t.Context(), session)
	must(t, err)
	must(t, l.Drive(t.Context()))
	return id, l
}

// scheduleCall asks for the tool call while the last message is the user's,
// then echoes the tool results. (oneRound only fits a session's first turn.)
func scheduleCall(t *testing.T, e *Engine, name, args string) *toolModel {
	t.Helper()
	m := &toolModel{step: func(msgs []wireMsg) (string, string) {
		if len(msgs) > 0 && msgs[len(msgs)-1].Role == "user" {
			return "on it", "[" + callJSON("c", name, args) + "]"
		}
		return "c=" + canonical(msgs[len(msgs)-1].Content), ""
	}}
	e.Model = m
	return m
}

// schedulePending returns the one committed approval wait, or false.
func schedulePending(t *testing.T, e *Engine, session, request string) (approvalDescriptor, bool) {
	t.Helper()
	raw, err := e.PendingApproval(t.Context(), session, request)
	must(t, err)
	if raw == nil {
		return approvalDescriptor{}, false
	}
	var d approvalDescriptor
	must(t, json.Unmarshal(raw, &d))
	return d, true
}

// scheduleDecide settles the pending approval with allow_once or reject_once.
func scheduleDecide(t *testing.T, e *Engine, session, request, value string) approvalDescriptor {
	t.Helper()
	d, ok := schedulePending(t, e, session, request)
	if !ok {
		t.Fatalf("%s: no approval wait", request)
	}
	st, err := e.Signal(t.Context(), session, request, "fixture", d.Task, d.Wait, d.Name, d.Bind, value)
	must(t, err)
	wantEq(t, "approval receipt", st, Delivered)
	return d
}

func scheduleRows(t *testing.T, e *Engine) int {
	t.Helper()
	return q[int](t, e, `SELECT count(*) FROM arclet_core.schedule`)
}

func scheduleIntents(t *testing.T, e *Engine) int {
	t.Helper()
	return q[int](t, e, `SELECT count(*) FROM arclet_core.intent`)
}

func scheduleResult(t *testing.T, e *Engine, id int64) string {
	t.Helper()
	return rawResult(t, e, id)
}

// atAhead is an RFC3339 one-shot time d ahead of now.
func atAhead(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }

// fireNow backdates a schedule and admits its occurrence.
func fireNow(t *testing.T, e *Engine, id int64) int {
	t.Helper()
	_, err := e.Pool.Exec(t.Context(), `UPDATE arclet_core.schedule SET next_run_at=clock_timestamp()-interval '1 minute' WHERE id=$1`, id)
	must(t, err)
	n, err := e.FireDueSchedules(t.Context())
	must(t, err)
	return n
}

func drainTurn(t *testing.T, e *Engine, session string) {
	t.Helper()
	l, err := e.Acquire(t.Context(), session)
	must(t, err)
	must(t, l.Drive(t.Context()))
	must(t, l.Release(t.Context()))
}

// TestScheduleCreateReviewByDefault is §8's first measurable assertion: no
// rules, either mode, one approval wait and nothing else.
func TestScheduleCreateReviewByDefault(t *testing.T) {
	at := atAhead(time.Hour)
	args := fmt.Sprintf(`{"at":%q,"prompt":"buy milk"}`, at)
	var compact bytes.Buffer
	must(t, json.Compact(&compact, []byte(args)))
	preview, complete := escapeReview(compact.String(), toolArgsPreviewLimit)
	if !complete {
		t.Fatal("fixture preview does not fit")
	}
	for _, mode := range []string{"ask", "accept-edits"} {
		t.Run(mode, func(t *testing.T) {
			e := scheduleToolEngine(t)
			_, err := e.SetSessionApprovalMode(t.Context(), "s", mode)
			must(t, err)
			scheduleCall(t, e, ScheduleCreateName, args)
			id, l := scheduleTurn(t, e, "s", "r", "remind me")
			d, ok := schedulePending(t, e, "s", "r")
			if !ok {
				t.Fatalf("approval waits = 0, want 1 (reply %s)", scheduleResult(t, e, id))
			}
			var review ToolCallReview
			must(t, json.Unmarshal(d.Review, &review))
			wantEq(t, "review tool", review.Tool, ScheduleCreateName)
			wantEq(t, "review preview", review.ArgsPreview, preview)
			wantEq(t, "rows before review", scheduleRows(t, e), 0)
			wantEq(t, "intents before review", scheduleIntents(t, e), 0)
			scheduleDecide(t, e, "s", "r", "allow_once")
			must(t, l.Drive(t.Context()))
			must(t, l.Release(t.Context()))
			wantEq(t, "rows after allow", scheduleRows(t, e), 1)
			wantEq(t, "intents after allow", scheduleIntents(t, e), 1)
		})
	}
	t.Run("reject_once", func(t *testing.T) {
		e := scheduleToolEngine(t)
		scheduleCall(t, e, ScheduleCreateName, args)
		id, l := scheduleTurn(t, e, "s", "r", "remind me")
		scheduleDecide(t, e, "s", "r", "reject_once")
		must(t, l.Drive(t.Context()))
		must(t, l.Release(t.Context()))
		wantEq(t, "rows after reject", scheduleRows(t, e), 0)
		if got := scheduleResult(t, e, id); !strings.Contains(got, "approval_denied") {
			t.Fatalf("result = %s, want approval_denied", got)
		}
	})
}

// TestScheduleCreateRefusalsBeforeReview: argument refusals never park, never
// store an intent and never reach a row (§2, B5).
func TestScheduleCreateRefusalsBeforeReview(t *testing.T) {
	cron := func(expr, tz string) string {
		m := map[string]string{"prompt": "p", "cron": expr}
		if tz != "" {
			m["tz"] = tz
		}
		b, err := json.Marshal(m)
		must(t, err)
		return string(b)
	}
	at := func(d time.Duration) string {
		b, err := json.Marshal(map[string]string{"prompt": "p", "at": atAhead(d)})
		must(t, err)
		return string(b)
	}
	both, err := json.Marshal(map[string]string{"prompt": "p", "at": atAhead(time.Hour), "cron": "0 8 * * *", "tz": "UTC"})
	must(t, err)
	session, err := json.Marshal(map[string]string{"prompt": "p", "at": atAhead(time.Hour), "session": "other"})
	must(t, err)
	long, err := json.Marshal(map[string]string{"prompt": strings.Repeat("x", 513), "at": atAhead(time.Hour)})
	must(t, err)
	// 400 backslashes survive the 512-byte pre-check but project past 768.
	overflow, err := json.Marshal(map[string]string{"prompt": strings.Repeat(`\`, 400), "at": atAhead(time.Hour)})
	must(t, err)
	cases := []struct{ name, args, want string }{
		{"at too soon", at(30 * time.Second), "invalid schedule arguments"},
		{"at too far", at(366 * 24 * time.Hour), "invalid schedule arguments"},
		{"at in the past", at(-time.Hour), "invalid schedule arguments"},
		{"minute step", cron("*/5 * * * *", "UTC"), "invalid schedule arguments"},
		{"cron without tz", cron("0 8 * * *", ""), "invalid schedule arguments"},
		{"at and cron", string(both), "invalid schedule arguments"},
		{"unknown zone", cron("0 8 * * *", "Mars/Olympus"), "invalid schedule arguments"},
		{"prompt over 512 bytes", string(long), "invalid schedule arguments"},
		{"session field", string(session), "invalid schedule arguments"},
		{"preview overflow", string(overflow), "schedule prompt too long to review"},
	}
	e := scheduleToolEngine(t)
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := fmt.Sprintf("s%d", i+1)
			must(t, e.CreateSession(t.Context(), s))
			scheduleCall(t, e, ScheduleCreateName, tc.args)
			id, l := scheduleTurn(t, e, s, "r", "remind me")
			if _, ok := schedulePending(t, e, s, "r"); ok {
				t.Fatal("refused arguments parked for approval")
			}
			must(t, l.Release(t.Context()))
			if got := scheduleResult(t, e, id); !strings.Contains(got, tc.want) {
				t.Fatalf("result = %s, want %q", got, tc.want)
			}
			wantEq(t, "rows", scheduleRows(t, e), 0)
			wantEq(t, "intents", scheduleIntents(t, e), 0)
		})
	}
}

// TestScheduleCreateScopedIdempotentCapped: the row is scoped to the caller,
// named from the call, replay-safe and capped at ten enabled rows (B4).
func TestScheduleCreateScopedIdempotentCapped(t *testing.T) {
	name := regexp.MustCompile(`^t-[0-9a-f]{32}$`)
	t.Run("approved row", func(t *testing.T) {
		e := scheduleToolEngine(t)
		scheduleRule(t, e, "s", ScheduleCreateName, ToolApproved)
		at := atAhead(2 * time.Hour)
		args := fmt.Sprintf(`{"at":%q,"prompt":"buy milk"}`, at)
		scheduleCall(t, e, ScheduleCreateName, args)
		id, l := scheduleTurn(t, e, "s", "r", "remind me")
		must(t, l.Release(t.Context()))
		wantEq(t, "rows", scheduleRows(t, e), 1)
		wantEq(t, "session", q[string](t, e, `SELECT session_id FROM arclet_core.schedule`), "s")
		got := q[string](t, e, `SELECT name FROM arclet_core.schedule`)
		if !name.MatchString(got) {
			t.Fatalf("name = %q, want t- plus 32 hex", got)
		}
		wantEq(t, "next_run_at", q[bool](t, e, `SELECT next_run_at = $1::timestamptz FROM arclet_core.schedule`, at), true)
		if reply := scheduleResult(t, e, id); !strings.Contains(reply, got) {
			t.Fatalf("result = %s, want the derived name %q", reply, got)
		}
		// Replay of the same call: the insert-or-get returns the same row.
		child := q[int64](t, e, `SELECT id FROM arclet_core.task WHERE parent_id=$1 AND kind='tool'`, id)
		res, err := e.Tools[ScheduleCreateName].Run(t.Context(), json.RawMessage(args), fmt.Sprintf("s:%d", child))
		must(t, err)
		var again struct {
			ID int64 `json:"id"`
		}
		b, err := json.Marshal(res)
		must(t, err)
		must(t, json.Unmarshal(b, &again))
		wantEq(t, "replayed id", again.ID, q[int64](t, e, `SELECT id FROM arclet_core.schedule`))
		wantEq(t, "rows after replay", scheduleRows(t, e), 1)
	})
	t.Run("cap", func(t *testing.T) {
		e := scheduleToolEngine(t)
		for i := range 10 {
			_, err := e.AddSchedule(t.Context(), "s", fmt.Sprintf("c%d", i), "seeded", "0 8 * * *", "UTC", nil)
			must(t, err)
		}
		scheduleRule(t, e, "s", ScheduleCreateName, ToolApproved)
		scheduleCall(t, e, ScheduleCreateName, fmt.Sprintf(`{"at":%q,"prompt":"eleventh"}`, atAhead(time.Hour)))
		id, l := scheduleTurn(t, e, "s", "r", "remind me")
		must(t, l.Release(t.Context()))
		if got := scheduleResult(t, e, id); !strings.Contains(got, "schedule limit reached") {
			t.Fatalf("result = %s, want schedule limit reached", got)
		}
		wantEq(t, "rows at the cap", scheduleRows(t, e), 10)
		// Control: the CLI path has no cap.
		_, err := e.AddSchedule(t.Context(), "s", "cli-eleventh", "seeded", "0 8 * * *", "UTC", nil)
		must(t, err)
		wantEq(t, "rows after CLI add", scheduleRows(t, e), 11)
	})
	t.Run("late approval", func(t *testing.T) {
		e := scheduleToolEngine(t)
		scheduleCall(t, e, ScheduleCreateName, fmt.Sprintf(`{"at":%q,"prompt":"late"}`, atAhead(61*time.Second)))
		id, l := scheduleTurn(t, e, "s", "r", "remind me")
		time.Sleep(2 * time.Second)
		scheduleDecide(t, e, "s", "r", "allow_once")
		must(t, l.Drive(t.Context()))
		must(t, l.Release(t.Context()))
		if got := scheduleResult(t, e, id); !strings.Contains(got, "invalid schedule arguments") {
			t.Fatalf("result = %s, want the stale one-shot refusal", got)
		}
		wantEq(t, "rows", scheduleRows(t, e), 0)
	})
}

// TestScheduleCancelCompareAndSwap: id, session and prompt must all match (§2, B9).
func TestScheduleCancelCompareAndSwap(t *testing.T) {
	e := scheduleToolEngine(t)
	must(t, e.CreateSession(t.Context(), "b"))
	bid, err := e.AddSchedule(t.Context(), "b", "cli-b", "b's prompt", "0 8 * * *", "UTC", nil)
	must(t, err)
	aid, err := e.AddSchedule(t.Context(), "s", "cli-a", "a's prompt", "0 8 * * *", "UTC", nil)
	must(t, err)
	scheduleCall(t, e, ScheduleListName, `{}`)
	id, l := scheduleTurn(t, e, "s", "r", "list")
	must(t, l.Release(t.Context()))
	if got := scheduleResult(t, e, id); strings.Contains(got, "cli-b") || !strings.Contains(got, "cli-a") {
		t.Fatalf("list = %s, want only the caller's rows", got)
	}
	cases := []struct {
		name     string
		id, args string
		rows     int
	}{
		{"another session's row", fmt.Sprint(bid), fmt.Sprintf(`{"id":%d,"prompt":%q}`, bid, "b's prompt"), 2},
		{"wrong prompt", fmt.Sprint(aid), fmt.Sprintf(`{"id":%d,"prompt":%q}`, aid, "wrong"), 2},
		{"exact pair", fmt.Sprint(aid), fmt.Sprintf(`{"id":%d,"prompt":%q}`, aid, "a's prompt"), 1},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request := fmt.Sprintf("r%d", i+2)
			scheduleCall(t, e, ScheduleCancelName, tc.args)
			root, l := scheduleTurn(t, e, "s", request, "cancel")
			scheduleDecide(t, e, "s", request, "allow_once")
			must(t, l.Drive(t.Context()))
			must(t, l.Release(t.Context()))
			got := scheduleResult(t, e, root)
			if tc.rows == 2 && !strings.Contains(got, "no such schedule") {
				t.Fatalf("result = %s, want no such schedule", got)
			}
			if tc.rows == 1 && strings.Contains(got, "no such schedule") {
				t.Fatalf("result = %s, want deletion", got)
			}
			wantEq(t, "rows", scheduleRows(t, e), tc.rows)
		})
	}
	wantEq(t, "b's row intact", q[int](t, e, `SELECT count(*) FROM arclet_core.schedule WHERE id=$1`, bid), 1)
}

// TestScheduleToolFiresIntoCreatingSession: the occurrence is an ordinary turn
// of the creating session, read with that session's rules at fire time (§4).
func TestScheduleToolFiresIntoCreatingSession(t *testing.T) {
	e := scheduleToolEngine(t)
	e.Tools["probe"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
		return "ran", nil
	})
	scheduleRule(t, e, "s", ScheduleCreateName, ToolApproved)
	scheduleCall(t, e, ScheduleCreateName, `{"prompt":"sched probe","cron":"0 8 * * *","tz":"UTC"}`)
	_, l := scheduleTurn(t, e, "s", "r", "remind me daily")
	must(t, l.Release(t.Context()))
	id := q[int64](t, e, `SELECT id FROM arclet_core.schedule`)
	scheduleRule(t, e, "s", "probe", ToolDenied)
	e.Model = &toolModel{step: func([]wireMsg) (string, string) { return "reminded", "" }}
	wantEq(t, "admitted", fireNow(t, e, id), 1)
	request := q[string](t, e, `SELECT request_id FROM arclet_core.submission WHERE request_id LIKE 'sched-%'`)
	if !strings.HasPrefix(request, fmt.Sprintf("sched-%d-", id)) {
		t.Fatalf("request id = %q, want sched-%d-<unix>", request, id)
	}
	wantEq(t, "no report", q[bool](t, e, `SELECT NOT report FROM arclet_core.submission WHERE request_id=$1`, request), true)
	drainTurn(t, e, "s")
	for _, d := range e.Model.(*toolModel).reqs[0].Tools {
		wantEq(t, "fired turn declaration", d.Function.Name == "probe", false)
	}
	n, err := e.FireDueSchedules(t.Context())
	must(t, err)
	wantEq(t, "second pass", n, 0)
}

// TestScheduleWildcardDoesNotApprove: a wildcard allow never approves an
// AlwaysAsk tool; wildcard ask and denied keep their effect (B1).
func TestScheduleWildcardDoesNotApprove(t *testing.T) {
	for _, pattern := range []string{"*", "s*"} {
		t.Run(pattern, func(t *testing.T) {
			e := scheduleToolEngine(t)
			scheduleRule(t, e, "s", pattern, ToolApproved)
			scheduleCall(t, e, ScheduleCreateName, fmt.Sprintf(`{"at":%q,"prompt":"buy milk"}`, atAhead(time.Hour)))
			_, l := scheduleTurn(t, e, "s", "r", "remind me")
			if _, ok := schedulePending(t, e, "s", "r"); !ok {
				t.Fatal("wildcard allow approved an always-ask tool")
			}
			wantEq(t, "rows before review", scheduleRows(t, e), 0)
			scheduleDecide(t, e, "s", "r", "allow_once")
			must(t, l.Drive(t.Context()))
			must(t, l.Release(t.Context()))
			wantEq(t, "rows after allow", scheduleRows(t, e), 1)
		})
	}
}

// TestScheduleFiredTurnRefusesCreate is B3: a fired turn never creates a schedule.
func TestScheduleFiredTurnRefusesCreate(t *testing.T) {
	e := scheduleToolEngine(t)
	scheduleRule(t, e, "s", ScheduleCreateName, ToolApproved)
	id, err := e.AddSchedule(t.Context(), "s", "cli", "sched probe", "", "UTC", ptr(time.Now().Add(-time.Minute)))
	must(t, err)
	scheduleCall(t, e, ScheduleCreateName, fmt.Sprintf(`{"at":%q,"prompt":"next"}`, atAhead(time.Hour)))
	wantEq(t, "admitted", fireNow(t, e, id), 1)
	drainTurn(t, e, "s")
	wantEq(t, "rows", scheduleRows(t, e), 1)
	wantEq(t, "refusal", q[bool](t, e, `SELECT result::text LIKE '%schedule unavailable%' FROM arclet_core.task
		WHERE parent_id=(SELECT task_id FROM arclet_core.submission WHERE request_id LIKE 'sched-%') AND kind='tool'`), true)
}

// TestScheduleFiredTurnRefusesToPark is B6: a parkable call in a fired turn
// settles at once instead of waiting for a client that is not there.
func TestScheduleFiredTurnRefusesToPark(t *testing.T) {
	e := scheduleToolEngine(t)
	e.Tools["probe"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
		return "ran", nil
	})
	scheduleRule(t, e, "s", "probe", ToolAsk)
	id, err := e.AddSchedule(t.Context(), "s", "cli", "sched probe", "", "UTC", ptr(time.Now().Add(-time.Minute)))
	must(t, err)
	scheduleCall(t, e, "probe", `{}`)
	wantEq(t, "admitted", fireNow(t, e, id), 1)
	drainTurn(t, e, "s")
	wantEq(t, "sleeping tasks", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE state='sleeping'`), 0)
	wantEq(t, "refusal", q[bool](t, e, `SELECT result::text LIKE '%approval unavailable in a scheduled turn%' FROM arclet_core.task
		WHERE parent_id=(SELECT task_id FROM arclet_core.submission WHERE request_id LIKE 'sched-%') AND kind='tool'`), true)
}

// TestScheduleFiredTurnEffects is B7's effect table: writes apply unattended in
// accept-edits and refuse in ask; a safe non-write tool runs in both modes.
func TestScheduleFiredTurnEffects(t *testing.T) {
	t.Run("write accept-edits", func(t *testing.T) {
		e, root, _ := newWorkspaceWriteTestEngine(t, true, func(context.Context, string, string) error { return nil })
		must(t, e.RegisterScheduleTools())
		must(t, e.CreateSession(t.Context(), "s"))
		id, err := e.AddSchedule(t.Context(), "s", "cli", "sched probe", "", "UTC", ptr(time.Now().Add(-time.Minute)))
		must(t, err)
		scheduleCall(t, e, "write_file", `{"path":"note.txt","content":"scheduled"}`)
		wantEq(t, "admitted", fireNow(t, e, id), 1)
		drainTurn(t, e, "s")
		data, err := os.ReadFile(filepath.Join(root, "note.txt"))
		must(t, err)
		wantEq(t, "file", string(data), "scheduled")
		wantEq(t, "sleeping tasks", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE state='sleeping'`), 0)
	})
	t.Run("write ask", func(t *testing.T) {
		e, root, _ := newWorkspaceWriteTestEngine(t, true, func(context.Context, string, string) error { return nil })
		must(t, e.RegisterScheduleTools())
		must(t, e.CreateSession(t.Context(), "s"))
		_, err := e.SetSessionApprovalMode(t.Context(), "s", "ask")
		must(t, err)
		id, err := e.AddSchedule(t.Context(), "s", "cli", "sched probe", "", "UTC", ptr(time.Now().Add(-time.Minute)))
		must(t, err)
		scheduleCall(t, e, "write_file", `{"path":"note.txt","content":"scheduled"}`)
		wantEq(t, "admitted", fireNow(t, e, id), 1)
		drainTurn(t, e, "s")
		if _, err := os.Stat(filepath.Join(root, "note.txt")); !os.IsNotExist(err) {
			t.Fatalf("an unattended write applied in ask mode: %v", err)
		}
		wantEq(t, "sleeping tasks", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE state='sleeping'`), 0)
		wantEq(t, "refusal", q[bool](t, e, `SELECT result::text LIKE '%approval unavailable in a scheduled turn%' FROM arclet_core.task
			WHERE parent_id=(SELECT task_id FROM arclet_core.submission WHERE request_id LIKE 'sched-%') AND kind='tool'`), true)
	})
	for _, mode := range []string{"ask", "accept-edits"} {
		t.Run("egress "+mode, func(t *testing.T) {
			e := scheduleToolEngine(t)
			_, err := e.SetSessionApprovalMode(t.Context(), "s", mode)
			must(t, err)
			calls := 0
			e.Tools["web_fetch"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
				calls++
				return "fetched", nil
			})
			id, err := e.AddSchedule(t.Context(), "s", "cli", "sched probe", "", "UTC", ptr(time.Now().Add(-time.Minute)))
			must(t, err)
			scheduleCall(t, e, "web_fetch", `{"url":"https://example.invalid/"}`)
			wantEq(t, "admitted", fireNow(t, e, id), 1)
			drainTurn(t, e, "s")
			wantEq(t, "fetches", calls, 1)
			wantEq(t, "sleeping tasks", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE state='sleeping'`), 0)
		})
	}
}

// TestScheduleTwoIdenticalCreates: allow_once is per call, so two identical
// calls in one turn are two reviews and two rows with distinct names (R6.8).
func TestScheduleTwoIdenticalCreates(t *testing.T) {
	e := scheduleToolEngine(t)
	args := fmt.Sprintf(`{"at":%q,"prompt":"buy milk"}`, atAhead(2*time.Hour))
	e.Model = &toolModel{step: oneRound(callJSON("c1", ScheduleCreateName, args), callJSON("c2", ScheduleCreateName, args))}
	_, l := scheduleTurn(t, e, "s", "r", "remind me twice")
	scheduleDecide(t, e, "s", "r", "allow_once")
	must(t, l.Drive(t.Context()))
	scheduleDecide(t, e, "s", "r", "allow_once")
	must(t, l.Drive(t.Context()))
	must(t, l.Release(t.Context()))
	wantEq(t, "rows", scheduleRows(t, e), 2)
	wantEq(t, "distinct names", q[int](t, e, `SELECT count(DISTINCT name) FROM arclet_core.schedule`), 2)
}

func ptr[T any](v T) *T { return &v }

// TestScheduleToolControls pins the two post-GREEN controls §6 names: a
// redaction marker never reaches the handler, and a direct task cannot run a
// turn-only tool.
func TestScheduleToolControls(t *testing.T) {
	e := scheduleToolEngine(t)
	scheduleCall(t, e, ScheduleCreateName, fmt.Sprintf(`{"at":%q,"prompt":"[REDACTED:secret]"}`, atAhead(time.Hour)))
	id, l := scheduleTurn(t, e, "s", "r", "remind me")
	if _, ok := schedulePending(t, e, "s", "r"); ok {
		t.Fatal("marked arguments parked for review")
	}
	must(t, l.Release(t.Context()))
	if got := scheduleResult(t, e, id); !strings.Contains(got, "redaction_placeholder") {
		t.Fatalf("result = %s, want redaction_placeholder", got)
	}
	wantEq(t, "rows", scheduleRows(t, e), 0)
	direct, err := e.Submit(t.Context(), "s", "direct", "tool", toolInput{Tool: ScheduleCreateName,
		Args: json.RawMessage(fmt.Sprintf(`{"at":%q,"prompt":"x"}`, atAhead(time.Hour)))})
	must(t, err)
	drainTurn(t, e, "s")
	wantJSON(t, e, direct, `{"error":"unknown tool schedule_create"}`)
}

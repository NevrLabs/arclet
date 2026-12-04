package engine

// G12 model-visible schedules (docs/plans/schedule-tool-design.md v1.2).
// Three turn-only local tools write the same arclet_core.schedule rows through
// the same validators and the same FireDueSchedules as the operator CLI: no
// second scheduler, no occurrence table, no migration, no new delivery path.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	ScheduleCreateName = "schedule_create"
	ScheduleListName   = "schedule_list"
	ScheduleCancelName = "schedule_cancel"

	schedulePromptBytes = 512 // cheap pre-check; the review bound is below
	scheduleCap         = 10  // enabled rows per session, CLI rows included
	scheduleMaxAhead    = 365 * 24 * time.Hour
	scheduleMinAhead    = time.Minute

	// approvalUnavailable is B6: a turn admitted by FireDueSchedules never
	// parks, because no client is attached to answer it.
	approvalUnavailable = "approval unavailable in a scheduled turn"
	// approvalUnavailableFault says the origin could not be read at all, so it
	// promises nothing about the turn.
	approvalUnavailableFault = "approval unavailable"
)

var (
	ErrScheduleUnavailable = errors.New("schedule unavailable")
	ErrScheduleLimit       = errors.New("schedule limit reached")
	errScheduleArgs        = errors.New("invalid schedule arguments")
)

// RegisterScheduleTools binds the three schedule tools in-process. The caller
// gates this on ARCLET_SCHEDULE_TOOLS=1, which keeps every session's
// declarations byte-identical when the tools are off.
func (e *Engine) RegisterScheduleTools() error {
	tools := map[string]Tool{
		ScheduleCreateName: {
			Description: "Create a reminder for this session. Its prompt arrives later as a new turn of this " +
				"session, with or without a client attached, so it must say what it is in its own words. Pass either " +
				"`at` (one-shot, RFC3339 with offset, more than 60 seconds and at most 365 days ahead) or `cron` with " +
				"`tz` (recurring; the minute field must be one number, so it fires at most once an hour). Keep the " +
				"prompt well under 512 bytes: the approval card shows its escaped form, which must fit too. Needs " +
				"approval unless an exact schedule_create rule approves it.",
			Schema: json.RawMessage(`{"type":"object","required":["prompt"],"additionalProperties":false,"properties":{` +
				`"prompt":{"type":"string","minLength":1,"maxLength":512},` +
				`"at":{"type":"string","description":"One-shot: RFC3339 with offset, more than 60 seconds and at most 365 days ahead"},` +
				`"cron":{"type":"string","description":"Recurring: 5-field cron, minute field one number, at most one fire an hour"},` +
				`"tz":{"type":"string","description":"IANA zone, required with cron"}}}`),
			AlwaysAsk:        true,
			InvalidArgsReply: `{"error":"invalid schedule arguments"}`,
			InvalidArgsWhy:   schedulePreviewRefusal,
			ValidateArgs:     func(raw json.RawMessage) bool { _, ok := decodeScheduleCreate(raw); return ok },
			ValidateFresh:    scheduleFreshArgs,
		},
		ScheduleListName: {
			Description:      "List this session's schedules that are still enabled or recurring, with the next fire time.",
			Schema:           json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`),
			InvalidArgsReply: `{"error":"invalid schedule arguments"}`,
			ValidateArgs:     func(raw json.RawMessage) bool { return emptyArgs(raw) },
		},
		ScheduleCancelName: {
			Description: "Cancel one of this session's schedules. Pass its id and its exact prompt so the approval " +
				"names it. Stops future fires only; an occurrence already running still finishes. Needs approval " +
				"unless an exact schedule_cancel rule approves it.",
			Schema: json.RawMessage(`{"type":"object","required":["id","prompt"],"additionalProperties":false,"properties":{` +
				`"id":{"type":"integer","minimum":1},` +
				`"prompt":{"type":"string","minLength":1,"maxLength":512,"description":"The exact prompt of the schedule to cancel"}}}`),
			AlwaysAsk:        true,
			InvalidArgsReply: `{"error":"invalid schedule arguments"}`,
			InvalidArgsWhy:   schedulePreviewRefusal,
			ValidateArgs:     func(raw json.RawMessage) bool { _, _, ok := decodeScheduleCancel(raw); return ok },
		},
	}
	for name := range tools {
		if _, exists := e.Tools[name]; exists {
			return errors.New("schedule tool name collision")
		}
	}
	if e.Tools == nil {
		e.Tools = make(map[string]Tool)
	}
	for name, tool := range tools {
		tool.Version, tool.Replay, tool.Scope = 1, "safe", "arclet:"+name+"/v1"
		tool.TurnOnly, tool.ReplyLimit = true, 16<<10
		tool.Run = func(ctx context.Context, raw json.RawMessage, key string) (any, error) {
			return e.runScheduleTool(ctx, name, raw, key)
		}
		e.Tools[name] = tool
	}
	return nil
}

type scheduleArgs struct {
	Prompt string
	Expr   string
	TZ     string
	At     *time.Time
}

// decodeScheduleCreate strictly decodes the create arguments, then applies the
// tool's own limits: exactly one of at or cron+tz, a single-value minute field
// inside the five-year scan, and a prompt whose escaped form fits the card.
func decodeScheduleCreate(raw json.RawMessage) (scheduleArgs, bool) {
	var a scheduleArgs
	fields, ok := InputFields(raw)
	if !ok {
		return a, false
	}
	var at, cron, tz string
	for field, value := range fields {
		switch field {
		case "prompt":
			ok = InputString(value, &a.Prompt)
		case "at":
			ok = InputString(value, &at)
		case "cron":
			ok = InputString(value, &cron)
		case "tz":
			ok = InputString(value, &tz)
		default:
			ok = false
		}
		if !ok {
			return a, false
		}
	}
	// A model must not schedule a session command (/remember, /forget,
	// /memory): the fired turn would route it to the command path. Use the
	// router's own classifier, so leading whitespace cannot slip through (F2).
	if !validScheduleToolPrompt(a.Prompt) || PromptKind(a.Prompt) != TurnKind || !scheduleArgsReviewable(raw) {
		return a, false
	}
	switch {
	case at != "" && cron != "":
		return a, false
	case cron != "":
		if tz == "" {
			return a, false
		}
		if _, err := time.LoadLocation(tz); err != nil || !singleMinute(cron) {
			return a, false
		}
		if _, err := parseCron(cron); err != nil {
			return a, false
		}
		a.Expr, a.TZ = cron, tz
	case at != "":
		if tz != "" {
			return a, false
		}
		when, err := time.Parse(time.RFC3339, at)
		if err != nil {
			return a, false
		}
		a.At, a.TZ = &when, "UTC"
	default:
		return a, false
	}
	return a, true
}

func decodeScheduleCancel(raw json.RawMessage) (int64, string, bool) {
	var id int64
	var prompt string
	fields, ok := InputFields(raw)
	if !ok {
		return 0, "", false
	}
	for field, value := range fields {
		switch field {
		case "id":
			ok = json.Unmarshal(value, &id) == nil && id > 0 && strconv.FormatInt(id, 10) == string(value)
		case "prompt":
			ok = InputString(value, &prompt)
		default:
			ok = false
		}
		if !ok {
			return 0, "", false
		}
	}
	if _, ok := fields["id"]; !ok || !validScheduleToolPrompt(prompt) || !scheduleArgsReviewable(raw) {
		return 0, "", false
	}
	return id, prompt, true
}

func emptyArgs(raw json.RawMessage) bool {
	fields, ok := InputFields(raw)
	return ok && len(fields) == 0
}

func validScheduleToolPrompt(prompt string) bool {
	return len(prompt) >= 1 && len(prompt) <= schedulePromptBytes &&
		strings.TrimSpace(prompt) != "" && !strings.ContainsRune(prompt, 0)
}

// singleMinute keeps a model-written cron to at most one fire an hour: the
// minute field must be one number, not a range, list, step or star.
func singleMinute(expr string) bool {
	fields := strings.Fields(expr)
	return len(fields) == 5 && len(fields[0]) <= 2 && strings.Trim(fields[0], "0123456789") == ""
}

// scheduleArgsReviewable is the same projection planToolCall reviews: compact
// the stored arguments, then escape them into the 768-byte card. Incomplete
// means the human would approve text they cannot see.
func scheduleArgsReviewable(raw json.RawMessage) bool {
	var args bytes.Buffer
	if json.Compact(&args, raw) != nil {
		return false
	}
	_, complete := escapeReview(args.String(), toolArgsPreviewLimit)
	return complete
}

// schedulePreviewRefusal names the one refusal a model can act on differently:
// a prompt that fits 512 bytes but not the escaped card (B5).
func schedulePreviewRefusal(raw json.RawMessage) string {
	var args struct {
		Prompt string `json:"prompt"`
	}
	if json.Unmarshal(raw, &args) != nil || len(args.Prompt) > schedulePromptBytes || scheduleArgsReviewable(raw) {
		return ""
	}
	return `{"error":"schedule prompt too long to review"}`
}

// scheduleFreshArgs is the pre-review freshness check: a fresh one-shot must
// land in its window and a cron must have a realizable occurrence before a
// human is asked to approve it. It runs before spawn and again when a first
// review is published; a replay of an existing row skips it (B4, F3).
func scheduleFreshArgs(raw json.RawMessage) bool {
	a, ok := decodeScheduleCreate(raw)
	if !ok {
		return false
	}
	if a.At != nil {
		return inScheduleWindow(*a.At)
	}
	loc, err := time.LoadLocation(a.TZ)
	if err != nil {
		return false
	}
	spec, err := parseCron(a.Expr)
	if err != nil {
		return false
	}
	_, ok = nextAfter(spec, loc, time.Now())
	return ok
}

func inScheduleWindow(at time.Time) bool {
	ahead := time.Until(at)
	return ahead > scheduleMinAhead && ahead <= scheduleMaxAhead
}

// scheduleFresh is the authoritative fresh-create admission: the one-shot's
// window, or a cron's first occurrence inside the five-year scan. It runs only
// on the new-row branch, under the session admission lock (B4).
func scheduleFresh(a scheduleArgs) (time.Time, error) {
	if a.At != nil {
		if !inScheduleWindow(*a.At) {
			return time.Time{}, errScheduleArgs
		}
		return a.At.UTC(), nil
	}
	loc, err := time.LoadLocation(a.TZ)
	if err != nil {
		return time.Time{}, errScheduleArgs
	}
	spec, err := parseCron(a.Expr)
	if err != nil {
		return time.Time{}, errScheduleArgs
	}
	first, ok := nextAfter(spec, loc, time.Now())
	if !ok {
		return time.Time{}, errScheduleArgs
	}
	return first, nil
}

// scheduleOpKey splits the engine's operation key ("session:task") back into
// the caller identity, exactly as the session tools do.
func scheduleOpKey(key string) (string, int64, bool) {
	session, task, ok := strings.Cut(key, ":")
	n, err := strconv.ParseInt(task, 10, 64)
	if !ok || !validScheduleName(session) || err != nil || n <= 0 || strconv.FormatInt(n, 10) != task {
		return "", 0, false
	}
	return session, n, true
}

// fired reports whether the root turn that admitted taskID was submitted by
// FireDueSchedules. Engines may override the read (test seam).
func (e *Engine) fired(ctx context.Context, q contextQuery, taskID int64) (bool, error) {
	if e.firedLookup != nil {
		return e.firedLookup(ctx, q, taskID)
	}
	return firedRoot(ctx, q, taskID)
}

// firedRoot reports whether the root turn that admitted this tool child was
// submitted by FireDueSchedules: its request ID starts with "sched-" (B3, B6).
func firedRoot(ctx context.Context, q contextQuery, task int64) (bool, error) {
	var fired bool
	err := q.QueryRow(ctx, `SELECT coalesce((SELECT s.request_id LIKE 'sched-%'
		FROM arclet_core.task t JOIN arclet_core.submission s ON s.session_id=t.session_id AND s.task_id=t.parent_id
		WHERE t.id=$1), false)`, task).Scan(&fired)
	return fired, err
}

// addToolSchedule inserts one schedule for an admitted session in a single
// transaction under the session admission lock. A replay of a committed create
// returns its row whatever the clock now says; the time-relative checks are
// fresh-create checks and run only on the new-row branch (B4). A fired turn is
// refused here before any row (B3).
func (e *Engine) addToolSchedule(ctx context.Context, session string, toolTask int64, name string, a scheduleArgs) (int64, time.Time, error) {
	var id int64
	var run time.Time
	err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		if err := lockSessionAdmission(ctx, tx, session); err != nil {
			return err
		}
		fired, err := e.fired(ctx, tx, toolTask)
		if err != nil {
			return err
		}
		if fired {
			return ErrScheduleUnavailable
		}
		err = tx.QueryRow(ctx, `SELECT id, next_run_at FROM arclet_core.schedule WHERE session_id=$1 AND name=$2`,
			session, name).Scan(&id, &run)
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if run, err = scheduleFresh(a); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO arclet_core.schedule(session_id, name, prompt, cron, tz, next_run_at)
			VALUES ($1,$2,$3,$4,$5,$6) RETURNING id`,
			session, name, a.Prompt, a.Expr, a.TZ, run).Scan(&id); err != nil {
			return err
		}
		var enabled int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM arclet_core.schedule WHERE session_id=$1 AND enabled`, session).Scan(&enabled); err != nil {
			return err
		}
		if enabled > scheduleCap {
			return ErrScheduleLimit
		}
		return nil
	})
	return id, run, err
}

type scheduleView struct {
	ID      int64     `json:"id"`
	Name    string    `json:"name"`
	Prompt  string    `json:"prompt"`
	Cron    string    `json:"cron,omitempty"`
	TZ      string    `json:"tz"`
	NextRun time.Time `json:"next_run_at"`
	Enabled bool      `json:"enabled"`
	Done    bool      `json:"done"`
}

// sessionSchedules is the caller's own projection: never the all-sessions
// form, no session column and no installation-wide identifiers.
func (e *Engine) sessionSchedules(ctx context.Context, session string) ([]scheduleView, error) {
	rows, err := e.Pool.Query(ctx, `SELECT id, name, prompt, cron, tz, next_run_at, enabled, `+oneShotDoneSQL+`
		FROM arclet_core.schedule s WHERE s.session_id=$1 AND (s.enabled OR s.cron <> '') ORDER BY s.id`, session)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (scheduleView, error) {
		var v scheduleView
		return v, r.Scan(&v.ID, &v.Name, &v.Prompt, &v.Cron, &v.TZ, &v.NextRun, &v.Enabled, &v.Done)
	})
}

func (e *Engine) runScheduleTool(ctx context.Context, name string, raw json.RawMessage, opKey string) (any, error) {
	session, task, ok := scheduleOpKey(opKey)
	if !ok {
		return nil, ErrScheduleUnavailable
	}
	switch name {
	case ScheduleCreateName:
		args, ok := decodeScheduleCreate(raw)
		if !ok {
			return nil, errScheduleArgs
		}
		derived := "t-" + callDigest(opKey)[:32]
		id, next, err := e.addToolSchedule(ctx, session, task, derived, args)
		if err != nil {
			if errors.Is(err, ErrScheduleLimit) || errors.Is(err, ErrScheduleUnavailable) || errors.Is(err, errScheduleArgs) {
				return nil, err
			}
			return nil, ErrScheduleUnavailable
		}
		return map[string]any{"id": id, "name": derived, "next_run_at": next}, nil
	case ScheduleListName:
		if !emptyArgs(raw) {
			return nil, errScheduleArgs
		}
		schedules, err := e.sessionSchedules(ctx, session)
		if err != nil {
			return nil, ErrScheduleUnavailable
		}
		if schedules == nil {
			schedules = []scheduleView{}
		}
		return map[string]any{"now": time.Now().UTC(), "schedules": schedules}, nil
	case ScheduleCancelName:
		id, prompt, ok := decodeScheduleCancel(raw)
		if !ok {
			return nil, errScheduleArgs
		}
		if err := e.DeleteSessionSchedule(ctx, session, id, prompt); err != nil {
			if errors.Is(err, ErrNoSchedule) {
				return nil, err
			}
			return nil, ErrScheduleUnavailable
		}
		return map[string]any{"id": id}, nil
	default:
		return nil, ErrScheduleUnavailable
	}
}

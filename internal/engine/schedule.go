package engine

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // IANA zones without a host zoneinfo database

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Durable schedules (B7, docs/plans/schedules.md): one-shot and 5-field cron
// prompts for a session, fired exactly once per occurrence by a gateway claim.

var (
	ErrNoSchedule        = errors.New("no such schedule")
	ErrDuplicateSchedule = errors.New("schedule name already exists")
	ErrInvalidSchedule   = errors.New("invalid schedule")
	ErrScheduleDone      = errors.New("one-shot schedule already fired")
)

const maxCron = 128

// ponytail: minute stepping with a month-only skip; a never-matching cron
// costs one full horizon scan (about 2.6M minutes) at add time. Add day or
// hour skipping if that scan ever shows up.
const cronHorizon = 5 * 366 * 24 * 60

type cronField uint64

func (f cronField) has(v uint64) bool { return f&(1<<v) != 0 }

type cronSpec struct {
	min, hour, dom, mon, dow cronField
	domStar, dowStar         bool // the day field starts with * (Vixie DOM_STAR/DOW_STAR)
}

func cronValue(s string, lo, hi uint64) (uint64, error) {
	v, err := strconv.ParseUint(s, 10, 8)
	if err != nil || v < lo || v > hi {
		return 0, fmt.Errorf("value %q out of range %d-%d", s, lo, hi)
	}
	return v, nil
}

// parseCron parses "min hour dom month dow": numbers, *, lists, ranges and
// */step or range/step. Numbers only; dow 0 and 7 are Sunday.
func parseCron(expr string) (cronSpec, error) {
	var c cronSpec
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return c, fmt.Errorf("cron %q must have 5 fields", expr)
	}
	bounds := [...][2]uint64{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	targets := [...]*cronField{&c.min, &c.hour, &c.dom, &c.mon, &c.dow}
	c.domStar, c.dowStar = strings.HasPrefix(fields[2], "*"), strings.HasPrefix(fields[4], "*")
	for i, field := range fields {
		lo, hi := bounds[i][0], bounds[i][1]
		for _, item := range strings.Split(field, ",") {
			rng, stepStr, stepped := strings.Cut(item, "/")
			step := uint64(1)
			if stepped {
				n, err := strconv.ParseUint(stepStr, 10, 8)
				if err != nil || n == 0 {
					return c, fmt.Errorf("cron %q: bad step in %q", expr, item)
				}
				step = n
			}
			first, last := lo, hi
			if rng != "*" {
				from, to, ranged := strings.Cut(rng, "-")
				if !ranged {
					if stepped {
						return c, fmt.Errorf("cron %q: a step needs * or a range in %q", expr, item)
					}
					from, to = rng, rng
				}
				var err error
				if first, err = cronValue(from, lo, hi); err != nil {
					return c, fmt.Errorf("cron %q: %w", expr, err)
				}
				if last, err = cronValue(to, lo, hi); err != nil {
					return c, fmt.Errorf("cron %q: %w", expr, err)
				}
				if first > last {
					return c, fmt.Errorf("cron %q: inverted range in %q", expr, item)
				}
			}
			for v := first; v <= last; v += step {
				d := v
				if i == 4 && d == 7 {
					d = 0 // Sunday may be written 0 or 7
				}
				*targets[i] |= 1 << d
			}
		}
	}
	return c, nil
}

// match applies the Vixie day rule: if either day field starts with *, both
// must match (a plain * matches every day); otherwise either may.
func (c cronSpec) match(t time.Time) bool {
	if !c.min.has(uint64(t.Minute())) || !c.hour.has(uint64(t.Hour())) || !c.mon.has(uint64(t.Month())) {
		return false
	}
	day, week := c.dom.has(uint64(t.Day())), c.dow.has(uint64(t.Weekday()))
	if c.domStar || c.dowStar {
		return day && week
	}
	return day || week
}

// nextAfter returns the first matching wall-clock minute strictly after after
// in loc. time.Date normalizes a spring-forward gap time to another wall
// clock and a fall-back repeat to one of its two instants, so a candidate
// counts only if it keeps the requested wall clock and is strictly later:
// gap times never fire, and a repeated wall minute fires once.
func nextAfter(c cronSpec, loc *time.Location, after time.Time) (time.Time, bool) {
	y, m, d := after.In(loc).Date()
	hh, mm, _ := after.In(loc).Clock()
	advance := func() {
		if mm++; mm > 59 {
			mm, hh = 0, hh+1
			if hh > 23 {
				hh = 0
				y, m, d = time.Date(y, m, d+1, 0, 0, 0, 0, loc).Date()
			}
		}
	}
	advance() // candidates are strictly after
	for i := 0; i < cronHorizon; i++ {
		if !c.mon.has(uint64(m)) {
			y, m, d = time.Date(y, m+1, 1, 0, 0, 0, 0, loc).Date()
			hh, mm = 0, 0
			continue
		}
		t := time.Date(y, m, d, hh, mm, 0, 0, loc)
		if ty, tm, td := t.Date(); ty == y && tm == m && td == d && t.Hour() == hh && t.Minute() == mm &&
			t.After(after) && c.match(t) {
			return t, true
		}
		advance()
	}
	return time.Time{}, false
}

// scheduleRequestID is the occurrence's admission identity: derived from
// (schedule id, occurrence time), so a crash or a second gateway derives the
// same one and the submission dedupe admits each occurrence exactly once.
func scheduleRequestID(id int64, at time.Time) string {
	return fmt.Sprintf("sched-%d-%d", id, at.Unix())
}

type Schedule struct {
	ID      int64     `json:"id"`
	Session string    `json:"session"`
	Name    string    `json:"name"`
	Prompt  string    `json:"prompt"`
	Cron    string    `json:"cron,omitempty"`
	TZ      string    `json:"tz"`
	NextRun time.Time `json:"next_run_at"`
	Enabled bool      `json:"enabled"`
	Done    bool      `json:"done"` // a one-shot whose occurrence was admitted
}

const maxScheduleName = 64

func validScheduleName(s string) bool {
	return len(s) >= 1 && len(s) <= maxScheduleName &&
		strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") == ""
}

func schedulePromptError(prompt string) error {
	switch {
	case strings.TrimSpace(prompt) == "":
		return errors.New("prompt must be nonempty")
	case len(prompt) > MaxPromptBytes:
		return errors.New("prompt must be at most 16 KiB")
	case strings.ContainsRune(prompt, 0):
		return errors.New("prompt must not contain NUL")
	}
	return nil
}

// scheduleTarget validates the shared schedule inputs and computes the first
// occurrence from the gateway clock. AddSchedule keeps its CLI semantics: any
// 5-field cron is accepted and a past `at` fires as a catch-up.
func scheduleTarget(name, prompt, expr, tz string, at *time.Time) (string, time.Time, error) {
	invalid := func(format string, a ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidSchedule, fmt.Sprintf(format, a...))
	}
	if !validScheduleName(name) {
		return "", time.Time{}, invalid("schedule name must be 1-64 letters, digits, underscores or dashes")
	}
	if err := schedulePromptError(prompt); err != nil {
		return "", time.Time{}, invalid("%v", err)
	}
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return "", time.Time{}, invalid("unknown timezone %q", tz)
	}
	var next time.Time
	switch {
	case expr != "":
		if at != nil {
			return "", time.Time{}, invalid("set either a cron expression or a time, not both")
		}
		if len(expr) > maxCron {
			return "", time.Time{}, invalid("cron expression longer than %d bytes", maxCron)
		}
		spec, err := parseCron(expr)
		if err != nil {
			return "", time.Time{}, invalid("%v", err)
		}
		var ok bool
		if next, ok = nextAfter(spec, loc, time.Now()); !ok {
			return "", time.Time{}, invalid("cron %q never matches", expr)
		}
	case at != nil:
		next = at.UTC()
	default:
		return "", time.Time{}, invalid("a schedule needs a cron expression or a time")
	}
	return tz, next, nil
}

// AddSchedule validates, then creates the session if needed and stores the
// schedule in one transaction, so a rejected add leaves nothing behind.
// expr nonempty = recurring in tz; otherwise at is the one-shot fire time.
// Validation failures wrap ErrInvalidSchedule.
func (e *Engine) AddSchedule(ctx context.Context, session, name, prompt, expr, tz string, at *time.Time) (int64, error) {
	tz, next, err := scheduleTarget(name, prompt, expr, tz, at)
	if err != nil {
		return 0, err
	}
	var id int64
	err = pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		reserved, err := reservedMessagingSession(ctx, tx, session)
		if err != nil {
			return err
		}
		if reserved {
			return ErrReservedSession
		}
		if _, err := tx.Exec(ctx, `WITH s AS (INSERT INTO arclet_core.session(id) VALUES ($1) ON CONFLICT DO NOTHING RETURNING id)
			INSERT INTO arclet_core.lease(session_id) SELECT id FROM s`, session); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO arclet_core.schedule(session_id, name, prompt, cron, tz, next_run_at)
			VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (session_id, name) DO NOTHING RETURNING id`,
			session, name, prompt, expr, tz, next).Scan(&id)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrDuplicateSchedule
	}
	return id, err
}

func (e *Engine) Schedules(ctx context.Context, session string) ([]Schedule, error) {
	rows, err := e.Pool.Query(ctx, `SELECT id, session_id, name, prompt, cron, tz, next_run_at, enabled, `+oneShotDoneSQL+`
		FROM arclet_core.schedule s WHERE ($1 = '' OR session_id = $1) ORDER BY session_id, id`, session)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Schedule, error) {
		var s Schedule
		return s, r.Scan(&s.ID, &s.Session, &s.Name, &s.Prompt, &s.Cron, &s.TZ, &s.NextRun, &s.Enabled, &s.Done)
	})
}

// oneShotDoneSQL: the one-shot's only occurrence was admitted (request IDs
// use whole Unix seconds, as scheduleRequestID does).
const oneShotDoneSQL = `(s.cron = '' AND EXISTS (SELECT 1 FROM arclet_core.submission
	WHERE session_id = s.session_id AND request_id = 'sched-' || s.id || '-' || floor(extract(epoch FROM s.next_run_at))::bigint))`

// SetSchedule pauses or resumes. Resume does not touch next_run_at, so ticks
// missed while paused coalesce to one catch-up run. A fired one-shot cannot
// be resumed.
func (e *Engine) SetSchedule(ctx context.Context, id int64, enabled bool) error {
	var done bool
	err := e.Pool.QueryRow(ctx, `UPDATE arclet_core.schedule s SET enabled = $2 AND NOT `+oneShotDoneSQL+`
		WHERE id = $1 RETURNING $2 AND `+oneShotDoneSQL, id, enabled).Scan(&done)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNoSchedule
	case err != nil:
		return err
	case done:
		return ErrScheduleDone
	}
	return nil
}

func (e *Engine) DeleteSchedule(ctx context.Context, id int64) error {
	tag, err := e.Pool.Exec(ctx, `DELETE FROM arclet_core.schedule WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNoSchedule
	}
	return nil
}

// DeleteSessionSchedule removes one row only on an exact (id, session, prompt)
// match, so a model cannot remove another session's schedule and a
// misremembered prompt removes nothing. Occurrences already admitted still run.
func (e *Engine) DeleteSessionSchedule(ctx context.Context, session string, id int64, prompt string) error {
	tag, err := e.Pool.Exec(ctx, `DELETE FROM arclet_core.schedule WHERE id=$1 AND session_id=$2 AND prompt=$3`, id, session, prompt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNoSchedule
	}
	return nil
}

const scheduleBatch = 32

// FireDueSchedules claims due schedules (FOR UPDATE SKIP LOCKED, so
// concurrent gateways never share a row) and, in the claim's transaction,
// admits each occurrence and advances next_run_at. Each row runs in its own
// savepoint: a transient database error (lock timeout, deadlock) leaves only
// that row due for the next tick, and a permanent one (request ID conflict,
// bad zone or cron) disables that row, so no row can block the queue.
// Returns how many occurrences were newly admitted.
func (e *Engine) FireDueSchedules(ctx context.Context) (int, error) {
	fired := 0
	for {
		var n, claimed int
		var failures []error
		err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT id, session_id, prompt, cron, tz, next_run_at, clock_timestamp()
				FROM arclet_core.schedule WHERE enabled AND next_run_at <= clock_timestamp()
				ORDER BY next_run_at LIMIT $1 FOR UPDATE SKIP LOCKED`, scheduleBatch)
			if err != nil {
				return err
			}
			type due struct {
				id              int64
				session, prompt string
				expr, tz        string
				at, now         time.Time
			}
			dueRows, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
				var s due
				return s, r.Scan(&s.id, &s.session, &s.prompt, &s.expr, &s.tz, &s.at, &s.now)
			})
			if err != nil {
				return err
			}
			claimed = len(dueRows)
			for _, s := range dueRows {
				var admitted bool
				err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
					var err error
					admitted, err = e.fireSchedule(ctx, sp, s.id, s.session, s.prompt, s.expr, s.tz, s.at, s.now)
					return err
				})
				if err == nil {
					if admitted {
						n++
					}
					continue
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				failures = append(failures, fmt.Errorf("schedule %d: %w", s.id, err))
				if permanentScheduleError(err) {
					if _, err := tx.Exec(ctx, `UPDATE arclet_core.schedule SET enabled=false WHERE id=$1`, s.id); err != nil {
						return err
					}
				}
			}
			return nil
		})
		fired += n
		if err != nil {
			return fired, err
		}
		// Every successful row moved strictly forward or was disabled; stop
		// on a short batch or on any failure so a retrying row cannot spin.
		if len(failures) > 0 {
			return fired, errors.Join(failures...)
		}
		if claimed < scheduleBatch {
			return fired, nil
		}
	}
}

// permanentScheduleError: retrying the same row cannot succeed (its
// occurrence ID is taken by a different payload, its zone or cron no longer
// loads, or the row violates a data or integrity constraint). Anything else,
// such as lock or statement timeouts, deadlocks or lost connections, is
// retried on the next tick.
func permanentScheduleError(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return strings.HasPrefix(pgErr.Code, "22") || strings.HasPrefix(pgErr.Code, "23")
	}
	return errors.Is(err, ErrConflict) || errors.Is(err, ErrInvalidSchedule) || errors.Is(err, ErrSkillSnapshotInvalid)
}

// fireSchedule admits one occurrence and advances the schedule inside the
// claim's transaction, so claim and admission commit together or not at all.
// The next occurrence is computed from the later of the occurrence and the
// database clock, never the gateway clock, so it is always strictly ahead.
// An occurrence is skipped (coalesced) while an earlier occurrence of the
// same schedule is still pending, so a busy session cannot queue without
// bound. admitted reports a new admission.
func (e *Engine) fireSchedule(ctx context.Context, tx pgx.Tx, id int64, session, prompt, expr, tz string, at, now time.Time) (admitted bool, err error) {
	request := scheduleRequestID(id, at)
	var existed, busy bool
	if err := tx.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM arclet_core.submission WHERE session_id=$1 AND request_id=$2),
		EXISTS (SELECT 1 FROM arclet_core.submission s JOIN arclet_core.task t ON t.id=s.task_id
			WHERE s.session_id=$1 AND s.request_id LIKE $3 AND s.request_id<>$2 AND t.state NOT IN ('done','faulted'))`,
		session, request, fmt.Sprintf("sched-%d-%%", id)).Scan(&existed, &busy); err != nil {
		return false, err
	}
	if existed || !busy {
		// Same payload split as SubmitTurn: the skill snapshot is stored, the
		// dedupe hash covers the prompt alone.
		kind, raw := PromptKind(prompt), mustJSON(prompt)
		if kind == TurnKind && e.Skill != "" {
			raw = mustJSON(turnInput{prompt, e.Skill})
		}
		if _, _, err := e.submitTx(ctx, tx, session, request, kind, raw, mustJSON(prompt), nil, false, false); err != nil {
			return false, err
		}
		admitted = !existed
	}
	if expr == "" {
		_, err := tx.Exec(ctx, `UPDATE arclet_core.schedule SET enabled=false WHERE id=$1`, id)
		return admitted, err
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return false, fmt.Errorf("%w: unknown timezone %q", ErrInvalidSchedule, tz)
	}
	spec, err := parseCron(expr)
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrInvalidSchedule, err)
	}
	base := at
	if now.After(base) {
		base = now
	}
	next, ok := nextAfter(spec, loc, base)
	if !ok {
		return false, fmt.Errorf("%w: cron %q stopped matching", ErrInvalidSchedule, expr)
	}
	_, err = tx.Exec(ctx, `UPDATE arclet_core.schedule SET next_run_at=$2 WHERE id=$1`, id, next)
	return admitted, err
}

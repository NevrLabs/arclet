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
)

// Durable schedules (B7, docs/plans/schedules.md): one-shot and 5-field cron
// prompts for a session, fired exactly once per occurrence by a gateway claim.

var (
	ErrNoSchedule        = errors.New("no such schedule")
	ErrDuplicateSchedule = errors.New("schedule name already exists")
)

// ponytail: minute stepping with a month-only skip; a never-matching cron
// costs one full horizon scan (about 2.6M minutes) at add time. Add day or
// hour skipping if that scan ever shows up.
const cronHorizon = 5 * 366 * 24 * 60

type cronField uint64

func (f cronField) has(v uint64) bool { return f&(1<<v) != 0 }

type cronSpec struct {
	min, hour, dom, mon, dow cronField
	domAll, dowAll           bool // the day fields written as *
}

func fieldMask(lo, hi uint64) cronField {
	var m cronField
	for v := lo; v <= hi; v++ {
		m |= 1 << v
	}
	return m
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
	c.domAll = c.dom == fieldMask(1, 31)
	c.dowAll = c.dow == fieldMask(0, 6)
	return c, nil
}

// match applies the Vixie day rule: with both day fields restricted, either
// may match; otherwise a restricted one must.
func (c cronSpec) match(t time.Time) bool {
	if !c.min.has(uint64(t.Minute())) || !c.hour.has(uint64(t.Hour())) || !c.mon.has(uint64(t.Month())) {
		return false
	}
	day, week := c.dom.has(uint64(t.Day())), c.dow.has(uint64(t.Weekday()))
	switch {
	case c.domAll && c.dowAll:
		return true
	case c.domAll:
		return week
	case c.dowAll:
		return day
	}
	return day || week
}

// nextAfter returns the first matching wall-clock minute strictly after after
// in loc. A spring-forward gap normalizes into a non-matching hour and so is
// skipped; a fall-back repeat fires once, at the instant time.Date picks for
// the ambiguous wall time.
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
		if t := time.Date(y, m, d, hh, mm, 0, 0, loc); c.match(t) {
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

// AddSchedule stores a schedule. expr nonempty = recurring in tz; otherwise
// at (absolute, RFC3339 from the callers) is the one-shot fire time.
func (e *Engine) AddSchedule(ctx context.Context, session, name, prompt, expr, tz string, at *time.Time) (int64, error) {
	if !validScheduleName(name) {
		return 0, errors.New("schedule name must be 1-64 letters, digits, underscores or dashes")
	}
	if err := schedulePromptError(prompt); err != nil {
		return 0, err
	}
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return 0, fmt.Errorf("unknown timezone %q", tz)
	}
	var next time.Time
	switch {
	case expr != "":
		if at != nil {
			return 0, errors.New("set either a cron expression or a time, not both")
		}
		spec, err := parseCron(expr)
		if err != nil {
			return 0, err
		}
		var ok bool
		if next, ok = nextAfter(spec, loc, time.Now()); !ok {
			return 0, fmt.Errorf("cron %q never matches", expr)
		}
	case at != nil:
		next = at.UTC()
	default:
		return 0, errors.New("a schedule needs a cron expression or a time")
	}
	var id int64
	err = pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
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
	rows, err := e.Pool.Query(ctx, `SELECT id, session_id, name, prompt, cron, tz, next_run_at, enabled
		FROM arclet_core.schedule WHERE ($1 = '' OR session_id = $1) ORDER BY session_id, id`, session)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Schedule, error) {
		var s Schedule
		return s, r.Scan(&s.ID, &s.Session, &s.Name, &s.Prompt, &s.Cron, &s.TZ, &s.NextRun, &s.Enabled)
	})
}

// SetSchedule pauses or resumes. Resume does not touch next_run_at, so ticks
// missed while paused coalesce to one catch-up run.
func (e *Engine) SetSchedule(ctx context.Context, id int64, enabled bool) error {
	tag, err := e.Pool.Exec(ctx, `UPDATE arclet_core.schedule SET enabled=$2 WHERE id=$1`, id, enabled)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNoSchedule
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

// FireDueSchedules claims due schedules (FOR UPDATE SKIP LOCKED, so
// concurrent gateways never share a row) and, in the claim's transaction,
// admits each occurrence and advances next_run_at. Returns how many
// occurrences fired.
func (e *Engine) FireDueSchedules(ctx context.Context) (int, error) {
	fired := 0
	for {
		var n int
		var failures []error
		err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT id, session_id, prompt, cron, tz, next_run_at
				FROM arclet_core.schedule WHERE enabled AND next_run_at <= clock_timestamp()
				ORDER BY next_run_at LIMIT 32 FOR UPDATE SKIP LOCKED`)
			if err != nil {
				return err
			}
			type due struct {
				id              int64
				session, prompt string
				expr, tz        string
				at              time.Time
			}
			dueRows, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
				var s due
				return s, r.Scan(&s.id, &s.session, &s.prompt, &s.expr, &s.tz, &s.at)
			})
			if err != nil {
				return err
			}
			for _, s := range dueRows {
				if err := e.fireSchedule(ctx, tx, s.id, s.session, s.prompt, s.expr, s.tz, s.at); err != nil {
					// A broken zone or cron poisons no one else: the row's
					// changes roll back with the claim released, the batch
					// commits, and the failure surfaces to the caller.
					failures = append(failures, fmt.Errorf("schedule %d: %w", s.id, err))
					continue
				}
				n++
			}
			return nil
		})
		fired += n
		if err != nil {
			return fired, err
		}
		if len(failures) > 0 {
			return fired, errors.Join(failures...)
		}
		if n == 0 {
			return fired, nil
		}
	}
}

// fireSchedule admits one occurrence and advances the schedule inside the
// claim's transaction, so claim and admission commit together or not at all.
func (e *Engine) fireSchedule(ctx context.Context, tx pgx.Tx, id int64, session, prompt, expr, tz string, at time.Time) error {
	raw := mustJSON(prompt)
	kind := PromptKind(prompt)
	if _, err := e.submitTx(ctx, tx, session, scheduleRequestID(id, at), kind, raw, raw); err != nil {
		return err
	}
	if expr == "" {
		_, err := tx.Exec(ctx, `UPDATE arclet_core.schedule SET enabled=false WHERE id=$1`, id)
		return err
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return fmt.Errorf("unknown timezone %q", tz)
	}
	spec, err := parseCron(expr)
	if err != nil {
		return err
	}
	next, ok := nextAfter(spec, loc, time.Now())
	if !ok {
		return fmt.Errorf("cron %q stopped matching", expr)
	}
	_, err = tx.Exec(ctx, `UPDATE arclet_core.schedule SET next_run_at=$2 WHERE id=$1`, id, next)
	return err
}

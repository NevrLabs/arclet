package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	must(t, err)
	return loc
}

func instant(s string) time.Time {
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return ts
}

func TestCronParse(t *testing.T) {
	t.Run("field masks", func(t *testing.T) {
		c, err := parseCron("*/15 9-17 1,15 */2 0,7")
		must(t, err)
		for _, m := range []uint64{0, 15, 30, 45} {
			if !c.min.has(m) {
				t.Fatalf("minute mask lacks %d", m)
			}
		}
		if c.min.has(1) || c.min.has(14) || c.min.has(46) {
			t.Fatal("minute mask has stray bits")
		}
		for h := uint64(9); h <= 17; h++ {
			if !c.hour.has(h) {
				t.Fatalf("hour mask lacks %d", h)
			}
		}
		if c.hour.has(8) || c.hour.has(18) {
			t.Fatal("hour mask has stray bits")
		}
		if !c.dom.has(1) || !c.dom.has(15) || c.dom.has(2) {
			t.Fatal("day-of-month mask wrong")
		}
		for m := uint64(1); m <= 12; m += 2 { // */2 steps from the range minimum
			if !c.mon.has(m) {
				t.Fatalf("month mask lacks %d", m)
			}
		}
		if c.mon.has(2) || c.mon.has(4) {
			t.Fatal("month mask has stray bits")
		}
		if c.dow != 1 { // 0 and 7 fold to Sunday alone
			t.Fatal("day-of-week mask wrong")
		}
	})
	t.Run("errors", func(t *testing.T) {
		for _, expr := range []string{
			"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *",
			"0 0 0 * *", "0 0 32 * *", "0 0 * 0 *", "0 0 * 13 *", "0 0 * * 8",
			"a * * * *", "*/0 * * * *", "1-2-3 * * * *", "5, * * * *",
			"5/15 * * * *", "1-5/0 * * * *",
		} {
			if _, err := parseCron(expr); err == nil {
				t.Fatalf("parseCron(%q) accepted", expr)
			}
		}
	})
	t.Run("next runs", func(t *testing.T) {
		cases := []struct{ expr, zone, after, want string }{
			{"*/15 * * * *", "UTC", "2026-06-01T00:07:00Z", "2026-06-01T00:15:00Z"},
			{"0 9 * * 1", "UTC", "2026-06-05T10:00:00Z", "2026-06-08T09:00:00Z"},  // Friday → Monday
			{"0 0 15 * *", "UTC", "2026-05-31T00:00:00Z", "2026-06-15T00:00:00Z"}, // day of month only: it must match
			{"0 0 15 * 1", "UTC", "2026-05-31T00:00:00Z", "2026-06-01T00:00:00Z"}, // both restricted: first Monday wins
			{"0 0 30 2 *", "UTC", "2026-06-01T00:00:00Z", ""},                     // never matches
			{"0 0 1 1 *", "UTC", "2026-06-15T00:00:00Z", "2027-01-01T00:00:00Z"},  // non-matching months skipped
			// Vixie day rule decided by a leading *, not by the mask: a full
			// range is still a restriction (either day field may match), and
			// a */step field makes both fields required.
			{"0 0 1-31 * 1", "UTC", "2026-06-02T00:00:00Z", "2026-06-03T00:00:00Z"},
			{"0 0 */2 * 1", "UTC", "2026-06-01T00:00:00Z", "2026-06-15T00:00:00Z"},
			// Spring forward in New York (2026-03-08): 02:30 does not exist,
			// so the next matching run is the next day's.
			{"30 2 * * *", "America/New_York", "2026-03-08T06:00:00Z", "2026-03-09T06:30:00Z"},
			// Hourly across the gap, from 01:00 EST: 02:00 does not exist and
			// must not normalize back to 01:00 EST (not after the input).
			{"0 * * * *", "America/New_York", "2026-03-08T06:00:00Z", "2026-03-08T07:00:00Z"},
			// Fall back (2026-11-01), from 01:10 EST (the repeated hour): the
			// repeated wall minutes already fired in EDT, so nothing in the
			// past is returned and the next run is 02:00 EST.
			{"* * * * *", "America/New_York", "2026-11-01T06:10:00Z", "2026-11-01T07:00:00Z"},
			// Added inside the repeated hour: 01:30 already passed (EDT).
			{"30 1 * * *", "America/New_York", "2026-11-01T06:10:00Z", "2026-11-02T06:30:00Z"},
		}
		for _, c := range cases {
			spec, err := parseCron(c.expr)
			must(t, err)
			got, ok := nextAfter(spec, zone(t, c.zone), instant(c.after))
			if c.want == "" {
				if ok {
					t.Errorf("%s: matched %v, want no match", c.expr, got)
				}
				continue
			}
			if !ok || got.UTC().Format(time.RFC3339) != c.want {
				t.Errorf("%s after %s: next = %v (ok %v), want %s", c.expr, c.after, got.UTC(), ok, c.want)
			}
		}
	})
	t.Run("fall-back repeat fires once", func(t *testing.T) {
		spec, err := parseCron("30 1 * * *")
		must(t, err)
		ny := zone(t, "America/New_York")
		got, ok := nextAfter(spec, ny, instant("2026-11-01T04:00:00Z")) // 00:00 EDT
		if !ok {
			t.Fatal("no fall-back match")
		}
		local := got.In(ny)
		if local.Hour() != 1 || local.Minute() != 30 || local.Day() != 1 || local.Month() != time.November {
			t.Fatalf("fall-back next = %v, want Nov 1 01:30 local", got)
		}
		abs := got.UTC().Format(time.RFC3339)
		if abs != "2026-11-01T05:30:00Z" && abs != "2026-11-01T06:30:00Z" {
			t.Fatalf("fall-back instant %s, want the EDT or the EST occurrence", abs)
		}
		again, ok := nextAfter(spec, ny, got)
		if !ok || again.UTC().Format(time.RFC3339) != "2026-11-02T06:30:00Z" {
			t.Fatalf("next after the fall-back fire = %v, want Nov 2 01:30 EST exactly once", again)
		}
	})
}

func TestScheduleFire(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()

	t.Run("validation", func(t *testing.T) {
		e := newEngine(t, dsn, "a", fastLimits())
		must(t, e.CreateSession(ctx, "sv"))
		at := instant("2030-01-01T00:00:00Z")
		cases := []struct {
			what, session, name, prompt, expr, tz string
			at                                    *time.Time
		}{
			{"blank prompt", "sv", "a", "  ", "", "UTC", &at},
			{"prompt with NUL", "sv", "b", "a\x00b", "", "UTC", &at},
			{"oversized prompt", "sv", "c", strings.Repeat("a", MaxPromptBytes+1), "", "UTC", &at},
			{"bad name", "sv", "bad name", "p", "", "UTC", &at},
			{"unknown zone", "sv", "e", "p", "", "Mars/Olympus", &at},
			{"bad cron", "sv", "f", "p", "a b c d e", "UTC", nil},
			{"never-matching cron", "sv", "g", "p", "0 0 30 2 *", "UTC", nil},
			{"cron and time", "sv", "h", "p", "* * * * *", "UTC", &at},
			{"neither cron nor time", "sv", "i", "p", "", "UTC", nil},
		}
		for _, c := range cases {
			if _, err := e.AddSchedule(ctx, c.session, c.name, c.prompt, c.expr, c.tz, c.at); err == nil {
				t.Fatalf("AddSchedule %s accepted", c.what)
			}
		}
		if _, err := e.AddSchedule(ctx, "sv", "ok", "hello", "", "UTC", &at); err != nil {
			t.Fatal(err)
		}
		if _, err := e.AddSchedule(ctx, "sv", "ok", "hello", "", "UTC", &at); !errors.Is(err, ErrDuplicateSchedule) {
			t.Fatalf("duplicate name = %v, want ErrDuplicateSchedule", err)
		}
		must(t, e.CreateSession(ctx, "sv2"))
		if _, err := e.AddSchedule(ctx, "sv2", "ok", "hello", "", "UTC", &at); err != nil {
			t.Fatalf("same name in another session: %v", err)
		}
	})

	t.Run("one-shot fires exactly once and runs as a turn", func(t *testing.T) {
		e := newEngine(t, dsn, "a", fastLimits())
		e.Model = &fakeModel{open: func(int) io.ReadCloser { return &stream{chunk: 4, total: 4} }}
		must(t, e.CreateSession(ctx, "sf"))
		at := time.Now().UTC().Add(50 * time.Millisecond)
		id, err := e.AddSchedule(ctx, "sf", "p", "hello", "", "UTC", &at)
		must(t, err)
		n, err := e.FireDueSchedules(ctx)
		must(t, err)
		wantEq(t, "fired before due", n, 0)
		time.Sleep(80 * time.Millisecond)
		n, err = e.FireDueSchedules(ctx)
		must(t, err)
		wantEq(t, "fired", n, 1)
		wantEq(t, "request id", q[string](t, e, `SELECT request_id FROM arclet_core.submission WHERE session_id='sf'`),
			fmt.Sprintf("sched-%d-%d", id, at.Unix()))
		wantEq(t, "task kind", q[string](t, e, `SELECT kind FROM arclet_core.task WHERE session_id='sf'`), TurnKind)
		wantEq(t, "task prompt", q[string](t, e,
			`SELECT coalesce(input->>'prompt', input #>> '{}') FROM arclet_core.task WHERE session_id='sf'`), "hello")
		wantEq(t, "schedule disabled", q[bool](t, e, `SELECT enabled FROM arclet_core.schedule WHERE id=$1`, id), false)
		n, err = e.FireDueSchedules(ctx)
		must(t, err)
		wantEq(t, "fired again", n, 0)
		wantEq(t, "submissions", q[int](t, e, `SELECT count(*) FROM arclet_core.submission WHERE session_id='sf'`), 1)
		task := q[int64](t, e, `SELECT task_id FROM arclet_core.submission WHERE session_id='sf'`)
		l, err := e.Acquire(ctx, "sf")
		must(t, err)
		must(t, l.Drive(ctx))
		wantEq(t, "task state", taskState(t, e, task), "done")
		wantEq(t, "answer", q[string](t, e, `SELECT result->>'text' FROM arclet_core.task WHERE id=$1`, task), "xxxx")
		list, err := e.Schedules(ctx, "sf")
		must(t, err)
		if len(list) != 1 || list[0].ID != id || list[0].Enabled || list[0].Cron != "" {
			t.Fatalf("Schedules = %+v", list)
		}
		empty, err := e.Schedules(ctx, "other")
		must(t, err)
		if len(empty) != 0 {
			t.Fatalf("Schedules(other) = %+v", empty)
		}
	})

	t.Run("recurring coalesces missed ticks", func(t *testing.T) {
		e := newEngine(t, dsn, "a", fastLimits())
		must(t, e.CreateSession(ctx, "sr"))
		id, err := e.AddSchedule(ctx, "sr", "tick", "hello", "* * * * *", "UTC", nil)
		must(t, err)
		// Six years of missed ticks left behind by downtime.
		if _, err := e.Pool.Exec(ctx, `UPDATE arclet_core.schedule SET next_run_at='2020-01-01T00:00:00+00' WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
		n, err := e.FireDueSchedules(ctx)
		must(t, err)
		wantEq(t, "fired", n, 1)
		wantEq(t, "catch-up request id", q[string](t, e, `SELECT request_id FROM arclet_core.submission WHERE session_id='sr'`),
			fmt.Sprintf("sched-%d-%d", id, instant("2020-01-01T00:00:00Z").Unix()))
		next := q[time.Time](t, e, `SELECT next_run_at FROM arclet_core.schedule WHERE id=$1`, id)
		if !next.After(time.Now().Add(-time.Second)) {
			t.Fatalf("next run %v did not move past the missed ticks", next)
		}
		n, err = e.FireDueSchedules(ctx)
		must(t, err)
		wantEq(t, "fired before the next slot", n, 0)
		wantEq(t, "submissions", q[int](t, e, `SELECT count(*) FROM arclet_core.submission WHERE session_id='sr'`), 1)
	})
}

// TestScheduleRace: two engines (as two gateways) racing on the same due
// schedule admit the occurrence exactly once.
func TestScheduleRace(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	e1 := newEngine(t, dsn, "a", fastLimits())
	e2 := newEngine(t, dsn, "b", fastLimits())
	must(t, e1.CreateSession(ctx, "sr"))
	at := time.Now().UTC().Add(-time.Second)
	_, err := e1.AddSchedule(ctx, "sr", "p", "hello", "", "UTC", &at)
	must(t, err)
	var total, errs atomic.Int64
	done := make(chan error, 8)
	for i := 0; i < 8; i++ {
		e := e1
		if i%2 == 1 {
			e = e2
		}
		go func(e *Engine) {
			n, err := e.FireDueSchedules(ctx)
			total.Add(int64(n))
			if err != nil {
				errs.Add(1)
			}
			done <- err
		}(e)
	}
	for i := 0; i < 8; i++ {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	wantEq(t, "firing errors", errs.Load(), 0)
	wantEq(t, "total fired", total.Load(), 1)
	wantEq(t, "submissions", q[int](t, e1, `SELECT count(*) FROM arclet_core.submission WHERE session_id='sr'`), 1)
	wantEq(t, "tasks", q[int](t, e1, `SELECT count(*) FROM arclet_core.task WHERE session_id='sr'`), 1)
}

// TestScheduleClaimReplay: a gateway that lost the advance after the admission
// committed leaves the occurrence due again; replaying the claim must not
// admit it twice.
func TestScheduleClaimReplay(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	e := newEngine(t, dsn, "a", fastLimits())
	must(t, e.CreateSession(ctx, "srp"))
	at := time.Now().UTC().Add(-time.Second)
	id, err := e.AddSchedule(ctx, "srp", "p", "hello", "", "UTC", &at)
	must(t, err)
	n, err := e.FireDueSchedules(ctx)
	must(t, err)
	wantEq(t, "first fire", n, 1)
	_, err = e.Pool.Exec(ctx, `UPDATE arclet_core.schedule SET enabled=true, next_run_at=$2 WHERE id=$1`, id, at)
	must(t, err)
	n, err = e.FireDueSchedules(ctx)
	must(t, err)
	wantEq(t, "replayed fire (no new admission)", n, 0)
	wantEq(t, "submissions", q[int](t, e, `SELECT count(*) FROM arclet_core.submission WHERE session_id='srp'`), 1)
	wantEq(t, "tasks", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE session_id='srp'`), 1)
	wantEq(t, "schedule disabled", q[bool](t, e, `SELECT enabled FROM arclet_core.schedule WHERE id=$1`, id), false)
}

func TestSchedulePauseDelete(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	e := newEngine(t, dsn, "a", fastLimits())
	must(t, e.CreateSession(ctx, "sp"))
	id, err := e.AddSchedule(ctx, "sp", "tick", "hello", "* * * * *", "UTC", nil)
	must(t, err)
	due := func() {
		t.Helper()
		if _, err := e.Pool.Exec(ctx, `UPDATE arclet_core.schedule SET next_run_at='2020-01-01T00:00:00+00' WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
	}
	must(t, e.SetSchedule(ctx, id, false))
	due()
	n, err := e.FireDueSchedules(ctx)
	must(t, err)
	wantEq(t, "fired while paused", n, 0)
	wantEq(t, "submissions while paused", q[int](t, e, `SELECT count(*) FROM arclet_core.submission WHERE session_id='sp'`), 0)
	must(t, e.SetSchedule(ctx, id, true)) // resume: the missed ticks coalesce
	n, err = e.FireDueSchedules(ctx)
	must(t, err)
	wantEq(t, "catch-up fired", n, 1)
	wantEq(t, "catch-up submissions", q[int](t, e, `SELECT count(*) FROM arclet_core.submission WHERE session_id='sp'`), 1)
	wantEq(t, "catch-up request id", q[string](t, e, `SELECT request_id FROM arclet_core.submission WHERE session_id='sp'`),
		fmt.Sprintf("sched-%d-%d", id, instant("2020-01-01T00:00:00Z").Unix()))
	must(t, e.SetSchedule(ctx, id, false))
	due()
	n, err = e.FireDueSchedules(ctx)
	must(t, err)
	wantEq(t, "fired while paused again", n, 0)
	must(t, e.DeleteSchedule(ctx, id))
	n, err = e.FireDueSchedules(ctx)
	must(t, err)
	wantEq(t, "fired after delete", n, 0)
	if err := e.SetSchedule(ctx, id, true); !errors.Is(err, ErrNoSchedule) {
		t.Fatalf("pause of a deleted schedule = %v", err)
	}
	if err := e.DeleteSchedule(ctx, id); !errors.Is(err, ErrNoSchedule) {
		t.Fatalf("double delete = %v", err)
	}
	list, err := e.Schedules(ctx, "")
	must(t, err)
	if len(list) != 0 {
		t.Fatalf("Schedules after delete = %+v", list)
	}
}

// TestSchedulePoisonRow: a row whose occurrence ID was taken by a different
// payload cannot block others and stops being claimed.
func TestSchedulePoisonRow(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	e := newEngine(t, dsn, "a", fastLimits())
	must(t, e.CreateSession(ctx, "poison"))
	must(t, e.CreateSession(ctx, "good"))
	early, late := time.Now().UTC().Add(-2*time.Second).Truncate(time.Second), time.Now().UTC().Add(-time.Second)
	bad, err := e.AddSchedule(ctx, "poison", "p", "hello", "", "UTC", &early)
	must(t, err)
	_, err = e.Submit(ctx, "poison", fmt.Sprintf("sched-%d-%d", bad, early.Unix()), TurnKind, "planted")
	must(t, err)
	_, err = e.AddSchedule(ctx, "good", "p", "hello", "", "UTC", &late)
	must(t, err)
	n, err := e.FireDueSchedules(ctx)
	if err == nil || !errors.Is(err, ErrConflict) {
		t.Fatalf("poison row error = %v, want ErrConflict surfaced", err)
	}
	wantEq(t, "good row fired", n, 1)
	wantEq(t, "poison row enabled", q[bool](t, e, `SELECT enabled FROM arclet_core.schedule WHERE id=$1`, bad), false)
	n, err = e.FireDueSchedules(ctx)
	must(t, err)
	wantEq(t, "nothing left to fire", n, 0)
}

// TestScheduleSQLErrorIsolated: a database error on one row (here a lock
// timeout on its session) must not roll back the other rows of the batch.
func TestScheduleSQLErrorIsolated(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	e := newEngine(t, dsn, "a", fastLimits())
	must(t, e.CreateSession(ctx, "locked"))
	must(t, e.CreateSession(ctx, "free"))
	early, late := time.Now().UTC().Add(-2*time.Second), time.Now().UTC().Add(-time.Second)
	blocked, err := e.AddSchedule(ctx, "locked", "p", "hello", "", "UTC", &early)
	must(t, err)
	_, err = e.AddSchedule(ctx, "free", "p", "hello", "", "UTC", &late)
	must(t, err)
	release := sqlBlocker(t, e, `SELECT 1 FROM arclet_core.session WHERE id='locked' FOR UPDATE`)
	n, err := e.FireDueSchedules(ctx)
	release()
	if err == nil {
		t.Fatal("lock timeout not surfaced")
	}
	wantEq(t, "free row fired despite the failed row", n, 1)
	wantEq(t, "free submissions", q[int](t, e, `SELECT count(*) FROM arclet_core.submission WHERE session_id='free'`), 1)
	wantEq(t, "blocked row still due", q[bool](t, e, `SELECT enabled FROM arclet_core.schedule WHERE id=$1`, blocked), true)
	n, err = e.FireDueSchedules(ctx)
	must(t, err)
	wantEq(t, "blocked row fired after release", n, 1)
}

// TestScheduleBacklogCoalesces: while an earlier occurrence of the same
// schedule has not run, later occurrences advance without admitting.
func TestScheduleBacklogCoalesces(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	e := newEngine(t, dsn, "a", fastLimits())
	must(t, e.CreateSession(ctx, "busy"))
	id, err := e.AddSchedule(ctx, "busy", "tick", "hello", "* * * * *", "UTC", nil)
	must(t, err)
	for i, ts := range []string{"2020-01-01T00:00:00+00", "2020-01-01T00:01:00+00"} {
		_, err := e.Pool.Exec(ctx, `UPDATE arclet_core.schedule SET next_run_at=$2 WHERE id=$1`, id, ts)
		must(t, err)
		n, err := e.FireDueSchedules(ctx)
		must(t, err)
		wantEq(t, fmt.Sprintf("fire %d admitted", i), n, 1-i)
	}
	wantEq(t, "queued occurrences", q[int](t, e, `SELECT count(*) FROM arclet_core.submission WHERE session_id='busy'`), 1)
}

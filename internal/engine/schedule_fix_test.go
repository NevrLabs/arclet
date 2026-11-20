package engine

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Review fixes that need the new API: skill parity, done one-shots and
// validation errors classified for the HTTP layer.
func TestScheduleReviewFixes(t *testing.T) {
	dsn := newDB(t)
	ctx := context.Background()
	e := newEngine(t, dsn, "a", fastLimits())
	e.Skill = "Answer briefly."
	at := time.Now().UTC().Add(-time.Second)
	id, err := e.AddSchedule(ctx, "fresh", "p", "hello", "", "UTC", &at) // creates the session
	must(t, err)
	n, err := e.FireDueSchedules(ctx)
	must(t, err)
	wantEq(t, "fired", n, 1)
	wantEq(t, "scheduled turn carries the operator skill",
		q[string](t, e, `SELECT input->>'skill' FROM arclet_core.task WHERE session_id='fresh'`), "Answer briefly.")
	list, err := e.Schedules(ctx, "fresh")
	must(t, err)
	if len(list) != 1 || !list[0].Done || list[0].Enabled {
		t.Fatalf("fired one-shot listed as %+v, want done", list)
	}
	if err := e.SetSchedule(ctx, id, true); !errors.Is(err, ErrScheduleDone) {
		t.Fatalf("resume of a fired one-shot = %v, want ErrScheduleDone", err)
	}
	wantEq(t, "still disabled", q[bool](t, e, `SELECT enabled FROM arclet_core.schedule WHERE id=$1`, id), false)
	for _, c := range []struct{ name, expr, tz string }{
		{"bad name", "* * * * *", "UTC"}, {"z", "* * * * *", "Mars/Olympus"}, {"z", "0 0 30 2 *", "UTC"},
		{"z", "* * * * * " + string(make([]byte, maxCron)), "UTC"},
	} {
		if _, err := e.AddSchedule(ctx, "fresh2", c.name, "hello", c.expr, c.tz, nil); !errors.Is(err, ErrInvalidSchedule) {
			t.Fatalf("AddSchedule(%q, %q, %q) = %v, want ErrInvalidSchedule", c.name, c.expr, c.tz, err)
		}
	}
	wantEq(t, "rejected adds leave no session", q[int](t, e, `SELECT count(*) FROM arclet_core.session WHERE id='fresh2'`), 0)
}

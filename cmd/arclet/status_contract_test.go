package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
)

func TestStatusHandlerIdleAndUnavailable(t *testing.T) {
	dsn := doctorTestDB(t, true)
	pool, err := engine.Connect(t.Context(), dsn, engine.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e := &engine.Engine{Pool: pool, Runtime: "status-contract", Lim: engine.DefaultLimits}
	mustExec(t, pool, `INSERT INTO arclet_core.session (id) VALUES ('s')`)
	mustExec(t, pool, `INSERT INTO arclet_core.schedule (session_id, name, prompt, enabled, next_run_at)
		VALUES ('s', 'disabled', 'fixture', false, clock_timestamp())`)

	start := time.Now()
	read := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		writeStatus(rec, httptest.NewRequest(http.MethodGet, "/status", nil), e, start)
		return rec
	}
	rec := read()
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("idle status: got %d with content type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]string{
		"sessions": "1", "tasks": "{}", "oldest_ready_seconds": "-1",
		"running_attempts": "0", "enabled_schedules": "0",
	} {
		if got := string(fields[field]); got != want {
			t.Errorf("idle status %s: got %q, want %q", field, got, want)
		}
	}
	if _, present := fields["next_schedule"]; present {
		t.Error("idle status must omit next_schedule when all schedules are disabled")
	}

	// A disabled schedule can be earlier than every enabled schedule. The
	// selected enabled timestamp must be written in UTC at second precision.
	mustExec(t, pool, `UPDATE arclet_core.schedule SET next_run_at = '2026-11-20T00:00:00Z' WHERE name = 'disabled'`)
	mustExec(t, pool, `INSERT INTO arclet_core.schedule (session_id, name, prompt, next_run_at)
		VALUES ('s', 'later', 'fixture', '2026-11-21T10:00:00Z'),
		       ('s', 'earliest', 'fixture', '2026-11-21T15:00:00.123+07:00')`)
	rec = read()
	var enabled statusReport
	if rec.Code != http.StatusOK {
		t.Fatalf("enabled schedules: got status %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &enabled); err != nil {
		t.Fatal(err)
	}
	if enabled.EnabledSchedules != 2 || enabled.NextSchedule != "2026-11-21T08:00:00Z" {
		t.Fatalf("enabled schedules: got count %d and next %q", enabled.EnabledSchedules, enabled.NextSchedule)
	}

	// The issued schema rejects unknown task states. Allow one only in this
	// disposable database to verify that the report still filters it out.
	mustExec(t, pool, `ALTER TABLE arclet_core.task DROP CONSTRAINT task_state_check`)
	mustExec(t, pool, `INSERT INTO arclet_core.task (session_id, kind, state)
		VALUES ('s', 'fixture', 'done'), ('s', 'fixture', 'unreported')`)
	rec = read()
	var filtered statusReport
	if rec.Code != http.StatusOK {
		t.Fatalf("task state report: got status %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &filtered); err != nil {
		t.Fatal(err)
	}
	if len(filtered.Tasks) != 1 || filtered.Tasks["done"] != 1 {
		t.Fatalf("task states: got %v, want only done=1", filtered.Tasks)
	}

	pool.Close()
	rec = read()
	if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "cannot read status\n" {
		t.Fatalf("unavailable status: got %d and unexpected response body", rec.Code)
	}
}

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
)

func TestRecentAndExactHistoryHTTP(t *testing.T) {
	ctx := t.Context()
	pool, err := engine.Connect(ctx, doctorTestDB(t, true), engine.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	e := &engine.Engine{Pool: pool}
	read := func(session, request string, status int) []byte {
		t.Helper()
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/session/"+session, nil)
		r.SetPathValue("session", session)
		r.SetPathValue("request", request)
		readTurns(rec, r, e, request != "")
		if rec.Code != status {
			t.Fatalf("history for %q/%q: got HTTP %d, want %d", session, request, rec.Code, status)
		}
		return rec.Body.Bytes()
	}
	for _, sql := range []string{
		`INSERT INTO arclet_core.session (id) VALUES ('history')`,
		`INSERT INTO arclet_core.hermes_session (session_id, source_id, title, started_at, end_reason)
		 VALUES ('history', 'fixture', '', 1, '')`,
		`INSERT INTO arclet_core.hermes_message (session_id, source_id, role, body, sent_at, replay)
		 SELECT 'history', n, 'user', 'archived ' || n, 100-n, true FROM generate_series(1, 4) n`,
		`WITH tasks AS (
		   INSERT INTO arclet_core.task (session_id, kind, state, input, result)
		   SELECT 'history', CASE WHEN n=13 THEN 'memory' ELSE 'turn' END, 'done',
		          jsonb_build_object('prompt', 'native ' || n),
		          CASE WHEN n=14 THEN '{"cancelled":true}'::jsonb
		               WHEN n=13 THEN jsonb_build_object('error', repeat('e', 65537))
		               ELSE '{"text":"reply"}'::jsonb END
		   FROM generate_series(1, 14) n ORDER BY n RETURNING id, input
		 )
		 INSERT INTO arclet_core.submission (session_id, request_id, payload_hash, task_id)
		 SELECT 'history', replace(input->>'prompt', ' ', '-'), decode('00', 'hex'), id FROM tasks`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if got := string(read("unknown", "", http.StatusOK)); got != "[]\n" {
		t.Fatalf("empty recent history: got %q, want an empty array", got)
	}
	read("bad.session", "", http.StatusBadRequest)
	read("history", "hermes-3", http.StatusNotFound)
	var note turn
	if err := json.Unmarshal(read("history", "native-13", http.StatusOK), &note); err != nil {
		t.Fatal(err)
	}
	if note.Request != "native-13" || note.Error != strings.Repeat("e", 65537) {
		t.Fatalf("exact memory history altered the request or error field (error length %d)", len(note.Error))
	}
	read("history", "hermes:03", http.StatusBadRequest)
	var recent []turn
	if err := json.Unmarshal(read("history", "", http.StatusOK), &recent); err != nil {
		t.Fatal(err)
	}
	if len(recent) != 16 {
		t.Fatalf("recent history has %d turns, want 16", len(recent))
	}
	for i, tr := range recent {
		want := fmt.Sprintf("native-%d", i-1)
		if i < 2 {
			want = fmt.Sprintf("hermes:%d", i+3)
		}
		if tr.Request != want {
			t.Fatalf("recent history[%d] = %q, want %q", i, tr.Request, want)
		}
	}
	for _, test := range []struct{ request, body string }{
		{"hermes:1", "{\"request\":\"hermes:1\",\"prompt\":\"\",\"state\":\"done\",\"text\":\"Hermes user: archived 1\"}\n"},
		{"native-14", "{\"request\":\"native-14\",\"prompt\":\"native 14\",\"state\":\"cancelled\"}\n"},
	} {
		if got := string(read("history", test.request, http.StatusOK)); got != test.body {
			t.Fatalf("exact history for %q: got %q, want %q", test.request, got, test.body)
		}
	}
}

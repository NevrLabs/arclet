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

func TestLiveReadHTTP(t *testing.T) {
	ctx := t.Context()
	pool, err := engine.Connect(ctx, doctorTestDB(t, true), engine.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	e := &engine.Engine{Pool: pool, Lim: engine.DefaultLimits}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	read := func(request, query string, editors *editorAdmissions) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/session/s/"+request+"/live"+query, nil)
		req.SetPathValue("session", "s")
		req.SetPathValue("request", request)
		rec := httptest.NewRecorder()
		readLive(rec, req, e, editors)
		return rec
	}
	exec(`INSERT INTO arclet_core.session (id) VALUES ('s')`)
	var root int64
	if err := pool.QueryRow(ctx, `INSERT INTO arclet_core.task (session_id,kind,state,input,checkpoint)
		VALUES ('s','turn','running','{"prompt":"question"}','{"steps":2}') RETURNING id`).Scan(&root); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO arclet_core.submission (session_id,request_id,payload_hash,task_id) VALUES ('s','turn',decode('00','hex'),$1)`, root)
	exec(`INSERT INTO arclet_core.attempt (task_id,attempt_no,runtime_id,lease_generation,state)
		VALUES ($1,1,'fixture',1,'interrupted'),($1,2,'fixture',2,'running')`, root)
	exec(`INSERT INTO arclet_core.live (task_id,attempt_no,text) VALUES ($1,1,'stale'),($1,2,'é🙂tail')`, root)
	var child int64
	if err := pool.QueryRow(ctx, `INSERT INTO arclet_core.task (session_id,parent_id,kind,state,input)
		VALUES ('s',$1,'tool','ready','{"tool":"read_file"}') RETURNING id`, root).Scan(&child); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		query, text string
		retried     bool
	}{
		{"", "é🙂tail", false},
		{"?attempt=2&offset=2", "tail", false},
		{"?attempt=1&offset=2", "", true},
	} {
		rec := read("turn", tc.query, nil)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: live page status/content type/cache policy changed (HTTP %d)", tc.query, rec.Code)
		}
		var got liveTurn
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Request != "turn" || got.Prompt != "question" || got.State != "running" || got.Step != 2 || got.Attempt != 2 || got.Retried != tc.retried || got.Text != tc.text {
			t.Fatalf("%s: wrong live attempt, retry, or text", tc.query)
		}
		if len(got.Tools) != 1 || got.Tools[0].ID != fmt.Sprintf("arclet:%d:%d", root, child) || got.Tools[0].Status != "pending" || got.Tools[0].Locations == nil {
			t.Fatalf("%s: wrong tool card or missing empty locations array", tc.query)
		}
	}

	// Live output clips terminal text, but not the error. Offsets are ignored
	// for terminal results, including when the client's prior attempt retried.
	exec(`UPDATE arclet_core.task SET state='done',result=jsonb_build_object('cancelled',true,'text',repeat('a',65537),'error',repeat('e',65537)) WHERE id=$1`, root)
	rec := read("turn", "?attempt=1&offset=2", nil)
	var terminal liveTurn
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &terminal) != nil || terminal.State != "cancelled" || !terminal.Retried || terminal.Text != strings.Repeat("a", 65536) || terminal.Error != strings.Repeat("e", 65537) {
		t.Fatal("terminal live projection lost cancellation, retry, or clipping semantics")
	}

	for _, tc := range []struct {
		request, query, body string
		editors              *editorAdmissions
		status               int
	}{
		{"missing", "", "404 page not found\n", nil, http.StatusNotFound},
		{"turn", "?offset=1", "invalid live cursor or identifier\n", nil, http.StatusBadRequest},
		{"turn", "?attempt=2&attempt=2", "invalid live cursor or identifier\n", nil, http.StatusBadRequest},
		{"turn", "", "404 page not found\n", &editorAdmissions{}, http.StatusNotFound},
		{"turn", "?other=1", "invalid live request\n", &editorAdmissions{}, http.StatusBadRequest},
	} {
		rec := read(tc.request, tc.query, tc.editors)
		if rec.Code != tc.status || rec.Body.String() != tc.body || (rec.Header().Get("Cache-Control") == "no-store") != (tc.editors != nil) {
			t.Fatalf("%s%s: refusal or cache policy changed (HTTP %d)", tc.request, tc.query, rec.Code)
		}
	}
	pool.Close()
	rec = read("turn", "", nil)
	if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "cannot read or settle turn\n" {
		t.Fatal("storage refusal changed")
	}
}

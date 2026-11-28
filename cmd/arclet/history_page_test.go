package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
)

func TestHistoryPageHTTP(t *testing.T) {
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
	read := func(session, query string, status int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/session/"+session+"/history/page"+query, nil)
		req.SetPathValue("session", session)
		readHistoryPage(rec, req, e)
		if rec.Code != status {
			t.Fatalf("%s%s: got HTTP %d, want %d", session, query, rec.Code, status)
		}
		if status == http.StatusOK && rec.Header().Get("Content-Type") != "application/json" {
			t.Fatal("history page missing JSON content type")
		}
		return rec.Body.String()
	}
	exec(`INSERT INTO arclet_core.session (id) VALUES ('paged'), ('empty')`)
	exec(`INSERT INTO arclet_core.hermes_session (session_id, source_id, title, started_at, end_reason)
		VALUES ('paged', 'fixture', '', 1, '')`)
	exec(`INSERT INTO arclet_core.hermes_message (session_id, source_id, role, body, sent_at, replay)
		SELECT 'paged', n, CASE n WHEN 1 THEN 'user' WHEN 2 THEN 'assistant' ELSE 'tool' END,
		       'archive ' || n, 100-n, n<=2 FROM generate_series(1, 9) n`)
	exec(`WITH tasks AS (
		INSERT INTO arclet_core.task (session_id, kind, state, input, result)
		SELECT 'paged', CASE n WHEN 2 THEN 'memory' ELSE 'turn' END, 'done', jsonb_build_object('prompt', 'native-' || n),
		       CASE n WHEN 2 THEN jsonb_build_object('error', repeat('e',65537))
		              WHEN 3 THEN '{"cancelled":true}'::jsonb ELSE '{"text":"reply"}'::jsonb END
		FROM generate_series(1, 8) n ORDER BY n RETURNING id, input
	) INSERT INTO arclet_core.submission (session_id, request_id, payload_hash, task_id)
	SELECT 'paged', input->>'prompt', decode('00','hex'), id FROM tasks`)
	exec(`UPDATE arclet_core.task SET input=jsonb_build_object('prompt','caption','parts_version',1,
		'input_route',repeat('a',64),'parts','[{"type":"text","text":"caption"},{"type":"text_file","mimeType":"text/plain","text":"file"}]'::jsonb)
		WHERE input->>'prompt'='native-4'`)
	var seventh, first int64
	if err := pool.QueryRow(ctx, `SELECT max(task_id) FILTER (WHERE request_id='native-7'),
		max(task_id) FILTER (WHERE request_id='native-1') FROM arclet_core.submission WHERE session_id='paged'`).Scan(&seventh, &first); err != nil {
		t.Fatal(err)
	}

	if got := read("empty", "", http.StatusOK); got != "{\"turns\":[]}\n" {
		t.Fatal("empty page changed")
	}
	if got := read("missing", "", http.StatusNotFound); got != "404 page not found\n" {
		t.Fatal("missing session response changed")
	}
	for _, query := range []string{"?after=archive:01", "?after=archive:1&after=", "?view=", "?view=compacted&view=compacted", "?view=compacted&after=archive:1"} {
		if got := read("paged", query, http.StatusBadRequest); got != "invalid session or history cursor\n" {
			t.Fatal("invalid page response changed")
		}
	}

	page := func(query, cursor string, revision int64, summary string, want ...string) historyPage {
		t.Helper()
		var p historyPage
		if err := json.Unmarshal([]byte(read("paged", query, http.StatusOK)), &p); err != nil {
			t.Fatal(err)
		}
		if p.NextCursor != cursor || p.Summary != summary ||
			(revision < 0 && p.Revision != nil) || (revision >= 0 && (p.Revision == nil || *p.Revision != revision)) {
			t.Fatalf("page metadata changed for %s", query)
		}
		ids := make([]string, 0, len(p.Turns))
		for _, tr := range p.Turns {
			ids = append(ids, tr.Request)
		}
		if p.Turns == nil || !slices.Equal(ids, want) {
			t.Fatalf("%s: got order %v, want %v", query, ids, want)
		}
		return p
	}
	page("", "archive:8", -1, "", "hermes:1", "hermes:2", "hermes:3", "hermes:4", "hermes:5", "hermes:6", "hermes:7", "hermes:8")
	p := page("?after=archive:8", fmt.Sprintf("native:%d", seventh), -1, "", "hermes:9", "native-1", "native-2", "native-3", "native-4", "native-5", "native-6", "native-7")
	if p.Turns[0].Text != "Hermes tool: archive 9" || p.Turns[2].Error != strings.Repeat("e", 65536) || p.Turns[3].State != "cancelled" {
		t.Fatal("archive, clipped memory error or cancellation projection changed")
	}
	if tr := p.Turns[4]; tr.Prompt != "" || string(tr.PartsVersion) != "1" || string(tr.Parts) != `[{"type":"text","text":"caption"},{"type":"text_file","mimeType":"text/plain","text":"file"}]` || p.Turns[5].Parts != nil {
		t.Fatal("structured parts projection leaked or changed")
	}
	page("?after="+p.NextCursor, "", -1, "", "native-8")

	// A synthetic published receipt covers the first archive pair only.
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(`[{"Kind":"archive","First":1,"Last":2,"User":"archive 1","Reply":"archive 2"}]`)))
	exec(`WITH child AS (
		INSERT INTO arclet_core.task (session_id,parent_id,kind,state,result)
		VALUES ('paged',$1,'context_compact','done','{"text":"fixture summary"}') RETURNING id
	), att AS (
		INSERT INTO arclet_core.attempt (task_id,attempt_no,runtime_id,lease_generation,state)
		SELECT id,1,'fixture',1,'done' FROM child RETURNING task_id
	) INSERT INTO arclet_core.context_event (session_id,root_task_id,task_id,attempt_no,disposition,reason,revision,predecessor_revision,coverage,policy)
	SELECT 'paged',$1,task_id,1,'compacted','fixture',1,0,
	       jsonb_build_array(jsonb_build_object('kind','archive','first_id',1,'last_id',2,'pair_count',1,'digest',$2::text)),'{}'
	FROM att`, first, digest)
	cursor := fmt.Sprintf("context:1:native:%d", first)
	page("?view=compacted", cursor, 1, "Context summary:\nfixture summary", "hermes:3", "hermes:4", "hermes:5", "hermes:6", "hermes:7", "hermes:8", "hermes:9", "native-1")
	page("?view=compacted&after=context:0:archive:1", "context:0:archive:9", 0, "", "hermes:2", "hermes:3", "hermes:4", "hermes:5", "hermes:6", "hermes:7", "hermes:8", "hermes:9")

	// A newer receipt with unprovable coverage must not affect a pinned page.
	exec(`WITH child AS (
		INSERT INTO arclet_core.task (session_id,parent_id,kind,state,result)
		VALUES ('paged',$1,'context_compact','done','{"text":"new summary"}') RETURNING id
	), att AS (
		INSERT INTO arclet_core.attempt (task_id,attempt_no,runtime_id,lease_generation,state)
		SELECT id,1,'fixture',1,'done' FROM child RETURNING task_id
	) INSERT INTO arclet_core.context_event (session_id,root_task_id,task_id,attempt_no,disposition,reason,revision,predecessor_revision,coverage,policy)
	SELECT 'paged',$1,task_id,1,'compacted','fixture',2,1,'[{}]','{}' FROM att`, seventh)
	if got := read("paged", "?view=compacted", http.StatusServiceUnavailable); got != "cannot verify compacted history\n" {
		t.Fatal("latest compacted read accepted an invalid newer revision")
	}
	page("?view=compacted&after="+cursor, "", 1, "", "native-2", "native-3", "native-4", "native-5", "native-6", "native-7", "native-8")
	exec(`UPDATE arclet_core.hermes_message SET body='changed' WHERE session_id='paged' AND source_id=1`)
	if got := read("paged", "?view=compacted&after="+cursor, http.StatusServiceUnavailable); got != "cannot verify compacted history\n" {
		t.Fatal("compacted coverage refusal changed")
	}
	exec(`UPDATE arclet_core.task SET input='{"parts_version":2}' WHERE input->>'prompt'='native-8'`)
	page("?after=archive:8", p.NextCursor, -1, "", "hermes:9", "native-1", "native-2", "native-3", "native-4", "native-5", "native-6", "native-7")
	if got := read("paged", "?after="+p.NextCursor, http.StatusServiceUnavailable); got != "cannot read session\n" {
		t.Fatal("invalid stored parts refusal changed")
	}
	// Historic non-replay roles are stored as text and included in the display
	// label. Use a disposable archive row to exercise the whole-response cap.
	exec(`UPDATE arclet_core.hermes_message SET role=repeat('x',$1) WHERE session_id='paged' AND source_id=9`, gatewayBodyLimit)
	if got := read("paged", "?after=archive:8", http.StatusServiceUnavailable); got != "cannot encode session history page\n" {
		t.Fatal("oversized page was not rejected atomically")
	}
	e.Lim.TxTimeout = 0
	if got := read("paged", "?view=compacted", http.StatusServiceUnavailable); got != "cannot read compacted history\n" {
		t.Fatal("expired snapshot-open response changed")
	}
	pool.Close()
	if got := read("paged", "", http.StatusServiceUnavailable); got != "cannot read session\n" {
		t.Fatal("storage refusal changed")
	}
}

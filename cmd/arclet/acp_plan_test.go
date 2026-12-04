package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// planEntryFrame is the ACP plan entry the client renders.
type planEntryFrame struct {
	Content  string `json:"content"`
	Status   string `json:"status"`
	Priority string `json:"priority"`
}

// planUpdates decodes every session/update plan notification in frame order.
// ACP replaces the whole list, so each notification is a complete plan.
func planUpdates(t *testing.T, frames [][]byte) [][]planEntryFrame {
	t.Helper()
	var out [][]planEntryFrame
	for _, frame := range frames {
		var n struct {
			Method string `json:"method"`
			Params struct {
				Update struct {
					Kind    string           `json:"sessionUpdate"`
					Entries []planEntryFrame `json:"entries"`
				} `json:"update"`
			} `json:"params"`
		}
		stepMust(t, json.Unmarshal(frame, &n))
		if n.Method == "session/update" && n.Params.Update.Kind == "plan" {
			out = append(out, n.Params.Update.Entries)
		}
	}
	return out
}

// planPrompt sends one prompt and returns every frame of its response.
func planPrompt(f *workspaceACPFixture, p *acpPeer, id int, session, text string) [][]byte {
	f.Helper()
	p.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": "session/prompt", "params": map[string]any{
		"sessionId": session, "prompt": []map[string]string{{"type": "text", "text": text}}}})
	return p.until(id)
}

// successfulPlanCalls counts accepted update_plan calls in the durable ledger.
func successfulPlanCalls(f *workspaceACPFixture, session string) int {
	f.Helper()
	var n int
	stepMust(f.T, f.db.QueryRow(f.ctx, `SELECT count(*) FROM arclet_core.task
		WHERE session_id=$1 AND parent_id IS NOT NULL AND kind='tool'
		AND input->>'tool'='update_plan' AND result->>'ok'='true'`, session).Scan(&n))
	return n
}

func TestACPPlanProjectsAndReplaces(t *testing.T) {
	f := newWorkspaceACP(t)
	client, _ := f.start()
	p := connectACPPeer(t, f.ctx, client)
	session := f.open(p, 2, f.defaultRoot).Result.SessionID

	first := []planEntryFrame{
		{Content: "Read the brief", Status: "completed", Priority: "medium"},
		{Content: "Implement the projection", Status: "in_progress", Priority: "high"},
	}
	frames := planPrompt(f, p, 3, session, "plan")
	if len(frames) != 0 && !json.Valid(frames[0]) {
		t.Fatalf("prompt reply is not JSON: %s", frames[0])
	}
	if got := planUpdates(t, frames[1:]); len(got) != 1 || !reflect.DeepEqual(got[0], first) {
		t.Fatalf("first turn plan = %v; want one update %v", got, first)
	}
	if n := successfulPlanCalls(f, session); n != 1 {
		t.Fatalf("first turn stored %d accepted plan calls; want 1", n)
	}

	second := []planEntryFrame{{Content: "Ship it", Status: "pending", Priority: "low"}}
	frames = planPrompt(f, p, 4, session, "plan replace")
	if got := planUpdates(t, frames[1:]); len(got) != 1 || !reflect.DeepEqual(got[0], second) {
		t.Fatalf("replacement plan = %v; want one whole-list update %v", got, second)
	}
	if n := successfulPlanCalls(f, session); n != 2 {
		t.Fatalf("replacement stored %d accepted plan calls; want 2", n)
	}

	// A fresh connection replays the latest plan once, after the transcript.
	q := connectACPPeer(t, f.ctx, client)
	q.write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/load",
		"params": map[string]string{"sessionId": session, "cwd": f.defaultRoot}})
	loaded := q.until(3)
	if len(loaded) == 0 || !json.Valid(loaded[0]) {
		t.Fatalf("load reply is not JSON: %s", loaded[0])
	}
	if got := planUpdates(t, loaded[1:]); len(got) != 1 || !reflect.DeepEqual(got[0], second) {
		t.Fatalf("load plan = %v; want the latest plan once %v", got, second)
	}
	updates := sessionUpdates(t, loaded[1:])
	text, planAt := -1, -1
	for i, u := range updates {
		switch u.Params.Update.Kind {
		case "agent_message_chunk":
			text = i
		case "plan":
			planAt = i
		}
	}
	if text < 0 {
		t.Fatal("load replayed no transcript text")
	}
	if planAt <= text {
		t.Fatalf("plan notification at %d precedes the replayed history at %d", planAt, text)
	}
}

func TestACPPlanRefusesInvalidEntries(t *testing.T) {
	f := newWorkspaceACP(t)
	client, _ := f.start()
	p := connectACPPeer(t, f.ctx, client)
	session := f.open(p, 2, f.defaultRoot).Result.SessionID

	frames := planPrompt(f, p, 3, session, "plan bad")
	if got := planUpdates(t, frames[1:]); len(got) != 0 {
		t.Fatalf("a refused plan was projected: %v", got)
	}
	if n := successfulPlanCalls(f, session); n != 0 {
		t.Fatalf("a refused plan was stored: %d accepted calls", n)
	}
	refused := false
	for _, reply := range f.toolReplies() {
		refused = refused || strings.Contains(reply, `invalid arguments`)
	}
	if !refused {
		t.Fatalf("the model never saw the refusal: %q", f.toolReplies())
	}

	// The session still accepts a valid plan afterwards.
	recovered := []planEntryFrame{
		{Content: "Read the brief", Status: "completed", Priority: "medium"},
		{Content: "Implement the projection", Status: "in_progress", Priority: "high"},
	}
	frames = planPrompt(f, p, 4, session, "plan")
	if got := planUpdates(t, frames[1:]); len(got) != 1 || !reflect.DeepEqual(got[0], recovered) {
		t.Fatalf("plan after refusal = %v; want %v", got, recovered)
	}
	if n := successfulPlanCalls(f, session); n != 1 {
		t.Fatalf("plan after refusal stored %d accepted calls; want 1", n)
	}
}

// largePlanArgs builds a plan just under the shared 16 KiB argument ceiling.
func largePlanArgs(entries int) string {
	item := `{"content":"` + strings.Repeat("a", 500) + `","status":"pending"}`
	items := make([]string, entries)
	for i := range items {
		items[i] = item
	}
	args := `{"entries":[` + strings.Join(items, ",") + `]}`
	if len(args) < 15<<10 || len(args) >= 16<<10 {
		panic("large plan fixture is not near the wire ceiling")
	}
	return args
}

// A plan is state: identical content is never re-emitted on this connection,
// a change is, and only every distinct plan reaches the client.
func TestACPPlanEmitsEachDistinctPlanOnce(t *testing.T) {
	f := newWorkspaceACP(t)
	client, _ := f.start()
	p := connectACPPeer(t, f.ctx, client)
	session := f.open(p, 2, f.defaultRoot).Result.SessionID

	first := []planEntryFrame{
		{Content: "Read the brief", Status: "completed", Priority: "medium"},
		{Content: "Implement the projection", Status: "in_progress", Priority: "high"},
	}
	if got := planUpdates(t, planPrompt(f, p, 3, session, "plan")[1:]); len(got) != 1 || !reflect.DeepEqual(got[0], first) {
		t.Fatalf("first turn plan = %v", got)
	}
	same := planPrompt(f, p, 4, session, "plan")
	if got := planUpdates(t, same[1:]); len(got) != 0 {
		t.Fatalf("identical plan was re-emitted: %v", got)
	}
	if !strings.Contains(string(same[0]), `"stopReason":"end_turn"`) {
		t.Fatalf("deduplicated turn did not finish: %s", same[0])
	}
	third := []planEntryFrame{{Content: "Ship it", Status: "pending", Priority: "low"}}
	if got := planUpdates(t, planPrompt(f, p, 5, session, "plan replace")[1:]); len(got) != 1 || !reflect.DeepEqual(got[0], third) {
		t.Fatalf("changed plan = %v", got)
	}

	// A fresh connection replays history, title, then the latest plan once.
	q := connectACPPeer(t, f.ctx, client)
	q.write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/load",
		"params": map[string]string{"sessionId": session, "cwd": f.defaultRoot}})
	loaded := q.until(3)
	if !strings.Contains(string(loaded[0]), `"arclet.dev/loadedSession"`) {
		t.Fatalf("load failed: %s", loaded[0])
	}
	if got := planUpdates(t, loaded[1:]); len(got) != 1 || !reflect.DeepEqual(got[0], third) {
		t.Fatalf("load plan = %v", got)
	}
	text, planAt := -1, -1
	for i, u := range sessionUpdates(t, loaded[1:]) {
		switch u.Params.Update.Kind {
		case "agent_message_chunk":
			text = i
		case "plan":
			planAt = i
		}
	}
	if text < 0 || planAt <= text {
		t.Fatalf("load order: text at %d, plan at %d", text, planAt)
	}
	// The loaded session does not replay the plan it already displayed.
	if got := planUpdates(t, planPrompt(f, q, 4, session, "plan replace")[1:]); len(got) != 0 {
		t.Fatalf("identical plan replayed after load: %v", got)
	}
}

// A failed auxiliary plan read never fails load or the committed reply.
func TestACPPlanLoadSurvivesPlanFailure(t *testing.T) {
	f := newWorkspaceACP(t)
	client, _ := f.start()
	p := connectACPPeer(t, f.ctx, client)
	session := f.open(p, 2, f.defaultRoot).Result.SessionID
	planPrompt(f, p, 3, session, "plan")

	broken := &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/state/plan") {
			return nil, errors.New("plan route unavailable")
		}
		return client.Transport.RoundTrip(r)
	})}
	q := connectACPPeer(t, f.ctx, broken)
	q.write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/load",
		"params": map[string]string{"sessionId": session, "cwd": f.defaultRoot}})
	loaded := q.until(3)
	if !strings.Contains(string(loaded[0]), `"arclet.dev/loadedSession"`) {
		t.Fatalf("load failed on an advisory plan read: %s", loaded[0])
	}
	if got := planUpdates(t, loaded[1:]); len(got) != 0 {
		t.Fatalf("a failed plan read emitted a plan: %v", got)
	}
	if updates := sessionUpdates(t, loaded[1:]); len(updates) == 0 {
		t.Fatal("load replayed no history")
	}
}

// A plan near the 16 KiB argument ceiling still reaches the model's tool call.
func TestACPPlanWireCeiling(t *testing.T) {
	f := newWorkspaceACP(t)
	client, _ := f.start()
	p := connectACPPeer(t, f.ctx, client)
	session := f.open(p, 2, f.defaultRoot).Result.SessionID
	got := planUpdates(t, planPrompt(f, p, 3, session, "plan large")[1:])
	if len(got) != 1 || len(got[0]) != 29 || len(got[0][0].Content) != 500 {
		t.Fatalf("near-ceiling plan = %d updates, %d entries", len(got), len(got[0]))
	}
}

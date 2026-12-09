package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
)

// startPeer opens an ACP pipe and completes initialize. Session creation and
// loading stay with the caller so it can read the frames they emit.
func startPeer(t *testing.T, ctx context.Context, client *http.Client) *acpPeer {
	t.Helper()
	in, peerIn := io.Pipe()
	peerOut, out := io.Pipe()
	closeAll := func() { peerIn.Close(); peerOut.Close(); in.Close(); out.Close() }
	t.Cleanup(closeAll)
	stop := context.AfterFunc(ctx, closeAll)
	t.Cleanup(func() { stop() })
	go runACP(ctx, client, in, out, io.Discard)
	p := &acpPeer{t: t, send: json.NewEncoder(peerIn), recv: bufio.NewReader(peerOut)}
	p.write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]int{"protocolVersion": 1}})
	p.until(1)
	return p
}

type sessionUpdateFrame struct {
	Method string
	Params struct {
		SessionID string
		Update    struct {
			Kind    string `json:"sessionUpdate"`
			Title   *string
			Used    *int64
			Size    *int64
			Cost    json.RawMessage            `json:"cost"`
			Meta    map[string]json.RawMessage `json:"_meta"`
			Content struct{ Text string }
		}
	}
}

// sessionUpdates decodes the session/update notifications of one response.
func sessionUpdates(t *testing.T, frames [][]byte) []sessionUpdateFrame {
	t.Helper()
	var out []sessionUpdateFrame
	for _, frame := range frames {
		var f sessionUpdateFrame
		stepMust(t, json.Unmarshal(frame, &f))
		if f.Method == "session/update" {
			out = append(out, f)
		}
	}
	return out
}

func titlesOf(t *testing.T, frames [][]byte) []string {
	t.Helper()
	var titles []string
	for _, u := range sessionUpdates(t, frames) {
		if u.Params.Update.Kind == "session_info_update" && u.Params.Update.Title != nil {
			titles = append(titles, *u.Params.Update.Title)
		}
	}
	return titles
}

func usageOf(t *testing.T, frames [][]byte) (used, size []int64) {
	t.Helper()
	for _, u := range sessionUpdates(t, frames) {
		if u.Params.Update.Kind == "usage_update" && u.Params.Update.Used != nil && u.Params.Update.Size != nil {
			used, size = append(used, *u.Params.Update.Used), append(size, *u.Params.Update.Size)
		}
	}
	return used, size
}

// textFrames drops the session metadata and context-meter notices, keeping the
// response frame first and the transcript text updates after it.
func textFrames(frames [][]byte) [][]byte {
	kept := make([][]byte, 0, len(frames))
	for i, frame := range frames {
		if i != 0 {
			var n struct {
				Method string
				Params struct {
					Update struct {
						Kind string `json:"sessionUpdate"`
					}
				}
			}
			if json.Unmarshal(frame, &n) == nil && n.Method == "session/update" &&
				(n.Params.Update.Kind == "session_info_update" || n.Params.Update.Kind == "available_commands_update" ||
					n.Params.Update.Kind == "usage_update") {
				continue
			}
		}
		kept = append(kept, frame)
	}
	return kept
}

func taskRows(t *testing.T, ctx context.Context, e *engine.Engine, session string) int {
	t.Helper()
	var n int
	stepMust(t, e.Pool.QueryRow(ctx, `SELECT count(*) FROM arclet_core.task WHERE session_id=$1`, session).Scan(&n))
	return n
}

// The first committed reply of a session titles it, every completed turn
// meters context, and /status answers on the session without a model turn.
func TestACPSessionPolish(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	e, client := editorHTTPFixture(t, modelOpener(func(context.Context, json.RawMessage) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("committed reply")), nil
	}))
	p := startPeer(t, ctx, client)

	// session/new advertises the one local command.
	p.write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]string{"cwd": "/"}})
	opened := p.until(2)
	var newRes struct {
		Result struct{ SessionID string }
	}
	stepMust(t, json.Unmarshal(opened[0], &newRes))
	session := newRes.Result.SessionID
	commands := false
	for _, frame := range opened[1:] {
		if bytes.Contains(frame, []byte(`"available_commands_update"`)) && bytes.Contains(frame, []byte(`"name":"status"`)) &&
			bytes.Contains(frame, []byte(`"description":"Show Arclet session status"`)) {
			commands = true
		}
	}
	if !commands {
		t.Errorf("session/new did not advertise the status command: %q", opened)
	}

	// The title is the first prompt, collapsed to one trimmed line.
	const first = "  Plan   the\nmigration\tfor arclet  "
	p.write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/prompt", "params": map[string]any{
		"sessionId": session, "prompt": []map[string]string{{"type": "text", "text": first}}}})
	frames := p.until(3)
	if !bytes.Contains(frames[0], []byte(`"stopReason":"end_turn"`)) {
		t.Fatalf("first turn did not end: %s", frames[0])
	}
	if got, want := titlesOf(t, frames[1:]), []string{"Plan the migration for arclet"}; !reflect.DeepEqual(got, want) {
		t.Errorf("first turn titles = %q; want %q", got, want)
	}
	if used, size := usageOf(t, frames[1:]); len(used) != 1 || used[0] <= 0 || used[0] > size[0] {
		t.Errorf("first turn usage = %v/%v; want one update with 0 < used <= size", used, size)
	}

	// A later turn meters context but never retitles.
	p.write(map[string]any{"jsonrpc": "2.0", "id": 4, "method": "session/prompt", "params": map[string]any{
		"sessionId": session, "prompt": []map[string]string{{"type": "text", "text": "second prompt"}}}})
	frames = p.until(4)
	if got := titlesOf(t, frames[1:]); len(got) != 0 {
		t.Errorf("second turn retitled the session: %q", got)
	}
	if used, size := usageOf(t, frames[1:]); len(used) != 1 || used[0] <= 0 || used[0] > size[0] {
		t.Errorf("second turn usage = %v/%v; want one update with 0 < used <= size", used, size)
	}

	// /status is answered locally, without admitting a turn.
	before := taskRows(t, ctx, e, session)
	p.write(map[string]any{"jsonrpc": "2.0", "id": 5, "method": "session/prompt", "params": map[string]any{
		"sessionId": session, "prompt": []map[string]string{{"type": "text", "text": "/status"}}}})
	frames = p.until(5)
	if !bytes.Contains(frames[0], []byte(`"stopReason":"end_turn"`)) || bytes.Contains(frames[0], []byte(`"error"`)) {
		t.Fatalf("/status did not end the turn locally: %s", frames[0])
	}
	var status strings.Builder
	for _, u := range sessionUpdates(t, frames[1:]) {
		if u.Params.Update.Kind == "agent_message_chunk" {
			status.WriteString(u.Params.Update.Content.Text)
		}
	}
	for _, want := range []string{session, "model:", "workspace: disabled", "context:", "tools:"} {
		if !strings.Contains(status.String(), want) {
			t.Errorf("/status text %q is missing %q", status.String(), want)
		}
	}
	if after := taskRows(t, ctx, e, session); after != before {
		t.Errorf("/status wrote %d transcript rows", after-before)
	}

	// session/list reports the derived title.
	p.write(map[string]any{"jsonrpc": "2.0", "id": 6, "method": "session/list", "params": map[string]string{"cwd": "/"}})
	var listed struct {
		Result struct {
			Sessions []struct {
				SessionID string `json:"sessionId"`
				Title     *string
			}
		}
	}
	stepMust(t, json.Unmarshal(p.until(6)[0], &listed))
	title := "absent"
	for _, s := range listed.Result.Sessions {
		if s.SessionID == session && s.Title != nil {
			title = *s.Title
		}
	}
	if title != "Plan the migration for arclet" {
		t.Errorf("session/list title = %q", title)
	}

	// The title is longer than 60 runes: it is cut to the limit with an ellipsis.
	p.write(map[string]any{"jsonrpc": "2.0", "id": 7, "method": "session/new", "params": map[string]string{"cwd": "/"}})
	opened = p.until(7)
	stepMust(t, json.Unmarshal(opened[0], &newRes))
	long := strings.Repeat("é", 100)
	p.write(map[string]any{"jsonrpc": "2.0", "id": 8, "method": "session/prompt", "params": map[string]any{
		"sessionId": newRes.Result.SessionID, "prompt": []map[string]string{{"type": "text", "text": long}}}})
	frames = p.until(8)
	if got, want := titlesOf(t, frames[1:]), []string{string([]rune(long)[:59]) + "…"}; !reflect.DeepEqual(got, want) {
		t.Errorf("long titles = %q; want %q", got, want)
	}

	// A fresh connection replays the title and the command on load.
	q := startPeer(t, ctx, client)
	q.write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/load", "params": map[string]string{"sessionId": session, "cwd": "/"}})
	loaded := q.until(3)
	if !bytes.Contains(loaded[0], []byte(`"arclet.dev/loadedSession":`)) {
		t.Fatalf("session/load failed: %s", loaded[0])
	}
	if got, want := titlesOf(t, loaded[1:]), []string{"Plan the migration for arclet"}; !reflect.DeepEqual(got, want) {
		t.Errorf("load titles = %q; want %q", got, want)
	}
	commands = false
	for _, u := range sessionUpdates(t, loaded[1:]) {
		if u.Params.Update.Kind == "available_commands_update" {
			commands = true
		}
	}
	if !commands {
		t.Error("session/load did not advertise the status command")
	}
}

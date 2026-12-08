package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
)

type meterModel struct {
	normal, summary string

	holdSummary bool
	failSummary bool
	holdDirect  bool

	summaryStarted chan struct{}
	releaseSummary chan struct{}
	releaseDirect  chan struct{}
	summaryOnce    sync.Once
	directOnce     sync.Once
}

func newMeterModel() *meterModel {
	return &meterModel{
		normal:         "meter committed reply",
		summary:        "meter fixture summary",
		summaryStarted: make(chan struct{}),
		releaseSummary: make(chan struct{}),
		releaseDirect:  make(chan struct{}),
	}
}

func (m *meterModel) Open(ctx context.Context, input json.RawMessage) (io.ReadCloser, error) {
	var req struct {
		Messages []struct {
			Role    string
			Content string
		}
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return nil, err
	}
	summary := len(req.Messages) != 0 && strings.Contains(req.Messages[0].Content, "Summarize facts, decisions and unresolved work")
	if summary {
		m.summaryOnce.Do(func() { close(m.summaryStarted) })
		if m.holdSummary {
			select {
			case <-m.releaseSummary:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if m.failSummary {
			return nil, errors.New("fixture summary failure")
		}
		return io.NopCloser(strings.NewReader(m.summary)), nil
	}
	if m.holdDirect {
		wait := false
		m.directOnce.Do(func() {
			wait = true
		})
		if wait {
			select {
			case <-m.releaseDirect:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return io.NopCloser(strings.NewReader(m.normal)), nil
}

type meterLiveTransport struct {
	base      http.RoundTripper
	gate      bool
	started   chan struct{}
	release   chan struct{}
	startOnce sync.Once
	polls     atomic.Int32
}

func tapMeterLive(client *http.Client, gate bool) *meterLiveTransport {
	tap := &meterLiveTransport{base: client.Transport, gate: gate, started: make(chan struct{}), release: make(chan struct{})}
	client.Transport = tap
	return tap
}

func (t *meterLiveTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/live") {
		t.polls.Add(1)
		if t.gate {
			t.startOnce.Do(func() { close(t.started) })
			select {
			case <-t.release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
	}
	return t.base.RoundTrip(r)
}

type acpWireEvent struct {
	frame    []byte
	response bool
	err      error
}

// observe reads one prompt stream in wire order until its correlated response.
func (p *acpPeer) observe(id int) <-chan acpWireEvent {
	out := make(chan acpWireEvent, 64)
	go func() {
		defer close(out)
		for {
			line, err := p.recv.ReadBytes('\n')
			if err != nil {
				out <- acpWireEvent{err: err}
				return
			}
			var m struct {
				ID *int `json:"id"`
			}
			response := json.Unmarshal(line, &m) == nil && m.ID != nil && *m.ID == id
			out <- acpWireEvent{frame: line, response: response}
			if response {
				return
			}
		}
	}()
	return out
}

func readWireEvent(t *testing.T, events <-chan acpWireEvent, what string) acpWireEvent {
	t.Helper()
	select {
	case event, ok := <-events:
		if !ok {
			t.Fatalf("%s: frame stream closed before the correlated response", what)
		}
		stepMust(t, event.err)
		return event
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for " + what)
		return acpWireEvent{}
	}
}

func collectPrompt(t *testing.T, events <-chan acpWireEvent, what string) ([]byte, [][]byte) {
	t.Helper()
	var frames [][]byte
	for {
		event := readWireEvent(t, events, what)
		if event.response {
			return event.frame, frames
		}
		frames = append(frames, event.frame)
	}
}

func waitUsageFrame(t *testing.T, events <-chan acpWireEvent, what string) [][]byte {
	t.Helper()
	var frames [][]byte
	for {
		event := readWireEvent(t, events, what)
		if event.response {
			t.Fatalf("%s: prompt ended before its admitted usage_update: %s", what, event.frame)
		}
		frames = append(frames, event.frame)
		if kinds := meterUpdateKinds(t, [][]byte{event.frame}); len(kinds) == 1 && kinds[0] == "usage_update" {
			return frames
		}
	}
}

type meterUsage struct {
	session, stage  string
	used, size, rev int64
	hasRevision     bool
}

func meterUsageFrames(t *testing.T, frames [][]byte) []meterUsage {
	t.Helper()
	var usages []meterUsage
	for _, f := range sessionUpdates(t, frames) {
		update := f.Params.Update
		if update.Kind != "usage_update" {
			continue
		}
		u := meterUsage{session: f.Params.SessionID}
		bad := func(reason string) {
			t.Helper()
			t.Fatal("invalid usage_update: " + reason)
		}
		if update.Used == nil || update.Size == nil {
			bad("missing used or size")
		}
		u.used, u.size = *update.Used, *update.Size
		if update.Cost != nil {
			bad("cost is present")
		}
		var estimate bool
		if json.Unmarshal(update.Meta["arclet.dev/contextEstimate"], &estimate) != nil || !estimate ||
			json.Unmarshal(update.Meta["arclet.dev/contextStage"], &u.stage) != nil {
			bad("missing estimate or stage metadata")
		}
		if raw, present := update.Meta["arclet.dev/contextRevision"]; present {
			u.hasRevision = true
			if json.Unmarshal(raw, &u.rev) != nil {
				bad("revision is not an integer")
			}
		}
		if u.stage == "admitted" && (u.hasRevision || len(update.Meta) != 2) ||
			u.stage == "compacted" && (!u.hasRevision || len(update.Meta) != 3) ||
			u.stage != "admitted" && u.stage != "compacted" {
			bad("wrong stage, revision presence or metadata keys")
		}
		usages = append(usages, u)
	}
	return usages
}

func meterUpdateKinds(t *testing.T, frames [][]byte) []string {
	t.Helper()
	var kinds []string
	for _, u := range sessionUpdates(t, frames) {
		kinds = append(kinds, u.Params.Update.Kind)
	}
	return kinds
}

func requireMeterSamples(t *testing.T, frames [][]byte, session string, receipts []meterReceipt) {
	t.Helper()
	usages := meterUsageFrames(t, frames)
	if len(usages) != len(receipts) {
		t.Fatalf("usage_update count = %d, want exact ordered receipt count %d: %+v", len(usages), len(receipts), usages)
	}
	for i, u := range usages {
		r := receipts[i]
		stage := "admitted"
		if r.disposition == "compacted" {
			stage = "compacted"
		} else if r.disposition != "context_estimated" {
			t.Fatalf("receipt %d has unexpected disposition %q", i, r.disposition)
		}
		if u.session != session || u.stage != stage || u.used != r.used || u.size != r.size ||
			stage == "compacted" && (!r.hasRevision || u.rev != r.revision) {
			t.Fatalf("usage_update %d = %+v, want session %q stage %q receipt %+v", i, u, session, stage, r)
		}
	}
}

type meterReceipt struct {
	id          int64
	disposition string
	used, size  int64
	revision    int64
	hasRevision bool
}

func waitMeterRoot(t *testing.T, ctx context.Context, e *engine.Engine, session, prompt, state string) int64 {
	t.Helper()
	var root int64
	stepWait(t, "meter root "+state, func() bool {
		return e.Pool.QueryRow(ctx, `SELECT r.id FROM arclet_core.submission s JOIN arclet_core.task r ON r.id=s.task_id
			WHERE s.session_id=$1 AND r.session_id=$1 AND r.parent_id IS NULL AND r.kind='turn'
			AND r.input->>'prompt'=$2 AND r.state=$3`, session, prompt, state).Scan(&root) == nil
	})
	return root
}

func meterReceipts(t *testing.T, ctx context.Context, e *engine.Engine, session string, root int64) []meterReceipt {
	t.Helper()
	rows, err := e.Pool.Query(ctx, `SELECT e.id, e.disposition, e.revision, e.after_estimate, (r.input#>>'{context_budget,tokens}')::bigint
		FROM arclet_core.context_event e JOIN arclet_core.task r ON r.id=e.root_task_id
		WHERE e.session_id=$1 AND e.root_task_id=$2 AND e.disposition IN ('context_estimated','compacted') ORDER BY e.id`, session, root)
	stepMust(t, err)
	defer rows.Close()
	var receipts []meterReceipt
	for rows.Next() {
		var r meterReceipt
		var revision *int64
		stepMust(t, rows.Scan(&r.id, &r.disposition, &revision, &r.used, &r.size))
		if revision != nil {
			r.revision, r.hasRevision = *revision, true
		}
		receipts = append(receipts, r)
	}
	stepMust(t, rows.Err())
	return receipts
}

func openMeterSession(t *testing.T, p *acpPeer) string {
	t.Helper()
	p.write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]string{"cwd": "/"}})
	opened := p.until(2)
	var newRes struct {
		Result struct{ SessionID string }
	}
	stepMust(t, json.Unmarshal(opened[0], &newRes))
	if !validID(newRes.Result.SessionID) {
		t.Fatalf("invalid ACP session %q", newRes.Result.SessionID)
	}
	return newRes.Result.SessionID
}

func writeMeterPrompt(p *acpPeer, id int, session, prompt string) {
	p.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": "session/prompt", "params": map[string]any{
		"sessionId": session, "prompt": []map[string]string{{"type": "text", "text": prompt}}}})
}

func newMeterHarness(t *testing.T, model *meterModel, gate bool) (context.Context, *engine.Engine, *http.Client, *acpPeer, string, *meterLiveTransport) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	e, client := editorHTTPFixture(t, modelOpener(model.Open))
	e.ContextTokens = 8192
	tap := tapMeterLive(client, gate)
	p := startPeer(t, ctx, client)
	return ctx, e, client, p, openMeterSession(t, p), tap
}

func beginHeldCompaction(t *testing.T, ctx context.Context, e *engine.Engine, p *acpPeer, model *meterModel, session, prompt string) <-chan acpWireEvent {
	t.Helper()
	seedMeterArchive(t, ctx, e, session)
	writeMeterPrompt(p, 3, session, prompt)
	events := p.observe(3)
	select {
	case <-model.summaryStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("summarizer did not open")
	}
	return events
}

// Imported history is independent SQL input to the production compaction path.
func seedMeterArchive(t *testing.T, ctx context.Context, e *engine.Engine, session string) {
	t.Helper()
	_, err := e.Pool.Exec(ctx, `INSERT INTO arclet_core.hermes_session(session_id,source_id,title,started_at,end_reason)
		VALUES ($1,$1,'fixture',0,'done')`, session)
	stepMust(t, err)
	for i := 0; i < 12; i++ {
		prompt := strings.Repeat("x", 550)
		if i == 0 {
			prompt = "oldest fixture " + strings.Repeat("x", 3000)
		}
		_, err = e.Pool.Exec(ctx, `INSERT INTO arclet_core.hermes_message VALUES
			($1,$2,'user',$3,0,true),($1,$4,'assistant','archive answer',0,true)`, session, 2*i+1, prompt, 2*i+2)
		stepMust(t, err)
	}
}

func requireEndTurn(t *testing.T, response []byte) {
	t.Helper()
	if !bytes.Contains(response, []byte(`"stopReason":"end_turn"`)) {
		t.Fatalf("prompt did not end normally: %s", response)
	}
}

func TestACPContextMeterOrders(t *testing.T) {
	t.Run("direct_first_estimate_no_duplicates_second_root_and_replay", func(t *testing.T) {
		model := newMeterModel()
		model.holdDirect = true
		ctx, e, client, p, session, tap := newMeterHarness(t, model, false)

		first := "meter direct first"
		writeMeterPrompt(p, 3, session, first)
		events := p.observe(3)
		before := waitUsageFrame(t, events, "first direct usage_update")
		seen := tap.polls.Load()
		stepWait(t, "three repeat live polls after the admitted sample", func() bool {
			return tap.polls.Load() >= seen+3
		})
		close(model.releaseDirect)
		response, after := collectPrompt(t, events, "first direct prompt")
		requireEndTurn(t, response)
		frames := append(append([][]byte{}, before...), after...)
		root := waitMeterRoot(t, ctx, e, session, first, "done")
		receipts := meterReceipts(t, ctx, e, session, root)
		if len(receipts) != 1 || receipts[0].disposition != "context_estimated" {
			t.Fatalf("direct root receipts = %+v, want one admitted estimate", receipts)
		}
		requireMeterSamples(t, frames, session, receipts)

		second := "meter direct second root"
		writeMeterPrompt(p, 4, session, second)
		response, frames = collectPrompt(t, p.observe(4), "second direct prompt")
		requireEndTurn(t, response)
		secondRoot := waitMeterRoot(t, ctx, e, session, second, "done")
		secondReceipts := meterReceipts(t, ctx, e, session, secondRoot)
		if len(secondReceipts) != 1 || secondReceipts[0].disposition != "context_estimated" {
			t.Fatalf("second root receipts = %+v, want one admitted estimate", secondReceipts)
		}
		requireMeterSamples(t, frames, session, secondReceipts)

		replayPeer := startPeer(t, ctx, client)
		replayPeer.load(5, session)
		replay := replayPeer.until(5)
		if bytes.Contains(replay[0], []byte(`"error"`)) {
			t.Fatalf("session/load of completed history failed: %s", replay[0])
		}
		if usages := meterUsageFrames(t, replay[1:]); len(usages) != 0 {
			t.Fatalf("completed-history replay emitted usage_update frames: %+v", usages)
		}
		var transcript int
		for _, kind := range meterUpdateKinds(t, replay[1:]) {
			if kind == "user_message_chunk" || kind == "agent_message_chunk" {
				transcript++
			}
		}
		if transcript == 0 {
			t.Fatal("completed-history replay guard was vacuous: no transcript updates replayed")
		}
	})

	t.Run("held_summarizer_initial_visible_then_compacted", func(t *testing.T) {
		model := newMeterModel()
		model.holdSummary = true
		ctx, e, _, p, session, _ := newMeterHarness(t, model, false)

		prompt := "meter compaction held"
		events := beginHeldCompaction(t, ctx, e, p, model, session, prompt)
		before := waitUsageFrame(t, events, "held admitted usage_update")
		root := waitMeterRoot(t, ctx, e, session, prompt, "waiting")
		var children, compacted int
		stepMust(t, e.Pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM arclet_core.task WHERE parent_id=$1 AND session_id=$2 AND kind='context_compact' AND state='running'),
			(SELECT count(*) FROM arclet_core.context_event WHERE root_task_id=$1 AND session_id=$2 AND disposition='compacted')`,
			root, session).Scan(&children, &compacted))
		if children != 1 || compacted != 0 {
			t.Fatalf("held compaction control: running children=%d compacted receipts=%d", children, compacted)
		}
		receipts := meterReceipts(t, ctx, e, session, root)
		if len(receipts) != 1 || receipts[0].disposition != "context_estimated" {
			t.Fatalf("held receipts before release = %+v, want only the admitted estimate", receipts)
		}
		requireMeterSamples(t, before, session, receipts)

		close(model.releaseSummary)
		response, after := collectPrompt(t, events, "held compaction prompt")
		requireEndTurn(t, response)
		frames := append(append([][]byte{}, before...), after...)
		receipts = meterReceipts(t, ctx, e, session, root)
		if len(receipts) != 2 || receipts[0].disposition != "context_estimated" || receipts[1].disposition != "compacted" ||
			!receipts[1].hasRevision || receipts[1].revision != 1 {
			t.Fatalf("held final receipts = %+v, want admitted then compacted revision 1", receipts)
		}
		requireMeterSamples(t, frames, session, receipts)
	})

	t.Run("fast_completion_both_samples_in_one_poll", func(t *testing.T) {
		model := newMeterModel()
		ctx, e, client, p, session, tap := newMeterHarness(t, model, true)
		seedMeterArchive(t, ctx, e, session)

		prompt := "meter compaction fast"
		writeMeterPrompt(p, 3, session, prompt)
		events := p.observe(3)
		select {
		case <-tap.started:
		case <-time.After(5 * time.Second):
			t.Fatal("first live poll did not reach the forwarding gate")
		}
		root := waitMeterRoot(t, ctx, e, session, prompt, "done")
		close(tap.release)
		response, frames := collectPrompt(t, events, "fast compaction prompt")
		requireEndTurn(t, response)
		if got := tap.polls.Load(); got != 1 {
			t.Fatalf("fast completion used %d live polls, want exactly one terminal poll", got)
		}
		receipts := meterReceipts(t, ctx, e, session, root)
		if len(receipts) != 2 || receipts[0].disposition != "context_estimated" || receipts[1].disposition != "compacted" ||
			!receipts[1].hasRevision || receipts[1].revision != 1 {
			t.Fatalf("fast receipts = %+v, want admitted then compacted revision 1", receipts)
		}
		requireMeterSamples(t, frames, session, receipts)
		kinds := meterUpdateKinds(t, frames)
		if len(kinds) < 2 || kinds[0] != "usage_update" || kinds[1] != "usage_update" {
			t.Fatalf("coalesced usage_update frames did not lead the terminal poll stream: %q", kinds)
		}
	})

	t.Run("stop_or_failure_emits_only_committed_receipts", func(t *testing.T) {
		for _, outcome := range []string{"stop", "summary_failure"} {
			t.Run(outcome, func(t *testing.T) {
				model := newMeterModel()
				model.holdSummary = true
				model.failSummary = outcome == "summary_failure"
				ctx, e, _, p, session, _ := newMeterHarness(t, model, false)

				prompt := "meter compaction " + outcome
				events := beginHeldCompaction(t, ctx, e, p, model, session, prompt)
				before := waitUsageFrame(t, events, outcome+" admitted usage_update")
				root := waitMeterRoot(t, ctx, e, session, prompt, "waiting")
				if outcome == "stop" {
					p.write(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]string{"sessionId": session}})
					stepWait(t, "durable Stop before summary release", func() bool {
						var cancelled bool
						return e.Pool.QueryRow(ctx, `SELECT coalesce(result @> '{"cancelled":true}', false) FROM arclet_core.task WHERE id=$1`, root).Scan(&cancelled) == nil && cancelled
					})
				}
				close(model.releaseSummary)
				response, after := collectPrompt(t, events, outcome+" prompt")
				if outcome == "stop" {
					if !bytes.Contains(response, []byte(`"stopReason":"cancelled"`)) {
						t.Fatalf("stop prompt response = %s, want cancelled", response)
					}
				} else if !bytes.Contains(response, []byte(`"error"`)) {
					t.Fatalf("failed summarizer prompt response = %s, want an ACP error", response)
				}
				frames := append(append([][]byte{}, before...), after...)
				receipts := meterReceipts(t, ctx, e, session, root)
				if len(receipts) != 1 || receipts[0].disposition != "context_estimated" {
					t.Fatalf("%s receipts = %+v, want only the committed admitted estimate", outcome, receipts)
				}
				requireMeterSamples(t, frames, session, receipts)
				var failures, compacted int
				stepMust(t, e.Pool.QueryRow(ctx, `SELECT
					count(*) FILTER (WHERE disposition='context_compaction_failed'), count(*) FILTER (WHERE disposition='compacted')
					FROM arclet_core.context_event WHERE session_id=$1 AND root_task_id=$2`, session, root).Scan(&failures, &compacted))
				if compacted != 0 || outcome == "summary_failure" && failures != 1 || outcome == "stop" && failures != 0 {
					t.Fatalf("%s context outcomes: failures=%d compacted=%d", outcome, failures, compacted)
				}
			})
		}
	})
}

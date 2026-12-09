package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
)

type reasoningPinRegistry struct {
	opener             Model
	efforts            []string
	maxCompletionToken int
	wire               string
	origin             string
	qualified          bool
}

func (r *reasoningPinRegistry) Default() ModelChoice {
	return ModelChoice{ProviderID: "test", ModelID: "qualified"}
}

func (r *reasoningPinRegistry) Lookup(choice ModelChoice) (ModelTarget, error) {
	if choice.ProviderID != "test" {
		return ModelTarget{}, ErrUnknownProvider
	}
	if choice.ModelID != "qualified" {
		return ModelTarget{}, ErrUnknownModel
	}
	target := ModelTarget{
		Wire:          r.wire,
		Origin:        r.origin,
		ContextTokens: MinContextTokens,
		Opener:        r.opener,
	}
	if r.qualified {
		target.Reasoning = &ReasoningSpec{Efforts: r.efforts, MaxCompletionTokens: r.maxCompletionToken}
	}
	return target, nil
}

func newReasoningPinRegistry(opener Model) *reasoningPinRegistry {
	return &reasoningPinRegistry{
		opener:             opener,
		efforts:            []string{"low", "high"},
		maxCompletionToken: 8192,
		wire:               "openai-chat",
		origin:             "fixture",
		qualified:          true,
	}
}

type reasoningPinCall struct {
	pin          ReasoningPin
	present      bool
	summary      bool
	continuation bool
	prompt       string
}

type reasoningPinModel struct {
	mu    sync.Mutex
	calls []reasoningPinCall
}

func (m *reasoningPinModel) Open(ctx context.Context, input json.RawMessage) (io.ReadCloser, error) {
	var request toolReq
	if err := json.Unmarshal(input, &request); err != nil {
		return nil, err
	}
	pin, present := ModelReasoning(ctx)
	call := reasoningPinCall{pin: pin, present: present}
	if len(request.Messages) != 0 {
		call.summary = request.Messages[0].Content == compactInstruction
		last := request.Messages[len(request.Messages)-1]
		call.continuation = last.Role == "tool"
		if last.Role == "user" {
			call.prompt = last.Content
		}
	}
	m.mu.Lock()
	m.calls = append(m.calls, call)
	m.mu.Unlock()
	switch {
	case call.summary:
		return io.NopCloser(strings.NewReader("compressed archive")), nil
	case call.continuation:
		return io.NopCloser(strings.NewReader("A final")), nil
	case call.prompt == "pin A":
		return callStream{Reader: strings.NewReader("looking"), calls: json.RawMessage("[" + callJSON("pin-call", "echo", "{}") + "]")}, nil
	default:
		return io.NopCloser(strings.NewReader("done")), nil
	}
}

func (m *reasoningPinModel) snapshot() []reasoningPinCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]reasoningPinCall(nil), m.calls...)
}

func seedReasoningPinArchive(t *testing.T, ctx context.Context, e *Engine, session string) {
	t.Helper()
	_, err := e.Pool.Exec(ctx, `INSERT INTO arclet_core.hermes_session(session_id,source_id,title,started_at,end_reason)
		VALUES ($1,$1,'fixture',0,'done')`, session)
	must(t, err)
	for i := 0; i < 12; i++ {
		prompt := strings.Repeat("x", 550)
		if i == 0 {
			prompt = "oldest fixture " + strings.Repeat("x", 3000)
		}
		_, err = e.Pool.Exec(ctx, `INSERT INTO arclet_core.hermes_message VALUES
			($1,$2,'user',$3,0,true),($1,$4,'assistant','archive answer',0,true)`, session, 2*i+1, prompt, 2*i+2)
		must(t, err)
	}
}

func newReasoningPinEngine(t *testing.T, model *reasoningPinModel) (*Engine, *reasoningPinRegistry) {
	t.Helper()
	e := newEngine(t, newDB(t), "reasoning-pin", fastLimits())
	e.Tools["echo"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) { return "ok", nil })
	registry := newReasoningPinRegistry(model)
	e.ModelRegistry = registry
	return e, registry
}

func TestSessionReasoningPinSurvivesEffortChanges(t *testing.T) {
	ctx := t.Context()
	model := &reasoningPinModel{}
	e, _ := newReasoningPinEngine(t, model)
	must(t, e.CreateSession(ctx, "s"))
	seedReasoningPinArchive(t, ctx, e, "s")

	must(t, e.SetSessionReasoning(ctx, "s", "low"))
	idA, inserted, err := e.SubmitTurnOnce(ctx, "s", "pin-a", "pin A", "")
	must(t, err)
	if !inserted {
		t.Fatal("first A admission was not new")
	}
	// F1 (review): the pin must carry the DECLARED cap, not any smaller
	// value that would still satisfy "cap present" while silently
	// truncating turns. Exact key count: 7 with an explicit effort.
	wantPinColumn(t, e, idA, "version", "2")
	wantPinColumn(t, e, idA, "max_completion_tokens", "8192")
	wantPinKeys(t, e, idA, 7)
	must(t, e.SetSessionReasoning(ctx, "s", "high"))
	replay, inserted, err := e.SubmitTurnOnce(ctx, "s", "pin-a", "pin A", "")
	must(t, err)
	if inserted || replay != idA {
		t.Fatalf("same-ID replay = (%d,%t), want original (%d,false)", replay, inserted, idA)
	}
	idB, inserted, err := e.SubmitTurnOnce(ctx, "s", "pin-b", "pin B", "")
	must(t, err)
	if !inserted || idB == idA {
		t.Fatal("B admission was not a distinct new root")
	}
	must(t, e.SetSessionReasoning(ctx, "s", "default"))
	idC, inserted, err := e.SubmitTurnOnce(ctx, "s", "pin-c", "pin C", "")
	must(t, err)
	if !inserted {
		t.Fatal("C admission was not new")
	}
	wantPinColumn(t, e, idC, "max_completion_tokens", "8192")
	wantPinKeys(t, e, idC, 6)

	lease, err := e.Acquire(ctx, "s")
	must(t, err)
	must(t, lease.Drive(ctx))
	must(t, lease.Release(ctx))
	wantJSON(t, e, idA, `{"text":"A final"}`)
	wantJSON(t, e, idB, `{"text":"done"}`)
	wantJSON(t, e, idC, `{"text":"done"}`)

	calls := model.snapshot()
	firstB := -1
	firstC := -1
	for i, call := range calls {
		if call.prompt == "pin B" && firstB == -1 {
			firstB = i
		}
		if call.prompt == "pin C" && firstC == -1 {
			firstC = i
		}
	}
	if firstB == -1 || firstC == -1 {
		t.Fatalf("missing B or C root call in %+v", calls)
	}
	var summaries, continuations int
	for i, call := range calls[:firstB] {
		if !call.present || call.pin.MaxCompletionTokens != 8192 || call.pin.Effort != "low" {
			t.Fatalf("A call %d pin = %+v, %t; want low/8192", i, call.pin, call.present)
		}
		if call.summary {
			summaries++
		}
		if call.continuation {
			continuations++
		}
	}
	if summaries != 1 || continuations != 1 {
		t.Fatalf("A compaction/continuation coverage = %d/%d, want 1/1 in %+v", summaries, continuations, calls)
	}
	if !calls[firstB].present || calls[firstB].pin.MaxCompletionTokens != 8192 || calls[firstB].pin.Effort != "high" {
		t.Fatalf("B root pin = %+v, %t; want high/8192", calls[firstB].pin, calls[firstB].present)
	}
	if !calls[firstC].present || calls[firstC].pin.MaxCompletionTokens != 8192 || calls[firstC].pin.Effort != "" {
		t.Fatalf("C default pin = %+v, %t; want omitted effort with cap", calls[firstC].pin, calls[firstC].present)
	}
}

func reasoningAdmissionCounts(t *testing.T, e *Engine, session string) (int, int, int) {
	t.Helper()
	var submissions, tasks, entries int
	must(t, e.Pool.QueryRow(context.Background(), `SELECT
		(SELECT count(*)::int FROM arclet_core.submission WHERE session_id=$1),
		(SELECT count(*)::int FROM arclet_core.task WHERE session_id=$1),
		(SELECT count(*)::int FROM arclet_core.entry WHERE session_id=$1)`, session).Scan(&submissions, &tasks, &entries))
	return submissions, tasks, entries
}

func TestSessionReasoningUnsupportedAdmissionRollsBack(t *testing.T) {
	for _, name := range []string{"stale effort", "now unqualified"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			model := &reasoningPinModel{}
			e, registry := newReasoningPinEngine(t, model)
			must(t, e.CreateSession(ctx, "s"))
			must(t, e.SetSessionReasoning(ctx, "s", "high"))
			if name == "stale effort" {
				registry.efforts = []string{"low"}
			} else {
				registry.qualified = false
			}
			beforeS, beforeT, beforeE := reasoningAdmissionCounts(t, e, "s")
			_, err := e.SubmitTurn(ctx, "s", "refused", "prompt", "")
			if !errors.Is(err, ErrReasoningUnsupported) {
				t.Fatalf("fresh admission error = %v", err)
			}
			afterS, afterT, afterE := reasoningAdmissionCounts(t, e, "s")
			if beforeS != afterS || beforeT != afterT || beforeE != afterE {
				t.Fatalf("refused admission changed rows: before %d/%d/%d after %d/%d/%d", beforeS, beforeT, beforeE, afterS, afterT, afterE)
			}
			wantEq(t, "saved effort unchanged", reasoningEffortRow(t, e, "s"), "high")
			wantEq(t, "provider requests", len(model.snapshot()), 0)
		})
	}
}

func admitPinnedReasoningTurn(t *testing.T, e *Engine) int64 {
	t.Helper()
	must(t, e.CreateSession(t.Context(), "s"))
	must(t, e.SetSessionReasoning(t.Context(), "s", "high"))
	id, err := e.SubmitTurn(t.Context(), "s", "pinned", "pin A", "")
	must(t, err)
	return id
}

func rewriteReasoningPin(t *testing.T, e *Engine, id int64, pin string) {
	t.Helper()
	_, err := e.Pool.Exec(t.Context(), `UPDATE arclet_core.task SET input=jsonb_set(input,'{model_selection}',$2::jsonb) WHERE id=$1`, id, pin)
	must(t, err)
}

func driveReasoningPinTurn(t *testing.T, e *Engine) {
	t.Helper()
	lease, err := e.Acquire(t.Context(), "s")
	must(t, err)
	must(t, lease.Drive(t.Context()))
	must(t, lease.Release(t.Context()))
}

func TestSessionReasoningPinnedModelRuntimeRefusals(t *testing.T) {
	mutateRegistry := map[string]func(*reasoningPinRegistry){
		"effort no longer listed": func(r *reasoningPinRegistry) { r.efforts = []string{"low"} },
		"declared cap lowered":    func(r *reasoningPinRegistry) { r.maxCompletionToken = 8191 },
		"wire changed":            func(r *reasoningPinRegistry) { r.wire = "other" },
		"origin changed":          func(r *reasoningPinRegistry) { r.origin = "other" },
		"now unqualified":         func(r *reasoningPinRegistry) { r.qualified = false },
	}
	for name, mutate := range mutateRegistry {
		t.Run(name, func(t *testing.T) {
			model := &reasoningPinModel{}
			e, registry := newReasoningPinEngine(t, model)
			id := admitPinnedReasoningTurn(t, e)
			mutate(registry)
			driveReasoningPinTurn(t, e)
			wantJSON(t, e, id, `{"error":"pinned_model_unavailable"}`)
			wantEq(t, "provider requests", len(model.snapshot()), 0)
		})
	}

	basePin := `{"version":2,"provider_id":"test","model_id":"qualified","wire":"openai-chat","origin":"fixture","max_completion_tokens":8192,"reasoning_effort":"high"}`
	mutatePin := map[string]string{
		"extra pin key":   `{"version":2,"provider_id":"test","model_id":"qualified","wire":"openai-chat","origin":"fixture","max_completion_tokens":8192,"reasoning_effort":"high","extra":1}`,
		"missing pin key": `{"version":2,"provider_id":"test","model_id":"qualified","wire":"openai-chat","max_completion_tokens":8192,"reasoning_effort":"high"}`,
		// F2 (review): the required-field check must not mask the strict
		// 7-key guard - keep origin, drop the cap, add an unknown key.
		"missing cap extra key": `{"version":2,"provider_id":"test","model_id":"qualified","wire":"openai-chat","origin":"fixture","reasoning_effort":"high","extra":1}`,
		"version three":          `{"version":3,"provider_id":"test","model_id":"qualified","wire":"openai-chat","origin":"fixture","max_completion_tokens":8192,"reasoning_effort":"high"}`,
		"empty effort":           `{"version":2,"provider_id":"test","model_id":"qualified","wire":"openai-chat","origin":"fixture","max_completion_tokens":8192,"reasoning_effort":""}`,
		"default effort":         `{"version":2,"provider_id":"test","model_id":"qualified","wire":"openai-chat","origin":"fixture","max_completion_tokens":8192,"reasoning_effort":"default"}`,
	}
	for name, pin := range mutatePin {
		t.Run(name, func(t *testing.T) {
			model := &reasoningPinModel{}
			e, _ := newReasoningPinEngine(t, model)
			id := admitPinnedReasoningTurn(t, e)
			if pin != basePin {
				rewriteReasoningPin(t, e, id, pin)
			}
			driveReasoningPinTurn(t, e)
			wantJSON(t, e, id, `{"error":"pinned_model_unavailable"}`)
			wantEq(t, "provider requests", len(model.snapshot()), 0)
		})
	}
}

func TestSessionReasoningV1PinStaysUnwired(t *testing.T) {
	model := &reasoningPinModel{}
	e, _ := newReasoningPinEngine(t, model)
	id := admitPinnedReasoningTurn(t, e)
	rewriteReasoningPin(t, e, id, `{"version":1,"provider_id":"test","model_id":"qualified","wire":"openai-chat","origin":"fixture"}`)
	driveReasoningPinTurn(t, e)
	wantJSON(t, e, id, `{"text":"A final"}`)
	calls := model.snapshot()
	if len(calls) == 0 {
		t.Fatal("v1 pin made no model call")
	}
	for i, call := range calls {
		if call.present {
			t.Fatalf("v1 call %d carried reasoning pin %+v", i, call.pin)
		}
	}
}

func TestCheckNamedModelDrainAcceptsV2Pin(t *testing.T) {
	model := &reasoningPinModel{}
	e, _ := newReasoningPinEngine(t, model)
	id := admitPinnedReasoningTurn(t, e)
	must(t, e.CheckNamedModelDrain(t.Context()))
	rewriteReasoningPin(t, e, id, `{"version":2,"provider_id":"test","model_id":"qualified","wire":"openai-chat","origin":"fixture","max_completion_tokens":8192,"reasoning_effort":""}`)
	if err := e.CheckNamedModelDrain(t.Context()); !errors.Is(err, ErrPinnedModelUnavailable) {
		t.Fatalf("malformed v2 drain error = %v", err)
	}
}

// F1 helpers: assert a persisted pin column and the exact key count.
func wantPinColumn(t *testing.T, e *Engine, id int64, key, want string) {
	t.Helper()
	var got string
	must(t, e.Pool.QueryRow(t.Context(),
		`SELECT input->'model_selection'->>$2 FROM arclet_core.task WHERE id=$1`, id, key).Scan(&got))
	wantEq(t, "pin "+key, got, want)
}

func wantPinKeys(t *testing.T, e *Engine, id int64, want int) {
	t.Helper()
	var got int
	must(t, e.Pool.QueryRow(t.Context(),
		`SELECT count(*) FROM jsonb_object_keys((SELECT input->'model_selection' FROM arclet_core.task WHERE id=$1))`, id).Scan(&got))
	wantEq(t, "pin key count", got, want)
}

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// callStream is a completed model stream that ends with tool calls.
type callStream struct {
	io.Reader
	calls json.RawMessage
}

func (callStream) Close() error                 { return nil }
func (s callStream) ToolCalls() json.RawMessage { return s.calls }

type wireMsg struct {
	Role       string          `json:"role"`
	Content    string          `json:"content"`
	ToolCalls  json.RawMessage `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
}

type toolReq struct {
	Messages []wireMsg
	Tools    []struct{ Function struct{ Name string } }
}

// toolModel records every request and answers with step(messages): a text
// and optional tool calls (JSON array).
type toolModel struct {
	mu   sync.Mutex
	reqs []toolReq
	step func(msgs []wireMsg) (string, string)
}

func (m *toolModel) Open(_ context.Context, input json.RawMessage) (io.ReadCloser, error) {
	var req toolReq
	if err := json.Unmarshal(input, &req); err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.reqs = append(m.reqs, req)
	m.mu.Unlock()
	text, calls := m.step(req.Messages)
	s := callStream{Reader: strings.NewReader(text)}
	if calls != "" {
		s.calls = json.RawMessage(calls)
	}
	return s, nil
}

func (m *toolModel) requests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.reqs)
}

func callJSON(id, name, args string) string {
	b, _ := json.Marshal(map[string]any{"id": id, "type": "function", "function": map[string]string{"name": name, "arguments": args}})
	return string(b)
}

// oneRound asks for calls on the first step, then answers with the tool messages it got.
func oneRound(calls ...string) func([]wireMsg) (string, string) {
	return func(msgs []wireMsg) (string, string) {
		if len(msgs) == 1 {
			return "looking", "[" + strings.Join(calls, ",") + "]"
		}
		var got []string
		for _, m := range msgs[2:] {
			got = append(got, m.ToolCallID+"="+canonical(m.Content))
		}
		return strings.Join(got, ";"), ""
	}
}

// canonical re-encodes JSON with sorted keys and no spaces (jsonb text differs).
func canonical(s string) string {
	var v any
	if json.Unmarshal([]byte(s), &v) != nil {
		return "not JSON: " + s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func schemaTool(replay string, run func(context.Context, json.RawMessage, string) (any, error)) Tool {
	return Tool{Version: 1, Replay: replay, Schema: json.RawMessage(`{"type":"object"}`), Description: "d", Run: run}
}

func TestTurnToolLoop(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "a", fastLimits())
	var keys []string
	e.Tools["echo"] = schemaTool("safe", func(_ context.Context, args json.RawMessage, key string) (any, error) {
		keys = append(keys, key)
		return map[string]json.RawMessage{"args": args}, nil
	})
	e.Tools["hidden"] = Tool{Version: 1, Replay: "safe", Run: func(context.Context, json.RawMessage, string) (any, error) {
		t.Error("a tool without a schema ran")
		return nil, nil
	}}
	m := &toolModel{step: oneRound(callJSON("c1", "echo", `{"x":1}`), callJSON("c2", "hidden", `{}`), callJSON("c3", "echo", `{"x":2}`))}
	e.Model = m
	must(t, e.CreateSession(ctx, "s"))
	id, err := e.Submit(ctx, "s", "r", TurnKind, "go")
	must(t, err)
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	must(t, l.Drive(ctx))
	wantJSON(t, e, id, `{"text":"c1={\"args\":{\"x\":1}};c2={\"error\":\"tool not offered\"};c3={\"args\":{\"x\":2}}"}`)
	wantEq(t, "model requests", m.requests(), 2)
	if n := len(m.reqs[0].Tools); n != 1 || m.reqs[0].Tools[0].Function.Name != "echo" {
		t.Fatalf("offered tools = %+v", m.reqs[0].Tools)
	}
	second := m.reqs[1].Messages
	wantEq(t, "second request messages", len(second), 5)
	wantEq(t, "assistant step", second[1].Role+":"+second[1].Content, "assistant:looking")
	wantEq(t, "assistant calls", canonical(string(second[1].ToolCalls)), "["+callJSON("c1", "echo", `{"x":1}`)+","+
		callJSON("c2", "hidden", `{}`)+","+callJSON("c3", "echo", `{"x":2}`)+"]")
	children := q[string](t, e, `SELECT string_agg(i.tool || ':' || i.replay || ':' || i.op_key, ',' ORDER BY i.task_id)
		FROM arclet_core.intent i JOIN arclet_core.task c ON c.id=i.task_id WHERE c.parent_id=$1`, id)
	wantEq(t, "intents", children, strings.Join([]string{"echo:safe:" + keys[0], "echo:safe:" + keys[1]}, ","))
	wantEq(t, "one answer entry", q[int](t, e, `SELECT count(*)::int FROM arclet_core.entry WHERE task_id=$1 AND kind='answer'`, id), 1)
}

func TestTurnToolOrderingBeforeLaterTurn(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "a", fastLimits())
	e.Tools["echo"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) { return "ok", nil })
	e.Model = &toolModel{step: func(msgs []wireMsg) (string, string) {
		last := msgs[len(msgs)-1]
		switch {
		case last.Content == "first":
			return "", "[" + callJSON("c1", "echo", "{}") + "]"
		case last.Role == "tool":
			return "one", ""
		case len(msgs) == 3 && msgs[1].Content == "one":
			return "two", "" // the second turn saw the first turn's answer
		}
		return "out of order", ""
	}}
	must(t, e.CreateSession(ctx, "s"))
	first, err := e.Submit(ctx, "s", "r1", TurnKind, "first")
	must(t, err)
	second, err := e.Submit(ctx, "s", "r2", TurnKind, "second")
	must(t, err)
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	must(t, l.Drive(ctx))
	wantJSON(t, e, first, `{"text":"one"}`)
	wantJSON(t, e, second, `{"text":"two"}`)
}

func TestTurnToolStepLimit(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "a", fastLimits())
	e.Tools["echo"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) { return "ok", nil })
	m := &toolModel{step: func([]wireMsg) (string, string) { return "", "[" + callJSON("c", "echo", "{}") + "]" }}
	e.Model = m
	must(t, e.CreateSession(ctx, "s"))
	id, err := e.Submit(ctx, "s", "r", TurnKind, "loop")
	must(t, err)
	l, err := e.Acquire(ctx, "s")
	must(t, err)
	must(t, l.Drive(ctx))
	wantJSON(t, e, id, `{"error":"tool step limit reached (8)"}`)
	wantEq(t, "model requests", m.requests(), MaxToolSteps+1)
}

func TestTurnRejectsBadCalls(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "a", fastLimits())
	e.Tools["echo"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) { return "ok", nil })
	five := strings.TrimSuffix(strings.Repeat(callJSON("c", "echo", "{}")+",", 5), ",")
	for i, calls := range []string{"[]", "[" + five + "]", "[" + callJSON("", "echo", "{}") + "]", "[" + callJSON("c", "echo", "{bad") + "]", "{}"} {
		e.Model = &toolModel{step: func([]wireMsg) (string, string) { return "", calls }}
		session := fmt.Sprintf("bad%d", i)
		must(t, e.CreateSession(ctx, session))
		id, err := e.Submit(ctx, session, "r", TurnKind, "x")
		must(t, err)
		l, err := e.Acquire(ctx, session)
		must(t, err)
		must(t, l.Drive(ctx))
		must(t, l.Release(ctx))
		wantJSON(t, e, id, `{"error":"invalid tool calls from model"}`)
	}
	// A plain model call (not a turn) never runs tools.
	e.Model = &toolModel{step: func([]wireMsg) (string, string) { return "", "[" + callJSON("c", "echo", "{}") + "]" }}
	must(t, e.CreateSession(ctx, "plain"))
	id, err := e.Submit(ctx, "plain", "r", "model", map[string]any{"messages": []any{}})
	must(t, err)
	l, err := e.Acquire(ctx, "plain")
	must(t, err)
	must(t, l.Drive(ctx))
	wantJSON(t, e, id, `{"error":"tool calls are unsupported here"}`)
}

func TestTurnToolAuthorityAcrossRecovery(t *testing.T) {
	for _, mode := range []string{"newly enabled", "changed before spawn", "changed before start", "changed before replay", "unchanged"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			dsn := newDB(t)
			a, b := newEngine(t, dsn, "a", fastLimits()), newEngine(t, dsn, "b", fastLimits())
			a.Model = &toolModel{step: oneRound(callJSON("c1", "t", "{}"))}
			b.Model = &toolModel{step: oneRound(callJSON("c1", "t", "{}"))}
			calls := 0
			run := func(context.Context, json.RawMessage, string) (any, error) { calls++; return "ran", nil }
			old, current := schemaTool("safe", run), schemaTool("safe", run)
			if mode != "unchanged" && mode != "newly enabled" {
				current.Schema = json.RawMessage(`{"type":"object","additionalProperties":false}`)
			}
			if mode != "newly enabled" {
				a.Tools["t"] = old
			}
			b.Tools["t"] = current
			must(t, a.CreateSession(ctx, "s"))
			id, err := a.SubmitTurn(ctx, "s", "r", "go", "")
			must(t, err)
			l, err := a.Acquire(ctx, "s")
			must(t, err)
			advance := func() {
				p, err := l.pick(ctx)
				must(t, err)
				if p == nil || p.id != id {
					t.Fatal("turn not picked")
				}
				must(t, l.runAdmission(ctx, p))
			}
			advance() // persist the model's requested call
			if mode == "changed before start" || mode == "changed before replay" {
				advance() // persist the tool child
			}
			if mode == "changed before replay" {
				p, err := l.pick(ctx)
				must(t, err)
				if p == nil || p.kind != "tool" {
					t.Fatal("child tool not picked")
				}
				_, err = l.runTool(ctx, p) // intent committed; leave attempt unsettled
				must(t, err)
				wantEq(t, "original tool ran", calls, 1)
			}
			expire(t, a, "s")
			recovered, err := b.Acquire(ctx, "s")
			must(t, err)
			must(t, recovered.Drive(ctx))
			wantCalls, wantIntents, result := 0, 0, `{"error":"tool not offered"}`
			switch mode {
			case "unchanged":
				wantCalls, wantIntents, result = 1, 1, `"ran"`
			case "changed before replay":
				wantCalls, wantIntents, result = 1, 1, interruptedJSON
			}
			wantEq(t, "total tool invocations", calls, wantCalls)
			wantEq(t, "committed tool intents", q[int](t, b, `SELECT count(*) FROM arclet_core.intent`), wantIntents)
			wantJSON(t, b, id, fmt.Sprintf(`{"text":%q}`, "c1="+result))
		})
	}
}

// A turn whose tool result commit is lost: on the next owner a safe tool
// reruns with the same operation key, an unsafe one becomes "interrupted",
// and the model's next step receives that result.
func TestTurnToolLostResult(t *testing.T) {
	dsn := newDB(t)
	ctx := t.Context()
	for _, replay := range []string{"safe", "unsafe"} {
		t.Run(replay, func(t *testing.T) {
			session := "lost-" + replay
			var mu sync.Mutex
			var keys []string
			run := func(_ context.Context, _ json.RawMessage, key string) (any, error) {
				mu.Lock()
				defer mu.Unlock()
				keys = append(keys, key)
				return "ran", nil
			}
			a, b := newEngine(t, dsn, "a", fastLimits()), newEngine(t, dsn, "b", fastLimits())
			a.Tools["t"], b.Tools["t"] = schemaTool(replay, run), schemaTool(replay, run)
			ma, mb := &toolModel{step: oneRound(callJSON("c1", "t", "{}"))}, &toolModel{step: oneRound(callJSON("c1", "t", "{}"))}
			a.Model, b.Model = ma, mb
			ran, proceed := make(chan struct{}), make(chan struct{})
			a.afterTool = func() { close(ran); <-proceed }
			must(t, a.CreateSession(ctx, session))
			id, err := a.Submit(ctx, session, "r", TurnKind, "go")
			must(t, err)
			la, err := a.Acquire(ctx, session)
			must(t, err)
			dctx, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- la.Drive(dctx) }()
			<-ran
			cancel()
			close(proceed)
			<-done
			expire(t, a, session)
			lb, err := b.Acquire(ctx, session)
			must(t, err)
			must(t, lb.Drive(ctx))
			want := `"ran"`
			if replay == "unsafe" {
				want = interruptedJSON
			}
			wantJSON(t, b, id, fmt.Sprintf(`{"text":%q}`, "c1="+want))
			wantEq(t, "model steps after takeover", mb.requests(), 1)
			mu.Lock()
			defer mu.Unlock()
			if replay == "safe" {
				wantEq(t, "invocations", len(keys), 2)
				wantEq(t, "same operation key", keys[1], keys[0])
			} else {
				wantEq(t, "invocations", len(keys), 1)
			}
		})
	}
}

// ---- kill -9 during a turn's tool -------------------------------------------------

func turnRegistry(dir string, block bool) map[string]Tool {
	tool := func(name, replay string) Tool {
		return schemaTool(replay, func(ctx context.Context, _ json.RawMessage, key string) (any, error) {
			appendLine(filepath.Join(dir, name+".log"), key)
			touch(dir, "started")
			if block {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return "ok", nil
		})
	}
	return map[string]Tool{"safe_tool": tool("safe_tool", "safe"), "unsafe_tool": tool("unsafe_tool", "unsafe")}
}

// TestTurnHelperProcess is the gateway that gets killed mid-tool.
func TestTurnHelperProcess(t *testing.T) {
	if os.Getenv("ARCLET_TURN_HELPER") == "" {
		t.Skip("helper only")
	}
	lim := DefaultLimits
	lim.LeaseTTL = time.Second
	e := newEngine(t, os.Getenv("ARCLET_HELPER_DSN"), "child", lim)
	e.noRenew = false
	e.Tools = turnRegistry(os.Getenv("ARCLET_HELPER_DIR"), true)
	e.Model = &toolModel{step: oneRound(callJSON("c1", os.Getenv("ARCLET_HELPER_TOOL"), "{}"))}
	l, err := e.Acquire(context.Background(), os.Getenv("ARCLET_HELPER_SESSION"))
	must(t, err)
	_ = l.Drive(context.Background())
	select {}
}

func TestTurnKill9(t *testing.T) {
	dsn := newDB(t)
	ctx := t.Context()
	for _, c := range []struct {
		tool  string
		rerun bool
	}{{"safe_tool", true}, {"unsafe_tool", false}} {
		t.Run(c.tool, func(t *testing.T) {
			dir, session := t.TempDir(), "turn-kill-"+c.tool
			e := newEngine(t, dsn, "parent", fastLimits())
			e.Tools = turnRegistry(dir, false)
			m := &toolModel{step: oneRound(callJSON("c1", c.tool, "{}"))}
			e.Model = m
			must(t, e.CreateSession(ctx, session))
			id, err := e.Submit(ctx, session, "r", TurnKind, "go")
			must(t, err)
			cmd := exec.Command(os.Args[0], "-test.run=^TestTurnHelperProcess$")
			cmd.Env = append(os.Environ(), "ARCLET_TURN_HELPER=1", "ARCLET_HELPER_DIR="+dir, "ARCLET_HELPER_TOOL="+c.tool,
				"ARCLET_HELPER_DSN="+dsn, "ARCLET_HELPER_SESSION="+session)
			out, _ := os.Create(filepath.Join(dir, "child.log"))
			cmd.Stdout, cmd.Stderr = out, out
			must(t, cmd.Start())
			waitFor(t, "tool start in the child", 20*time.Second, func() bool { return exists(dir, "started") })
			must(t, cmd.Process.Kill()) // SIGKILL mid-tool
			cmd.Wait()
			var l *Lease
			waitFor(t, "lease expiry", 10*time.Second, func() bool {
				l, err = e.Acquire(ctx, session)
				return !errIs(err, ErrLeaseHeld)
			})
			must(t, err)
			must(t, l.Drive(ctx))
			keys := lines(dir, c.tool+".log")
			child := q[int64](t, e, `SELECT id FROM arclet_core.task WHERE parent_id=$1`, id)
			wantEq(t, "child attempts", attempts(t, e, child), "interrupted,done")
			want := `"ok"`
			if c.rerun {
				wantEq(t, "invocations", len(keys), 2)
				wantEq(t, "same operation key", keys[1], keys[0])
			} else {
				wantEq(t, "invocations", len(keys), 1)
				want = interruptedJSON
			}
			wantJSON(t, e, id, fmt.Sprintf(`{"text":%q}`, "c1="+want))
			wantEq(t, "model steps in the recovering gateway", m.requests(), 1)
			wantEq(t, "one answer entry", q[int](t, e, `SELECT count(*)::int FROM arclet_core.entry WHERE task_id=$1 AND kind='answer'`, id), 1)
		})
	}
}

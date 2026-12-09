package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/openai"
	"github.com/NevrLabs/arclet/internal/secrets"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/jackc/pgx/v5"
)

const (
	stepIntro = "Looking 🌈. "
	stepDraft = "Found 🌈"
	stepFinal = stepDraft + " in the fixture."
)

func stepMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func stepWait(t *testing.T, description string, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ready() {
			return
		}
	}
	t.Fatal("timed out waiting for " + description)
}

// Real provider wire, gateway, PostgreSQL and ACP/TUI client paths. Only the
// model and a counted, effect-free tool are fixtures.
func stepGateway(ctx context.Context, dsn, endpoint, invocations string) error {
	lim := engine.DefaultLimits
	lim.LeaseTTL = 2 * time.Second
	pool, err := engine.Connect(ctx, dsn, lim)
	if err != nil {
		return err
	}
	defer pool.Close()
	e := &engine.Engine{Pool: pool, Runtime: newID(), Lim: lim,
		Model: openai.Client{Endpoint: endpoint, Model: "fixture"}, Tools: map[string]engine.Tool{
			"lookup": {Version: 1, Replay: "safe", Schema: json.RawMessage(`{"type":"object"}`),
				Run: func(_ context.Context, args json.RawMessage, key string) (any, error) {
					if string(args) != "{}" {
						return nil, fmt.Errorf("unexpected fixture tool arguments")
					}
					f, err := os.OpenFile(invocations, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
					if err != nil {
						return nil, err
					}
					defer f.Close()
					if _, err := fmt.Fprintln(f, key); err != nil {
						return nil, err
					}
					return "durable result", nil
				}},
		}}
	return serve(ctx, e)
}

func TestReviewStepGatewayProcess(t *testing.T) {
	if os.Getenv("ARCLET_REVIEW_STEP_CHILD") != "1" {
		t.Skip("SIGKILL fixture only")
	}
	stepMust(t, stepGateway(t.Context(), os.Getenv("ARCLET_TEST_DSN"), os.Getenv("ARCLET_ENDPOINT"), os.Getenv("ARCLET_REVIEW_STEP_INVOCATIONS")))
}

type stepFixture struct {
	*testing.T
	dsn, endpoint, invocations string
	db                         *pgx.Conn
	ctx                        context.Context
	client                     *http.Client
	intro, answer              chan struct{}
	calls, continuations       atomic.Int32
}

func newStepFixture(t *testing.T, showIntro, retry bool) *stepFixture {
	t.Helper()
	adminDSN := os.Getenv("ARCLET_TEST_DSN")
	if adminDSN == "" {
		t.Skip("requires disposable PostgreSQL via ARCLET_TEST_DSN")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	admin, err := pgx.Connect(ctx, adminDSN)
	stepMust(t, err)
	name := "step_" + newID()
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	stepMust(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		defer admin.Close(ctx)
		_, err := admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		if err != nil {
			t.Error(err)
		}
	})
	dsn, err := engine.WithDatabase(adminDSN, name)
	stepMust(t, err)
	pool, err := engine.Connect(ctx, dsn, engine.DefaultLimits)
	stepMust(t, err)
	_, err = engine.Migrate(ctx, pool, false, nil)
	pool.Close()
	stepMust(t, err)
	db, err := pgx.Connect(ctx, dsn)
	stepMust(t, err)
	t.Cleanup(func() { db.Close(context.Background()) })
	home, err := os.MkdirTemp("", "astep-")
	stepMust(t, err)
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("ARCLET_HOME", home)
	stepMust(t, secrets.InitKey(home))
	t.Setenv("ARCLET_SKILL", "")
	f := &stepFixture{T: t, dsn: dsn, db: db, ctx: ctx, invocations: filepath.Join(home, "calls"),
		intro: make(chan struct{}), answer: make(chan struct{})}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		var req struct {
			Messages []struct {
				Role, Content string
				ToolCallID    string `json:"tool_call_id"`
			}
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			w.WriteHeader(400)
			return
		}
		m := req.Messages
		const toolDelta = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_lookup","type":"function","function":{"name":"lookup","arguments":"{}"}}]}}]}`
		frame := func(text string) {
			b, _ := json.Marshal(text)
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s}}]}\n\n", b)
			w.(http.Flusher).Flush()
		}
		wait := func(release <-chan struct{}) bool {
			select {
			case <-release:
				return true
			case <-r.Context().Done():
			case <-ctx.Done():
			}
			return false
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case len(m) == 1 && m[0].Role == "user" && m[0].Content == "lookup fixture":
			if showIntro {
				frame(stepIntro)
				if !wait(f.intro) {
					return
				}
			}
			fmt.Fprint(w, toolDelta+"\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
		case len(m) == 3 && m[1].Role == "assistant" && m[2].Role == "tool" &&
			m[2].ToolCallID == "call_lookup" && m[2].Content == `"durable result"`:
			text, suffix := stepDraft, " in the fixture."
			if f.continuations.Add(1) == 2 && retry {
				text, suffix = "Retry draft", " becomes committed."
			}
			frame(text)
			if !wait(f.answer) {
				return
			}
			frame(suffix)
		default:
			w.WriteHeader(400)
			return
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(provider.Close)
	f.endpoint = provider.URL
	// gatewayClient expects a socket path. Build its client after the server binds.
	return f
}

func (f *stepFixture) start(process bool) *exec.Cmd {
	f.Helper()
	var cmd *exec.Cmd
	if process {
		cmd = exec.CommandContext(f.ctx, os.Args[0], "-test.run=^TestReviewStepGatewayProcess$")
		cmd.Env = []string{"ARCLET_HOME=" + os.Getenv("ARCLET_HOME"), "ARCLET_REVIEW_STEP_CHILD=1",
			"ARCLET_TEST_DSN=" + f.dsn, "ARCLET_ENDPOINT=" + f.endpoint, "ARCLET_REVIEW_STEP_INVOCATIONS=" + f.invocations}
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		stepMust(f.T, cmd.Start())
		f.Cleanup(func() {
			if cmd.ProcessState == nil {
				cmd.Process.Kill()
				cmd.Wait()
			}
		})
	} else {
		ctx, cancel := context.WithCancel(f.ctx)
		done := make(chan error, 1)
		go func() { done <- stepGateway(ctx, f.dsn, f.endpoint, f.invocations) }()
		f.Cleanup(func() {
			cancel()
			if err := <-done; err != nil {
				f.Error(err)
			}
		})
	}
	var err error
	f.client, err = gatewayClient()
	stepMust(f.T, err)
	f.Cleanup(f.client.CloseIdleConnections)
	stepWait(f.T, "gateway socket", func() bool {
		var sessions []string
		return exchange(f.ctx, f.client, http.MethodGet, "http://arclet/sessions", nil, &sessions) == nil
	})
	return cmd
}

func (f *stepFixture) live(session, request, cursor string) liveTurn {
	f.Helper()
	var live liveTurn
	stepMust(f.T, exchange(f.ctx, f.client, http.MethodGet, "http://arclet/session/"+session+"/"+request+"/live"+cursor, nil, &live))
	return live
}

func (f *stepFixture) admission(session string) (string, int64) {
	f.Helper()
	rows, err := f.db.Query(f.ctx, `SELECT request_id, task_id FROM arclet_core.submission WHERE session_id=$1`, session)
	stepMust(f.T, err)
	var request string
	var task int64
	_, err = pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (bool, error) {
		return true, row.Scan(&request, &task)
	})
	stepMust(f.T, err)
	return request, task
}

func (f *stepFixture) committedTool(session, request string, task int64, answers int) {
	f.Helper()
	if req, id := f.admission(session); req != request || id != task {
		f.Fatalf("original admission changed: %s/%d, want %s/%d", req, id, request, task)
	}
	var intents, attempts, committed int
	var opKey string
	stepMust(f.T, f.db.QueryRow(f.ctx, `SELECT count(*), coalesce(min(i.op_key), '')
		FROM arclet_core.intent i JOIN arclet_core.task c ON c.id=i.task_id
		WHERE c.parent_id=$1 AND c.state='done' AND c.result='"durable result"'::jsonb`, task).Scan(&intents, &opKey))
	stepMust(f.T, f.db.QueryRow(f.ctx, `SELECT count(*) FROM arclet_core.attempt a
		JOIN arclet_core.task c ON c.id=a.task_id WHERE c.parent_id=$1`, task).Scan(&attempts))
	stepMust(f.T, f.db.QueryRow(f.ctx, `SELECT count(*) FROM arclet_core.entry WHERE task_id=$1 AND kind='answer'`, task).Scan(&committed))
	calls, err := os.ReadFile(f.invocations)
	stepMust(f.T, err)
	if intents != 1 || attempts != 1 || committed != answers || string(calls) != opKey+"\n" || !strings.HasPrefix(opKey, session+":") {
		f.Fatalf("tool intents=%d attempts=%d invocations=%q key=%q answer entries=%d (want %d)", intents, attempts, calls, opKey, committed, answers)
	}
}

func stepPrompt(p *acpPeer, session string) {
	p.write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/prompt", "params": map[string]any{
		"sessionId": session, "prompt": []map[string]string{{"type": "text", "text": "lookup fixture"}}}})
}

func stepFrame(t *testing.T, p *acpPeer) []byte {
	t.Helper()
	for {
		line, err := p.recv.ReadBytes('\n')
		stepMust(t, err)
		if !bytes.Contains(line, []byte(`"sessionUpdate":"usage_update"`)) {
			return line
		}
	}
}

func stepTerminal(t *testing.T, reply []byte, state, request string) {
	t.Helper()
	if !bytes.Contains(reply, []byte(`"stopReason":"`+state+`"`)) || !bytes.Contains(reply, []byte(`"requestId":"`+request+`"`)) {
		t.Fatalf("terminal response for %s: %s", request, reply)
	}
}

func TestReviewStepDisplay(t *testing.T) {
	t.Run("ACP", func(t *testing.T) {
		f := newStepFixture(t, true, false)
		f.start(false)
		p, session := startACP(t, f.ctx, f.client)
		stepPrompt(p, session)
		first := stepFrame(t, p)
		if !bytes.Contains(first, []byte(stepIntro)) {
			t.Fatalf("expected first-step checkpoint before tool calls: %s", first)
		}
		request, task := f.admission(session)
		if got := f.live(session, request, "?attempt=1&offset=8"); got.Text != "🌈. " {
			t.Fatalf("Unicode code-point paging: got %+v", got)
		}
		close(f.intro)
		second := stepFrame(t, p)
		f.committedTool(session, request, task, 0)
		close(f.answer)
		frames := textFrames(p.until(3))
		stepTerminal(t, frames[0], "end_turn", request)
		f.committedTool(session, request, task, 1)
		if !bytes.Contains(second, []byte(stepDraft)) || !bytes.Contains(second, []byte(`"sessionUpdate":"agent_message_chunk"`)) {
			t.Fatalf("normal model step advance must emit later provisional text, not a retry: %s", second)
		}
		if len(frames) != 2 || !bytes.Contains(frames[1], []byte(" in the fixture.")) {
			t.Fatalf("expected only unseen suffix before end_turn: %q", frames)
		}
	})
	t.Run("TUI", func(t *testing.T) {
		f := newStepFixture(t, true, false)
		f.start(false)
		const session = "step-tui"
		base := "http://arclet/session/" + session
		m := &tuiModel{ctx: f.ctx, client: f.client, base: base, session: session}
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("lookup fixture")})
		_, send := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		_, poll := m.Update(send())
		request, task := f.admission(session)
		stepWait(t, "first step text", func() bool { return f.live(session, request, "").Text == stepIntro })
		_, poll = m.Update(poll())
		if !strings.Contains(m.View(), stepIntro) {
			t.Fatal(m.View())
		}
		close(f.intro)
		stepWait(t, "later step text", func() bool { return f.live(session, request, "").Text == stepDraft })
		f.committedTool(session, request, task, 0)
		// The first attempt mismatch may only discover the new attempt, not
		// return its text; the next actual polling command must render it.
		_, poll = m.Update(poll())
		_, poll = m.Update(poll())
		provisional := m.View()
		close(f.answer)
		stepWait(t, "committed reply", func() bool { return f.live(session, request, "").State == "done" })
		m.Update(poll())
		f.committedTool(session, request, task, 1)
		if !strings.Contains(provisional, stepDraft) || strings.Contains(provisional, "retried") || strings.Contains(provisional, stepIntro) {
			t.Errorf("normal step advance must show the current draft, not a retry: %s", provisional)
		}
		if view := m.View(); !strings.Contains(view, stepFinal) || strings.Contains(view, stepIntro) || m.busy {
			t.Errorf("terminal view did not replace provisional output: %s", view)
		}
	})
}

func TestReviewStepRecovery(t *testing.T) {
	for _, mode := range []string{"Stop", "SIGKILL"} {
		t.Run(mode, func(t *testing.T) {
			kill := mode == "SIGKILL"
			f := newStepFixture(t, false, kill)
			child := f.start(kill)
			p, session := startACP(t, f.ctx, f.client)
			stepPrompt(p, session)
			first := stepFrame(t, p)
			if !bytes.Contains(first, []byte(stepDraft)) {
				t.Fatalf("expected later-step text before %s: %s", mode, first)
			}
			request, task := f.admission(session)
			f.committedTool(session, request, task, 0)
			if !kill {
				p.write(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]string{"sessionId": session}})
				frames := textFrames(p.until(3))
				stepTerminal(t, frames[0], "cancelled", request)
				close(f.answer)
				if live := f.live(session, request, ""); live.State != "cancelled" || live.Text != "" || len(frames) != 1 {
					t.Fatalf("Stop published a reply: %+v %q", live, frames)
				}
				f.committedTool(session, request, task, 0)
				return
			}
			stepMust(t, child.Process.Kill())
			if err, ok := child.Wait().(*exec.ExitError); !ok || err.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("expected SIGKILL of owned gateway: %v", err)
			}
			f.committedTool(session, request, task, 0)
			f.start(false)
			stepWait(t, "recovered attempt's committed draft", func() bool { return f.live(session, request, "").Text == "Retry draft" })
			notice := stepFrame(t, p)
			close(f.answer)
			frames := textFrames(p.until(3))
			stepTerminal(t, frames[0], "end_turn", request)
			f.committedTool(session, request, task, 1)
			if f.calls.Load() != 3 || f.continuations.Load() != 2 {
				t.Fatalf("model did not resume directly after committed tool result: %d calls, %d continuations", f.calls.Load(), f.continuations.Load())
			}
			var interrupted int
			stepMust(t, f.db.QueryRow(f.ctx, `SELECT count(*) FROM arclet_core.attempt WHERE task_id=$1 AND state='interrupted'`, task).Scan(&interrupted))
			if interrupted != 1 || !bytes.Contains(notice, []byte("Arclet retried the turn")) || len(frames) != 3 ||
				!bytes.Contains(frames[1], []byte("Committed reply replaces")) || !bytes.Contains(frames[2], []byte("Retry draft becomes committed.")) {
				t.Fatalf("expected one same-step retry notice, no retried draft until canonical replacement: interrupted=%d, notice=%s, frames=%q", interrupted, notice, frames)
			}
		})
	}
}

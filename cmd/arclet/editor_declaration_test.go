package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
)

const declarationName = "orchestrator_capabilities"

type declarationRequest struct {
	openedAt time.Time

	Messages []struct {
		Role       string
		Content    string
		ToolCallID string `json:"tool_call_id"`
	}
	Tools []struct {
		Type     string
		Function struct {
			Name        string
			Description string
			Parameters  map[string]any
		}
	}
}

type declarationCalls struct{ io.Reader }

func (declarationCalls) Close() error { return nil }
func (declarationCalls) ToolCalls() json.RawMessage {
	return json.RawMessage(`[{"id":"reserved","type":"function","function":{"name":"orchestrator_capabilities","arguments":"{}"}},` +
		`{"id":"sibling","type":"function","function":{"name":"ordinary","arguments":"{\"control\":true}"}}]`)
}

// This query follows claimEditor and precedes construction of the model
// request. The tracer pauses only the first note lookup for this fixture root.
type declarationRevokeBarrier struct {
	entered, release chan struct{}
	once             sync.Once
}

func (b *declarationRevokeBarrier) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.Contains(q.SQL, "result ? 'note'") && len(q.Args) == 3 && q.Args[0] == "revoked" {
		b.once.Do(func() {
			close(b.entered)
			select {
			case <-b.release:
			case <-ctx.Done():
			}
		})
	}
	return ctx
}

func (*declarationRevokeBarrier) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func TestEditorDeclarationHTTP(t *testing.T) {
	// 110s headroom: under the start-only relay the confirmed root's child
	// legitimately waits out the admission deadline (30s) because this
	// fixture never services the handed-off call; that consumes the shared
	// budget before the unconfirmed subtest's own 30s window. Serviced-relay
	// scenarios belong to the start-disposition orders fixture.
	ctx, cancel := context.WithTimeout(t.Context(), 110*time.Second)
	defer cancel()
	barrier := &declarationRevokeBarrier{entered: make(chan struct{}), release: make(chan struct{})}
	unblock := sync.OnceFunc(func() { close(barrier.release) })
	defer unblock()
	base, err := engine.Connect(ctx, doctorTestDB(t, true), engine.DefaultLimits)
	stepMust(t, err)
	cfg := base.Config()
	base.Close()
	cfg.ConnConfig.Tracer = barrier
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	stepMust(t, err)
	t.Cleanup(pool.Close)

	const ordinarySchema = `{"type":"object","properties":{"control":{"type":"boolean"}}}`
	requests := make(chan declarationRequest, 16)
	var ordinaryRuns atomic.Int32
	e := &engine.Engine{Pool: pool, Runtime: "declaration-fixture", Lim: engine.DefaultLimits,
		Tools: map[string]engine.Tool{"ordinary": {
			Version: 1, Replay: "safe", Description: "Ordinary fixture", Schema: json.RawMessage(ordinarySchema),
			Run: func(_ context.Context, args json.RawMessage, _ string) (any, error) {
				var value map[string]bool
				if json.Unmarshal(args, &value) != nil || !reflect.DeepEqual(value, map[string]bool{"control": true}) {
					t.Error("ordinary sibling arguments changed")
				}
				ordinaryRuns.Add(1)
				return "ordinary result", nil
			},
		}},
		Model: modelOpener(func(ctx context.Context, input json.RawMessage) (io.ReadCloser, error) {
			var req declarationRequest
			if err := json.Unmarshal(input, &req); err != nil {
				return nil, err
			}
			req.openedAt = time.Now()
			select {
			case requests <- req:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if len(req.Messages) > 0 && req.Messages[len(req.Messages)-1].Role == "tool" {
				return io.NopCloser(strings.NewReader("declaration fixture answer")), nil
			}
			return declarationCalls{strings.NewReader("")}, nil
		}),
	}
	t.Setenv("ARCLET_HOME", doctorHome(t))
	stepMust(t, secrets.InitKey(os.Getenv("ARCLET_HOME")))
	t.Setenv("ARCLET_SKILL", "")
	done := make(chan error, 1)
	go func() { done <- serve(ctx, e) }()
	t.Cleanup(func() {
		cancel()
		stepMust(t, <-done)
		if len(e.Tools) != 5 || e.Tools["ordinary"].Run == nil || e.Tools[declarationName].Run != nil {
			t.Error("declaration changed the runnable registry")
		}
	})
	path, err := socketPath(false)
	stepMust(t, err)
	stepWait(t, "declaration fixture socket", func() bool {
		c, err := net.Dial("unix", path)
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	})
	client, err := gatewayClient()
	stepMust(t, err)
	t.Cleanup(client.CloseIdleConnections)

	const token = "0123456789abcdef0123456789abcdef" // synthetic header
	call := func(t *testing.T, method, path, body, header string, status int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, "http://arclet"+path, strings.NewReader(body))
		stepMust(t, err)
		if header != "" {
			req.Header.Set(editorTokenHeader, header)
		}
		res, err := client.Do(req)
		stepMust(t, err)
		defer res.Body.Close()
		if res.StatusCode != status {
			t.Fatalf("%s %s: HTTP %d, want %d", method, path, res.StatusCode, status)
		}
		b, err := io.ReadAll(res.Body)
		stepMust(t, err)
		return b
	}
	admit := func(t *testing.T, session, request, header string) int64 {
		t.Helper()
		body, err := json.Marshal(turn{Request: request, Prompt: request})
		stepMust(t, err)
		var ack struct {
			turn
			EditorAccepted *bool `json:"editorAccepted"`
		}
		stepMust(t, json.Unmarshal(call(t, "POST", "/session/"+session, string(body), header, 202), &ack))
		if ack.Request != request || ack.State != "accepted" || (ack.EditorAccepted != nil) != (header != "") ||
			(ack.EditorAccepted != nil && !*ack.EditorAccepted) {
			t.Fatal("unexpected exact-admission acknowledgment")
		}
		var root int64
		stepMust(t, pool.QueryRow(ctx, `SELECT task_id FROM arclet_core.submission WHERE session_id=$1 AND request_id=$2`, session, request).Scan(&root))
		return root
	}
	poll := func(t *testing.T, method, session, request string) {
		t.Helper()
		var fields map[string]json.RawMessage
		stepMust(t, json.Unmarshal(call(t, method, "/session/"+session+"/"+request+"/live", "", token, 200), &fields))
		for key := range fields {
			switch key {
			case "request", "prompt", "state", "text", "error", "step", "attempt", "retried":
			default:
				t.Fatalf("unexpected /live field %q", key)
			}
		}
		if string(fields["request"]) != `"`+request+`"` {
			t.Fatal("live reply changed the request identity")
		}
	}
	check := func(t *testing.T, root int64, prompt string, declare bool, notBefore time.Time) {
		t.Helper()
		var schema map[string]any
		stepMust(t, json.Unmarshal([]byte(ordinarySchema), &schema))
		for n := range 2 {
			var req declarationRequest
			select {
			case req = <-requests:
			case <-ctx.Done():
				t.Fatalf("%s: missing model request %d", prompt, n+1)
			}
			if n == 0 && req.openedAt.Before(notBefore) {
				t.Error("model opened before the unconfirmed entry could expire")
			}
			var lastPrompt string
			replies := make(map[string]string)
			for _, m := range req.Messages {
				switch m.Role {
				case "user":
					lastPrompt = m.Content
				case "tool":
					if _, exists := replies[m.ToolCallID]; exists {
						t.Error("duplicate paired tool reply")
					}
					var result any
					stepMust(t, json.Unmarshal([]byte(m.Content), &result))
					b, err := json.Marshal(result)
					stepMust(t, err)
					replies[m.ToolCallID] = string(b)
				}
			}
			if lastPrompt != prompt {
				t.Fatalf("model reached prompt %q, want %q", lastPrompt, prompt)
			}
			wantReplies := map[string]string{
				"reserved": `{"error":"tool not offered"}`, "sibling": `"ordinary result"`,
			}
			if declare { // The eligible reserved child records its fixed intent and settles known-not-started.
				wantReplies["reserved"] = `{"error":"editor tool not started"}`
			}
			if n == 0 && len(replies) != 0 || n == 1 && !reflect.DeepEqual(replies, wantReplies) {
				t.Error("wrong paired refusal or ordinary sibling reply")
			}
			var ordinary, editor int
			sessionTools := map[string]int{}
			for _, tool := range req.Tools {
				if tool.Type != "function" {
					t.Errorf("model request %d contained a non-function declaration", n+1)
				}
				switch tool.Function.Name {
				case "ordinary":
					ordinary++
					if tool.Function.Description != "Ordinary fixture" || !reflect.DeepEqual(tool.Function.Parameters, schema) {
						t.Error("ordinary declaration changed")
					}
				case "session_start", "session_send", "session_read":
					sessionTools[tool.Function.Name]++
				case "update_plan":
					// The built-in plan tool is always offered; not this subject.
				case declarationName:
					editor++
					if tool.Function.Description == "" || !reflect.DeepEqual(tool.Function.Parameters, map[string]any{
						"type": "object", "properties": map[string]any{}, "additionalProperties": false,
					}) {
						t.Error("reserved declaration is not a fixed empty object schema")
					}
				default:
					t.Errorf("unexpected declaration name %q", tool.Function.Name)
				}
			}
			if sessionTools["session_start"] != 1 || sessionTools["session_send"] != 1 || sessionTools["session_read"] != 1 {
				t.Errorf("session declarations = %v, want one of each", sessionTools)
			}
			wantEditor := 0
			if n == 0 && declare {
				wantEditor = 1
			}
			if ordinary != 1 || editor != wantEditor {
				t.Errorf("%s model request %d: declarations ordinary=%d reserved=%d; want ordinary=1 reserved=%d", prompt, n+1, ordinary, editor, wantEditor)
			}
		}
		stepWait(t, "root answer committed", func() bool {
			var answered bool
			stepMust(t, pool.QueryRow(ctx, `SELECT state='done' AND coalesce(result->>'text'='declaration fixture answer',false)
				FROM arclet_core.task WHERE id=$1`, root).Scan(&answered))
			return answered
		})
		var ordinaryOffer, editorOffer bool
		var children, intents, ordinaryIntent int
		stepMust(t, pool.QueryRow(ctx, `SELECT coalesce(checkpoint->'offered' ? 'ordinary',false),
			coalesce(checkpoint->'offered' ? $2::text,false),
			(SELECT count(*) FROM arclet_core.task WHERE parent_id=$1),
			(SELECT count(*) FROM arclet_core.intent i JOIN arclet_core.task c ON c.id=i.task_id WHERE c.parent_id=$1),
			(SELECT count(*) FROM arclet_core.intent i JOIN arclet_core.task c ON c.id=i.task_id
			 WHERE c.parent_id=$1 AND c.input->>'tool'='ordinary' AND i.tool='ordinary')
			FROM arclet_core.task WHERE id=$1`, root, declarationName).Scan(&ordinaryOffer, &editorOffer, &children, &intents, &ordinaryIntent))
		wantChildren := 1
		if declare {
			wantChildren++ // One inert reserved child.
		}
		wantIntents := 1 // The ordinary sibling's own intent.
		if declare {
			wantIntents++ // The eligible reserved child records exactly one fixed intent.
		}
		if !ordinaryOffer || editorOffer || children != wantChildren || intents != wantIntents || ordinaryIntent != 1 {
			t.Error("unexpected child count or authority outside the ordinary sibling")
		}
	}

	t.Run("adjacent_plain_and_confirmed", func(t *testing.T) {
		// Queue both before the worker can pick. The adjacent holder is already
		// confirmed when the plain root opens on the same engine/lease.
		const session = "adjacent"
		stepMust(t, e.CreateSession(ctx, session))
		lease, err := e.Acquire(ctx, session)
		stepMust(t, err)
		defer lease.Release(ctx)
		plain := admit(t, session, "plain", "")
		owned := admit(t, session, "confirmed", token)
		poll(t, "POST", session, "confirmed")
		stepMust(t, lease.Release(ctx))
		check(t, plain, "plain", false, time.Time{})
		check(t, owned, "confirmed", true, time.Time{})
	})
	t.Run("revoke_after_claim", func(t *testing.T) {
		defer unblock()
		root := admit(t, "revoked", "revoked", token)
		poll(t, "POST", "revoked", "revoked")
		select {
		case <-barrier.entered:
		case <-ctx.Done():
			t.Fatal("root did not reach the post-claim barrier")
		}
		call(t, "POST", "/session/revoked/revoked/editor/revoke", "", token, 204)
		call(t, "POST", "/session/revoked/revoked/live", "", token, 404)
		unblock()
		check(t, root, "revoked", false, time.Time{})
	})
	t.Run("committed_without_confirmation", func(t *testing.T) {
		notBefore := time.Now().Add(editorAdmissionWindow)
		root := admit(t, "unconfirmed", "unconfirmed", token)
		stepWait(t, "unconfirmed first pick", func() bool {
			var running bool
			stepMust(t, pool.QueryRow(ctx, `SELECT state='running' FROM arclet_core.task WHERE id=$1`, root).Scan(&running))
			return running
		})
		poll(t, "GET", "unconfirmed", "unconfirmed")
		// No holder POST, revoke, or deadline adjustment. The real entry
		// expires, then the original root is allowed to open as an ordinary turn.
		check(t, root, "unconfirmed", false, notBefore)
	})
	if got := ordinaryRuns.Load(); got != 4 {
		t.Errorf("ordinary sibling ran %d times, want 4", got)
	}
	var reservedIntents int
	stepMust(t, pool.QueryRow(ctx, `SELECT count(*) FROM arclet_core.intent WHERE tool=$1`, declarationName).Scan(&reservedIntents))
	if reservedIntents != 1 || len(requests) != 0 { // Only the confirmed root's child is eligible for an intent.
		t.Error("unexpected reserved intent or extra model request")
	}
}

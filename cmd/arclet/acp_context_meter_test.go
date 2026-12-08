package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
)

// The real ACP chain must meter the compaction receipt before the prompt result.
func TestACPContextMeterCompaction(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	dsn := registryDB(t)
	pool, err := engine.Connect(ctx, dsn, engine.DefaultLimits)
	stepMust(t, err)
	defer pool.Close()
	stepMust(t, secrets.InitKey(os.Getenv("ARCLET_HOME")))

	posts := make(chan string, 8)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		posts <- string(body)
		var req struct {
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if json.Unmarshal(body, &req) != nil || len(req.Messages) == 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		answer := "committed reply"
		if strings.Contains(string(body), "Summarize facts, decisions and unresolved work") {
			answer = "fixture summary"
		}
		encoded, _ := json.Marshal(answer)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s},\"finish_reason\":\"stop\"}]}\n\n", encoded)
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer provider.Close()
	for _, name := range []string{"ARCLET_MODELS", "ARCLET_MODEL_INPUT_PROFILE"} {
		t.Setenv(name, "")
		stepMust(t, os.Unsetenv(name))
	}
	t.Setenv("ARCLET_ENDPOINT", provider.URL)
	t.Setenv("ARCLET_MODEL", "fixture")
	t.Setenv("ARCLET_CONTEXT_TOKENS", "8192")
	t.Setenv("ARCLET_PROVIDER_SECRET", "")

	serveCtx, stopServe := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- run(serveCtx, []string{"serve"}, nil, io.Discard) }()
	defer func() {
		stopServe()
		stepMust(t, <-done)
	}()
	client, err := gatewayClient()
	stepMust(t, err)
	defer client.CloseIdleConnections()
	stepWait(t, "context-meter gateway startup", func() bool {
		return exchange(ctx, client, http.MethodGet, "http://arclet/sessions", nil, new([]string)) == nil
	})

	p := startPeer(t, ctx, client)
	p.write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]string{"cwd": "/"}})
	opened := p.until(2)
	var newRes struct {
		Result struct{ SessionID string }
	}
	stepMust(t, json.Unmarshal(opened[0], &newRes))
	session := newRes.Result.SessionID
	if !validID(session) {
		t.Fatalf("invalid ACP session %q", session)
	}

	// Imported history is independent SQL input to the production compaction path.
	_, err = pool.Exec(ctx, `INSERT INTO arclet_core.hermes_session(session_id,source_id,title,started_at,end_reason)
		VALUES ($1,$1,'fixture',0,'done')`, session)
	stepMust(t, err)
	for i := 0; i < 12; i++ {
		prompt := strings.Repeat("x", 550)
		if i == 0 {
			prompt = "oldest fixture " + strings.Repeat("x", 3000)
		}
		_, err = pool.Exec(ctx, `INSERT INTO arclet_core.hermes_message VALUES
			($1,$2,'user',$3,0,true),($1,$4,'assistant','archive answer',0,true)`, session, 2*i+1, prompt, 2*i+2)
		stepMust(t, err)
	}

	p.write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/prompt", "params": map[string]any{
		"sessionId": session, "prompt": []map[string]string{{"type": "text", "text": "compact fixture"}}}})
	frames := p.until(3)
	if !strings.Contains(string(frames[0]), `"stopReason":"end_turn"`) {
		t.Fatalf("compaction prompt did not end normally: %s", frames[0])
	}

	var compacted, committed int
	stepMust(t, pool.QueryRow(ctx, `SELECT count(*) FROM arclet_core.context_event
		WHERE session_id=$1 AND disposition='compacted'`, session).Scan(&compacted))
	stepMust(t, pool.QueryRow(ctx, `SELECT count(*) FROM arclet_core.task
		WHERE session_id=$1 AND kind='turn' AND parent_id IS NULL AND state='done' AND result->>'text'='committed reply'`, session).Scan(&committed))
	if compacted != 1 || committed != 1 {
		t.Fatalf("fixture control: compacted rows=%d committed normal replies=%d", compacted, committed)
	}
	var receiptUsed, receiptSize int
	stepMust(t, pool.QueryRow(ctx, `SELECT e.after_estimate, (r.input#>>'{context_budget,tokens}')::int
		FROM arclet_core.context_event e JOIN arclet_core.task r ON r.id=e.root_task_id
		WHERE e.session_id=$1 AND e.disposition='compacted'`, session).Scan(&receiptUsed, &receiptSize))
	if receiptUsed <= 0 || receiptSize != 8192 {
		t.Fatalf("fixture control: invalid compaction receipt %d/%d", receiptUsed, receiptSize)
	}

	var captured []string
	for len(posts) != 0 {
		captured = append(captured, <-posts)
	}
	if len(captured) != 2 || !strings.Contains(captured[0], "Summarize facts, decisions and unresolved work") ||
		strings.Contains(captured[1], "Summarize facts, decisions and unresolved work") ||
		!strings.Contains(captured[1], "fixture summary") || !strings.Contains(captured[1], "compact fixture") {
		t.Fatalf("fixture control: unexpected loopback SSE requests %d", len(captured))
	}

	usageAt, replyAt := -1, -1
	var usageUsed, usageSize int64
	for i, frame := range frames[1:] {
		var n struct {
			Method string
			Params struct {
				SessionID string `json:"sessionId"`
				Update    struct {
					Kind    string                     `json:"sessionUpdate"`
					Used    *int64                     `json:"used"`
					Size    *int64                     `json:"size"`
					Cost    json.RawMessage            `json:"cost"`
					Meta    map[string]json.RawMessage `json:"_meta"`
					Content struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"update"`
			} `json:"params"`
		}
		if json.Unmarshal(frame, &n) != nil || n.Method != "session/update" || n.Params.SessionID != session {
			continue
		}
		if n.Params.Update.Kind == "agent_message_chunk" && strings.Contains(n.Params.Update.Content.Text, "committed reply") && replyAt < 0 {
			replyAt = i
		}
		if n.Params.Update.Kind != "usage_update" || n.Params.Update.Used == nil || n.Params.Update.Size == nil || len(n.Params.Update.Cost) != 0 {
			continue
		}
		var estimate bool
		var stage string
		var revision int64
		if json.Unmarshal(n.Params.Update.Meta["arclet.dev/contextEstimate"], &estimate) != nil || !estimate ||
			json.Unmarshal(n.Params.Update.Meta["arclet.dev/contextStage"], &stage) != nil || stage != "compacted" ||
			json.Unmarshal(n.Params.Update.Meta["arclet.dev/contextRevision"], &revision) != nil || revision != 1 {
			continue
		}
		if usageAt < 0 {
			usageAt, usageUsed, usageSize = i, *n.Params.Update.Used, *n.Params.Update.Size
		}
	}
	if usageAt < 0 {
		t.Fatalf("ACP context pressure: missing usage_update for committed compaction")
	}
	if replyAt < 0 || usageAt > replyAt {
		t.Fatalf("post-compaction usage_update ordering = usage %d reply %d", usageAt, replyAt)
	}
	if usageUsed != int64(receiptUsed) || usageSize != int64(receiptSize) {
		t.Fatalf("usage_update counters = %d/%d, want exact receipt %d/%d", usageUsed, usageSize, receiptUsed, receiptSize)
	}
}

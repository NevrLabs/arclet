package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
)

var projectionShape = "ghp_" + strings.Repeat("Ab1", 12)

const projectionValue = "sample/foo"
const projectionRefusal = "redaction_unavailable"

func TestModelRequestRedaction(t *testing.T) {
	for _, route := range []string{"default", "named", "named-responses"} {
		t.Run(route, func(t *testing.T) {
			responses := route == "named-responses"
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			dsn := registryDB(t)
			pool, err := engine.Connect(ctx, dsn, engine.DefaultLimits)
			stepMust(t, err)
			defer pool.Close()
			e := &engine.Engine{Pool: pool}
			auth := "synthetic-auth/" + route
			posts := make(chan string, 48)
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error("could not capture POST")
					return
				}
				post := string(body)
				posts <- post
				if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+auth {
					t.Error("wrong provider method or credential delegate")
					w.WriteHeader(401)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if responses {
					if r.URL.Path != "/responses" {
						t.Error("wrong Responses route")
					}
					fmt.Fprint(w, `data: {"type":"response.output_text.delta","delta":"fixture answer"}`+"\n\n")
					fmt.Fprint(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"fixture answer"}]}]}}`+"\n\n")
					return
				}
				var req struct {
					Messages []struct{ Content json.RawMessage }
				}
				if json.Unmarshal(body, &req) != nil || len(req.Messages) == 0 {
					t.Error("provider received malformed request")
					return
				}
				last := string(req.Messages[len(req.Messages)-1].Content)
				name, args := "", ""
				switch last {
				case `"read fixture"`:
					name, args = "read_file", `{"path":"sample\/foo"}`
				case `"delegate fixture"`:
					name, args = "session_start", `{"prompt":"child fixture"}`
				case `"run clean fixture"`:
					name, args = "run_tests", `{"name":"probe"}`
				}
				if name != "" {
					encoded, _ := json.Marshal(args)
					fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"fixture-call\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%s}}]}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n", name, encoded)
				} else {
					answer := "fixture answer"
					if last == `"child fixture"` {
						answer = `report-neutral other"<canary`
					}
					if strings.Contains(post, "Child session report") {
						answer = "report handled"
					}
					encoded, _ := json.Marshal(answer)
					fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s},\"finish_reason\":\"stop\"}]}\n\n", encoded)
				}
				fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer provider.Close()
			home := os.Getenv("ARCLET_HOME")
			stepMust(t, secrets.InitKey(home))
			key, err := secrets.ReadKey(home)
			stepMust(t, err)
			defer clear(key)
			origin, err := secrets.ParseProviderOrigin(provider.URL, true)
			stepMust(t, err)
			for name, value := range map[string]string{"auth": auth, "standby": projectionValue, "number": "12345678", "quote": `other"<canary`, "short": "tiny"} {
				stepMust(t, secrets.Set(ctx, pool, key, name, origin, []byte(value)))
			}
			t.Setenv("ARCLET_ALLOW_PLAINTEXT_SECRET", "1")
			if route != "default" {
				for _, name := range []string{"ARCLET_ENDPOINT", "ARCLET_MODEL", "ARCLET_PROVIDER_SECRET"} {
					t.Setenv(name, "")
					stepMust(t, os.Unsetenv(name))
				}
				wire := "openai-chat"
				if responses {
					wire = "openai-responses"
				}
				path := filepath.Join(home, "models.json")
				models := `{"id":"fixture","label":"Fixture","context_tokens":8192}`
				if responses {
					models += `,{"id":"text-choice","label":"Fixture Text","context_tokens":8192}`
				}
				catalog := fmt.Sprintf(`{"default":{"provider":"fixture","model":"fixture"},"providers":[{"id":"fixture","wire":%q,"base_url":%q,"secret_name":"auth","models":[%s]}]}`, wire, provider.URL, models)
				stepMust(t, os.WriteFile(path, []byte(catalog), 0600))
				t.Setenv("ARCLET_MODELS", path)
			} else {
				t.Setenv("ARCLET_CONTEXT_TOKENS", "8192")
				t.Setenv("ARCLET_MODEL", "fixture")
				t.Setenv("ARCLET_ENDPOINT", provider.URL)
				t.Setenv("ARCLET_PROVIDER_SECRET", "auth")
				profile, err := json.Marshal(engine.InputProfile{Version: 1, Endpoint: provider.URL, Model: "fixture", Wire: engine.ChatPartsWire, Image: true, TextFile: true})
				stepMust(t, err)
				t.Setenv("ARCLET_MODEL_INPUT_PROFILE", string(profile))
			}
			root := t.TempDir()
			t.Setenv("ARCLET_WORKSPACE", root)
			stepMust(t, os.Mkdir(filepath.Join(root, "sample"), 0700))
			stepMust(t, os.WriteFile(filepath.Join(root, projectionValue), []byte("file-neutral "+projectionValue+" "+projectionShape), 0600))
			if parent := os.Getenv("ARCLET_TEST_RUN_TESTS_CGROUP"); parent != "" {
				path := filepath.Join(home, "run-tests.json")
				config := fmt.Sprintf(`{"cgroup_parent":%q,"templates":{"probe":{"argv":["/usr/bin/dash","-c","printf clean-suite-ran"]}}}`, parent)
				stepMust(t, os.WriteFile(path, []byte(config), 0600))
				t.Setenv("ARCLET_RUN_TESTS", path)
			}
			requireRegistryCLI(t, "saved; applies at next start\n", registryConfig(t, root, filepath.Join(root, "mcp-trace"), "declaration-neutral "+projectionValue, ""), "add", "fixture")
			done := make(chan error, 1)
			gatewayCtx, stop := context.WithCancel(ctx)
			go func() { done <- run(gatewayCtx, []string{"serve"}, nil, io.Discard) }()
			stopGateway := func() {
				if stop != nil {
					stop()
					stop = nil
					stepMust(t, <-done)
				}
			}
			defer stopGateway()
			client, err := gatewayClient()
			stepMust(t, err)
			defer client.CloseIdleConnections()
			stepWait(t, "redaction gateway startup", func() bool {
				return exchange(ctx, client, http.MethodGet, "http://arclet/sessions", nil, new([]string)) == nil
			})
			drain := func() []string {
				var got []string
				for len(posts) != 0 {
					got = append(got, <-posts)
				}
				return got
			}
			send := func(t *testing.T, session, id, prompt string) turn {
				t.Helper()
				base := "http://arclet/session/" + session
				stepMust(t, exchange(ctx, client, http.MethodPost, base, &turn{Request: id, Prompt: prompt}, new(turn)))
				got, err := waitTurn(ctx, client, base, id)
				stepMust(t, err)
				return got
			}
			mask := func(t *testing.T, body string, want ...string) {
				t.Helper()
				if strings.Contains(body, projectionValue) || strings.Contains(body, projectionShape) || strings.Contains(body, auth) {
					t.Error("synthetic secret reached captured POST body")
				}
				for _, needle := range want {
					if !strings.Contains(body, needle) {
						t.Errorf("missing expected neutral canary or marker %q", needle)
					}
				}
			}
			freshResumedNative := func(t *testing.T) {
				got := send(t, "file", "first", "read fixture")
				body := drain()
				if got.Text != "fixture answer" || len(body) != 2 || !strings.Contains(body[1], "file-neutral") {
					t.Fatalf("setup: read_file did not reach the resumed POST (result %q, posts %d)", got.Error, len(body))
				}
				mask(t, body[0], "read fixture", "declaration-neutral [REDACTED:secret]")
				mask(t, body[1], "file-neutral [REDACTED:secret] [REDACTED:credential]", `"tool_call_id":"fixture-call"`, `"id":"fixture-call"`, `\"path\":\"[REDACTED:secret]\"`)
				var intact bool
				stepMust(t, pool.QueryRow(ctx, `SELECT (root.checkpoint->'offered') ? 'read_file'
					AND root.checkpoint #>> '{msgs,0,tool_calls,0,function,arguments}' = $1
					AND child.input #>> '{args,path}' = $2 AND strpos(child.result::text, $2) > 0
					FROM arclet_core.task root JOIN arclet_core.task child ON child.parent_id=root.id
					WHERE root.session_id='file' AND root.kind='turn' AND child.kind='tool'`, `{"path":"sample\/foo"}`, projectionValue).Scan(&intact))
				if !intact {
					t.Error("durable argument or offer was rewritten")
				}
				prompt := "history-neutral " + projectionValue
				send(t, "native", "first", prompt)
				drain()
				var storedPrompt string
				var storedHash []byte
				stepMust(t, pool.QueryRow(ctx, `SELECT task.input->>'prompt', submission.payload_hash
					FROM arclet_core.submission JOIN arclet_core.task ON task.id=submission.task_id
					WHERE submission.session_id='native' AND submission.request_id='first'`).Scan(&storedPrompt, &storedHash))
				identity, _ := json.Marshal(prompt)
				wantHash := sha256.Sum256(append([]byte("turn\x00"), identity...))
				if storedPrompt != prompt || !bytes.Equal(storedHash, wantHash[:]) {
					t.Error("projection changed the stored prompt or its admission identity")
				}
				send(t, "native", "second", "next fixture")
				if body := drain(); len(body) != 1 {
					t.Fatal("setup: no native-history POST")
				} else {
					mask(t, body[0], "history-neutral [REDACTED:secret]", "next fixture")
				}
			}
			if !responses {
				t.Run("fresh-resumed-native", freshResumedNative)
			}
			seed := func(session string, oldest string, n, padding int) {
				stepMust(t, e.CreateSession(ctx, session))
				_, err := pool.Exec(ctx, `INSERT INTO arclet_core.hermes_session(session_id,source_id,title,started_at,end_reason) VALUES ($1,$1,'fixture',0,'done')`, session)
				stepMust(t, err)
				for i := 0; i < n; i++ {
					prompt := strings.Repeat("x", padding)
					if i == 0 {
						prompt = oldest
					}
					_, err := pool.Exec(ctx, `INSERT INTO arclet_core.hermes_message VALUES ($1,$2,'user',$3,0,true),($1,$4,'assistant','archive answer',0,true)`, session, 2*i+1, prompt, 2*i+2)
					stepMust(t, err)
				}
			}
			t.Run("imported", func(t *testing.T) {
				seed("archive", "archive-neutral "+auth, 1, 0)
				got := send(t, "archive", "first", "after import")
				body := drain()
				if got.Text != "fixture answer" || len(body) != 1 {
					t.Fatal("setup: no imported-history POST")
				}
				mask(t, body[0], "archive-neutral [REDACTED:secret]", "archive answer", "after import")
			})
			t.Run("compaction", func(t *testing.T) {
				seed("compact", "oldest-neutral "+projectionValue+strings.Repeat("x", 3000), 12, 550)
				got := send(t, "compact", "first", "compact fixture")
				body := drain()
				if got.Text != "fixture answer" || len(body) != 2 || !strings.Contains(body[0], "Summarize facts, decisions") {
					t.Fatalf("setup: did not reach the summary and resumed POSTs (result %q, posts %d)", got.Error, len(body))
				}
				mask(t, body[0], "oldest-neutral [REDACTED:secret]")
				tx, err := pool.Begin(ctx)
				stepMust(t, err)
				defer tx.Rollback(ctx)
				rev, _, _, _, err := engine.ReadCompactedHistory(ctx, tx, "compact", nil)
				stepMust(t, err)
				if rev != 1 {
					t.Fatal("expected one verifiable compaction receipt")
				}
			})
			if responses {
				t.Run("web-text-only", func(t *testing.T) {
					const session = "web-responses"
					const settings = "/settings/" + session
					stepMust(t, e.CreateSession(ctx, session))
					browser := webGatewayBrowser(t, client)
					page := browser(http.MethodGet, settings, nil)
					if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `value="fixture:text-choice"`) {
						t.Fatal("TextOnly model is not available in web Settings")
					}
					selected := browser(http.MethodPost, settings, url.Values{"choice": {"fixture:text-choice"}})
					if selected.Code != http.StatusSeeOther || selected.Header().Get("Location") != settings {
						t.Fatalf("TextOnly model selection was not confirmed: HTTP %d", selected.Code)
					}
					page = browser(http.MethodGet, settings, nil)
					if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `value="fixture:text-choice" selected`) || len(drain()) != 0 {
						t.Fatal("TextOnly selection was not read back or settings caused a model call")
					}
					id, _ := webGatewaySend(t, browser, session, "web-neutral "+projectionValue)
					got, err := waitTurn(ctx, client, "http://arclet/session/"+session, id)
					stepMust(t, err)
					body := drain()
					if got.Text != "fixture answer" || len(body) != 1 || strings.Contains(body[0], `"tools":`) {
						t.Fatal("web turn did not complete with exactly one tool-free Responses request")
					}
					mask(t, body[0], `"model":"text-choice"`, "web-neutral [REDACTED:secret]")
				})
				t.Run("fresh-and-refused", func(t *testing.T) {
					got := send(t, "responses", "first", "responses-neutral "+projectionValue)
					body := drain()
					if got.Text != "fixture answer" || len(body) != 1 {
						t.Fatalf("setup: no completed Responses request (result %q, posts %d)", got.Error, len(body))
					}
					mask(t, body[0], `"input":`, "responses-neutral [REDACTED:secret]")

					_, err := pool.Exec(ctx, `UPDATE arclet_core.secrets SET sealed=set_byte(sealed,0,get_byte(sealed,0)#1) WHERE name='standby'`)
					stepMust(t, err)
					got = send(t, "responses", "second", "refusal fixture")
					if body := drain(); got.Error != projectionRefusal || len(body) != 0 {
						t.Errorf("missing Responses refusal: result %q, POSTs %d", got.Error, len(body))
					}
				})
				return
			}
			t.Run("parts", func(t *testing.T) {
				var raw bytes.Buffer
				stepMust(t, png.Encode(&raw, image.NewRGBA(image.Rect(0, 0, 1, 1))))
				data := base64.StdEncoding.EncodeToString(raw.Bytes())
				parts := fmt.Sprintf(`{"request":"first","parts_version":1,"parts":[{"type":"text","text":"caption-neutral %s"},{"type":"image","mimeType":"image/png","data":%q},{"type":"text_file","mimeType":"text/plain","text":"attachment-neutral %s"}]}`, projectionValue, data, projectionShape)
				base := "http://arclet/session/parts"
				err := exchangeEditor(ctx, client, http.MethodPost, base, json.RawMessage(parts), new(turn), "", 0)
				if route == "named" {
					if err == nil || len(drain()) != 0 {
						t.Fatal("named structured input reached the provider")
					}
					return
				}
				stepMust(t, err)
				got, err := waitTurn(ctx, client, base, "first")
				stepMust(t, err)
				body := drain()
				if got.Text != "fixture answer" || len(body) != 1 {
					t.Fatalf("setup: structured request did not reach provider (result %q)", got.Error)
				}
				mask(t, body[0], "caption-neutral [REDACTED:secret]", "attachment-neutral [REDACTED:credential]", `"url":"data:image/png;base64,`+data+`"`)
			})
			t.Run("child-report", func(t *testing.T) {
				got := send(t, "delegator", "first", "delegate fixture")
				if got.Text != "fixture answer" {
					t.Fatalf("setup: delegate failed (%q)", got.Error)
				}
				stepWait(t, "parent report settlement", func() bool {
					var ok bool
					return pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM arclet_core.task WHERE session_id='delegator' AND result->>'text'='report handled')`).Scan(&ok) == nil && ok
				})
				for _, post := range drain() {
					if strings.Contains(post, "Child session report") {
						mask(t, post, "report-neutral [REDACTED:secret]")
						if strings.Contains(post, "canary") {
							t.Error("escaped secret reached child report POST")
						}
						return
					}
				}
				t.Fatal("setup: no parent report POST")
			})
			t.Run("run-tests-control", func(t *testing.T) {
				if os.Getenv("ARCLET_TEST_RUN_TESTS_CGROUP") == "" {
					t.Skip("requires CI sandbox")
				}
				got := send(t, "suite", "first", "run clean fixture")
				body := drain()
				if got.Text != "fixture answer" || len(body) != 2 || !strings.Contains(body[1], "clean-suite-ran") {
					t.Fatal("allowlisted suite did not reach the paired provider result")
				}
			})
			if route == "default" {
				t.Run("legacy", func(t *testing.T) {
					for name, input := range map[string]string{
						"positive":    `{"messages":[{"role":"user","content":"legacy-neutral ` + projectionValue + `"}]}`,
						"key":         projectionReplay(`{"sample\/foo":"neutral"}`),
						"number":      projectionReplay(`{"n":12345678}`),
						"invalid":     projectionReplay(`{"missing":}`),
						"growth":      projectionReplay(fmt.Sprintf(`{"text":%q}`, strings.Repeat(projectionValue, 1000))),
						"oversize":    `{"messages":[{"role":"user","content":"` + strings.Repeat("x", 8<<20) + `"}]}`,
						"depth":       projectionReplay(strings.Repeat("[", 33) + `0` + strings.Repeat("]", 33)),
						"outer-depth": `{"messages":[{"role":"user","content":"neutral"}],"tools":[{"type":"function","function":{"name":"fixture","parameters":` + strings.Repeat("[", 33) + `0` + strings.Repeat("]", 33) + `}}]}`,
						"output-cap":  `{"messages":[{"role":"user","content":"` + strings.Repeat(projectionValue, 530000) + `"}]}`,
					} {
						t.Run(name, func(t *testing.T) {
							stepMust(t, e.CreateSession(ctx, "legacy"))
							id, err := e.Submit(ctx, "legacy", name, "model", json.RawMessage(input))
							stepMust(t, err)
							var result string
							stepWait(t, "legacy model settlement", func() bool {
								return pool.QueryRow(ctx, `SELECT coalesce(result->>'error', '') FROM arclet_core.task WHERE id=$1 AND state='done'`, id).Scan(&result) == nil
							})
							body := drain()
							if name == "positive" && result == "" && len(body) == 1 {
								mask(t, body[0], "legacy-neutral [REDACTED:secret]")
							} else if name == "positive" || result != projectionRefusal || len(body) != 0 {
								t.Errorf("wrong legacy projection disposition: result %q, POSTs %d", result, len(body))
							}
						})
					}
				})
			}
			t.Run("assignment-escapes", func(t *testing.T) {
				payload := `{"password":"synthetic42Value"}`
				for depth := range 4 {
					got := send(t, fmt.Sprint("shape-", depth), "first", "escaped-neutral "+payload)
					body := drain()
					if got.Text != "fixture answer" || len(body) != 1 {
						t.Fatalf("setup: no assignment POST at depth %d", depth)
					}
					mask(t, body[0], "escaped-neutral", "[REDACTED:credential]")
					if strings.Contains(body[0], "synthetic42Value") {
						t.Errorf("assignment leaked at escape depth %d", depth)
					}
					encoded, _ := json.Marshal(payload)
					payload = string(encoded[1 : len(encoded)-1])
				}
			})
			failedSummary := func(t *testing.T, session, disposition, reason string) {
				t.Helper()
				got := send(t, session, "first", "compact fixture")
				var failure string
				var published int
				stepMust(t, pool.QueryRow(ctx, `SELECT coalesce((SELECT reason FROM arclet_core.context_event WHERE session_id=$1 AND disposition=$2 LIMIT 1), ''),
					(SELECT count(*) FROM arclet_core.context_event WHERE session_id=$1 AND disposition='compacted')`, session, disposition).Scan(&failure, &published))
				if body := drain(); got.Error != disposition || failure != reason || published != 0 || len(body) != 0 {
					t.Errorf("wrong summary failure: result %q, reason %q, receipts %d, POSTs %d", got.Error, failure, published, len(body))
				}
			}
			t.Run("summary-growth", func(t *testing.T) {
				seed("growth", strings.Repeat(projectionValue+" ", 495), 12, 550)
				failedSummary(t, "growth", "context_budget_exceeded", "summary_request")
			})
			t.Run("turn-growth", func(t *testing.T) {
				// The raw turn, declarations included, must fit the estimate; the
				// redacted POST is longer by the placeholder growth, so it alone
				// overflows at the adapter.
				got := send(t, "turn-growth", "first", strings.Repeat(projectionValue+" ", 240))
				var reason, details string
				stepMust(t, pool.QueryRow(ctx, `SELECT coalesce((SELECT reason FROM arclet_core.context_event
					WHERE session_id='turn-growth' AND disposition='context_budget_exceeded'), ''),
					coalesce((SELECT details::text FROM arclet_core.context_event
					WHERE session_id='turn-growth' AND disposition='context_budget_exceeded'), '')`).Scan(&reason, &details))
				if body := drain(); got.Error != "context_budget_exceeded" || reason != "adapter" || len(body) != 0 {
					t.Errorf("wrong turn budget outcome: result %q, reason %q, details %s, POSTs %d", got.Error, reason, details, len(body))
				}
			})
			t.Run("schema-key", func(t *testing.T) {
				requireRegistryCLI(t, "fixture: ok (1 tools)\n", registryConfig(t, root, filepath.Join(root, "mcp-trace"), "schema-neutral", "redaction-key"), "add", "fixture")
				got := send(t, "schema", "first", "schema fixture")
				if body := drain(); got.Error != projectionRefusal || len(body) != 0 {
					t.Errorf("missing schema refusal: result %q, POSTs %d", got.Error, len(body))
				}
			})
			t.Run("corrupt-inventory", func(t *testing.T) {
				seed("corrupt-summary", "oldest-neutral "+projectionValue+strings.Repeat("x", 3000), 12, 550)
				_, err := pool.Exec(ctx, `UPDATE arclet_core.secrets SET sealed=set_byte(sealed,0,get_byte(sealed,0)#1) WHERE name='standby'`)
				stepMust(t, err)
				got := send(t, "corrupt", "first", "refusal fixture")
				if body := drain(); got.Error != projectionRefusal || len(body) != 0 {
					t.Errorf("missing inventory refusal: result %q, POSTs %d", got.Error, len(body))
				}
				got = send(t, "compact", "second", "refuse with existing summary")
				var dispatched int
				stepMust(t, pool.QueryRow(ctx, `SELECT count(*) FROM arclet_core.context_event e
					JOIN arclet_core.submission s ON s.task_id=e.root_task_id
					WHERE s.session_id='compact' AND s.request_id='second' AND e.disposition='context_used'`).Scan(&dispatched))
				if body := drain(); got.Error != projectionRefusal || len(body) != 0 || dispatched != 0 {
					t.Errorf("refused projection claimed dispatch: result %q, POSTs %d, events %d", got.Error, len(body), dispatched)
				}
				failedSummary(t, "corrupt-summary", "context_compaction_failed", projectionRefusal)
			})
			t.Run("startup-inventory", func(t *testing.T) {
				stopGateway()
				path := filepath.Join(home, "gateway.sock")
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				refuse := func() {
					t.Helper()
					startup, cancel := context.WithTimeout(ctx, time.Second)
					defer cancel()
					if err := run(startup, []string{"serve"}, nil, io.Discard); err == nil || err.Error() != projectionRefusal {
						t.Errorf("startup did not refuse the inventory: %v", err)
					}
					if _, err := os.Lstat(path); !os.IsNotExist(err) || len(drain()) != 0 {
						t.Error("startup exposed a socket or dispatched a model request")
					}
				}
				refuse() // invalid standby envelope
				_, err := pool.Exec(ctx, `UPDATE arclet_core.secrets SET sealed=set_byte(sealed,0,get_byte(sealed,0)#1) WHERE name='standby'`)
				stepMust(t, err)
				_, err = pool.Exec(ctx, `INSERT INTO arclet_core.secrets SELECT 'overflow-'||i, sealed, provider_origin FROM arclet_core.secrets CROSS JOIN generate_series(1,124) i WHERE name='standby'`)
				stepMust(t, err)
				refuse() // oversized inventory
			})
		})
	}
}

func projectionReplay(args string) string {
	raw, _ := json.Marshal(args)
	return `{"messages":[{"role":"assistant","content":"neutral","tool_calls":[{"id":"legacy-call","type":"function","function":{"name":"fixture","arguments":` + string(raw) + `}}]}]}`
}

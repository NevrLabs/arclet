package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
)

const projectionShape = "ghp_0123456789abcdefghij0123456789abcdef"
const projectionValue = "sample/foo"
const projectionRefusal = "redaction_unavailable"

func TestModelRequestRedaction(t *testing.T) {
	for _, route := range []string{"default", "named"} {
		t.Run(route, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
			defer cancel()
			dsn := registryDB(t)
			pool, err := engine.Connect(ctx, dsn, engine.DefaultLimits)
			stepMust(t, err)
			defer pool.Close()
			e := &engine.Engine{Pool: pool}
			auth := "synthetic-auth/" + route
			posts := make(chan string, 48)
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+auth {
					t.Error("wrong provider method or credential delegate")
					w.WriteHeader(401)
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error("could not capture POST")
					return
				}
				posts <- string(body)
				w.Header().Set("Content-Type", "text/event-stream")
				if strings.Contains(string(body), `"content":"read fixture"`) && !strings.Contains(string(body), `"role":"tool"`) {
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"fixture-call\",\"type\":\"function\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"sample\\\\/foo\\\"}\"}}]}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
				} else {
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"fixture answer\"},\"finish_reason\":\"stop\"}]}\n\n")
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
			if route == "named" {
				for _, name := range []string{"ARCLET_ENDPOINT", "ARCLET_MODEL", "ARCLET_PROVIDER_SECRET"} {
					t.Setenv(name, "")
					stepMust(t, os.Unsetenv(name))
				}
				path := filepath.Join(home, "models.json")
				catalog := fmt.Sprintf(`{"default":{"provider":"fixture","model":"fixture"},"providers":[{"id":"fixture","wire":"openai-chat","base_url":%q,"secret_name":"auth","models":[{"id":"fixture","label":"Fixture","context_tokens":8192}]}]}`, provider.URL)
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
			requireRegistryCLI(t, "saved; applies at next start\n", registryConfig(t, root, filepath.Join(root, "mcp-trace"), "declaration-neutral "+projectionValue, ""), "add", "fixture")
			done := make(chan error, 1)
			gatewayCtx, stop := context.WithCancel(ctx)
			go func() { done <- run(gatewayCtx, []string{"serve"}, nil, io.Discard) }()
			defer func() { stop(); stepMust(t, <-done) }()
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
			t.Run("fresh-resumed-native", func(t *testing.T) {
				got := send(t, "file", "first", "read fixture")
				body := drain()
				if got.Text != "fixture answer" || len(body) != 2 || !strings.Contains(body[1], "file-neutral") {
					t.Fatalf("setup: read_file did not reach the resumed POST (result %q, posts %d)", got.Error, len(body))
				}
				mask(t, body[0], "read fixture", "declaration-neutral [REDACTED:secret]")
				mask(t, body[1], "file-neutral [REDACTED:secret] [REDACTED:credential]", `"tool_call_id":"fixture-call"`, `\"path\":\"[REDACTED:secret]\"`)
				var intact bool
				stepMust(t, pool.QueryRow(ctx, `SELECT checkpoint::text LIKE '%sample%' AND (checkpoint->'offered') ? 'read_file' FROM arclet_core.task WHERE session_id='file' AND kind='turn'`).Scan(&intact))
				if !intact {
					t.Error("durable argument or offer was rewritten")
				}
				send(t, "native", "first", "history-neutral "+projectionValue)
				drain()
				send(t, "native", "second", "next fixture")
				if body := drain(); len(body) != 1 {
					t.Fatal("setup: no native-history POST")
				} else {
					mask(t, body[0], "history-neutral [REDACTED:secret]", "next fixture")
				}
			})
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
				seed("compact", "oldest-neutral "+projectionValue+strings.Repeat("x", 5000), 3, 1800)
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
			if route == "default" {
				t.Run("legacy", func(t *testing.T) {
					for name, input := range map[string]string{
						"positive": `{"messages":[{"role":"user","content":"legacy-neutral ` + projectionValue + `"}]}`,
						"key":      projectionReplay(`{"sample\/foo":"neutral"}`),
						"number":   projectionReplay(`{"n":12345678}`),
						"invalid":  projectionReplay(`{"missing":}`),
						"growth":   projectionReplay(fmt.Sprintf(`{"text":%q}`, strings.Repeat(projectionValue, 1000))),
						"oversize": `{"messages":[{"role":"user","content":"` + strings.Repeat("x", 8<<20) + `"}]}`,
						"depth":    projectionReplay(strings.Repeat("[", 33) + `0` + strings.Repeat("]", 33)),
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
			t.Run("corrupt-inventory", func(t *testing.T) {
				_, err := pool.Exec(ctx, `UPDATE arclet_core.secrets SET sealed=set_byte(sealed,0,get_byte(sealed,0)#1) WHERE name='standby'`)
				stepMust(t, err)
				got := send(t, "corrupt", "first", "refusal fixture")
				if body := drain(); got.Error != projectionRefusal || len(body) != 0 {
					t.Errorf("missing inventory refusal: result %q, POSTs %d", got.Error, len(body))
				}
			})
		})
	}
}

func projectionReplay(args string) string {
	raw, _ := json.Marshal(args)
	return `{"messages":[{"role":"assistant","content":"neutral","tool_calls":[{"id":"legacy-call","type":"function","function":{"name":"fixture","arguments":` + string(raw) + `}}]}]}`
}

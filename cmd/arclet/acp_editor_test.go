package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestACPEditorCustody(t *testing.T) {
	const offer = `{"type":"acp","name":"t3-code","serverId":"t3-code"}`
	for _, tc := range []struct {
		name, offers, ack, want string
		paired, load, stop      bool
	}{
		{"exact", offer, "true", "admit,poll,poll,get", true, false, false},
		{"loaded", offer, "true", "history,admit,poll,poll,get", true, true, false},
		{"not_accepted", offer, "false", "admit,get", true, false, false},
		{"lost_ack", offer, "lost", "admit", true, false, false},
		{"stop_before_ack", offer, "true", "admit,cancel,get", true, false, true},
		{"stop_during_poll", offer, "true", "admit,poll,cancel,get", true, false, true},
		{"foreign", strings.Replace(offer, `"serverId":"t3-code"`, `"serverId":"other"`, 1), "true", "admit,get", false, false, false},
		{"duplicate", offer + "," + offer, "true", "admit,get", false, false, false},
		{"offerless", "", "true", "admit,get", false, false, false},
		{"duplicate_offer_field", strings.Replace(offer, `"name":`, `"na\u006de":"t3-code","name":`, 1), "true", "admit,get", false, false, false},
		{"duplicate_load_field", offer, "true", "history,admit,get", false, true, false},
		{"duplicate_ack_field", offer, `true,"EditorAccepted":true`, "admit", true, false, false},
		{"duplicate_poll_field", offer, "true", "admit,poll,get", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			admit := make(chan struct{})
			if tc.name != "stop_before_ack" {
				close(admit)
			}
			entered := make(chan bool, 1)
			pollEnded := make(chan struct{})
			var events []string
			var request, pair string
			var polls int
			client := &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
				if resp := workspaceFixtureReceipt(r); resp != nil {
					return resp, nil
				}
				if r.Method == http.MethodGet && (r.URL.Path == "/skills" || strings.HasPrefix(r.URL.Path, "/skills/")) {
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
				reply := func(status int, body string) (*http.Response, error) {
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
				}
				path := r.URL.Path
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(path, "/model/input-capabilities"):
					return reply(http.StatusNotFound, "")
				case r.Method == http.MethodGet && strings.HasSuffix(path, "/status"):
					// No estimator in this fake: the meter reports nothing.
					return reply(http.StatusOK, `{"used":0,"size":0}`)
				case strings.HasSuffix(path, "/history/page"):
					events = append(events, "history")
					return reply(200, `{"turns":[]}`)
				case r.Method == http.MethodGet && strings.HasSuffix(path, "/plan"):
					// No plan in this fake: replay nothing.
					return reply(200, `{"entries":[]}`)
				case strings.HasSuffix(path, "/editor/revoke"):
					// Connection cleanup can run after this fixture has checked its prompt events.
					return reply(http.StatusNoContent, "")
				case strings.HasSuffix(path, "/cancel"):
					if tc.name == "stop_during_poll" {
						// A cancelled client poll must release without waiting for SQL Cancel.
						select {
						case <-pollEnded:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}
					events = append(events, "cancel")
					if !strings.HasSuffix(path, "/"+request+"/cancel") || r.Header.Get(editorTokenHeader) != "" {
						t.Error("Stop changed the admission identity or sent an editor token")
					}
					return reply(200, `{"state":"cancelled","request":"`+request+`"}`)
				case strings.HasSuffix(path, "/live"):
					if !strings.HasSuffix(path, "/"+request+"/live") {
						t.Error("live poll changed the admission identity")
					}
					if r.Method == http.MethodPost {
						events = append(events, "poll")
						polls++
						if pair == "" || r.Header.Get(editorTokenHeader) != pair || r.ContentLength != 0 {
							t.Error("holder poll failed exact header or empty-body contract")
						}
						if tc.name == "stop_during_poll" {
							entered <- true
							<-r.Context().Done()
							close(pollEnded)
							return nil, r.Context().Err()
						}
						if polls == 1 {
							if tc.name == "duplicate_poll_field" {
								return reply(200, `{"state":"running","attempt":1,"attempt":1,"text":"a🌈","request":"`+request+`"}`)
							}
							return reply(200, `{"state":"running","attempt":1,"text":"a🌈","request":"`+request+`"}`)
						}
						if r.URL.RawQuery != "attempt=1&offset=2" {
							t.Error("holder poll lost Unicode cursor")
						}
						return reply(404, "")
					}
					events = append(events, "get")
					if tc.name == "stop_during_poll" && polls == 0 {
						entered <- false
					}
					if r.Method != http.MethodGet || r.Header.Get(editorTokenHeader) != "" {
						t.Error("ordinary text recovery sent editor data")
					}
					if tc.stop {
						return reply(200, `{"state":"cancelled","request":"`+request+`"}`)
					}
					return reply(200, `{"state":"done","attempt":1,"text":"a🌈b","request":"`+request+`"}`)
				default:
					events = append(events, "admit")
					var submission turn
					if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&submission) != nil {
						return reply(400, "")
					}
					request, pair = submission.Request, r.Header.Get(editorTokenHeader)
					if tc.paired {
						if value, valid := readEditorToken(r.Header); !valid || value == "" || value == request {
							t.Error("eligible admission lacked an independent pairing token")
						}
					} else if pair != "" {
						t.Error("ineligible admission sent a pairing token")
					}
					if tc.name == "stop_before_ack" {
						entered <- true
					}
					select {
					case <-admit:
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
					if tc.ack == "lost" {
						return nil, io.ErrUnexpectedEOF
					}
					return reply(202, `{"state":"accepted","request":"`+request+`","editorAccepted":`+tc.ack+`}`)
				}
			})}
			p, _ := startACP(t, ctx, client)
			method, session := "session/new", "fixture-history"
			params := map[string]any{"cwd": "/", "mcpServers": json.RawMessage("[" + tc.offers + "]")}
			if tc.load {
				method = "session/load"
				params["sessionId"] = session
			}
			if tc.name == "duplicate_load_field" {
				p.write(json.RawMessage(`{"jsonrpc":"2.0","id":3,"method":"session/load","params":{"sessionId":"fixture-history","cwd":"/","mcpServers":[],"MCPServers":[` + offer + `]}}`))
			} else {
				p.write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": method, "params": params})
			}
			opened := p.until(3)
			if !tc.load {
				var res struct{ Result struct{ SessionID string } }
				stepMust(t, json.Unmarshal(opened[0], &res))
				session = res.Result.SessionID
			}
			p.prompt(4, session)
			if tc.stop {
				select {
				case reached := <-entered:
					if !reached {
						t.Fatal("ordinary GET started instead of the editor poll")
					}
				case <-ctx.Done():
					t.Fatal("editor poll did not start")
				}
				p.write(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]string{"sessionId": session}})
				if tc.name == "stop_before_ack" {
					p.write(map[string]any{"jsonrpc": "2.0", "id": 9, "method": "session/cancel", "params": map[string]string{"sessionId": session}})
					p.until(9)
					close(admit)
				}
			}
			frames := p.until(4)
			if got := strings.Join(events, ","); got != tc.want {
				t.Errorf("gateway events = %s; want %s", got, tc.want)
			}
			if tc.want == "admit" {
				if !bytes.Contains(frames[0], []byte("do not resend")) || !bytes.Contains(frames[0], []byte(request)) {
					t.Error("unconfirmed acknowledgment did not retain the recovery ID")
				}
			} else if tc.stop {
				if !bytes.Contains(frames[0], []byte(`"stopReason":"cancelled"`)) {
					t.Error("Stop did not settle the original admission")
				}
			} else {
				want := []string{"agent_message_chunk:a🌈b"}
				if strings.Contains(tc.want, ",poll,poll,") {
					want = []string{"agent_message_chunk:a🌈", "agent_message_chunk:b"}
				}
				if !bytes.Contains(frames[0], []byte(`"stopReason":"end_turn"`)) || !reflect.DeepEqual(p.replayed(session, frames[1:]), want) {
					t.Error("text continuation changed")
				}
			}
			if pair != "" && bytes.Contains(bytes.Join(frames, nil), []byte(pair)) {
				t.Error("pairing token appeared in ACP output")
			}
		})
	}
}

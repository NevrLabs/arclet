package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestACPEditorConnectionLoss(t *testing.T) {
	for _, phase := range []string{"before_ack", "blocked_terminal", "captured_stop", "offerless"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			in, input := io.Pipe()
			output, out := io.Pipe()
			defer in.Close()
			defer input.Close()
			defer out.Close()
			defer output.Close()
			defer context.AfterFunc(ctx, func() { input.Close(); output.Close() })()

			type admission struct{ path, request, token string }
			admitted := make(chan admission, 1)
			cleanup := make(chan *http.Request, 4)
			release := make(chan struct{})
			defer close(release)
			client := &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
				if resp := workspaceFixtureReceipt(r); resp != nil {
					return resp, nil
				}
				if r.Method == http.MethodGet && (r.URL.Path == "/skills" || strings.HasPrefix(r.URL.Path, "/skills/")) {
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
				response := func(code int, body string) (*http.Response, error) {
					return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
				}
				path := r.URL.Path
				switch {
				case strings.HasSuffix(path, "/live") && phase == "blocked_terminal":
					return response(200, `{"state":"done","request":"`+strings.Split(path, "/")[3]+`"}`)
				case r.Method == http.MethodPost && strings.Count(path, "/") == 2:
					var tr turn
					if err := json.NewDecoder(r.Body).Decode(&tr); err != nil {
						return nil, err
					}
					_ = r.Body.Close()
					select {
					case admitted <- admission{path, tr.Request, r.Header.Get(editorTokenHeader)}:
					default:
						t.Error("admission repeated")
					}
					if phase == "blocked_terminal" {
						return response(202, `{"state":"accepted","request":"`+tr.Request+`","editorAccepted":true}`)
					}
					<-r.Context().Done()
					return nil, r.Context().Err()
				case strings.HasSuffix(path, "/editor/revoke"), strings.HasSuffix(path, "/cancel"):
					if r.Context().Err() != nil {
						return nil, r.Context().Err()
					}
					cleanup <- r
					if strings.HasSuffix(path, "/cancel") {
						select {
						case <-release:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
						return response(200, `{"state":"cancelled","request":"`+strings.Split(path, "/")[3]+`"}`)
					}
					return response(204, "")
				case r.Method == http.MethodGet && strings.HasSuffix(path, "/model/input-capabilities"):
					return response(404, "")
				case r.Method == http.MethodGet && strings.HasSuffix(path, "/status"):
					// No estimator in this fake: the meter reports nothing.
					return response(200, `{"used":0,"size":0}`)
				default:
					t.Error("unexpected gateway traffic")
					return response(404, "")
				}
			})}
			terminal := make(chan struct{})
			writer := acpRevokeWriter{out, terminal}
			var diagnostic bytes.Buffer
			done := make(chan error, 1)
			go func() { done <- runACP(ctx, client, in, writer, &diagnostic) }()
			p := &acpPeer{t: t, send: json.NewEncoder(input), recv: bufio.NewReader(output)}
			p.write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]int{"protocolVersion": 1}})
			p.until(1)
			offers := json.RawMessage(`[{"type":"acp","name":"t3-code","serverId":"t3-code"}]`)
			if phase == "offerless" {
				offers = json.RawMessage(`[]`)
			}
			p.write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": "/", "mcpServers": offers}})
			var opened struct{ Result struct{ SessionID string } }
			stepMust(t, json.Unmarshal(p.until(2)[0], &opened))
			session := opened.Result.SessionID
			p.prompt(3, session)
			var a admission
			select {
			case a = <-admitted:
			case <-ctx.Done():
				t.Fatal("admission did not reach gateway")
			}
			if a.path != "/session/"+session || !validID(a.request) || (a.token == "") != (phase == "offerless") {
				t.Fatal("unexpected fixture admission")
			}
			if phase == "blocked_terminal" {
				select {
				case <-terminal:
				case <-ctx.Done():
					t.Fatal("terminal write never blocked")
				}
			}
			if phase == "captured_stop" {
				params := map[string]string{"sessionId": session}
				p.write(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": params})
				p.write(map[string]any{"jsonrpc": "2.0", "id": 9, "method": "session/cancel", "params": params})
				p.until(9) // the reader captured Stop, but admission is still held
			}
			stepMust(t, input.Close())
			if phase == "captured_stop" {
				select {
				case r := <-cleanup:
					if r.URL.Path != a.path+"/"+a.request+"/cancel" || r.Method != http.MethodPost || r.Header.Get(editorTokenHeader) != "" || r.ContentLength != 0 {
						t.Fatal("captured Stop did not send the original uncredentialed Cancel")
					}
				case <-done:
					t.Fatal("connection exited without completing captured Stop")
				case <-ctx.Done():
					t.Fatal("captured Stop never reached gateway after EOF")
				}
				select {
				case <-done:
					t.Fatal("connection exited before the captured Cancel reply")
				case <-time.After(40 * time.Millisecond):
				}
				release <- struct{}{}
			}
			select {
			case err := <-done:
				stepMust(t, err)
			case <-ctx.Done():
				t.Fatal("connection cleanup blocked on ACP output")
			}
			if !strings.Contains(diagnostic.String(), "arclet history "+session+" "+a.request) || a.token != "" && strings.Contains(diagnostic.String(), a.token) {
				t.Fatal("connection cleanup lost the recovery ID or disclosed its token")
			}
			if phase == "before_ack" || phase == "blocked_terminal" {
				select {
				case r := <-cleanup:
					if r.URL.Path != a.path+"/"+a.request+"/editor/revoke" || r.Method != http.MethodPost || r.Header.Get(editorTokenHeader) != a.token || r.ContentLength != 0 || r.URL.RawQuery != "" {
						t.Fatal("EOF did not revoke the exact original reservation")
					}
				default:
					t.Fatal("connection exited without revoking editor custody")
				}
			}
			select {
			case <-cleanup:
				t.Fatal("unexpected additional cleanup request")
			default:
			}
		})
	}
}

type acpRevokeWriter struct {
	io.Writer
	terminal chan<- struct{}
}

func (w acpRevokeWriter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`"stopReason":"end_turn"`)) {
		close(w.terminal)
	} else if bytes.Contains(p, []byte(`"method":"session/update"`)) {
		// Session advisories (commands, title, meter) are not the terminal write
		// this harness blocks on, and its pipe has no reader: accept them here.
		return len(p), nil
	}
	return w.Writer.Write(p)
}

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestACPApprovalModeRoundTrip(t *testing.T) {
	f := newWorkspaceACP(t)
	client, stop := f.start()
	p := connectACPPeer(t, f.ctx, client)
	type choice struct{ Value, Name string }
	type option struct {
		ID, Name, Category, Type, CurrentValue string
		Options                                []choice
	}
	check := func(id int, want string) string {
		t.Helper()
		var v struct {
			Error  json.RawMessage
			Result struct {
				SessionID     string
				ConfigOptions []option
			}
		}
		frame := p.until(id)[0]
		stepMust(t, json.Unmarshal(frame, &v))
		if v.Error != nil || !bytes.Contains(frame, []byte(`"id":"arclet_skill"`)) {
			t.Fatalf("expected successful config with legacy skill option: %s", frame)
		}
		for _, o := range v.Result.ConfigOptions {
			if o.ID == "mode" && o.Name == "Approval mode" && o.Category == "mode" && o.Type == "select" && o.CurrentValue == want &&
				len(o.Options) == 2 && o.Options[0] == (choice{"ask", "Ask"}) && o.Options[1] == (choice{"accept-edits", "Accept workspace edits"}) {
				return v.Result.SessionID
			}
		}
		t.Fatalf("config lacks the approval mode select with current value %q: %s", want, frame)
		return ""
	}
	open := func(id int, cwd string) string {
		p.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": "session/new", "params": map[string]string{"cwd": cwd}})
		return check(id, "accept-edits")
	}
	a, b := open(2, f.a), open(3, f.b)
	set := func(id int, session, value string) {
		p.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": "session/set_config_option", "params": map[string]string{
			"sessionId": session, "configId": "mode", "value": value,
		}})
	}
	set(4, a, "ask")
	check(4, "ask")
	set(5, b, "ask")
	check(5, "ask")
	set(6, a, "accept-edits")
	check(6, "accept-edits")
	stop()
	client, _ = f.start()
	p = connectACPPeer(t, f.ctx, client)
	for _, x := range []struct{ session, cwd, mode string }{{a, f.a, "accept-edits"}, {b, f.b, "ask"}} {
		p.write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/load", "params": map[string]string{"sessionId": x.session, "cwd": x.cwd}})
		check(2, x.mode)
		var stored string
		stepMust(t, f.db.QueryRow(f.ctx, `SELECT approval_mode FROM arclet_core.session WHERE id=$1`, x.session).Scan(&stored))
		if stored != x.mode {
			t.Errorf("durable mode = %q, want %q", stored, x.mode)
		}
	}
}

func TestACPApprovalModeFences(t *testing.T) {
	f := newWorkspaceACP(t)
	client, _ := f.start()
	p := connectACPPeer(t, f.ctx, client)
	s := f.open(p, 2, f.a).Result.SessionID
	set := func(p *acpPeer, id int, session, mode string) {
		p.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": "session/set_config_option", "params": map[string]string{
			"sessionId": session, "configId": "mode", "value": mode,
		}})
	}
	check := func(p *acpPeer, id, code int, text string) {
		p.t.Helper()
		frame := p.until(id)[0]
		var res workspaceRPCReply
		stepMust(p.t, json.Unmarshal(frame, &res))
		if (code == 0 && res.Error != nil || code != 0 && (res.Error == nil || res.Error.Code != code)) || !bytes.Contains(frame, []byte(text)) {
			p.t.Fatalf("reply %d: want code %d and %q, got %s", id, code, text, frame)
		}
	}
	set(p, 3, s, "invalid")
	check(p, 3, -32602, "Expected ask or accept-edits")
	other := connectACPPeer(t, f.ctx, client)
	set(other, 2, s, "ask")
	check(other, 2, -32002, "Resource not found")
	set(other, 3, "unknown", "ask")
	check(other, 3, -32002, "Resource not found")
	load := func(p *acpPeer) {
		p.write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/load", "params": map[string]string{"sessionId": s, "cwd": f.a}})
	}

	for _, scenario := range []string{"loading", "readback", "unconfirmed"} {
		t.Run(scenario, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			var writes, reads, posts atomic.Int32
			path := "/session/" + s
			proxy := &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == path && r.Method == http.MethodPost {
					posts.Add(1)
				}
				if r.URL.Path == path+"/approval-mode" && r.Method == http.MethodGet && writes.Load() > 0 {
					reads.Add(1)
					if scenario == "unconfirmed" {
						return nil, io.ErrUnexpectedEOF
					}
				}
				resp, err := client.Transport.RoundTrip(r)
				if err != nil || resp.StatusCode != http.StatusOK {
					return resp, err
				}
				if scenario == "loading" && r.URL.Path == path+"/workspace/check" || r.URL.Path == path+"/approval-mode" && r.Method == http.MethodPut && writes.Add(1) == 1 {
					close(entered)
					select {
					case <-release:
					case <-r.Context().Done():
					}
					if r.Method == http.MethodPut {
						resp.Body.Close()
						return nil, io.ErrUnexpectedEOF
					}
				}
				return resp, err
			})}
			peer := connectACPPeer(t, f.ctx, proxy)
			load(peer)
			if scenario != "loading" {
				check(peer, 2, 0, `"id":"mode"`)
				value := "ask"
				if scenario == "unconfirmed" {
					value = "accept-edits"
				}
				set(peer, 3, s, value)
			}
			select {
			case <-entered:
			case <-f.ctx.Done():
				t.Fatal("gateway barrier not reached")
			}
			if scenario == "loading" {
				set(peer, 3, s, "ask")
				check(peer, 3, -32600, "Session is busy")
				close(release)
				check(peer, 2, 0, `"currentValue":"accept-edits","id":"mode"`)
				return
			}
			peer.prompt(4, s)
			check(peer, 4, -32600, "Approval mode is changing")
			close(release)
			if scenario == "readback" {
				check(peer, 3, 0, `"currentValue":"ask","id":"mode"`)
			} else {
				check(peer, 3, -32603, "change unconfirmed")
				peer.prompt(5, s)
				check(peer, 5, -32600, "needs a fresh load")
				fresh := connectACPPeer(t, f.ctx, client)
				load(fresh)
				check(fresh, 2, 0, `"currentValue":"accept-edits","id":"mode"`)
				f.prompt(fresh, 3, s, "read", false)
			}
			if writes.Load() != 1 || reads.Load() != 1 || posts.Load() != 0 {
				t.Errorf("mode writes/readbacks/prompt POSTs = %d/%d/%d, want 1/1/0", writes.Load(), reads.Load(), posts.Load())
			}
		})
	}

	// A separate client admits a write that stays parked, so the PUT reaches
	// the gateway's busy check, not the pipe-local active-turn check.
	stepMust(t, run(f.ctx, []string{"tools", "ask", s, "write_file"}, nil, io.Discard))
	var receipt turn
	stepMust(t, exchange(f.ctx, client, http.MethodPost, "http://arclet/session/"+s, &turn{Request: "busy", Prompt: "edit"}, &receipt))
	set(p, 4, s, "ask")
	check(p, 4, -32600, "retry after the turn")
}

func TestWorkspaceModeExplicitRulesAtOfferAndStart(t *testing.T) {
	f := newWorkspaceACP(t)
	client, _ := f.start()
	p := connectACPPeer(t, f.ctx, client)
	a := f.open(p, 2, f.a).Result.SessionID
	b := f.open(p, 3, f.b).Result.SessionID
	stepMust(t, run(f.ctx, []string{"tools", "allow", a, "*"}, nil, io.Discard))
	stepMust(t, run(f.ctx, []string{"tools", "deny", a, "edit_file"}, nil, io.Discard))
	f.prompt(p, 4, a, "policy edit", false)
	f.prompt(p, 5, b, "policy edit control", false)
	for _, x := range []struct{ session, root, want string }{{a, f.a, "project-A"}, {b, f.b, "changed-B"}} {
		data, err := os.ReadFile(filepath.Join(x.root, "same.txt"))
		stepMust(t, err)
		if string(data) != x.want {
			t.Errorf("target = %q, want %q", data, x.want)
		}
	}
	var intents int
	stepMust(t, f.db.QueryRow(f.ctx, `SELECT count(*) FROM arclet_core.intent i JOIN arclet_core.task c ON c.id=i.task_id WHERE c.session_id=$1`, a).Scan(&intents))
	if intents != 0 {
		t.Errorf("forced call passed the exact deny: %d intents", intents)
	}
}

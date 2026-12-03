package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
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

//go:build ignore

// Run explicitly with run-editor-wire.sh; not part of the product test suite.
package editorwire

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

func TestEditorWireSDK(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	fromPeer, peerWrite := io.Pipe()
	peerRead, toPeer := io.Pipe()
	closePipes := func() { _ = peerWrite.Close(); _ = peerRead.Close() }
	defer closePipes()
	defer context.AfterFunc(ctx, closePipes)()
	conn := acp.NewConnection(nil, toPeer, fromPeer)
	conn.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	const name = "orchestrator_capabilities"
	const id = "fixture-connection"
	connect := map[string]string{"serverId": "t3-code"}
	disconnect := map[string]string{"connectionId": id}
	message := func(method string, params json.RawMessage) map[string]any {
		m := map[string]any{"connectionId": id, "method": method}
		if params != nil {
			m["params"] = params
		}
		return m
	}
	init := message("initialize", json.RawMessage(`{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"arclet-fixture","version":"0"}}`))
	initialized := message("notifications/initialized", nil)
	list := message("tools/list", nil)
	call := message("tools/call", json.RawMessage(`{"name":"`+name+`","arguments":{}}`))
	type connection struct {
		ConnectionID string `json:"connectionId"`
	}
	var result struct {
		StructuredContent struct {
			Providers []struct {
				DisplayName     string `json:"displayName"`
				CanRunChildTask bool   `json:"canRunChildTask"`
			} `json:"providers"`
		} `json:"structuredContent"`
	}
	done := make(chan error, 1)
	go func() {
		got, err := acp.SendRequest[connection](conn, ctx, "mcp/connect", connect)
		if err != nil || got.ConnectionID != id {
			done <- errors.New("connect did not return the direct connection ID")
			return
		}
		if _, err = acp.SendRequest[json.RawMessage](conn, ctx, "mcp/message", init); err != nil {
			done <- err
			return
		}
		if err = conn.SendNotification(ctx, "mcp/message", initialized); err != nil {
			done <- err
			return
		}
		if _, err = acp.SendRequest[json.RawMessage](conn, ctx, "mcp/message", list); err != nil {
			done <- err
			return
		}
		raw, err := acp.SendRequest[json.RawMessage](conn, ctx, "mcp/message", call)
		if err != nil || json.Unmarshal(raw, &result) != nil {
			done <- errors.New("call did not return the direct tool result")
			return
		}
		if err = conn.SendRequestNoResult(ctx, "mcp/disconnect", disconnect); err != nil {
			done <- err
			return
		}
		lost, err := acp.SendRequest[json.RawMessage](conn, ctx, "mcp/connect", connect)
		if err == nil || len(lost) != 0 || ctx.Err() != nil {
			done <- errors.New("peer EOF did not settle the pending request without a result")
			return
		}
		done <- nil
	}()
	reader := bufio.NewReader(peerRead)
	for _, step := range []struct {
		outer  string
		params any
		reply  string // '-' closes the peer, empty means no response to a notification.
	}{
		{"mcp/connect", connect, `{"connectionId":"` + id + `"}`},
		{"mcp/message", init, `{"protocolVersion":"2025-11-25"}`},
		{"mcp/message", initialized, ""},
		{"mcp/message", list, `{"tools":[{"name":"` + name + `"}]}`},
		{"mcp/message", call, `{"structuredContent":{"providers":[{"displayName":"Fixture","canRunChildTask":true}]}}`},
		{"mcp/disconnect", disconnect, `null`},
		{"mcp/connect", connect, "-"},
	} {
		line, err := reader.ReadBytes('\n')
		if err != nil || len(line) > 128*1024 {
			t.Fatalf("missing or oversized encoded %s frame: %v", step.outer, err)
		}
		var frame struct {
			Version string          `json:"jsonrpc"`
			Method  string          `json:"method"`
			ID      json.RawMessage `json:"id"`
			Params  any             `json:"params"`
		}
		want, _ := json.Marshal(step.params)
		var expected any
		if json.Unmarshal(want, &expected) != nil || json.Unmarshal(line, &frame) != nil ||
			frame.Version != "2.0" || frame.Method != step.outer || !reflect.DeepEqual(frame.Params, expected) ||
			(len(frame.ID) == 0) != (step.reply == "") {
			t.Fatalf("unexpected %s frame shape", step.outer)
		}
		switch step.reply {
		case "":
		case "-":
			_ = peerWrite.Close()
		default:
			reply := map[string]any{"jsonrpc": "2.0", "id": frame.ID, "result": json.RawMessage(step.reply)}
			if err := json.NewEncoder(peerWrite).Encode(reply); err != nil {
				t.Fatal(err)
			}
		}
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("SDK request did not return after peer EOF")
	}
	providers := result.StructuredContent.Providers
	if len(providers) != 1 || providers[0].DisplayName != "Fixture" || !providers[0].CanRunChildTask {
		t.Fatal("direct tool result did not retain the fixture's two projection inputs")
	}
}

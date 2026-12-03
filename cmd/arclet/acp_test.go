package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLiveCursorDoesNotReplayRetriedAttempt(t *testing.T) {
	var c liveCursor
	var shown []string
	for _, snapshot := range []liveTurn{
		{turn: turn{State: "running", Text: "a🌈"}, Attempt: 1},
		{turn: turn{State: "running"}, Attempt: 1}, // reconnect, same cursor
		{turn: turn{State: "ready"}, Attempt: 1},   // interrupted
		{turn: turn{State: "running"}, Attempt: 2},
		{turn: turn{State: "running", Text: "a🌈"}, Attempt: 2},
		{turn: turn{State: "done", Text: "a🌈b"}, Attempt: 2},
	} {
		text, reset := c.update(snapshot)
		if reset {
			shown = append(shown, "retry")
		}
		if text != "" {
			shown = append(shown, text)
		}
	}
	if !reflect.DeepEqual(shown, []string{"a🌈", "retry"}) || c.text != "a🌈" {
		t.Fatalf("unexpected provisional output: %q (%q)", shown, c.text)
	}
}

func TestACPRecoveryWhenTerminalWriteFails(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	in, peerIn := io.Pipe()
	peerOut, out := io.Pipe()
	defer in.Close()
	defer out.Close()
	unhook := context.AfterFunc(ctx, func() { peerIn.Close(); peerOut.Close() })
	defer unhook()
	defer peerIn.Close()
	defer peerOut.Close()

	var posts atomic.Int32
	admitted := make(chan turn, 1)
	client := &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
		if resp := workspaceFixtureReceipt(r); resp != nil {
			return resp, nil
		}
		if r.Method == http.MethodGet && (r.URL.Path == "/skills" || strings.HasPrefix(r.URL.Path, "/skills/")) {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		var tr turn
		status := http.StatusOK
		switch r.Method {
		case http.MethodPost:
			defer r.Body.Close()
			if err := json.NewDecoder(r.Body).Decode(&tr); err != nil {
				return nil, err
			}
			if posts.Add(1) == 1 {
				admitted <- tr
			}
			status, tr.State = http.StatusAccepted, "accepted"
		case http.MethodGet:
			path := strings.TrimSuffix(r.URL.Path, "/live")
			tr = turn{Request: path[strings.LastIndexByte(path, '/')+1:], State: "done", Text: "committed reply"}
		default:
			return nil, fmt.Errorf("unexpected gateway method: %s", r.Method)
		}
		data, err := json.Marshal(tr)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})}

	var diagnostic bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- runACP(ctx, client, in, out, &diagnostic) }()
	send := json.NewEncoder(peerIn)
	recv := bufio.NewReader(peerOut)
	read := func(id int, method string, params any) []byte {
		t.Helper()
		if err := send.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
			t.Fatal(err)
		}
		line, err := recv.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		return line
	}
	if hello := read(1, "initialize", map[string]int{"protocolVersion": 1}); !bytes.Contains(hello, []byte(`"protocolVersion":1`)) {
		t.Fatalf("initialize failed: %s", hello)
	}
	var opened struct {
		Result struct{ SessionID string }
	}
	// session/new announces its commands before the response.
	if err := send.Encode(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]string{"cwd": "/"}}); err != nil {
		t.Fatal(err)
	}
	for opened.Result.SessionID == "" {
		line, err := recv.ReadBytes('\n')
		if err != nil {
			t.Fatalf("session/new failed: %v", err)
		}
		if err := json.Unmarshal(line, &opened); err != nil {
			t.Fatalf("session/new failed: %v", err)
		}
	}
	session := opened.Result.SessionID
	update := read(3, "session/prompt", map[string]any{
		"sessionId": session,
		"prompt":    []map[string]string{{"type": "text", "text": "first"}},
	})
	if !bytes.Contains(update, []byte(`"method":"session/update"`)) || !bytes.Contains(update, []byte(`"text":"committed reply"`)) {
		t.Fatalf("expected the committed update before the terminal response, got %s", update)
	}
	// io.Pipe is unbuffered: the update completed, but the terminal write has
	// no reader. Closing it fails that write while stdin remains open.
	peerOut.Close()
	select {
	case err := <-done:
		if err == nil || err.Error() != "ACP output write failed" {
			t.Fatalf("expected a terminal output error, got %v", err)
		}
	case <-ctx.Done():
		t.Fatal("terminal write failure did not stop ACP")
	}
	tr := <-admitted // A committed update can only follow the recorded POST.
	if hint := "arclet history " + session + " " + tr.Request; posts.Load() != 1 || !strings.Contains(diagnostic.String(), hint) {
		t.Fatalf("terminal write failure lost recovery ID: posts=%d, stderr=%q", posts.Load(), diagnostic.String())
	}
}

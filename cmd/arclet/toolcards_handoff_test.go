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

	acp "github.com/coder/acp-go-sdk"
)

func TestACPReplayedCardHandoff(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const session = acp.SessionId("fixture")
	const request = "original"
	const base = "http://arclet/session/fixture"
	ref := acpTurnRef{Session: session, Request: request}
	other := acpTurnRef{Session: session, Request: "other"}
	var state = "running"
	client := &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/session/fixture/"), "/live")
		if r.Method != http.MethodGet || (id != request && id != other.Request) || r.URL.Path != "/session/fixture/"+id+"/live" {
			t.Errorf("unexpected gateway request: %s %s", r.Method, r.URL.Path)
			return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
		}
		status := "in_progress"
		if state == "done" {
			status = "completed"
		}
		var body bytes.Buffer
		err := json.NewEncoder(&body).Encode(map[string]any{
			"request": id, "state": state,
			"tools": []map[string]string{{"id": "card-1", "title": "Fixture card", "kind": "read", "status": status}},
		})
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(&body)}, err
	})}
	newPilot := func(pending string) (*acpPilot, *bytes.Buffer) {
		in, peer := io.Pipe()
		out := new(bytes.Buffer)
		pilot := &acpPilot{ctx: ctx, client: client, sessions: map[acp.SessionId]*acpSession{
			session: {loading: true, request: pending},
		}}
		pilot.conn = acp.NewConnection(pilot.handle, out, in)
		t.Cleanup(func() {
			_ = peer.Close()
			_ = in.Close()
			select {
			case <-pilot.conn.Done():
			case <-time.After(time.Second):
				t.Error("fixture ACP connection did not close")
			}
		})
		return pilot, out
	}
	assertCards := func(label string, out *bytes.Buffer, want ...string) {
		t.Helper()
		var got []string
		decoder := json.NewDecoder(out)
		for decoder.More() {
			var frame struct {
				Method string
				Params struct {
					SessionID acp.SessionId
					Update    struct {
						Kind   string `json:"sessionUpdate"`
						ID     string `json:"toolCallId"`
						Status string
					}
				}
			}
			stepMust(t, decoder.Decode(&frame))
			if frame.Method != acp.ClientMethodSessionUpdate || frame.Params.SessionID != session || frame.Params.Update.ID != "card-1" {
				t.Fatalf("%s: unexpected ACP frame", label)
			}
			got = append(got, frame.Params.Update.Kind+":"+frame.Params.Update.Status)
		}
		out.Reset()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: card frames = %v, want %v", label, got, want)
		}
	}
	owner, out := newPilot(request)
	foreign, foreignOut := newPilot(request)
	stepMust(t, owner.replayToolCards(ctx, ref, true))
	assertCards("history replay", out, "tool_call:pending", "tool_call_update:in_progress")
	state = "done"
	stream := func(pilot *acpPilot, target acpTurnRef) {
		t.Helper()
		result, err := pilot.streamTurn(ctx, target, base, nil, "", nil)
		stepMust(t, err)
		if result.Request != target.Request || result.State != "done" {
			t.Fatalf("unexpected terminal turn: %s %s", result.Request, result.State)
		}
	}
	stream(foreign, ref)
	assertCards("different pilot", foreignOut, "tool_call:pending", "tool_call_update:completed")
	stream(owner, other)
	assertCards("different request", out, "tool_call:pending", "tool_call_update:completed")
	stream(owner, ref)
	assertCards("matching handoff", out, "tool_call_update:completed")
	stream(owner, ref)
	assertCards("handoff consumed once", out, "tool_call:pending", "tool_call_update:completed")

	for _, tc := range []struct {
		name    string
		pending string
		loading bool
		active  bool
	}{
		{"settled history", request, true, false},
		{"different reserved request", other.Request, true, true},
		{"load response already written", request, false, true},
	} {
		pilot, wire := newPilot(tc.pending)
		pilot.sessions[session].loading = tc.loading
		state = "running"
		stepMust(t, pilot.replayToolCards(ctx, ref, tc.active))
		assertCards(tc.name+" replay", wire, "tool_call:pending", "tool_call_update:in_progress")
		state = "done"
		stream(pilot, ref)
		assertCards(tc.name+" without handoff", wire, "tool_call:pending", "tool_call_update:completed")
	}
}

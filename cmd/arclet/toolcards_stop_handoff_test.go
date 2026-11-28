package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

func TestACPStopKeepsReplayedCardForFinalPoll(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const session = acp.SessionId("fixture")
	ref := acpTurnRef{Session: session, Request: "original"}
	const base = "http://arclet/session/fixture"
	const livePath = "GET /session/fixture/original/live?attempt=0&offset=0"
	const cancelPath = "POST /session/fixture/original/cancel"
	var requests []string
	client := &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
		path := r.Method + " " + r.URL.RequestURI()
		requests = append(requests, path)
		var body string
		switch {
		case path == livePath && len(requests) == 1:
			body = `{"request":"original","state":"running","tools":[{"id":"card-1","title":"Fixture card","kind":"read","status":"in_progress"}]}`
		case path == cancelPath && len(requests) == 2:
			body = `{"request":"original","state":"cancelled"}`
		case path == livePath && len(requests) == 3:
			body = `{"request":"original","state":"cancelled","tools":[{"id":"card-1","title":"Fixture card","kind":"read","status":"failed"}]}`
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	in, peer := io.Pipe()
	var out bytes.Buffer
	state := &acpSession{loading: true, request: ref.Request}
	pilot := &acpPilot{ctx: ctx, client: client, initialized: true, sessions: map[acp.SessionId]*acpSession{session: state}}
	pilot.conn = acp.NewConnection(pilot.handle, &out, in)
	defer func() {
		_ = peer.Close()
		_ = in.Close()
		select {
		case <-pilot.conn.Done():
		case <-time.After(time.Second):
			t.Error("fixture ACP connection did not close")
		}
	}()
	stepMust(t, pilot.replayToolCards(ctx, ref, true))
	// Set the state after the load reply and recovery admission check, just
	// before recoverApproval enters streamTurn. No approval watch is needed.
	state.loading = false
	posted := make(chan struct{})
	close(posted)
	state.posted = posted
	pilot.markStop(json.RawMessage(`{"sessionId":"fixture"}`))
	result, err := pilot.streamTurn(ctx, ref, base, nil, "", nil)
	pilot.cleanup.Wait()
	stepMust(t, err)
	if result.Request != ref.Request || result.State != "cancelled" {
		t.Fatalf("Stop settled %q as %q", result.Request, result.State)
	}
	if want := []string{livePath, cancelPath, livePath}; !slices.Equal(requests, want) {
		t.Fatalf("gateway requests = %v, want %v", requests, want)
	}

	var cards []string
	decoder := json.NewDecoder(&out)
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
			t.Fatal("unexpected ACP frame")
		}
		cards = append(cards, frame.Params.Update.Kind+":"+frame.Params.Update.Status)
	}
	if want := []string{"tool_call:pending", "tool_call_update:in_progress", "tool_call_update:failed"}; !slices.Equal(cards, want) {
		t.Fatalf("replay then Stop card frames = %v, want %v", cards, want)
	}
}

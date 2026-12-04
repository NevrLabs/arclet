package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWebExactTurnRecovery(t *testing.T) {
	var calls []string
	gateway := &http.Client{Transport: webFixtureTransport(func(r *http.Request) (*http.Response, error) {
		path := r.Method + " " + r.URL.RequestURI()
		calls = append(calls, path)
		if r.URL.Host != "arclet" || r.Body != nil {
			return nil, fmt.Errorf("unexpected recovery transport")
		}
		status, body := http.StatusOK, ""
		switch path {
		case "GET /session/chat-a/target":
			body = `{"request":"target","prompt":"Original prompt","state":"done","text":"Committed <b>literal</b> reply"}`
		case "GET /session/chat-b", "GET /session/chat-b/target":
			status, body = http.StatusNotFound, "fixture gateway detail"
		case "GET /session/chat-a/different":
			body = `{"request":"target","state":"done","text":"Unrelated reply"}`
		case "GET /session/chat-a/pending":
			body = `{"request":"pending","prompt":"Original pending prompt","state":"running"}`
		case "GET /session/chat-a/unknown":
			body = `{"request":"unknown","state":"unreported"}`
		case "GET /session/chat-a/redirect":
			return &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: http.Header{"Location": {"/session/chat-a/target"}}, Body: http.NoBody}, nil
		case "GET /session/chat-a/unavailable":
			status, body = http.StatusServiceUnavailable, "fixture gateway detail"
		case "GET /sessions?after=":
			status, body = http.StatusServiceUnavailable, "fixture gateway detail"
		case "GET /sessions?after=earlier":
			body = `["chat-a"]`
		case "GET /session/chat-a":
			body = `[{"request":"target","state":"done"},{"request":"sched-target","state":"done","text":"Scheduled reply"},{"request":"msg-target","state":"done","text":"Message reply"},{"request":"hermes:1","state":"done","text":"Archived reply"}]`
		default:
			return nil, fmt.Errorf("unexpected recovery route")
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	auth := newWebAuth("arclet.test", false, time.Now)
	handler := auth.handler(newWebPages(gateway))
	session, ok := auth.redeemCode(auth.issueCode())
	if !ok {
		t.Fatal("could not establish fixture session")
	}
	check := func(method, path string, signedIn bool, status int, wantCalls ...string) string {
		t.Helper()
		calls = nil
		r := httptest.NewRequest(method, "http://arclet.test"+path, nil)
		if signedIn {
			if method == http.MethodPost {
				// Reach the mux with otherwise valid browser write authorization.
				form := url.Values{"csrf": {auth.sessions[session].csrf}}.Encode()
				r = httptest.NewRequest(method, "http://arclet.test"+path, strings.NewReader(form))
				r.Header.Set("Origin", "http://arclet.test")
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			}
			r.AddCookie(&http.Cookie{Name: webCookieName, Value: session})
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Errorf("%s %s: got HTTP %d, want %d", method, path, w.Code, status)
		}
		if !slices.Equal(calls, wantCalls) {
			t.Errorf("%s %s: unexpected gateway traffic: %v", method, path, calls)
		}
		page := w.Body.String()
		for _, unexpected := range []string{"fixture gateway detail", "Unrelated reply", "<b>literal</b>"} {
			if strings.Contains(page, unexpected) {
				t.Errorf("%s %s: exposed content outside the recovery response", method, path)
			}
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Error("recovery result is cacheable")
		}
		return page
	}
	check(http.MethodGet, "/chat/chat-a/turn/target", false, http.StatusUnauthorized)
	page := check(http.MethodGet, "/chat/chat-a/turn/target", true, http.StatusOK, "GET /session/chat-a/target", "GET /sessions?after=")
	for _, text := range []string{"Original prompt", "Committed &lt;b&gt;literal&lt;/b&gt; reply", "Chat list unavailable."} {
		if !strings.Contains(page, text) {
			t.Errorf("recovery page missing %q", text)
		}
	}
	page = check(http.MethodGet, "/chat/chat-b", true, http.StatusNotFound, "GET /sessions?after=", "GET /session/chat-b")
	if !strings.Contains(page, "Chat not found") {
		t.Error("unknown chat did not report not found")
	}
	page = check(http.MethodGet, "/chat/chat-b/turn/target", true, http.StatusNotFound, "GET /session/chat-b/target")
	if !strings.Contains(page, "Do not resend") {
		t.Error("missing recovery row did not warn against resubmission")
	}
	for _, request := range []string{"different", "unknown", "redirect", "unavailable"} {
		check(http.MethodGet, "/chat/chat-a/turn/"+request, true, http.StatusServiceUnavailable, "GET /session/chat-a/"+request)
	}
	page = check(http.MethodGet, "/chat/chat-a/turn/pending", true, http.StatusOK, "GET /session/chat-a/pending", "GET /sessions?after=")
	if !strings.Contains(page, "Original pending prompt") || !strings.Contains(page, ">Working…</p>") || !strings.Contains(page, `href="/chat/chat-a/turn/pending">Refresh</a>`) {
		t.Error("pending recovery was not distinguishable from completed recovery")
	}
	check(http.MethodGet, "/chat/bad.id/turn/target", true, http.StatusBadRequest)
	check(http.MethodGet, "/chat/chat-a/turn/sched-target", true, http.StatusBadRequest)
	check(http.MethodGet, "/chat/chat-a/turn/msg-target", true, http.StatusBadRequest)
	check(http.MethodGet, "/chat/chat-a/turn/hermes:1", true, http.StatusBadRequest)
	check(http.MethodGet, "/chat/chat-a/turn/target?after=one&after=two", true, http.StatusBadRequest)
	check(http.MethodPost, "/chat/chat-a/turn/target", true, http.StatusMethodNotAllowed)
	page = check(http.MethodGet, "/chat/chat-a?after=earlier", true, http.StatusOK, "GET /sessions?after=earlier", "GET /session/chat-a", "GET /model/input-capabilities")
	if strings.Count(page, ">View turn</a>") != 1 || !strings.Contains(page, `href="/chat/chat-a/turn/target?after=earlier"`) {
		t.Error("chat should link only to the permitted native turn")
	}
	for _, text := range []string{"Scheduled reply", "Message reply", "Archived reply"} {
		if !strings.Contains(page, text) {
			t.Errorf("chat lost %q", text)
		}
	}
	page = check(http.MethodGet, "/chat/chat-a/turn/target?after=earlier", true, http.StatusOK, "GET /session/chat-a/target", "GET /sessions?after=earlier")
	if !strings.Contains(page, `href="/chat/chat-a?after=earlier">Back to chat</a>`) {
		t.Error("exact view did not preserve the chat cursor on return")
	}
}

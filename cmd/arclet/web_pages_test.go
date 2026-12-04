package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type webFixtureTransport func(*http.Request) (*http.Response, error)

func (f webFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWebPagesReadOnly(t *testing.T) {
	var calls []string
	client := &http.Client{Transport: webFixtureTransport(func(r *http.Request) (*http.Response, error) {
		path := r.Method + " " + r.URL.RequestURI()
		calls = append(calls, path)
		var body string
		switch path {
		case "GET /sessions?after=":
			body = `["weekend-kyoto","reading-list"]`
		case "GET /session/weekend-kyoto":
			body = `[{"request":"abc","state":"done","prompt":"What's a relaxed weekend in Kyoto?","text":"Spend Saturday in Higashiyama and Sunday in Arashiyama. <b>Plain text</b>"}]`
		case "GET /status":
			body = `{"runtime":"runtime-fixture"}`
		default:
			return nil, fmt.Errorf("unexpected call %s", path)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	h := newWebPages(nil, client)
	check := func(target string, want int, contains ...string) string {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		if w.Code != want {
			t.Fatalf("%s: got HTTP %d, want %d", target, w.Code, want)
		}
		page := w.Body.String()
		for _, text := range contains {
			if !strings.Contains(page, text) {
				t.Errorf("%s: missing %q", target, text)
			}
		}
		return page
	}
	page := check("/chat/weekend-kyoto", 200, "reading-list", "Higashiyama", "&lt;b&gt;Plain text&lt;/b&gt;")
	if strings.Contains(page, "<b>Plain text</b>") {
		t.Fatal("history rendered raw HTML")
	}
	if !slices.Equal(calls, []string{"GET /sessions?after=", "GET /session/weekend-kyoto", "GET /model/input-capabilities"}) {
		t.Fatalf("chat calls: %v", calls)
	}
	captureWebPage(t, "chats.html", page)
	calls = nil
	page = check("/settings", 200, "Connected", "Runtime settings are managed in the CLI")
	if strings.Contains(page, "runtime-fixture") || !slices.Equal(calls, []string{"GET /sessions?after=", "GET /status"}) {
		t.Fatalf("settings leaked runtime ID or called the wrong routes: %v", calls)
	}
	captureWebPage(t, "settings.html", page)
	calls = nil
	check("/chat/bad.id", 400)
	check("/settings/", 400)
	check("/models", 404)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/chat/weekend-kyoto", nil))
	if w.Code != http.StatusMethodNotAllowed || len(calls) != 0 {
		t.Fatalf("unapproved route or method reached gateway: %d %v", w.Code, calls)
	}
}

func TestWebPagesSettingsWithoutHistory(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		label  string
	}{
		{"connected", http.StatusOK, "Connected"},
		{"unavailable", http.StatusServiceUnavailable, "Unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			client := &http.Client{Transport: webFixtureTransport(func(r *http.Request) (*http.Response, error) {
				calls = append(calls, r.URL.RequestURI())
				status, body := http.StatusServiceUnavailable, `{"error":"fixture system detail"}`
				if r.URL.Path == "/status" && tc.status == http.StatusOK {
					status, body = tc.status, `{"runtime":"fixture-instance"}`
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			h := newWebPages(nil, client)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/settings", nil))
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), ">"+tc.label+"</dd>") {
				t.Fatalf("settings did not show gateway health independently: HTTP %d; calls %v", w.Code, calls)
			}
			if !slices.Equal(calls, []string{"/sessions?after=", "/status"}) ||
				!strings.Contains(w.Body.String(), "Chat list unavailable.") ||
				strings.Contains(w.Body.String(), "fixture system detail") {
				t.Fatalf("settings did not isolate the failed history read; calls %v", calls)
			}
		})
	}
}

func TestWebPagesChatPagination(t *testing.T) {
	var calls []string
	client := &http.Client{Transport: webFixtureTransport(func(r *http.Request) (*http.Response, error) {
		path := r.Method + " " + r.URL.RequestURI()
		calls = append(calls, path)
		var ids []string
		switch path {
		case "GET /sessions?after=":
			for i := 1; i <= sessionPageSize; i++ {
				ids = append(ids, fmt.Sprintf("chat-%02d", i))
			}
		case "GET /sessions?after=chat-50":
			ids = []string{"chat-51"}
		default:
			return nil, fmt.Errorf("unexpected gateway call %s", path)
		}
		body, err := json.Marshal(ids)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})}
	h := newWebPages(nil, client)
	get := func(path string, status int) string {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != status {
			t.Errorf("%s: HTTP %d, want %d", path, w.Code, status)
		}
		return w.Body.String()
	}
	first := get("/", http.StatusOK)
	if !strings.Contains(first, `href="/?after=chat-50"`) || strings.Contains(first, `/chat/chat-51`) {
		t.Error("first page did not offer the next cursor")
	}
	second := get("/?after=chat-50", http.StatusOK)
	if !strings.Contains(second, `href="/chat/chat-51?after=chat-50"`) || !strings.Contains(second, ">First page</a>") || strings.Contains(second, ">More chats</a>") {
		t.Error("last page did not render the extra chat and a way back")
	}
	get("/?after=not.valid", http.StatusBadRequest)
	get("/?after=chat-50&after=chat-49", http.StatusBadRequest)
	if !slices.Equal(calls, []string{"GET /sessions?after=", "GET /sessions?after=chat-50"}) {
		t.Errorf("unexpected gateway reads: %v", calls)
	}
}

func captureWebPage(t *testing.T, filename, page string) {
	t.Helper()
	dir := os.Getenv("ARCLET_TEST_WEB_CAPTURE")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(page), 0o600); err != nil {
		t.Fatal(err)
	}
}

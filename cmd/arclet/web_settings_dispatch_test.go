package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWebSettingsDispatchWithSend(t *testing.T) {
	const host = "arclet-test.localhost:48219"
	auth := newWebAuth(host, false, time.Now)
	gateway := &http.Client{Transport: webFixtureTransport(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("noncanonical Settings path reached the gateway: %s", r.URL.Path)
		return nil, nil
	})}
	h := auth.handler(newWebSubmit(auth, gateway))
	login := httptest.NewRequest(http.MethodPost, "http://"+host+"/login", strings.NewReader("code="+auth.issueCode()))
	login.Header.Set("Origin", "http://"+host)
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, login)
	cookies := w.Result().Cookies()
	if w.Code != http.StatusSeeOther || len(cookies) != 1 {
		t.Fatal("fixture login did not succeed")
	}
	for _, target := range []string{"/settings/chat-51/", "/settings//chat-51", "/settings/chat-51?"} {
		r := httptest.NewRequest(http.MethodGet, "http://"+host+target, nil)
		r.AddCookie(cookies[0])
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest || w.Header().Get("Location") != "" {
			t.Errorf("%s: got HTTP %d; want Settings refusal without redirect", target, w.Code)
		}
	}
}

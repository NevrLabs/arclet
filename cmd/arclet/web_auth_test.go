package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWebAuthBoundary(t *testing.T) {
	const host = "127.0.0.1:48219"
	const origin = "http://" + host
	now := time.Now()
	auth := newWebAuth(host, func() time.Time { return now })
	app := http.NewServeMux()
	app.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, webCSRF(r))
	})
	app.HandleFunc("POST /settings", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	handler := auth.handler(app)
	request := func(method, target, requestHost, requestOrigin string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, origin+target, strings.NewReader(form.Encode()))
		r.Host = requestHost
		if requestOrigin != "" {
			r.Header.Set("Origin", requestOrigin)
		}
		if form != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	status := func(got *httptest.ResponseRecorder, want int, step string) {
		t.Helper()
		if got.Code != want {
			t.Fatalf("%s: status %d, want %d", step, got.Code, want)
		}
	}
	code := auth.issueCode()
	form := url.Values{"code": {code}}
	status(request("GET", "/", host, "", nil, nil), 401, "anonymous root")
	status(request("GET", "/login", "other.invalid", "", nil, nil), 400, "foreign host")
	loginPage := request("GET", "/login?code="+code, host, "", nil, nil)
	status(loginPage, 200, "GET login page")
	if strings.Contains(loginPage.Body.String(), code) || len(loginPage.Result().Cookies()) != 0 {
		t.Fatal("GET login echoed or consumed authorization material")
	}
	if loginPage.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("query-bearing login page must not send a referrer")
	}
	canonical := request("GET", "/login", host, "", nil, nil)
	if canonical.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatal("canonical login page must preserve the browser form Origin without sending cross-origin referrers")
	}
	status(request("POST", "/login", host, "https://other.invalid", form, nil), 403, "foreign login origin")
	status(request("POST", "/login", host, "null", form, nil), 403, "opaque login origin")
	status(request("POST", "/login", host, "", form, nil), 403, "missing login origin")
	duplicate := httptest.NewRequest(http.MethodPost, origin+"/login", strings.NewReader(form.Encode()))
	duplicate.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	duplicate.Header["Origin"] = []string{origin, origin}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, duplicate)
	status(w, 403, "duplicate login origin")

	// The two exchanges compete for the same code. Exactly one may log in.
	var replies [2]*httptest.ResponseRecorder
	var wg sync.WaitGroup
	for i := range replies {
		wg.Go(func() { replies[i] = request("POST", "/login", host, origin, form, nil) })
	}
	wg.Wait()
	var cookie *http.Cookie
	for _, reply := range replies {
		if reply.Code == 403 {
			continue
		}
		status(reply, 303, "login")
		cookies := reply.Result().Cookies()
		if cookie != nil || len(cookies) != 1 {
			t.Fatal("one-time code did not create exactly one session")
		}
		cookie = cookies[0]
	}
	if cookie == nil || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Domain != "" || cookie.Path != "/" || cookie.Secure {
		t.Fatal("invalid loopback session cookie policy")
	}
	page := request("GET", "/", host, "", nil, cookie)
	status(page, 200, "authenticated root")
	csrf := page.Body.String()
	if csrf == "" || csrf == cookie.Value {
		t.Fatal("missing independent CSRF value")
	}
	mutation := url.Values{"csrf": {csrf}}
	status(request("POST", "/settings", host, origin, nil, cookie), 403, "missing CSRF")
	status(request("POST", "/settings", host, "https://other.invalid", mutation, cookie), 403, "foreign mutation origin")
	status(request("POST", "/settings?csrf="+csrf, host, origin, url.Values{"other": {"x"}}, cookie), 403, "CSRF in URL")
	status(request("POST", "/settings", host, origin, mutation, cookie), 204, "authenticated write")

	code = auth.issueCode()
	now = now.Add(5 * time.Minute)
	status(request("POST", "/login", host, origin, url.Values{"code": {code}}, nil), 403, "expired login code")
	now = now.Add(12 * time.Hour)
	status(request("GET", "/", host, "", nil, cookie), 401, "idle session")
}

func TestWebAuthAbsoluteExpiry(t *testing.T) {
	const origin = "http://arclet.example.test"
	now := time.Now().UTC().Truncate(time.Second)
	auth := newWebAuth("arclet.example.test", func() time.Time { return now })
	handler := auth.handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	login := httptest.NewRequest(http.MethodPost, origin+"/login", strings.NewReader(url.Values{"code": {auth.issueCode()}}.Encode()))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	login.Header.Set("Origin", origin)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, login)
	cookies := w.Result().Cookies()
	if w.Code != http.StatusSeeOther || len(cookies) != 1 || cookies[0].Secure || !cookies[0].Expires.Equal(now.Add(7*24*time.Hour)) {
		t.Fatal("loopback login did not issue an absolute-expiry cookie")
	}
	for hour := 1; hour <= 7*24; hour++ {
		now = now.Add(time.Hour)
		r := httptest.NewRequest(http.MethodGet, origin+"/", nil)
		r.AddCookie(cookies[0])
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		want := http.StatusNoContent
		if hour == 7*24 {
			want = http.StatusUnauthorized
		}
		if w.Code != want {
			t.Fatalf("active session at hour %d: status %d, want %d", hour, w.Code, want)
		}
	}
}

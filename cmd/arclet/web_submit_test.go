package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWebComposerScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil && os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("requires Node.js to exercise the embedded composer without a browser")
	}
	stepMust(t, err)
	out, err := exec.CommandContext(t.Context(), node, "web_submit_test.mjs").CombinedOutput()
	if err != nil {
		t.Fatalf("composer script: %v\n%s", err, out)
	}
	t.Logf("composer script:\n%s", out)
}

func TestWebChatComposer(t *testing.T) {
	t.Setenv("ARCLET_HOME", doctorHome(t))
	t.Setenv("ARCLET_WEB_UI", "1")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	socket, err := socketPath(false)
	stepMust(t, err)
	listener, err := net.Listen("unix", socket)
	stepMust(t, err)
	const prompt = "  hello 世界\n  "
	fallback := modelPair{Provider: "fixture", Model: "small"}
	large := modelPair{Provider: "fixture", Model: "large"}
	var mu sync.Mutex
	var saved *modelPair
	var sessions []string
	var posts, puts atomic.Int32
	var failPut atomic.Bool
	entered, release := make(chan string, 1), make(chan struct{})
	gateway := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(status int, body any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(body)
		}
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/sessions" || r.URL.Path == "/status"):
			// The chat list and health are independent of the composer.
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case r.Method == http.MethodHead && strings.HasSuffix(r.URL.Path, "/history/page"):
			if r.URL.Path == "/session/chat-fixture/history/page" {
				w.WriteHeader(http.StatusOK)
			} else {
				http.NotFound(w, r)
			}
			return
		case r.Method == http.MethodGet && r.URL.Path == "/session/chat-fixture":
			reply(http.StatusOK, []turn{{Request: "earlier", Prompt: "Earlier prompt", State: "done", Text: "Earlier reply"}})
			return
		case r.Method == http.MethodGet && r.URL.Path == "/model/input-capabilities":
			w.Header().Set(modelPickerHeader, "1")
			reply(http.StatusOK, map[string]bool{"image": false, "text_file": false})
			return
		case r.URL.Path == "/models/session/chat-fixture" && (r.Method == http.MethodGet || r.Method == http.MethodPut):
			mu.Lock()
			defer mu.Unlock()
			if r.Method == http.MethodPut {
				puts.Add(1)
				if failPut.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				var update modelUpdate
				if json.NewDecoder(r.Body).Decode(&update) != nil {
					t.Error("model update was not JSON")
				}
				saved = nil
				if !update.Inherit {
					saved = &modelPair{Provider: update.Provider, Model: update.Model}
				}
			}
			v := modelView{modelCatalog: modelCatalog{Default: fallback, Providers: []modelProvider{{ID: "fixture", Models: []modelEntry{
				{ID: "small", Label: "Fixture Small", ContextTokens: 8192},
				{ID: "large", Label: "Fixture <Large>", ContextTokens: 1 << 20},
			}}}}, Saved: saved, Effective: &fallback, Status: "inherited"}
			if saved != nil {
				v.Effective, v.Status = saved, "selected"
			}
			reply(http.StatusOK, v)
			return
		}
		session, ok := strings.CutPrefix(r.URL.Path, "/session/")
		if r.Method != http.MethodPost || !ok || !validID(session) {
			t.Error("unexpected gateway request")
			http.NotFound(w, r)
			return
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 2 || body["prompt"] != prompt || !webTurnID(body["request"]) {
			t.Error("gateway body is not the exact plain text request")
			http.Error(w, "Fixture mismatch", http.StatusBadRequest)
			return
		}
		mu.Lock()
		sessions = append(sessions, session)
		mu.Unlock()
		switch posts.Add(1) {
		case 1:
			entered <- body["request"]
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		case 2:
			// An otherwise perfect receipt with HTTP 200 is not an admission ACK.
			reply(http.StatusOK, turn{Request: body["request"], State: "accepted"})
			return
		case 3:
		case 4:
			// A 202 that names another request is not this turn's admission.
			reply(http.StatusAccepted, turn{Request: strings.Repeat("0", 32), State: "accepted"})
			return
		case 5:
			refusal, _ := modelRefusalForCode("unknown_model")
			reply(http.StatusUnprocessableEntity, struct {
				Request string `json:"request"`
				modelRefusal
			}{body["request"], refusal})
			return
		default:
			t.Error("unexpected additional gateway submission")
		}
		reply(http.StatusAccepted, turn{Request: body["request"], State: "accepted"})
	})}
	go func() { _ = gateway.Serve(listener) }()
	defer gateway.Close()
	ready, done := make(webReadyOutput, 1), make(chan error, 1)
	go func() { done <- run(ctx, []string{"web", "serve"}, strings.NewReader(""), ready) }()
	defer func() { cancel(); stepMust(t, <-done) }()
	var loginURL string
	select {
	case loginURL = <-ready:
	case <-ctx.Done():
		t.Fatal("web listener did not announce readiness")
	}
	login, err := url.Parse(loginURL)
	stepMust(t, err)
	origin := "http://" + login.Host
	transport := &http.Transport{DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
		if addr != login.Host {
			return nil, io.ErrUnexpectedEOF
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp4", net.JoinHostPort("127.0.0.1", login.Port()))
	}}
	defer transport.CloseIdleConnections()
	jar, err := cookiejar.New(nil)
	stepMust(t, err)
	client := &http.Client{Jar: jar, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	type response struct {
		status         int
		body, location string
		header         http.Header
		err            error
	}
	do := func(method, path, from string, form url.Values) response {
		r, err := http.NewRequestWithContext(ctx, method, origin+path, strings.NewReader(form.Encode()))
		if err != nil {
			return response{err: err}
		}
		if method == http.MethodPost {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if from != "" {
				r.Header.Set("Origin", from)
			}
		}
		res, err := client.Do(r)
		if err != nil {
			return response{err: err}
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		return response{res.StatusCode, string(body), res.Header.Get("Location"), res.Header, err}
	}
	check := func(res response, want int) response {
		t.Helper()
		stepMust(t, res.err)
		if res.status != want {
			t.Fatalf("HTTP %d, want %d", res.status, want)
		}
		return res
	}
	var code bytes.Buffer
	stepMust(t, run(ctx, []string{"web", "login"}, strings.NewReader(""), &code))
	check(do(http.MethodPost, "/login", origin, url.Values{"code": {strings.TrimSpace(code.String())}}), http.StatusSeeOther)

	// Rendering a chat or the new-chat page allocates nothing and writes nothing.
	composer := func(path, session string) (response, string, string) {
		t.Helper()
		page := check(do(http.MethodGet, path, "", nil), http.StatusOK)
		form := regexp.MustCompile(`<form id="compose"[^>]*>`).FindString(page.body)
		offer := regexp.MustCompile(`data-offer="/chat/(` + session + `)/offer"`).FindStringSubmatch(form)
		csrf := regexp.MustCompile(`data-csrf="([0-9a-f]{32})"`).FindStringSubmatch(form)
		if !strings.Contains(form, `method="dialog"`) || len(offer) != 2 || len(csrf) != 2 {
			t.Fatalf("%s: page has no composer", path)
		}
		if !regexp.MustCompile(`<textarea id="prompt"[^>]*\bdisabled\b`).MatchString(page.body) || !regexp.MustCompile(`<button id="send"[^>]*\bdisabled\b`).MatchString(page.body) ||
			strings.Contains(page.body, `name="prompt"`) || !strings.Contains(page.body, "<noscript>") {
			t.Fatalf("%s: composer can submit natively or without its script", path)
		}
		ids := map[string]bool{}
		for _, m := range regexp.MustCompile(`\sid="([^"]+)"`).FindAllStringSubmatch(page.body, -1) {
			if ids[m[1]] {
				t.Fatalf("%s: duplicate element id %q would misdirect the script", path, m[1])
			}
			ids[m[1]] = true
		}
		_, tail, open := strings.Cut(page.body, "<script>")
		script, _, closed := strings.Cut(tail, "</script>")
		digest := sha256.Sum256([]byte(script))
		policy := page.header.Get("Content-Security-Policy")
		if !open || !closed || !strings.Contains(policy, "script-src 'sha256-"+base64.StdEncoding.EncodeToString(digest[:])+"'") ||
			!strings.Contains(policy, "connect-src 'self'") || !strings.Contains(policy, "form-action 'self'") {
			t.Fatalf("%s: composer policy does not match the rendered script", path)
		}
		return page, offer[1], csrf[1]
	}
	page, _, csrf := composer("/chat/chat-fixture", "chat-fixture")
	if !strings.Contains(page.body, "Earlier reply") || !strings.Contains(page.body, `action="/chat/chat-fixture/model"`) || !strings.Contains(page.body, `value="fixture:large"`) ||
		!strings.Contains(page.body, "Fixture &lt;Large&gt;") || strings.Contains(page.body, "Fixture <Large>") ||
		!strings.Contains(page.body, "Fixture Small has no thinking levels to choose from.") || !strings.Contains(page.body, `href="/settings/chat-fixture"`) ||
		page.header.Get("Referrer-Policy") != "same-origin" {
		t.Fatal("existing chat composer lacks its model picker")
	}
	landing, minted, _ := composer("/", "[0-9a-f]{32}")
	foreign := strings.Repeat("a", 32)
	if minted == foreign {
		foreign = strings.Repeat("b", 32)
	}
	if res := do(http.MethodPost, "/chat/"+foreign+"/offer", origin, url.Values{"csrf": {csrf}}); res.err != nil || res.status != http.StatusNotFound {
		t.Errorf("foreign chat offer: HTTP %d, want 404", res.status)
	}
	if strings.Contains(landing.body, `/model"`) || !strings.Contains(landing.body, "Default model") || landing.header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("new chat offered a model write before its first turn")
	}
	settings := check(do(http.MethodGet, "/settings", "", nil), http.StatusOK)
	if p := settings.header.Get("Content-Security-Policy"); strings.Contains(p, "script-src") || strings.Contains(p, "connect-src") || strings.Contains(settings.body, "<script>") {
		t.Fatal("Settings received composer script permissions")
	}
	if posts.Load() != 0 || puts.Load() != 0 {
		t.Fatal("rendering pages wrote to the gateway")
	}

	offer := func(session string) string {
		t.Helper()
		res := check(do(http.MethodPost, "/chat/"+session+"/offer", origin, url.Values{"csrf": {csrf}}), http.StatusOK)
		if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(res.body) || !strings.HasPrefix(res.header.Get("Content-Type"), "text/plain") {
			t.Fatal("offer did not return one request ID")
		}
		return res.body
	}
	for _, tc := range []struct {
		path, from string
		form       url.Values
		status     int
	}{
		{"/chat/chat-fixture/offer", "", url.Values{"csrf": {csrf}}, http.StatusForbidden},
		{"/chat/chat-fixture/offer", "http://different.localhost", url.Values{"csrf": {csrf}}, http.StatusForbidden},
		{"/chat/chat-fixture/offer", origin, url.Values{"csrf": {"wrong"}}, http.StatusForbidden},
		{"/chat/chat-fixture/offer", origin, url.Values{"csrf": {csrf}, "prompt": {prompt}}, http.StatusBadRequest},
		{"/chat/chat-fixture/offer?", origin, url.Values{"csrf": {csrf}}, http.StatusBadRequest},
		{"/chat/bad.id/offer", origin, url.Values{"csrf": {csrf}}, http.StatusBadRequest},
	} {
		check(do(http.MethodPost, tc.path, tc.from, tc.form), tc.status)
	}
	id := offer("chat-fixture")
	path := "/chat/chat-fixture/turn/" + id + "/send"
	form := func(text string) url.Values { return url.Values{"csrf": {csrf}, "prompt": {text}} }
	for _, tc := range []struct {
		path, from, text string
		status           int
	}{
		{path, "", prompt, http.StatusForbidden},
		{path, "http://different.localhost", prompt, http.StatusForbidden},
		{path + "?", origin, prompt, http.StatusBadRequest},
		{path, origin, " \t\n\u2003 ", http.StatusBadRequest},
		{path, origin, strings.Repeat("x", 17<<10), http.StatusRequestEntityTooLarge},
		{path, origin, strings.Repeat("%", 24<<10), http.StatusRequestEntityTooLarge},
		{path, origin, "a\x00b", http.StatusBadRequest},
		{path, origin, "\xff", http.StatusBadRequest},
		{strings.Replace(path, "chat-fixture", "other", 1), origin, prompt, http.StatusConflict},
	} {
		check(do(http.MethodPost, tc.path, tc.from, form(tc.text)), tc.status)
	}
	for _, command := range []string{"/memory", "/status"} {
		res := check(do(http.MethodPost, path, origin, form(command)), http.StatusBadRequest)
		if !strings.Contains(res.body, "Commands are not available in the web UI; use the CLI") {
			t.Fatalf("%s: missing command refusal", command)
		}
	}
	if posts.Load() != 0 {
		t.Fatal("a locally refused request called the gateway")
	}

	// Two concurrent sends of one offer reach the gateway once.
	first := make(chan response, 1)
	go func() { first <- do(http.MethodPost, path, origin, form(prompt)) }()
	select {
	case sent := <-entered:
		if sent != id {
			t.Fatal("gateway saw a different request ID")
		}
	case res := <-first:
		t.Fatalf("first send returned HTTP %d before entering gateway", res.status)
	case <-ctx.Done():
		t.Fatal("first send did not reach gateway")
	}
	check(do(http.MethodPost, path, origin, form(prompt)), http.StatusConflict)
	close(release)
	check(<-first, http.StatusAccepted)
	path = "/chat/chat-fixture/turn/" + offer("chat-fixture") + "/send"
	check(do(http.MethodPost, path, origin, form(prompt)), http.StatusServiceUnavailable)
	check(do(http.MethodPost, path, origin, form(prompt)), http.StatusConflict)
	check(do(http.MethodPost, "/chat/"+minted+"/turn/"+offer(minted)+"/send", origin, form(prompt)), http.StatusAccepted)
	path = "/chat/chat-fixture/turn/" + offer("chat-fixture") + "/send"
	check(do(http.MethodPost, path, origin, form(prompt)), http.StatusServiceUnavailable)
	check(do(http.MethodPost, path, origin, form(prompt)), http.StatusConflict)
	mu.Lock()
	if posts.Load() != 4 || len(sessions) != 4 || sessions[2] != minted {
		t.Fatalf("gateway saw %d submissions, want 4 with the minted chat third", posts.Load())
	}
	mu.Unlock()

	path = "/chat/chat-fixture/turn/" + offer("chat-fixture") + "/send"
	refused := check(do(http.MethodPost, path, origin, form(prompt)), http.StatusUnprocessableEntity)
	if want, _ := modelRefusalForCode("unknown_model"); strings.TrimSpace(refused.body) != want.Message {
		t.Fatal("web did not preserve the recognized model refusal")
	}
	check(do(http.MethodPost, path, origin, form(prompt)), http.StatusConflict)

	// The picker writes through the adopted Settings validation and returns to the chat.
	for _, step := range []struct {
		choice string
		want   *modelPair
	}{{"fixture:large", &large}, {"inherit", nil}} {
		res := check(do(http.MethodPost, "/chat/chat-fixture/model", origin, url.Values{"csrf": {csrf}, "choice": {step.choice}}), http.StatusSeeOther)
		mu.Lock()
		got := saved
		mu.Unlock()
		if res.location != "/chat/chat-fixture" || (got == nil) != (step.want == nil) || got != nil && *got != *step.want {
			t.Fatal("picker did not save the choice and return to the chat")
		}
		page, _, _ = composer("/chat/chat-fixture", "chat-fixture")
		if current := regexp.MustCompile(`<button[^>]*aria-pressed="true"[^>]*>`).FindAllString(page.body, -1); len(current) != 1 || !strings.Contains(current[0], `value="`+step.choice+`"`) {
			t.Fatal("picker did not mark exactly the saved choice")
		}
	}
	for _, tc := range []struct {
		path   string
		form   url.Values
		status int
	}{
		{"/chat/chat-fixture/model", url.Values{"csrf": {"wrong"}, "choice": {"inherit"}}, http.StatusForbidden},
		{"/chat/chat-fixture/model?", url.Values{"csrf": {csrf}, "choice": {"inherit"}}, http.StatusBadRequest},
		{"/chat/chat-fixture/model", url.Values{"csrf": {csrf}, "choice": {"bad"}}, http.StatusBadRequest},
		{"/chat/chat-fixture/model", url.Values{"csrf": {csrf}, "choice": {"fixture:missing"}}, http.StatusUnprocessableEntity},
	} {
		check(do(http.MethodPost, tc.path, origin, tc.form), tc.status)
	}
	failPut.Store(true)
	if res := check(do(http.MethodPost, "/chat/chat-fixture/model", origin, url.Values{"csrf": {csrf}, "choice": {"fixture:large"}}), http.StatusServiceUnavailable); !strings.Contains(res.body, `href="/settings/chat-fixture"`) {
		t.Fatal("unconfirmed picker write did not link to the Settings readback")
	}
	failPut.Store(false)
	if puts.Load() != 3 {
		t.Fatalf("gateway saw %d model writes, want 3", puts.Load())
	}

	path = "/chat/chat-fixture/turn/" + offer("chat-fixture") + "/send"
	stepMust(t, run(ctx, []string{"web", "logout", "--all"}, strings.NewReader(""), io.Discard))
	check(do(http.MethodPost, path, origin, form(prompt)), http.StatusUnauthorized)
	check(do(http.MethodPost, "/chat/chat-fixture/offer", origin, url.Values{"csrf": {csrf}}), http.StatusUnauthorized)
	if posts.Load() != 5 {
		t.Fatal("revoked offer called the gateway")
	}
}

// Use the production router and auth with a manual clock, not a listening service.
func TestWebOfferLifecycle(t *testing.T) {
	now := time.Unix(1000, 0)
	const host = "arclet-fixture.localhost"
	calls := 0
	gateway := &http.Client{Transport: webFixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody}, nil
		}
		if r.Method == http.MethodHead {
			status := http.StatusNotFound
			if r.URL.Path == "/session/fixture/history/page" {
				status = http.StatusOK
			}
			return &http.Response{StatusCode: status, Body: http.NoBody}, nil
		}
		calls++
		var in turn
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || r.URL.String() != "http://arclet/session/fixture" || in.Prompt != "fixture text" {
			t.Fatal("unexpected upstream request")
		}
		body, err := json.Marshal(turn{Request: in.Request, State: "accepted"})
		stepMust(t, err)
		return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})}
	start := func() *webAuth { return newWebAuth(host, func() time.Time { return now }) }
	auth := start()
	login := func(a *webAuth) string {
		t.Helper()
		id, ok := a.redeemCode(a.issueCode())
		if !ok {
			t.Fatal("fixture login failed")
		}
		return id
	}
	owner, other := login(auth), login(auth)
	handler := func(a *webAuth) http.Handler { return a.handler(newWebSubmit(a, gateway)) }
	h := handler(auth)
	do := func(h http.Handler, a *webAuth, method, path, user string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var body io.Reader
		if form != nil {
			if form.Get("csrf") == "" {
				form.Set("csrf", a.sessions[user].csrf)
			}
			body = strings.NewReader(form.Encode())
		}
		r := httptest.NewRequest(method, "http://"+host+path, body)
		r.AddCookie(&http.Cookie{Name: webCookieName, Value: user})
		if body != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", "http://"+host)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	offer := func(h http.Handler, a *webAuth, user string, status int) string {
		t.Helper()
		w := do(h, a, http.MethodPost, "/chat/fixture/offer", user, url.Values{})
		if w.Code != status {
			t.Fatalf("offer returned HTTP %d, want %d", w.Code, status)
		}
		return w.Body.String()
	}
	send := func(h http.Handler, a *webAuth, user, id string, status int) {
		t.Helper()
		if w := do(h, a, http.MethodPost, "/chat/fixture/turn/"+id+"/send", user, url.Values{"prompt": {"fixture text"}}); w.Code != status {
			t.Fatalf("send returned HTTP %d, want %d", w.Code, status)
		}
	}
	for _, path := range []string{"/", "/chat/fixture"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			do(h, auth, method, path, owner, nil)
		}
	}
	if len(auth.offers) != 0 || calls != 0 {
		t.Fatal("rendering a composer allocated an offer or sent a turn")
	}
	if len(auth.newChats) != 1 {
		t.Fatal("only GET / should reserve a draft chat")
	}
	for draft := range auth.newChats {
		path := "/chat/" + draft + "/offer"
		if res := do(h, auth, http.MethodPost, path, other, url.Values{}); res.Code != http.StatusNotFound {
			t.Fatalf("another login could offer on a draft: HTTP %d", res.Code)
		}
	}
	older := offer(h, auth, owner, http.StatusOK)
	now = now.Add(time.Second)
	live := offer(h, auth, owner, http.StatusOK)
	for range webOfferLimit - 2 {
		offer(h, auth, owner, http.StatusOK)
	}
	offer(h, auth, owner, http.StatusServiceUnavailable)
	if len(auth.offers) != webOfferLimit || calls != 0 {
		t.Fatal("capacity refusal changed offer count or called gateway")
	}
	now = now.Add(webOfferLifetime - time.Second)
	send(h, auth, owner, older, http.StatusConflict)
	send(h, auth, other, live, http.StatusConflict)
	if w := do(h, auth, http.MethodPost, "/chat/fixture/turn/"+live+"/send", owner, url.Values{"csrf": {"wrong-fixture-csrf"}, "prompt": {"fixture text"}}); w.Code != http.StatusForbidden || calls != 0 {
		t.Fatal("expired, foreign or wrong-CSRF send reached the gateway")
	}
	offer(h, auth, owner, http.StatusOK)
	send(h, auth, owner, live, http.StatusAccepted)
	send(h, auth, owner, live, http.StatusConflict)
	if calls != 1 {
		t.Fatal("unexpired offer did not survive capacity refusal or was admitted twice")
	}
	stale := offer(h, auth, owner, http.StatusOK)
	auth.revokeAll()
	if len(auth.offers) != 0 || len(auth.newChats) != 0 {
		t.Fatal("revocation retained outstanding offers or new chats")
	}
	renewed := login(auth)
	send(h, auth, renewed, stale, http.StatusConflict)
	replaced := offer(h, auth, renewed, http.StatusOK)
	fresh := start()
	freshHandler, freshOwner := handler(fresh), login(fresh)
	send(freshHandler, fresh, freshOwner, replaced, http.StatusConflict)
	send(freshHandler, fresh, freshOwner, offer(freshHandler, fresh, freshOwner, http.StatusOK), http.StatusAccepted)
	if calls != 2 {
		t.Fatal("revoked or stale offer reached gateway, or fresh offer was refused")
	}
}

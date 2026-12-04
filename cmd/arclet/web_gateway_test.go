package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
)

// Exercise the authenticated web routes without a second listener; the existing
// CLI tests cover the listener, while this client talks to the real Unix gateway.
func webGatewayBrowser(t *testing.T, gateway *http.Client) func(string, string, url.Values) *httptest.ResponseRecorder {
	t.Helper()
	const host = "arclet-fixture.localhost"
	const origin = "http://" + host
	auth := newWebAuth(host, time.Now)
	handler := auth.handler(newWebSubmit(auth, gateway))
	var cookie *http.Cookie
	send := func(method, path string, form url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), method, origin+path, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", origin)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	login := send(http.MethodPost, "/login", url.Values{"code": {auth.issueCode()}})
	cookies := login.Result().Cookies()
	if login.Code != http.StatusSeeOther || len(cookies) != 1 {
		t.Fatal("fixture sign-in failed")
	}
	cookie = cookies[0]
	return func(method, path string, form url.Values) *httptest.ResponseRecorder {
		if method == http.MethodPost {
			if form == nil {
				form = make(url.Values)
			}
			form.Set("csrf", auth.sessions[cookie.Value].csrf)
		}
		return send(method, path, form)
	}
}

func webGatewaySend(t *testing.T, browser func(string, string, url.Values) *httptest.ResponseRecorder, session, prompt string) (request, exact string) {
	t.Helper()
	chat := "/chat/" + session
	offer := browser(http.MethodPost, chat+"/offer", nil)
	id := offer.Body.String()
	if offer.Code != http.StatusOK || !webTurnID(id) {
		t.Fatalf("web offer failed: HTTP %d", offer.Code)
	}
	exact = chat + "/turn/" + id
	if got := browser(http.MethodPost, exact+"/send", url.Values{"prompt": {prompt}}); got.Code != http.StatusAccepted {
		t.Fatalf("web admission failed: HTTP %d", got.Code)
	}
	return id, exact
}

func TestWebGatewayApprovalModes(t *testing.T) {
	f := newWorkspaceACP(t)
	client, _ := f.start()
	p := connectACPPeer(t, f.ctx, client)
	browser := webGatewayBrowser(t, client)
	if page := browser(http.MethodGet, "/chat/unknown-fixture", nil); page.Code != http.StatusNotFound {
		t.Fatalf("unknown chat against real gateway returned HTTP %d", page.Code)
	}
	for _, tc := range []struct{ name, mode, root, prompt, want string }{
		{"ask", engine.ApprovalAsk, f.a, "edit", "project-A"},
		{"marker", engine.ApprovalAcceptEdits, f.b, "edit masked value", "project-B"},
		{"accept-edits", engine.ApprovalAcceptEdits, f.b, "edit", "edited"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := f.open(p, 2, tc.root).Result.SessionID
			base := "http://arclet/session/" + session
			if page := browser(http.MethodGet, "/chat/"+session, nil); page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "No turns in this chat yet.") {
				t.Fatalf("existing chat without history did not render: HTTP %d", page.Code)
			}
			var mode approvalMode
			stepMust(t, exchangeEditor(f.ctx, client, http.MethodPut, base+"/approval-mode", approvalMode{tc.mode}, &mode, "", http.StatusOK))
			if mode.Mode != tc.mode {
				t.Fatal("gateway did not confirm the fixture approval mode")
			}
			id, exact := webGatewaySend(t, browser, session, tc.prompt)
			if tc.mode == engine.ApprovalAsk {
				stepWait(t, "durable browser turn approval wait", func() bool {
					var pending bool
					return f.db.QueryRow(f.ctx, `SELECT EXISTS (SELECT FROM arclet_core.task WHERE session_id=$1
						AND kind='tool' AND state='sleeping' AND jsonb_typeof(checkpoint->'approval')='object')`, session).Scan(&pending) == nil && pending
				})
				page := browser(http.MethodGet, exact, nil)
				if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "use a supported client if approval is needed") {
					t.Fatal("exact turn did not explain the unavailable approval UI")
				}
			} else {
				result, err := waitTurn(f.ctx, client, base, id)
				stepMust(t, err)
				if result.Text != "fixture complete" || result.Error != "" {
					t.Fatal("web turn did not complete")
				}
			}
			var children, intents int
			stepMust(t, f.db.QueryRow(f.ctx, `SELECT count(*) FROM arclet_core.task WHERE session_id=$1 AND kind='tool'`, session).Scan(&children))
			stepMust(t, f.db.QueryRow(f.ctx, `SELECT count(*) FROM arclet_core.intent i JOIN arclet_core.task t ON t.id=i.task_id WHERE t.session_id=$1`, session).Scan(&intents))
			wantChildren, wantIntents := 1, 0
			switch tc.name {
			case "marker":
				wantChildren = 0
			case "accept-edits":
				wantIntents = 1
			}
			data, err := os.ReadFile(filepath.Join(tc.root, "same.txt"))
			stepMust(t, err)
			if children != wantChildren || intents != wantIntents || string(data) != tc.want {
				t.Fatalf("wrong browser effect: children=%d, intents=%d, file=%q", children, intents, data)
			}
		})
	}
}

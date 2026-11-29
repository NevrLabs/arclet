package openai

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestPlanLoginCallback(t *testing.T) {
	for _, tc := range []struct {
		name, issued, replyID string
		denied                bool
	}{
		{name: "registration", replyID: "oaiapp_fixture"},
		{name: "returning", issued: "oaiapp_fixture"},
		{name: "denied", denied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			var auth *url.URL
			var redirect string
			login, err := awaitPlanLogin(ctx, "urn:uuid:fixture", tc.issued, func(ctx context.Context, raw string) error {
				var err error
				auth, err = url.Parse(raw)
				if err != nil || auth.Scheme != "https" || auth.Host != "auth.openai.com" || auth.Path != "/api/accounts/authorize" {
					t.Fatal("wrong authorization endpoint")
				}
				q := auth.Query()
				id, hint := tc.issued, ""
				if id == "" {
					id, hint = "dynamic_agent_client", "Arclet"
				}
				if q.Get("client_id") != id || q.Get("agent_name_hint") != hint || q.Get("ext_agent_host_id") != "urn:uuid:fixture" || q.Get("response_type") != "code" || q.Get("resource") != "https://api.openai.com/v1" || q.Get("scope") != "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct" || q.Get("code_challenge_method") != "S256" || q.Get("state") == "" || q.Get("nonce") == "" || q.Get("state") == q.Get("nonce") {
					t.Fatal("incorrect sign-in parameters")
				}
				redirect = q.Get("redirect_uri")
				u, err := url.Parse(redirect)
				if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/auth/callback" {
					t.Fatal("incorrect loopback redirect")
				}
				state := url.QueryEscape(q.Get("state"))
				call := func(method, host, query string, want int) {
					t.Helper()
					req, err := http.NewRequestWithContext(ctx, method, redirect+"?"+query, nil)
					if err != nil {
						t.Fatal("cannot construct callback")
					}
					req.Host = host
					res, err := httpClient.Do(req)
					if err != nil {
						t.Fatal("callback not reachable")
					}
					body, readErr := io.ReadAll(res.Body)
					res.Body.Close()
					if readErr != nil || res.StatusCode != want || strings.Contains(string(body), "fixture-code") || strings.Contains(string(body), q.Get("state")) {
						t.Fatalf("invalid callback reply: status=%d want=%d", res.StatusCode, want)
					}
				}
				good := "state=" + state + "&code=fixture-code"
				if tc.replyID != "" {
					good += "&client_id=" + tc.replyID
				}
				call(http.MethodGet, u.Host, "state=wrong&code=fixture-code", http.StatusBadRequest)
				call(http.MethodGet, u.Host, good+"&state="+state, http.StatusBadRequest)
				call(http.MethodGet, u.Host, "state="+state+"&code=fixture-code&client_id=dynamic_agent_client", http.StatusBadRequest)
				call(http.MethodPost, u.Host, good, http.StatusBadRequest)
				call(http.MethodGet, "wrong.test", good, http.StatusBadRequest)
				if tc.denied {
					good = "state=" + state + "&error=access_denied"
				}
				call(http.MethodGet, u.Host, good, http.StatusOK)
				call(http.MethodGet, u.Host, good, http.StatusBadRequest)
				return nil
			})
			if tc.denied {
				if !errors.Is(err, errPlanDenied) || login != (planLogin{}) {
					t.Fatal("consent denial returned usable callback data")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			challenge := sha256.Sum256([]byte(login.verifier))
			if login.clientID != "oaiapp_fixture" || login.code != "fixture-code" || login.redirect != redirect || login.nonce != auth.Query().Get("nonce") || len(login.verifier) < 43 || base64.RawURLEncoding.EncodeToString(challenge[:]) != auth.Query().Get("code_challenge") || strings.Contains(auth.RawQuery, login.verifier) {
				t.Fatal("callback not bound to the exact authorization attempt")
			}
			u, _ := url.Parse(redirect)
			conn, dialErr := (&net.Dialer{}).DialContext(ctx, "tcp4", u.Host)
			if dialErr == nil {
				conn.Close()
				t.Fatal("callback listener survived return")
			}
		})
	}
}

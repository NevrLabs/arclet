package openai

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

func TestPlanExchange(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const subject = "fixture-subject"
	const marker = "fixture-token-body-marker"
	for _, name := range []string{"registration", "returning", "wrong_account", "issuer", "audience", "nonce", "expired", "no_subject", "signature", "missing_plan", "missing_resource", "wrong_type", "missing_refresh", "negative_expiry", "invalid_grant", "bad_json", "oversized", "token_redirect", "jwks_redirect", "jwks_oversized"} {
		t.Run(name, func(t *testing.T) {
			const clientID = "oaiapp_fixture"
			issued := ""
			wantSubject := ""
			if name == "returning" || name == "wrong_account" {
				issued = clientID
			}
			login, err := awaitPlanLogin(t.Context(), "urn:uuid:fixture", issued, func(ctx context.Context, raw string) error {
				auth, err := url.Parse(raw)
				if err != nil {
					return err
				}
				q := auth.Query()
				callback := url.Values{"state": {q.Get("state")}, "code": {"fixture-code"}}
				if issued == "" {
					callback.Set("client_id", clientID)
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, q.Get("redirect_uri")+"?"+callback.Encode(), nil)
				if err != nil {
					return err
				}
				resp, err := httpClient.Do(req)
				if err != nil {
					return err
				}
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Errorf("fixture callback refused: status=%d", resp.StatusCode)
				}
				return nil
			})
			if err != nil {
				t.Fatal("fixture could not complete the loopback callback")
			}
			wantForm := url.Values{
				"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {"fixture-code"},
				"redirect_uri": {login.redirect}, "code_verifier": {login.verifier}, "resource": {"https://api.openai.com/v1"},
			}
			claims := map[string]any{"sub": subject, "iss": "https://auth.openai.com", "aud": login.clientID, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": login.nonce}
			switch name {
			case "returning":
				wantSubject = subject
			case "wrong_account":
				wantSubject = "other-subject"
			case "issuer":
				claims["iss"] = "https://issuer.invalid"
			case "audience":
				claims["aud"] = "oaiapp_other"
			case "nonce":
				claims["nonce"] = "other-nonce"
			case "expired":
				claims["exp"] = time.Now().Add(-time.Minute).Unix()
			case "no_subject":
				delete(claims, "sub")
			}
			payload, err := json.Marshal(claims)
			if err != nil {
				t.Fatal(err)
			}
			signed, err := signer.Sign(payload)
			if err != nil {
				t.Fatal(err)
			}
			id, err := signed.CompactSerialize()
			if err != nil {
				t.Fatal(err)
			}
			if name == "signature" {
				i := strings.LastIndexByte(id, '.') + 1
				replace := byte('A')
				if id[i] == replace {
					replace = 'B'
				}
				id = id[:i] + string(replace) + id[i+1:]
			}
			grant := map[string]any{"token_type": "Bearer", "access_token": marker, "refresh_token": "fixture-refresh", "id_token": id, "expires_in": 3600, "scope": "openid offline_access chatgpt.tokens.use.direct resource.invoke"}
			switch name {
			case "missing_plan":
				grant["scope"] = "openid offline_access chatgpt.tokens.use.direct.extra resource.invoke"
			case "missing_resource":
				grant["scope"] = "openid offline_access chatgpt.tokens.use.direct"
			case "wrong_type":
				grant["token_type"] = "Basic"
			case "missing_refresh":
				delete(grant, "refresh_token")
			case "negative_expiry":
				grant["expires_in"] = -1
			}
			var posted, keys, redirected atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/accounts/oauth/token":
					posted.Add(1)
					if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.Header.Get("Authorization") != "" || r.ParseForm() != nil || !reflect.DeepEqual(r.PostForm, wantForm) {
						t.Error("wrong code exchange request")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					switch name {
					case "token_redirect":
						http.Redirect(w, r, "/sink", http.StatusTemporaryRedirect)
					case "invalid_grant":
						w.WriteHeader(http.StatusBadRequest)
						io.WriteString(w, `{"error":"invalid_grant","error_description":"`+marker+`"}`)
					case "oversized":
						io.WriteString(w, strings.Repeat(" ", (1<<20)+1))
						json.NewEncoder(w).Encode(grant)
					case "bad_json":
						json.NewEncoder(w).Encode(grant)
						io.WriteString(w, `{}`)
					default:
						json.NewEncoder(w).Encode(grant)
					}
				case "/.well-known/jwks.json":
					keys.Add(1)
					if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
						t.Error("wrong signing-key request")
					}
					if name == "jwks_redirect" {
						http.Redirect(w, r, "/sink", http.StatusTemporaryRedirect)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					if name == "jwks_oversized" {
						io.WriteString(w, strings.Repeat(" ", (1<<20)+1))
					}
					json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, Algorithm: "RS256", Use: "sig"}}})
				case "/sink":
					redirected.Add(1)
					w.WriteHeader(http.StatusBadRequest)
				default:
					t.Error("unexpected path")
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			fixture, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			transport := planFixtureTransport{fixture.Host, srv.Client().Transport}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			before := time.Now()
			got, err := login.exchange(ctx, wantSubject, transport)
			if posted.Load() != 1 || redirected.Load() != 0 {
				t.Fatalf("requests: exchange=%d redirect=%d", posted.Load(), redirected.Load())
			}
			wantKeys := int32(1)
			switch name {
			case "missing_plan", "missing_resource", "wrong_type", "missing_refresh", "negative_expiry", "invalid_grant", "bad_json", "oversized", "token_redirect":
				wantKeys = 0
			}
			if keys.Load() != wantKeys {
				t.Fatalf("key requests: got %d, want %d", keys.Load(), wantKeys)
			}
			if name != "registration" && name != "returning" {
				if err == nil || got != (planGrant{}) || strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), login.code) || strings.Contains(err.Error(), id) {
					t.Fatal("invalid exchange not safely refused")
				}
				return
			}
			if err != nil || got.subject != subject || got.access != marker || got.refresh != "fixture-refresh" || got.expires.Before(before.Add(time.Hour)) || got.expires.After(time.Now().Add(time.Hour)) {
				t.Fatal("valid plan exchange did not return the expected identity and grant")
			}
		})
	}
}

// Map only the fixed auth origin to the locally trusted TLS fixture.
type planFixtureTransport struct {
	host string
	next http.RoundTripper
}

func (f planFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != "auth.openai.com" || r.URL.RawQuery != "" {
		return nil, &url.Error{Op: "fixture", Err: io.ErrUnexpectedEOF}
	}
	copy := r.Clone(r.Context())
	copy.URL.Host = f.host
	return f.next.RoundTrip(copy)
}

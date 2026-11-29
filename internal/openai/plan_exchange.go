package openai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/coreos/go-oidc/v3/oidc"
)

const (
	planIssuer    = "https://auth.openai.com"
	planTokenURL  = planIssuer + "/api/accounts/oauth/token"
	planJWKSURL   = planIssuer + "/.well-known/jwks.json"
	planReplySize = 1 << 20
)

// planGrant is a verified exchange result, not a stored credential or a
// decision about how the provider will bill a request.
type planGrant struct {
	subject, access, refresh string
	expires                  time.Time
}

// exchange validates both identity and plan permission before releasing any
// credentials. Only call it with the result of a successful awaitPlanLogin.
// transport is nil in production; the offline fixture substitutes a TLS peer.
func (login planLogin) exchange(ctx context.Context, expectedSubject string, transport http.RoundTripper) (planGrant, error) {
	if !validPlanClientID(login.clientID) || login.code == "" || login.redirect == "" || login.verifier == "" || login.nonce == "" {
		return planGrant{}, errors.New("openai: incomplete ChatGPT sign-in callback")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	client := *httpClient
	if transport == nil {
		transport = client.Transport
	}
	client.Transport = planReplyTransport{ctx: ctx, next: transport}
	form := url.Values{
		"grant_type": {"authorization_code"}, "client_id": {login.clientID}, "code": {login.code},
		"redirect_uri": {login.redirect}, "code_verifier": {login.verifier}, "resource": {planResource},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, planTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return planGrant{}, errors.New("openai: cannot prepare ChatGPT code exchange")
	}
	req.GetBody = nil // Authorization codes are single use.
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return planGrant{}, errors.New("openai: ChatGPT code exchange failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return planGrant{}, errors.New("openai: ChatGPT code exchange refused")
	}
	var reply struct {
		Access    string `json:"access_token"`
		Refresh   string `json:"refresh_token"`
		ID        string `json:"id_token"`
		TokenType string `json:"token_type"`
		Scope     string `json:"scope"`
		ExpiresIn int64  `json:"expires_in"`
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil || !utf8.Valid(raw) || json.Unmarshal(raw, &reply) != nil {
		return planGrant{}, errors.New("openai: invalid ChatGPT token response")
	}
	scopes := strings.Split(reply.Scope, " ")
	if !strings.EqualFold(reply.TokenType, "Bearer") || !validPlanToken(reply.Access) || !validPlanToken(reply.Refresh) || reply.ID == "" ||
		reply.ExpiresIn <= 0 || reply.ExpiresIn > int64(24*time.Hour/time.Second) ||
		!slices.Contains(scopes, "offline_access") || !slices.Contains(scopes, "resource.invoke") || !slices.Contains(scopes, "chatgpt.tokens.use.direct") {
		return planGrant{}, errors.New("openai: ChatGPT response lacks a usable plan grant")
	}

	keys := oidc.NewRemoteKeySet(oidc.ClientContext(ctx, &client), planJWKSURL)
	verifier := oidc.NewVerifier(planIssuer, keys, &oidc.Config{ClientID: login.clientID, SupportedSigningAlgs: []string{oidc.RS256}})
	id, err := verifier.Verify(ctx, reply.ID)
	if err != nil || len(id.Audience) != 1 || strings.TrimSpace(id.Subject) == "" || id.Nonce != login.nonce {
		return planGrant{}, errors.New("openai: ChatGPT sign-in identity could not be verified")
	}
	if expectedSubject != "" && id.Subject != expectedSubject {
		return planGrant{}, errors.New("openai: ChatGPT sign-in did not match the selected account")
	}
	expires := started.Add(time.Duration(reply.ExpiresIn) * time.Second)
	if ctx.Err() != nil || !time.Now().Before(expires) {
		return planGrant{}, errors.New("openai: ChatGPT sign-in expired before verification")
	}
	return planGrant{subject: id.Subject, access: reply.Access, refresh: reply.Refresh, expires: expires}, nil
}

func validPlanToken(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return r < '!' || r > '~' }) < 0
}

// The OIDC key set detaches its context and reads whole replies. Attach the
// exchange deadline and cap decoded bodies for both token and key requests.
type planReplyTransport struct {
	ctx  context.Context
	next http.RoundTripper
}

func (t planReplyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req.WithContext(t.ctx))
	if err != nil {
		return nil, err
	}
	resp.Body = http.MaxBytesReader(nil, resp.Body, planReplySize)
	return resp, nil
}

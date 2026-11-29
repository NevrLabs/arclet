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
)

var errPlanReauthorize = errors.New("openai: ChatGPT sign-in is required")

// planAccess is called only inside withPlanStore. A failed or interrupted
// refresh leaves the registration intact but unusable until reauthorization.
func (s *planStore) planAccess(ctx context.Context, transport http.RoundTripper) (string, error) {
	r := s.record
	if r.ClientID == "" || r.RenewalPending {
		return "", errPlanReauthorize
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if time.Now().Before(r.Expires) {
		return r.Access, nil
	}

	pending := r
	pending.Access, pending.Refresh, pending.Expires = "", "", time.Time{}
	pending.RenewalPending = true
	if err := s.replace(pending); err != nil {
		return "", err
	}
	grant, err := r.refreshGrant(ctx, transport)
	if err != nil {
		return "", err
	}
	if err := s.saveGrant(r.ClientID, grant); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !time.Now().Before(s.record.Expires) {
		return "", errPlanReauthorize
	}
	return s.record.Access, nil
}

func (r planRecord) refreshGrant(ctx context.Context, transport http.RoundTripper) (planGrant, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	client := *httpClient
	if transport == nil {
		transport = client.Transport
	}
	client.Transport = planReplyTransport{ctx: ctx, next: transport}
	form := url.Values{
		"grant_type": {"refresh_token"}, "client_id": {r.ClientID},
		"refresh_token": {r.Refresh}, "resource": {planResource},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, planTokenURL, strings.NewReader(form.Encode()))
	if err != nil || ctx.Err() != nil {
		return planGrant{}, errPlanReauthorize
	}
	req.GetBody = nil // Do not replay a rotating refresh token.
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return planGrant{}, errPlanReauthorize
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return planGrant{}, errPlanReauthorize
	}
	var reply struct {
		Access    string `json:"access_token"`
		Refresh   string `json:"refresh_token"`
		TokenType string `json:"token_type"`
		Scope     string `json:"scope"`
		ExpiresIn int64  `json:"expires_in"`
	}
	raw, err := io.ReadAll(resp.Body)
	defer clear(raw)
	if err != nil || !utf8.Valid(raw) || json.Unmarshal(raw, &reply) != nil {
		return planGrant{}, errPlanReauthorize
	}
	scopes := strings.Split(reply.Scope, " ")
	if !strings.EqualFold(reply.TokenType, "Bearer") || !validPlanToken(reply.Access) || !validPlanToken(reply.Refresh) || reply.Refresh == r.Refresh ||
		reply.ExpiresIn <= 0 || reply.ExpiresIn > int64(24*time.Hour/time.Second) ||
		!slices.Contains(scopes, "offline_access") || !slices.Contains(scopes, "resource.invoke") || !slices.Contains(scopes, "chatgpt.tokens.use.direct") {
		return planGrant{}, errPlanReauthorize
	}
	expires := started.Add(time.Duration(reply.ExpiresIn) * time.Second)
	if ctx.Err() != nil || !time.Now().Before(expires) {
		return planGrant{}, errPlanReauthorize
	}
	// The provider's TLS refresh endpoint binds rotation to the saved client
	// and refresh token; it does not establish a new account identity.
	return planGrant{subject: r.Subject, access: reply.Access, refresh: reply.Refresh, expires: expires}, nil
}

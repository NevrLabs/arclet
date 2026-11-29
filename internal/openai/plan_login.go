package openai

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

const (
	planAuthorize = "https://auth.openai.com/api/accounts/authorize"
	planResource  = "https://api.openai.com/v1"
	planScopes    = "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"
	planCallback  = "/auth/callback"
	planInitialID = "dynamic_agent_client"
)

var errPlanDenied = errors.New("openai: ChatGPT sign-in declined")

type planLogin struct {
	clientID, code, redirect, nonce, verifier string
}

// awaitPlanLogin handles one local browser round trip. Its result is only a
// code-exchange input, not authenticated identity or permission to infer.
func awaitPlanLogin(ctx context.Context, hostID, clientID string, openBrowser func(context.Context, string) error) (planLogin, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if hostID == "" || (clientID != "" && !validPlanClientID(clientID)) {
		return planLogin{}, errors.New("openai: invalid ChatGPT sign-in registration")
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return planLogin{}, errors.New("openai: cannot listen for ChatGPT sign-in")
	}
	var verifierBytes [32]byte
	rand.Read(verifierBytes[:])
	login := planLogin{redirect: "http://" + ln.Addr().String() + planCallback, nonce: rand.Text(), verifier: base64.RawURLEncoding.EncodeToString(verifierBytes[:])}
	state := rand.Text()
	challenge := sha256.Sum256([]byte(login.verifier))
	q := url.Values{
		"client_id": {clientID}, "ext_agent_host_id": {hostID}, "response_type": {"code"},
		"redirect_uri": {login.redirect}, "scope": {planScopes}, "resource": {planResource},
		"state": {state}, "nonce": {login.nonce}, "code_challenge_method": {"S256"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])},
	}
	if clientID == "" {
		q.Set("client_id", planInitialID)
		q.Set("agent_name_hint", "Arclet")
	}

	var accepted atomic.Bool
	result := make(chan planLogin, 1)
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second,
		MaxHeaderBytes: 8 << 10,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			bad := func() { http.Error(w, "Invalid sign-in callback.", http.StatusBadRequest) }
			if r.Method != http.MethodGet || r.Host != ln.Addr().String() || r.URL.EscapedPath() != planCallback || len(r.URL.RawQuery) > 8<<10 {
				bad()
				return
			}
			values, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil || len(values["state"]) != 1 || subtle.ConstantTimeCompare([]byte(values.Get("state")), []byte(state)) != 1 ||
				len(values["code"]) > 1 || len(values["client_id"]) > 1 || len(values["error"]) > 1 {
				bad()
				return
			}
			got := login
			if values.Has("error") {
				if values.Get("error") == "" || values.Has("code") {
					bad()
					return
				}
				got = planLogin{}
			} else {
				got.code, got.clientID = values.Get("code"), clientID
				if values.Has("client_id") {
					got.clientID = values.Get("client_id")
				}
				if got.code == "" || strings.ContainsAny(got.code, "\x00\r\n") || !validPlanClientID(got.clientID) || clientID != "" && got.clientID != clientID {
					bad()
					return
				}
			}
			if !accepted.CompareAndSwap(false, true) {
				bad()
				return
			}
			io.WriteString(w, "Return to Arclet to finish signing in.\n")
			result <- got
		}),
	}
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = srv.Serve(ln)
	}()
	defer func() {
		shutdown, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		if srv.Shutdown(shutdown) != nil {
			_ = srv.Close()
		}
		<-serveDone
	}()
	if err := openBrowser(ctx, planAuthorize+"?"+q.Encode()); err != nil {
		return planLogin{}, errors.New("openai: cannot open ChatGPT sign-in")
	}
	select {
	case <-ctx.Done():
		return planLogin{}, ctx.Err()
	case <-serveDone:
		return planLogin{}, errors.New("openai: ChatGPT sign-in listener stopped")
	case got := <-result:
		if err := ctx.Err(); err != nil {
			return planLogin{}, err
		}
		if got.code == "" {
			return planLogin{}, errPlanDenied
		}
		return got, nil
	}
}

func validPlanClientID(id string) bool {
	return len(id) > len("oaiapp_") && len(id) <= 256 && strings.HasPrefix(id, "oaiapp_") &&
		strings.Trim(id, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") == ""
}

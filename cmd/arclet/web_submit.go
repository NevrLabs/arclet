package main

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/engine"
)

//go:embed web_submit.js
var webSubmitScript string

// webComposePolicy extends the listener policy for composer documents only.
var webComposePolicy = func() string {
	hash := sha256.Sum256([]byte(webSubmitScript))
	return "; connect-src 'self'; script-src 'sha256-" + base64.StdEncoding.EncodeToString(hash[:]) + "'"
}()

const (
	webOfferLifetime = 5 * time.Minute
	webOfferLimit    = 1024
)

type webDraftChat struct {
	owner string
	ends  time.Time
}

func (a *webAuth) mintChat(owner string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if login, ok := a.sessions[owner]; !ok || login.expired(now) {
		return ""
	}
	for id, chat := range a.newChats {
		if !now.Before(chat.ends) {
			delete(a.newChats, id)
		}
	}
	if len(a.newChats) >= webOfferLimit {
		return ""
	}
	if a.newChats == nil {
		a.newChats = make(map[string]webDraftChat)
	}
	id := newID()
	a.newChats[id] = webDraftChat{owner: owner, ends: now.Add(webIdleLimit)}
	return id
}

func (a *webAuth) ownsDraft(owner, session string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	draft := a.newChats[session]
	return draft.owner == owner && a.now().Before(draft.ends)
}

type webOffer struct {
	session, owner string
	ends           time.Time
}

func (a *webAuth) issueOffer(owner, session string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if login, ok := a.sessions[owner]; !ok || login.expired(now) {
		return ""
	}
	for id, offer := range a.offers {
		if !now.Before(offer.ends) {
			delete(a.offers, id)
		}
	}
	if len(a.offers) >= webOfferLimit {
		return ""
	}
	id := newID()
	if a.offers == nil {
		a.offers = make(map[string]webOffer)
	}
	a.offers[id] = webOffer{session: session, owner: owner, ends: now.Add(webOfferLifetime)}
	return id
}

func (a *webAuth) consumeOffer(owner, session, request string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	login, ok := a.sessions[owner]
	offer := a.offers[request]
	if !ok || login.expired(now) || offer.owner != owner || offer.session != session || !now.Before(offer.ends) {
		return false
	}
	delete(a.offers, request)
	return true
}

// webCanonical accepts only the exact escaped path with no query.
func webCanonical(r *http.Request, path string) bool {
	return r.URL.EscapedPath() == path && r.URL.RawQuery == "" && !r.URL.ForceQuery
}

func webURLEncoded(r *http.Request) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && media == "application/x-www-form-urlencoded"
}

// newWebSubmit adds the browser writes to the pages: the offer, the send and
// the in-chat model picker.
func newWebSubmit(auth *webAuth, gateway *http.Client) http.Handler {
	client := *gateway
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	pages := newWebPages(auth, &client)
	mux := http.NewServeMux()
	// An offer reserves one server-minted request ID for this login and chat.
	// Nothing reaches the gateway until the matching send consumes it.
	mux.HandleFunc("POST /chat/{session}/offer", func(w http.ResponseWriter, r *http.Request) {
		session := r.PathValue("session")
		if !validID(session) || !webCanonical(r, "/chat/"+session+"/offer") || !webURLEncoded(r) || len(r.PostForm) != 1 || len(r.PostForm["csrf"]) != 1 {
			http.Error(w, "Invalid offer request", http.StatusBadRequest)
			return
		}
		cookie, _ := r.Cookie(webCookieName) // The auth wrapper already verified it.
		if !auth.ownsDraft(cookie.Value, session) {
			if err := webChatExists(r, &client, session); errors.Is(err, gatewayStatus(http.StatusNotFound)) {
				http.Error(w, "Chat not found. Open a new chat to start again.", http.StatusNotFound)
				return
			} else if err != nil {
				http.Error(w, "Could not verify chat", http.StatusServiceUnavailable)
				return
			}
		}
		id := auth.issueOffer(cookie.Value, session)
		if id == "" {
			http.Error(w, "Composer unavailable. Sign in again or retry later.", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, id)
	})
	mux.HandleFunc("POST /chat/{session}/turn/{request}/send", func(w http.ResponseWriter, r *http.Request) {
		session, id := r.PathValue("session"), r.PathValue("request")
		prompt := r.PostForm.Get("prompt")
		if !validID(session) || !webTurnID(id) || !webCanonical(r, "/chat/"+session+"/turn/"+id+"/send") || !webURLEncoded(r) ||
			len(r.PostForm) != 2 || len(r.PostForm["csrf"]) != 1 || len(r.PostForm["prompt"]) != 1 ||
			!utf8.ValidString(prompt) || strings.TrimSpace(prompt) == "" || strings.ContainsRune(prompt, 0) {
			http.Error(w, "Invalid chat submission", http.StatusBadRequest)
			return
		}
		if len(prompt) > engine.MaxPromptBytes {
			http.Error(w, "Message is too large", http.StatusRequestEntityTooLarge)
			return
		}
		if engine.PromptKind(prompt) != engine.TurnKind || strings.TrimSpace(prompt) == statusCommand {
			http.Error(w, "Commands are not available in the web UI; use the CLI", http.StatusBadRequest)
			return
		}
		cookie, err := r.Cookie(webCookieName)
		if err != nil || !auth.consumeOffer(cookie.Value, session, id) {
			http.Error(w, "This turn cannot be sent. Check the original turn; do not resend an uncertain submission.", http.StatusConflict)
			return
		}
		var ack turn
		err = exchangeEditor(r.Context(), &client, http.MethodPost, "http://arclet/session/"+session,
			&turn{Request: id, Prompt: prompt}, &ack, "", http.StatusAccepted)
		var refusal *engine.InputRefusal
		switch {
		case errors.As(err, &refusal):
			if model, ok := modelRefusalForCode(refusal.Reason); ok {
				http.Error(w, model.Message, http.StatusUnprocessableEntity)
			} else {
				http.Error(w, "The gateway refused this message", http.StatusBadRequest)
			}
			return
		case errors.Is(err, gatewayStatus(http.StatusBadRequest)):
			http.Error(w, "The gateway refused this message", http.StatusBadRequest)
			return
		case errors.Is(err, gatewayStatus(http.StatusConflict)):
			http.Error(w, "The request ID conflicts with an existing turn", http.StatusConflict)
			return
		}
		if err != nil || ack.Request != id || ack.State != "accepted" {
			http.Error(w, "Submission unconfirmed. Check this turn; do not resend.", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("POST /chat/{session}/model", func(w http.ResponseWriter, r *http.Request) {
		session := r.PathValue("session")
		if !validID(session) || !webCanonical(r, "/chat/"+session+"/model") {
			http.Error(w, "Invalid model URL", http.StatusBadRequest)
			return
		}
		saveWebSettings(w, r, &client, session, "/chat/"+session)
	})
	mux.Handle("/", pages)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if webSettingsPath(r.URL.Path) {
			pages.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

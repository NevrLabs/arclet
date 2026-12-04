package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	webCookieName   = "arclet_session"
	webCodeLifetime = 5 * time.Minute
	webIdleLimit    = 12 * time.Hour
	webLifetime     = 7 * 24 * time.Hour
	webSessionLimit = 64
)

type webSession struct {
	csrf string
	born time.Time
	seen time.Time
}

// webAuth owns one front door's login state. Restart invalidates every session.
type webAuth struct {
	host, origin string
	now          func() time.Time

	mu       sync.Mutex
	code     string
	codeEnds time.Time
	sessions map[string]webSession
	newChats map[string]webDraftChat
	offers   map[string]webOffer
}

func newWebAuth(host string, now func() time.Time) *webAuth {
	// ponytail: plaintext loopback only; add HTTPS Origin and Secure cookies with a TLS listener.
	return &webAuth{host: host, origin: "http://" + host, now: now, sessions: make(map[string]webSession)}
}

func (a *webAuth) issueCode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.code = newID()
	a.codeEnds = a.now().Add(webCodeLifetime)
	return a.code
}

func (a *webAuth) revokeAll() {
	a.mu.Lock()
	defer a.mu.Unlock()
	clear(a.sessions)
	clear(a.newChats)
	clear(a.offers)
	a.code = ""
	a.codeEnds = time.Time{}
}

func (s webSession) expired(now time.Time) bool {
	return !now.Before(s.seen.Add(webIdleLimit)) || !now.Before(s.born.Add(webLifetime))
}

func (a *webAuth) redeemCode(code string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if a.code == "" || !now.Before(a.codeEnds) || subtle.ConstantTimeCompare([]byte(code), []byte(a.code)) != 1 {
		return "", false
	}
	for id, session := range a.sessions {
		if session.expired(now) {
			delete(a.sessions, id)
		}
	}
	if len(a.sessions) >= webSessionLimit {
		return "", false
	}
	id := newID()
	a.sessions[id] = webSession{csrf: newID(), born: now, seen: now}
	a.code = ""
	return id, true
}

type webCSRFKey struct{}

func webCSRF(r *http.Request) string {
	csrf, _ := r.Context().Value(webCSRFKey{}).(string)
	return csrf
}

func (a *webAuth) handler(app http.Handler) http.Handler {
	const loginPage = `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Sign in to Arclet</title><main><h1>Sign in to Arclet</h1><form method="post" action="/login"><label>One-time code <input name="code" required autocomplete="off" maxlength="32"></label> <button>Sign in</button></form></main></html>`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Host != a.host {
			http.Error(w, "Invalid host", http.StatusBadRequest)
			return
		}
		write := r.Method != http.MethodGet && r.Method != http.MethodHead
		if write {
			origins := r.Header.Values("Origin")
			if len(origins) != 1 || origins[0] != a.origin {
				http.Error(w, "Invalid origin", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
			if err := r.ParseForm(); err != nil {
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) {
					http.Error(w, "Message is too large", http.StatusRequestEntityTooLarge)
				} else {
					http.Error(w, "Invalid form", http.StatusBadRequest)
				}
				return
			}
		}
		if r.URL.Path == "/login" {
			switch r.Method {
			case http.MethodGet, http.MethodHead:
				// A native form POST sends Origin: null with no-referrer.
				// Share a referrer only within this origin and only for the canonical URL.
				if r.URL.EscapedPath() == "/login" && r.URL.RawQuery == "" && !r.URL.ForceQuery {
					w.Header().Set("Referrer-Policy", "same-origin")
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = io.WriteString(w, loginPage)
			case http.MethodPost:
				if len(r.PostForm["code"]) == 1 && r.URL.RawQuery == "" {
					if id, ok := a.redeemCode(r.PostForm.Get("code")); ok {
						http.SetCookie(w, &http.Cookie{Name: webCookieName, Value: id, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Expires: a.now().Add(webLifetime)})
						http.Redirect(w, r, "/", http.StatusSeeOther)
						return
					}
				}
				http.Error(w, "Invalid or expired login code", http.StatusForbidden)
			default:
				w.Header().Set("Allow", "GET, HEAD, POST")
				http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			}
			return
		}

		cookie, err := r.Cookie(webCookieName)
		if err != nil {
			http.Error(w, "Sign in at /login", http.StatusUnauthorized)
			return
		}
		a.mu.Lock()
		session, ok := a.sessions[cookie.Value]
		now := a.now()
		if ok && session.expired(now) {
			delete(a.sessions, cookie.Value)
			ok = false
		}
		csrfOK := !write || len(r.PostForm["csrf"]) == 1 && subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf")), []byte(session.csrf)) == 1
		if ok && csrfOK {
			session.seen = now
			a.sessions[cookie.Value] = session
		}
		a.mu.Unlock()
		if !ok {
			http.Error(w, "Sign in at /login", http.StatusUnauthorized)
			return
		}
		if !csrfOK {
			http.Error(w, "Invalid CSRF value", http.StatusForbidden)
			return
		}
		app.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), webCSRFKey{}, session.csrf)))
	})
}

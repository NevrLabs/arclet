package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"mime"
	"net/http"
	"net/url"
	"path"
	"runtime/debug"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/engine"
)

//go:embed web_pages.html
var webPageSource string

var webPageTemplate = template.Must(template.New("web").Funcs(template.FuncMap{
	"webTurnID": webTurnID, "webTurnStatus": webTurnStatus, "webTurnOpen": webTurnOpen,
}).Parse(webPageSource))

func webTurnID(id string) bool {
	return validID(id) && !strings.HasPrefix(id, "sched-") && !strings.HasPrefix(id, "msg-")
}

// webTurnStatus labels a turn that has neither text nor an error.
func webTurnStatus(state string) string {
	switch state {
	case "ready", "running":
		return "Working…"
	case "sleeping":
		return "Waiting…"
	case "waiting":
		return "Waiting; use a supported client if approval is needed."
	case "cancelled":
		return "Stopped."
	case "faulted":
		return "Failed."
	case "done":
		return "No text reply."
	}
	return state
}

func webTurnOpen(state string) bool {
	return state == "ready" || state == "running" || state == "sleeping" || state == "waiting"
}

// Entry finds a catalog entry; a retired pair keeps its raw model ID as its label.
func (v modelView) Entry(p modelPair) modelEntry {
	for _, provider := range v.Providers {
		if provider.ID == p.Provider {
			for _, m := range provider.Models {
				if m.ID == p.Model {
					return m
				}
			}
		}
	}
	return modelEntry{ID: p.Model, Label: p.Model}
}

// Context abbreviates a catalog context window the way providers advertise it.
func (m modelEntry) Context() string {
	n := m.ContextTokens
	switch {
	case n <= 0:
		return ""
	case n%1_000_000 == 0:
		return fmt.Sprintf("%dM context", n/1_000_000)
	case n%(1<<20) == 0:
		return fmt.Sprintf("%dM context", n>>20)
	case n%1000 == 0:
		return fmt.Sprintf("%dk context", n/1000)
	case n%1024 == 0:
		return fmt.Sprintf("%dk context", n/1024)
	}
	return fmt.Sprintf("%dk context", (n+500)/1000)
}

type webModelChoice struct{ Group, Label string }

// Current names the chat's model for the composer trigger. The view has passed
// webSettingsCatalogOK, so Saved is set whenever the status needs it.
func (v modelView) Current() webModelChoice {
	switch v.Status {
	case "selected":
		return webModelChoice{v.Saved.Provider, v.Entry(*v.Saved).Label}
	case "unavailable":
		return webModelChoice{"Unavailable", v.Saved.Model}
	}
	return webModelChoice{"Default", v.Entry(v.Default).Label}
}

func webTurnState(state string) bool {
	switch state {
	case "ready", "running", "waiting", "sleeping", "done", "faulted", "cancelled":
		return true
	default:
		return false
	}
}

type webPage struct {
	Title, Session      string
	Request             string
	After, Next         string
	Path                string
	Sessions            []string
	Turns               []turn
	Settings            bool
	Connected           bool
	ChatListUnavailable bool
	Composer            string // chat the composer sends to; empty renders none
	CSRF                string
	MaxPromptBytes      int
	Script              template.JS
	WebVersion          string
	ModelNote           string
	Model               *modelView
}

func renderWebPage(w http.ResponseWriter, v webPage) {
	var body bytes.Buffer
	if err := webPageTemplate.Execute(&body, v); err != nil {
		http.Error(w, "Cannot render page", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if v.Model != nil {
		// A native model form needs an exact Origin; only its canonical page shares a referrer.
		w.Header().Set("Referrer-Policy", "same-origin")
	}
	if v.Composer != "" {
		// Only composer documents may run the embedded script and call back to this origin.
		w.Header().Set("Content-Security-Policy", strings.TrimPrefix(w.Header().Get("Content-Security-Policy")+webComposePolicy, "; "))
	}
	_, _ = w.Write(body.Bytes())
}

func webSettingsCatalogOK(v modelView) bool {
	if len(v.Providers) < 1 || len(v.Providers) > 32 {
		return false
	}
	providers := make(map[string]bool)
	pairs := make(map[modelPair]bool)
	for _, provider := range v.Providers {
		if !validID(provider.ID) || providers[provider.ID] || len(provider.Models) < 1 || len(provider.Models) > 256-len(pairs) {
			return false
		}
		providers[provider.ID] = true
		for _, m := range provider.Models {
			pair := modelPair{Provider: provider.ID, Model: m.ID}
			if !pair.valid() || pairs[pair] || len(m.Label) > 128 || strings.TrimSpace(m.Label) == "" || !utf8.ValidString(m.Label) ||
				strings.ContainsFunc(m.Label, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
				return false
			}
			pairs[pair] = true
		}
	}
	return pairs[v.Default] && v.validSelection() && (v.Effective == nil || pairs[*v.Effective]) &&
		(v.Status != "unavailable" || !pairs[*v.Saved])
}

func webSettingsModel(ctx context.Context, client *http.Client, session string) (modelView, string) {
	const unavailable = "Model settings are unavailable."
	probe := func() (supported, valid bool) {
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://arclet/model/input-capabilities", nil)
		if err != nil {
			return false, false
		}
		resp, err := client.Do(req)
		if err != nil {
			return false, false
		}
		defer resp.Body.Close()
		fields, ok := readInputReply(resp.Body)
		if resp.StatusCode != http.StatusOK || !ok || len(fields) != 2 || !inputBool(fields["image"], new(bool)) || !inputBool(fields["text_file"], new(bool)) {
			return false, false
		}
		flags := resp.Header.Values(modelPickerHeader)
		if len(flags) == 0 {
			return false, true
		}
		if len(flags) != 1 || flags[0] != "1" {
			return false, false
		}
		return true, true
	}
	supported, valid := probe()
	if !valid {
		return modelView{}, unavailable
	}
	if !supported {
		return modelView{}, "This gateway does not support model selection."
	}
	v, err := modelGateway(ctx, client, session, nil)
	if errors.Is(err, gatewayStatus(http.StatusNotFound)) {
		return modelView{}, "Chat not found."
	}
	if err != nil || !webSettingsCatalogOK(v) {
		return modelView{}, unavailable
	}
	return v, ""
}

// saveWebSettings validates and writes one model choice, then returns to done.
func saveWebSettings(w http.ResponseWriter, r *http.Request, client *http.Client, session, done string) {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/x-www-form-urlencoded" || len(r.PostForm) != 2 || len(r.PostForm["csrf"]) != 1 || len(r.PostForm["choice"]) != 1 {
		http.Error(w, "Invalid model form", http.StatusBadRequest)
		return
	}
	choice := r.PostForm.Get("choice")
	provider, id, split := strings.Cut(choice, ":")
	pair := modelPair{Provider: provider, Model: id}
	inherit := choice == "inherit"
	if !inherit && (!split || !pair.valid()) {
		http.Error(w, "Invalid model choice", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	v, note := webSettingsModel(ctx, client, session)
	if note != "" {
		http.Error(w, note, http.StatusConflict)
		return
	}
	update := modelUpdate{Inherit: true}
	if !inherit {
		found := slices.ContainsFunc(v.Providers, func(p modelProvider) bool {
			return p.ID == provider && slices.ContainsFunc(p.Models, func(m modelEntry) bool { return m.ID == id })
		})
		if !found {
			http.Error(w, "Model choice no longer available", http.StatusUnprocessableEntity)
			return
		}
		update = modelUpdate{Provider: provider, Model: id}
	}
	ack, err := modelGateway(ctx, client, session, &update)
	var refusal modelRefusal
	if errors.As(err, &refusal) {
		http.Error(w, "Model choice refused by the gateway", http.StatusUnprocessableEntity)
		return
	}
	target := "/settings/" + session
	if err != nil || !webSettingsCatalogOK(ack) || (inherit && ack.Status != "inherited") || (!inherit && (ack.Status != "selected" || *ack.Saved != pair)) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		// The route already constrained session to validID, so target is safe in a quoted attribute.
		_, _ = w.Write([]byte(`<!doctype html><html lang="en"><meta charset="utf-8"><title>Change unconfirmed</title><main><p>Change unconfirmed. Read current setting before trying again.</p><a href="` + target + `">Read current setting</a></main></html>`))
		return
	}
	http.Redirect(w, r, done, http.StatusSeeOther)
}

// webSettingsPath recognizes Settings before a ServeMux can clean its path.
func webSettingsPath(p string) bool {
	matches := func(s string) bool { return s == "/settings" || strings.HasPrefix(s, "/settings/") }
	return matches(p) || matches(path.Clean(p))
}

// The paged history route distinguishes missing sessions from empty history.
func webChatExists(r *http.Request, client *http.Client, session string) error {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodHead, "http://arclet/session/"+session+"/history/page", nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return gatewayStatus(res.StatusCode)
	}
	return nil
}

// newWebPages serves the authenticated UI and the scoped Settings write.
func newWebPages(auth *webAuth, gateway *http.Client) http.Handler {
	client := *gateway
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	mux := http.NewServeMux()
	page := func(w http.ResponseWriter, r *http.Request) {
		const base = "http://arclet"
		v := webPage{Title: "New chat", Path: r.URL.Path, Session: r.PathValue("session"), Settings: r.URL.Path == "/settings" || strings.HasPrefix(r.URL.Path, "/settings/")}
		if v.Session != "" && !validID(v.Session) {
			http.Error(w, "Invalid session", http.StatusBadRequest)
			return
		}
		v.Request = r.PathValue("request")
		if v.Request != "" && !webTurnID(v.Request) {
			http.Error(w, "Invalid request", http.StatusBadRequest)
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		v.After = query.Get("after")
		if err != nil || len(query["after"]) > 1 || (v.After != "" && !validID(v.After)) {
			http.Error(w, "Invalid chat cursor", http.StatusBadRequest)
			return
		}
		unavailable := func() { http.Error(w, "Gateway unavailable", http.StatusServiceUnavailable) }
		read := func(path string, out any) error {
			return exchange(r.Context(), &client, http.MethodGet, base+path, nil, out)
		}
		if v.Request != "" {
			var result turn
			err := read("/session/"+v.Session+"/"+v.Request, &result)
			if errors.Is(err, gatewayStatus(http.StatusNotFound)) {
				http.Error(w, "Turn not found. Do not resend if the submission was uncertain.", http.StatusNotFound)
				return
			}
			if err != nil || result.Request != v.Request || !webTurnState(result.State) {
				unavailable()
				return
			}
			v.Turns = []turn{result}
		}
		err = read("/sessions?after="+url.QueryEscape(v.After), &v.Sessions)
		// A failed chat list degrades the rail only; the open chat stays usable.
		v.ChatListUnavailable = err != nil || len(v.Sessions) > sessionPageSize || slices.ContainsFunc(v.Sessions, func(id string) bool { return !validID(id) })
		if v.ChatListUnavailable {
			v.Sessions = nil
		} else if len(v.Sessions) == sessionPageSize {
			v.Next = v.Sessions[len(v.Sessions)-1]
		}
		if v.Settings {
			v.Title = "Settings"
			var status statusReport
			v.Connected = read("/status", &status) == nil && status.Runtime != ""
			v.WebVersion = "unknown"
			if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
				v.WebVersion = bi.Main.Version
			}
			if v.Session != "" {
				ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
				defer cancel()
				model, note := webSettingsModel(ctx, &client, v.Session)
				v.ModelNote = note
				if note == "" {
					v.Model = &model
					v.CSRF = webCSRF(r)
				}
			}
		} else if v.Request == "" {
			// Rendering mints no request ID and writes nothing; Send asks for an offer.
			v.Composer, v.CSRF, v.MaxPromptBytes, v.Script = v.Session, webCSRF(r), engine.MaxPromptBytes, template.JS(webSubmitScript)
			if v.Session == "" {
				if cookie, err := r.Cookie(webCookieName); r.Method == http.MethodGet && err == nil {
					v.Composer = auth.mintChat(cookie.Value)
					if v.Composer == "" {
						http.Error(w, "New chat unavailable. Sign in again or retry later.", http.StatusServiceUnavailable)
						return
					}
				}
			} else {
				v.Title = v.Session
				err := read("/session/"+v.Session, &v.Turns)
				if err == nil && len(v.Turns) == 0 {
					err = webChatExists(r, &client, v.Session)
				}
				if errors.Is(err, gatewayStatus(http.StatusNotFound)) {
					http.Error(w, "Chat not found", http.StatusNotFound)
					return
				}
				if err != nil {
					unavailable()
					return
				}
				ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
				defer cancel()
				if model, note := webSettingsModel(ctx, &client, v.Session); note == "" {
					v.Model = &model
				}
			}
		} else {
			v.Title = v.Session
		}
		renderWebPage(w, v)
	}
	mux.HandleFunc("GET /{$}", page)
	mux.HandleFunc("GET /chat/{session}", page)
	mux.HandleFunc("GET /chat/{session}/turn/{request}", page)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		clean := path.Clean(p)
		if !webSettingsPath(p) {
			mux.ServeHTTP(w, r)
			return
		}
		invalid := func() { http.Error(w, "Invalid settings URL", http.StatusBadRequest) }
		if p != clean || r.URL.EscapedPath() != p || r.URL.ForceQuery {
			invalid()
			return
		}
		allow := "GET, HEAD"
		if p == "/settings" {
			if q := r.URL.RawQuery; q != "" {
				after, ok := strings.CutPrefix(q, "after=")
				if !ok || !validID(after) {
					invalid()
					return
				}
			}
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				page(w, r)
				return
			}
		} else {
			session := strings.TrimPrefix(p, "/settings/")
			if !validID(session) || r.URL.RawQuery != "" {
				invalid()
				return
			}
			allow = "GET, POST"
			switch r.Method {
			case http.MethodGet:
				r.SetPathValue("session", session)
				page(w, r)
				return
			case http.MethodPost:
				saveWebSettings(w, r, &client, session, "/settings/"+session)
				return
			}
		}
		w.Header().Set("Allow", allow)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	})
}

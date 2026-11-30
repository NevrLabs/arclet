package main

import (
	"bytes"
	_ "embed"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

//go:embed web_pages.html
var webPageSource string

var webPageTemplate = template.Must(template.New("web").Funcs(template.FuncMap{"webTurnID": webTurnID}).Parse(webPageSource))

func webTurnID(id string) bool {
	return validID(id) && !strings.HasPrefix(id, "sched-") && !strings.HasPrefix(id, "msg-")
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
}

// newWebPages is the read-only UI projection behind browser authentication.
func newWebPages(gateway *http.Client) http.Handler {
	client := *gateway
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	mux := http.NewServeMux()
	page := func(w http.ResponseWriter, r *http.Request) {
		const base = "http://arclet"
		v := webPage{Title: "Chats", Path: r.URL.Path, Session: r.PathValue("session"), Settings: r.URL.Path == "/settings"}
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
		v.ChatListUnavailable = err != nil || len(v.Sessions) > sessionPageSize || slices.ContainsFunc(v.Sessions, func(id string) bool { return !validID(id) })
		if v.ChatListUnavailable {
			if !v.Settings && v.Request == "" {
				unavailable()
				return
			}
			v.Sessions = nil
		} else if len(v.Sessions) == sessionPageSize {
			v.Next = v.Sessions[len(v.Sessions)-1]
		}
		if v.Settings {
			v.Title = "Settings"
			var status statusReport
			v.Connected = read("/status", &status) == nil && status.Runtime != ""
		} else if v.Session != "" {
			v.Title = strings.ReplaceAll(v.Session, "-", " ")
			if v.Request == "" {
				if err := read("/session/"+v.Session, &v.Turns); err != nil {
					unavailable()
					return
				}
			}
		}
		var body bytes.Buffer
		if err := webPageTemplate.Execute(&body, v); err != nil {
			http.Error(w, "Cannot render page", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(body.Bytes())
	}
	mux.HandleFunc("GET /{$}", page)
	mux.HandleFunc("GET /chat/{session}", page)
	mux.HandleFunc("GET /chat/{session}/turn/{request}", page)
	mux.HandleFunc("GET /settings", page)
	return mux
}

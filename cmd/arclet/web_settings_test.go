package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWebSettingsModel(t *testing.T) {
	const host = "arclet-test.localhost:48219"
	const origin = "http://" + host
	const chat = "chat-51"
	const scoped = "/settings/" + chat
	const list = "GET /sessions?after="
	const status = "GET /status"
	const probe = "GET /model/input-capabilities"
	const model = "/models/session/" + chat
	const getModel = "GET " + model
	const putModel = "PUT " + model
	defaultPair := modelPair{Provider: "fixture", Model: "small"}
	selected := modelPair{Provider: "fixture", Model: "family:v2"}
	catalog := func() modelCatalog {
		return modelCatalog{Default: defaultPair, Providers: []modelProvider{{ID: "fixture", Models: []modelEntry{
			{ID: "small", Label: "Fixture Small", ContextTokens: 8192},
			{ID: "family:v2", Label: "Fixture <Large>", ContextTokens: 8192},
		}}}}
	}
	var calls []string
	var updates []modelUpdate
	var saved *modelPair
	var missing, legacy, offlineList, offlineHealth, lost bool
	var redirect, badAck, badProbe bool
	var alter func(*modelView)
	client := &http.Client{Transport: webFixtureTransport(func(r *http.Request) (*http.Response, error) {
		call := r.Method + " " + r.URL.RequestURI()
		calls = append(calls, call)
		header := make(http.Header)
		reply := func(code int, body any) (*http.Response, error) {
			b, err := json.Marshal(body)
			if err != nil {
				return nil, err
			}
			return &http.Response{StatusCode: code, Header: header, Body: io.NopCloser(strings.NewReader(string(b)))}, nil
		}
		switch call {
		case list:
			if offlineList {
				return reply(503, nil)
			}
			ids := make([]string, sessionPageSize)
			for i := range ids {
				ids[i] = fmt.Sprintf("chat-%02d", i+1)
			}
			return reply(200, ids)
		case list + "chat-50":
			return reply(200, []string{chat})
		case status:
			if offlineHealth {
				return reply(503, nil)
			}
			return reply(200, map[string]string{"runtime": "fixture-instance"})
		case "GET /session/" + chat:
			return reply(200, []turn{{Request: "first", State: "done", Text: "Fixture reply"}})
		case probe:
			if badProbe {
				header.Add(modelPickerHeader, "1")
				header.Add(modelPickerHeader, "1")
				return reply(200, map[string]bool{"image": false, "text_file": false})
			}
			if !legacy {
				header.Set(modelPickerHeader, "1")
			}
			return reply(200, map[string]bool{"image": false, "text_file": false})
		case getModel, putModel:
			if call == getModel && missing {
				return reply(404, nil)
			}
			if call == putModel {
				if redirect {
					header.Set("Location", "/fixture-redirect-sink")
					return reply(307, nil)
				}
				var update modelUpdate
				if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
					return nil, err
				}
				updates = append(updates, update)
				if update.Inherit {
					saved = nil
				} else {
					missing = false
					saved = &modelPair{Provider: update.Provider, Model: update.Model}
				}
				if lost {
					return nil, io.ErrUnexpectedEOF
				}
			}
			v := modelView{modelCatalog: catalog(), Saved: saved, Effective: &defaultPair, Status: "inherited"}
			if saved != nil {
				v.Effective, v.Status = saved, "selected"
				if *saved != selected && *saved != defaultPair {
					v.Effective, v.Status = nil, "unavailable"
				}
			}
			if call == putModel && badAck {
				v.Effective = &defaultPair
			}
			if alter != nil {
				alter(&v)
			}
			return reply(200, v)
		default:
			t.Errorf("unexpected fixture gateway route: %s", call)
			return nil, errors.New("unexpected fixture route")
		}
	})}
	auth := newWebAuth(host, false, time.Now)
	handler := auth.handler(newWebPages(client))
	var cookie *http.Cookie
	request := func(method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+target, strings.NewReader(form.Encode()))
		if form != nil {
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
	check := func(w *httptest.ResponseRecorder, code int, text string) string {
		t.Helper()
		if w.Code != code || !strings.Contains(w.Body.String(), text) {
			t.Fatalf("response: HTTP %d, want %d with %q", w.Code, code, text)
		}
		return w.Body.String()
	}
	trace := func(want ...string) {
		t.Helper()
		if !slices.Equal(calls, want) {
			t.Fatalf("gateway trace %v, want %v", calls, want)
		}
		calls = nil
	}
	login := request("POST", "/login", url.Values{"code": {auth.issueCode()}})
	if login.Code != 303 || len(login.Result().Cookies()) != 1 {
		t.Fatal("fixture could not sign in")
	}
	cookie = login.Result().Cookies()[0]
	check(request("GET", "/settings", nil), 200, ">Connected</dd>")
	trace(list, status)
	view, err := modelGateway(t.Context(), client, chat, nil)
	if err != nil || view.Status != "inherited" || view.Effective == nil || *view.Effective != defaultPair {
		t.Fatal("fixture session model preflight failed")
	}
	trace(getModel)
	page := check(request("GET", "/chat/"+chat, nil), 200, "Fixture reply")
	trace(list, "GET /session/"+chat, probe, getModel)
	if !strings.Contains(page, `href="`+scoped+`"`) {
		t.Fatal("existing chat has no model settings link")
	}

	csrfInput := regexp.MustCompile(`<input\b[^>]*\bname="csrf"[^>]*>`)
	value := regexp.MustCompile(`\bvalue="([^"]+)"`)
	read := func() (string, string) {
		t.Helper()
		w := request("GET", scoped, nil)
		page := check(w, 200, `action="`+scoped+`"`)
		trace(list, status, probe, getModel)
		m := value.FindStringSubmatch(csrfInput.FindString(page))
		if len(m) != 2 || w.Header().Get("Referrer-Policy") != "same-origin" {
			t.Fatal("scoped form lacks its browser submission context")
		}
		return page, m[1]
	}
	post := func(csrf, choice string) *httptest.ResponseRecorder {
		return request("POST", scoped, url.Values{"csrf": {csrf}, "choice": {choice}})
	}
	page, csrf := read()
	if !strings.Contains(page, `href="/settings?after=chat-50"`) || !strings.Contains(page, "Fixture &lt;Large&gt;") || strings.Contains(page, "Fixture <Large>") {
		t.Fatal("scoped form lost paging or rendered an unescaped model label")
	}
	check(request("GET", "/settings?after=chat-50", nil), 200, `href="/chat/chat-51?after=chat-50"`)
	trace(list+"chat-50", status)
	check(request("GET", "/chat/"+chat+"?after=chat-50", nil), 200, `href="`+scoped+`"`)
	trace(list+"chat-50", "GET /session/"+chat, probe, getModel)
	for _, refused := range []struct {
		path string
		form url.Values
		code int
	}{
		{scoped, url.Values{"csrf": {"wrong"}, "choice": {"inherit"}}, 403},
		{scoped, url.Values{"csrf": {csrf}, "choice": {"inherit", "fixture:family:v2"}}, 400},
		{scoped, url.Values{"csrf": {csrf}, "choice": {"invalid"}}, 400},
		{scoped + "?after=chat-50", url.Values{"csrf": {csrf}, "choice": {"inherit"}}, 400},
		{scoped + "/", url.Values{"csrf": {csrf}, "choice": {"inherit"}}, 400},
	} {
		check(request("POST", refused.path, refused.form), refused.code, "")
		trace()
	}
	for _, step := range []struct {
		choice string
		update modelUpdate
	}{
		{"fixture:family:v2", modelUpdate{Provider: "fixture", Model: "family:v2"}},
		{"inherit", modelUpdate{Inherit: true}},
	} {
		w := post(csrf, step.choice)
		if w.Code != 303 || w.Header().Get("Location") != scoped {
			t.Fatal("save did not return to scoped Settings by GET")
		}
		trace(probe, getModel, putModel)
		if len(updates) != 1 || updates[0] != step.update || (saved == nil) != step.update.Inherit || saved != nil && *saved != selected {
			t.Fatal("save changed the wrong model selection")
		}
		updates = nil
		page, csrf = read()
		selectedOption := regexp.MustCompile(`<option\b[^>]*\bselected\b[^>]*>`).FindString(page)
		if !strings.Contains(selectedOption, `value="`+step.choice+`"`) {
			t.Fatal("readback did not select the persisted choice")
		}
	}
	check(post(csrf, "fixture:missing"), 422, "Model choice no longer available")
	trace(probe, getModel)
	missing = true
	if page := check(request("GET", scoped, nil), 200, "Chat not found."); strings.Contains(page, "<form") || !strings.Contains(page, ">Connected</dd>") {
		t.Fatal("missing chat did not preserve connection status without a write form")
	}
	trace(list, status, probe, getModel)
	post(csrf, "fixture:family:v2")
	trace(probe, getModel)
	if !missing {
		t.Fatal("save created a missing chat")
	}
	missing, legacy = false, true
	if page := check(request("GET", scoped, nil), 200, ">Connected</dd>"); strings.Contains(page, "<form") {
		t.Fatal("legacy gateway rendered a write form")
	}
	trace(list, status, probe)
	legacy, badProbe = false, true
	if page := check(request("GET", scoped, nil), 200, "Model settings are unavailable."); strings.Contains(page, "<form") {
		t.Fatal("invalid capability published a writer")
	}
	trace(list, status, probe)
	badProbe = false
	saved = &modelPair{Provider: "fixture", Model: "retired"}
	page, csrf = read()
	if !strings.Contains(page, "Saved model unavailable") || !strings.Contains(page, "retired") {
		t.Fatal("retired choice was not distinguished from inheritance")
	}
	saved = nil
	offlineList = true
	alter = func(v *modelView) { v.Providers = append(v.Providers, v.Providers[0]) }
	for _, health := range []string{"Connected", "Unavailable"} {
		if page := check(request("GET", scoped, nil), 200, ">"+health+"</dd>"); strings.Contains(page, "<form") {
			t.Fatal("malformed catalog rendered a write form")
		}
		trace(list, status, probe, getModel)
		offlineHealth = true
	}
	post(csrf, "inherit")
	trace(probe, getModel)
	for _, invalid := range []struct {
		name string
		edit func(*modelView)
	}{
		{"providers", func(v *modelView) {
			for i := range 32 {
				v.Providers = append(v.Providers, modelProvider{ID: fmt.Sprintf("p-%d", i), Models: v.Providers[0].Models})
			}
		}},
		{"pairs", func(v *modelView) {
			for i := range 255 {
				v.Providers[0].Models = append(v.Providers[0].Models, modelEntry{ID: fmt.Sprintf("m-%d", i), Label: "Fixture", ContextTokens: 8192})
			}
		}},
		{"duplicate pair", func(v *modelView) { v.Providers[0].Models = append(v.Providers[0].Models, v.Providers[0].Models[0]) }},
		{"absent default", func(v *modelView) { v.Providers[0].Models = v.Providers[0].Models[1:] }},
		{"oversize label", func(v *modelView) { v.Providers[0].Models[0].Label = strings.Repeat("x", 129) }},
		{"blank label", func(v *modelView) { v.Providers[0].Models[0].Label = " " }},
		{"control label", func(v *modelView) { v.Providers[0].Models[0].Label = "a\nb" }},
		{"format label", func(v *modelView) { v.Providers[0].Models[0].Label = "a\u200Bb" }},
	} {
		alter = invalid.edit
		if page := check(request("GET", scoped, nil), 200, "Model settings are unavailable."); strings.Contains(page, "<form") {
			t.Fatalf("invalid catalog published a writer: %s", invalid.name)
		}
		trace(list, status, probe, getModel)
		post(csrf, "inherit")
		trace(probe, getModel)
	}
	alter, redirect = nil, true
	check(post(csrf, "fixture:family:v2"), 503, "Change unconfirmed")
	trace(probe, getModel, putModel)
	if len(updates) != 0 {
		t.Fatal("redirect control performed a model change")
	}
	redirect, badAck = false, true
	check(post(csrf, "fixture:family:v2"), 503, "Change unconfirmed")
	trace(probe, getModel, putModel)
	if len(updates) != 1 || saved == nil || *saved != selected {
		t.Fatal("bad acknowledgement did not represent one committed write")
	}
	updates, saved, badAck, lost = nil, nil, false, true
	w := post(csrf, "fixture:family:v2")
	if w.Code < 400 || !strings.Contains(w.Body.String(), "Change unconfirmed") || strings.Contains(w.Body.String(), "<form") {
		t.Fatal("unknown save outcome was not reported without a retry form")
	}
	trace(probe, getModel, putModel)
	page, _ = read()
	if len(updates) != 1 || saved == nil || *saved != selected || !strings.Contains(page, "Fixture &lt;Large&gt;") {
		t.Fatal("read after unknown outcome did not preserve the one committed write")
	}
}

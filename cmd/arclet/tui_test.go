package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestTUIRecentHistory(t *testing.T) {
	m := &tuiModel{session: "default", history: []turn{
		{Prompt: "old prompt", State: "done", Text: "old reply"},
		{Prompt: "latest prompt", State: "done", Text: "hi\x1b[2J\u009b2J\r\a\nthere"},
	}}
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 6})
	view := m.View()
	if strings.Count(view, "\n") >= 6 || strings.Contains(view, "old prompt") ||
		!strings.Contains(view, "latest prompt") || !strings.Contains(view, "there") {
		t.Fatalf("expected only the latest turn in the viewport, got %q", view)
	}
	if strings.ContainsAny(view, "\x1b\u009b\r\a") {
		t.Fatalf("unsafe terminal data in %q", view)
	}
}

func TestTUIArchiveRows(t *testing.T) {
	m := &tuiModel{session: "imported", history: []turn{
		{Request: "hermes:3", State: "done", Text: "Hermes user: hello"},
		{Request: "native-1", Prompt: "next", State: "done", Text: "reply"},
	}}
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 10})
	view := m.View()
	if !strings.Contains(view, "[hermes:3] Hermes user: hello") || strings.Contains(view, "Arclet: Hermes") ||
		strings.Count(view, "You:") != 1 || !strings.Contains(view, "You: next") {
		t.Fatalf("archive row rendered as an Arclet turn: %q", view)
	}
}

type tuiRoundTripper func(*http.Request) (*http.Response, error)

func (f tuiRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTUISubmissionUncertainty(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lookup  int
		loseAck bool
	}{
		{"lost acknowledgment, committed", http.StatusOK, true},
		{"lost acknowledgment, not found", http.StatusNotFound, true},
		{"accepted, wait failed", http.StatusServiceUnavailable, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const path = "/session/default"
			admitted := map[string]turn{}
			posts, gets := 0, 0
			client := &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
				status, body := http.StatusOK, "[]"
				var tr turn
				switch {
				case r.Method == http.MethodPost && r.URL.Path == path:
					defer r.Body.Close()
					if err := json.NewDecoder(r.Body).Decode(&tr); err != nil {
						t.Fatal(err)
					}
					posts++
					admitted[tr.Request] = tr
					if tc.loseAck {
						return nil, io.ErrUnexpectedEOF
					}
					status, tr = http.StatusAccepted, turn{Request: tr.Request, State: "accepted"}
				case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, path+"/"):
					gets++
					tr = admitted[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, path+"/"), "/live")]
					if tr.Request == "" {
						t.Fatalf("lookup for a different request: %s", r.URL.Path)
					}
					status, tr.State, tr.Text = tc.lookup, "done", "committed reply"
				case r.Method == http.MethodGet && r.URL.Path == path:
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				if tr.Request != "" {
					data, err := json.Marshal(tr)
					if err != nil {
						t.Fatal(err)
					}
					body = string(data)
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			m := &tuiModel{ctx: context.Background(), client: client, base: "http://arclet" + path, session: "default", busy: true}
			run := func(cmd tea.Cmd) {
				for i := 0; cmd != nil; i++ {
					if i == 4 {
						t.Fatal("reconciliation did not settle")
					}
					_, cmd = m.Update(cmd())
				}
			}
			run(m.Init())
			enter := tea.KeyMsg{Type: tea.KeyEnter}
			prompt := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("do work")}
			m.Update(prompt)
			_, send := m.Update(enter)
			if send == nil {
				t.Fatal("initial submission was not started")
			}
			_, check := m.Update(send())
			m.Update(prompt)
			_, second := m.Update(enter)
			run(second)
			run(check)
			if tc.lookup != http.StatusOK {
				m.Update(prompt)
			}
			_, second = m.Update(enter)
			run(second)
			if posts != 1 || len(admitted) != 1 || gets != 1 {
				t.Fatalf("got %d POSTs (%d distinct admissions) and %d lookups; want one of each", posts, len(admitted), gets)
			}
			want := "do not resend. Reopen: arclet tui default"
			if tc.lookup == http.StatusOK {
				want = "committed reply\nReady (Enter to send)"
			}
			if view := m.View(); !strings.Contains(view, want) {
				t.Fatalf("missing %q in %q", want, view)
			}
		})
	}
}

func TestTUIHistoryFailureBlocksSubmission(t *testing.T) {
	m := &tuiModel{session: "default", busy: true, input: []rune("do work")}
	m.Update(tuiHistory{err: io.ErrUnexpectedEOF})
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Fatal("submitted without loading history")
	}
	for _, key := range []tea.KeyType{tea.KeyEsc, tea.KeyCtrlC} {
		if _, cmd := m.Update(tea.KeyMsg{Type: key}); cmd == nil {
			t.Fatalf("%v did not quit after history failure", key)
		} else if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Fatalf("%v did not emit QuitMsg", key)
		}
	}
}

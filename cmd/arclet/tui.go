package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/engine"
	tea "github.com/charmbracelet/bubbletea"
)

func runTUI(ctx context.Context, client *http.Client, base, session string, in io.Reader, out io.Writer) error {
	// Leaving cancels client HTTP calls, not work already admitted by the gateway.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m := &tuiModel{ctx: ctx, client: client, base: base, session: session, busy: true, status: "Loading history..."}
	_, err := tea.NewProgram(m, tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(out),
		tea.WithAltScreen(), tea.WithoutSignalHandler()).Run()
	if err == nil && m.busy {
		if m.pending != "" {
			_, err = fmt.Fprintf(out, "Check this turn with `arclet history %s %s`. Do not resend an unresolved prompt.\n", session, m.pending)
		} else {
			_, err = fmt.Fprintf(out, "Check history with `arclet tui %s`. Do not resend an unresolved prompt.\n", session)
		}
	}
	return err
}

type tuiModel struct {
	ctx           context.Context
	client        *http.Client
	base, session string
	history       []turn
	input         []rune
	cursor        int
	width, height int
	busy          bool // Also blocks submission while gateway state is unknown.
	pending       string
	status        string
	live          liveCursor
	stopping      bool
	watching      int
	canStop       bool
}

type tuiHistory struct {
	turns []turn
	err   error
}

type tuiSubmission struct {
	turn turn
	err  error
}

type tuiResult struct {
	index   int
	request string
	live    liveTurn
	err     error
}

type tuiStop struct {
	request string
	turn    turn
	err     error
}

func (m *tuiModel) Init() tea.Cmd {
	return func() tea.Msg {
		var msg tuiHistory
		msg.err = exchange(m.ctx, m.client, http.MethodGet, m.base, nil, &msg.turns)
		return msg
	}
}

func (m *tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tuiHistory:
		if msg.err != nil {
			m.status = "History error; reopen: arclet tui " + m.session + ": " + msg.err.Error()
			break
		}
		m.history = msg.turns
		return m, m.watchPending()
	case tuiSubmission:
		if msg.err != nil {
			msg.turn.State = "unconfirmed"
		}
		m.history = append(m.history, msg.turn)
		if len(m.history) > 16 {
			m.history = m.history[len(m.history)-16:]
		}
		return m, m.watchPending()
	case tuiResult:
		if !m.busy || msg.index != m.watching || m.pending != msg.request {
			break // An independent Stop may already have settled this turn.
		}
		if msg.err != nil || msg.live.Request != m.history[msg.index].Request {
			m.status = "Turn unresolved; do not resend. Reopen: arclet tui " + m.session
			break
		}
		m.live.update(msg.live)
		if !msg.live.terminal() {
			m.history[msg.index].State = msg.live.State
			if m.live.changed && !m.stopping {
				m.status = "Arclet retried; waiting for the committed reply (Ctrl-X to stop)"
			}
			return m, m.poll(msg.index, msg.live.Request, true)
		}
		m.history[msg.index].State, m.history[msg.index].Text, m.history[msg.index].Error = msg.live.State, msg.live.Text, msg.live.Error
		m.live, m.stopping = liveCursor{}, false
		return m, m.watchPending()
	case tuiStop:
		if msg.request != m.pending {
			break
		}
		if msg.err == nil {
			return m.Update(tuiResult{index: m.watching, request: msg.request, live: liveTurn{turn: msg.turn}})
		}
		m.stopping = false
		m.status = "Stop unconfirmed; Ctrl-X to retry or check: arclet history " + m.session + " " + msg.request
	case tea.KeyMsg:
		if msg.Type == tea.KeyCtrlC || msg.Type == tea.KeyEsc {
			return m, tea.Quit
		}
		if m.busy {
			if msg.Type == tea.KeyCtrlX && m.canStop && !m.stopping {
				request := m.pending
				m.stopping, m.status = true, "Stopping..."
				return m, func() tea.Msg {
					result, err := cancelTurn(m.ctx, m.client, m.base, request)
					return tuiStop{request, result, err}
				}
			}
			break
		}
		switch msg.Type {
		case tea.KeyEnter:
			prompt := strings.TrimSpace(string(m.input))
			if prompt != "" {
				t := turn{Request: newID(), Prompt: prompt, State: "accepted"}
				m.input, m.cursor = nil, 0
				m.pending = t.Request
				m.busy, m.status = true, "Submitting..."
				return m, func() tea.Msg {
					var accepted turn
					err := exchange(m.ctx, m.client, http.MethodPost, m.base, &turn{Request: t.Request, Prompt: t.Prompt}, &accepted)
					return tuiSubmission{turn: t, err: err}
				}
			}
		case tea.KeyLeft:
			m.cursor = max(0, m.cursor-1)
		case tea.KeyRight:
			m.cursor = min(len(m.input), m.cursor+1)
		case tea.KeyHome:
			m.cursor = 0
		case tea.KeyEnd:
			m.cursor = len(m.input)
		case tea.KeyBackspace:
			if m.cursor > 0 {
				m.input = slices.Delete(m.input, m.cursor-1, m.cursor)
				m.cursor--
			}
		case tea.KeyDelete:
			if m.cursor < len(m.input) {
				m.input = slices.Delete(m.input, m.cursor, m.cursor+1)
			}
		case tea.KeyRunes, tea.KeySpace:
			text := string(msg.Runes)
			if msg.Type == tea.KeySpace {
				text = " "
			}
			text = strings.ReplaceAll(strings.ReplaceAll(display(text), "\n", " "), "\t", " ")
			if len(text)+len(string(m.input)) <= engine.MaxPromptBytes {
				runes := []rune(text)
				m.input = slices.Insert(m.input, m.cursor, runes...)
				m.cursor += len(runes)
			} else {
				m.status = fmt.Sprintf("Prompt limit: %d bytes", engine.MaxPromptBytes)
			}
		}
	}
	return m, nil
}

func (m *tuiModel) watchPending() tea.Cmd {
	for i, t := range m.history {
		if t.terminal() || !validID(t.Request) {
			continue
		}
		m.pending, m.watching, m.canStop = t.Request, i, true
		m.busy, m.status = true, "Pending; waiting for Arclet (Ctrl-X to stop)"
		return m.poll(i, t.Request, false)
	}
	m.pending, m.canStop = "", false
	m.busy, m.status = false, "Ready (Enter to send)"
	return nil
}

func (m *tuiModel) poll(index int, request string, delay bool) tea.Cmd {
	cursor := m.live // command must not read state mutated by Update
	return func() tea.Msg {
		if delay {
			if err := waitLivePoll(m.ctx); err != nil {
				return tuiResult{index: index, request: request, err: err}
			}
		}
		result, err := pollLive(m.ctx, m.client, m.base, request, cursor)
		return tuiResult{index: index, request: request, live: result, err: err}
	}
}

func (m *tuiModel) View() string {
	width, height := m.width, m.height
	if width <= 0 || height <= 0 {
		width, height = 80, 24
	}
	// ponytail: transcript excerpts only; use arclet history for full turns.
	var history []string
	for i := len(m.history) - 1; i >= 0 && len(history) < height-3; i-- {
		t := m.history[i]
		reply := t.Text
		switch {
		case t.Error != "":
			reply = "Error: " + t.Error
		case t.State == "faulted":
			reply = "Error: turn faulted"
		case t.State == "cancelled":
			reply = "Cancelled"
		case !t.terminal() && t.Request == m.pending && m.live.text != "" && !m.live.changed:
			reply = m.live.text
		case t.State == "unconfirmed":
			reply = "Submission unconfirmed (" + t.Request + ")"
		case t.State != "done":
			reply = "Pending (" + t.State + ")"
		}
		start := len(history)
		rest, archived := hermesLine(t)
		if archived {
			rest = strings.ReplaceAll(rest, "	", " ")
		} else {
			history = append(history, "You: "+tuiOneLine(t.Prompt))
			rest = "Arclet: " + strings.ReplaceAll(display(reply), "	", " ")
		}
		for rest != "" && len(history) < height-3 {
			line, next, _ := strings.Cut(rest, "\n")
			if len(line) > width {
				n := width
				for n > 0 && !utf8.RuneStart(line[n]) {
					n--
				}
				if n == 0 {
					_, n = utf8.DecodeRuneInString(line)
				}
				line, next = line[:n], rest[n:]
			}
			history, rest = append(history, line), next
		}
		slices.Reverse(history[start:])
	}
	slices.Reverse(history)
	rows := append([]string{"Arclet: " + tuiOneLine(m.session) + " (Esc/Ctrl-C to leave)"}, history...)
	rows = append(rows, tuiOneLine(m.status))
	for i, row := range rows {
		rows[i] = tuiClip(row, width)
	}
	before := string(m.input[:m.cursor])
	after := string(m.input[m.cursor:])
	if n := len(before) - max(width-3, 0); n > 0 {
		for n < len(before) && !utf8.RuneStart(before[n]) {
			n++
		}
		before = before[n:]
	}
	input := "> " + before + "|" + tuiClip(after, max(width-3-len(before), 0))
	rows = append(rows, tuiClip(input, width))
	return strings.Join(rows[max(len(rows)-height, 0):], "\n")
}

func tuiOneLine(s string) string {
	return strings.Join(strings.Fields(display(s)), " ")
}

// A byte bound is conservative for wide runes, and never cuts a UTF-8 rune.
func tuiClip(s string, width int) string {
	if len(s) <= width {
		return s
	}
	if width <= 0 {
		return ""
	}
	n := width - 1
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

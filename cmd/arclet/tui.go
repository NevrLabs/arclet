package main

import (
	"context"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/url"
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
			_, err = fmt.Fprintf(out, "Check this turn with `arclet history %s %s`. Do not resend an unresolved prompt.\n", tuiOneLine(m.session), tuiOneLine(m.pending))
		} else {
			_, err = fmt.Fprintf(out, "Check history with `arclet tui %s`. Do not resend an unresolved prompt.\n", tuiOneLine(m.session))
		}
	}
	return err
}

const (
	tuiHistoryLimit = 16
	tuiReady        = "Ready (Enter to send)"
	tuiPending      = "Pending; waiting for Arclet (Ctrl-X to stop)"
)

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
	generation    uint64
	canStop       bool
	picker        *tuiPicker
}

type tuiPicker struct {
	ctx    context.Context
	cancel context.CancelFunc
	busy   bool
	ids    []string
	index  int
	status string
}

type tuiPage struct {
	picker *tuiPicker
	ids    []string
	after  string
	err    error
}

type tuiHistory struct {
	picker        *tuiPicker // nil for the initial read
	base, session string
	fresh         bool
	turns         []turn
	err           error
}

type tuiSubmission struct {
	turn turn
}

type tuiResult struct {
	generation uint64
	index      int
	request    string
	live       liveTurn
	err        error
}

type tuiStop struct {
	generation uint64
	request    string
	turn       turn
	err        error
}

func (m *tuiModel) Init() tea.Cmd {
	return m.readHistory(m.base, m.session, false)
}

func (m *tuiModel) readHistory(base, session string, fresh bool) tea.Cmd {
	ctx, client, picker := m.ctx, m.client, m.picker
	if picker != nil {
		picker.busy, picker.status = true, "Loading history..."
		ctx = picker.ctx
	}
	return func() tea.Msg {
		msg := tuiHistory{picker: picker, base: base, session: session, fresh: fresh}
		msg.err = exchange(ctx, client, http.MethodGet, base, nil, &msg.turns)
		return msg
	}
}

func (m *tuiModel) loadPage(after string) tea.Cmd {
	p, client := m.picker, m.client
	p.busy, p.status = true, "Loading sessions..."
	return func() tea.Msg {
		msg := tuiPage{picker: p, after: after}
		msg.err = exchange(p.ctx, client, http.MethodGet, "http://arclet/sessions?after="+url.QueryEscape(after), nil, &msg.ids)
		if msg.err == nil {
			seen := map[string]bool{after: true}
			if len(msg.ids) > engine.SessionPageSize {
				msg.err = fmt.Errorf("gateway returned too many sessions")
			} else {
				for _, id := range msg.ids {
					if !validID(id) || seen[id] {
						msg.err = fmt.Errorf("gateway returned an invalid or repeated session ID")
						break
					}
					seen[id] = true
				}
			}
		}
		return msg
	}
}

func (m *tuiModel) closePicker() {
	m.picker.cancel()
	m.picker = nil
}

func (m *tuiModel) pickerKey(key tea.KeyMsg) tea.Cmd {
	p := m.picker
	if key.Type == tea.KeyEsc {
		m.closePicker()
		return nil
	}
	if p.busy {
		return nil
	}
	switch key.String() {
	case "r":
		return m.loadPage("")
	case "n":
		id := newID()
		return m.readHistory("http://arclet/session/"+id, id, true)
	case "pgdown":
		if len(p.ids) == engine.SessionPageSize {
			return m.loadPage(p.ids[len(p.ids)-1])
		}
	case "up":
		p.index = max(0, p.index-1)
	case "down":
		p.index = max(0, min(len(p.ids)-1, p.index+1))
	case "enter":
		if len(p.ids) != 0 {
			id := p.ids[p.index]
			return m.readHistory("http://arclet/session/"+id, id, false)
		}
	}
	return nil
}

func (m *tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tuiPage:
		if m.picker != msg.picker {
			break // Esc abandoned this read, even if the picker has since reopened.
		}
		p := m.picker
		p.busy, p.status = false, ""
		switch {
		case msg.err != nil:
			p.status = "Session list error: " + msg.err.Error()
		case len(msg.ids) == 0 && msg.after != "":
			p.status = "No more sessions"
		default:
			p.ids, p.index = msg.ids, 0
			if len(p.ids) == 0 {
				p.status = "No sessions"
			}
		}
	case tuiHistory:
		if m.picker != msg.picker {
			break
		}
		if msg.err != nil {
			if m.picker != nil {
				m.picker.busy, m.picker.status = false, "History error: "+msg.err.Error()
			} else {
				m.status = "History error; reopen: arclet tui " + m.session + ": " + msg.err.Error()
			}
			break
		}
		if m.picker != nil {
			m.closePicker()
			m.base, m.session = msg.base, msg.session
		}
		m.history = msg.turns
		if n := len(m.history) - tuiHistoryLimit; n > 0 {
			m.history = slices.Clone(m.history[n:])
		}
		cmd := m.watchPending()
		if msg.fresh && !m.busy {
			m.status = "New session — saved on first send. " + tuiReady
		}
		return m, cmd
	case tuiSubmission:
		if len(m.history) == tuiHistoryLimit {
			copy(m.history, m.history[1:])
			m.history = m.history[:tuiHistoryLimit-1]
		}
		m.history = append(m.history, msg.turn)
		return m, m.watchPending()
	case tuiResult:
		if !m.busy || msg.generation != m.generation || msg.index != m.watching || msg.request != m.pending {
			break // A Stop or a reopened session may have superseded this watch.
		}
		if msg.err != nil || msg.live.Request != msg.request {
			m.unresolved()
			break
		}
		if !msg.live.terminal() {
			m.live.update(msg.live)
			if utf8.RuneCountInString(m.live.text) > 65536 { // /live's step limit
				m.unresolved()
				break
			}
			m.history[msg.index].State = msg.live.State
			return m, m.poll(msg.index, msg.request, true)
		}
		m.history[msg.index].State, m.history[msg.index].Text, m.history[msg.index].Error = msg.live.State, msg.live.Text, msg.live.Error
		return m, m.watchPending()
	case tuiStop:
		if msg.generation != m.generation || msg.request != m.pending {
			break
		}
		if msg.err == nil {
			return m.Update(tuiResult{generation: msg.generation, index: m.watching, request: msg.request, live: liveTurn{turn: msg.turn}})
		}
		m.stopping = false
		m.status = "Stop unconfirmed; Ctrl-X to retry or check: arclet history " + m.session + " " + msg.request
	case tea.KeyMsg:
		// Paste is data, including when it contains shortcut bytes. Bubble Tea
		// ends the frame at the first terminator; keys after it aren't marked Paste.
		if msg.Paste {
			if !m.busy && m.picker == nil {
				text := strings.ReplaceAll(string(msg.Runes), "\r\n", "\n")
				m.insert(strings.ReplaceAll(text, "\r", "\n"))
			}
			break
		}
		if msg.Type == tea.KeyCtrlC {
			return m, tea.Quit
		}
		if m.picker != nil {
			return m, m.pickerKey(msg)
		}
		if msg.Type == tea.KeyEsc {
			return m, tea.Quit
		}
		if m.busy {
			if msg.Type == tea.KeyCtrlX && m.canStop && !m.stopping {
				ctx, client, base, request, generation := m.ctx, m.client, m.base, m.pending, m.generation
				m.stopping, m.status = true, "Stopping..."
				return m, func() tea.Msg {
					result, err := cancelTurn(ctx, client, base, request)
					return tuiStop{generation, request, result, err}
				}
			}
			break
		}
		switch msg.Type {
		case tea.KeyCtrlO:
			if len(m.input) == 0 {
				ctx, cancel := context.WithCancel(m.ctx)
				m.picker = &tuiPicker{ctx: ctx, cancel: cancel}
				return m, m.loadPage("")
			}
		case tea.KeyEnter:
			if prompt := string(m.input); strings.TrimSpace(prompt) != "" {
				return m, m.submit(prompt)
			}
		case tea.KeyLeft:
			m.cursor = max(0, m.cursor-1)
		case tea.KeyRight:
			m.cursor = min(len(m.input), m.cursor+1)
		case tea.KeyHome:
			for m.cursor > 0 && m.input[m.cursor-1] != '\n' {
				m.cursor--
			}
		case tea.KeyEnd:
			for m.cursor < len(m.input) && m.input[m.cursor] != '\n' {
				m.cursor++
			}
		case tea.KeyBackspace:
			if m.cursor > 0 {
				m.input = slices.Delete(m.input, m.cursor-1, m.cursor)
				m.cursor--
			}
		case tea.KeyDelete:
			if m.cursor < len(m.input) {
				m.input = slices.Delete(m.input, m.cursor, m.cursor+1)
			}
		case tea.KeyCtrlJ:
			m.insert("\n")
		case tea.KeyTab:
			m.insert("\t")
		case tea.KeySpace:
			m.insert(" ")
		case tea.KeyRunes:
			m.insert(string(msg.Runes))
		}
	}
	return m, nil
}

func (m *tuiModel) insert(text string) {
	text = display(text)
	if len(text)+len(string(m.input)) > engine.MaxPromptBytes {
		m.status = fmt.Sprintf("Prompt limit: %d bytes", engine.MaxPromptBytes)
		return
	}
	runes := []rune(text)
	m.input = slices.Insert(m.input, m.cursor, runes...)
	m.cursor += len(runes)
}

func (m *tuiModel) submit(prompt string) tea.Cmd {
	t := turn{Request: newID(), Prompt: prompt, State: "accepted"}
	m.input, m.cursor = nil, 0
	m.pending = t.Request
	m.busy, m.status = true, "Submitting..."
	ctx, client, base := m.ctx, m.client, m.base
	return func() tea.Msg {
		var ack turn
		if err := exchange(ctx, client, http.MethodPost, base, &turn{Request: t.Request, Prompt: t.Prompt}, &ack); err != nil || ack.Request != t.Request {
			t.State = "unconfirmed"
		} else if ack.terminal() {
			t.State, t.Text, t.Error = ack.State, ack.Text, ack.Error
		}
		return tuiSubmission{t}
	}
}

func (m *tuiModel) unresolved() {
	m.live = liveCursor{} // Hide provisional output when lookup is unconfirmed.
	m.status = "Turn unresolved; do not resend. Reopen: arclet tui " + m.session
}

func (m *tuiModel) watchPending() tea.Cmd {
	m.generation++
	m.live, m.stopping = liveCursor{}, false
	for i, t := range m.history {
		if t.terminal() || !validID(t.Request) {
			continue
		}
		m.pending, m.watching, m.canStop = t.Request, i, true
		m.busy, m.status = true, tuiPending
		return m.poll(i, t.Request, false)
	}
	m.pending, m.canStop = "", false
	m.busy, m.status = false, tuiReady
	return nil
}

func (m *tuiModel) poll(index int, request string, delay bool) tea.Cmd {
	ctx, client, base, cursor, generation := m.ctx, m.client, m.base, m.live, m.generation
	return func() tea.Msg {
		msg := tuiResult{generation: generation, index: index, request: request}
		if delay {
			if msg.err = waitLivePoll(ctx); msg.err != nil {
				return msg
			}
		}
		msg.live, msg.err = pollLive(ctx, client, base, request, cursor)
		return msg
	}
}

func (m *tuiModel) View() string {
	width, height := m.width, m.height
	if width <= 0 || height <= 0 {
		width, height = 80, 24
	}
	if m.picker != nil {
		return m.pickerView(width, height)
	}
	composer := m.composerRows(width, min(3, max(1, height-2)))
	budget := max(0, height-2-len(composer))
	// ponytail: transcript excerpts only; use arclet history for full turns.
	history := make([]string, 0, budget)
	for i := len(m.history) - 1; i >= 0 && len(history) < budget; i-- {
		t := m.history[i]
		text, archived := hermesLine(t)
		if !archived {
			text = "You: " + t.Prompt + "\nArclet: " + m.reply(t)
		}
		rows := tuiTail(tuiText(text), width, budget-len(history))
		slices.Reverse(rows)
		history = append(history, rows...)
	}
	slices.Reverse(history)
	rows := append([]string{tuiClip("Arclet: "+tuiOneLine(m.session)+" (Esc/Ctrl-C leave, Ctrl-O sessions, Ctrl-J newline)", width)}, history...)
	status := m.status
	switch {
	case status == tuiPending && m.live.changed:
		status = "Arclet retried; waiting for the committed reply (Ctrl-X to stop)"
	case m.live.text != "" && !m.live.changed:
		if status == tuiPending {
			status = "Provisional (Ctrl-X to stop)"
		} else {
			status = "Provisional — " + status
		}
	}
	rows = append(rows, tuiClip(tuiOneLine(status), width))
	rows = append(rows, composer...)
	return strings.Join(rows[max(len(rows)-height, 0):], "\n")
}

func (m *tuiModel) reply(t turn) string {
	switch {
	case t.Error != "":
		return "Error: " + t.Error
	case t.State == "faulted":
		return "Error: turn faulted"
	case t.State == "cancelled":
		return "Cancelled"
	case !t.terminal() && t.Request == m.pending && m.live.text != "" && !m.live.changed:
		return m.live.text
	case t.State == "unconfirmed":
		return "Submission unconfirmed (" + tuiOneLine(t.Request) + ")"
	case t.State != "done":
		return "Pending (" + tuiOneLine(t.State) + ")"
	default:
		return t.Text
	}
}

func (m *tuiModel) pickerView(width, height int) string {
	p := m.picker
	rows := []string{"Sessions"}
	count := min(len(p.ids), max(0, height-3))
	first := max(0, p.index-count+1)
	for i := first; i < first+count; i++ {
		prefix := "  "
		if i == p.index {
			prefix = "> "
		}
		rows = append(rows, prefix+tuiOneLine(p.ids[i]))
	}
	if p.status != "" {
		rows = append(rows, tuiOneLine(p.status))
	}
	rows = append(rows, "Up/Down select, Enter open, PgDn next, r reload, n new, Esc back")
	for i := range rows {
		rows[i] = tuiClip(rows[i], width)
	}
	return strings.Join(rows[:min(height, len(rows))], "\n")
}

func (m *tuiModel) composerRows(width, limit int) []string {
	before := tuiText(string(m.input[:m.cursor]))
	after := tuiText(string(m.input[m.cursor:]))
	rows := tuiTail("> "+before+"|", width, limit)
	last := rows[len(rows)-1]
	rows = rows[:len(rows)-1]
	for row := range tuiWrap(last+after, width) {
		rows = append(rows, row)
		if len(rows) == limit {
			break
		}
	}
	return rows
}

func tuiText(s string) string {
	return strings.ReplaceAll(display(s), "\t", "    ")
}

func tuiOneLine(s string) string {
	return strings.ReplaceAll(tuiText(s), "\n", " ")
}

// Keep only the last limit rows with viewport-sized scratch, even for tall replies.
func tuiTail(s string, width, limit int) []string {
	var rows []string
	next := 0
	for row := range tuiWrap(s, width) {
		if len(rows) < limit {
			rows = append(rows, row)
		} else {
			rows[next] = row
			next = (next + 1) % limit
		}
	}
	// Rotate the ring back into reading order.
	slices.Reverse(rows[:next])
	slices.Reverse(rows[next:])
	slices.Reverse(rows)
	return rows
}

func tuiWrap(s string, width int) iter.Seq[string] {
	return func(yield func(string) bool) {
		for line := range strings.SplitSeq(s, "\n") {
			for {
				n := len(line)
				if n > width {
					n = tuiBoundary(line, width)
					if n == 0 {
						_, n = utf8.DecodeRuneInString(line)
					}
				}
				if !yield(line[:n]) {
					return
				}
				if n == len(line) {
					break
				}
				line = line[n:]
			}
		}
	}
}

// A byte bound is conservative for wide runes, and never cuts a UTF-8 rune.
func tuiBoundary(s string, n int) int {
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}

func tuiClip(s string, width int) string {
	if len(s) <= width {
		return s
	}
	return s[:tuiBoundary(s, width-1)] + "…"
}

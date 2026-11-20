// Package importer reads operator-supplied historical snapshots, not runtime state.
package importer

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const (
	maxSessions = 10000
	maxMessages = 100000
	maxText     = 16 << 10
	maxTotal    = 64 << 20
)

var errSchema = errors.New("cannot read Hermes snapshot: invalid database or unsupported sessions/messages schema")

type Snapshot struct {
	sessions map[string]*session
	Summary
}

type Summary struct {
	Sessions, Messages, Titles, Parents, Tools, SkippedSessions, SkippedMessages, Rewound, ModelOnly int
}

type session struct {
	id, title, parent, endReason string
	started                      float64
	ended                        *float64
	messages                     []message
}

type message struct {
	ID        int64   `json:"source_id"`
	Role      string  `json:"role"`
	Text      string  `json:"text"`
	Timestamp float64 `json:"timestamp"`
	Replay    bool    `json:"replay"`
}

func sessionID(id string) string {
	return fmt.Sprintf("hermes-%x", sha256.Sum256([]byte(id)))[:63]
}

// ReadHermes loads a bounded snapshot before the caller can open a destination.
func ReadHermes(ctx context.Context, path string) (*Snapshot, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, errors.New("invalid Hermes snapshot path")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 1<<30 {
		return nil, errors.New("Hermes snapshot must be a nonempty regular file of at most 1 GiB")
	}
	for _, suffix := range []string{"-wal", "-journal"} {
		sidecar, err := os.Lstat(path + suffix)
		if (err == nil && (!sidecar.Mode().IsRegular() || sidecar.Size() != 0)) || (err != nil && !errors.Is(err, os.ErrNotExist)) {
			return nil, errors.New("Hermes snapshot is not standalone; use a clean SQLite backup")
		}
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1&_pragma=trusted_schema(OFF)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, errSchema
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var tables int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_list
		WHERE schema='main' AND type='table' AND name IN ('sessions','messages')`).Scan(&tables); err != nil || tables != 2 {
		return nil, errSchema
	}
	s := &Snapshot{sessions: make(map[string]*session)}
	if err := s.readSessions(ctx, db); err != nil {
		return nil, err
	}
	if err := s.readMessages(ctx, db); err != nil {
		return nil, err
	}
	return s, nil
}

// Bound values in SQLite before the driver copies them into Go. A NULL
// projection for a non-null input makes Scan reject the whole row.
func text(column string, limit int) string {
	return fmt.Sprintf(`CASE WHEN %[1]s IS NULL THEN '' WHEN typeof(%[1]s)='text'
		AND length(CAST(%[1]s AS BLOB))<=%[2]d THEN %[1]s END`, column, limit)
}

func validText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }
func finite(v float64) bool   { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func (s *Snapshot) readSessions(ctx context.Context, db *sql.DB) error {
	query := fmt.Sprintf(`SELECT %s, %s, %s, %s,
		CASE WHEN typeof(started_at) IN ('integer','real') THEN started_at END,
		CASE WHEN typeof(ended_at) IN ('integer','real') THEN ended_at END,
		ended_at IS NULL OR typeof(ended_at) IN ('integer','real')
		FROM sessions LIMIT %d`, text("id", 256), text("title", 1024), text("parent_session_id", 256), text("end_reason", 1024), maxSessions+1)
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return errSchema
	}
	defer rows.Close()
	for n := 1; rows.Next(); n++ {
		if n > maxSessions {
			return errors.New("Hermes snapshot exceeds the session row limit")
		}
		var r session
		var endOK bool
		if rows.Scan(&r.id, &r.title, &r.parent, &r.endReason, &r.started, &r.ended, &endOK) != nil ||
			r.id == "" || !validText(r.id) || !validText(r.parent) || !validText(r.title) || !validText(r.endReason) ||
			!finite(r.started) || !endOK || (r.ended != nil && !finite(*r.ended)) || s.sessions[r.id] != nil {
			s.SkippedSessions++
			continue
		}
		s.sessions[r.id] = &r
		s.Sessions++
		if r.title != "" {
			s.Titles++
		}
		if r.parent != "" {
			s.Parents++
		}
	}
	if rows.Err() != nil {
		return errSchema
	}
	return nil
}

func (s *Snapshot) readMessages(ctx context.Context, db *sql.DB) error {
	// Older stores lack later columns: every row was active, uncompacted and
	// user-visible. Summary, hidden and model-only rows are Hermes scaffolding
	// (compaction summaries carry operator instructions); they never replay.
	columns := map[string]string{"active": "1", "compacted": "0", "_compressed_summary": "0", "display_kind": "NULL", "display_metadata": "NULL"}
	names, err := db.QueryContext(ctx, `SELECT name FROM pragma_table_info('messages')`)
	if err != nil {
		return errSchema
	}
	for names.Next() {
		var name string
		if names.Scan(&name) != nil {
			names.Close()
			return errSchema
		}
		if _, ok := columns[name]; ok {
			columns[name] = `"` + name + `"`
		}
	}
	if names.Close() != nil || names.Err() != nil {
		return errSchema
	}
	query := fmt.Sprintf(`SELECT id, %s, %s, %s, %s,
		CASE WHEN typeof(timestamp) IN ('integer','real') THEN timestamp END, %s, %s,
		coalesce(%s, 0) <> 0 OR coalesce(%s, '') = 'hidden', %s
		FROM messages ORDER BY id LIMIT %d`, text("session_id", 256), text("role", 32), text("content", maxText),
		text("tool_calls", maxText), columns["active"], columns["compacted"], columns["_compressed_summary"],
		columns["display_kind"], text(columns["display_metadata"], maxText), maxMessages+1)
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return errSchema
	}
	defer rows.Close()
	var total int
	for n := 1; rows.Next(); n++ {
		if n > maxMessages {
			return errors.New("Hermes snapshot exceeds the message row limit")
		}
		var m message
		var id, raw, calls string
		var a, c int
		var scaffold bool
		var meta string
		if rows.Scan(&m.ID, &id, &m.Role, &raw, &calls, &m.Timestamp, &a, &c, &scaffold, &meta) != nil ||
			m.ID <= 0 || s.sessions[id] == nil || !finite(m.Timestamp) || a < 0 || a > 1 || c < 0 || c > 1 {
			s.SkippedMessages++
			continue
		}
		if a == 0 && c == 0 {
			s.Rewound++
			continue
		}
		if scaffold || modelOnly(meta) {
			s.ModelOnly++
			continue
		}
		tool, ok := m.decode(raw, calls)
		if !ok {
			s.SkippedMessages++
			continue
		}
		m.Replay = a == 1 && c == 0 && !tool && (m.Role == "user" || m.Role == "assistant")
		total += len(m.Text)
		if total > maxTotal {
			return errors.New("Hermes snapshot exceeds the decoded transcript limit")
		}
		r := s.sessions[id]
		r.messages = append(r.messages, m)
		s.Messages++
		if tool {
			s.Tools++
		}
	}
	if rows.Err() != nil {
		return errSchema
	}
	return nil
}

// modelOnly mirrors Hermes's display filter: metadata may carry one extra
// string layer. Unreadable metadata is treated as model-only (fail closed).
func modelOnly(meta string) bool {
	if meta == "" {
		return false
	}
	var v any = meta
	for range 3 {
		text, ok := v.(string)
		if !ok {
			break
		}
		if json.Unmarshal([]byte(text), &v) != nil {
			return true
		}
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return v != nil
	}
	flag, present := obj["model_only"]
	return present && flag != nil && flag != false && flag != float64(0) && flag != ""
}

func (m *message) decode(raw, calls string) (tool, ok bool) {
	switch m.Role {
	case "user", "assistant", "tool", "system", "developer", "session_meta":
	default:
		return false, false
	}
	if !utf8.ValidString(raw) {
		return false, false
	}
	content, marked := strings.CutPrefix(raw, "\x00json:")
	if marked {
		switch {
		case strings.HasPrefix(content, `"`):
			if json.Unmarshal([]byte(content), &raw) != nil {
				return false, false
			}
			raw = strings.ReplaceAll(raw, "\x00", "�")
		default:
			var parts []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal([]byte(content), &parts) != nil {
				return false, false
			}
			var texts []string
			for _, p := range parts {
				if p.Type == "text" || strings.HasSuffix(p.Type, "_text") {
					texts = append(texts, p.Text)
				}
			}
			raw = strings.Join(texts, "\n")
		}
	}
	if !validText(raw) || !validText(calls) {
		return false, false
	}
	m.Text = raw
	if calls = strings.TrimSpace(calls); calls != "" {
		var items []json.RawMessage
		if calls[0] != '[' || json.Unmarshal([]byte(calls), &items) != nil {
			return false, false
		}
		if len(items) != 0 {
			if m.Text != "" {
				m.Text += "\n"
			}
			m.Text += "[tool calls] " + calls
			tool = true
		}
	}
	if m.Role == "tool" {
		m.Text = "[tool result] " + m.Text
		tool = true
	}
	return tool, strings.TrimSpace(m.Text) != "" && len(m.Text) <= maxText
}

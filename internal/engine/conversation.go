package engine

import (
	"context"
	"encoding/json"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
)

const (
	TurnKind       = "turn"
	MemoryKind     = "memory"
	MaxPromptBytes = 16 << 10
	MaxSkillBytes  = 8 << 10
	maxNoteBytes   = 4 << 10
	memoryLabel    = "Saved session note:\n"
)

// PromptKind separates operator commands from provider input.
func PromptKind(prompt string) string {
	verb, _ := commandParts(prompt)
	switch verb {
	case "/remember", "/forget", "/memory":
		return MemoryKind
	default:
		return TurnKind
	}
}

func commandParts(prompt string) (string, string) {
	prompt = strings.TrimSpace(prompt)
	if i := strings.IndexFunc(prompt, unicode.IsSpace); i >= 0 {
		return prompt[:i], strings.TrimSpace(prompt[i:])
	}
	return prompt, ""
}

func (l *Lease) sessionNote(ctx context.Context, before int64) (string, error) {
	// ponytail: derive the current note from completed commands; add a
	// projection only if history scans get expensive.
	var note string
	err := l.e.Pool.QueryRow(ctx, `SELECT coalesce((SELECT result->>'note' FROM arclet_core.task
		WHERE session_id=$1 AND kind=$2 AND id<$3 AND state='done' AND result ? 'note'
		ORDER BY id DESC LIMIT 1), '')`, l.Session, MemoryKind, before).Scan(&note)
	return note, err
}

func (l *Lease) runMemory(ctx context.Context, t *task) error {
	var prompt string
	_ = json.Unmarshal(t.input, &prompt)
	verb, arg := commandParts(prompt)
	out := map[string]string{"error": "use /remember TEXT (at most 4 KiB), /memory, or /forget"}
	switch {
	case verb == "/remember" && arg != "" && len(arg) <= maxNoteBytes:
		out = map[string]string{"note": arg, "text": "Session note saved."}
	case verb == "/forget" && arg == "":
		out = map[string]string{"note": "", "text": "Session note cleared."}
	case verb == "/memory" && arg == "":
		note, err := l.sessionNote(ctx, t.id)
		if err != nil {
			return err
		}
		text := "No saved session note."
		if note != "" {
			text = memoryLabel + note
		}
		out = map[string]string{"text": text}
	}
	return l.finish(ctx, t, Done(out), nil)
}

// ReadySessions finds work the gateway can claim, including interrupted work
// whose old lease is no longer valid. Acquire still decides ownership.
func (e *Engine) ReadySessions(ctx context.Context) ([]string, error) {
	// Oldest waiting work first, so a bounded batch cannot starve a session.
	rows, err := e.Pool.Query(ctx, `SELECT t.session_id FROM arclet_core.task t
		JOIN arclet_core.lease l ON l.session_id=t.session_id
		WHERE (l.runtime_id IS NULL OR l.expires_at < clock_timestamp())
		AND (t.state IN ('ready','running') OR (t.state='sleeping' AND t.wake_at <= clock_timestamp()))
		GROUP BY t.session_id ORDER BY min(t.id) LIMIT 256`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type turnInput struct {
	Prompt string `json:"prompt"`
	Skill  string `json:"skill"`
}

// SubmitTurn binds the operator's skill snapshot to the first admission. A
// retry is identified by the client prompt, not the current gateway settings.
func (e *Engine) SubmitTurn(ctx context.Context, session, requestID, prompt, skill string) (int64, error) {
	kind := PromptKind(prompt)
	if kind != TurnKind || skill == "" {
		return e.Submit(ctx, session, requestID, kind, prompt)
	}
	return e.submit(ctx, session, requestID, kind, mustJSON(turnInput{prompt, skill}), mustJSON(prompt))
}

func (l *Lease) runTurn(ctx context.Context, t *task) error {
	var in turnInput
	if json.Unmarshal(t.input, &in) != nil {
		if json.Unmarshal(t.input, &in.Prompt) != nil {
			in.Prompt = ""
		}
	}
	prompt := in.Prompt
	if len(in.Skill) > MaxSkillBytes {
		return l.finish(ctx, t, Done(map[string]string{"error": "skill exceeds 8 KiB"}), nil)
	}
	if strings.TrimSpace(prompt) == "" || len(prompt) > MaxPromptBytes {
		return l.finish(ctx, t, Done(map[string]string{"error": "prompt must be nonempty text of at most 16 KiB"}), nil)
	}
	note, err := l.sessionNote(ctx, t.id)
	if err != nil {
		return err
	}
	if note != "" {
		note = memoryLabel + note + "\n\n"
	}
	// ponytail: replay a bounded suffix of complete pairs; a newest pair
	// that does not fit leaves no history. Add compaction for longer context.
	rows, err := l.e.Pool.Query(ctx, `WITH recent AS (
		SELECT id, coalesce(input->>'prompt', input #>> '{}') AS prompt, result->>'text' AS answer
		FROM arclet_core.task WHERE session_id=$1 AND kind=$2 AND id<$3 AND state='done'
		AND result ? 'text' ORDER BY id DESC LIMIT 16
	), archive AS (
		SELECT source_id, role, body, lead(role) OVER in_order AS next_role, lead(body) OVER in_order AS answer
		FROM (SELECT source_id, role, body FROM arclet_core.hermes_message WHERE session_id=$1 AND replay
			ORDER BY source_id DESC LIMIT 64) AS tail WINDOW in_order AS (ORDER BY source_id)
	)
	SELECT prompt, answer FROM (
		SELECT true AS native, id, prompt, answer FROM recent
		UNION ALL
		SELECT false, source_id, body, answer FROM archive WHERE role='user' AND next_role='assistant'
	) AS pairs ORDER BY native DESC, id DESC LIMIT 16`, l.Session, TurnKind, t.id)
	if err != nil {
		return err
	}
	pairs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
		var p [2]string
		return p, r.Scan(&p[0], &p[1])
	})
	if err != nil {
		return err
	}
	n := 0
	remaining := (64 << 10) - len(prompt) - len(note) - len(in.Skill)
	for _, pair := range pairs {
		remaining -= len(pair[0]) + len(pair[1])
		if remaining < 0 {
			break
		}
		n++
	}
	messages := make([]message, 0, 2*n+1)
	for i := n - 1; i >= 0; i-- {
		messages = append(messages, message{"user", pairs[i][0]}, message{"assistant", pairs[i][1]})
	}
	messages = append(messages, message{"user", prompt})
	if note != "" {
		messages[0].Content = note + messages[0].Content
	}
	if in.Skill != "" {
		messages = append([]message{{"system", in.Skill}}, messages...)
	}
	x := *t
	x.input = mustJSON(map[string][]message{"messages": messages})
	return l.runModel(ctx, &x)
}

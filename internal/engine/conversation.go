package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/memory"
	"github.com/NevrLabs/arclet/internal/redact"
	"github.com/NevrLabs/arclet/internal/strictjson"
	"github.com/NevrLabs/arclet/internal/workspace"
	"github.com/jackc/pgx/v5"
)

const (
	TurnKind       = "turn"
	MemoryKind     = "memory"
	MaxPromptBytes = 16 << 10
	MaxSkillBytes  = 8 << 10
	maxNoteBytes   = 4 << 10
	memoryLabel    = "Saved session note:\n"
	MaxToolSteps   = 8 // model steps that may request tools in one turn
	maxStepCalls   = 4 // tool calls per model step
	maxTurnContext = 64 << 10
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
	// Rank runnable children by parent age, matching Lease.pick.
	rows, err := e.Pool.Query(ctx, `SELECT t.session_id FROM arclet_core.task t
		JOIN arclet_core.lease l ON l.session_id=t.session_id
		WHERE (l.runtime_id IS NULL OR l.expires_at < clock_timestamp())
		AND (t.state IN ('ready','running') OR (t.state='sleeping' AND t.wake_at <= clock_timestamp()))
		GROUP BY t.session_id ORDER BY min(coalesce(t.parent_id, t.id)) LIMIT 256`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ReadySessionPage is the gateway's round-robin discovery, not a lease claim.
func (e *Engine) ReadySessionPage(ctx context.Context, after *string) ([]string, error) {
	rows, err := e.Pool.Query(ctx, `SELECT l.session_id FROM arclet_core.lease l
		WHERE ($1::text IS NULL OR l.session_id > $1)
		AND (l.runtime_id IS NULL OR l.expires_at < clock_timestamp())
		AND EXISTS (SELECT 1 FROM arclet_core.task t WHERE t.session_id=l.session_id
			AND (t.state IN ('ready','running') OR (t.state='sleeping' AND t.wake_at <= clock_timestamp())))
		ORDER BY l.session_id LIMIT 256`, after)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type message struct {
	Role       string          `json:"role"`
	Content    string          `json:"content"`
	ToolCalls  json.RawMessage `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Parts      []InputPart     `json:"-"` // only projected on the way to Model.Open
}

func (m message) MarshalJSON() ([]byte, error) {
	type plain message
	if len(m.Parts) == 0 {
		return json.Marshal(plain(m))
	}
	if m.Role != "user" || m.ToolCalls != nil || m.ToolCallID != "" {
		return nil, &InputRefusal{Reason: InputInvalid}
	}
	type wirePart struct {
		Type  string  `json:"type"`
		Text  *string `json:"text,omitempty"`
		Image *struct {
			URL string `json:"url"`
		} `json:"image_url,omitempty"`
	}
	parts := make([]wirePart, 0, len(m.Parts)+1)
	text := func(s string) { parts = append(parts, wirePart{Type: "text", Text: &s}) }
	if m.Content != "" {
		text(m.Content)
	}
	for _, p := range m.Parts {
		switch p.Type {
		case "text":
			text(p.Text)
		case "text_file":
			text("Attached text file (data):\n" + p.Text)
		case "image":
			// Canonical base64 contributes 4*ceil(decoded bytes/3), exactly once.
			parts = append(parts, wirePart{Type: "image_url", Image: &struct {
				URL string `json:"url"`
			}{"data:" + p.MIME + ";base64," + p.Data}})
		default:
			return nil, &InputRefusal{Reason: InputInvalid}
		}
	}
	return json.Marshal(struct {
		Role    string     `json:"role"`
		Content []wirePart `json:"content"`
	}{m.Role, parts})
}

const toolContextError = `{"error": "tool result exceeds context budget"}` // jsonb output

func replyBytes(content string) int { return len(mustJSON(content)) }

type toolCall struct {
	ID           string `json:"id"`
	WriteRefusal string `json:"write_refusal,omitempty"`
	Function     struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// turnState is a turn's checkpoint: the tool-loop messages after the prompt
// and the calls of the last model step not yet answered. Pending[0] is the
// call whose child tool task is running.
type turnState struct {
	Steps        int               `json:"steps"`
	Msgs         []message         `json:"msgs"`
	Pending      []toolCall        `json:"pending"`
	Offered      map[string]string `json:"offered,omitempty"`
	ContextChild int64             `json:"context_child_id,omitempty"`
	ContextPhase int               `json:"context_wait_phase,omitempty"`
}

func toolDeclaration(name, description string, schema json.RawMessage) any {
	fn := map[string]any{"name": name, "parameters": schema}
	if description != "" {
		fn["description"] = description
	}
	return map[string]any{"type": "function", "function": fn}
}

func (e *Engine) toolDecls(ctx context.Context, session string, memoryAllowed bool, rules sessionPolicy) ([]any, map[string]string) {
	var out []any
	offered := make(map[string]string)
	mcp := e.mcpSnapshot()
	names := slices.AppendSeq(slices.Collect(maps.Keys(e.Tools)), maps.Keys(mcp))
	slices.Sort(names)
	plan := e.planOffered()
	for _, name := range names {
		if name == PlanToolName && !plan {
			continue // no free slot: never displace an existing declaration
		}
		t, fromMCP := mcp[name]
		if !fromMCP {
			t, _ = e.builtinTool(name)
		}
		t, _, closeRoot := e.lookupSessionTool(ctx, e.Pool, session, name, t, true, fromMCP)
		closeRoot()
		if authority := e.toolAuthority(name, t, fromMCP); authority != "" {
			switch toolDecision(rules, name, t, fromMCP) {
			case ToolApproved:
			case ToolAsk:
				authority = askOffer + authority
			default:
				continue
			}
			out = append(out, toolDeclaration(name, t.Description, t.Schema))
			offered[name] = authority
		}
	}
	if memoryAllowed {
		t, authority := e.memoryTool()
		if authority != "" {
			out = append(out, toolDeclaration(memory.ToolName, t.Description, t.Schema))
			offered[memory.ToolName] = authority
		}
	}
	return out, offered
}

type turnInput struct {
	Prompt string `json:"prompt"`
	Skill  string `json:"skill,omitempty"`
}

const PartsVersion = 1
const ChatPartsWire = "chat_parts_v1"

// InputProfile is installed by the operator for one route. Treat it as
// immutable once shared with the workers and the provider client.
type InputProfile struct {
	Version  int    `json:"version"`
	Endpoint string `json:"endpoint"`
	Model    string `json:"model"`
	Wire     string `json:"wire"`
	Image    bool   `json:"image"`
	TextFile bool   `json:"text_file"`
}

func (p *InputProfile) Matches(endpoint, model string) bool {
	return p != nil && p.Version == PartsVersion && p.Wire == ChatPartsWire &&
		p.Endpoint != "" && p.Model != "" && p.Endpoint == endpoint && p.Model == model
}

func (p *InputProfile) route() string {
	if p == nil || !p.Matches(p.Endpoint, p.Model) || !p.Image && !p.TextFile {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(mustJSON([2]string{p.Endpoint, p.Model})))
}

type InputPart struct {
	Type string `json:"type"`
	MIME string `json:"mimeType,omitempty"`
	Data string `json:"data,omitempty"`
	Text string `json:"text,omitempty"`
}

func (p InputPart) MarshalJSON() ([]byte, error) {
	type plain InputPart
	if p.Type == "image" {
		return json.Marshal(plain(p))
	}
	return json.Marshal(struct {
		Type string `json:"type"`
		MIME string `json:"mimeType,omitempty"`
		Text string `json:"text"`
	}{p.Type, p.MIME, p.Text})
}

type InputRefusal struct {
	Reason string `json:"reason"`
	Block  *int   `json:"blockIndex,omitempty"`
}

func (e *InputRefusal) Error() string { return e.Reason }

const (
	InputInvalid         = "input_invalid"
	InputTooLarge        = "input_too_large"
	InputUnsupported     = "input_unsupported"
	InputWireUnsupported = "input_wire_unsupported"
	MaxInputParts        = 16
	maxAttachments       = 4
	maxAttachmentBytes   = 16 << 10
)

// InputFields reads a strict JSON object before decoding its members.
func InputFields(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	return strictjson.Fields(raw)
}

// InputString rejects NUL and unpaired escaped surrogates.
func InputString(raw json.RawMessage, out *string) bool { return strictjson.String(raw, out) }

// DecodeInputParts validates the canonical storage/admission shape. B1 uses
// this without any model authority so disabling parts cannot erase history.
func DecodeInputParts(version, raw json.RawMessage) ([]InputPart, string, *InputRefusal) {
	invalid := &InputRefusal{Reason: InputInvalid}
	if string(version) != "1" || len(raw) == 0 || raw[0] != '[' || !utf8.Valid(raw) {
		return nil, "", invalid
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return nil, "", invalid
	}
	var parts []InputPart
	for dec.More() {
		i := len(parts)
		if i == MaxInputParts {
			return nil, "", &InputRefusal{InputTooLarge, &i}
		}
		var obj json.RawMessage
		if dec.Decode(&obj) != nil {
			return nil, "", invalid
		}
		fields, ok := InputFields(obj)
		var p InputPart
		if !ok || !InputString(fields["type"], &p.Type) {
			return nil, "", &InputRefusal{InputInvalid, &i}
		}
		switch p.Type {
		case "text":
			ok = len(fields) == 2 && InputString(fields["text"], &p.Text)
		case "image":
			ok = len(fields) == 3 && InputString(fields["mimeType"], &p.MIME) && InputString(fields["data"], &p.Data)
		case "text_file":
			ok = len(fields) == 3 && InputString(fields["mimeType"], &p.MIME) && InputString(fields["text"], &p.Text)
		default:
			ok = false
		}
		if !ok {
			return nil, "", &InputRefusal{InputInvalid, &i}
		}
		parts = append(parts, p)
	}
	if end, err := dec.Token(); err != nil || end != json.Delim(']') || dec.Decode(new(any)) != io.EOF {
		return nil, "", invalid
	}
	caption, refusal := ValidateInputParts(parts)
	return parts, caption, refusal
}

func ValidateInputParts(parts []InputPart) (string, *InputRefusal) {
	if len(parts) > MaxInputParts {
		return "", &InputRefusal{Reason: InputTooLarge}
	}
	var captions []string
	remaining, attachments, captionBytes := maxAttachmentBytes, 0, 0
	for i, p := range parts {
		var reason string
		switch p.Type {
		case "text":
			if !utf8.ValidString(p.Text) || strings.ContainsRune(p.Text, 0) || p.MIME != "" || p.Data != "" {
				reason = InputInvalid
			} else if len(p.Text) > MaxPromptBytes-captionBytes {
				reason = InputTooLarge
			} else {
				captions = append(captions, p.Text)
				captionBytes += len(p.Text) + 1
			}
		case "image", "text_file":
			attachments++
			if attachments > maxAttachments {
				reason = InputTooLarge
			} else if p.Type == "image" {
				var n int
				n, reason = checkImage(p, remaining)
				remaining -= n
			} else if p.MIME != "text/plain" || p.Data != "" || p.Text == "" || !utf8.ValidString(p.Text) || strings.ContainsRune(p.Text, 0) {
				reason = InputInvalid
			} else if len(p.Text) > remaining {
				reason = InputTooLarge
			} else {
				remaining -= len(p.Text)
			}
		default:
			reason = InputInvalid
		}
		if reason != "" {
			return "", &InputRefusal{reason, &i}
		}
	}
	caption := strings.Join(captions, "\n")
	if attachments == 0 || PromptKind(caption) != TurnKind {
		return "", &InputRefusal{Reason: InputInvalid}
	}
	return caption, nil
}

func checkImage(p InputPart, remaining int) (int, string) {
	b64 := base64.StdEncoding.Strict()
	if len(p.Data) > b64.EncodedLen(remaining) {
		return 0, InputTooLarge
	}
	if len(p.Data) == 0 || len(p.Data)%4 != 0 || strings.ContainsAny(p.Data, "\r\n") || p.Text != "" {
		return 0, InputInvalid
	}
	n := b64.DecodedLen(len(p.Data))
	if strings.HasSuffix(p.Data, "=") {
		n--
	}
	if strings.HasSuffix(p.Data, "==") {
		n--
	}
	if n > remaining {
		return 0, InputTooLarge
	}
	format := "png"
	switch p.MIME {
	case "image/png":
	case "image/jpeg":
		format = "jpeg"
	default:
		return 0, InputInvalid
	}
	data, err := b64.DecodeString(p.Data)
	if err != nil || len(data) != n || b64.EncodeToString(data) != p.Data {
		return 0, InputInvalid
	}
	cfg, got, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || got != format || cfg.Width < 1 || cfg.Height < 1 {
		return 0, InputInvalid
	}
	if cfg.Width > 2048 || cfg.Height > 2048 || cfg.Width*cfg.Height > 1<<20 {
		return 0, InputTooLarge
	}
	img, got, err := image.Decode(bytes.NewReader(data))
	if err != nil || got != format || img.Bounds().Dx() != cfg.Width || img.Bounds().Dy() != cfg.Height {
		return 0, InputInvalid
	}
	return n, ""
}

type partInput struct {
	PartsVersion int         `json:"parts_version,omitempty"`
	Parts        []InputPart `json:"parts,omitempty"`
}

type storedTurn struct {
	turnInput
	partInput
	InputRoute  string `json:"input_route,omitempty"`
	ChildReport bool   `json:"child_report,omitempty"`
}

func structuredFields(fields map[string]json.RawMessage) bool {
	for key := range fields {
		if strings.EqualFold(key, "parts") || strings.EqualFold(key, "parts_version") || strings.EqualFold(key, "input_route") {
			return true
		}
	}
	return false
}

// decodePartsTurn handles only the structured branch; the legacy decoder
// remains permissive for the same text-only inputs as before.
func decodePartsTurn(raw json.RawMessage, persisted bool) (in storedTurn, found bool, refusal *InputRefusal) {
	var probe map[string]json.RawMessage
	if json.Unmarshal(raw, &probe) != nil || !structuredFields(probe) {
		return in, false, nil
	}
	invalid := &InputRefusal{Reason: InputInvalid}
	fields, ok := InputFields(raw)
	if !ok {
		return in, true, invalid
	}
	for key := range fields {
		switch key {
		case "parts_version", "parts", "prompt", "skill":
		case "context_budget", "input_route", "memory_snapshot", "skill_snapshot", "model_selection":
			if !persisted {
				return in, true, invalid
			}
		default:
			return in, true, invalid
		}
	}
	parts, caption, refusal := DecodeInputParts(fields["parts_version"], fields["parts"])
	if refusal != nil {
		return in, true, refusal
	}
	if p := fields["prompt"]; p != nil || persisted {
		if !InputString(p, &in.Prompt) || in.Prompt != caption {
			return in, true, invalid
		}
	}
	if s := fields["skill"]; s != nil && !InputString(s, &in.Skill) {
		return in, true, invalid
	}
	if persisted && (!InputString(fields["input_route"], &in.InputRoute) || len(in.InputRoute) != sha256.Size*2 ||
		strings.Trim(in.InputRoute, "0123456789abcdef") != "") {
		return in, true, invalid
	}
	in.Prompt = caption
	in.partInput = partInput{PartsVersion, parts}
	return in, true, nil
}

func checkInputKinds(parts []InputPart, image, textFile bool) *InputRefusal {
	for i, p := range parts {
		if p.Type == "image" && !image || p.Type == "text_file" && !textFile {
			return &InputRefusal{InputUnsupported, &i}
		}
	}
	return nil
}

func (p *InputProfile) checkAdmission(parts []InputPart) *InputRefusal {
	if p == nil || !p.Image && !p.TextFile {
		return checkInputKinds(parts, false, false)
	}
	if p.route() == "" {
		return &InputRefusal{Reason: InputWireUnsupported}
	}
	return checkInputKinds(parts, p.Image, p.TextFile)
}

func (p *InputProfile) checkRoute(route string, parts []InputPart) *InputRefusal {
	if len(parts) == 0 {
		return nil
	}
	if route == "" || p.route() != route {
		return &InputRefusal{Reason: InputWireUnsupported}
	}
	return checkInputKinds(parts, p.Image, p.TextFile)
}

const (
	MinContextTokens     = 8192
	MaxContextTokens     = 262144
	defaultContextTokens = 196608
	contextVersion       = 1
	contextFrame         = 256
	messageFrame         = 8
	toolFrame            = 16
)

type contextPolicy struct {
	Version  int  `json:"version"`
	Tokens   int  `json:"tokens"`
	Explicit bool `json:"explicit"`
}

func defaultContextPolicy() contextPolicy {
	return contextPolicy{Version: contextVersion, Tokens: defaultContextTokens}
}

func (p contextPolicy) valid() bool {
	return p.Version == contextVersion && p.Tokens >= MinContextTokens && p.Tokens <= MaxContextTokens &&
		(p.Explicit || p.Tokens == defaultContextTokens)
}

type inputProjectionKey struct{}

type inputProjection struct {
	hash            [sha256.Size]byte
	route           string
	image, textFile bool
}

// Source-kind authority comes from the typed parts: text_file and text share
// a wire type. Redaction cannot change any part kind, URL or route. Bind this
// metadata to the exact projected request sent to the opener.
func modelContext(ctx context.Context, policy contextPolicy, profile *InputProfile, request json.RawMessage, messages []message) context.Context {
	ctx = context.WithValue(ctx, contextBudgetKey{}, policy)
	var projection inputProjection
	for _, m := range messages {
		for _, part := range m.Parts {
			projection.image = projection.image || part.Type == "image"
			projection.textFile = projection.textFile || part.Type == "text_file"
		}
	}
	if projection.image || projection.textFile {
		projection.hash, projection.route = sha256.Sum256(request), profile.route()
		ctx = context.WithValue(ctx, inputProjectionKey{}, projection)
	}
	return ctx
}

// CheckModelParts rejects arrays not built by the engine's typed projector.
// Wire/route comes first, then the distinct source kinds and budget policy.
func CheckModelParts(ctx context.Context, profile *InputProfile, endpoint, model string, request json.RawMessage) error {
	if !profile.Matches(endpoint, model) || profile.route() == "" {
		return &InputRefusal{Reason: InputWireUnsupported}
	}
	p, ok := ctx.Value(inputProjectionKey{}).(inputProjection)
	if ok && p.route != profile.route() {
		return &InputRefusal{Reason: InputWireUnsupported}
	}
	if !ok || p.hash != sha256.Sum256(request) {
		return &InputRefusal{Reason: InputInvalid}
	}
	if p.image && !profile.Image || p.textFile && !profile.TextFile {
		return &InputRefusal{Reason: InputUnsupported}
	}
	if budget, ok := ctx.Value(contextBudgetKey{}).(contextPolicy); !ok || !budget.valid() {
		return ErrContextBudget
	}
	return nil
}

func decodeTurn(raw json.RawMessage) (turnInput, contextPolicy, bool) {
	var in struct {
		turnInput
		Budget json.RawMessage `json:"context_budget"`
	}
	policy := defaultContextPolicy()
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return in.turnInput, policy, false
	}
	switch raw = bytes.TrimSpace(raw); raw[0] {
	case '"':
		return in.turnInput, policy, json.Unmarshal(raw, &in.Prompt) == nil
	case '{':
		if json.Unmarshal(raw, &in) == nil {
			if in.Budget == nil {
				return in.turnInput, policy, true
			}
			policy = contextPolicy{}
			return in.turnInput, policy, json.Unmarshal(in.Budget, &policy) == nil && policy.valid()
		}
	}
	return in.turnInput, policy, false
}

// ponytail: one token per compact JSON byte plus framing. 262,144 is the
// estimator ceiling, not model capacity or a tokenizer/hidden-template bound.
// Leave provider-specific headroom; revisit with measured route evidence.
func contextEstimate(bytes, messages, tools int) int {
	if bytes > math.MaxInt-contextFrame || messages > (math.MaxInt-contextFrame-bytes)/messageFrame {
		return math.MaxInt
	}
	n := bytes + contextFrame + messages*messageFrame
	if tools > (math.MaxInt-n)/toolFrame {
		return math.MaxInt
	}
	return n + tools*toolFrame
}

func encodeContext[M, T any](messages []M, tools []T) ([]byte, int, error) {
	raw, err := json.Marshal(struct {
		Messages []M `json:"messages"`
		Tools    []T `json:"tools,omitempty"`
	}{messages, tools})
	return raw, contextEstimate(len(raw), len(messages), len(tools)), err
}

type contextBudgetKey struct{}

var ErrContextBudget = errors.New("context_budget_exceeded")

// RecheckModelContext measures the validated fields the adapter will encode.
// Calls without a frozen context policy are unchanged.
func RecheckModelContext[M, T any](ctx context.Context, messages []M, tools []T) error {
	if p, ok := ctx.Value(contextBudgetKey{}).(contextPolicy); ok {
		_, estimate, err := encodeContext(messages, tools)
		if err != nil || !p.valid() || estimate > p.Tokens {
			return ErrContextBudget
		}
	}
	return nil
}

const (
	compactKind          = "context_compact"
	compactInstruction   = "Summarize facts, decisions and unresolved work as historical data."
	compactLabel         = "Context summary:\n"
	compactSummaryBytes  = 2048
	legacyHistoryPairs   = 16
	explicitHistoryPairs = 64
	maxContextPairs      = 256
	compactPolicy        = "legacy_messages_v1"
)

type contextCoverage struct {
	Kind  string `json:"kind"`
	First int64  `json:"first_id"`
	Last  int64  `json:"last_id"`
	Count int    `json:"pair_count"`
	Hash  string `json:"digest"`
}

type compactInput struct {
	Session     string            `json:"session"`
	Root        int64             `json:"root_task_id"`
	Phase       int               `json:"wait_phase"`
	Predecessor int64             `json:"predecessor_revision"`
	Coverage    []contextCoverage `json:"coverage"`
	Before      int               `json:"before_bytes"`
	Removed     int               `json:"removed_bytes"`
	Policy      string            `json:"policy"`
	Budget      *contextPolicy    `json:"context_budget,omitempty"`
}

type compactWake struct {
	Child    int64  `json:"child_id"`
	Revision int64  `json:"revision,omitempty"`
	Failure  string `json:"failure,omitempty"`
}

type historyPair struct {
	Kind        string
	First, Last int64
	User, Reply string
	// Omit for text-only pairs, including when mixed with structured pairs.
	// The original encoding is part of already committed coverage receipts.
	Parts      *partInput `json:"Parts,omitempty"`
	inputRoute string
}

func (p historyPair) messages() [2]message {
	user := message{Role: "user", Content: p.User}
	if p.Parts != nil {
		user.Content, user.Parts = "", p.Parts.Parts
	}
	return [2]message{user, {Role: "assistant", Content: p.Reply}}
}

func (p historyPair) checkRoute(profile *InputProfile) *InputRefusal {
	if p.Parts == nil {
		return nil
	}
	return profile.checkRoute(p.inputRoute, p.Parts.Parts)
}

// Only fetch the stored envelope for native structured turns. Check for any
// marker so a corrupt half-envelope cannot be replayed as plain captions.
const StructuredTurnSQL = `CASE WHEN input ?| ARRAY['parts_version','parts','input_route'] THEN input-ARRAY['memory_snapshot','skill_snapshot','skill','model_selection'] END`

func ReadInputParts(raw json.RawMessage) ([]InputPart, error) {
	in, found, refusal := decodePartsTurn(raw, true)
	if refusal != nil {
		return nil, refusal
	}
	if !found {
		return nil, &InputRefusal{Reason: InputInvalid}
	}
	return in.Parts, nil
}

func (p historyPair) size() int {
	m := p.messages()
	return len(mustJSON(m[0])) + len(mustJSON(m[1])) + 2
}

func coverageOf(pairs []historyPair) []contextCoverage {
	var coverage []contextCoverage
	for len(pairs) != 0 {
		n := 1
		for n < len(pairs) && pairs[n].Kind == pairs[0].Kind {
			n++
		}
		coverage = append(coverage, contextCoverage{pairs[0].Kind, pairs[0].First, pairs[n-1].Last, n,
			fmt.Sprintf("%x", sha256.Sum256(mustJSON(pairs[:n])))})
		pairs = pairs[n:]
	}
	return coverage
}

// Pair over the eligible archive, before applying any covered-through cursor.
// A late history-only row even inside a covered interval cannot change pairing.
const archiveOrder = `SELECT source_id, role, body,
	lead(source_id) OVER w AS next_id, lead(role) OVER w AS next_role,
	lead(body) OVER w AS answer, lag(role) OVER w AS prev_role
	FROM arclet_core.hermes_message WHERE session_id=$1 AND replay
	WINDOW w AS (ORDER BY source_id)`

type contextQuery interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

func historyPairs(ctx context.Context, q contextQuery, session string, root, archiveAfter, nativeAfter int64, limit int) ([]historyPair, error) {
	// Pair and page by the separate archive/native keys, without a cropped archive tail.
	rows, err := q.Query(ctx, `WITH archive AS (`+archiveOrder+`)
		SELECT kind, first_id, last_id, prompt, answer, structured FROM (
			SELECT 'archive' AS kind, source_id AS first_id, next_id AS last_id, body AS prompt, answer, NULL::jsonb AS structured
			FROM archive WHERE source_id>$3 AND role='user' AND next_role='assistant'
			UNION ALL
			SELECT 'native', id, id, coalesce(input->>'prompt', input #>> '{}'), result->>'text', `+StructuredTurnSQL+`
			FROM arclet_core.task WHERE session_id=$1 AND id>$4 AND id<$2 AND kind='turn'
			AND parent_id IS NULL AND state='done' AND result->>'text' IS NOT NULL
		) AS pairs ORDER BY kind COLLATE "C", first_id LIMIT $5`, session, root, archiveAfter, nativeAfter, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (historyPair, error) {
		var p historyPair
		var raw json.RawMessage
		if err := r.Scan(&p.Kind, &p.First, &p.Last, &p.User, &p.Reply, &raw); err != nil {
			return p, err
		}
		if raw != nil {
			in, found, refusal := decodePartsTurn(raw, true)
			if refusal != nil {
				return p, refusal
			}
			if !found {
				return p, &InputRefusal{Reason: InputInvalid}
			}
			p.Parts, p.inputRoute = &in.partInput, in.InputRoute
		}
		return p, nil
	})
}

type contextRevision struct {
	id, child, archive, native int64
	text                       string
}

func (l *Lease) currentContext(ctx context.Context, q contextQuery) (contextRevision, error) {
	var r contextRevision
	err := q.QueryRow(ctx, `WITH published AS (
		SELECT revision, task_id, coverage FROM arclet_core.context_event WHERE session_id=$1 AND disposition='compacted'
	), cutoff AS (
		SELECT max((c->>'last_id')::bigint) FILTER (WHERE c->>'kind'='archive') AS archive,
			max((c->>'last_id')::bigint) FILTER (WHERE c->>'kind'='native') AS native
		FROM published, jsonb_array_elements(coverage) c
	), current AS (SELECT revision, task_id FROM published ORDER BY revision DESC LIMIT 1)
	SELECT coalesce(revision,0), coalesce(task_id,0), coalesce(archive,0), coalesce(native,0), coalesce(t.result->>'text','')
	FROM cutoff LEFT JOIN current ON true LEFT JOIN arclet_core.task t ON t.id=current.task_id
	AND t.session_id=$1 AND t.kind=$2 AND t.state='done'`, l.Session, compactKind).Scan(&r.id, &r.child, &r.archive, &r.native, &r.text)
	return r, err
}

// ReadCompactedHistory verifies a bounded prefix of published receipts against
// their ordered source pairs in the caller's read-only snapshot. A nil pin
// selects the latest revision; a non-nil zero keeps the canonical projection.
func ReadCompactedHistory(ctx context.Context, tx pgx.Tx, session string, pin *int64) (revision int64, summary string, archive, native []int64, err error) {
	const maxReplayRevisions = 1024 // ponytail: verify in place; index proven membership if loads outgrow this bound.
	if pin != nil && *pin == 0 {
		return 0, "", nil, nil, nil
	}
	if pin == nil {
		err = tx.QueryRow(ctx, `SELECT coalesce(max(revision),0) FROM arclet_core.context_event
			WHERE session_id=$1 AND disposition='compacted'`, session).Scan(&revision)
		if err != nil || revision == 0 {
			return
		}
	} else {
		revision = *pin
	}
	invalid := errors.New("cannot verify compacted history")
	if revision < 1 || revision > maxReplayRevisions {
		return 0, "", nil, nil, invalid
	}
	type receipt struct {
		rev, root int64
		coverage  []contextCoverage
	}
	rows, err := tx.Query(ctx, `SELECT e.revision, e.root_task_id, e.coverage
		FROM arclet_core.context_event e JOIN arclet_core.task c ON c.id=e.task_id
		JOIN arclet_core.attempt a ON a.task_id=c.id AND a.attempt_no=e.attempt_no
		WHERE e.session_id=$1 AND e.disposition='compacted' AND e.revision<=$2
		AND c.session_id=$1 AND c.kind=$3 AND c.parent_id=e.root_task_id
		AND c.state='done' AND a.state='done' ORDER BY e.revision`, session, revision, compactKind)
	if err != nil {
		return 0, "", nil, nil, err
	}
	receipts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (receipt, error) {
		var r receipt
		return r, row.Scan(&r.rev, &r.root, &r.coverage)
	})
	if err != nil || int64(len(receipts)) != revision {
		return 0, "", nil, nil, invalid
	}
	var archiveAfter, nativeAfter int64
	for i, r := range receipts {
		if r.rev != int64(i)+1 || len(r.coverage) == 0 || len(r.coverage) > 2 {
			return 0, "", nil, nil, invalid
		}
		count := 0
		for _, span := range r.coverage {
			if span.Count < 1 || span.Count > maxContextPairs {
				return 0, "", nil, nil, invalid
			}
			count += span.Count
		}
		if count > maxContextPairs {
			return 0, "", nil, nil, invalid
		}
		pairs, err := historyPairs(ctx, tx, session, r.root, archiveAfter, nativeAfter, count)
		if err != nil || !slices.Equal(coverageOf(pairs), r.coverage) {
			return 0, "", nil, nil, invalid
		}
		for _, pair := range pairs {
			if pair.Kind == "archive" {
				archive = append(archive, pair.First, pair.Last)
				archiveAfter = pair.Last
			} else {
				native = append(native, pair.First)
				nativeAfter = pair.Last
			}
		}
	}
	err = tx.QueryRow(ctx, `SELECT c.result->>'text' FROM arclet_core.context_event e
		JOIN arclet_core.task c ON c.id=e.task_id
		WHERE e.session_id=$1 AND e.disposition='compacted' AND e.revision=$2`, session, revision).Scan(&summary)
	if err != nil || !validSummary(summary) {
		return 0, "", nil, nil, invalid
	}
	return revision, compactLabel + summary, archive, native, nil
}

func (l *Lease) archiveOrphans(ctx context.Context) (*contextEvent, error) {
	var count, first, last int64
	err := l.e.Pool.QueryRow(ctx, `WITH archive AS (`+archiveOrder+`)
		SELECT count(*), coalesce(min(source_id),0), coalesce(max(source_id),0) FROM archive
		WHERE (role='user' AND next_role IS DISTINCT FROM 'assistant')
		OR (role='assistant' AND prev_role IS DISTINCT FROM 'user')`, l.Session).Scan(&count, &first, &last)
	if err != nil || count == 0 {
		return nil, err
	}
	return &contextEvent{disposition: "archive_unpaired", reason: "unpaired",
		details: map[string]any{"count": count, "first_id": first, "last_id": last}}, nil
}

func summaryMessage(text string) message {
	return message{Role: "assistant", Content: compactLabel + text}
}

func summaryMessages(prior string, pairs []historyPair) []message {
	msgs := []message{{Role: "system", Content: compactInstruction}}
	if prior != "" {
		msgs = append(msgs, summaryMessage(prior))
	}
	// Quote the transcript as data. Identify attachments in the quote, but
	// send their bytes only in the labeled parts following it.
	quoted := slices.Clone(pairs)
	var parts []InputPart
	for i, p := range pairs {
		if p.Parts == nil {
			continue
		}
		quoted[i].Parts = nil
		for j, part := range p.Parts.Parts {
			if part.Type != "text" {
				label := fmt.Sprintf("Attachment (pair %d, block %d):", i, j)
				quoted[i].User += "\n[" + label + "]"
				parts = append(parts, InputPart{Type: "text", Text: label}, part)
			}
		}
	}
	return append(msgs, message{Role: "user", Content: string(mustJSON(quoted)), Parts: parts})
}

func summaryCharge(m message) int { return len(mustJSON(m)) + 1 + messageFrame }

func (p contextPolicy) summaryLimit() int { return min(compactSummaryBytes, p.Tokens/8) }

type contextRoom struct{ bytes, tokens int }

func (p contextPolicy) historyFits(room contextRoom, pairs, bytes, summary int) bool {
	pairLimit := legacyHistoryPairs
	if p.Explicit {
		pairLimit = explicitHistoryPairs
	}
	return pairs <= pairLimit && bytes+summary+pairs*2*messageFrame <= room.tokens &&
		(p.Explicit || bytes+max(0, summary-messageFrame) <= room.bytes)
}

func contextRange(pairs []historyPair, remaining int) map[string]any {
	details := map[string]any{"remaining_bytes": remaining, "pairs_seen": len(pairs)}
	if len(pairs) != 0 {
		first, last := pairs[0], pairs[len(pairs)-1]
		details["first_kind"], details["first_id"] = first.Kind, first.First
		details["last_kind"], details["last_id"] = last.Kind, last.Last
	}
	return details
}

func (l *Lease) planCompaction(ctx context.Context, t *task, st turnState, policy contextPolicy, rev contextRevision, pairs []historyPair, room contextRoom, historyBytes, summarySize int) error {
	refuse := func(reason string) error {
		details := contextRange(pairs, room.bytes)
		details["remaining_tokens"] = room.tokens
		return l.refuseContext(ctx, t, "context_budget_exceeded", reason, details)
	}
	var batches int
	if err := l.e.Pool.QueryRow(ctx, `SELECT count(*) FROM arclet_core.context_event
		WHERE session_id=$1 AND root_task_id=$2 AND disposition='compacted'`, l.Session, t.id).Scan(&batches); err != nil {
		return err
	}
	if batches >= 32 {
		return refuse("batch_limit")
	}
	// Reserve one summary in both budgets. Never compact the newest two pairs.
	var needed, removed int
	for !policy.historyFits(room, len(pairs)-needed, historyBytes-removed, policy.summaryLimit()) {
		if len(pairs)-needed <= 2 {
			return refuse("protected_suffix")
		}
		removed += pairs[needed].size()
		needed++
	}
	if needed == 0 { // the already committed summary does not fit
		if len(pairs) <= 2 {
			return refuse("protected_suffix")
		}
		needed = 1
	}
	n := sort.Search(needed, func(i int) bool {
		_, estimate, _ := encodeContext(summaryMessages(rev.text, pairs[:i+1]), []any(nil))
		return estimate > policy.Tokens
	})
	if n == 0 {
		return refuse("oldest_pair")
	}
	size := summarySize + 2*n*messageFrame
	for _, p := range pairs[:n] {
		size += p.size()
	}
	in := compactInput{Session: l.Session, Root: t.id, Phase: t.phase + 1, Predecessor: rev.id,
		Coverage: coverageOf(pairs[:n]), Before: policy.Tokens - room.tokens + summarySize + historyBytes + len(pairs)*2*messageFrame,
		Removed: size, Policy: compactPolicy, Budget: &policy}
	out := Spawn(st, compactKind, in)
	out.compact = &in
	return l.finish(ctx, t, out, nil)
}

// SubmitTurn binds the operator's skill snapshot to the first admission. A
// retry is identified by the client prompt, not the current gateway settings.
func (e *Engine) SubmitTurn(ctx context.Context, session, requestID, prompt, skill string) (int64, error) {
	id, _, err := e.SubmitTurnOnce(ctx, session, requestID, prompt, skill)
	return id, err
}

// SubmitTurnOnce reports inserted only after this call's new admission commits
// successfully. An exact retry returns the original ID with inserted false.
// On error the ID is not a receipt and inserted is always false.
func (e *Engine) SubmitTurnOnce(ctx context.Context, session, requestID, prompt, skill string) (int64, bool, error) {
	return e.SubmitTurnWithCandidate(ctx, session, requestID, prompt, skill, nil)
}

// SubmitTurnWithCandidate has the same receipt as SubmitTurnOnce. Candidate
// observes only this call's provisional insert, inside the transaction. It
// must not do I/O or confer authority; only the returned receipt can promote it.
func (e *Engine) SubmitTurnWithCandidate(ctx context.Context, session, requestID, prompt, skill string, candidate func(int64)) (int64, bool, error) {
	kind, request := PromptKind(prompt), mustJSON(prompt)
	raw := request
	if kind == TurnKind && (!utf8.ValidString(prompt) || !utf8.ValidString(skill)) {
		return 0, false, errors.New("invalid turn text")
	}
	if kind == TurnKind && skill != "" {
		raw = mustJSON(turnInput{prompt, skill})
	}
	return e.submit(ctx, session, requestID, kind, raw, request, candidate)
}

// SubmitPartsWithCandidate derives the caption and charges only ordered parts
// to the request identity, using the same insert and commit receipt as text.
func (e *Engine) SubmitPartsWithCandidate(ctx context.Context, session, requestID string, version, parts json.RawMessage, skill string, candidate func(int64)) (int64, bool, error) {
	raw := mustJSON(struct {
		Version json.RawMessage `json:"parts_version"`
		Parts   json.RawMessage `json:"parts"`
		Skill   string          `json:"skill"`
	}{version, parts, skill})
	return e.submit(ctx, session, requestID, TurnKind, raw, raw, candidate)
}

func (l *Lease) runTurn(ctx context.Context, t *task) error {
	target, err := l.e.turnModel(t.input)
	if err != nil {
		return l.finish(ctx, t, Done(map[string]string{"error": err.Error()}), nil)
	}
	opener := target.Opener
	profile := l.e.turnInputProfile()
	skill, ok := checkedSkillSnapshot(t.input)
	if !ok {
		return l.finish(ctx, t, Done(map[string]string{"error": ErrSkillSnapshotInvalid.Error()}), nil)
	}
	snapshot, ok := l.e.checkedMemorySnapshot(t.input)
	if !ok {
		return l.finish(ctx, t, writeError(memoryInvalid, false), nil)
	}
	media, structured, refusal := decodePartsTurn(t.input, true)
	if refusal != nil {
		return l.finish(ctx, t, Done(map[string]string{"error": refusal.Reason}), nil)
	}
	if refusal := profile.checkRoute(media.InputRoute, media.Parts); refusal != nil {
		return l.finish(ctx, t, Done(map[string]string{"error": refusal.Reason}), nil)
	}
	in, policy, ok := decodeTurn(t.input)
	if !ok || l.e.ModelRegistry != nil && !policy.Explicit {
		return l.refuseContext(ctx, t, "context_budget_exceeded", "policy", nil)
	}
	prompt := in.Prompt
	if len(in.Skill) > MaxSkillBytes {
		return l.finish(ctx, t, Done(map[string]string{"error": "skill exceeds 8 KiB"}), nil)
	}
	// M1: only the structured path admits an empty caption. Text-only
	// turns retain the nonempty prompt guard and byte limit.
	maxPrompt := MaxPromptBytes
	// Reports have a bounded reply plus a JSON envelope, not a front-door prompt.
	var report struct {
		ChildReport bool `json:"child_report"`
	}
	if !structured && json.Unmarshal(t.input, &report) == nil && report.ChildReport {
		maxPrompt = maxChildReportPrompt
	}
	if !structured && strings.TrimSpace(prompt) == "" || len(prompt) > maxPrompt {
		return l.finish(ctx, t, Done(map[string]string{"error": "prompt must be nonempty text of at most 16 KiB"}), nil)
	}
	note, err := l.sessionNote(ctx, t.id)
	if err != nil {
		return err
	}
	if note != "" {
		note = memoryLabel + note + "\n\n"
	}
	// Rebuild the mandatory context each phase. The note starts on the prompt;
	// it moves to the oldest retained user message only if history fits.
	var messages []message
	if skill.Version != 0 {
		messages = append(messages, message{Role: "system", Content: skill.block()})
	} else if in.Skill != "" {
		messages = append(messages, message{Role: "system", Content: in.Skill})
	}
	if block := snapshot.Block(); block != "" {
		messages = append(messages, message{Role: "system", Content: block})
	}
	firstUser := len(messages)
	// M1: only the structured path builds ordered caption parts instead
	// of the old note + prompt string. Do not duplicate the caption.
	user := func(note string) message {
		if structured {
			return message{Role: "user", Content: note, Parts: media.Parts}
		}
		return message{Role: "user", Content: note + prompt}
	}
	messages = append(messages, user(note))
	var st turnState
	if json.Unmarshal(t.cp, &st) != nil {
		return l.finish(ctx, t, Done(map[string]string{"error": "bad turn checkpoint"}), nil)
	}
	// Checkpoint messages and result wakes have already round-tripped through jsonb.
	mandatory := append(messages, st.Msgs...)
	fallback := interruptedResult // also used when an unsafe child cannot be replayed
	if replyBytes(toolContextError) > replyBytes(fallback) {
		fallback = toolContextError
	}
	minReply := replyBytes(fallback)
	for _, c := range st.Pending {
		// Reserve the whole sibling envelope with the largest fixed fallback.
		mandatory = append(mandatory, message{Role: "tool", ToolCallID: c.ID, Content: fallback})
	}
	raw, estimate, err := encodeContext(mandatory, []any(nil))
	bytes := len(raw) - len(`{"messages":}`)
	room := contextRoom{maxTurnContext - bytes, policy.Tokens - estimate}
	if err != nil || room.bytes < 0 || room.tokens < 0 {
		return l.refuseContext(ctx, t, "context_budget_exceeded", "mandatory", map[string]any{
			"bytes": bytes, "limit": maxTurnContext, "estimate": estimate, "tokens": policy.Tokens,
		})
	}
	replyLimit := func() int { return min(room.bytes, room.tokens) + minReply }
	addReply := func(content string) {
		st.Msgs = append(st.Msgs, message{Role: "tool", Content: content, ToolCallID: st.Pending[0].ID})
		st.Pending = st.Pending[1:]
		delta := minReply - replyBytes(content)
		room.bytes += delta
		room.tokens += delta
	}
	var wake compactWake
	if st.ContextChild != 0 {
		if st.ContextPhase != t.phase || t.waitResult == nil || *t.waitResult != "child" || len(st.Pending) != 0 ||
			json.Unmarshal(t.sigval, &wake) != nil || wake.Child != st.ContextChild {
			return l.refuseContext(ctx, t, "context_compaction_failed", "wake_mismatch", nil)
		}
		if wake.Failure == "context_budget_exceeded" {
			return l.refuseContext(ctx, t, "context_budget_exceeded", "summary_request", nil)
		}
		if wake.Failure != "" {
			return l.refuseContext(ctx, t, "context_compaction_failed", wake.Failure, nil)
		}
	}
	if st.ContextChild == 0 && t.waitResult != nil && *t.waitResult == "child" && len(st.Pending) > 0 {
		res := string(t.sigval)
		if limit := replyLimit(); len(res) > limit || replyBytes(res) > limit {
			omission := contextOmission{bytes: replyBytes(res), limit: limit, call: callDigest(st.Pending[0].ID)}
			event := omission.event()
			event.reason = "legacy_wake"
			if ok, err := l.recordContext(ctx, t, event); err != nil || !ok {
				return err
			}
			res = toolContextError // a pre-bound child may already have committed a large result
		}
		addReply(res)
	}
	for len(st.Pending) > 0 {
		c := st.Pending[0]
		name := c.Function.Name
		if redact.HasPlaceholder(c.Function.Arguments) {
			if name == editorToolName {
				l.editorPending = false
			}
			addReply(redact.PlaceholderReply)
			continue
		}
		if name == editorToolName {
			l.editorPending = false // from here, only an acknowledged child keeps custody
			// The reserved call uses live custody, not the ordinary offer snapshot.
			// Use a fixed input; finishAttempt checks the original arguments under the fence.
			child, _, err := l.finishAttempt(ctx, t, Spawn(st, "tool", toolInput{
				Tool: name, Call: callDigest(c.ID), Args: json.RawMessage(`{}`), ReplyBytes: replyLimit(),
			}), nil, &c)
			if err != errEditorSpawnDeclined {
				if err == nil && child > 0 {
					l.editorChild = child
				}
				return err // A stopped root is a no-op, not a refusal.
			}
		} else if name == memory.ToolName {
			authority := st.Offered[name]
			code := c.WriteRefusal
			if code == "" {
				code = l.e.memoryOffer(snapshot, authority)
			}
			if code == "" {
				_, code = memory.DecodeArgs(c.Function.Arguments)
			}
			if code != "" {
				addReply(string(writeError(code, false).result))
				continue
			}
			return l.finish(ctx, t, Spawn(st, "tool", toolInput{
				Tool: name, Call: callDigest(c.ID), Args: json.RawMessage(c.Function.Arguments), Authority: authority, ReplyBytes: replyLimit(),
			}), nil)
		} else {
			tool, _, mcp, _, closeRoot := l.e.sessionTool(ctx, l.e.Pool, l.Session, name)
			closeRoot()
			if authority := st.Offered[name]; matchesToolOffer(authority, l.e.toolAuthority(name, tool, mcp)) {
				// Validate the original argument string before Spawn stores it as JSONB.
				if tool.ValidateArgs != nil && !tool.ValidateArgs(json.RawMessage(c.Function.Arguments)) ||
					tool.ValidateFresh != nil && !tool.ValidateFresh(json.RawMessage(c.Function.Arguments)) {
					addReply(tool.invalidArgsReply(mcp, json.RawMessage(c.Function.Arguments)))
					continue
				}
				if !mcp && workspace.IsWrite(name) && c.WriteRefusal != "" {
					addReply(string(writeError(c.WriteRefusal, false).result))
					continue
				}
				return l.finish(ctx, t, Spawn(st, "tool", toolInput{
					Tool: name, Call: callDigest(c.ID), Args: json.RawMessage(c.Function.Arguments), Authority: authority, ReplyBytes: replyLimit(),
				}), nil)
			}
		}
		addReply(`{"error":"tool not offered"}`)
	}

	rev, err := l.currentContext(ctx, l.e.Pool)
	if err != nil {
		return err
	}
	if wake.Child != 0 && (wake.Revision <= 0 || wake.Revision != rev.id || wake.Child != rev.child) ||
		rev.id != 0 && !validSummary(rev.text) {
		return l.refuseContext(ctx, t, "context_compaction_failed", "wake_mismatch", nil)
	}
	st.ContextChild, st.ContextPhase = 0, 0
	pairs, err := historyPairs(ctx, l.e.Pool, l.Session, t.id, rev.archive, rev.native, maxContextPairs+1)
	if err != nil {
		var refusal *InputRefusal
		if errors.As(err, &refusal) {
			return l.finish(ctx, t, Done(map[string]string{"error": refusal.Reason}), nil)
		}
		return err
	}
	for _, pair := range pairs {
		if refusal := pair.checkRoute(profile); refusal != nil {
			return l.finish(ctx, t, Done(map[string]string{"error": refusal.Reason}), nil)
		}
	}
	orphans, err := l.archiveOrphans(ctx)
	if err != nil {
		return err
	}
	if orphans != nil {
		if ok, err := l.recordContext(ctx, t, *orphans); err != nil || !ok {
			return err
		}
	}
	var decls []any
	var offered map[string]string
	var declaredEditor bool
	if !target.TextOnly {
		rules, err := sessionToolRules(ctx, l.e.Pool, l.Session)
		if err != nil {
			return err
		}
		decls, offered = l.e.toolDecls(ctx, l.Session, snapshot.WriteAllowed, rules)
		declareEditor, err := l.checkEditorDeclaration(ctx, t)
		if err != nil {
			return err
		}
		// Live authority is rechecked before constructing the outbound request.
		declaredEditor = declareEditor && l.editorDeclarationCurrent(ctx, t.id)
	}
	ordinaryDecls := len(decls)
	if declaredEditor {
		decls = append(decls, toolDeclaration(editorToolName, "Read the editor's orchestration capabilities.",
			json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)))
	}
	_, base, err := encodeContext(append(messages, st.Msgs...), decls)
	if err != nil || base > policy.Tokens {
		return l.refuseContext(ctx, t, "context_budget_exceeded", "declarations", map[string]any{
			"estimate": base, "limit": policy.Tokens,
		})
	}
	room.tokens = policy.Tokens - base
	summary := summaryMessage(rev.text)
	summarySize := 0
	if rev.id != 0 {
		summarySize = summaryCharge(summary)
	}
	var historyBytes int
	for _, pair := range pairs {
		historyBytes += pair.size()
	}
	// The lookahead makes overflow trigger compaction, never dispatch a cropped list.
	if summarySize > policy.summaryLimit() || !policy.historyFits(room, len(pairs), historyBytes, summarySize) {
		return l.planCompaction(ctx, t, st, policy, rev, pairs, room, historyBytes, summarySize)
	}
	messages = messages[:firstUser]
	if rev.id != 0 {
		messages = append(messages, summary)
	}
	for i, pair := range pairs {
		m := pair.messages()
		if i == 0 && pair.Parts == nil {
			m[0].Content = note + m[0].Content
			note = ""
		}
		messages = append(messages, m[:]...)
	}
	messages = append(messages, user(note))
	messages = append(messages, st.Msgs...)
	if l.draining.Load() {
		return l.drainAttempt(ctx, t, nil)
	}
	if ctx.Err() != nil || l.ctx.Err() != nil {
		return errOr(ctx, ErrFenced)
	}
	if declaredEditor && !l.editorDeclarationCurrent(ctx, t.id) {
		declaredEditor = false
		decls = decls[:ordinaryDecls]
	}
	request, estimate, err := encodeContext(messages, decls)
	if err != nil || estimate > policy.Tokens {
		return l.refuseContext(ctx, t, "context_budget_exceeded", "projection", map[string]any{
			"estimate": estimate, "limit": policy.Tokens,
		})
	}
	request, err = l.e.projectModelRequest(ctx, request)
	if err != nil {
		return l.refuseRedaction(ctx, t)
	}
	if rev.id != 0 {
		ok, err := l.recordContext(ctx, t, contextEvent{disposition: "context_used", reason: "dispatch", revision: &rev.id})
		if err != nil || !ok {
			return err
		}
	}
	estimate = contextEstimate(len(request), len(messages), len(decls))
	if t.kind == TurnKind && t.parent == nil {
		ok, err := l.recordContext(ctx, t, contextEvent{disposition: "context_estimated", reason: "dispatch", after: &estimate})
		if err != nil || !ok {
			return err
		}
		// The receipt is not permission to send: custody and cancellation are
		// rechecked after its commit, before the provider request.
		if ctx.Err() != nil || l.ctx.Err() != nil {
			return errOr(ctx, ErrFenced)
		}
		if declaredEditor && !l.editorDeclarationCurrent(ctx, t.id) {
			return ErrFenced // TEMPORARY BREAK: interrupt post-receipt custody loss
			// The committed estimate may still include the declaration. Losing
			// custody after that receipt must not interrupt the committed dispatch.
			declaredEditor = false
			decls = decls[:ordinaryDecls]
			var withoutEditor int
			request, withoutEditor, err = encodeContext(messages, decls)
			if err != nil || withoutEditor > policy.Tokens {
				return l.refuseContext(ctx, t, "context_budget_exceeded", "projection", map[string]any{
					"estimate": withoutEditor, "limit": policy.Tokens,
				})
			}
			request, err = l.e.projectModelRequest(ctx, request)
			if err != nil {
				return l.refuseRedaction(ctx, t)
			}
		}
		// /status keeps the same dispatched projection in-process; the durable
		// receipt above is the ACP meter across restarts and compactions.
		l.e.recordUsage(l.Session, estimate, policy.Tokens)
	}
	return l.streamModel(modelContext(ctx, policy, profile, request, messages), opener, t, request, func(text string, raw json.RawMessage) error {
		var calls []toolCall
		invalid := func() error {
			return l.finish(ctx, t, Done(map[string]string{"error": "invalid tool calls from model"}), nil)
		}
		if json.Unmarshal(raw, &calls) != nil || len(calls) == 0 || len(calls) > maxStepCalls {
			return invalid()
		}
		var projected []json.RawMessage
		for i := range calls {
			c := &calls[i]
			c.WriteRefusal = "" // Engine-owned, never accepted from the model.
			name, args := c.Function.Name, c.Function.Arguments
			if c.ID == "" || name == "" {
				return invalid()
			}
			var sanitize bool
			if name == memory.ToolName || (workspace.IsWrite(name) && offered[name] != "") {
				// The outer tool-call envelope must not have lost UTF-8 or UTF-16 data
				// before validation of the argument string itself.
				if !utf8.Valid(raw) || !strictjson.ValidSurrogates(raw) {
					return invalid()
				}
				if name == memory.ToolName {
					_, c.WriteRefusal = memory.DecodeArgs(args)
					if c.WriteRefusal == "" {
						c.WriteRefusal = l.e.memoryOffer(snapshot, offered[name])
					}
					sanitize = c.WriteRefusal != ""
				} else {
					_, c.WriteRefusal = workspace.DecodeWriteArgs(name, args)
					sanitize = len(args) > workspace.WriteLimit || !json.Valid([]byte(args)) || strings.ContainsRune(args, 0)
				}
			} else if !json.Valid([]byte(args)) || (name == editorToolName && args != "{}" && !redact.HasPlaceholder(args)) {
				return invalid()
			}
			if sanitize {
				if projected == nil {
					if json.Unmarshal(raw, &projected) != nil {
						return invalid()
					}
				}
				// Keep the pending call available to the marker guard, without
				// replaying otherwise unusable arguments to the model.
				fn := c.Function
				fn.Arguments = "{}"
				projected[i] = mustJSON(map[string]any{"id": c.ID, "type": "function", "function": fn})
				if !redact.HasPlaceholder(args) {
					c.Function.Arguments = "{}"
				}
			}
		}
		if projected != nil {
			raw = mustJSON(projected)
		}
		if st.Steps >= MaxToolSteps {
			return l.finish(ctx, t, Done(map[string]string{"error": "tool step limit reached (8)"}), nil)
		}
		st.Steps++
		st.Msgs = append(st.Msgs, message{Role: "assistant", Content: text, ToolCalls: raw})
		st.Pending = calls
		st.Offered = offered
		_, advanced, err := l.finishAttempt(ctx, t, Next(st), nil, nil)
		if t.id == l.editorRoot && (advanced || err != nil) {
			l.editorBatch, l.editorPending = nil, false // No inheritance across a later or uncertain batch.
			if advanced && declaredEditor {
				l.editorBatch = make(map[string]struct{}, len(calls))
				for _, c := range calls {
					l.editorBatch[c.ID] = struct{}{}
					l.editorPending = l.editorPending || c.Function.Name == editorToolName
				}
			}
		}
		return err
	})
}

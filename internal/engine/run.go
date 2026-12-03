package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ---- approval waits ---------------------------------------------------------

const approvalSignal = "approval/v1"

// The inert A3 variant keeps its original encoding and hash.
type approvalOperation struct {
	Tool    string `json:"tool"`
	Version int    `json:"version"`
	Scope   string `json:"scope"`
	Target  string `json:"target"`
	Args    struct {
		Marker string `json:"marker"`
	} `json:"args"`
}

func approvalBind(raw json.RawMessage) (approvalOperation, string) {
	var op approvalOperation
	if len(raw) > 4096 {
		return op, ""
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if dec.Decode(&op) != nil || op.Version != 1 || op.Scope == "" || op.Args.Marker == "" ||
		!approvalDisplayText(op.Tool) || !approvalDisplayText(op.Target) {
		return op, ""
	}
	return op, fmt.Sprintf("%x", sha256.Sum256(append([]byte("arclet:approval/v1\x00"), mustJSON(op)...)))
}

func approvalDisplayText(s string) bool {
	return s != "" && len(s) <= 256 && strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}

type approvalDescriptor struct {
	Version  int             `json:"version"`
	Session  string          `json:"session_id"`
	Root     int64           `json:"root_id"`
	Task     int64           `json:"task_id"`
	Wait     int             `json:"wait_id"`
	Name     string          `json:"name"`
	Bind     string          `json:"bind"`
	Deadline time.Time       `json:"deadline"`
	Review   json.RawMessage `json:"review"`
}

type approvalCheckpoint struct {
	Descriptor json.RawMessage `json:"approval"`
	Operation  json.RawMessage `json:"approval_operation"`
}

// Use only the committed descriptor, never a draft or a matching early row.
func committedApproval(cp []byte, session string, root, task int64, phase int, bind *string, deadline *time.Time) json.RawMessage {
	var c approvalCheckpoint
	var d approvalDescriptor
	if bind == nil || deadline == nil || json.Unmarshal(cp, &c) != nil || json.Unmarshal(c.Descriptor, &d) != nil ||
		d.Version != 1 || d.Session != session || d.Root != root || d.Task != task || d.Wait != phase ||
		d.Name != approvalSignal || d.Bind != *bind || !d.Deadline.Equal(*deadline) {
		return nil
	}
	if memoryVariant(c.Operation) {
		p, _, ok := checkedMemoryReview(c.Operation, d.Review)
		if !ok || p.bind() != d.Bind || root == task {
			return nil
		}
		return c.Descriptor
	}
	if workspaceVariant(c.Operation) {
		p, _, ok := checkedWriteReview(c.Operation, d.Review)
		if !ok || p.bind() != d.Bind || root == task {
			return nil
		}
		return c.Descriptor
	}
	if toolCallVariant(c.Operation) {
		p, _, ok := checkedToolCallReview(c.Operation, d.Review)
		if !ok || p.bind() != d.Bind || root == task {
			return nil
		}
		return c.Descriptor
	}
	op, hash := approvalBind(c.Operation)
	var review map[string]string
	if hash == "" || hash != d.Bind || json.Unmarshal(d.Review, &review) != nil || len(review) != 2 || review["tool"] != op.Tool || review["target"] != op.Target {
		return nil
	}
	return c.Descriptor
}

func (l *Lease) publishApproval(ctx context.Context, tx pgx.Tx, t *task, out *Outcome) error {
	var cp map[string]json.RawMessage
	if json.Unmarshal(out.checkpoint, &cp) != nil || cp == nil {
		return nil // An ordinary sleeper may use any checkpoint, but cannot be approved.
	}
	// Only this transaction may materialize a descriptor and private operation.
	delete(cp, "approval")
	delete(cp, "approval_operation")
	raw, draft := cp["approval_draft"]
	if !draft {
		out.checkpoint = mustJSON(cp)
		return nil
	}
	var d struct {
		Operation json.RawMessage `json:"operation"`
		Review    json.RawMessage `json:"review"`
		TTL       int64           `json:"ttl_ms"`
	}
	if json.Unmarshal(raw, &d) != nil || d.TTL < 0 || d.TTL > ms(5*time.Minute) {
		return errors.New("invalid approval draft")
	}
	if d.TTL == 0 {
		d.TTL = ms(5 * time.Minute)
	}
	var hash string
	if memoryVariant(d.Operation) {
		p, r, ok := checkedMemoryReview(d.Operation, d.Review)
		var in toolInput
		if !ok || t.kind != "tool" || t.parent == nil || json.Unmarshal(t.input, &in) != nil ||
			in.Tool != memoryToolName || in.Authority != p.Authority || l.e.memoryTool().authority() != p.Authority {
			return ErrFenced
		}
		hash, d.Operation, d.Review = p.bind(), mustJSON(p), mustJSON(r)
	} else if workspaceVariant(d.Operation) {
		p, r, ok := checkedWriteReview(d.Operation, d.Review)
		var in toolInput
		if !ok || t.kind != "tool" || t.parent == nil || json.Unmarshal(t.input, &in) != nil || in.Tool != p.Tool || in.Authority != p.Authority {
			return ErrFenced
		}
		hash, d.Operation, d.Review = p.bind(), mustJSON(p), mustJSON(r)
	} else if toolCallVariant(d.Operation) {
		p, r, ok := checkedToolCallReview(d.Operation, d.Review)
		var in toolInput
		if !ok || t.kind != "tool" || t.parent == nil || t.phase != 0 || json.Unmarshal(t.input, &in) != nil {
			return ErrFenced
		}
		if expected, _, ok := planToolCall(in); !ok || expected != p {
			return ErrFenced
		}
		hash, d.Operation, d.Review = p.bind(), mustJSON(p), mustJSON(r)
	} else {
		op, inertHash := approvalBind(d.Operation)
		hash, d.Operation, d.Review = inertHash, mustJSON(op), mustJSON(map[string]string{"tool": op.Tool, "target": op.Target})
	}
	if hash == "" || out.bind == nil || *out.bind != hash {
		return errors.New("invalid approval bind")
	}
	var root int64
	var deadline time.Time
	err := tx.QueryRow(ctx, `SELECT r.id, clock_timestamp() + $4::bigint * interval '1 millisecond'
		FROM arclet_core.task t JOIN arclet_core.task r ON r.id=coalesce(t.parent_id,t.id)
		WHERE t.id=$1 AND t.session_id=$2 AND t.phase=$3 AND r.session_id=$2 AND r.parent_id IS NULL
		AND r.kind IN ($5,$6) AND (t.id=r.id OR (t.kind='tool' AND r.state='waiting'))
		AND EXISTS (SELECT 1 FROM arclet_core.submission s WHERE s.session_id=$2 AND s.task_id=r.id)`,
		t.id, l.Session, t.phase, d.TTL, TurnKind, MemoryKind).Scan(&root, &deadline)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrFenced
	}
	if err != nil {
		return err
	}
	out.until = &deadline
	delete(cp, "approval_draft")
	cp["approval_operation"] = d.Operation
	cp["approval"] = mustJSON(approvalDescriptor{
		Version: 1, Session: l.Session, Root: root, Task: t.id, Wait: t.phase + 1,
		Name: approvalSignal, Bind: hash, Deadline: deadline, Review: d.Review,
	})
	out.checkpoint = mustJSON(cp)
	return nil
}

func (t *task) approvalWake() bool {
	return t.waitSignal != nil && *t.waitSignal == approvalSignal && t.waitResult != nil &&
		(*t.waitResult == "timeout" || *t.waitResult == "signal")
}

// Inert waits record the decision without creating an intent or invoking a tool.
// Workspace writes resume only through their version-specific intent path.
func (l *Lease) resumeApproval(ctx context.Context, t *task) error {
	if !t.approvalWake() {
		return ErrFenced
	}
	reason := "approval_operation_changed"
	var cp approvalCheckpoint
	if json.Unmarshal(t.cp, &cp) == nil {
		if _, hash := approvalBind(cp.Operation); hash != "" && t.waitBind != nil && hash == *t.waitBind {
			switch {
			case *t.waitResult == "timeout":
				reason = "approval_expired"
			case string(t.sigval) == `"reject_once"`:
				reason = "approval_denied"
			case string(t.sigval) == `"allow_once"`:
				return l.finish(ctx, t, Done(json.RawMessage(t.sigval)), nil)
			}
		}
	}
	return l.finish(ctx, t, Done(map[string]string{"error": reason}), nil)
}

// ---- messaging dispatch -----------------------------------------------------

const messageAttempts = 3

type messageTarget struct {
	root                  int64
	session, bot, channel string
}

type messageDelivery struct {
	reply                 MessageReply
	state, peer, id       string
	generation            int64
	attempt, sends, reads int
	enabled               bool
	due, deadline, now    time.Time
}

// Lock in lease -> route -> exact root -> receipt order. The immutable entry
// and submission links, not an outbox cursor, supply the committed reply.
// A nil delivery means there is nothing we can claim at this boundary.
func (l *Lease) lockMessage(ctx context.Context, tx pgx.Tx, target messageTarget) (*messageDelivery, error) {
	d := new(messageDelivery)
	d.reply.Bot, d.reply.Channel = target.bot, target.channel
	err := tx.QueryRow(ctx, `SELECT enabled, human_id FROM arclet_core.messaging_route
		WHERE session_id=$1 AND bot_id=$2 AND channel_id=$3 FOR SHARE`, l.Session, target.bot, target.channel).
		Scan(&d.enabled, &d.peer)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var root int64
	err = tx.QueryRow(ctx, `SELECT id FROM arclet_core.task WHERE id=$1 AND session_id=$2
		AND parent_id IS NULL AND kind=$3 AND state='done' FOR SHARE`, target.root, l.Session, TurnKind).Scan(&root)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	err = tx.QueryRow(ctx, `SELECT d.state, d.message_id, d.op_key, coalesce(en.body->>'text',''),
		coalesce(d.platform_message_id,''), d.send_attempts, d.readback_attempts, d.next_due_at, d.deadline,
		coalesce(d.claim_generation,0), coalesce(d.claim_attempt,0)
		FROM arclet_core.delivery_receipt d
		JOIN arclet_core.entry en ON en.id=d.answer_entry_id AND en.task_id=d.root_task_id
		JOIN arclet_core.submission s ON s.session_id=en.session_id AND s.task_id=d.root_task_id AND s.request_id='msg-' || d.message_id
		WHERE d.root_task_id=$1 AND en.session_id=$2 AND en.kind='answer'
		AND d.bot_id=$3 AND d.channel_id=$4 AND d.state IN ('queued','sent')
		AND EXISTS (SELECT 1 FROM arclet_core.outbox o WHERE o.entry_id=en.id)
		FOR UPDATE OF d SKIP LOCKED`, root, l.Session, target.bot, target.channel).Scan(
		&d.state, &d.reply.ReplyTo, &d.reply.OpKey, &d.reply.Body, &d.id, &d.sends, &d.reads,
		&d.due, &d.deadline, &d.generation, &d.attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Sample time after all locks, not as part of a locking SELECT.
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&d.now); err != nil {
		return nil, err
	}
	ok, err := leaseCurrent(ctx, tx, l.Session, l.e.Runtime, l.Gen)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrFenced
	}
	return d, nil
}

func (l *Lease) dispatchMessage(ctx context.Context, transport MessagingTransport, target messageTarget) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopLease := context.AfterFunc(l.Ctx(), cancel)
	defer stopLease()
	stopDrain := context.AfterFunc(l.drainCtx, cancel)
	defer stopDrain()
	var claim *messageDelivery
	worked, locked := false, false
	err := l.Commit(ctx, func(tx pgx.Tx) error {
		d, err := l.lockMessage(ctx, tx, target)
		if err != nil || d == nil {
			return err
		}
		l.pickMu.Lock()
		locked = true
		if l.draining.Load() || ctx.Err() != nil || l.Ctx().Err() != nil {
			return nil
		}
		send := d.state == "queued"
		reason := d.unconfirmed()
		switch {
		case send && (d.generation != 0 || d.attempt != 0):
			// A previous claim might have created a message. Never resend it.
		case !d.enabled:
			if send {
				reason = "route_disabled"
			}
		case !d.now.Before(d.deadline):
			if send {
				reason = "expired_unsent"
			}
		case send && !d.validReply(target):
			reason = "payload_invalid"
		case send && d.sends >= messageAttempts:
			reason = "retry_exhausted"
		case !send && (!validMessageID(d.id) || d.reads >= messageAttempts):
		case d.now.Before(d.due):
			return nil
		default:
			if send {
				d.sends++
				d.attempt = d.sends
			} else {
				d.reads++
				d.attempt = d.reads
			}
			d.generation = l.Gen
			// A restarted reader still honors the backoff of a spent read.
			d.due = d.now.Add(messageBackoff(d.attempt))
			_, err := tx.Exec(ctx, `UPDATE arclet_core.delivery_receipt SET send_attempts=$2, readback_attempts=$3,
				claim_generation=$4, claim_attempt=$5, next_due_at=$6 WHERE root_task_id=$1`,
				target.root, d.sends, d.reads, d.generation, d.attempt, d.due)
			claim, worked = d, true
			return err
		}
		worked = true
		return writeMessageResult(ctx, tx, target.root, "failed", reason, d.id, d.due)
	})
	if locked {
		l.pickMu.Unlock()
	}
	if err != nil || claim == nil {
		return worked, err
	}

	// An acknowledged intent is necessary but not sufficient. Recheck the
	// exact fence and route in a separate transaction, then release all locks.
	var ioDeadline time.Time
	err = l.Commit(ctx, func(tx pgx.Tx) error {
		start := time.Now()
		d, err := l.lockMessage(ctx, tx, target)
		if err != nil || !claim.sameClaim(d) || !d.enabled || !d.now.Before(d.deadline) {
			return err
		}
		ioDeadline = d.deadline
		if byDB := start.Add(d.deadline.Sub(d.now)); byDB.Before(ioDeadline) {
			ioDeadline = byDB
		}
		return nil
	})
	if err != nil || ioDeadline.IsZero() {
		return true, err
	}
	if capped := time.Now().Add(5 * time.Second); capped.Before(ioDeadline) {
		ioDeadline = capped
	}
	call, stopCall := context.WithDeadline(ctx, ioDeadline)
	defer stopCall()
	if call.Err() != nil || l.Ctx().Err() != nil || l.draining.Load() || !time.Now().Before(ioDeadline) {
		return true, nil
	}
	state, reason, id := "failed", claim.unconfirmed(), claim.id
	var retry time.Duration
	if claim.state == "queued" {
		res, err := transport.CreateReply(call, claim.reply)
		if err == nil && call.Err() == nil && time.Now().Before(ioDeadline) {
			switch {
			case !res.NoCreate && res.RetryAfter == 0 && claim.matches(res.Message):
				state, reason, id = "sent", "", res.Message.ID
			case res.NoCreate && res.Message == (MessageObservation{}) && res.RetryAfter >= 0:
				switch {
				case res.RetryAfter == 0:
					reason = "refused"
				case claim.sends >= messageAttempts:
					reason = "retry_exhausted"
				default:
					reason = "expired_unsent"
					retry = max(res.RetryAfter, messageBackoff(claim.sends))
				}
			}
		}
	} else {
		msg, err := transport.ReadMessage(call, target.bot, target.channel, id)
		if err == nil && call.Err() == nil && time.Now().Before(ioDeadline) && msg.ID == id && claim.matches(msg) {
			state, reason = "delivered", ""
		} else if claim.reads < messageAttempts {
			retry = messageBackoff(claim.reads)
		}
	}
	stopCall()

	return true, l.Commit(ctx, func(tx pgx.Tx) error {
		d, err := l.lockMessage(ctx, tx, target)
		if err != nil || !claim.sameClaim(d) {
			return err
		}
		due := d.now
		if retry > 0 && d.enabled && d.now.Add(retry).Before(d.deadline) {
			state, reason, due = d.state, "", d.now.Add(retry)
		} else if retry > 0 && d.state == "queued" && !d.enabled {
			reason = "route_disabled"
		}
		return writeMessageResult(ctx, tx, target.root, state, reason, id, due)
	})
}

func writeMessageResult(ctx context.Context, tx pgx.Tx, root int64, state, reason, id string, due time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE arclet_core.delivery_receipt SET state=$2, reason=nullif($3,''),
		platform_message_id=nullif($4,''), next_due_at=$5, claim_generation=NULL, claim_attempt=NULL WHERE root_task_id=$1`,
		root, state, reason, id, due)
	return err
}

func messageBackoff(attempt int) time.Duration {
	if attempt == 1 {
		return time.Second
	}
	return 4 * time.Second
}

func (d *messageDelivery) unconfirmed() string {
	if d.state == "queued" {
		return "send_unconfirmed"
	}
	return "delivery_unconfirmed"
}

func (d *messageDelivery) sameClaim(other *messageDelivery) bool {
	return other != nil && d.state == other.state && d.generation == other.generation && d.attempt == other.attempt &&
		d.reply == other.reply && d.peer == other.peer && d.id == other.id && d.deadline.Equal(other.deadline)
}

func (d *messageDelivery) matches(msg MessageObservation) bool {
	return msg.Bot == d.reply.Bot && msg.Channel == d.reply.Channel && msg.ChannelType == "dm" &&
		msg.Peer == d.peer && msg.Author == d.reply.Bot && validMessageID(msg.ID) && msg.ID != d.reply.ReplyTo &&
		msg.ReplyTo == d.reply.ReplyTo && msg.Body == d.reply.Body
}

func validMessageID(id string) bool {
	if len(id) == 0 || len(id) > 20 || id[0] == '0' {
		return false
	}
	for i := range len(id) {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

func (d *messageDelivery) validReply(target messageTarget) bool {
	body := d.reply.Body
	if !validMessageID(target.bot) || !validMessageID(target.channel) || !validMessageID(d.peer) || !validMessageID(d.reply.ReplyTo) ||
		d.reply.OpKey == "" || !utf8.ValidString(body) || strings.ContainsRune(body, 0) || strings.TrimSpace(body) == "" {
		return false
	}
	// Conservative fixture envelope; real-client limits are a separate gate.
	units := 0
	for _, r := range body {
		units++
		if r > 0xffff {
			units++
		}
		if units > 2000 {
			return false
		}
	}
	return true
}

// ---- tools: calls and replay ---------------------------------------------

// Tool is a registered tool. Replay defaults to unsafe. A tool with a
// Schema (JSON Schema of its arguments) is offered to the model in turns.
type Tool struct {
	Version        int
	Replay         string // "safe" or anything else = unsafe
	CompatibleWith func(stored int) bool
	Run            func(ctx context.Context, args json.RawMessage, opKey string) (any, error)
	Description    string
	Schema         json.RawMessage
	MCPValidate    func(json.RawMessage) bool // D4 only: requires a durable turn offer
	MCPNoReplay    bool                       // HTTP has no durable operation key at the peer
	Scope          string                     // stable identity of the authority behind this registration
	WorkspaceKey   os.FileInfo                // protected identity from the read-only workspace registration
	memory         bool                       // dedicated standing-memory child; no generic Run
	write          *workspaceWrites
	runTests       *runTestsRegistration
}

func (t Tool) replay() string {
	if t.Replay == "safe" {
		return "safe"
	}
	return "unsafe"
}

// authority binds the registration to the declaration sent with the request.
func (t Tool) authority() string {
	if t.runTests != nil {
		if t.Scope == "" || !t.runTests.qualified() {
			return ""
		}
		return callDigest(string(mustJSON([]any{t.Version, t.replay(), t.Description, t.Schema, t.Scope, runTestsProfile})))
	}
	if t.write != nil {
		if t.Schema == nil || !t.write.enabled() {
			return ""
		}
		return callDigest(string(mustJSON([]any{t.Version, t.replay(), t.Description, t.Schema, t.Scope, writeFormat})))
	}
	if t.Schema == nil || (t.Run == nil && !t.memory) {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(mustJSON([]any{t.Version, t.replay(), t.Description, t.Schema, t.Scope})))
}

func reservedToolName(name string) bool {
	return name == editorToolName || name == compactKind || name == subagentKind || name == memoryToolName
}

// CheckMCPTools lets reconciliation reject an entire source without publishing a partial set.
func (e *Engine) CheckMCPTools(next map[string]Tool) error {
	decls := make([]any, 0, len(next))
	for name, tool := range next {
		if _, exists := e.Tools[name]; exists || reservedToolName(name) || isWorkspaceWrite(name) {
			return errors.New("mcp tool alias collision")
		}
		decls = append(decls, toolDeclaration(name, tool.Description, tool.Schema))
	}
	// Count built-ins that can be offered, even if temporarily disabled.
	ordinary := 1 // reserve the live editor slot
	if e.memoryWriteEnabled() {
		ordinary++
	}
	for name, t := range e.Tools {
		if !reservedToolName(name) && (!isWorkspaceWrite(name) || t.write != nil) && t.Schema != nil &&
			(t.Run != nil || t.write != nil || t.runTests != nil && t.Scope != "") {
			ordinary++
		}
	}
	// ponytail: unmeasured ceilings of 32 tools total and 32 KiB of MCP declarations.
	if ordinary+len(decls) > 32 || len(mustJSON(decls)) > 32<<10 {
		return errors.New("mcp declaration limit exceeded")
	}
	return nil
}

// SetMCPTools publishes one immutable snapshot. The caller transfers ownership
// of the map (including schemas) on success.
func (e *Engine) SetMCPTools(next map[string]Tool) error {
	if err := e.CheckMCPTools(next); err != nil {
		return err
	}
	e.mcpTools.Store(&next)
	return nil
}

func (e *Engine) mcpSnapshot() map[string]Tool {
	if p := e.mcpTools.Load(); p != nil {
		return *p
	}
	return nil
}

// registeredTool is ordinary registry authority, never live editor authority.
func (e *Engine) registeredTool(name string) (Tool, bool) {
	if t, ok := e.mcpSnapshot()[name]; ok {
		return t, true
	}
	return e.builtinTool(name)
}

func (e *Engine) builtinTool(name string) (Tool, bool) {
	if reservedToolName(name) {
		return Tool{}, false
	}
	t, ok := e.Tools[name]
	if isWorkspaceWrite(name) && t.write == nil {
		return Tool{}, false
	}
	return t, ok
}

type toolInput struct {
	Tool       string          `json:"tool"`
	Call       string          `json:"call_digest,omitempty"`
	Args       json.RawMessage `json:"args"`
	Authority  string          `json:"authority,omitempty"`
	ReplyBytes int             `json:"reply_bytes,omitempty"` // encoded message content; zero for legacy children
}

const interruptedResult = `{"note": "may have partially run", "interrupted": true}` // jsonb output
const mcpInvalidArguments = `{"error":"mcp_invalid_arguments"}`

var (
	ErrMCPDrain           = errors.New("mcp draining")
	ErrMCPWithdrawn       = errors.New("mcp source withdrawn")
	ErrMCPPeerLost        = errors.New("mcp peer lost after send")
	ErrMCPCatalogMismatch = errors.New("mcp catalog mismatch")
	ErrMCPUnavailable     = errors.New("mcp_unavailable")
)

type mcpDrainKey struct{}

// MCPDrainContext wakes an unsent MCP call without cancelling sent work.
func MCPDrainContext(ctx context.Context) context.Context {
	if drain, ok := ctx.Value(mcpDrainKey{}).(context.Context); ok {
		return drain
	}
	return context.Background()
}

// runTool commits the intent before running. After an interrupted attempt it
// reruns only if the stored and current declarations are safe and the version
// is the same or declared compatible; otherwise — including when the tool no
// longer exists — it returns "interrupted". The returned error is
// infrastructure only (fence, storage).
func (l *Lease) runTool(ctx context.Context, t *task) (Outcome, error) {
	var in toolInput
	if err := json.Unmarshal(t.input, &in); err != nil {
		return Done(map[string]string{"error": "bad tool input"}), nil
	}
	if t.parent != nil && in.Tool == editorToolName {
		return l.runEditorTool(ctx, t)
	}
	tool, known := l.e.registeredTool(in.Tool)
	if tool.runTests != nil {
		return l.runTestsChild(ctx, t, in, tool)
	}
	mcp := tool.MCPValidate != nil
	turnChild := t.parent != nil
	managed := turnChild && managedToolPolicy(in.Tool)
	allowed := known && (!turnChild && !mcp && in.Tool != sessionRecallName || turnChild && matchesToolOffer(in.Authority, tool.authority()))
	drain := func() (Outcome, error) { return Outcome{kind: outNoop}, l.drainAttempt(ctx, t, nil) }
	if mcp && l.draining.Load() {
		return drain()
	}
	opKey := fmt.Sprintf("%s:%d", l.Session, t.id)
	validArgs := !mcp || !allowed || tool.MCPValidate(in.Args)
	var storedVer int
	var storedReplay string
	var running, replay, sameIntent, ask bool
	var refusal string
	// Authorize and commit the intent at the same fence as Stop and rule edits.
	err := l.Commit(ctx, func(tx pgx.Tx) error {
		if managed && allowed {
			// Bind the child to the admitted root's offer, not just today's registry.
			var cp []byte
			err := tx.QueryRow(ctx, `SELECT checkpoint FROM arclet_core.task
				WHERE id=$1 AND session_id=$2 AND kind=$3 AND parent_id IS NULL AND state='waiting'
				FOR NO KEY UPDATE`, *t.parent, l.Session, TurnKind).Scan(&cp)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			var root turnState
			allowed = err == nil && json.Unmarshal(cp, &root) == nil && root.Offered[in.Tool] == in.Authority && len(root.Pending) > 0 &&
				root.Pending[0].Function.Name == in.Tool && callDigest(root.Pending[0].ID) == in.Call
		}
		var err error
		running, err = taskRunning(ctx, tx, t.id)
		if err != nil || !running {
			return err
		}
		if managed && allowed {
			rules, err := sessionToolRules(ctx, tx, l.Session)
			if err != nil {
				return err
			}
			decision := toolDecision(rules, in.Tool, tool)
			allowed = decision == ToolApproved || decision == ToolAsk
			// A later grant never removes a review required by the model's offer.
			ask = decision == ToolAsk || strings.HasPrefix(in.Authority, askOffer)
		}
		if mcp && allowed && validArgs {
			err = tx.QueryRow(ctx, `SELECT tool_version, replay, tool=$2 AND args=$3::jsonb AND op_key=$4
				FROM arclet_core.intent WHERE task_id=$1`, t.id, in.Tool, in.Args, opKey).Scan(&storedVer, &storedReplay, &sameIntent)
		} else {
			err = tx.QueryRow(ctx, `SELECT tool_version, replay FROM arclet_core.intent WHERE task_id=$1`, t.id).Scan(&storedVer, &storedReplay)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			replay = err == nil
			return err
		}
		if !allowed || !validArgs {
			return nil
		}
		if managed && t.phase != 0 {
			refusal, err = l.toolCallApproval(ctx, tx, t, in)
			if err != nil || refusal != "" {
				return err
			}
		} else if ask {
			return nil // Publish the approval instead of committing an intent.
		}
		intentReplay := tool.replay()
		if tool.MCPNoReplay {
			intentReplay = "unsafe" // keep the approval policy, but never retry an HTTP intent
		}
		_, err = tx.Exec(ctx, `INSERT INTO arclet_core.intent(task_id, tool, tool_version, replay, args, op_key)
			VALUES ($1,$2,$3,$4,$5,$6)`, t.id, in.Tool, tool.Version, intentReplay, nullJSON(in.Args), opKey)
		return err
	})
	if err != nil {
		return Outcome{}, err
	}
	if !running {
		return Done(map[string]bool{"cancelled": true}), nil // finish leaves the terminal row untouched
	}
	if mcp && l.draining.Load() {
		return drain()
	}
	if replay {
		compatible := tool.Version == storedVer || (!mcp && tool.CompatibleWith != nil && tool.CompatibleWith(storedVer))
		if !allowed || ask || managed && t.phase != 0 || storedReplay != "safe" || tool.replay() != "safe" || !compatible || mcp && !sameIntent {
			return Done(json.RawMessage(interruptedResult)), nil
		}
	} else if !allowed {
		if turnChild {
			return Done(map[string]string{"error": "tool not offered"}), nil
		}
		return Done(map[string]string{"error": "unknown tool " + in.Tool}), nil
	} else if !validArgs {
		return Done(json.RawMessage(mcpInvalidArguments)), nil
	} else if refusal != "" {
		return Done(map[string]string{"error": refusal}), nil
	} else if ask && t.phase == 0 {
		return toolCallWait(in), nil
	}
	if ctx.Err() != nil {
		return Outcome{}, context.Cause(ctx)
	}
	callCtx := ctx
	if mcp {
		if l.ctx.Err() != nil {
			return Outcome{}, context.Cause(l.ctx)
		}
		callCtx = context.WithValue(ctx, mcpDrainKey{}, l.drainCtx)
	}
	res, err := tool.Run(callCtx, in.Args, opKey)
	if ctx.Err() != nil {
		return Outcome{}, context.Cause(ctx)
	}
	if mcp {
		if l.ctx.Err() != nil {
			return Outcome{}, context.Cause(l.ctx)
		}
		switch err {
		case ErrMCPDrain:
			return drain()
		case ErrMCPPeerLost:
			return Outcome{kind: outNoop}, l.interruptSelf(ctx, t)
		case ErrMCPWithdrawn:
			// An intent can race withdrawal before the new snapshot is published.
			return Done(json.RawMessage(interruptedResult)), nil
		case ErrMCPCatalogMismatch, ErrMCPUnavailable:
			if replay {
				return Done(json.RawMessage(interruptedResult)), nil
			}
			err = ErrMCPUnavailable
		}
	}
	if err != nil {
		res = map[string]string{"error": err.Error()}
	} else if l.e.afterTool != nil {
		l.e.afterTool()
	}
	if t.parent == nil {
		return Done(res), nil // trusted direct tools keep their existing result semantics
	}
	limit := in.ReplyBytes
	if limit == 0 {
		limit = maxTurnContext // pre-T5 child; the parent still checks the remaining space
	}
	recall := in.Tool == sessionRecallName
	if recall {
		limit = min(limit, sessionRecallResultLimit)
	}
	out, err := l.boundToolResultMeasured(ctx, l.e.Pool, res, limit, 0, recall)
	if out.omission != nil {
		out.omission.call = in.Call
	}
	return out, err
}

// Only an acknowledged fresh intent can proceed to the separate start fence.
func (l *Lease) runEditorTool(ctx context.Context, t *task) (Outcome, error) {
	refusal := Done(map[string]string{"error": "tool not offered"})
	out := Outcome{kind: outNoop}
	var drain, inserted bool
	err := l.Commit(ctx, func(tx pgx.Tx) error {
		root := *t.parent
		var rootState, childState string
		var fixedInput bool
		var phase int
		if err := tx.QueryRow(ctx, `SELECT state FROM arclet_core.task
			WHERE id=$1 AND session_id=$2 AND parent_id IS NULL AND kind=$3
			FOR NO KEY UPDATE`, root, l.Session, TurnKind).Scan(&rootState); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT state, phase, coalesce(input->'args'='{}'::jsonb, false)
			AND coalesce(input->>'authority','')='' FROM arclet_core.task
			WHERE id=$1 AND session_id=$2 AND parent_id=$3 AND kind='tool' AND input->>'tool'=$4
			FOR NO KEY UPDATE`, t.id, l.Session, root, editorToolName).Scan(&childState, &phase, &fixedInput); err != nil {
			return err
		}
		current, err := leaseCurrent(ctx, tx, l.Session, l.e.Runtime, l.Gen)
		if err != nil {
			return err
		}
		if !current {
			return ErrFenced
		}
		if rootState == "done" || rootState == "faulted" || childState == "done" || childState == "faulted" {
			return nil // Cancel (or an earlier settlement) won; never wake the root.
		}
		if childState != "running" || phase != 0 || t.phase != phase {
			return ErrFenced
		}
		if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT attempt_no=$2 AND state='running'
			AND runtime_id=$3 AND lease_generation=$4 FROM arclet_core.attempt
			WHERE task_id=$1 ORDER BY attempt_no DESC LIMIT 1), false)`,
			t.id, t.attempt, l.e.Runtime, l.Gen).Scan(&current); err != nil {
			return err
		}
		if !current || ctx.Err() != nil || l.ctx.Err() != nil {
			return errOr(ctx, ErrFenced)
		}
		if drain = l.draining.Load(); drain {
			return nil
		}
		if rootState != "waiting" {
			// A confirmed negative can close only the child, under both locks.
			if err := l.finishEditorAttempt(ctx, tx, t); err != nil {
				return err
			}
			return finishDone(ctx, tx, t.id, nil, refusal.result)
		}

		// A takeover preserves the done spawn attempt. It proves the wait
		// for recovery, but only a same-lease spawn can authorize new intent.
		var waiting, sameLease, replay bool
		if err := tx.QueryRow(ctx, `SELECT (r.phase>0 AND r.signal_value IS NULL AND r.wait_result IS NULL
			AND a.state='done' AND a.attempt_no=r.phase
			AND (a.lease_generation<$4 OR (a.lease_generation=$4 AND a.runtime_id=$3))
			AND NOT EXISTS (SELECT 1 FROM arclet_core.task c
				WHERE c.parent_id=r.id AND c.id<>$2 AND c.state NOT IN ('done','faulted'))),
			a.lease_generation=$4 AND a.runtime_id=$3,
			EXISTS (SELECT 1 FROM arclet_core.intent WHERE task_id=$2)
			FROM arclet_core.task r CROSS JOIN LATERAL (
				SELECT attempt_no, state, lease_generation, runtime_id FROM arclet_core.attempt
				WHERE task_id=r.id ORDER BY attempt_no DESC LIMIT 1
			) a WHERE r.id=$1`, root, t.id, l.e.Runtime, l.Gen).Scan(&waiting, &sameLease, &replay); err != nil {
			return err
		}
		if !waiting {
			return ErrFenced
		}
		allowed := !replay && sameLease && fixedInput && t.attempt == 1 && l.editorChild != 0 &&
			l.editorChild == t.id && l.editorRoot == root && l.e.EditorDeclarationCurrent != nil &&
			l.editorDeclarationLive(ctx) && l.e.EditorDeclarationCurrent(l.Session, l.editorRoot, l.editorDeadline) &&
			l.editorDeclarationLive(ctx)
		if ctx.Err() != nil || l.ctx.Err() != nil {
			return errOr(ctx, ErrFenced)
		}
		if drain = l.draining.Load(); drain {
			return nil
		}
		switch {
		case replay:
			out = Done(json.RawMessage(interruptedResult))
		case !allowed:
			out = refusal
		default:
			l.editorChild = 0 // Never restore, even on rollback or lost COMMIT reply.
			if _, err := tx.Exec(ctx, `INSERT INTO arclet_core.intent(task_id, tool, tool_version, replay, args, op_key)
				VALUES ($1,$2,1,'unsafe','{}',$3)`, t.id, editorToolName, fmt.Sprintf("%s:%d", l.Session, t.id)); err != nil {
				return err
			}
			out = Done(map[string]string{"error": "editor tool not started"})
			inserted = true
		}
		return nil
	})
	if err != nil {
		return Outcome{}, errors.Join(ErrFenced, err)
	}
	if drain {
		return out, l.drainAttempt(ctx, t, nil)
	}
	if inserted && l.e.EditorRelay != nil {
		return l.startEditorTool(ctx, t, out)
	}
	return out, nil
}

const EditorResultLimit = 65536

// EditorStart binds a single live relay to the attempt that inserted intent.
// Fence invokes its memory-only transition under lease, root and child locks;
// settled reports that no more work is needed (terminal or child-only finish).
// Live does no I/O and must also be checked under the relay lock.
type EditorStart struct {
	Context, Drain context.Context
	Session        string
	Root           int64
	Deadline       time.Time
	Live           func() bool
	Fence          func(context.Context, func(modelCallID string)) (settled bool, err error)
}

type EditorReceipt struct {
	Result    json.RawMessage
	HandedOff bool
	Settled   bool
	Retire    func()
}

func (l *Lease) startEditorTool(ctx context.Context, t *task, notStarted Outcome) (Outcome, error) {
	root, deadline, batch := *t.parent, l.editorDeadline, l.editorBatch
	custodyCurrent := l.e.EditorDeclarationCurrent
	live := func() bool {
		return ctx.Err() == nil && l.ctx.Err() == nil && !l.draining.Load() && time.Now().Before(deadline)
	}
	fence := func(query context.Context, transition func(string)) (bool, error) {
		var settled bool
		err := l.Commit(query, func(tx pgx.Tx) error {
			var rootState, childState string
			var fixed bool
			var phase, rootPhase int
			var modelID, tool, args string
			var waiting bool
			if err := tx.QueryRow(query, `SELECT state, phase, signal_value IS NULL AND wait_result IS NULL,
				coalesce(checkpoint#>>'{pending,0,id}',''), coalesce(checkpoint#>>'{pending,0,function,name}',''),
				coalesce(checkpoint#>>'{pending,0,function,arguments}','') FROM arclet_core.task
				WHERE id=$1 AND session_id=$2 AND parent_id IS NULL AND kind=$3 FOR NO KEY UPDATE`,
				root, l.Session, TurnKind).Scan(&rootState, &rootPhase, &waiting, &modelID, &tool, &args); err != nil {
				return err
			}
			if err := tx.QueryRow(query, `SELECT state, phase, coalesce(input->'args'='{}'::jsonb,false)
				AND coalesce(input->>'authority','')='' FROM arclet_core.task
				WHERE id=$1 AND session_id=$2 AND parent_id=$3 AND kind='tool' AND input->>'tool'=$4
				FOR NO KEY UPDATE`, t.id, l.Session, root, editorToolName).Scan(&childState, &phase, &fixed); err != nil {
				return err
			}
			current, err := leaseCurrent(query, tx, l.Session, l.e.Runtime, l.Gen)
			if err != nil {
				return err
			}
			if !current || ctx.Err() != nil || l.ctx.Err() != nil || query.Err() != nil {
				return ErrFenced
			}
			if rootState == "done" || rootState == "faulted" || childState == "done" || childState == "faulted" {
				settled = true
				return nil
			}
			if childState != "running" || phase != 0 || t.phase != phase || t.attempt != 1 || !fixed {
				return ErrFenced
			}
			if err := tx.QueryRow(query, `SELECT EXISTS (SELECT 1 FROM arclet_core.attempt
				WHERE task_id=$1 AND attempt_no=$2 AND state='running' AND runtime_id=$3 AND lease_generation=$4
				AND attempt_no=(SELECT max(attempt_no) FROM arclet_core.attempt WHERE task_id=$1))`,
				t.id, t.attempt, l.e.Runtime, l.Gen).Scan(&current); err != nil {
				return err
			}
			if !current {
				return ErrFenced
			}
			if l.draining.Load() {
				return nil
			}
			if rootState != "waiting" {
				if err := l.finishEditorAttempt(query, tx, t); err != nil {
					return err
				}
				settled = true
				return finishDone(query, tx, t.id, nil, notStarted.result)
			}
			_, inBatch := batch[modelID]
			if !waiting || rootPhase <= 0 || modelID == "" || !inBatch || tool != editorToolName || args != "{}" {
				return ErrFenced
			}
			current, err = l.editorWaitCurrent(query, tx, root, t.id, rootPhase)
			if err != nil {
				return err
			}
			if !current || ctx.Err() != nil || l.ctx.Err() != nil || query.Err() != nil {
				return ErrFenced
			}
			if transition != nil && live() && custodyCurrent(l.Session, root, deadline) && live() {
				transition(modelID)
			}
			return nil
		})
		if err != nil {
			return false, errors.Join(ErrFenced, err)
		}
		return settled, nil
	}

	receipt, err := l.e.EditorRelay(EditorStart{ctx, l.drainCtx, l.Session, root, deadline, live, fence})
	if receipt.Retire != nil {
		defer receipt.Retire()
	}
	noop := Outcome{kind: outNoop}
	if err != nil || receipt.Settled {
		return noop, err
	}
	if ctx.Err() != nil || l.ctx.Err() != nil {
		return noop, errOr(ctx, ErrFenced)
	}
	if l.draining.Load() && receipt.Result == nil {
		return noop, l.drainAttempt(ctx, t, nil)
	}
	out := notStarted
	if receipt.Result != nil {
		var in toolInput
		if err := json.Unmarshal(t.input, &in); err != nil || in.ReplyBytes <= 0 {
			return noop, ErrFenced
		}
		out, err = l.boundToolResult(ctx, receipt.Result, in.ReplyBytes, EditorResultLimit)
		if out.omission != nil {
			out.omission.call = in.Call
		}
		if err != nil {
			return noop, err
		}
	} else if receipt.HandedOff {
		out = Done(json.RawMessage(interruptedResult))
	} else {
		// Revocation or expiry before handoff may have raced a change to the
		// root. Recheck before finishing; a confirmed nonwait closes only the child.
		if settled, err := fence(ctx, nil); err != nil || settled {
			return noop, err
		}
		if l.draining.Load() {
			return noop, l.drainAttempt(ctx, t, nil)
		}
	}
	deferFinish := errors.New("editor wait drained")
	err = l.finish(ctx, t, out, func(tx pgx.Tx) error {
		// finish already locked the waiting root, then the exact child, and
		// validated its attempt. Resample the lease and check the child wait.
		ok, err := leaseCurrent(ctx, tx, l.Session, l.e.Runtime, l.Gen)
		if err != nil {
			return err
		}
		if !ok || ctx.Err() != nil || l.ctx.Err() != nil {
			return ErrFenced
		}
		ok, err = l.editorWaitCurrent(ctx, tx, root, t.id, 0)
		if err != nil {
			return err
		}
		if !ok {
			return ErrFenced
		}
		if receipt.Result == nil && l.draining.Load() {
			return deferFinish
		}
		return nil
	})
	if err == deferFinish {
		return noop, l.drainAttempt(ctx, t, nil)
	}
	return noop, err
}

// Both task rows are locked. A zero phase checks the existing wait at finish;
// start additionally binds it to the current lease's completed spawn attempt.
func (l *Lease) editorWaitCurrent(ctx context.Context, tx pgx.Tx, root, child int64, spawnPhase int) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT wait_result IS NULL AND signal_value IS NULL
		AND NOT EXISTS (SELECT 1 FROM arclet_core.task WHERE parent_id=$1 AND id<>$2 AND state NOT IN ('done','faulted'))
		AND ($3::int=0 OR coalesce((SELECT attempt_no=$3 AND state='done' AND runtime_id=$4 AND lease_generation=$5
			FROM arclet_core.attempt WHERE task_id=$1 ORDER BY attempt_no DESC LIMIT 1), false))
		FROM arclet_core.task WHERE id=$1`, root, child, spawnPhase, l.e.Runtime, l.Gen).Scan(&ok)
	return ok, err
}

type contextOmission struct {
	bytes, limit int
	call         string
}

func callDigest(id string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(id))) }

func (o contextOmission) event() contextEvent {
	return contextEvent{disposition: "tool_result_omitted", reason: "reply_bound",
		details: map[string]any{"bytes": o.bytes, "limit": o.limit, "call_digest": o.call}}
}

func (l *Lease) boundedToolResult(ctx context.Context, result any, limit int) (Outcome, error) {
	return l.boundToolResult(ctx, result, limit, 0)
}

func (l *Lease) boundToolResult(ctx context.Context, result any, limit, canonicalLimit int) (Outcome, error) {
	return l.boundToolResultOn(ctx, l.e.Pool, result, limit, canonicalLimit)
}

func (l *Lease) boundToolResultOn(ctx context.Context, q contextQuery, result any, limit, canonicalLimit int) (Outcome, error) {
	return l.boundToolResultMeasured(ctx, q, result, limit, canonicalLimit, false)
}

func (l *Lease) boundToolResultMeasured(ctx context.Context, q contextQuery, result any, limit, canonicalLimit int, measureEncoded bool) (Outcome, error) {
	omitted := func(size, bound int) Outcome {
		out := Done(json.RawMessage(toolContextError))
		out.omission = &contextOmission{bytes: size, limit: bound}
		return out
	}
	raw, err := json.Marshal(result)
	if err != nil {
		if canonicalLimit != 0 {
			return Outcome{}, err
		}
		return omitted(0, limit), nil
	}
	storageLimit := limit
	if canonicalLimit != 0 {
		storageLimit = min(limit, canonicalLimit)
	}
	// JSONB can add whitespace or expand numbers, and pgx reads its text.
	// Recall's bounded hit list needs an encoded size even when omitted.
	var stored *string
	var size int
	err = q.QueryRow(ctx, `WITH result AS MATERIALIZED (SELECT $1::jsonb::text AS body)
  SELECT CASE WHEN $3::boolean OR octet_length(body) <= $2 THEN body END, octet_length(body) FROM result`, raw, storageLimit, measureEncoded).Scan(&stored, &size)
	if err != nil {
		var pgErr *pgconn.PgError
		if canonicalLimit == 0 && errors.As(err, &pgErr) && strings.HasPrefix(pgErr.Code, "22") {
			return omitted(len(raw), storageLimit), nil // JSON that jsonb cannot represent (e.g. NUL)
		}
		return Outcome{}, err
	}
	if stored == nil {
		return omitted(size, storageLimit), nil
	}
	if size = replyBytes(*stored); size > limit {
		return omitted(size, limit), nil
	}
	return Done(json.RawMessage(raw)), nil
}

func nullJSON(b json.RawMessage) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage("null")
	}
	return b
}

// ---- durable context compaction -----------------------------------------------

type contextEvent struct {
	disposition, reason   string
	revision, predecessor *int64
	coverage              []contextCoverage
	before, after         *int
	details               map[string]any
}

func (l *Lease) writeContextEvent(ctx context.Context, tx pgx.Tx, t *task, e contextEvent) error {
	root := t.id
	if t.parent != nil {
		root = *t.parent
	}
	policy, bound := ctx.Value(contextBudgetKey{}).(contextPolicy)
	if !bound {
		input := t.input
		if t.parent != nil {
			if err := tx.QueryRow(ctx, `SELECT input FROM arclet_core.task WHERE id=$1`, root).Scan(&input); err != nil {
				return err
			}
		}
		_, policy, _ = decodeTurn(input)
	}
	_, err := tx.Exec(ctx, `INSERT INTO arclet_core.context_event
		(session_id, root_task_id, task_id, attempt_no, disposition, reason, revision, predecessor_revision,
		coverage, before_estimate, after_estimate, policy, details)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,coalesce(nullif($9::jsonb,'null'),'[]'),$10,$11,
		$12::jsonb,coalesce(nullif($13::jsonb,'null'),'{}'))
		ON CONFLICT (root_task_id) WHERE disposition='archive_unpaired' DO NOTHING`,
		l.Session, root, t.id, t.attempt, e.disposition, e.reason, e.revision, e.predecessor,
		mustJSON(e.coverage), e.before, e.after, mustJSON(policy), mustJSON(e.details))
	return err
}

// lockContextRoot checks the current attempt and lease after the root lock.
func (l *Lease) lockContextRoot(ctx context.Context, tx pgx.Tx, t *task) (bool, error) {
	state, err := lockTaskState(ctx, tx, t.id)
	if err != nil || state == "done" || state == "faulted" {
		return false, err
	}
	ok, err := l.turnAttemptCurrent(ctx, tx, t.id, t.phase, t.attempt)
	if err != nil || !ok {
		return false, errOr(ctx, errors.Join(ErrFenced, err))
	}
	return l.contextLeaseCurrent(ctx, tx)
}

func (l *Lease) contextLeaseCurrent(ctx context.Context, tx pgx.Tx) (bool, error) {
	ok, err := leaseCurrent(ctx, tx, l.Session, l.e.Runtime, l.Gen)
	if err != nil {
		return false, err
	}
	if !ok || l.ctx.Err() != nil || ctx.Err() != nil {
		return false, errOr(ctx, ErrFenced)
	}
	return true, nil
}

func (l *Lease) recordContext(ctx context.Context, t *task, event contextEvent) (bool, error) {
	var current bool
	err := l.Commit(ctx, func(tx pgx.Tx) error {
		var err error
		current, err = l.lockContextRoot(ctx, tx, t)
		if err != nil || !current {
			return err
		}
		if event.revision != nil {
			rev, err := l.currentContext(ctx, tx)
			if err != nil {
				return err
			}
			if rev.id != *event.revision {
				return ErrFenced
			}
		}
		return l.writeContextEvent(ctx, tx, t, event)
	})
	return current && err == nil, err
}

func (l *Lease) refuseContext(ctx context.Context, t *task, disposition, reason string, details map[string]any) error {
	var refused bool
	out := Done(map[string]string{"error": disposition})
	out.contextRefusal = true
	err := l.finish(ctx, t, out, func(tx pgx.Tx) error {
		refused = true
		return l.writeContextEvent(ctx, tx, t, contextEvent{disposition: disposition, reason: reason, details: details})
	})
	if err == nil && refused {
		log.Printf("context: task=%d disposition=%s", t.id, disposition)
	}
	return err
}

// Serial Drive, the parked root, and parent-age picking already order this
// child ahead of later roots. Refuse an impossible second outstanding child.
func (l *Lease) compactionSpawnReason(ctx context.Context, tx pgx.Tx, predecessor int64) (string, error) {
	var outstanding bool
	var latest int64
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.task
		WHERE session_id=$1 AND kind=$2 AND state NOT IN ('done','faulted')),
		coalesce((SELECT max(revision) FROM arclet_core.context_event
		WHERE session_id=$1 AND disposition='compacted'), 0)`, l.Session, compactKind).Scan(&outstanding, &latest)
	switch {
	case err != nil:
		return "", err
	case outstanding:
		return "compaction_outstanding", nil
	case latest != predecessor:
		return "predecessor_mismatch", nil
	default:
		return "", nil
	}
}

func wakeCompaction(ctx context.Context, tx pgx.Tx, session string, t *task, wake compactWake) error {
	if t.parent == nil {
		return ErrFenced
	}
	wake.Child = t.id
	tag, err := tx.Exec(ctx, `UPDATE arclet_core.task SET state='ready', wait_result='child', signal_value=$4
		WHERE id=$1 AND session_id=$2 AND kind='turn' AND parent_id IS NULL AND state='waiting'
		AND checkpoint->>'context_child_id'=$3::text AND checkpoint->>'context_wait_phase'=phase::text
		AND wait_result IS NULL AND signal_value IS NULL`, *t.parent, session, fmt.Sprint(t.id), mustJSON(wake))
	if err == nil && tag.RowsAffected() != 1 {
		return ErrFenced
	}
	return err
}

// Take the exact root then the direct child under the lease SHARE fence.
// As with editor settlement, a parked root cannot spawn an ordinary sibling.
func (l *Lease) lockCompaction(ctx context.Context, tx pgx.Tx, t *task, in compactInput) (bool, error) {
	if t.parent == nil {
		return false, ErrFenced
	}
	var waiting bool
	err := tx.QueryRow(ctx, `SELECT coalesce(state='waiting' AND parent_id IS NULL AND kind='turn'
		AND checkpoint->>'context_child_id'=$3::text AND checkpoint->>'context_wait_phase'=phase::text
		AND phase=$4 AND wait_result IS NULL AND signal_value IS NULL, false)
		FROM arclet_core.task WHERE session_id=$1 AND id=$2 FOR NO KEY UPDATE`,
		l.Session, *t.parent, fmt.Sprint(t.id), in.Phase).Scan(&waiting)
	if err != nil {
		return false, err
	}
	state, err := lockTaskState(ctx, tx, t.id)
	if err != nil || state == "done" || state == "faulted" {
		return false, err
	}
	var current bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.task c JOIN arclet_core.attempt a ON a.task_id=c.id
		WHERE c.id=$1 AND c.session_id=$2 AND c.parent_id=$3 AND c.kind=$4 AND c.kind_version=1
		AND c.input=$5::jsonb AND c.phase=$6 AND c.state='running'
		AND a.attempt_no=$7 AND a.runtime_id=$8 AND a.lease_generation=$9 AND a.state='running'
		AND a.attempt_no=(SELECT max(attempt_no) FROM arclet_core.attempt WHERE task_id=c.id))`,
		t.id, l.Session, *t.parent, compactKind, json.RawMessage(t.input), t.phase, t.attempt, l.e.Runtime, l.Gen).Scan(&current)
	if err != nil {
		return false, err
	}
	if !waiting || !current {
		return false, ErrFenced
	}
	return l.contextLeaseCurrent(ctx, tx)
}

func (l *Lease) compactionBatch(ctx context.Context, tx pgx.Tx, in compactInput) ([]historyPair, string, string, error) {
	rev, err := l.currentContext(ctx, tx)
	if err != nil {
		return nil, "", "", err
	}
	if rev.id != in.Predecessor {
		return nil, "", "predecessor_mismatch", nil
	}
	count := 0
	if len(in.Coverage) == 0 || len(in.Coverage) > 2 || rev.id != 0 && !validSummary(rev.text) {
		return nil, "", "coverage_mismatch", nil
	}
	for _, span := range in.Coverage {
		if span.Count <= 0 || span.Count > maxContextPairs {
			return nil, "", "coverage_mismatch", nil
		}
		count += span.Count
	}
	if count > maxContextPairs {
		return nil, "", "coverage_mismatch", nil
	}
	pairs, err := historyPairs(ctx, tx, l.Session, in.Root, rev.archive, rev.native, count)
	if err != nil {
		var refusal *InputRefusal
		if errors.As(err, &refusal) {
			return nil, "", refusal.Reason, nil
		}
		return nil, "", "", err
	}
	for _, pair := range pairs {
		if refusal := pair.checkRoute(l.e.turnInputProfile()); refusal != nil {
			return nil, "", refusal.Reason, nil
		}
	}
	if !slices.Equal(coverageOf(pairs), in.Coverage) {
		return nil, "", "coverage_mismatch", nil
	}
	return pairs, rev.text, "", nil
}

func validSummary(text string) bool {
	return utf8.ValidString(text) && !strings.ContainsRune(text, 0) && strings.TrimSpace(text) != "" &&
		len(mustJSON(summaryMessage(text)))+1 <= compactSummaryBytes
}

// readSummary never checkpoints live text. Plain Model readers use the Model
// EOF contract; framed adapters must additionally confirm a normal text finish.
func (l *Lease) readSummary(ctx context.Context, opener Model, request json.RawMessage, policy contextPolicy) (string, string) {
	mctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	stop := context.AfterFunc(l.drainCtx, cancel)
	defer stop()
	if l.draining.Load() || opener == nil {
		return "", "summary_incomplete"
	}
	st, err := opener.Open(mctx, request)
	if errors.Is(err, ErrContextBudget) {
		return "", "context_budget_exceeded"
	}
	if err != nil {
		var refusal *InputRefusal
		if errors.As(err, &refusal) {
			return "", refusal.Reason
		}
		return "", "summary_incomplete"
	}
	defer st.Close()
	closeOnCancel := context.AfterFunc(mctx, func() { _ = st.Close() })
	defer closeOnCancel()
	var text strings.Builder
	buf := make([]byte, l.e.Lim.ChunkMax)
	for {
		if mctx.Err() != nil {
			return "", "summary_incomplete"
		}
		n, err := st.Read(buf)
		if n > policy.summaryLimit()-text.Len() {
			return "", "summary_oversized"
		}
		text.Write(buf[:n])
		if err == nil {
			continue
		}
		if err != io.EOF || mctx.Err() != nil {
			return "", "summary_incomplete"
		}
		if tc, ok := st.(ToolCaller); ok && tc.ToolCalls() != nil {
			return "", "summary_tool_calls"
		}
		if s, ok := st.(interface{ FinishedText() bool }); ok && !s.FinishedText() {
			return "", "summary_incomplete"
		}
		summary := text.String()
		switch {
		case strings.TrimSpace(summary) == "":
			return "", "summary_empty"
		case !utf8.ValidString(summary) || strings.ContainsRune(summary, 0):
			return "", "summary_incomplete"
		case summaryCharge(summaryMessage(summary)) > policy.summaryLimit():
			return "", "summary_oversized"
		}
		return summary, ""
	}
}

func (l *Lease) runCompaction(ctx context.Context, t *task) error {
	var in compactInput
	if json.Unmarshal(t.input, &in) != nil || t.parent == nil || in.Root != *t.parent || in.Session != l.Session ||
		in.Policy != compactPolicy || in.Phase <= 0 || in.Removed <= 0 || in.Before <= in.Removed {
		return ErrFenced
	}
	policy := defaultContextPolicy()
	if in.Budget != nil {
		policy = *in.Budget
	}
	var current bool
	var pairs []historyPair
	var prior, reason string
	var opener Model
	err := l.Commit(ctx, func(tx pgx.Tx) error {
		var err error
		current, err = l.lockCompaction(ctx, tx, t, in)
		if err != nil || !current {
			return err
		}
		var input json.RawMessage
		if err := tx.QueryRow(ctx, `SELECT input FROM arclet_core.task WHERE id=$1`, in.Root).Scan(&input); err != nil {
			return err
		}
		opener, err = l.e.turnModel(input)
		if err != nil {
			reason = err.Error()
			return nil
		}
		pairs, prior, reason, err = l.compactionBatch(ctx, tx, in)
		if err != nil || reason != "" {
			return err
		}
		_, rootPolicy, valid := decodeTurn(input)
		if !valid || rootPolicy != policy || l.e.ModelRegistry != nil && !policy.Explicit {
			reason = "context_budget_exceeded"
		}
		return nil
	})
	if err != nil || !current {
		return err
	}
	var text string
	if reason == "" {
		messages := summaryMessages(prior, pairs)
		request, estimate, err := encodeContext(messages, []any(nil))
		if err != nil || !policy.valid() || estimate > policy.Tokens {
			reason = "context_budget_exceeded"
		} else {
			text, reason = l.readSummary(modelContext(ctx, policy, l.e.turnInputProfile(), request, messages), opener, request, policy)
		}
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if l.draining.Load() {
		return l.drainAttempt(ctx, t, nil)
	}
	return l.settleCompaction(context.WithValue(ctx, contextBudgetKey{}, policy), t, in, text, reason)
}

func (l *Lease) settleCompaction(ctx context.Context, t *task, in compactInput, text, reason string) error {
	var published, locked bool
	drained := errors.New("compaction drained")
	defer func() {
		if locked {
			l.pickMu.Unlock()
		}
	}()
	err := l.Commit(ctx, func(tx pgx.Tx) error {
		current, err := l.lockCompaction(ctx, tx, t, in)
		if err != nil || !current {
			return err
		}
		l.pickMu.Lock()
		locked = true
		if l.draining.Load() {
			return drained
		}
		if reason == "" {
			_, _, reason, err = l.compactionBatch(ctx, tx, in)
			if err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE arclet_core.attempt SET state='done' WHERE task_id=$1 AND attempt_no=$2`, t.id, t.attempt); err != nil {
			return err
		}
		wake := compactWake{Failure: reason}
		result := map[string]string{"error": "context_compaction_failed"}
		if reason == ErrPinnedModelUnavailable.Error() {
			result["error"] = reason
		}
		if reason == "" {
			wake.Revision = in.Predecessor + 1
			charge := summaryCharge(summaryMessage(text))
			if in.Budget == nil { // the adopted slice stored byte-only estimates
				charge -= messageFrame
			}
			after := in.Before - in.Removed + charge
			if err := l.writeContextEvent(ctx, tx, t, contextEvent{disposition: "compacted", reason: "published",
				revision: &wake.Revision, predecessor: &in.Predecessor, coverage: in.Coverage, before: &in.Before, after: &after}); err != nil {
				return err
			}
			result = map[string]string{"text": text}
			published = true
		}
		if _, err := tx.Exec(ctx, `UPDATE arclet_core.task SET state='done', result=$2 WHERE id=$1`, t.id, mustJSON(result)); err != nil {
			return err
		}
		return wakeCompaction(ctx, tx, l.Session, t, wake)
	})
	if locked {
		l.pickMu.Unlock()
		locked = false
	}
	if err == drained {
		return l.drainAttempt(ctx, t, nil)
	}
	if err == nil && published {
		log.Printf("context: task=%d disposition=compacted", t.id)
	}
	return err
}

const (
	subagentKind        = "subagent"
	subagentResultBytes = 16 << 10
	subagentTotal       = 4
)

type subagentInput struct {
	Prompt string `json:"prompt"`
	Phase  int    `json:"wait_phase"`
}

type subagentWake struct {
	Child int64 `json:"child_id"`
	Phase int   `json:"wait_phase"`
}

func subagentTagged(cp []byte) bool {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(cp, &fields)
	return fields["subagent_child_id"] != nil || fields["subagent_wait_phase"] != nil
}

func clearSubagentWait(ctx context.Context, tx pgx.Tx, root int64) error {
	_, err := tx.Exec(ctx, `UPDATE arclet_core.task SET checkpoint=checkpoint-ARRAY['subagent_child_id','subagent_wait_phase'],
		wait_result=NULL, signal_value=NULL WHERE id=$1`, root)
	return err
}

func validSubagentText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0) && strings.TrimSpace(s) != ""
}

// A brief is exactly one prompt. Check the tokens before jsonb can merge keys.
func subagentBrief(raw json.RawMessage) string {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return ""
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	start, _ := d.Token()
	key, _ := d.Token()
	var prompt string
	if start != json.Delim('{') || key != "prompt" || d.Decode(&prompt) != nil || d.More() ||
		len(prompt) > MaxPromptBytes || !validSubagentText(prompt) {
		return ""
	}
	return prompt
}

// Serial Drive, parked roots and coalesce(parent_id,id) already put the leaf
// ahead of later roots. Recheck the bounds after taking the session/root locks.
// ponytail: scan the session for outstanding children; index it if measured hot.
func (l *Lease) prepareSubagentSpawn(ctx context.Context, tx pgx.Tx, t *task, raw json.RawMessage, in *subagentInput) (json.RawMessage, error) {
	var admitted, parentOutstanding, sessionOutstanding bool
	var total int
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.submission WHERE session_id=$1 AND task_id=$2),
		count(*) FILTER (WHERE parent_id=$2),
		count(*) FILTER (WHERE parent_id=$2 AND state NOT IN ('done','faulted')) > 0,
		count(*) FILTER (WHERE state NOT IN ('done','faulted')) > 0
		FROM arclet_core.task WHERE session_id=$1 AND kind=$3`, l.Session, t.id, subagentKind).
		Scan(&admitted, &total, &parentOutstanding, &sessionOutstanding)
	if err != nil {
		return nil, err
	}
	if !admitted {
		return nil, ErrFenced
	}
	refuse := func(scope, reason string, limit int) json.RawMessage {
		return mustJSON(map[string]any{"error": "child_fanout_limit", "scope": scope, "reason": reason, "limit": limit})
	}
	switch {
	case parentOutstanding:
		return refuse("parent", "outstanding", 1), nil
	case total >= subagentTotal:
		return refuse("parent", "total", subagentTotal), nil
	case sessionOutstanding:
		return refuse("session", "outstanding", 1), nil
	}
	if prompt := subagentBrief(raw); prompt != "" {
		// Go substitutes U+FFFD for an unpaired surrogate; jsonb rejects it.
		var valid bool
		if err := tx.QueryRow(ctx, `SELECT pg_input_is_valid($1::text, 'jsonb')`, string(raw)).Scan(&valid); err != nil {
			return nil, err
		}
		if valid {
			*in = subagentInput{Prompt: prompt, Phase: t.phase + 1}
			return nil, nil
		}
	}
	return mustJSON(map[string]string{"error": "child_invalid_input"}), nil
}

// Read the exact terminal child of the picked root. Recheck under the root
// lock when Next, Done or a subsequent A8 Spawn consumes the wake.
func (l *Lease) subagentResult(ctx context.Context, q contextQuery, t *task) (string, error) {
	var st turnState
	if t.parent != nil || t.waitResult == nil || *t.waitResult != "child" || len(t.sigval) == 0 ||
		json.Unmarshal(t.cp, &st) != nil || st.SubagentChild <= 0 || st.SubagentPhase <= 0 || st.SubagentPhase != t.phase {
		return "", ErrFenced
	}
	var result string
	err := q.QueryRow(ctx, `SELECT c.result::text FROM arclet_core.task r
		JOIN arclet_core.task c ON c.parent_id=r.id AND c.session_id=r.session_id
		WHERE r.id=$1 AND r.session_id=$2 AND r.parent_id IS NULL AND r.kind='turn' AND r.state='running'
		AND r.phase=$3 AND r.checkpoint=$4::jsonb AND r.wait_result='child'
		AND r.signal_value=$5::jsonb AND r.signal_value=$6::jsonb
		AND c.id=$7 AND c.kind=$8 AND c.kind_version=1 AND c.phase=0 AND c.state IN ('done','faulted')
		AND c.input->'wait_phase'=to_jsonb(r.phase) AND c.result IS NOT NULL`, t.id, l.Session, t.phase,
		json.RawMessage(t.cp), json.RawMessage(t.sigval), mustJSON(subagentWake{st.SubagentChild, st.SubagentPhase}),
		st.SubagentChild, subagentKind).Scan(&result)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrFenced
	}
	return result, err
}

// Lease -> exact root -> exact child. A parked root cannot spawn an ordinary
// sibling while this leaf is outstanding, so generic wakes lock disjoint rows.
func (l *Lease) lockSubagent(ctx context.Context, tx pgx.Tx, t *task, exhausted bool) (int, error) {
	if t.parent == nil || t.phase != 0 {
		return 0, ErrFenced
	}
	var phase int
	var waiting bool
	if err := tx.QueryRow(ctx, `SELECT phase, coalesce(state='waiting' AND phase>0
		AND checkpoint @> jsonb_build_object('subagent_child_id',$3::bigint,'subagent_wait_phase',phase)
		AND wait_result IS NULL AND signal_value IS NULL, false) FROM arclet_core.task
		WHERE id=$1 AND session_id=$2 AND kind='turn' AND parent_id IS NULL FOR NO KEY UPDATE`,
		*t.parent, l.Session, t.id).Scan(&phase, &waiting); err != nil {
		return 0, err
	}
	var state string
	var crashes int
	var bound bool
	if err := tx.QueryRow(ctx, `SELECT state, crash_count, coalesce(input->'wait_phase'=to_jsonb($5::int), false)
		FROM arclet_core.task WHERE id=$1 AND session_id=$2 AND parent_id=$3 AND kind=$4 AND kind_version=1
		AND phase=0 AND input=$6::jsonb FOR NO KEY UPDATE`, t.id, l.Session, *t.parent, subagentKind, phase,
		json.RawMessage(t.input)).Scan(&state, &crashes, &bound); err != nil {
		return 0, err
	}
	if state == "done" || state == "faulted" {
		return 0, nil // Cancel or a prior settlement won.
	}
	if !waiting || !bound {
		return 0, ErrFenced
	}
	var current bool
	if exhausted {
		if state != "ready" || crashes < l.e.Lim.RestartLimit || t.attempt != 0 {
			return 0, ErrFenced
		}
		if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM arclet_core.attempt
			WHERE task_id=$1 AND state='running')`, t.id).Scan(&current); err != nil {
			return 0, err
		}
	} else {
		if state != "running" || crashes >= l.e.Lim.RestartLimit {
			return 0, ErrFenced
		}
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.attempt
			WHERE task_id=$1 AND attempt_no=$2 AND runtime_id=$3 AND lease_generation=$4 AND state='running'
			AND attempt_no=(SELECT max(attempt_no) FROM arclet_core.attempt WHERE task_id=$1))`,
			t.id, t.attempt, l.e.Runtime, l.Gen).Scan(&current); err != nil {
			return 0, err
		}
	}
	if !current {
		return 0, ErrFenced
	}
	if _, err := l.contextLeaseCurrent(ctx, tx); err != nil {
		return 0, err
	}
	return phase, nil
}

func (l *Lease) settleSubagent(ctx context.Context, t *task, result json.RawMessage, exhausted bool) error {
	return l.Commit(ctx, func(tx pgx.Tx) error {
		phase, err := l.lockSubagent(ctx, tx, t, exhausted)
		if err != nil || phase == 0 {
			return err
		}
		state := "faulted"
		if !exhausted {
			state = "done"
			size := len(result)
			if size <= subagentResultBytes {
				if err := tx.QueryRow(ctx, `SELECT octet_length($1::jsonb::text)`, result).Scan(&size); err != nil {
					return err
				}
			}
			if size > subagentResultBytes {
				result = json.RawMessage(`{"error":"child_result_too_large"}`)
			}
			closed, err := tx.Exec(ctx, `UPDATE arclet_core.attempt SET state='done'
				WHERE task_id=$1 AND attempt_no=$2 AND runtime_id=$3 AND lease_generation=$4 AND state='running'`,
				t.id, t.attempt, l.e.Runtime, l.Gen)
			if err != nil {
				return err
			}
			if closed.RowsAffected() != 1 {
				return ErrFenced
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE arclet_core.task SET state=$2, result=$3 WHERE id=$1`, t.id, state, result); err != nil {
			return err
		}
		woken, err := tx.Exec(ctx, `UPDATE arclet_core.task SET state='ready', wait_result='child', signal_value=$4
			WHERE id=$1 AND session_id=$2 AND phase=$3 AND state='waiting' AND wait_result IS NULL AND signal_value IS NULL
			AND checkpoint @> jsonb_build_object('subagent_child_id',$5::bigint,'subagent_wait_phase',$3::int)`,
			*t.parent, l.Session, phase, mustJSON(subagentWake{t.id, phase}), t.id)
		if err == nil && woken.RowsAffected() != 1 {
			return ErrFenced
		}
		return err
	})
}

func (l *Lease) runSubagent(ctx context.Context, t *task) error {
	if t.attempt == 0 && t.crash >= l.e.Lim.RestartLimit {
		return l.settleSubagent(ctx, t, json.RawMessage(`{"error":"restart_limit"}`), true)
	}
	var phase int
	var rootInput json.RawMessage
	err := l.Commit(ctx, func(tx pgx.Tx) error {
		var err error
		phase, err = l.lockSubagent(ctx, tx, t, false)
		if err != nil || phase == 0 {
			return err
		}
		return tx.QueryRow(ctx, `SELECT input FROM arclet_core.task WHERE id=$1`, *t.parent).Scan(&rootInput)
	})
	if err != nil || phase == 0 {
		return err
	}
	opener, pinErr := l.e.turnModel(rootInput)
	var fields map[string]json.RawMessage
	var prompt string
	result := map[string]string{"error": "child_invalid_input"}
	if pinErr != nil {
		result["error"] = pinErr.Error()
	} else if json.Unmarshal(t.input, &fields) == nil && len(fields) == 2 && fields["wait_phase"] != nil &&
		json.Unmarshal(fields["prompt"], &prompt) == nil && len(prompt) <= MaxPromptBytes && validSubagentText(prompt) {
		mctx := ctx
		if l.e.ModelRegistry != nil {
			_, policy, valid := decodeTurn(rootInput)
			if !valid || !policy.Explicit {
				policy = contextPolicy{} // readSubagent's preflight will refuse
			}
			mctx = context.WithValue(ctx, contextBudgetKey{}, policy)
		}
		result = l.readSubagent(mctx, opener, prompt)
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if l.draining.Load() {
		return l.drainAttempt(ctx, t, nil)
	}
	return l.finish(ctx, t, Done(result), nil)
}

func (l *Lease) readSubagent(ctx context.Context, opener Model, prompt string) map[string]string {
	mctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	stop := context.AfterFunc(l.drainCtx, cancel)
	defer stop()
	incomplete := map[string]string{"error": "child_incomplete"}
	if l.draining.Load() || mctx.Err() != nil || opener == nil {
		return incomplete
	}
	messages := []message{
		{Role: "system", Content: "Complete the given work brief and return only the result as text."},
		{Role: "user", Content: prompt},
	}
	if err := RecheckModelContext(ctx, messages, []any(nil)); err != nil {
		return map[string]string{"error": ErrContextBudget.Error()}
	}
	request := mustJSON(map[string]any{"messages": messages})
	stream, err := opener.Open(mctx, request)
	if errors.Is(err, ErrContextBudget) {
		return map[string]string{"error": ErrContextBudget.Error()}
	}
	if err != nil {
		return incomplete
	}
	defer stream.Close()
	closeOnCancel := context.AfterFunc(mctx, func() { _ = stream.Close() })
	defer closeOnCancel()
	var text strings.Builder
	buf := make([]byte, l.e.Lim.ChunkMax)
	for mctx.Err() == nil {
		n, err := stream.Read(buf)
		if n > subagentResultBytes-text.Len() {
			return map[string]string{"error": "child_result_too_large"}
		}
		text.Write(buf[:n])
		if err == nil {
			continue
		}
		if err != io.EOF || mctx.Err() != nil {
			break
		}
		if tc, ok := stream.(ToolCaller); ok && tc.ToolCalls() != nil {
			return map[string]string{"error": "child_tool_calls"}
		}
		if s, ok := stream.(interface{ FinishedText() bool }); ok && !s.FinishedText() {
			break
		}
		if validSubagentText(text.String()) {
			return map[string]string{"text": text.String()}
		}
		break
	}
	return incomplete
}

// ---- model calls and streaming -----------------------------------------------

// Model opens a streaming call. The runtime reads with buffers of exactly
// Limits.ChunkMax bytes and cancels ctx to cancel the call. A stream that
// ends with tool calls also implements ToolCaller.
type Model interface {
	Open(ctx context.Context, input json.RawMessage) (io.ReadCloser, error)
}

// ToolCaller reports the tool calls of a completed stream (a JSON array of
// {"id","type","function":{"name","arguments"}}), or nil. Called only after
// Read returned io.EOF.
type ToolCaller interface {
	ToolCalls() json.RawMessage
}

func (l *Lease) runModel(ctx context.Context, t *task) error {
	if l.e.ModelRegistry != nil {
		return l.finish(ctx, t, Done(map[string]string{"error": ErrPinnedModelUnavailable.Error()}), nil)
	}
	return l.streamModel(ctx, l.e.Model, t, t.input, nil)
}

// streamModel streams one model call. Checkpoint commits run in the background so
// that the read-stop and cancel deadlines are enforced by timers, never by the
// storage operation they bound. A completed stream with tool calls ends the
// attempt by letting onCalls(text, calls) settle it; without onCalls they are an error result.
func (l *Lease) streamModel(ctx context.Context, opener Model, t *task, input json.RawMessage, onCalls func(string, json.RawMessage) error) error {
	lim := l.e.Lim
	mctx, cancelModel := context.WithCancel(ctx)
	defer cancelModel()
	st, err := opener.Open(mctx, input)
	if err != nil {
		if _, budgeted := ctx.Value(contextBudgetKey{}).(contextPolicy); budgeted && errors.Is(err, ErrContextBudget) {
			return l.refuseContext(ctx, t, "context_budget_exceeded", "adapter", nil)
		}
		return l.finish(ctx, t, Done(map[string]string{"error": err.Error()}), nil)
	}
	l.e.tr("open", 0)
	type chunk struct {
		b   []byte
		err error
	}
	req := make(chan struct{}, 1)
	got := make(chan chunk, 1)
	go func() { // one outstanding read at a time, only when asked
		defer st.Close()
		for {
			select {
			case <-req:
			case <-mctx.Done():
				return
			}
			b := make([]byte, lim.ChunkMax)
			n, err := st.Read(b)
			select {
			case got <- chunk{b[:n], err}:
			case <-mctx.Done():
				return
			}
		}
	}()

	type piece struct {
		n  int
		at time.Time
	}
	var (
		all        strings.Builder // committed text
		pending    []byte          // uncommitted bytes, oldest first
		pieces     []piece         // arrival time per chunk in pending
		stoppedAt  time.Time
		reading    bool // a read request is outstanding
		eof        bool
		streamErr  error
		inflight   bool // a checkpoint commit is running
		inK, inN   int
		retryAfter time.Time
		commitRes  = make(chan commitDone, 1)
		// pubMu orders a checkpoint result's publication against the loop's clock
		// sample: a result timed before that sample is already in commitRes.
		pubMu sync.Mutex
	)
	startCommit := func() {
		inflight, inK, inN = true, len(pieces), len(pending)
		data := string(pending)
		l.e.tr("commit-start", inN)
		go func() {
			if l.e.beforeCheckpoint != nil {
				l.e.beforeCheckpoint()
			}
			err := l.Commit(ctx, func(tx pgx.Tx) error {
				running, err := taskRunning(ctx, tx, t.id)
				if err != nil || !running {
					return err // Already stopped; don't append more provisional text.
				}
				_, err = tx.Exec(ctx, `INSERT INTO arclet_core.live(task_id, attempt_no, text) VALUES ($1,$2,$3)
					ON CONFLICT (task_id, attempt_no) DO UPDATE SET text = live.text || EXCLUDED.text`, t.id, t.attempt, data)
				return err
			})
			pubMu.Lock()
			commitRes <- commitDone{err, time.Now()} // buffered; one checkpoint in flight
			pubMu.Unlock()
			if l.e.afterCommitPublish != nil {
				l.e.afterCommitPublish()
			}
		}()
	}

	// onCommit applies a finished checkpoint; exit means return err.
	onCommit := func(res commitDone) (exit bool, err error) {
		inflight = false
		switch {
		case res.err == nil:
			all.Write(pending[:inN])
			pending = append([]byte(nil), pending[inN:]...)
			pieces = append([]piece(nil), pieces[inK:]...)
			// Progress made in time ends the stop; if the remaining backlog is
			// still over a threshold, the loop top starts a fresh deadline.
			// A result timestamped at or after the deadline does not count.
			if !stoppedAt.IsZero() && res.at.Before(stoppedAt.Add(lim.CancelAfter)) {
				stoppedAt = time.Time{}
			}
			l.e.tr("commit", inN)
		case errors.Is(res.err, ErrFenced) || ctx.Err() != nil:
			return true, errOr(ctx, res.err)
		default:
			retryAfter = time.Now().Add(100 * time.Millisecond)
			l.e.tr("commit-fail", inN)
		}
		return false, nil
	}

	for {
		if l.e.streamTick != nil {
			l.e.streamTick()
		}
		pubMu.Lock()
		now := time.Now()
		var queued *commitDone
		if inflight && !stoppedAt.IsZero() && !now.Before(stoppedAt.Add(lim.CancelAfter)) {
			select {
			case res := <-commitRes:
				queued = &res
			default:
			}
		}
		pubMu.Unlock()
		if queued != nil {
			// This result was published before the clock sample. onCommit
			// clears the stop only for a success timestamped before the deadline.
			if exit, err := onCommit(*queued); exit {
				return err
			}
			continue
		}
		// No timely success was published; do not wait for an in-flight
		// checkpoint before cancelling the model.
		if !stoppedAt.IsZero() && !now.Before(stoppedAt.Add(lim.CancelAfter)) {
			cancelModel()
			l.e.tr("cancel", len(pending))
			if inflight { // a late success stays in live and becomes part of the aborted entry
				select {
				case <-commitRes:
				case <-ctx.Done(): // lost lease or shutdown: the attempt stays running for reconciliation
					return context.Cause(ctx)
				}
			}
			return l.interruptSelf(ctx, t)
		}
		var oldest time.Time
		if len(pieces) > 0 {
			oldest = pieces[0].at
		}
		stopped := len(pending) >= lim.StopBytes || (!oldest.IsZero() && now.Sub(oldest) >= lim.StopAge)
		switch {
		case stopped && stoppedAt.IsZero():
			stoppedAt = now
			l.e.tr("stop", len(pending))
			l.e.tr("stop-age-ms", int(now.Sub(oldest).Milliseconds()))
		case !stopped:
			stoppedAt = time.Time{}
		}

		if l.draining.Load() && !inflight {
			cancelModel()
			return l.drainAttempt(ctx, t, pending)
		}

		if !stopped && !reading && !eof && !l.draining.Load() {
			req <- struct{}{}
			reading = true
			l.e.tr("read", lim.ChunkMax)
		}
		streamDone := eof && !reading
		if !inflight && len(pending) > 0 && !now.Before(retryAfter) &&
			(len(pending) >= lim.CheckpointBytes || now.Sub(oldest) >= lim.CheckpointEvery || streamDone || stopped) {
			startCommit()
		}
		if streamDone && len(pending) == 0 && !inflight {
			if streamErr != nil {
				return l.finish(ctx, t, Done(map[string]string{"error": streamErr.Error()}), func(tx pgx.Tx) error {
					return closeAborted(ctx, tx, t.id, t.attempt)
				})
			}
			if tc, ok := st.(ToolCaller); ok {
				if calls := tc.ToolCalls(); calls != nil {
					if onCalls == nil {
						return l.finish(ctx, t, Done(map[string]string{"error": "tool calls are unsupported here"}), nil)
					}
					return onCalls(all.String(), calls)
				}
			}
			return l.finish(ctx, t, Done(map[string]string{"text": all.String()}), func(tx pgx.Tx) error {
				// Queue only from the accepted ingress and its original submission.
				// Route activation is a dispatch check, not a settlement check.
				_, err := tx.Exec(ctx, `WITH e AS (
					INSERT INTO arclet_core.entry(session_id, task_id, attempt_no, kind, body)
					VALUES ($1,$2,$3,'answer', jsonb_build_object('text', $4::text))
					ON CONFLICT DO NOTHING RETURNING id
				), transcript AS (
					INSERT INTO arclet_core.outbox(entry_id) SELECT id FROM e
				)
				INSERT INTO arclet_core.delivery_receipt(root_task_id, answer_entry_id, bot_id, channel_id, message_id, op_key)
				SELECT i.root_task_id, e.id, i.bot_id, i.channel_id, i.message_id,
					jsonb_build_array('messaging', i.bot_id, i.channel_id, i.message_id)::text
				FROM e CROSS JOIN arclet_core.messaging_ingress i
				JOIN arclet_core.messaging_route r USING (bot_id, channel_id)
				JOIN arclet_core.submission s ON s.session_id=r.session_id
					AND s.request_id='msg-' || i.message_id AND s.task_id=i.root_task_id
				WHERE r.session_id=$1 AND i.root_task_id=$2 AND $5::boolean`,
					l.Session, t.id, t.attempt, all.String(), t.kind == TurnKind && t.parent == nil)
				return err
			})
		}

		// Sleep until the next deadline or event; the 100 ms cap is how a Drain
		// request is noticed while the stream is idle.
		next := now.Add(100 * time.Millisecond)
		at := func(d time.Time) { // past deadlines were acted on above (or wait for the commit in flight)
			if d.After(now) && d.Before(next) {
				next = d
			}
		}
		if !oldest.IsZero() {
			at(oldest.Add(lim.CheckpointEvery))
			at(oldest.Add(lim.StopAge))
		}
		if !stoppedAt.IsZero() {
			at(stoppedAt.Add(lim.CancelAfter))
		}
		if !inflight && len(pending) > 0 {
			at(retryAfter)
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case c := <-got:
			reading = false
			if len(c.b) > 0 {
				pending = append(pending, c.b...)
				pieces = append(pieces, piece{len(c.b), time.Now()})
				l.e.tr("buf", len(pending))
			}
			if c.err != nil {
				eof = true
				if c.err != io.EOF {
					streamErr = c.err
				}
			}
		case res := <-commitRes:
			if exit, err := onCommit(res); exit {
				timer.Stop()
				return err
			}
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return context.Cause(ctx)
		}
		timer.Stop()
	}
}

func (l *Lease) drainAttempt(ctx context.Context, t *task, pending []byte) error {
	if err := l.Commit(ctx, func(tx pgx.Tx) error {
		running, err := taskRunning(ctx, tx, t.id)
		if err != nil || !running {
			return err // Stop won; never make the task runnable again.
		}
		if len(pending) > 0 {
			if _, err := tx.Exec(ctx, `INSERT INTO arclet_core.live(task_id, attempt_no, text) VALUES ($1,$2,$3)
				ON CONFLICT (task_id, attempt_no) DO UPDATE SET text = live.text || EXCLUDED.text`, t.id, t.attempt, string(pending)); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE arclet_core.attempt SET state='drained' WHERE task_id=$1 AND attempt_no=$2`, t.id, t.attempt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE arclet_core.task SET state='ready' WHERE id=$1`, t.id); err != nil {
			return err
		}
		return closeAborted(ctx, tx, t.id, t.attempt)
	}); err != nil {
		return err
	}
	l.e.tr("drained", len(pending))
	return nil
}

type commitDone struct {
	err error
	at  time.Time // worker timestamp at publication, not the DB commit time
}

// interruptSelf closes this runtime's own attempt as interrupted once storage
// accepts a commit again. Until then the task cannot be picked, so no retry
// can start.
func (l *Lease) interruptSelf(ctx context.Context, t *task) error {
	for {
		err := l.Commit(ctx, func(tx pgx.Tx) error { return closeInterrupted(ctx, tx, t.id, t.attempt) })
		if err == nil {
			l.e.tr("interrupted", 0)
			return nil
		}
		if errors.Is(err, ErrFenced) || ctx.Err() != nil {
			return errOr(ctx, err)
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

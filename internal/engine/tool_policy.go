package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/NevrLabs/arclet/internal/workspace"
	"github.com/jackc/pgx/v5"
)

const (
	ToolApproved = "approved"
	ToolDenied   = "denied"
	ToolAsk      = "ask"
	askOffer     = "ask:"
)

var toolRulePattern = regexp.MustCompile(`^([A-Za-z0-9_-]{1,64}|[A-Za-z0-9_-]{0,63}\*)$`)

type ToolRule struct{ Pattern, Decision string }

func ValidToolRulePattern(pattern string) bool { return toolRulePattern.MatchString(pattern) }

// SetSessionToolRule sets or, for an empty decision, removes a session rule.
func (e *Engine) SetSessionToolRule(ctx context.Context, session, pattern, decision string) error {
	if !ValidToolRulePattern(pattern) {
		return errors.New("invalid tool rule pattern")
	}
	if decision != "" && decision != ToolApproved && decision != ToolDenied && decision != ToolAsk {
		return errors.New("invalid tool rule decision")
	}
	return pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		// Serialize rule edits with the start/intent fence, not with tool I/O.
		if err := lockRow(ctx, tx, "NO KEY UPDATE", session); errors.Is(err, ErrNoSession) {
			return ErrSessionNotFound
		} else if err != nil {
			return err
		}
		if decision == "" {
			_, err := tx.Exec(ctx, `DELETE FROM arclet_core.session_tool_rule WHERE session_id=$1 AND pattern=$2`, session, pattern)
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO arclet_core.session_tool_rule(session_id,pattern,decision) VALUES ($1,$2,$3)
			ON CONFLICT (session_id,pattern) DO UPDATE SET decision=excluded.decision`, session, pattern, decision)
		return err
	})
}

func (e *Engine) SessionToolRules(ctx context.Context, session string) ([]ToolRule, error) {
	p, err := sessionToolRules(ctx, e.Pool, session)
	return p.rules, err
}

type sessionPolicy struct {
	mode  string
	rules []ToolRule
}

func sessionToolRules(ctx context.Context, db contextQuery, session string) (sessionPolicy, error) {
	var p sessionPolicy
	rows, err := db.Query(ctx, `SELECT s.approval_mode, coalesce(r.pattern,''), coalesce(r.decision,'') FROM arclet_core.session s
		LEFT JOIN arclet_core.session_tool_rule r ON r.session_id=s.id WHERE s.id=$1 ORDER BY r.pattern COLLATE "C"`, session)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var r ToolRule
		if err := rows.Scan(&p.mode, &r.Pattern, &r.Decision); err != nil {
			return p, err
		}
		if r.Pattern != "" {
			p.rules = append(p.rules, r)
		}
	}
	if err := rows.Err(); err != nil {
		return p, err
	}
	if p.mode == "" {
		return p, ErrSessionNotFound
	}
	return p, nil
}

func managedToolPolicy(name string) bool {
	// These tools retain their existing dedicated authority and effect paths.
	return !reservedToolName(name) && !workspace.IsWrite(name) && name != runTestsName
}

func matchingToolRule(rules []ToolRule, name string, tool Tool) *ToolRule {
	best := 0
	var match *ToolRule
	for i := range rules {
		rule := &rules[i]
		if rule.Pattern == name {
			return rule
		}
		if prefix, wildcard := strings.CutSuffix(rule.Pattern, "*"); wildcard && len(rule.Pattern) > best && strings.HasPrefix(name, prefix) {
			// B1: a wildcard never approves a persistent, unattended authority;
			// only an exact-named rule does. Wildcard ask and denied still apply.
			if tool.AlwaysAsk && rule.Decision == ToolApproved {
				continue
			}
			best, match = len(rule.Pattern), rule
		}
	}
	return match
}

func toolDecision(p sessionPolicy, name string, tool Tool, mcp bool) string {
	write := !mcp && workspace.IsWrite(name)
	if !write && !managedToolPolicy(name) {
		return ToolApproved
	}
	decision := ToolApproved
	if tool.AlwaysAsk {
		decision = ToolAsk
	}
	if write && p.mode != ApprovalAcceptEdits || name == shellName || mcp && tool.replay() == "unsafe" {
		decision = ToolAsk
	}
	if rule := matchingToolRule(p.rules, name, tool); rule != nil {
		return rule.Decision
	}
	return decision
}

func matchesToolOffer(offer, authority string) bool {
	// A bare authority is an approved offer; keep old approved checkpoints valid.
	return authority != "" && (offer == authority || offer == askOffer+authority)
}

const (
	toolCallFormat       = "tool-call/v1"
	toolArgsPreviewLimit = 768
)

// ToolCallReview is a display-only projection; the intent uses the full args.
type ToolCallReview struct {
	Tool        string `json:"tool"`
	ArgsPreview string `json:"args_preview"`
}

func (r ToolCallReview) Valid() bool {
	return ValidToolRulePattern(r.Tool) && !strings.HasSuffix(r.Tool, "*") && r.ArgsPreview != "" &&
		len(r.ArgsPreview) <= toolArgsPreviewLimit && strings.IndexFunc(r.ArgsPreview, unsafeReviewRune) < 0
}

type toolCallPlan struct {
	Format    string `json:"format"`
	Tool      string `json:"tool"`
	Authority string `json:"authority"`
	Args      string `json:"args_sha256"`
	Review    string `json:"review_sha256"`
}

func (p toolCallPlan) bind() string {
	return callDigest("arclet:tool-call/v1\x00" + string(mustJSON(p)))
}

func toolCallVariant(raw json.RawMessage) bool {
	var p toolCallPlan
	return json.Unmarshal(raw, &p) == nil && p.Format == toolCallFormat
}

func checkedToolCallReview(operation, review json.RawMessage) (p toolCallPlan, r ToolCallReview, ok bool) {
	if json.Unmarshal(operation, &p) != nil || p.Format != toolCallFormat || !managedToolPolicy(p.Tool) ||
		json.Unmarshal(review, &r) != nil || !r.Valid() || r.Tool != p.Tool ||
		!equalWriteJSON(operation, mustJSON(p)) || !equalWriteJSON(review, mustJSON(r)) || p.Review != callDigest(string(mustJSON(r))) {
		return p, r, false
	}
	for _, hash := range []string{strings.TrimPrefix(p.Authority, askOffer), p.Args} {
		if len(hash) != 64 || strings.Trim(hash, "0123456789abcdef") != "" {
			return p, r, false
		}
	}
	return p, r, true
}

func planToolCall(in toolInput) (toolCallPlan, ToolCallReview, string) {
	// The child input has already round-tripped through JSONB.
	var args bytes.Buffer
	if json.Compact(&args, in.Args) != nil {
		return toolCallPlan{}, ToolCallReview{}, "approval_operation_changed"
	}
	preview, complete := escapeReview(args.String(), toolArgsPreviewLimit)
	if !complete {
		if in.Tool == shellName {
			return toolCallPlan{}, ToolCallReview{}, "command not fully reviewable"
		}
		const truncated = "... [truncated]"
		preview, _ = escapeReview(args.String(), toolArgsPreviewLimit-len(truncated))
		preview += truncated
	}
	r := ToolCallReview{in.Tool, preview}
	if !r.Valid() {
		return toolCallPlan{}, ToolCallReview{}, "approval_operation_changed"
	}
	return toolCallPlan{toolCallFormat, in.Tool, in.Authority, callDigest(args.String()), callDigest(string(mustJSON(r)))}, r, ""
}

func toolCallWait(in toolInput) Outcome {
	plan, review, refusal := planToolCall(in)
	if refusal != "" {
		return writeError(refusal, false)
	}
	return Sleep(map[string]any{"approval_draft": map[string]any{"operation": plan, "review": review}}, approvalSignal, time.Time{}).Bound(plan.bind())
}

// Check the exact committed wait and wake receipt under the intent fence.
func (l *Lease) toolCallApproval(ctx context.Context, tx pgx.Tx, t *task, in toolInput) (string, error) {
	const changed = "approval_operation_changed"
	if !t.approvalWake() {
		return changed, nil
	}
	var cp approvalCheckpoint
	var deadline *time.Time
	var receipt bool
	err := tx.QueryRow(ctx, `SELECT t.wake_at, coalesce(t.wait_signal=$3 AND t.wait_result='signal' AND t.signal_value='"allow_once"'::jsonb, false)
		AND EXISTS (SELECT 1 FROM arclet_core.signal s WHERE s.task_id=t.id AND s.wait_id=t.phase AND s.name=t.wait_signal
		AND s.bind=t.wait_bind AND s.value=t.signal_value) FROM arclet_core.task t
		WHERE t.id=$1 AND t.phase=$2 AND t.state='running' AND t.checkpoint=$4::jsonb AND t.input=$5::jsonb`,
		t.id, t.phase, approvalSignal, t.cp, t.input).Scan(&deadline, &receipt)
	if errors.Is(err, pgx.ErrNoRows) {
		return changed, nil
	}
	if err != nil {
		return "", err
	}
	plan, _, refusal := planToolCall(in)
	if refusal != "" {
		return refusal, nil
	}
	if json.Unmarshal(t.cp, &cp) != nil || !equalWriteJSON(cp.Operation, mustJSON(plan)) ||
		committedApproval(t.cp, l.Session, *t.parent, t.id, t.phase, t.waitBind, deadline) == nil {
		return changed, nil
	}
	switch {
	case *t.waitResult == "timeout":
		return "approval_expired", nil
	case string(t.sigval) == `"reject_once"`:
		return "approval_denied", nil
	case string(t.sigval) == `"allow_once"` && receipt:
		return "", nil
	default:
		return changed, nil
	}
}

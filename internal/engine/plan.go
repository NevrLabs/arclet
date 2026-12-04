package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const (
	// PlanToolName is the one built-in whose accepted calls are the session plan.
	PlanToolName = "update_plan"
)

const (
	// PlanEntriesMax and PlanContentBytes bound one plan, as ACP renders it.
	PlanEntriesMax   = 50
	PlanContentBytes = 500
)

// PlanEntry is one ACP plan entry: the whole plan is replaced on every update.
type PlanEntry struct {
	Content  string `json:"content"`
	Status   string `json:"status"`
	Priority string `json:"priority"`
}

// PlanEntries strictly decodes the update_plan arguments: exact keys, 1..50
// entries, 1..500-byte content, and only the three ACP statuses and priorities.
// A missing priority is medium.
func PlanEntries(raw json.RawMessage) ([]PlanEntry, bool) {
	fields, ok := InputFields(raw)
	if !ok || len(fields) != 1 {
		return nil, false
	}
	var items []json.RawMessage
	if json.Unmarshal(fields["entries"], &items) != nil {
		return nil, false
	}
	entries := make([]PlanEntry, len(items))
	for i, item := range items {
		fields, ok := InputFields(item)
		if !ok {
			return nil, false
		}
		for name := range fields {
			switch name {
			case "content", "status", "priority":
			default:
				return nil, false
			}
		}
		entry := PlanEntry{Priority: "medium"}
		if !InputString(fields["content"], &entry.Content) {
			return nil, false
		}
		if !InputString(fields["status"], &entry.Status) {
			return nil, false
		}
		if priority, present := fields["priority"]; present {
			if !InputString(priority, &entry.Priority) {
				return nil, false
			}
		}
		entries[i] = entry
	}
	if !ValidPlan(entries) {
		return nil, false
	}
	return entries, true
}

// ValidPlan applies the same rules to already-decoded entries, so a route that
// forwards plan data never emits a status, priority or size ACP cannot render.
func ValidPlan(entries []PlanEntry) bool {
	if len(entries) < 1 || len(entries) > PlanEntriesMax {
		return false
	}
	for _, entry := range entries {
		if entry.Content == "" || len(entry.Content) > PlanContentBytes || !utf8.ValidString(entry.Content) ||
			strings.ContainsRune(entry.Content, 0) || !onePlanStatus(entry.Status) || !onePlanPriority(entry.Priority) {
			return false
		}
	}
	return true
}

func onePlanStatus(status string) bool {
	return status == "pending" || status == "in_progress" || status == "completed"
}

func onePlanPriority(priority string) bool {
	return priority == "high" || priority == "medium" || priority == "low"
}

// planAccepted reads the tool's own success envelope.
func planAccepted(result json.RawMessage) bool {
	fields, ok := InputFields(result)
	if !ok || len(fields) != 1 {
		return false
	}
	var accepted bool
	return json.Unmarshal(fields["ok"], &accepted) == nil && accepted
}

// SessionPlan reads the latest accepted plan in the session. Turn snapshots
// derive their plan from the tool children they already read.
func (e *Engine) SessionPlan(ctx context.Context, session string) ([]PlanEntry, error) {
	var raw []byte
	err := e.Pool.QueryRow(ctx, `SELECT input->'args' FROM arclet_core.task
		WHERE session_id=$1 AND parent_id IS NOT NULL AND kind='tool' AND state='done'
		AND input->>'tool'=$2 AND result->>'ok'='true'
		ORDER BY id DESC LIMIT 1`, session, PlanToolName).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries, ok := PlanEntries(raw)
	if !ok {
		return nil, nil // a ledger row this build cannot render is not a plan
	}
	return entries, nil
}

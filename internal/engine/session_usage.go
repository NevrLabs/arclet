package engine

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ContextUsage reports the estimate of the last dispatched request for the
// session and the budget it was measured against. Both come from the A6
// estimator (contextEstimate: one token per compact JSON byte plus framing),
// so they are an estimate, not a tokenizer count.
func (e *Engine) ContextUsage(ctx context.Context, session string) (used, size int, err error) {
	var policy json.RawMessage
	err = e.Pool.QueryRow(ctx, `SELECT coalesce(after_estimate,0), policy FROM arclet_core.context_event
		WHERE session_id=$1 AND disposition='context_used'
		ORDER BY root_task_id DESC, attempt_no DESC LIMIT 1`, session).Scan(&used, &policy)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	p := defaultContextPolicy()
	if json.Unmarshal(policy, &p) != nil || !p.valid() {
		p = defaultContextPolicy()
	}
	return used, p.Tokens, nil
}

// SessionToolCount counts the tools the session's next ordinary turn offers.
// The conditional memory and editor declarations depend on per-turn authority,
// so they are not counted.
func (e *Engine) SessionToolCount(ctx context.Context, session string) (int, error) {
	rules, err := e.SessionToolRules(ctx, session)
	if err != nil {
		return 0, err
	}
	decls, _ := e.toolDecls(false, rules)
	return len(decls), nil
}

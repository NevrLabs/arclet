package engine

import (
	"context"
)

// sessionUsage is the last dispatched projection of one session.
type sessionUsage struct{ used, size int }

// recordUsage keeps the estimate the A6 estimator measured for the dispatched
// root turn. It is an in-process meter: a restart forgets it until the
// session's next turn, and the value never gates dispatch.
func (e *Engine) recordUsage(session string, used, size int) {
	e.usageMu.Lock()
	defer e.usageMu.Unlock()
	if e.usage == nil {
		e.usage = make(map[string]sessionUsage)
	}
	e.usage[session] = sessionUsage{used, size}
}

// ContextUsage reports the estimate of the last dispatched request for the
// session and the budget it was measured against. Both come from the A6
// estimator (contextEstimate: one token per compact JSON byte plus framing),
// so they are an estimate, not a tokenizer count.
func (e *Engine) ContextUsage(session string) (used, size int) {
	e.usageMu.Lock()
	defer e.usageMu.Unlock()
	u := e.usage[session]
	return u.used, u.size
}

// SessionToolCount counts the tools the session's next ordinary turn offers.
// The conditional memory and editor declarations depend on per-turn authority,
// so they are not counted.
func (e *Engine) SessionToolCount(ctx context.Context, session string) (int, error) {
	rules, err := sessionToolRules(ctx, e.Pool, session)
	if err != nil {
		return 0, err
	}
	decls, _ := e.toolDecls(ctx, session, false, rules)
	return len(decls), nil
}

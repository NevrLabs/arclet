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

// SessionToolCount counts ordinary tool offers for the effective model choice
// read by the caller. Conditional memory and editor declarations are excluded.
func (e *Engine) SessionToolCount(ctx context.Context, session string, effective *ModelChoice) (int, error) {
	if effective != nil {
		target, err := e.ModelRegistry.Lookup(*effective)
		if err != nil || target.TextOnly {
			return 0, err
		}
	}
	rules, err := sessionToolRules(ctx, e.Pool, session)
	if err != nil {
		return 0, err
	}
	decls, _ := e.toolDecls(ctx, session, false, rules)
	return len(decls), nil
}

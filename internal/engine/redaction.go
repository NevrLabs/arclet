package engine

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/NevrLabs/arclet/internal/redact"
)

// BindRedaction validates the install before the gateway starts its workers.
// Requests get fresh snapshots, not the values seen at startup.
func (e *Engine) BindRedaction(ctx context.Context, key []byte) (func(), error) {
	if _, _, err := redact.Snapshot(ctx, e.Pool, key); err != nil {
		return nil, err
	}
	e.redactKey = slices.Clone(key)
	return func() { clear(e.redactKey) }, nil
}

func (e *Engine) projectModelRequest(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if e.redactKey == nil {
		return raw, nil // in-process embedders can leave it unbound; serve cannot
	}
	if len(raw) > redact.MaxRequest {
		return nil, redact.ErrUnavailable
	}
	matcher, _, err := redact.Snapshot(ctx, e.Pool, e.redactKey)
	if err != nil {
		return nil, err
	}
	return matcher.ProjectRequest(raw)
}

func (l *Lease) refuseRedaction(ctx context.Context, t *task) error {
	return l.finish(ctx, t, Done(map[string]string{"error": redact.Reason}), nil)
}

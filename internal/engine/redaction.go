package engine

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/NevrLabs/arclet/internal/redact"
	"github.com/NevrLabs/arclet/internal/secrets"
)

// BindRedaction validates the install before the gateway starts its workers.
// Requests get fresh snapshots, not the values seen at startup.
func (e *Engine) BindRedaction(ctx context.Context, key []byte) (func(), error) {
	if _, _, err := redact.Snapshot(ctx, e.Pool, key); err != nil {
		return nil, redact.ErrUnavailable
	}
	e.redactKey = slices.Clone(key)
	return func() {
		clear(e.redactKey)
		e.redactKey = nil
	}, nil
}

func (e *Engine) projectModelRequest(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if e.redactKey == nil || len(raw) > redact.MaxRequest {
		return nil, redact.ErrUnavailable
	}
	matcher, _, err := redact.Snapshot(ctx, e.Pool, e.redactKey)
	if err == secrets.ErrInventoryTransient && ctx.Err() == nil {
		matcher, _, err = redact.Snapshot(ctx, e.Pool, e.redactKey)
	}
	if err != nil {
		return nil, redact.ErrUnavailable
	}
	return matcher.ProjectRequest(raw)
}

func (l *Lease) refuseRedaction(ctx context.Context, t *task) error {
	return l.finish(ctx, t, Done(map[string]string{"error": redact.Reason}), nil)
}

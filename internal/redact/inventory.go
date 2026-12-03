package redact

import (
	"context"

	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Snapshot returns a matcher scoped to the current authenticated inventory and
// the number of short values that it cannot exact-match. No cache is retained.
func Snapshot(ctx context.Context, pool *pgxpool.Pool, key []byte) (*Matcher, int, error) {
	values, short, err := secrets.ReadInventory(ctx, pool, key)
	if err == secrets.ErrInventoryTransient {
		return nil, 0, err
	}
	if err != nil {
		return nil, 0, ErrUnavailable
	}
	return NewMatcher(values), short, nil
}

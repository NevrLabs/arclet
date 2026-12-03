package secrets

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
)

var errInventoryLimit = errors.New("secret inventory limit exceeded")

// Tests-only baseline adapter: authenticate real stored rows with the existing
// single-record reader and unsealer, without an inventory limit or short count.
func ReadInventory(ctx context.Context, pool *pgxpool.Pool, key []byte) ([]string, int, error) {
	rows, err := pool.Query(ctx, `SELECT name FROM arclet_core.secrets`)
	if err != nil {
		return nil, 0, err
	}
	var names, values []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, 0, err
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	for _, name := range names {
		r, err := readRecord(ctx, pool, name)
		if err != nil {
			return nil, 0, err
		}
		value, err := unseal(key, name, r.origin, r.sealed)
		if err != nil {
			return nil, 0, err
		}
		values = append(values, value)
	}
	return values, 0, nil
}

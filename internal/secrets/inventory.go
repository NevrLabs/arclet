package secrets

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/chacha20poly1305"
)

var errInventoryLimit = errors.New("secret inventory limit exceeded")

// ErrInventoryTransient is safe to report without exposing database details.
var ErrInventoryTransient = errors.New("secret inventory temporarily unavailable")

// ReadInventory authenticates one bounded snapshot, including legacy unbound
// records. Only eligible values are returned; shorter values are counted.
func ReadInventory(ctx context.Context, pool *pgxpool.Pool, key []byte) ([]string, int, error) {
	if pool == nil || len(key) != chacha20poly1305.KeySize {
		return nil, 0, errResolve
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var values []string
	short := 0
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '2s'`); err != nil {
			return err
		}
		// The aggregate only touches lengths and needs at most one overflow
		// row. Do not materialize any oversized row values on the client.
		rows, err := tx.Query(ctx, `WITH limits AS MATERIALIZED (
			SELECT count(*) <= 128 AND coalesce(sum(bytes), 0) <= 1048576 AS ok
			FROM (SELECT octet_length(name)::bigint + octet_length(sealed) +
				coalesce(octet_length(provider_origin), 0) AS bytes
				FROM arclet_core.secrets LIMIT 129) AS sizes
		)
		SELECT ok, name, sealed, provider_origin FROM limits
		LEFT JOIN arclet_core.secrets ON ok`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ok bool
			var name, origin *string
			var sealed []byte
			if rows.Scan(&ok, &name, &sealed, &origin) != nil {
				return errResolve
			}
			if !ok {
				return errInventoryLimit
			}
			if name == nil {
				continue // empty inventory
			}
			token, err := openToken(key, *name, origin, sealed)
			if err != nil {
				return errResolve
			}
			if len(token) < 8 {
				short++
			} else {
				values = append(values, string(token))
			}
			clear(token)
		}
		return rows.Err()
	})
	if err == errInventoryLimit || err == errResolve {
		return nil, 0, err
	}
	var pgErr *pgconn.PgError
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
		pgconn.Timeout(err) || pgconn.SafeToRetry(err) ||
		errors.As(err, &pgErr) && (pgErr.Code == "57014" || pgErr.Code == "55P03" || pgErr.Code == "57P01" || pgErr.Code == "57P03") {
		return nil, 0, ErrInventoryTransient
	}
	if err != nil || ctx.Err() != nil {
		return nil, 0, errResolve
	}
	return values, short, nil
}

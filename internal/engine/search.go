package engine

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	SearchDefaultLimit = 10
	SearchMaxLimit     = 20
	searchConfig       = `'pg_catalog.simple'::regconfig`
	searchQuery        = `websearch_to_tsquery(` + searchConfig + `, $1::text)`
)

var (
	ErrSearchTimeout      = errors.New("search timed out")
	errSearchNotIndexable = errors.New("search query needs an indexable term")
)

type SearchHit struct {
	Session, Request, Excerpt string
}

func ValidSearchQuery(query string) bool {
	return len(query) <= 256 && utf8.ValidString(query) &&
		!strings.ContainsRune(query, 0) && strings.TrimSpace(query) != ""
}

// These projections and partial predicates must match 0011_session_search.sql
// so PostgreSQL can use both GIN indexes for the match branches.
const nativeSearchText = `coalesce(left(CASE
      WHEN jsonb_typeof(input->'prompt') = 'string' THEN input->>'prompt'
      WHEN jsonb_typeof(input) = 'string' THEN input #>> '{}'
    END, 16384), '') ||
    coalesce(' ' || left(CASE
      WHEN state = 'done' AND jsonb_typeof(result->'text') = 'string' THEN result->>'text'
    END, 16384), '')`
const nativeSearchVector = `to_tsvector(` + searchConfig + `, ` + nativeSearchText + `)`
const archiveSearchVector = `to_tsvector(` + searchConfig + `, body)`
const searchOrder = `score DESC, sent_at DESC, source, session_id COLLATE "C", id DESC`

const searchSQL = `WITH hits AS MATERIALIZED (
    SELECT * FROM (
      SELECT t.session_id, s.request_id, t.id, 0 AS source,
        extract(epoch FROM t.created_at)::double precision AS sent_at,
        ts_rank_cd(` + nativeSearchVector + `, ` + searchQuery + `) AS score,
        ` + nativeSearchText + ` AS document
      FROM arclet_core.task t
      JOIN arclet_core.submission s ON s.task_id = t.id AND s.session_id = t.session_id
      WHERE parent_id IS NULL AND kind = 'turn' AND ($2::text = '' OR t.session_id = $2)
        AND ` + nativeSearchVector + ` @@ ` + searchQuery + `
      UNION ALL
      SELECT session_id, 'hermes:' || source_id, source_id, 1, sent_at,
        ts_rank_cd(` + archiveSearchVector + `, ` + searchQuery + `), body
      FROM arclet_core.hermes_message
      WHERE role IN ('user', 'assistant') AND strpos(E'\n' || body, E'\n[tool calls] ') = 0
        AND ($2::text = '' OR session_id = $2) AND ` + archiveSearchVector + ` @@ ` + searchQuery + `
    ) AS matches
    ORDER BY ` + searchOrder + ` LIMIT $3::int
)
SELECT session_id, request_id, ts_headline(` + searchConfig + `, document, ` + searchQuery + `,
  'MaxFragments=1, MinWords=8, MaxWords=24, ShortWord=0, StartSel="", StopSel=""')
FROM hits ORDER BY ` + searchOrder

// Schema inspection deliberately masks database errors for its other callers.
// Keep the underlying cause here so a catalog lock wait also reports a timeout.
type searchSchemaTx struct {
	pgx.Tx
	rowErr error
	rows   pgx.Rows
}

type searchSchemaRow struct {
	pgx.Row
	err *error
}

func (r searchSchemaRow) Scan(dest ...any) error {
	*r.err = r.Row.Scan(dest...)
	return *r.err
}

func (tx *searchSchemaTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return searchSchemaRow{tx.Tx.QueryRow(ctx, sql, args...), &tx.rowErr}
}

func (tx *searchSchemaTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := tx.Tx.Query(ctx, sql, args...)
	tx.rows, tx.rowErr = rows, err
	return rows, err
}

func searchStatementTimedOut(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "57014"
}

// SearchHistory reads only the bound install's committed history. Readiness,
// scope and matching use the same snapshot; there is no scope lock or adoption.
func SearchHistory(ctx context.Context, pool *pgxpool.Pool, home, query, session string, limit int) ([]SearchHit, error) {
	if !validSearchArgs(query, limit) {
		return nil, errors.New("invalid search query or limit")
	}
	scope, err := standingMemoryScope(home)
	if err != nil {
		return nil, err
	}
	return searchHistoryScoped(ctx, pool, scope, query, session, limit)
}

func validSearchArgs(query string, limit int) bool {
	return ValidSearchQuery(query) && limit >= 1 && limit <= SearchMaxLimit
}

// BindHistorySearch captures the install identity after BindStandingMemory.
func (e *Engine) BindHistorySearch(home string) (string, func(context.Context, string, int) ([]SearchHit, error), error) {
	unavailable := errors.New("session search unavailable")
	if e.standing == nil {
		return "", nil, unavailable
	}
	scope := e.standing.scope
	return scope, func(ctx context.Context, query string, limit int) ([]SearchHit, error) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if current, err := standingMemoryScope(home); err != nil || current != scope {
			return nil, unavailable
		}
		// No session filter: even the current turn's committed prompt may match.
		hits, err := searchHistoryScoped(ctx, e.Pool, scope, query, "", limit)
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, ErrSearchTimeout):
			return nil, ErrSearchTimeout
		case errors.Is(err, errSearchNotIndexable):
			return nil, errSearchNotIndexable
		case err != nil:
			return nil, unavailable
		}
		return hits, nil
	}, nil
}

// Both callers validate their arguments and derive scope from install identity.
func searchHistoryScoped(ctx context.Context, pool *pgxpool.Pool, scope, query, session string, limit int) ([]SearchHit, error) {
	var hits []SearchHit
	var readinessErr error
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '750ms'`); err != nil {
			return err
		}
		inspection := &searchSchemaTx{Tx: tx}
		state, err := inspectSchema(ctx, inspection)
		if err != nil {
			if searchStatementTimedOut(inspection.rowErr) || (inspection.rows != nil && searchStatementTimedOut(inspection.rows.Err())) {
				return ErrSearchTimeout
			}
			readinessErr = err
			return err
		}
		if !state.ledger || state.version != len(migrations) {
			readinessErr = errors.New("Arclet schema is not ready; run arclet migrate --plan, then arclet migrate (or arclet init for a new install)")
			return readinessErr
		}
		var bound bool
		err = tx.QueryRow(ctx, `SELECT scope = decode($1, 'hex') FROM arclet_core.standing_memory WHERE singleton`, scope).Scan(&bound)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !bound) {
			return errMemoryScope
		}
		if err != nil {
			return err
		}
		var indexable bool
		if err := tx.QueryRow(ctx, `SELECT numnode(q) > 0 AND querytree(q) <> 'T' FROM (SELECT `+searchQuery+` AS q) AS parsed`, query).Scan(&indexable); err != nil {
			return err
		}
		if !indexable {
			return errSearchNotIndexable
		}
		rows, err := tx.Query(ctx, searchSQL, pgx.QueryExecModeExec, query, session, limit)
		if err != nil {
			return err
		}
		hits, err = pgx.CollectRows(rows, pgx.RowToStructByPos[SearchHit])
		return err
	})
	if err != nil {
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, ErrSearchTimeout), searchStatementTimedOut(err):
			return nil, ErrSearchTimeout
		case readinessErr != nil, errors.Is(err, errMemoryScope), errors.Is(err, errSearchNotIndexable):
			return nil, err
		default:
			return nil, errors.New("cannot search Arclet history")
		}
	}
	for i := range hits {
		s := hits[i].Excerpt
		if len(s) > 512 {
			n := 512
			for !utf8.RuneStart(s[n]) {
				n--
			}
			hits[i].Excerpt = s[:n]
		}
	}
	return hits, nil
}

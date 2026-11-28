package engine

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

const hermesRequestPrefix = "hermes:"

// HermesMessageID returns the source ID of an archived request, or -1 if the
// request is not a canonical archive ID.
func HermesMessageID(request string) int64 {
	if raw, ok := strings.CutPrefix(request, hermesRequestPrefix); ok {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 && strconv.FormatInt(id, 10) == raw {
			return id
		}
	}
	return -1
}

const (
	turnPromptSQL = `left(coalesce(t.input->>'prompt', t.input #>> '{}'), 16384)`
	turnStateSQL  = `CASE WHEN t.result @> '{"cancelled":true}' THEN 'cancelled' ELSE t.state END`
	turnTextSQL   = `coalesce(left(t.result->>'text', 65536), '')`
)

// HistoryTurn is the recent or exact history projection of a native or archived turn.
type HistoryTurn struct {
	Request, Prompt, State, Text, Error string
}

// ReadHistory returns the exact request, or the 16 most recent turns in
// display order when request is empty. A miss is an empty result, not an error.
func (e *Engine) ReadHistory(ctx context.Context, session, request string) ([]HistoryTurn, error) {
	const nativeColumns = `s.request_id, ` + turnPromptSQL + ` AS prompt,
		` + turnStateSQL + ` AS state, ` + turnTextSQL + ` AS text, coalesce(t.result->>'error', '') AS error
		FROM arclet_core.submission s JOIN arclet_core.task t ON t.id=s.task_id`
	const archiveColumns = `'` + hermesRequestPrefix + `' || source_id, '', 'done', 'Hermes ' || role || ': ' || body, ''
		FROM arclet_core.hermes_message`
	var rows pgx.Rows
	var err error
	switch id := HermesMessageID(request); {
	case id > 0:
		rows, err = e.Pool.Query(ctx, `SELECT `+archiveColumns+` WHERE session_id=$1 AND source_id=$2`, session, id)
	case request != "":
		rows, err = e.Pool.Query(ctx, `SELECT `+nativeColumns+`
			WHERE s.session_id=$1 AND s.request_id=$2 AND t.kind IN ($3, $4)`, session, request, TurnKind, MemoryKind)
	default:
		rows, err = e.Pool.Query(ctx, `WITH native_turns AS (
		SELECT true AS native, t.id, `+nativeColumns+`
		WHERE s.session_id=$1 AND t.kind IN ($2, $3)
		ORDER BY t.id DESC LIMIT 16
	), archive AS (
		SELECT false, source_id, `+archiveColumns+` WHERE session_id=$1
		ORDER BY source_id DESC LIMIT 16
	)
	SELECT request_id, prompt, state, text, error FROM (
		SELECT * FROM native_turns UNION ALL SELECT * FROM archive
	) AS turns ORDER BY native DESC, id DESC LIMIT 16`, session, TurnKind, MemoryKind)
	}
	if err != nil {
		return nil, err
	}
	turns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (HistoryTurn, error) {
		var turn HistoryTurn
		return turn, row.Scan(&turn.Request, &turn.Prompt, &turn.State, &turn.Text, &turn.Error)
	})
	if request == "" {
		slices.Reverse(turns)
	}
	return turns, err
}

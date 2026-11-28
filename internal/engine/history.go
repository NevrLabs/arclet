package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// HistoryPageSize is the number of turns returned before a continuation.
const HistoryPageSize = 8

var (
	ErrHistorySnapshotOpen   = errors.New("open history snapshot")
	ErrHistorySnapshotVerify = errors.New("verify history snapshot")
	ErrHistorySnapshotCommit = errors.New("commit history snapshot")
)

// HistoryCursor is an exclusive archive/native key. Its zero value starts at
// the beginning. Revision is optional and only used for compacted reads.
type HistoryCursor struct {
	Native   bool
	ID       int64
	Revision *int64
}

type HistoryPageTurn struct {
	HistoryTurn
	Parts []InputPart
}

type HistoryPage struct {
	Turns    []HistoryPageTurn
	Next     HistoryCursor
	Revision *int64
	Summary  string
}

// ReadHistoryPage reads archive rows before native turns. Compacted pages
// verify their coverage and read uncovered turns in one committed snapshot.
func (e *Engine) ReadHistoryPage(ctx context.Context, session string, compacted bool, after HistoryCursor) (HistoryPage, error) {
	var exists bool
	if err := e.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.session WHERE id=$1)`, session).Scan(&exists); err != nil {
		return HistoryPage{}, err
	}
	if !exists {
		return HistoryPage{}, ErrSessionNotFound
	}
	page := HistoryPage{Turns: make([]HistoryPageTurn, 0, HistoryPageSize)}
	read := e.Pool.Query
	var tx pgx.Tx
	var archive, coveredNative []int64
	if compacted {
		readCtx, cancel := context.WithTimeout(ctx, e.Lim.TxTimeout)
		defer cancel()
		ctx = readCtx
		var err error
		tx, err = e.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return HistoryPage{}, fmt.Errorf("%w: %w", ErrHistorySnapshotOpen, err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		var revision int64
		revision, page.Summary, archive, coveredNative, err = ReadCompactedHistory(ctx, tx, session, after.Revision)
		if err != nil {
			return HistoryPage{}, fmt.Errorf("%w: %w", ErrHistorySnapshotVerify, err)
		}
		page.Revision = &revision
		if after.Revision != nil {
			page.Summary = ""
		}
		read = tx.Query
	}
	rows, err := read(ctx, `
		(SELECT false AS native, source_id AS id, '`+hermesRequestPrefix+`' || source_id, '', 'done', 'Hermes ' || role || ': ' || body, '', NULL::jsonb
		 FROM arclet_core.hermes_message WHERE session_id=$1 AND NOT $2::bool AND source_id>$3
		 AND NOT coalesce(source_id=ANY($7::bigint[]), false)
		 ORDER BY source_id LIMIT $6)
		UNION ALL
		(SELECT true, t.id, s.request_id, `+turnPromptSQL+`, `+turnStateSQL+`, `+turnTextSQL+`,
		        left(coalesce(t.result->>'error', ''), 65536), `+structuredTurnSQL+`
		 FROM arclet_core.task t JOIN arclet_core.submission s ON s.session_id=t.session_id AND s.task_id=t.id
		 WHERE t.session_id=$1 AND t.kind IN ($4, $5) AND t.id>CASE WHEN $2 THEN $3 ELSE 0 END
		 AND NOT coalesce(t.id=ANY($8::bigint[]), false)
		 ORDER BY t.id LIMIT $6)
		ORDER BY native, id LIMIT $6`, session, after.Native, after.ID, TurnKind, MemoryKind, HistoryPageSize+1, archive, coveredNative)
	if err != nil {
		return HistoryPage{}, err
	}
	var key, last HistoryCursor
	var t HistoryPageTurn
	var structured json.RawMessage
	_, err = pgx.ForEachRow(rows, []any{&key.Native, &key.ID, &t.Request, &t.Prompt, &t.State, &t.Text, &t.Error, &structured}, func() error {
		if len(page.Turns) == HistoryPageSize {
			page.Next = last
			page.Next.Revision = page.Revision
			return nil
		}
		last = key
		t.Parts = nil
		if structured != nil {
			parts, err := readInputParts(structured)
			if err != nil {
				return err
			}
			t.Prompt, t.Parts = "", parts
		}
		page.Turns = append(page.Turns, t)
		return nil
	})
	if err != nil {
		return HistoryPage{}, err
	}
	if tx != nil {
		if err := tx.Commit(ctx); err != nil {
			return HistoryPage{}, fmt.Errorf("%w: %w", ErrHistorySnapshotCommit, err)
		}
	}
	return page, nil
}

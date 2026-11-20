package importer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Apply imports one session per transaction. No executable records are written.
func (s *Snapshot) Apply(ctx context.Context, pool *pgxpool.Pool) (sessions, messages int64, err error) {
	var ready bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('arclet_core.hermes_message') IS NOT NULL`).Scan(&ready); err != nil || !ready {
		return 0, 0, errors.New("cannot access the Arclet import schema in PostgreSQL")
	}
	for _, source := range slices.Sorted(maps.Keys(s.sessions)) {
		r := s.sessions[source]
		id, parent := sessionID(source), ""
		if r.parent != "" {
			parent = sessionID(r.parent)
		}
		var addedSessions, addedMessages int64
		var collision bool
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `INSERT INTO arclet_core.session(id) VALUES ($1) ON CONFLICT DO NOTHING`, id)
			if err != nil {
				return err
			}
			addedSessions = tag.RowsAffected()
			var one int
			// Shares the admission lock: late archive additions must not change
			// the context of an already accepted turn, including on retry.
			if err := tx.QueryRow(ctx, `SELECT 1 FROM arclet_core.session WHERE id=$1 FOR NO KEY UPDATE`, id).Scan(&one); err != nil {
				return err
			}
			if addedSessions == 1 {
				if _, err := tx.Exec(ctx, `INSERT INTO arclet_core.hermes_session
					(session_id, source_id, title, parent_source_id, parent_session_id, started_at, ended_at, end_reason)
					VALUES ($1,$2,$3,nullif($4,''),nullif($5,''),$6,$7,$8)`, id, source, r.title, r.parent, parent, r.started, r.ended, r.endReason); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO arclet_core.lease(session_id) VALUES ($1)`, id); err != nil {
					return err
				}
			} else {
				var sourceID string
				err := tx.QueryRow(ctx, `SELECT source_id FROM arclet_core.hermes_session WHERE session_id=$1`, id).Scan(&sourceID)
				if errors.Is(err, pgx.ErrNoRows) || (err == nil && sourceID != source) {
					collision = true
					return errors.New("session ID collision")
				}
				if err != nil {
					return err
				}
			}
			for batch := range slices.Chunk(r.messages, 128) {
				data, err := json.Marshal(batch)
				if err != nil {
					return err
				}
				tag, err := tx.Exec(ctx, `INSERT INTO arclet_core.hermes_message(session_id, source_id, role, body, sent_at, replay)
					SELECT $1, source_id, role, text, "timestamp", replay AND NOT EXISTS
						(SELECT 1 FROM arclet_core.submission WHERE session_id=$1)
					FROM jsonb_to_recordset($2::jsonb) AS m(source_id bigint, role text, text text, "timestamp" float8, replay bool)
					ON CONFLICT DO NOTHING`, id, data)
				if err != nil {
					return err
				}
				addedMessages += tag.RowsAffected()
			}
			return nil
		})
		if err != nil {
			if collision {
				return sessions, messages, errors.New("Hermes destination ID is already used by an unrelated session")
			}
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) {
				return sessions, messages, fmt.Errorf("cannot commit Hermes session to PostgreSQL (SQLSTATE %s); rerun the same import to reconcile", pgErr.Code)
			}
			return sessions, messages, errors.New("cannot commit Hermes session to PostgreSQL (connection or transaction failure); rerun the same import to reconcile")
		}
		sessions += addedSessions
		messages += addedMessages
	}
	return sessions, messages, nil
}

package engine

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNoAlertDestination         = errors.New("alert destination not found")
	ErrInvalidAlertDestination    = errors.New("invalid alert destination")
	ErrAlertDestinationExists     = errors.New("alert destination already exists")
	ErrAlertDestinationInUse      = errors.New("alert destination has receipts or attached schedules")
	ErrAlertAnchorExists          = errors.New("alert anchor session already exists")
	ErrAlertDestinationEnableUse  = errors.New("another alert destination is already enabled")
	ErrNoAlertReceipt             = errors.New("alert receipt not found")
	ErrAlertResendInvalid         = errors.New("only a failed alert receipt can be resent")
	ErrAlertPayloadInvalid        = errors.New("payload_invalid alert receipts cannot be resent")
	ErrAlertAlreadyResent         = errors.New("alert receipt was already resent")
	errAlertStore                 = errors.New("alert destination store unavailable")
)

type AlertDestinationInput struct {
	Name           string
	BotID          string
	TenantID       string
	ConversationID string
	ServiceURL     string
	PeerID         string
	SecretName     string
}

type AlertDestination struct {
	ID             int64
	Name           string
	BotID          string
	TenantID       string
	ConversationID string
	ServiceURL     string
	PeerID         string
	SecretName     string
	SessionID      string
	Enabled        bool
}

func validAlertName(name string) bool {
	if len(name) < 1 || len(name) > 64 {
		return false
	}
	return strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") == ""
}

func validAlertInput(input AlertDestinationInput) bool {
	return validAlertName(input.Name) && input.BotID != "" && input.TenantID != "" && input.ConversationID != "" &&
		input.ServiceURL != "" && input.PeerID != "" && input.PeerID != "*" && input.SecretName != "" &&
		!strings.ContainsRune(input.BotID, 0) && !strings.ContainsRune(input.TenantID, 0) &&
		!strings.ContainsRune(input.ConversationID, 0) && !strings.ContainsRune(input.ServiceURL, 0) &&
		!strings.ContainsRune(input.PeerID, 0) && !strings.ContainsRune(input.SecretName, 0)
}

func pgUnique(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func pgCheck(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514"
}

func scanAlertDestination(row pgx.Row) (AlertDestination, error) {
	var destination AlertDestination
	err := row.Scan(&destination.ID, &destination.Name, &destination.BotID, &destination.TenantID,
		&destination.ConversationID, &destination.ServiceURL, &destination.PeerID, &destination.SecretName,
		&destination.SessionID, &destination.Enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return AlertDestination{}, ErrNoAlertDestination
	}
	if err != nil {
		return AlertDestination{}, errAlertStore
	}
	return destination, nil
}

const alertDestinationColumns = `id, name, bot_id, tenant_id, conversation_id, service_url, peer_id, secret_name, session_id, enabled`

func (e *Engine) AddAlertDestination(ctx context.Context, input AlertDestinationInput) (int64, error) {
	if e == nil || e.Pool == nil {
		return 0, errAlertStore
	}
	if !validAlertInput(input) {
		return 0, ErrInvalidAlertDestination
	}
	var id int64
	err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		inserted, err := insertSession(ctx, tx, "alert-"+input.Name, nil, nil)
		if err != nil {
			return errAlertStore
		}
		if !inserted {
			return ErrAlertAnchorExists
		}
		err = tx.QueryRow(ctx, `INSERT INTO arclet_core.delivery_destination
			(name, channel, bot_id, tenant_id, conversation_id, service_url, peer_id, secret_name, session_id, enabled)
			VALUES ($1, 'teams', $2, $3, $4, $5, $6, $7, $8, false) RETURNING id`,
			input.Name, input.BotID, input.TenantID, input.ConversationID, input.ServiceURL, input.PeerID,
			input.SecretName, "alert-"+input.Name).Scan(&id)
		switch {
		case pgUnique(err):
			return ErrAlertDestinationExists
		case pgCheck(err):
			return ErrInvalidAlertDestination
		case err != nil:
			return errAlertStore
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (e *Engine) AlertDestinationByName(ctx context.Context, name string) (AlertDestination, error) {
	if e == nil || e.Pool == nil || !validAlertName(name) {
		return AlertDestination{}, ErrNoAlertDestination
	}
	return scanAlertDestination(e.Pool.QueryRow(ctx, `SELECT `+alertDestinationColumns+`
		FROM arclet_core.delivery_destination WHERE name=$1`, name))
}

func LookupAlertDestination(ctx context.Context, pool *pgxpool.Pool, botID, conversationID string) (AlertDestination, error) {
	if pool == nil {
		return AlertDestination{}, errAlertStore
	}
	return scanAlertDestination(pool.QueryRow(ctx, `SELECT `+alertDestinationColumns+`
		FROM arclet_core.delivery_destination WHERE bot_id=$1 AND conversation_id=$2`, botID, conversationID))
}

func exactlyOne(tag pgconn.CommandTag, err error, missing, store error) error {
	if pgUnique(err) {
		return ErrAlertDestinationEnableUse
	}
	if err != nil {
		return store
	}
	if tag.RowsAffected() != 1 {
		return missing
	}
	return nil
}

func (e *Engine) SetAlertDestinationEnabled(ctx context.Context, name string, enabled bool) error {
	if e == nil || e.Pool == nil {
		return errAlertStore
	}
	if !validAlertName(name) {
		return ErrNoAlertDestination
	}
	tag, err := e.Pool.Exec(ctx, `UPDATE arclet_core.delivery_destination SET enabled=$2 WHERE name=$1`, name, enabled)
	return exactlyOne(tag, err, ErrNoAlertDestination, errAlertStore)
}

func (e *Engine) RemoveAlertDestination(ctx context.Context, name string) error {
	if e == nil || e.Pool == nil {
		return errAlertStore
	}
	if !validAlertName(name) {
		return ErrNoAlertDestination
	}
	return pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		var id int64
		var session string
		err := tx.QueryRow(ctx, `SELECT id, session_id FROM arclet_core.delivery_destination WHERE name=$1 FOR UPDATE`, name).Scan(&id, &session)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoAlertDestination
		}
		if err != nil {
			return errAlertStore
		}
		var receipts, schedules int
		if err := tx.QueryRow(ctx, `SELECT
			(SELECT count(*)::int FROM arclet_core.delivery_receipt WHERE destination_id=$1),
			(SELECT count(*)::int FROM arclet_core.schedule WHERE destination_id=$1)`, id).Scan(&receipts, &schedules); err != nil {
			return errAlertStore
		}
		if receipts != 0 || schedules != 0 {
			return ErrAlertDestinationInUse
		}
		for _, statement := range []struct {
			sql  string
			args []any
		}{
			{`DELETE FROM arclet_core.delivery_destination WHERE id=$1`, []any{id}},
			{`DELETE FROM arclet_core.lease WHERE session_id=$1`, []any{session}},
			{`DELETE FROM arclet_core.session WHERE id=$1`, []any{session}},
		} {
			tag, err := tx.Exec(ctx, statement.sql, statement.args...)
			if err != nil {
				return errAlertStore
			}
			if tag.RowsAffected() != 1 {
				return errAlertStore
			}
		}
		return nil
	})
}

func (e *Engine) AttachScheduleAlert(ctx context.Context, scheduleID int64, name string) error {
	if e == nil || e.Pool == nil {
		return errAlertStore
	}
	destination, err := e.AlertDestinationByName(ctx, name)
	if err != nil {
		return err
	}
	tag, err := e.Pool.Exec(ctx, `UPDATE arclet_core.schedule SET destination_id=$2 WHERE id=$1`, scheduleID, destination.ID)
	if err != nil {
		return errAlertStore
	}
	if tag.RowsAffected() != 1 {
		return ErrNoSchedule
	}
	return nil
}

func (e *Engine) DetachScheduleAlert(ctx context.Context, scheduleID int64) error {
	if e == nil || e.Pool == nil {
		return errAlertStore
	}
	tag, err := e.Pool.Exec(ctx, `UPDATE arclet_core.schedule SET destination_id=NULL WHERE id=$1`, scheduleID)
	if err != nil {
		return errAlertStore
	}
	if tag.RowsAffected() != 1 {
		return ErrNoSchedule
	}
	return nil
}

func (e *Engine) QueueAlertTest(ctx context.Context, name, nonce string) (int64, bool, error) {
	if e == nil || e.Pool == nil {
		return 0, false, errAlertStore
	}
	if !validAlertName(nonce) {
		return 0, false, ErrInvalidAlertDestination
	}
	destination, err := e.AlertDestinationByName(ctx, name)
	if err != nil {
		return 0, false, err
	}
	var id int64
	err = e.Pool.QueryRow(ctx, `INSERT INTO arclet_core.delivery_receipt(origin, destination_id, op_key, deadline)
		VALUES ('operator', $1, jsonb_build_array('operator', $1::bigint, $2::text)::text, statement_timestamp() + interval '15 minutes')
		ON CONFLICT (op_key) DO NOTHING RETURNING id`, destination.ID, nonce).Scan(&id)
	if err == nil {
		return id, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, errAlertStore
	}
	err = e.Pool.QueryRow(ctx, `SELECT id FROM arclet_core.delivery_receipt
		WHERE op_key=jsonb_build_array('operator', $1::bigint, $2::text)::text`, destination.ID, nonce).Scan(&id)
	if err != nil {
		return 0, false, errAlertStore
	}
	return id, false, nil
}

func (e *Engine) ResendAlert(ctx context.Context, receiptID int64) (int64, error) {
	if e == nil || e.Pool == nil {
		return 0, errAlertStore
	}
	var id int64
	err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		var state string
		var reason *string
		err := tx.QueryRow(ctx, `SELECT state, reason FROM arclet_core.delivery_receipt
			WHERE id=$1 AND origin<>'inbound' FOR UPDATE`, receiptID).Scan(&state, &reason)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoAlertReceipt
		}
		if err != nil {
			return errAlertStore
		}
		if state != "failed" {
			return ErrAlertResendInvalid
		}
		if reason != nil && *reason == "payload_invalid" {
			return ErrAlertPayloadInvalid
		}
		err = tx.QueryRow(ctx, `INSERT INTO arclet_core.delivery_receipt(origin, root_task_id, answer_entry_id, destination_id, op_key, deadline)
			SELECT 'operator', root_task_id, answer_entry_id, destination_id, jsonb_build_array('resend', id)::text,
				statement_timestamp() + interval '15 minutes'
			FROM arclet_core.delivery_receipt WHERE id=$1
			ON CONFLICT (op_key) DO NOTHING RETURNING id`, receiptID).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAlertAlreadyResent
		}
		if err != nil {
			return errAlertStore
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func logAlertCreate(receipt, destination int64, result MessageCreateResult, err error) {
	class := "uncertain"
	switch {
	case err != nil:
		class = "error"
	case result.NoCreate && result.RetryAfter > 0:
		class = "no-create-retry"
	case result.NoCreate:
		class = "no-create-refused"
	case result.Message.ID != "":
		class = "accepted"
	}
	log.Printf("teams_alert event=create receipt=%d destination=%d status_class=%s", receipt, destination, class)
}

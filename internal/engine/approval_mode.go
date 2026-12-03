package engine

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

const (
	ApprovalAsk         = "ask"
	ApprovalAcceptEdits = "accept-edits"
)

var ErrApprovalModeBusy = errors.New("approval mode is busy; retry after the turn")

func ValidApprovalMode(mode string) bool { return mode == ApprovalAsk || mode == ApprovalAcceptEdits }

func sessionApprovalMode(ctx context.Context, db contextQuery, session string) (string, error) {
	var mode string
	err := db.QueryRow(ctx, `SELECT approval_mode FROM arclet_core.session WHERE id=$1`, session).Scan(&mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrSessionNotFound
	}
	return mode, err
}

func (e *Engine) SessionApprovalMode(ctx context.Context, session string) (string, error) {
	return sessionApprovalMode(ctx, e.Pool, session)
}

func (e *Engine) SetSessionApprovalMode(ctx context.Context, session, mode string) (string, error) {
	if !ValidApprovalMode(mode) {
		return "", errors.New("invalid approval mode")
	}
	var committed string
	err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		// Lease before admission: serialize with both task transitions and new turns.
		if err := lockRow(ctx, tx, "NO KEY UPDATE", session); errors.Is(err, ErrNoSession) {
			return ErrSessionNotFound
		} else if err != nil {
			return err
		}
		if err := lockSessionAdmission(ctx, tx, session); err != nil {
			return err
		}
		var err error
		committed, err = sessionApprovalMode(ctx, tx, session)
		if err != nil || committed == mode {
			return err
		}
		var busy bool
		err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.task t
			JOIN arclet_core.submission s ON s.session_id=t.session_id AND s.task_id=t.id
			WHERE t.session_id=$1 AND t.parent_id IS NULL AND t.kind=$2
			AND t.state IN ('ready','running','sleeping','waiting'))`, session, TurnKind).Scan(&busy)
		if err != nil {
			return err
		}
		if busy {
			return ErrApprovalModeBusy
		}
		return tx.QueryRow(ctx, `UPDATE arclet_core.session SET approval_mode=$2 WHERE id=$1 RETURNING approval_mode`, session, mode).Scan(&committed)
	})
	if err != nil {
		return "", err
	}
	return committed, nil
}

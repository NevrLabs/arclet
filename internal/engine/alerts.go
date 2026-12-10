package engine

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNoAlertDestination         = errors.New("alert destination not found")
	ErrAlertDestinationExists     = errors.New("alert destination already exists")
	ErrAlertDestinationInUse      = errors.New("alert destination has receipts or attached schedules")
	ErrAlertAnchorExists          = errors.New("alert anchor session already exists")
	ErrAlertDestinationEnableUse  = errors.New("another alert destination is already enabled")
	ErrNoAlertReceipt             = errors.New("alert receipt not found")
	ErrAlertResendInvalid         = errors.New("only a failed alert receipt can be resent")
	ErrAlertPayloadInvalid        = errors.New("payload_invalid alert receipts cannot be resent")
	ErrAlertAlreadyResent         = errors.New("alert receipt was already resent")
	errAlertsNotImplemented       = errors.New("alerts not implemented")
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

func (e *Engine) AddAlertDestination(context.Context, AlertDestinationInput) (int64, error) {
	return 0, errAlertsNotImplemented
}

func (e *Engine) AlertDestinationByName(context.Context, string) (AlertDestination, error) {
	return AlertDestination{}, errAlertsNotImplemented
}

func LookupAlertDestination(context.Context, *pgxpool.Pool, string, string) (AlertDestination, error) {
	return AlertDestination{}, errAlertsNotImplemented
}

func (e *Engine) SetAlertDestinationEnabled(context.Context, string, bool) error {
	return errAlertsNotImplemented
}

func (e *Engine) RemoveAlertDestination(context.Context, string) error {
	return errAlertsNotImplemented
}

func (e *Engine) AttachScheduleAlert(context.Context, int64, string) error {
	return errAlertsNotImplemented
}

func (e *Engine) DetachScheduleAlert(context.Context, int64) error {
	return errAlertsNotImplemented
}

func (e *Engine) QueueAlertTest(context.Context, string, string) (int64, bool, error) {
	return 0, false, errAlertsNotImplemented
}

func (e *Engine) ResendAlert(context.Context, int64) (int64, error) {
	return 0, errAlertsNotImplemented
}

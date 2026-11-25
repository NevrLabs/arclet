package engine

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ModelChoice names a literal model in a named provider's catalog.
type ModelChoice struct{ ProviderID, ModelID string }

// ModelRegistry is immutable while the engine is serving. Lookup returns
// operator-validated routing metadata without opening a provider connection.
type ModelRegistry interface {
	Default() ModelChoice
	Lookup(ModelChoice) (ModelTarget, error)
}

type ModelTarget struct {
	Wire, Origin  string
	ContextTokens int
	Opener        Model
}

var (
	ErrUnknownProvider        = errors.New("Unknown provider")
	ErrUnknownModel           = errors.New("Unknown model for provider")
	ErrPinnedModelUnavailable = errors.New("pinned_model_unavailable")
	errModelRegistryDisabled  = errors.New("model registry unavailable")
)

// SetSessionModel commits a validated selection for future admissions only.
func (e *Engine) SetSessionModel(ctx context.Context, session string, choice ModelChoice) error {
	return e.writeSessionModel(ctx, session, &choice)
}

// ResetSessionModel makes future admissions inherit the registry default.
func (e *Engine) ResetSessionModel(ctx context.Context, session string) error {
	return e.writeSessionModel(ctx, session, nil)
}

func (e *Engine) writeSessionModel(ctx context.Context, session string, choice *ModelChoice) error {
	if e.ModelRegistry == nil {
		return errModelRegistryDisabled
	}
	return pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		if choice != nil {
			if err := createSession(ctx, tx, session); err != nil {
				return err
			}
		}
		if err := lockSessionAdmission(ctx, tx, session); err != nil {
			return err
		}
		if choice == nil {
			if _, err := e.ModelRegistry.Lookup(e.ModelRegistry.Default()); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `DELETE FROM arclet_core.session_model WHERE session_id=$1`, session)
			return err
		}
		if _, err := e.ModelRegistry.Lookup(*choice); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO arclet_core.session_model(session_id,provider_id,model_id) VALUES ($1,$2,$3)
			ON CONFLICT (session_id) DO UPDATE SET provider_id=excluded.provider_id,model_id=excluded.model_id`,
			session, choice.ProviderID, choice.ModelID)
		return err
	})
}

type modelSelection struct {
	Version    int    `json:"version"`
	ProviderID string `json:"provider_id"`
	ModelID    string `json:"model_id"`
	Wire       string `json:"wire"`
	Origin     string `json:"origin"`
}

// Call only for a fresh turn, under the session admission lock.
func (e *Engine) freezeSessionModel(ctx context.Context, tx pgx.Tx, session string) (*modelSelection, int, error) {
	var choice ModelChoice
	err := tx.QueryRow(ctx, `SELECT provider_id, model_id FROM arclet_core.session_model WHERE session_id=$1`, session).
		Scan(&choice.ProviderID, &choice.ModelID)
	if errors.Is(err, pgx.ErrNoRows) {
		choice = e.ModelRegistry.Default()
	} else if err != nil {
		return nil, 0, err
	}
	target, err := e.ModelRegistry.Lookup(choice)
	if err != nil {
		return nil, 0, err
	}
	if target.Opener == nil || target.Wire == "" || target.Origin == "" || target.ContextTokens < MinContextTokens || target.ContextTokens > MaxContextTokens {
		return nil, 0, errModelRegistryDisabled
	}
	return &modelSelection{1, choice.ProviderID, choice.ModelID, target.Wire, target.Origin}, target.ContextTokens, nil
}

// turnModel resolves only the root's durable pin, never the session setting.
// A pinned turn cannot silently fall back even if named routing is disabled.
func (e *Engine) turnModel(input json.RawMessage) (Model, error) {
	var root map[string]json.RawMessage
	_ = json.Unmarshal(input, &root) // historical turns may be plain JSON strings
	raw := root["model_selection"]
	if raw == nil && e.ModelRegistry == nil {
		return e.Model, nil
	}
	fields, ok := InputFields(raw)
	var pin modelSelection
	if e.ModelRegistry == nil || !ok || len(fields) != 5 || json.Unmarshal(fields["version"], &pin.Version) != nil || pin.Version != 1 ||
		!InputString(fields["provider_id"], &pin.ProviderID) || pin.ProviderID == "" ||
		!InputString(fields["model_id"], &pin.ModelID) || pin.ModelID == "" ||
		!InputString(fields["wire"], &pin.Wire) || pin.Wire == "" || !InputString(fields["origin"], &pin.Origin) || pin.Origin == "" {
		return nil, ErrPinnedModelUnavailable
	}
	target, err := e.ModelRegistry.Lookup(ModelChoice{pin.ProviderID, pin.ModelID})
	if err != nil || target.Opener == nil || target.Wire != pin.Wire || target.Origin != pin.Origin {
		return nil, ErrPinnedModelUnavailable
	}
	return target.Opener, nil
}

// Named models are text-only until the registry carries per-model profiles.
// Never reuse a legacy route's attachment authority for a named model.
func (e *Engine) turnInputProfile() *InputProfile {
	if e.ModelRegistry != nil {
		return nil
	}
	return e.InputProfile
}

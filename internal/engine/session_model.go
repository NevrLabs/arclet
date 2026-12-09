package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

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
	TextOnly      bool // This target cannot accept tool declarations or tool calls.
	Reasoning     *ReasoningSpec
}

// ReasoningSpec is the operator-declared effort vocabulary and output cap for
// one qualified chat model.
type ReasoningSpec struct {
	Efforts             []string
	MaxCompletionTokens int
}

var (
	ErrSessionNotFound        = errors.New("session not found")
	ErrUnknownProvider        = errors.New("Unknown provider")
	ErrUnknownModel           = errors.New("Unknown model for provider")
	ErrPinnedModelUnavailable = errors.New("pinned_model_unavailable")
	ErrReasoningUnsupported   = errors.New("Reasoning effort is not supported by the selected model")
	errModelRegistryDisabled  = errors.New("model registry unavailable")
)

// SessionModel reads the committed setting without creating a session. A saved
// choice with no effective choice is no longer in the startup catalog.
func (e *Engine) SessionModel(ctx context.Context, session string) (saved, effective *ModelChoice, reasoningEffort string, err error) {
	if e.ModelRegistry == nil {
		return nil, nil, "", errModelRegistryDisabled
	}
	var provider, model, effort *string
	err = e.Pool.QueryRow(ctx, `SELECT m.provider_id, m.model_id, r.effort FROM arclet_core.session s
		LEFT JOIN arclet_core.session_model m ON m.session_id=s.id
		LEFT JOIN arclet_core.session_reasoning r ON r.session_id=s.id WHERE s.id=$1`, session).Scan(&provider, &model, &effort)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, "", ErrSessionNotFound
	}
	if err != nil {
		return nil, nil, "", err
	}
	if effort != nil {
		reasoningEffort = *effort
	}
	if provider == nil {
		choice := e.ModelRegistry.Default()
		return nil, &choice, reasoningEffort, nil
	}
	choice := ModelChoice{*provider, *model}
	if _, err := e.ModelRegistry.Lookup(choice); err != nil {
		if errors.Is(err, ErrUnknownProvider) || errors.Is(err, ErrUnknownModel) {
			return &choice, nil, reasoningEffort, nil
		}
		return nil, nil, "", err
	}
	return &choice, &choice, reasoningEffort, nil
}

// CheckNamedModelDrain is a read-only preflight for an offline switch to named
// routing. Children use their root's pin; trusted low-level model tasks have no
// named route. Still allow structurally valid retired pins to fail at runtime.
func (e *Engine) CheckNamedModelDrain(ctx context.Context) error {
	rows, err := e.Pool.Query(ctx, `SELECT CASE WHEN t.kind=$1 THEN t.input->'model_selection'
		WHEN t.kind=$2 THEN root.input->'model_selection' END
		FROM arclet_core.task t LEFT JOIN arclet_core.task root ON root.id=t.parent_id
			AND root.session_id=t.session_id AND root.kind=$1 AND root.parent_id IS NULL
		WHERE t.kind IN ($1,$2,'model') AND t.state NOT IN ('done','faulted')`, TurnKind, compactKind)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var raw json.RawMessage
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		if _, ok := parseModelSelection(raw); !ok {
			return ErrPinnedModelUnavailable
		}
	}
	return rows.Err()
}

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
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrSessionNotFound
			}
			return err
		}
		var previous *ModelChoice
		var provider, model string
		err := tx.QueryRow(ctx, `SELECT provider_id, model_id FROM arclet_core.session_model WHERE session_id=$1`, session).Scan(&provider, &model)
		switch {
		case err == nil:
			previous = &ModelChoice{ProviderID: provider, ModelID: model}
		case errors.Is(err, pgx.ErrNoRows):
		default:
			return err
		}
		if choice == nil {
			if _, err := e.ModelRegistry.Lookup(e.ModelRegistry.Default()); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM arclet_core.session_model WHERE session_id=$1`, session); err != nil {
				return err
			}
		} else {
			if _, err := e.ModelRegistry.Lookup(*choice); err != nil {
				return err
			}
			if err := putSessionModel(ctx, tx, session, *choice); err != nil {
				return err
			}
		}
		if SessionModelSelectorChanged(previous, choice) {
			_, err := tx.Exec(ctx, `DELETE FROM arclet_core.session_reasoning WHERE session_id=$1`, session)
			return err
		}
		return nil
	})
}

// SessionModelSelectorChanged reports whether a model write changes the saved
// selector value (11-D). It is the single authority for the reset rule; the
// cmd/arclet view synthesis must use it too, so the DB reset and the reported
// reset can never disagree.
func SessionModelSelectorChanged(previous, next *ModelChoice) bool {
	if previous == nil || next == nil {
		return previous != next
	}
	return *previous != *next
}

// SetSessionReasoning commits an effort for future admissions only. The value
// "default" is a pure clear: it never consults the catalog, so it also works
// after qualification or the effective model itself has been withdrawn.
func (e *Engine) SetSessionReasoning(ctx context.Context, session, effort string) error {
	if e.ModelRegistry == nil {
		return errModelRegistryDisabled
	}
	return pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		if effort == "default" {
			// Pure clear: a session that has never existed has nothing to
			// clear, so ErrNoRows is success, not an error (11-D recovery).
			if err := lockSessionAdmission(ctx, tx, session); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				return err
			}
			_, err := tx.Exec(ctx, `DELETE FROM arclet_core.session_reasoning WHERE session_id=$1`, session)
			return err
		}
		if err := createSession(ctx, tx, session); err != nil {
			return err
		}
		if err := lockSessionAdmission(ctx, tx, session); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrSessionNotFound
			}
			return err
		}
		var choice ModelChoice
		err := tx.QueryRow(ctx, `SELECT provider_id, model_id FROM arclet_core.session_model WHERE session_id=$1`, session).
			Scan(&choice.ProviderID, &choice.ModelID)
		if errors.Is(err, pgx.ErrNoRows) {
			choice = e.ModelRegistry.Default()
		} else if err != nil {
			return err
		}
		target, err := e.ModelRegistry.Lookup(choice)
		if err != nil || target.Reasoning == nil || !slices.Contains(target.Reasoning.Efforts, effort) {
			return ErrReasoningUnsupported
		}
		_, err = tx.Exec(ctx, `INSERT INTO arclet_core.session_reasoning(session_id,effort) VALUES ($1,$2)
			ON CONFLICT (session_id) DO UPDATE SET effort=excluded.effort`, session, effort)
		return err
	})
}

func putSessionModel(ctx context.Context, tx pgx.Tx, session string, choice ModelChoice) error {
	_, err := tx.Exec(ctx, `INSERT INTO arclet_core.session_model(session_id,provider_id,model_id) VALUES ($1,$2,$3)
		ON CONFLICT (session_id) DO UPDATE SET provider_id=excluded.provider_id,model_id=excluded.model_id`,
		session, choice.ProviderID, choice.ModelID)
	return err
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
func (e *Engine) turnModel(input json.RawMessage) (ModelTarget, error) {
	var root map[string]json.RawMessage
	_ = json.Unmarshal(input, &root) // historical turns may be plain JSON strings
	raw := root["model_selection"]
	if raw == nil && e.ModelRegistry == nil {
		return ModelTarget{Opener: e.Model}, nil
	}
	pin, ok := parseModelSelection(raw)
	if e.ModelRegistry == nil || !ok {
		return ModelTarget{}, ErrPinnedModelUnavailable
	}
	target, err := e.ModelRegistry.Lookup(ModelChoice{pin.ProviderID, pin.ModelID})
	if err != nil || target.Opener == nil || target.Wire != pin.Wire || target.Origin != pin.Origin {
		return ModelTarget{}, ErrPinnedModelUnavailable
	}
	return target, nil
}

func parseModelSelection(raw json.RawMessage) (modelSelection, bool) {
	fields, ok := InputFields(raw)
	var pin modelSelection
	ok = ok && len(fields) == 5 && json.Unmarshal(fields["version"], &pin.Version) == nil && pin.Version == 1 &&
		InputString(fields["provider_id"], &pin.ProviderID) && pin.ProviderID != "" &&
		InputString(fields["model_id"], &pin.ModelID) && pin.ModelID != "" &&
		InputString(fields["wire"], &pin.Wire) && pin.Wire != "" && InputString(fields["origin"], &pin.Origin) && pin.Origin != ""
	return pin, ok
}

// Named models are text-only until the registry carries per-model profiles.
// Never reuse a legacy route's attachment authority for a named model.
func (e *Engine) turnInputProfile() *InputProfile {
	if e.ModelRegistry != nil {
		return nil
	}
	return e.InputProfile
}

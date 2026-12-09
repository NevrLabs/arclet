package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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
	Version             int    `json:"version"`
	ProviderID          string `json:"provider_id"`
	ModelID             string `json:"model_id"`
	Wire                string `json:"wire"`
	Origin              string `json:"origin"`
	MaxCompletionTokens int    `json:"max_completion_tokens,omitempty"`
	ReasoningEffort     string `json:"reasoning_effort,omitempty"`
}

// ReasoningPin is the verified per-turn reasoning request. The effort is empty
// for the provider default; the cap is always explicit for a qualified pin.
type ReasoningPin struct {
	MaxCompletionTokens int
	Effort              string
}

type modelReasoningKey struct{}

// WithModelReasoning binds a verified pin to one model call context. The pin
// is engine authority; it is never read from untrusted prompt JSON.
func WithModelReasoning(ctx context.Context, pin ReasoningPin) context.Context {
	return context.WithValue(ctx, modelReasoningKey{}, pin)
}

// ModelReasoning returns the verified pin bound by WithModelReasoning.
func ModelReasoning(ctx context.Context) (ReasoningPin, bool) {
	pin, ok := ctx.Value(modelReasoningKey{}).(ReasoningPin)
	return pin, ok
}

type reasoningPinOpener struct {
	opener Model
	pin    ReasoningPin
}

func (o reasoningPinOpener) Open(ctx context.Context, input json.RawMessage) (io.ReadCloser, error) {
	return o.opener.Open(WithModelReasoning(ctx, o.pin), input)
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
	var effort string
	err = tx.QueryRow(ctx, `SELECT effort FROM arclet_core.session_reasoning WHERE session_id=$1`, session).Scan(&effort)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, err
	}
	target, err := e.ModelRegistry.Lookup(choice)
	if err != nil {
		return nil, 0, err
	}
	if target.Opener == nil || target.Wire == "" || target.Origin == "" || target.ContextTokens < MinContextTokens || target.ContextTokens > MaxContextTokens {
		return nil, 0, errModelRegistryDisabled
	}
	selection := &modelSelection{
		Version:    1,
		ProviderID: choice.ProviderID,
		ModelID:    choice.ModelID,
		Wire:       target.Wire,
		Origin:     target.Origin,
	}
	if target.Reasoning == nil {
		if effort != "" {
			return nil, 0, ErrReasoningUnsupported
		}
		return selection, target.ContextTokens, nil
	}
	if effort != "" && !slices.Contains(target.Reasoning.Efforts, effort) {
		return nil, 0, ErrReasoningUnsupported
	}
	if target.Reasoning.MaxCompletionTokens < 1 || target.Reasoning.MaxCompletionTokens > MaxContextTokens {
		return nil, 0, errModelRegistryDisabled
	}
	selection.Version = 2
	selection.MaxCompletionTokens = target.Reasoning.MaxCompletionTokens
	selection.ReasoningEffort = effort
	return selection, target.ContextTokens, nil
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
	if pin.Version == 1 {
		return target, nil
	}
	if target.Reasoning == nil || pin.MaxCompletionTokens < 1 || pin.MaxCompletionTokens > target.Reasoning.MaxCompletionTokens ||
		pin.ReasoningEffort != "" && !slices.Contains(target.Reasoning.Efforts, pin.ReasoningEffort) {
		return ModelTarget{}, ErrPinnedModelUnavailable
	}
	target.Opener = reasoningPinOpener{
		opener: target.Opener,
		pin: ReasoningPin{
			MaxCompletionTokens: pin.MaxCompletionTokens,
			Effort:              pin.ReasoningEffort,
		},
	}
	return target, nil
}

func parseModelSelection(raw json.RawMessage) (modelSelection, bool) {
	fields, ok := InputFields(raw)
	var pin modelSelection
	if !ok || json.Unmarshal(fields["version"], &pin.Version) != nil ||
		!InputString(fields["provider_id"], &pin.ProviderID) || pin.ProviderID == "" ||
		!InputString(fields["model_id"], &pin.ModelID) || pin.ModelID == "" ||
		!InputString(fields["wire"], &pin.Wire) || pin.Wire == "" ||
		!InputString(fields["origin"], &pin.Origin) || pin.Origin == "" {
		return modelSelection{}, false
	}
	switch pin.Version {
	case 1:
		if len(fields) != 5 {
			return modelSelection{}, false
		}
	case 2:
		if len(fields) != 6 && len(fields) != 7 ||
			json.Unmarshal(fields["max_completion_tokens"], &pin.MaxCompletionTokens) != nil ||
			pin.MaxCompletionTokens < 1 || pin.MaxCompletionTokens > MaxContextTokens {
			return modelSelection{}, false
		}
		rawEffort := fields["reasoning_effort"]
		if len(fields) == 7 && rawEffort == nil {
			return modelSelection{}, false
		}
		if rawEffort != nil && (!InputString(rawEffort, &pin.ReasoningEffort) || !validPinnedReasoningEffort(pin.ReasoningEffort)) {
			return modelSelection{}, false
		}
	default:
		return modelSelection{}, false
	}
	return pin, true
}

func validPinnedReasoningEffort(effort string) bool {
	if effort == "" || effort == "default" || len(effort) > 16 {
		return false
	}
	for i := range len(effort) {
		if effort[i] < 'a' || effort[i] > 'z' {
			return false
		}
	}
	return true
}

// Named models are text-only until the registry carries per-model profiles.
// Never reuse a legacy route's attachment authority for a named model.
func (e *Engine) turnInputProfile() *InputProfile {
	if e.ModelRegistry != nil {
		return nil
	}
	return e.InputProfile
}

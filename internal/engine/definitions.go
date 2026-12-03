package engine

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/memory"
	"github.com/jackc/pgx/v5"
)

var definitionSource = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-4[0-9a-fA-F]{3}-[89aAbB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)

func ValidDefinitionSource(source string) bool { return definitionSource.MatchString(source) }

// DefinitionCandidate holds only validated, canonical snapshot data.
// Declaration kinds are disabled by construction; they have no runtime reader.
type DefinitionCandidate struct {
	id, kind string
	payload  json.RawMessage
	bytes    int
	omitted  []string
}

type definitionText struct {
	Source   string `json:"source"`
	Selector string `json:"selector"`
	Text     string `json:"text"`
}

type definitionStub struct {
	Source  string   `json:"source"`
	Slot    int      `json:"slot"`
	Shape   string   `json:"shape"`
	Omitted []string `json:"omitted"`
}

func newDefinition(kind string, payload any) DefinitionCandidate {
	raw := mustJSON(payload)
	id := callDigest("arclet:definitions/v1\x00" + string(mustJSON(struct {
		Kind    string          `json:"kind"`
		Payload json.RawMessage `json:"payload"`
	}{kind, raw})))
	return DefinitionCandidate{id: id, kind: kind, payload: raw}
}

func NewTextDefinition(kind, source, selector, text string) (DefinitionCandidate, bool) {
	if !(memory.ValidKind(kind) || kind == "soul" || kind == "skill") || !ValidDefinitionSource(source) ||
		(kind == "skill" && !validScheduleName(selector)) || (kind != "skill" && selector != kind) ||
		len(text) > 8<<10 || !utf8.ValidString(text) || strings.TrimSpace(text) == "" || strings.ContainsRune(text, 0) {
		return DefinitionCandidate{}, false
	}
	c := newDefinition(kind, definitionText{strings.ToLower(source), selector, text})
	c.bytes = len(text)
	return c, true
}

func NewDisabledDefinition(kind, source string, slot int, shape string, omitted []string) (DefinitionCandidate, bool) {
	if !ValidDefinitionSource(source) || slot < 1 || slot > 32 || omitted == nil {
		return DefinitionCandidate{}, false
	}
	var shapes []string
	switch kind {
	case "provider":
		shapes = []string{"other", "openai_compatible"}
	case "mcp":
		shapes = []string{"other", "stdio", "remote"}
	case "cron":
		shapes = []string{"other", "recurring", "one_shot"}
	}
	labels := []string{"api_key", "token", "password", "credential_command", "oauth", "url", "headers", "env", "command", "args", "cwd", "model", "timing", "prompt", "delivery", "script"}
	if !slices.Contains(shapes, shape) || len(omitted) > len(labels) {
		return DefinitionCandidate{}, false
	}
	omitted = slices.Clone(omitted)
	slices.Sort(omitted)
	for i, label := range omitted {
		if !slices.Contains(labels, label) || (i > 0 && omitted[i-1] == label) {
			return DefinitionCandidate{}, false
		}
	}
	c := newDefinition(kind, definitionStub{strings.ToLower(source), slot, shape, omitted})
	c.omitted = omitted
	return c, true
}

// Report returns only public metadata, never Markdown, source or slot.
func (c DefinitionCandidate) Report() (kind, id, state string, bytes int, omitted []string) {
	state = "inactive"
	if c.omitted != nil {
		state = "disabled"
	}
	return c.kind, c.id, state, c.bytes, slices.Clone(c.omitted)
}

func (e *Engine) ApplyDefinitions(ctx context.Context, home string, candidates []DefinitionCandidate) (added, existing int, err error) {
	scope, err := standingMemoryScope(home)
	if err != nil {
		return 0, 0, err
	}
	if SchemaReady(ctx, e.Pool) != nil {
		return 0, 0, errors.New("definition apply requires a ready Arclet schema")
	}
	// ponytail: one bounded transaction; retain revisions until an archive quota is needed.
	candidates = slices.Clone(candidates)
	slices.SortFunc(candidates, func(a, b DefinitionCandidate) int { return strings.Compare(a.id, b.id) })
	err = pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		if _, _, err := readStandingMemory(ctx, tx, scope, "FOR SHARE"); err != nil {
			return err
		}
		for _, c := range candidates {
			if c.id == "" {
				return errors.New("invalid definition candidate")
			}
			tag, err := tx.Exec(ctx, `INSERT INTO arclet_core.definition_candidate (id,kind,payload)
				VALUES ($1,$2,$3::jsonb) ON CONFLICT (id) DO NOTHING`, c.id, c.kind, c.payload)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 1 {
				added++
				continue
			}
			var kind string
			var payload json.RawMessage
			if err := tx.QueryRow(ctx, `SELECT kind,payload FROM arclet_core.definition_candidate WHERE id=$1`, c.id).Scan(&kind, &payload); err != nil {
				return err
			}
			if kind != c.kind || !equalWriteJSON(payload, c.payload) {
				return errors.New("conflicting definition candidate")
			}
			existing++
		}
		return nil
	})
	if errors.Is(err, errMemoryScope) || errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, errMemoryScope
	}
	if err != nil {
		return 0, 0, errors.New("definition apply unconfirmed; reconcile by rerunning the same snapshot")
	}
	return added, existing, nil
}

var (
	errDefinitionActivation = errors.New("invalid memory definition candidate")
	errDefinitionCapacity   = errors.New(memoryCapacity)
)

// ActivateMemoryDefinition requires the caller to hold the offline gateway home lock.
func (e *Engine) ActivateMemoryDefinition(ctx context.Context, home, id string) (int64, error) {
	if len(id) != 64 || strings.Trim(id, "0123456789abcdef") != "" {
		return 0, errDefinitionActivation
	}
	scope, err := standingMemoryScope(home)
	if err != nil {
		return 0, err
	}
	if SchemaReady(ctx, e.Pool) != nil {
		return 0, errors.New("memory activation requires a ready Arclet schema")
	}
	var receipt *int64
	err = pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		_, entries, err := readStandingMemory(ctx, tx, scope, "FOR UPDATE")
		if errors.Is(err, pgx.ErrNoRows) {
			return errMemoryScope
		}
		if err != nil {
			return err
		}
		var kind string
		var payload json.RawMessage
		err = tx.QueryRow(ctx, `SELECT kind,payload,activated_memory_id FROM arclet_core.definition_candidate WHERE id=$1 FOR UPDATE`, id).Scan(&kind, &payload, &receipt)
		if errors.Is(err, pgx.ErrNoRows) {
			return errDefinitionActivation
		}
		if err != nil {
			return err
		}
		var p definitionText
		if !memory.ValidKind(kind) || json.Unmarshal(payload, &p) != nil {
			return errDefinitionActivation
		}
		c, valid := NewTextDefinition(kind, p.Source, p.Selector, p.Text)
		if !valid || c.id != id || !equalWriteJSON(payload, c.payload) {
			return errDefinitionActivation
		}
		if receipt != nil {
			if *receipt <= 0 {
				return errDefinitionActivation
			}
			return nil
		}

		add := memory.Args{Action: "add", Kind: kind, Text: p.Text}
		// Check the locked post-state before touching the sequence. The longest
		// possible decimal ID bounds the final JSONB size as well as either order.
		probe, _, code := memory.Change(slices.Clone(entries), add, strconv.FormatInt(math.MaxInt64, 10))
		if code != "" || !memory.ValidEntries(probe) {
			return errDefinitionCapacity
		}
		var fits bool
		if err := tx.QueryRow(ctx, `SELECT octet_length($1::jsonb::text) <= 32768`, mustJSON(probe)).Scan(&fits); err != nil {
			return err
		}
		if !fits {
			return errDefinitionCapacity
		}
		var next int64
		if err := tx.QueryRow(ctx, `SELECT nextval('arclet_core.task_id_seq')`).Scan(&next); err != nil {
			return err
		}
		entries, _, code = memory.Change(entries, add, strconv.FormatInt(next, 10))
		if code != "" {
			return errMemoryState
		}
		if err := updateStandingMemory(ctx, tx, entries); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE arclet_core.definition_candidate SET activated_memory_id=$2 WHERE id=$1`, id, next); err != nil {
			return err
		}
		receipt = &next
		return nil
	})
	switch err {
	case nil:
		return *receipt, nil
	case errMemoryScope, errDefinitionCapacity, errDefinitionActivation:
		return 0, err
	default:
		return 0, errors.New("memory activation unconfirmed; reconcile by rerunning the same ID")
	}
}

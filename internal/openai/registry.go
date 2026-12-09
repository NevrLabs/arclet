package openai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
)

type NamedProvider struct {
	ID, Wire, BaseURL, SecretName string
	Models                        []NamedModel
}

type NamedModel struct {
	ID, Label     string
	ContextTokens int
	Reasoning     *NamedReasoning
}

type NamedReasoning struct {
	Efforts             []string
	MaxCompletionTokens int
}

type modelRegistry struct {
	choice    engine.ModelChoice
	providers map[string]map[string]engine.ModelTarget
}

func (r *modelRegistry) Default() engine.ModelChoice { return r.choice }

func (r *modelRegistry) Lookup(choice engine.ModelChoice) (engine.ModelTarget, error) {
	models, ok := r.providers[choice.ProviderID]
	if !ok {
		return engine.ModelTarget{}, engine.ErrUnknownProvider
	}
	target, ok := models[choice.ModelID]
	if !ok {
		return engine.ModelTarget{}, engine.ErrUnknownModel
	}
	return target, nil
}

func validNamedID(id string) bool {
	return len(id) >= 1 && len(id) <= 64 && strings.Trim(id, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") == ""
}

func validNamedReasoning(r *NamedReasoning) bool {
	if r == nil {
		return true
	}
	// Reuse the estimator ceiling: it is already the largest operator-declared
	// token budget Arclet accepts anywhere in the model configuration.
	if r.MaxCompletionTokens < 1 || r.MaxCompletionTokens > engine.MaxContextTokens || len(r.Efforts) == 0 {
		return false
	}
	seen := make(map[string]bool, len(r.Efforts))
	for _, effort := range r.Efforts {
		switch effort {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		default:
			return false
		}
		if seen[effort] {
			return false
		}
		seen[effort] = true
	}
	return true
}

func validNamedModel(m NamedModel) bool {
	if len(m.ID) < 1 || len(m.ID) > 128 || len(m.Label) > 128 || strings.TrimSpace(m.Label) == "" || !utf8.ValidString(m.Label) ||
		strings.ContainsFunc(m.Label, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) ||
		m.ContextTokens < engine.MinContextTokens || m.ContextTokens > engine.MaxContextTokens || !validNamedReasoning(m.Reasoning) {
		return false
	}
	for i := range len(m.ID) {
		if m.ID[i] < '!' || m.ID[i] > '~' {
			return false
		}
	}
	return true
}

// NewModelRegistry validates the startup catalog without sending any requests.
func NewModelRegistry(ctx context.Context, pool *pgxpool.Pool, key []byte, allowHTTPSecrets bool, defaultChoice engine.ModelChoice, providers []NamedProvider) (engine.ModelRegistry, error) {
	badCatalog := errors.New("openai: invalid named model catalog")
	if len(providers) < 1 || len(providers) > 32 {
		return nil, badCatalog
	}
	r := &modelRegistry{defaultChoice, make(map[string]map[string]engine.ModelTarget, len(providers))}
	remaining := 256
	// Own the key bytes; the operator may clear its startup buffer.
	ownedKey := slices.Clone(key)
	for _, p := range providers {
		if !validNamedID(p.ID) || r.providers[p.ID] != nil || len(p.Models) < 1 || len(p.Models) > remaining {
			return nil, badCatalog
		}
		var path string
		switch p.Wire {
		case "openai-chat":
			path = "/chat/completions"
		case "openai-responses":
			path = "/responses"
		default:
			return nil, badCatalog
		}
		remaining -= len(p.Models)
		base, err := ParseEndpoint(p.BaseURL)
		if err != nil || strings.ContainsAny(p.BaseURL, "?#") {
			return nil, errors.New("openai: invalid named provider base URL")
		}
		u, err := url.Parse(base.URL())
		if err != nil || strings.HasSuffix(strings.TrimRight(u.Path, "/"), path) {
			return nil, errors.New("openai: invalid named provider base URL")
		}
		origin := u.Scheme + "://" + u.Host
		endpoint := strings.TrimRight(base.URL(), "/") + path
		var resolve func(context.Context) (string, error)
		if p.SecretName != "" {
			if !validNamedID(p.SecretName) || pool == nil {
				return nil, badCatalog
			}
			resolve = func(ctx context.Context) (string, error) {
				return secrets.Resolve(ctx, pool, ownedKey, p.SecretName, endpoint, allowHTTPSecrets)
			}
		} else if base.RequiresCredential() {
			return nil, errors.New("openai: named provider requires a bound secret")
		}
		models := make(map[string]engine.ModelTarget, len(p.Models))
		for _, m := range p.Models {
			if !validNamedModel(m) || models[m.ID].Opener != nil {
				return nil, badCatalog
			}
			client := Client{Endpoint: endpoint, Model: m.ID}
			var opener engine.Model = client
			textOnly := p.Wire == "openai-responses"
			if textOnly && m.Reasoning != nil {
				return nil, badCatalog
			}
			if textOnly {
				opener = responsesClient{client: client, resolve: resolve}
			} else if resolve != nil {
				opener = namedOpener{client, resolve}
			}
			var reasoning *engine.ReasoningSpec
			if m.Reasoning != nil {
				reasoning = &engine.ReasoningSpec{Efforts: slices.Clone(m.Reasoning.Efforts), MaxCompletionTokens: m.Reasoning.MaxCompletionTokens}
			}
			models[m.ID] = engine.ModelTarget{Wire: p.Wire, Origin: origin, ContextTokens: m.ContextTokens, Opener: opener, TextOnly: textOnly, Reasoning: reasoning}
		}
		if resolve != nil {
			if _, err := resolve(ctx); err != nil {
				return nil, err
			}
		}
		r.providers[p.ID] = models
	}
	if _, err := r.Lookup(defaultChoice); err != nil {
		return nil, err
	}
	return r, nil
}

type namedOpener struct {
	client  Client
	resolve func(context.Context) (string, error)
}

func (o namedOpener) Open(ctx context.Context, input json.RawMessage) (io.ReadCloser, error) {
	key, err := o.resolve(ctx)
	if err != nil {
		return nil, err
	}
	o.client.APIKey = key
	return o.client.Open(ctx, input)
}

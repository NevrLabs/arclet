package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/openai"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	modelPickerHeader = "Arclet-Model-Picker"
	modelUsage        = "arclet model list | show SESSION | set SESSION PROVIDER MODEL | inherit SESSION"
	modelCatalogLimit = 64 << 10
	modelReplyLimit   = 256 << 10
)

var errModelConfig = errors.New("invalid ARCLET_MODELS")

type modelPair struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

func publicModel(choice engine.ModelChoice) modelPair {
	return modelPair{choice.ProviderID, choice.ModelID}
}
func (p modelPair) choice() engine.ModelChoice {
	return engine.ModelChoice{ProviderID: p.Provider, ModelID: p.Model}
}
func (p modelPair) value() string { return p.Provider + ":" + p.Model }
func (p modelPair) valid() bool {
	if !validID(p.Provider) || len(p.Model) == 0 || len(p.Model) > 128 {
		return false
	}
	for i := range len(p.Model) {
		if p.Model[i] < '!' || p.Model[i] > '~' {
			return false
		}
	}
	return true
}

type modelReasoning struct {
	Efforts []string `json:"efforts"`
}

type modelEntry struct {
	ID            string          `json:"id"`
	Label         string          `json:"label"`
	ContextTokens int             `json:"context_tokens"`
	Reasoning     *modelReasoning `json:"reasoning,omitempty"`
}

type modelProvider struct {
	ID     string       `json:"id"`
	Models []modelEntry `json:"models"`
}

type modelCatalog struct {
	Default   modelPair       `json:"default"`
	Providers []modelProvider `json:"providers"`
}

type modelView struct {
	modelCatalog
	Saved           *modelPair `json:"saved"`
	Effective       *modelPair `json:"effective"`
	Status          string     `json:"status"`
	ReasoningEffort string     `json:"reasoning_effort,omitempty"`
}

type modelUpdate struct {
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
	Inherit         bool   `json:"inherit,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

func decodeModelPair(raw json.RawMessage) (modelPair, bool) {
	fields, ok := engine.InputFields(raw)
	var pair modelPair
	ok = ok && len(fields) == 2 && engine.InputString(fields["provider"], &pair.Provider) && engine.InputString(fields["model"], &pair.Model) && pair.valid()
	return pair, ok
}

func namedModelMode() (bool, error) {
	if _, named := os.LookupEnv("ARCLET_MODELS"); !named {
		return false, nil
	}
	for _, name := range []string{"ARCLET_ENDPOINT", "ARCLET_MODEL", "ARCLET_PROVIDER_SECRET"} {
		if _, set := os.LookupEnv(name); set {
			return true, errors.New("ARCLET_MODELS is mutually exclusive with ARCLET_ENDPOINT, ARCLET_MODEL, and ARCLET_PROVIDER_SECRET")
		}
	}
	return true, nil
}

func loadModelCatalog(ctx context.Context, pool *pgxpool.Pool, home string) (engine.ModelRegistry, modelCatalog, error) {
	var catalog modelCatalog
	path := os.Getenv("ARCLET_MODELS")
	if !filepath.IsAbs(path) {
		return nil, catalog, errModelConfig
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, catalog, errModelConfig
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || (info.Mode() != 0600 && info.Mode() != 0644) || info.Size() > modelCatalogLimit {
		return nil, catalog, errModelConfig
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Uid != uint32(os.Geteuid()) {
		return nil, catalog, errModelConfig
	}
	raw, err := io.ReadAll(io.LimitReader(f, modelCatalogLimit+1))
	if err != nil || len(raw) > modelCatalogLimit {
		return nil, catalog, errModelConfig
	}
	providers, catalog, ok := decodeModelCatalog(raw)
	if !ok {
		return nil, modelCatalog{}, errModelConfig
	}
	var key []byte
	for _, p := range providers {
		if p.SecretName != "" {
			key, err = secrets.ReadKey(home)
			if err != nil {
				return nil, modelCatalog{}, errModelConfig
			}
			defer clear(key)
			break
		}
	}
	registry, err := openai.NewModelRegistry(ctx, pool, key, plaintextSecretAllowed(), catalog.Default.choice(), providers)
	if err != nil {
		return nil, modelCatalog{}, errModelConfig
	}
	return registry, catalog, nil
}

func decodeModelCatalog(raw json.RawMessage) ([]openai.NamedProvider, modelCatalog, bool) {
	var catalog modelCatalog
	fields, ok := engine.InputFields(raw)
	var entries []json.RawMessage
	if !ok || len(fields) != 2 || json.Unmarshal(fields["providers"], &entries) != nil || len(entries) < 1 || len(entries) > 32 {
		return nil, catalog, false
	}
	if catalog.Default, ok = decodeModelPair(fields["default"]); !ok {
		return nil, catalog, false
	}
	providers := make([]openai.NamedProvider, 0, len(entries))
	remaining := 256
	for _, raw := range entries {
		f, ok := engine.InputFields(raw)
		var p openai.NamedProvider
		var models []json.RawMessage
		if !ok || !engine.InputString(f["id"], &p.ID) || !engine.InputString(f["wire"], &p.Wire) ||
			!engine.InputString(f["base_url"], &p.BaseURL) || json.Unmarshal(f["models"], &models) != nil || len(models) < 1 || len(models) > remaining {
			return nil, modelCatalog{}, false
		}
		// The frozen fixture uses "secret" for the design's "secret_name".
		// Accept either exact key, never both.
		ref := f["secret_name"]
		if ref == nil {
			ref = f["secret"]
		}
		if (ref == nil && len(f) != 4) || (ref != nil && (len(f) != 5 || !engine.InputString(ref, &p.SecretName))) {
			return nil, modelCatalog{}, false
		}
		remaining -= len(models)
		public := modelProvider{ID: p.ID}
		for _, raw := range models {
			f, ok := engine.InputFields(raw)
			var m modelEntry
			if !ok || (len(f) != 3 && len(f) != 4) || !engine.InputString(f["id"], &m.ID) || !engine.InputString(f["label"], &m.Label) ||
				json.Unmarshal(f["context_tokens"], &m.ContextTokens) != nil || m.ContextTokens == 0 {
				return nil, modelCatalog{}, false
			}
			var reasoning *openai.NamedReasoning
			if len(f) == 4 {
				rf, ok := engine.InputFields(f["reasoning"])
				var efforts []string
				var maxCompletionTokens int
				if !ok || len(rf) != 2 || json.Unmarshal(rf["efforts"], &efforts) != nil ||
					json.Unmarshal(rf["max_completion_tokens"], &maxCompletionTokens) != nil {
					return nil, modelCatalog{}, false
				}
				// This cap covers reasoning tokens plus visible output. Do not copy
				// the design's illustrative 1024 as a recommendation; fixtures use a generous cap.
				reasoning = &openai.NamedReasoning{Efforts: efforts, MaxCompletionTokens: maxCompletionTokens}
				m.Reasoning = &modelReasoning{Efforts: efforts}
			}
			p.Models = append(p.Models, openai.NamedModel{ID: m.ID, Label: m.Label, ContextTokens: m.ContextTokens, Reasoning: reasoning})
			public.Models = append(public.Models, m)
		}
		providers = append(providers, p)
		catalog.Providers = append(catalog.Providers, public)
	}
	return providers, catalog, true
}

type modelRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (r modelRefusal) Error() string { return r.Message }

func modelChoiceRefusal(err error) (modelRefusal, bool) {
	switch {
	case errors.Is(err, engine.ErrUnknownProvider):
		return modelRefusal{"unknown_provider", engine.ErrUnknownProvider.Error()}, true
	case errors.Is(err, engine.ErrUnknownModel):
		return modelRefusal{"unknown_model", engine.ErrUnknownModel.Error()}, true
	case errors.Is(err, engine.ErrReasoningUnsupported):
		return modelRefusal{"reasoning_unsupported", engine.ErrReasoningUnsupported.Error()}, true
	}
	return modelRefusal{}, false
}

func modelRefusalForCode(code string) (modelRefusal, bool) {
	switch code {
	case "unknown_provider":
		return modelChoiceRefusal(engine.ErrUnknownProvider)
	case "unknown_model":
		return modelChoiceRefusal(engine.ErrUnknownModel)
	case "reasoning_unsupported":
		return modelChoiceRefusal(engine.ErrReasoningUnsupported)
	}
	return modelRefusal{}, false
}

func readModelRefusal(fields map[string]json.RawMessage) (modelRefusal, bool) {
	var got modelRefusal
	if engine.InputString(fields["code"], &got.Code) && engine.InputString(fields["message"], &got.Message) {
		want, ok := modelRefusalForCode(got.Code)
		return want, ok && got == want
	}
	return modelRefusal{}, false
}

func readModelAdmissionRefusal(fields map[string]json.RawMessage, request string, status int) *engine.InputRefusal {
	if status != http.StatusUnprocessableEntity || len(fields) != 3 {
		return nil
	}
	var matched string
	if refusal, ok := readModelRefusal(fields); ok && engine.InputString(fields["request"], &matched) && matched == request {
		return &engine.InputRefusal{Reason: refusal.Code}
	}
	return nil
}

func writeModelJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(body)
}

func serveModels(w http.ResponseWriter, r *http.Request, e *engine.Engine, catalog modelCatalog) {
	w.Header().Set("Cache-Control", "no-store")
	peer, _ := r.Context().Value(approvalConnKey{}).(*approvalConnection)
	if peer == nil || r.ProtoMajor != 1 || r.Method == http.MethodHead {
		http.NotFound(w, r)
		return
	}
	session := r.PathValue("session")
	invalid := func() { http.Error(w, "invalid model request", http.StatusBadRequest) }
	if r.URL.RawQuery != "" || r.URL.ForceQuery || (r.URL.Path != "/models" && !validID(session)) {
		invalid()
		return
	}
	ctx := r.Context()
	var saved, effective *engine.ModelChoice
	var reasoningEffort string
	var err error
	if r.Method == http.MethodPut {
		const limit = 2048 // enough for a fully escaped maximum-length pair
		raw, readErr := io.ReadAll(io.LimitReader(r.Body, limit+1))
		if readErr != nil || len(raw) > limit {
			invalid()
			return
		}
		fields, ok := engine.InputFields(raw)
		var effort string
		if ok && len(fields) == 1 && engine.InputString(fields["reasoning_effort"], &effort) {
			saved, effective, _, err = e.SessionModel(ctx, session)
			missing := errors.Is(err, engine.ErrSessionNotFound)
			if err == nil || missing {
				err = e.SetSessionReasoning(ctx, session, effort)
			}
			if err == nil && missing {
				choice := e.ModelRegistry.Default()
				effective = &choice
			}
			reasoningEffort = effort
			if effort == "default" {
				reasoningEffort = ""
			}
		} else {
			var priorSaved *engine.ModelChoice
			var priorEffort string
			priorSaved, _, priorEffort, _ = e.SessionModel(ctx, session)
			var next *engine.ModelChoice
			if ok && len(fields) == 1 && string(fields["inherit"]) == "true" {
				err = e.ResetSessionModel(ctx, session)
				choice := e.ModelRegistry.Default()
				effective = &choice
			} else if pair, ok := decodeModelPair(raw); ok {
				choice := pair.choice()
				err = e.SetSessionModel(ctx, session, choice)
				saved, effective = &choice, &choice
				next = &choice
			} else {
				invalid()
				return
			}
			reasoningEffort = priorEffort
			if modelSelectorChanged(priorSaved, next) {
				reasoningEffort = ""
			}
		}
	} else {
		var body [1]byte
		if _, err := io.ReadFull(r.Body, body[:]); err != io.EOF {
			invalid()
			return
		}
		if session == "" {
			writeModelJSON(w, http.StatusOK, catalog)
			return
		}
		saved, effective, reasoningEffort, err = e.SessionModel(ctx, session)
	}
	switch {
	case errors.Is(err, engine.ErrSessionNotFound):
		http.NotFound(w, r)
	case err != nil:
		if refusal, ok := modelChoiceRefusal(err); ok {
			writeModelJSON(w, http.StatusUnprocessableEntity, refusal)
		} else {
			http.Error(w, "model selection unavailable", http.StatusServiceUnavailable)
		}
	default:
		v := modelView{modelCatalog: catalog, Status: "inherited", ReasoningEffort: reasoningEffort}
		if saved != nil {
			v.Saved, v.Status = new(publicModel(*saved)), "selected"
		}
		if effective != nil {
			v.Effective = new(publicModel(*effective))
		} else {
			v.Status = "unavailable"
		}
		writeModelJSON(w, http.StatusOK, v)
	}
}

func modelSelectorChanged(previous, next *engine.ModelChoice) bool {
	if previous == nil || next == nil {
		return previous != next
	}
	return *previous != *next
}

func modelGateway(ctx context.Context, c *http.Client, session string, update *modelUpdate) (modelView, error) {
	var v modelView
	endpoint, method := "http://arclet/models", http.MethodGet
	if session != "" {
		endpoint += "/session/" + session
	}
	var body io.Reader
	if update != nil {
		b, err := json.Marshal(update)
		if err != nil {
			return v, err
		}
		method, body = http.MethodPut, strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return v, err
	}
	if update != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := *c
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return v, errors.New("model gateway unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnprocessableEntity {
			fields, valid := readInputReply(resp.Body)
			if refusal, ok := readModelRefusal(fields); valid && len(fields) == 2 && ok {
				return v, refusal
			}
		}
		return v, gatewayStatus(resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, modelReplyLimit+1))
	if err != nil || len(raw) > modelReplyLimit || json.Unmarshal(raw, &v) != nil || !v.Default.valid() || len(v.Providers) == 0 ||
		(session != "" && !v.validSelection()) {
		return modelView{}, errors.New("invalid model gateway response")
	}
	updateOK := true
	if update != nil {
		switch {
		case update.Inherit:
			updateOK = v.Saved == nil
		case update.ReasoningEffort != "":
			want := update.ReasoningEffort
			if want == "default" {
				want = ""
			}
			updateOK = v.ReasoningEffort == want
		default:
			updateOK = v.Effective != nil && *v.Effective == (modelPair{update.Provider, update.Model})
		}
	}
	if !updateOK {
		return modelView{}, errors.New("invalid model gateway response")
	}
	return v, nil
}

func (v modelView) validSelection() bool {
	switch v.Status {
	case "inherited":
		return v.Saved == nil && v.Effective != nil && *v.Effective == v.Default
	case "selected":
		return v.Saved != nil && v.Saved.valid() && v.Effective != nil && *v.Saved == *v.Effective
	case "unavailable":
		return v.Saved != nil && v.Saved.valid() && v.Effective == nil
	}
	return false
}

func runModel(ctx context.Context, args []string, out io.Writer) error {
	var session string
	var update *modelUpdate
	switch {
	case len(args) == 1 && args[0] == "list":
	case len(args) == 2 && args[0] == "show":
		session = args[1]
	case len(args) == 2 && args[0] == "inherit":
		session, update = args[1], &modelUpdate{Inherit: true}
	case len(args) == 4 && args[0] == "set":
		p := modelPair{args[2], args[3]}
		if !p.valid() {
			return errors.New("invalid model selection")
		}
		session, update = args[1], &modelUpdate{Provider: p.Provider, Model: p.Model}
	default:
		return errors.New("usage: " + modelUsage)
	}
	if args[0] != "list" && !validID(session) {
		return errors.New("invalid session ID")
	}
	client, err := gatewayClient()
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	v, err := modelGateway(ctx, client, session, update)
	if err != nil {
		if update != nil {
			var refusal modelRefusal
			if !errors.As(err, &refusal) && !errors.Is(err, gatewayStatus(http.StatusNotFound)) && !errors.Is(err, gatewayStatus(http.StatusBadRequest)) {
				return errors.New("model change unconfirmed; read back before retrying")
			}
		}
		return err
	}
	if session == "" {
		if _, err := fmt.Fprintf(out, "Default: %s\n", v.Default.value()); err != nil {
			return err
		}
		for _, p := range v.Providers {
			for _, m := range p.Models {
				if _, err := fmt.Fprintf(out, "%s\t%s\n", display((modelPair{p.ID, m.ID}).value()), display(m.Label)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	pair := v.Effective
	if pair == nil {
		pair = v.Saved
	}
	_, err = fmt.Fprintf(out, "%s: %s\n", v.Status, pair.value())
	return err
}

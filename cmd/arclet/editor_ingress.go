package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/NevrLabs/arclet/internal/engine"
)

// Check the outer object before decoding it into a map or struct. Offer
// descriptors are checked separately, without traversing unrelated config.
func uniqueEditorFields(raw json.RawMessage) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return false
	}
	seen := make(map[string]struct{})
	for dec.More() {
		token, err := dec.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return false
		}
		// Match encoding/json's case-insensitive struct field lookup.
		name = strings.Map(func(r rune) rune {
			for {
				next := unicode.SimpleFold(r)
				if next <= r {
					return next
				}
				r = next
			}
		}, name)
		if _, exists := seen[name]; exists {
			return false
		}
		seen[name] = struct{}{}
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return false
		}
	}
	end, err := dec.Token()
	return err == nil && end == json.Delim('}')
}

const editorTokenHeader = "Arclet-Editor-Token"
const editorAdmissionWindow = 30 * time.Second
const editorAdmissionLimit = 256

type editorAdmissionKey struct{ session, request string }

type editorAdmission struct {
	token     [sha256.Size]byte
	deadline  time.Time
	root      int64 // provisional ID of the original insert
	committed bool
	confirmed bool // custody only; not permission to dispatch
	ready     chan struct{}
	timer     *time.Timer
	relay     *editorRelay
}

type editorAdmissions struct {
	mu      sync.Mutex
	entries map[editorAdmissionKey]*editorAdmission
}

func readEditorToken(h http.Header) (string, bool) {
	values := h.Values(editorTokenHeader)
	if len(values) == 0 {
		return "", true
	}
	if len(values) != 1 || !editorHexID(values[0]) {
		return "", false
	}
	return values[0], true
}

func (a *editorAdmissions) stage(key editorAdmissionKey, token string, deadline time.Time) *editorAdmission {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !time.Now().Before(deadline) || a.entries[key] != nil || len(a.entries) >= editorAdmissionLimit {
		return nil
	}
	if a.entries == nil {
		a.entries = make(map[editorAdmissionKey]*editorAdmission)
	}
	entry := &editorAdmission{token: sha256.Sum256([]byte(token)), deadline: deadline, ready: make(chan struct{})}
	a.entries[key] = entry
	entry.timer = time.AfterFunc(time.Until(deadline), func() { a.discard(key, entry) })
	return entry
}

func (a *editorAdmissions) bind(key editorAdmissionKey, entry *editorAdmission, root int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.entries[key] == entry && entry.root == 0 && time.Now().Before(entry.deadline) {
		entry.root = root
	}
}

func (a *editorAdmissions) committed(key editorAdmissionKey, entry *editorAdmission, root int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.entries[key] != entry || !time.Now().Before(entry.deadline) || entry.root != root || root <= 0 || entry.committed {
		return false
	}
	entry.committed = true
	return true
}

// rootLocked finds the live entry with a globally unique bound root ID.
func (a *editorAdmissions) rootLocked(session string, root int64) (editorAdmissionKey, *editorAdmission) {
	// ponytail: scan at most editorAdmissionLimit entries; index by root only
	// if this becomes measurable.
	for key, entry := range a.entries {
		if key.session == session && entry.root == root && time.Now().Before(entry.deadline) {
			return key, entry
		}
	}
	return editorAdmissionKey{}, nil
}

func (a *editorAdmissions) declarationCurrent(session string, root int64, deadline time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, entry := a.rootLocked(session, root)
	return entry != nil && entry.committed && entry.confirmed && entry.deadline.Equal(deadline)
}

func (a *editorAdmissions) ready(ctx context.Context, session string, root int64) time.Time {
	a.mu.Lock()
	key, entry := a.rootLocked(session, root)
	a.mu.Unlock()
	if entry == nil {
		return time.Time{}
	}
	select {
	case <-ctx.Done():
		return time.Time{}
	case <-entry.ready:
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() == nil && a.entries[key] == entry && entry.committed && entry.confirmed && time.Now().Before(entry.deadline) {
		return entry.deadline
	}
	return time.Time{}
}

func (a *editorAdmissions) holder(key editorAdmissionKey, token string) *editorAdmission {
	digest := sha256.Sum256([]byte(token))
	a.mu.Lock()
	defer a.mu.Unlock()
	entry := a.entries[key]
	if entry == nil || !entry.committed || !time.Now().Before(entry.deadline) || subtle.ConstantTimeCompare(digest[:], entry.token[:]) != 1 {
		return nil
	}
	return entry
}

func (a *editorAdmissions) confirm(key editorAdmissionKey, entry *editorAdmission, root int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.entries[key] != entry || !entry.committed || entry.root != root || !time.Now().Before(entry.deadline) {
		return false
	}
	if !entry.confirmed {
		entry.confirmed = true
		close(entry.ready)
	}
	return true
}

func (a *editorAdmissions) revoke(key editorAdmissionKey, token string) bool {
	digest := sha256.Sum256([]byte(token))
	a.mu.Lock()
	defer a.mu.Unlock()
	entry := a.entries[key]
	if entry == nil || !time.Now().Before(entry.deadline) || subtle.ConstantTimeCompare(digest[:], entry.token[:]) != 1 {
		return false
	}
	a.discardLocked(key, entry)
	return true
}

func (a *editorAdmissions) discard(key editorAdmissionKey, entry *editorAdmission) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.entries[key] == entry {
		a.discardLocked(key, entry)
	}
}

func (a *editorAdmissions) discardLocked(key editorAdmissionKey, entry *editorAdmission) {
	delete(a.entries, key)
	entry.timer.Stop()
	if !entry.confirmed {
		close(entry.ready)
	}
	if relay := entry.relay; relay != nil {
		relay.wake()
	}
}

const editorCallAdditionLimit = 4096

type editorCall struct {
	ID        string `json:"callId"`
	Tool      string `json:"tool"`
	Arguments string `json:"arguments"`
}

type editorRelay struct {
	start     engine.EditorStart
	call      editorCall
	modelID   string // correlation only; never on the wire
	ready     bool   // arming COMMIT acknowledged
	spent     bool   // irrevocable handoff decision inside the fence
	published bool   // handoff COMMIT and final live check succeeded
	taking    chan struct{}
	settled   bool
	err       error
	done      chan struct{}
	result    json.RawMessage
	digest    [sha256.Size]byte
}

// wake is called under the relay lock by result acceptance or retirement.
func (s *editorRelay) wake() {
	if s.done != nil {
		close(s.done)
		s.done = nil
	}
}

func (a *editorAdmissions) relayCurrent(key editorAdmissionKey, entry *editorAdmission, s *editorRelay) bool {
	return a.entries[key] == entry && entry.relay == s && s.start.Live()
}

func (a *editorAdmissions) armAndWait(start engine.EditorStart) (engine.EditorReceipt, error) {
	var receipt engine.EditorReceipt
	var key editorAdmissionKey
	var entry *editorAdmission
	done := make(chan struct{})
	s := &editorRelay{start: start, done: done}
	settled, err := start.Fence(start.Context, func(modelID string) {
		a.mu.Lock()
		defer a.mu.Unlock()
		k, e := a.rootLocked(start.Session, start.Root)
		if e == nil || !e.committed || !e.confirmed || !e.deadline.Equal(start.Deadline) || e.relay != nil || !start.Live() {
			return
		}
		// ponytail: at most 256 live IDs; no separate index.
		for {
			id := newID()
			if id == modelID {
				continue
			}
			collision := false
			for _, other := range a.entries {
				if other.relay != nil && other.relay.call.ID == id {
					collision = true
					break
				}
			}
			if !collision {
				s.modelID, s.call = modelID, editorCall{id, "orchestrator_capabilities", "{}"}
				break
			}
		}
		key, entry = k, e
		entry.relay = s // provisional, invisible until acknowledged COMMIT
	})
	if entry == nil {
		receipt.Settled = settled
		return receipt, err
	}
	retire := func() { a.discard(key, entry) }
	stopLoss := context.AfterFunc(start.Context, retire)
	stopDrain := context.AfterFunc(start.Drain, retire)
	receipt.Retire = func() {
		stopLoss()
		stopDrain()
		retire()
	}
	a.mu.Lock()
	if err != nil || settled || !a.relayCurrent(key, entry, s) {
		a.mu.Unlock()
		receipt.Settled = settled
		return receipt, err
	}
	s.ready = true
	a.mu.Unlock()

	select {
	case <-done:
	case <-start.Context.Done():
	case <-start.Drain.Done():
	}
	a.mu.Lock()
	taking := s.taking
	a.mu.Unlock()
	if taking != nil {
		// Revoke/expiry can remove a slot while its handoff COMMIT is in
		// flight. Don't mistake uncertainty for a proven pre-handoff loss.
		select {
		case <-taking:
		case <-start.Context.Done():
		case <-start.Drain.Done():
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	receipt.Result, receipt.HandedOff, receipt.Settled = s.result, s.spent, s.settled
	return receipt, s.err
}

// take returns the pre-encoded POST response only after a one-way handoff.
func (a *editorAdmissions) take(ctx context.Context, key editorAdmissionKey, entry *editorAdmission, live liveTurn) ([]byte, error) {
	a.mu.Lock()
	s := entry.relay
	if s == nil || !s.ready || s.taking != nil || s.spent || !a.relayCurrent(key, entry, s) {
		a.mu.Unlock()
		return nil, nil
	}
	call := s.call
	a.mu.Unlock()

	body, err := json.Marshal(struct {
		liveTurn
		EditorCall editorCall `json:"editorCall"`
	}{live, call})
	base, baseErr := json.Marshal(live)
	if err != nil || baseErr != nil || len(body)-len(base) > editorCallAdditionLimit || len(body)+1 >= gatewayBodyLimit {
		return nil, nil
	}
	body = append(body, '\n')
	a.mu.Lock()
	if s.taking != nil || s.spent || !a.relayCurrent(key, entry, s) || ctx.Err() != nil {
		a.mu.Unlock()
		return nil, nil
	}
	s.taking = make(chan struct{})
	a.mu.Unlock()

	settled, err := s.start.Fence(ctx, func(modelID string) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if s.modelID != modelID {
			s.err = engine.ErrFenced
			return
		}
		if ctx.Err() == nil && a.relayCurrent(key, entry, s) {
			s.spent = true
		}
	})
	a.mu.Lock()
	defer a.mu.Unlock()
	close(s.taking)
	s.taking = nil
	s.settled = settled
	s.err = errors.Join(err, s.err)
	if s.err != nil || settled || !s.spent || ctx.Err() != nil || !a.relayCurrent(key, entry, s) {
		if a.entries[key] == entry {
			a.discardLocked(key, entry)
		}
		return nil, s.err
	}
	s.published = true
	return body, nil
}

func editorHexID(id string) bool {
	return len(id) == 32 && strings.Trim(id, "0123456789abcdef") == ""
}

// resultSlot must be called with the relay lock held.
func (a *editorAdmissions) resultSlot(key editorAdmissionKey, entry *editorAdmission, call string) *editorRelay {
	s := entry.relay
	if s == nil || !s.published || s.call.ID != call || !a.relayCurrent(key, entry, s) {
		return nil
	}
	return s
}

func (a *editorAdmissions) postResult(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	key := editorAdmissionKey{r.PathValue("session"), r.PathValue("request")}
	call := r.PathValue("call")
	token, valid := readEditorToken(r.Header)
	if !validID(key.session) || !validID(key.request) || !editorHexID(call) || !valid || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.Error(w, "invalid editor result request", http.StatusBadRequest)
		return
	}
	if token == "" {
		http.NotFound(w, r)
		return
	}
	entry := a.holder(key, token)
	if entry == nil {
		http.NotFound(w, r)
		return
	}
	a.mu.Lock()
	s := a.resultSlot(key, entry, call)
	a.mu.Unlock()
	if s == nil {
		http.NotFound(w, r)
		return
	}

	var result json.RawMessage
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, engine.EditorResultLimit))
	if err == nil {
		result = editorProjection(body)
	}
	digest := sha256.Sum256(body)
	status := http.StatusNoContent
	a.mu.Lock()
	switch {
	case a.resultSlot(key, entry, call) != s:
		status = http.StatusNotFound
	case result == nil || r.Context().Err() != nil:
		status = http.StatusBadRequest
	case s.result == nil:
		s.result, s.digest = result, digest
		s.wake()
	case s.digest != digest:
		status = http.StatusConflict
	}
	a.mu.Unlock()
	switch status {
	case http.StatusNotFound:
		http.NotFound(w, r)
	case http.StatusBadRequest:
		http.Error(w, "invalid editor result request", status)
	default:
		w.WriteHeader(status)
	}
}

var editorLabel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9 ._-]*$`)

func editorProjection(body []byte) json.RawMessage {
	var compact bytes.Buffer
	if json.Compact(&compact, body) != nil || !bytes.Equal(compact.Bytes(), body) || !uniqueEditorFields(body) {
		return nil
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) != nil {
		return nil
	}
	switch {
	case len(obj) == 1 && obj["providers"] != nil:
		var items []json.RawMessage
		if json.Unmarshal(obj["providers"], &items) != nil || items == nil {
			return nil
		}
		type provider struct {
			Label           string `json:"label"`
			CanRunChildTask bool   `json:"canRunChildTask"`
		}
		providers := make([]provider, 0, len(items))
		for _, item := range items {
			var fields map[string]json.RawMessage
			if !uniqueEditorFields(item) || json.Unmarshal(item, &fields) != nil || len(fields) != 2 {
				return nil
			}
			var label string
			flag := string(fields["canRunChildTask"])
			if json.Unmarshal(fields["label"], &label) != nil || !editorLabel.MatchString(label) || strings.HasSuffix(label, " ") || (flag != "true" && flag != "false") {
				return nil
			}
			providers = append(providers, provider{label, flag == "true"})
		}
		encoded, _ := json.Marshal(struct {
			Providers []provider `json:"providers"`
		}{providers})
		return encoded
	case len(obj) == 1 && obj["error"] != nil:
		var reason string
		if json.Unmarshal(obj["error"], &reason) == nil {
			switch reason {
			case "editor tool not started":
				return json.RawMessage(`{"error":"editor tool not started"}`)
			case "editor result rejected":
				return json.RawMessage(`{"error":"editor result rejected"}`)
			}
		}
	case len(obj) == 2 && string(obj["interrupted"]) == "true":
		var note string
		if json.Unmarshal(obj["note"], &note) == nil && note == "may have partially run" {
			return json.RawMessage(`{"interrupted":true,"note":"may have partially run"}`)
		}
	}
	return nil
}

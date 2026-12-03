package tools

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
)

// A call admitted under the old catalog must not reach the peer once Refresh
// has published a new one, even though its closure still names the same tool.
func TestMCPSourceRefreshFencesAdmittedCall(t *testing.T) {
	var version, calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int64
			Method string
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var result any
		switch req.Method {
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
			return
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-11-25", "serverInfo": map[string]string{"name": "f", "version": "1"},
				"capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "probe", "description": []string{"old", "new"}[version.Load()],
				"inputSchema": json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)}}}
		case "tools/call":
			calls.Add(1)
			result = json.RawMessage(`{"content":[{"type":"text","text":"ran"}]}`)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	defer srv.Close()
	raw, _ := json.Marshal(map[string]any{"url": srv.URL + "/mcp", "revision": "v1", "tools": map[string]string{"probe": "safe"}})
	s, old, err := StartMCPSource(t.Context(), t.Context(), "fixture", raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	version.Store(1)
	var next map[string]engine.Tool
	if err := s.Refresh(t.Context(), func(m map[string]engine.Tool) error { next = m; return nil }); err != nil || next == nil {
		t.Fatalf("refresh = %v, published %v", err, next != nil)
	}
	for name, tool := range old {
		if _, err := tool.Run(t.Context(), json.RawMessage(`{}`), ""); err != engine.ErrMCPWithdrawn || calls.Load() != 0 {
			t.Fatalf("stale call: err = %v, peer calls = %d", err, calls.Load())
		}
		if out, err := next[name].Run(t.Context(), json.RawMessage(`{}`), ""); err != nil || calls.Load() != 1 {
			t.Fatalf("fresh call: %v %v, peer calls = %d", out, err, calls.Load())
		}
	}
}

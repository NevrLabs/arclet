package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
)

func TestSessionPageClientContracts(t *testing.T) {
	full := make([]string, engine.SessionPageSize)
	for i := range full {
		full[i] = fmt.Sprintf("s%02d", i)
	}
	for _, tc := range []struct {
		name           string
		ids, next      []string
		cliErr, tuiErr string
		acpRefuses     bool
	}{
		{name: "duplicates", ids: []string{"b", "b"}, tuiErr: "gateway returned an invalid or repeated session ID"},
		{name: "repeated cursor", ids: []string{"after"}, tuiErr: "gateway returned an invalid or repeated session ID", acpRefuses: true},
		{name: "invalid ID", ids: []string{"b", "bad/id"}, cliErr: "gateway returned an invalid session ID", tuiErr: "gateway returned an invalid or repeated session ID", acpRefuses: true},
		{name: "oversize", ids: append(append([]string(nil), full...), "tail"), cliErr: "gateway returned too many sessions", tuiErr: "gateway returned too many sessions", acpRefuses: true},
		{name: "oversize before invalid ID", ids: append([]string{"bad/id"}, full...), cliErr: "gateway returned too many sessions", tuiErr: "gateway returned too many sessions", acpRefuses: true},
		{name: "full last page", ids: full},
		{name: "full page with continuation", ids: full, next: []string{"tail"}},
		{name: "full page with invalid lookahead", ids: full, next: []string{"bad/id"}, acpRefuses: true},
		{name: "full page with repeated lookahead cursor", ids: full, next: []string{full[len(full)-1]}, acpRefuses: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const after = "after"
			home := doctorHome(t)
			t.Setenv("ARCLET_HOME", home)
			ln, err := net.Listen("unix", filepath.Join(home, "gateway.sock"))
			if err != nil {
				t.Fatal(err)
			}
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var ids []string
				switch {
				case r.Method != http.MethodGet || r.URL.Path != "/sessions":
					http.NotFound(w, r)
					return
				case r.URL.RawQuery == "after="+after:
					ids = tc.ids
				case len(tc.ids) == len(full) && r.URL.RawQuery == "after="+full[len(full)-1]:
					ids = tc.next
					if ids == nil {
						ids = []string{}
					}
				default:
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(ids)
			})}
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = server.Serve(ln)
			}()
			t.Cleanup(func() { _ = server.Close(); <-done })
			checkError := func(label, want string, err error) {
				t.Helper()
				if want == "" && err != nil || want != "" && (err == nil || err.Error() != want) {
					t.Errorf("%s: got error %v, want %q", label, err, want)
				}
			}
			var out strings.Builder
			checkError("CLI", tc.cliErr, listSessions(t.Context(), after, &out))
			want := ""
			if tc.cliErr == "" {
				want = strings.Join(tc.ids, "\n") + "\n"
			}
			if out.String() != want {
				t.Error("CLI printed a different page or partial output on refusal")
			}
			client, err := gatewayClient()
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseIdleConnections()
			m := tuiModel{client: client, picker: &tuiPicker{ctx: t.Context()}}
			msg := m.loadPage(after)().(tuiPage)
			checkError("TUI", tc.tuiErr, msg.err)
			if tc.tuiErr == "" && !slices.Equal(msg.ids, tc.ids) {
				t.Error("TUI received a different page")
			}
			p := acpPilot{client: client}
			result, rpcErr := p.listSessions(t.Context(), json.RawMessage(`{"cursor":"after"}`))
			if tc.acpRefuses {
				if result != nil || rpcErr == nil || rpcErr.Code != -32603 || string(rpcErr.Data) != `"Cannot list gateway sessions"` {
					t.Fatal("ACP did not give the expected page refusal")
				}
				return
			}
			if rpcErr != nil {
				t.Fatalf("ACP refused a valid page: %v", rpcErr)
			}
			var page struct {
				Sessions   []struct{ SessionID string }
				NextCursor *string
			}
			body, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(body, &page); err != nil {
				t.Fatal(err)
			}
			if len(page.Sessions) != len(tc.ids) {
				t.Fatal("ACP returned a different page size")
			}
			for i, s := range page.Sessions {
				if s.SessionID != tc.ids[i] {
					t.Fatalf("ACP session %d = %q, want %q", i, s.SessionID, tc.ids[i])
				}
			}
			if len(tc.next) != 0 && (page.NextCursor == nil || *page.NextCursor != tc.ids[len(tc.ids)-1]) || len(tc.next) == 0 && page.NextCursor != nil {
				t.Fatal("ACP continuation does not match the probed page")
			}
		})
	}
}

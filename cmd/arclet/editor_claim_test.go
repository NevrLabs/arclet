package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestEditorFirstAttemptHTTP(t *testing.T) {
	started := make(chan struct{}, 1)
	e, client := editorHTTPFixture(t, func(ctx context.Context, _ json.RawMessage) (io.ReadCloser, error) {
		started <- struct{}{}
		return io.NopCloser(strings.NewReader("fixture answer")), nil
	})
	const token = "0123456789abcdef0123456789abcdef" // synthetic
	call := func(t *testing.T, method, path, body, header string, status int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, "http://arclet"+path, strings.NewReader(body))
		stepMust(t, err)
		if header != "" {
			req.Header.Set(editorTokenHeader, header)
		}
		res, err := client.Do(req)
		stepMust(t, err)
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		stepMust(t, err)
		if res.StatusCode != status {
			t.Fatalf("%s %s = %d, want %d", method, path, res.StatusCode, status)
		}
		return string(b)
	}
	for _, name := range []string{"plain", "holder", "cancel"} {
		t.Run(name, func(t *testing.T) {
			path := "/session/" + name
			header := token
			if name == "plain" {
				header = ""
			}
			ack := call(t, http.MethodPost, path, `{"request":"root","prompt":"hello"}`, header, http.StatusAccepted)
			if strings.Contains(ack, `"editorAccepted":true`) != (header != "") {
				t.Fatal("wrong admission acknowledgment")
			}
			path += "/root"
			if header != "" {
				// Establish that Drive picked this root before testing the wait.
				stepWait(t, "picked first root", func() bool {
					var picked bool
					stepMust(t, e.Pool.QueryRow(t.Context(), `SELECT EXISTS (
						SELECT 1 FROM arclet_core.submission s JOIN arclet_core.attempt a ON a.task_id=s.task_id
						WHERE s.session_id=$1 AND s.request_id='root' AND a.attempt_no=1)`, name).Scan(&picked))
					return picked
				})
				call(t, http.MethodGet, path+"/live", "", token, http.StatusOK)
				select {
				case <-started:
					t.Fatal("model started before matching holder confirmation")
				case <-time.After(150 * time.Millisecond):
				}
				if name == "cancel" {
					call(t, http.MethodPost, path+"/cancel", "", "", http.StatusOK)
					call(t, http.MethodPost, path+"/live", "", token, http.StatusNotFound)
					stepWait(t, "cancelled worker released lease", func() bool {
						var released bool
						stepMust(t, e.Pool.QueryRow(t.Context(), `SELECT runtime_id IS NULL FROM arclet_core.lease WHERE session_id=$1`, name).Scan(&released))
						return released
					})
					select {
					case <-started:
						t.Fatal("model started after cancellation")
					default:
					}
					return
				}
				call(t, http.MethodPost, path+"/live", "", token, http.StatusOK)
			}
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("eligible model did not start")
			}
			stepWait(t, "ordinary text answer", func() bool {
				var answered bool
				stepMust(t, e.Pool.QueryRow(t.Context(), `SELECT EXISTS (
					SELECT 1 FROM arclet_core.task WHERE session_id=$1 AND result->>'text'='fixture answer')`, name).Scan(&answered))
				return answered
			})
		})
	}
}

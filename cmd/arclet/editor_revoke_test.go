package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestEditorRevokeStaged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var a editorAdmissions
		key := editorAdmissionKey{"s", "r"}
		deadline := time.Now().Add(time.Second)
		old := a.stage(key, "old", deadline)
		if old == nil {
			t.Fatal("could not stage original")
		}
		a.bind(key, old, 1)
		ready := make(chan time.Time, 1)
		go func() { ready <- a.ready(t.Context(), "s", 1) }()
		synctest.Wait()
		if !a.revoke(key, "old") || !(<-ready).IsZero() || a.revoke(key, "old") {
			t.Fatal("revoke did not wake and retire the uncommitted entry exactly once")
		}
		replacement := a.stage(key, "new", deadline)
		if replacement == nil {
			t.Fatal("could not stage replacement")
		}
		a.bind(key, replacement, 2)
		a.discard(key, old)
		if a.committed(key, old, 1) || a.revoke(key, "old") || !a.committed(key, replacement, 2) {
			t.Fatal("stale work could promote or remove the replacement")
		}
		if !a.confirm(key, replacement, 2) || a.ready(t.Context(), "s", 2) != deadline || !a.revoke(key, "new") {
			t.Fatal("confirmed entry was not revocable")
		}
		if !a.ready(t.Context(), "s", 2).IsZero() {
			t.Fatal("revoked confirmed entry remained ready")
		}
		if a.stage(key, "expiry", deadline) == nil {
			t.Fatal("could not stage expiry control")
		}
		time.Sleep(time.Until(deadline))
		if a.revoke(key, "expiry") {
			t.Fatal("expired entry accepted revoke")
		}
	})
}

func TestEditorRevokeHTTP(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	opened, release := make(chan struct{}, 1), make(chan struct{})
	e, client := editorHTTPFixture(t, func(ctx context.Context, _ json.RawMessage) (io.ReadCloser, error) {
		opened <- struct{}{}
		select {
		case <-release:
			return io.NopCloser(strings.NewReader("fixture answer")), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	const token = "0123456789abcdef0123456789abcdef" // synthetic
	const other = "fedcba9876543210fedcba9876543210"
	const submit = "/session/revoke"
	const live = submit + "/root/live"
	const revoke = submit + "/root/editor/revoke"
	const prompt = `{"request":"root","prompt":"hello"}`
	call := func(t *testing.T, method, path, body string, status int, tokens ...string) string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, "http://arclet"+path, strings.NewReader(body))
		stepMust(t, err)
		for _, value := range tokens {
			req.Header.Add(editorTokenHeader, value)
		}
		res, err := client.Do(req)
		stepMust(t, err)
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		stepMust(t, err)
		if res.StatusCode != status {
			t.Fatalf("%s %s: HTTP %d, want %d", method, path, res.StatusCode, status)
		}
		if strings.Contains(path, "/editor/revoke") && res.Header.Get("Cache-Control") != "no-store" {
			t.Fatal("private revoke response is cacheable")
		}
		if status == http.StatusNotFound && string(b) != "404 page not found\n" {
			t.Fatal("refusal differs from ordinary not found")
		}
		return string(b)
	}
	if !strings.Contains(call(t, http.MethodPost, submit, prompt, 202, token), `"editorAccepted":true`) {
		t.Fatal("original insert did not acknowledge custody")
	}
	const root = `FROM arclet_core.submission s JOIN arclet_core.task t ON t.id=s.task_id
		WHERE s.session_id='revoke' AND s.request_id='root'`
	stepWait(t, "picked revoke root", func() bool {
		var running bool
		stepMust(t, e.Pool.QueryRow(ctx, `SELECT t.state='running' `+root).Scan(&running))
		return running
	})
	call(t, http.MethodGet, live, "", 200, token)
	for _, tc := range []struct {
		name, path, body string
		status           int
		tokens           []string
	}{
		{"missing", revoke, "", 404, nil},
		{"wrong", revoke, "", 404, []string{other}},
		{"other_root", submit + "/unknown/editor/revoke", "", 404, []string{token}},
		{"other_session", "/session/foreign/root/editor/revoke", "", 404, []string{token}},
		{"repeated", revoke, "", 400, []string{token, token}},
		{"invalid_header", revoke, "", 400, []string{"invalid"}},
		{"invalid_id", submit + "/bad.id/editor/revoke", "", 400, []string{token}},
		{"body", revoke, " ", 400, []string{token}},
		{"query", revoke + "?offset=0", "", 400, []string{token}},
	} {
		t.Run(tc.name, func(t *testing.T) { call(t, http.MethodPost, tc.path, tc.body, tc.status, tc.tokens...) })
	}
	select {
	case <-opened:
		t.Fatal("model opened before exact revoke")
	case <-time.After(150 * time.Millisecond):
	}
	if call(t, http.MethodPost, revoke, "", 204, token) != "" {
		t.Fatal("revoke acknowledgment contained a body")
	}
	select {
	case <-opened:
	case <-ctx.Done():
		t.Fatal("revoke did not wake the unconfirmed root")
	}
	call(t, http.MethodPost, revoke, "", 404, token)
	if strings.Contains(call(t, http.MethodPost, submit, prompt, 202, token), `"editorAccepted"`) {
		t.Fatal("duplicate rearmed revoked custody")
	}
	call(t, http.MethodPost, live, "", 404, token)
	call(t, http.MethodGet, live, "", 200)
	close(release)
	stepWait(t, "original root answered normally", func() bool {
		var settled bool
		stepMust(t, e.Pool.QueryRow(ctx, `SELECT t.state='done' AND coalesce(t.result->>'text'='fixture answer',false)
			AND (SELECT count(*) FROM arclet_core.entry WHERE task_id=t.id AND kind='answer')=1 `+root).Scan(&settled))
		return settled
	})
}

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
)

func TestApprovalOpenHTTP(t *testing.T) {
	dsn := doctorTestDB(t, true)
	pool, err := engine.Connect(t.Context(), dsn, engine.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	mustExec(t, pool, `INSERT INTO arclet_core.session (id) VALUES ('opened')`)
	e := &engine.Engine{Pool: pool}

	check := func(peer *approvalConnection, major int, session, query, body string, wantStatus int, wantBody, wantSession string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/approval/open"+query, strings.NewReader(body)).WithContext(t.Context())
		r.SetPathValue("session", session)
		r.ProtoMajor = major
		if peer != nil {
			r = r.WithContext(context.WithValue(r.Context(), approvalConnKey{}, peer))
		}
		w := httptest.NewRecorder()
		openApproval(w, r, e)
		if w.Code != wantStatus || w.Body.String() != wantBody || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("open %q%s: got %d %q, cache %q; want %d %q, no-store", session, query, w.Code, w.Body.String(), w.Header().Get("Cache-Control"), wantStatus, wantBody)
		}
		if peer != nil && peer.session != wantSession {
			t.Fatalf("open %q%s: bound to %q, want %q", session, query, peer.session, wantSession)
		}
	}

	const notFound = "404 page not found\n"
	const invalid = "invalid approval open\n"
	peer := &approvalConnection{}
	check(peer, 1, "missing", "", "", http.StatusNotFound, notFound, "")
	check(peer, 1, "opened", "", "", http.StatusNoContent, "", "opened")
	pool.Close()

	// Refusals that precede the lookup remain distinguishable when storage is down.
	check(peer, 1, "invalid.id", "?", "nonempty", http.StatusConflict, "approval connection already bound\n", "opened")
	fresh := &approvalConnection{}
	check(nil, 1, "opened", "", "", http.StatusNotFound, notFound, "")
	check(fresh, 2, "opened", "", "", http.StatusNotFound, notFound, "")
	check(fresh, 1, "invalid.id", "", "", http.StatusBadRequest, invalid, "")
	check(fresh, 1, "opened", "?", "", http.StatusBadRequest, invalid, "")
	check(fresh, 1, "opened", "?x=1", "", http.StatusBadRequest, invalid, "")
	check(fresh, 1, "opened", "", "nonempty", http.StatusBadRequest, invalid, "")
	check(fresh, 1, "opened", "", "", http.StatusServiceUnavailable, "approval open unconfirmed\n", "")
}

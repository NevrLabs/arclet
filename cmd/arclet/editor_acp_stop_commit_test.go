package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestACPStopDuringCommit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	e, gateway := editorHTTPFixture(t, func(ctx context.Context, _ json.RawMessage) (io.ReadCloser, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	_, err := e.Pool.Exec(ctx, `
		CREATE FUNCTION arclet_core.fixture_hold_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM pg_catalog.pg_advisory_xact_lock(139471, 1);
			RETURN NULL;
		END;
		$$;
		CREATE CONSTRAINT TRIGGER fixture_hold_commit
		AFTER INSERT ON arclet_core.submission DEFERRABLE INITIALLY DEFERRED
		FOR EACH ROW EXECUTE FUNCTION arclet_core.fixture_hold_commit();`)
	stepMust(t, err)
	lock, err := e.Pool.Begin(ctx)
	stepMust(t, err)
	defer lock.Rollback(context.WithoutCancel(ctx))
	_, err = lock.Exec(ctx, `SELECT pg_catalog.pg_advisory_xact_lock(139471, 1)`)
	stepMust(t, err)
	var locker int32
	stepMust(t, lock.QueryRow(ctx, `SELECT pg_catalog.pg_backend_pid()`).Scan(&locker))

	type admission struct{ path, request, token string }
	var original atomic.Pointer[admission]
	var stops atomic.Int32
	sent := make(chan *admission, 1)
	submit := make(chan int, 1)
	cancelSent, cancelReply := make(chan struct{}, 1), make(chan int, 1)
	client := &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
		if resp := workspaceFixtureReceipt(r); resp != nil {
			return resp, nil
		}
		if r.Method == http.MethodGet && (r.URL.Path == "/skills" || strings.HasPrefix(r.URL.Path, "/skills/")) {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		if r.Method == http.MethodPost && strings.Count(r.URL.Path, "/") == 2 {
			var tr turn
			body, err := r.GetBody()
			if err != nil {
				return nil, err
			}
			err = json.NewDecoder(body).Decode(&tr)
			_ = body.Close()
			if err != nil {
				return nil, err
			}
			token, valid := readEditorToken(r.Header)
			a := &admission{r.URL.Path, tr.Request, token}
			if !validID(a.request) || !valid || token == "" || !original.CompareAndSwap(nil, a) {
				t.Error("invalid or repeated fixture admission")
				return nil, io.ErrUnexpectedEOF
			}
			// The server can still finish a delivered request after the caller loses its wait.
			forward := r.Clone(ctx)
			forward.Body, err = r.GetBody()
			if err != nil {
				return nil, err
			}
			_ = r.Body.Close()
			go func() {
				res, err := gateway.Do(forward)
				status := 0
				if err == nil {
					status = res.StatusCode
					_ = res.Body.Close()
				}
				submit <- status
			}()
			sent <- a
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		if a := original.Load(); a != nil && r.Method == http.MethodPost && r.URL.Path == a.path+"/"+a.request+"/cancel" && r.ContentLength == 0 && len(r.Header.Values(editorTokenHeader)) == 0 && stops.Add(1) == 1 {
			cancelSent <- struct{}{}
			res, err := gateway.Do(r)
			status := 0
			if err == nil {
				status = res.StatusCode
			}
			cancelReply <- status
			return res, err
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/model/input-capabilities") {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/status") {
			// The real gateway meters the session; no turn was dispatched here.
			return gateway.Do(r)
		}
		t.Error("unexpected gateway traffic: want only original admission and exact Cancel")
		return nil, io.ErrUnexpectedEOF
	})}
	in, input := io.Pipe()
	output, out := io.Pipe()
	closePipes := func() { input.Close(); output.Close(); in.Close(); out.Close() }
	defer closePipes()
	defer context.AfterFunc(ctx, closePipes)()
	var diagnostic bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- runACP(ctx, client, in, out, &diagnostic) }()
	p := &acpPeer{t: t, send: json.NewEncoder(input), recv: bufio.NewReader(output)}
	p.write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]int{"protocolVersion": 1}})
	p.until(1)
	p.write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{
		"cwd": "/", "mcpServers": json.RawMessage(`[{"type":"acp","name":"t3-code","serverId":"t3-code"}]`),
	}})
	var open struct{ Result struct{ SessionID string } }
	stepMust(t, json.Unmarshal(p.until(2)[0], &open))
	session := open.Result.SessionID
	p.prompt(3, session)
	var a *admission
	select {
	case a = <-sent:
	case <-ctx.Done():
		t.Fatal("admission did not reach transport")
	}
	if a.path != "/session/"+session {
		t.Fatal("admission did not use the exact session")
	}
	blocked := func() bool {
		var waiting bool
		stepMust(t, e.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_stat_activity
			WHERE datname=current_database() AND lower(query)='commit' AND wait_event_type='Lock'
			AND $1::integer = ANY(pg_catalog.pg_blocking_pids(pid)))`, locker).Scan(&waiting))
		return waiting
	}
	stepWait(t, "admission blocked in COMMIT", blocked)
	params := map[string]string{"sessionId": session}
	p.write(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": params})
	p.write(map[string]any{"jsonrpc": "2.0", "id": 9, "method": "session/cancel", "params": params})
	p.until(9)
	if stops.Load() != 0 {
		t.Fatal("Stop crossed the local posted barrier before EOF")
	}
	stepMust(t, input.Close())
	select {
	case <-cancelSent:
	case <-ctx.Done():
		t.Fatal("captured Stop did not send Cancel after EOF")
	}
	select {
	case status := <-cancelReply:
		if !blocked() {
			t.Fatal("fixture lost the COMMIT barrier before the Cancel reply")
		}
		t.Fatalf("Cancel returned HTTP %d while its admission COMMIT was still blocked", status)
	case <-time.After(250 * time.Millisecond):
	}
	if !blocked() {
		t.Fatal("fixture lost the COMMIT barrier before release")
	}
	stepMust(t, lock.Commit(ctx))
	for _, reply := range []struct {
		name string
		ch   <-chan int
		want int
	}{{"admit", submit, 202}, {"cancel", cancelReply, 200}} {
		select {
		case status := <-reply.ch:
			if status != reply.want {
				t.Fatalf("%s returned HTTP %d, want %d", reply.name, status, reply.want)
			}
		case <-ctx.Done():
			t.Fatalf("%s did not return after COMMIT release", reply.name)
		}
	}
	select {
	case err := <-done:
		stepMust(t, err)
	case <-ctx.Done():
		t.Fatal("ACP did not return after captured Cancel finished")
	}
	var settled bool
	stepMust(t, e.Pool.QueryRow(ctx, `SELECT t.state='done' AND coalesce(t.result @> '{"cancelled":true}',false)
		AND (SELECT count(*) FROM arclet_core.submission WHERE session_id=$1)=1
		AND NOT EXISTS (SELECT 1 FROM arclet_core.entry WHERE task_id=t.id AND kind='answer')
		FROM arclet_core.submission s JOIN arclet_core.task t ON t.id=s.task_id
		WHERE s.session_id=$1 AND s.request_id=$2`, session, a.request).Scan(&settled))
	if !settled || stops.Load() != 1 || !strings.Contains(diagnostic.String(), "arclet history "+session+" "+a.request) || strings.Contains(diagnostic.String(), a.token) {
		t.Fatal("captured Stop did not settle the exact original root without an answer and retain a private recovery hint")
	}
}

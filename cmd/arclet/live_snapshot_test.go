package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type liveSnapshotTrace func(context.Context, pgx.TraceQueryStartData)

func (f liveSnapshotTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	f(ctx, q)
	return ctx
}

func (liveSnapshotTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestLiveReadSharesSnapshotWithCards(t *testing.T) {
	dsn := doctorTestDB(t, true)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	writer, err := engine.Connect(ctx, dsn, engine.DefaultLimits)
	stepMust(t, err)
	defer writer.Close()
	_, err = writer.Exec(ctx, `INSERT INTO arclet_core.session (id) VALUES ('s')`)
	stepMust(t, err)
	var root, child int64
	err = writer.QueryRow(ctx, `INSERT INTO arclet_core.task (session_id,kind,state,input)
		VALUES ('s','turn','running','{"prompt":"question"}') RETURNING id`).Scan(&root)
	stepMust(t, err)
	_, err = writer.Exec(ctx, `INSERT INTO arclet_core.submission (session_id,request_id,payload_hash,task_id)
		VALUES ('s','snapshot',decode('00','hex'),$1)`, root)
	stepMust(t, err)
	err = writer.QueryRow(ctx, `INSERT INTO arclet_core.task (session_id,parent_id,kind,state,input)
		VALUES ('s',$1,'tool','ready','{"tool":"read_file"}') RETURNING id`, root).Scan(&child)
	stepMust(t, err)

	cfg := writer.Config()
	cfg.MaxConns = 1
	var intervened bool
	var writeErr error
	cfg.ConnConfig.Tracer = liveSnapshotTrace(func(ctx context.Context, q pgx.TraceQueryStartData) {
		if intervened || !strings.Contains(q.SQL, "JOIN arclet_core.task c ON c.parent_id=s.task_id") {
			return
		}
		// The root query has completed, but the cards query has not started.
		// Commit both updates on another connection before allowing the read.
		intervened = true
		tag, err := writer.Exec(ctx, `UPDATE arclet_core.task
			SET state=CASE WHEN id=$1 THEN 'done' ELSE 'faulted' END
			WHERE id IN ($1,$2)`, root, child)
		writeErr = err
		if err == nil && tag.RowsAffected() != 2 {
			t.Error("the intervening update did not change both fixture rows")
		}
	})
	reader, err := pgxpool.NewWithConfig(ctx, cfg)
	stepMust(t, err)
	defer reader.Close()
	e := &engine.Engine{Pool: reader, Lim: engine.DefaultLimits}
	read := func() liveTurn {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/session/s/snapshot/live", nil)
		req.SetPathValue("session", "s")
		req.SetPathValue("request", "snapshot")
		rec := httptest.NewRecorder()
		readLive(rec, req, e, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("live snapshot returned HTTP %d", rec.Code)
		}
		var got liveTurn
		stepMust(t, json.Unmarshal(rec.Body.Bytes(), &got))
		return got
	}
	first := read()
	if !intervened {
		t.Fatal("the intervening write never reached the root/card boundary")
	}
	stepMust(t, writeErr)
	if first.State != "running" || len(first.Tools) != 1 || first.Tools[0].Status != "pending" {
		t.Fatalf("first snapshot mixed revisions: turn=%s cards=%v", first.State, first.Tools)
	}
	next := read()
	if next.State != "done" || len(next.Tools) != 1 || next.Tools[0].Status != "failed" || next.Tools[0].ID != first.Tools[0].ID {
		t.Fatalf("next snapshot did not see the committed update: turn=%s cards=%v", next.State, next.Tools)
	}
}

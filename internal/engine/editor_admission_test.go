package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestSubmitTurnOnce(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "worker", fastLimits())
	must(t, e.CreateSession(ctx, "s"))
	t.Run("duplicate", func(t *testing.T) {
		id, inserted, err := e.SubmitTurnOnce(ctx, "s", "plain", "hello", "")
		must(t, err)
		if id == 0 || !inserted {
			t.Fatalf("new turn: id=%d inserted=%t", id, inserted)
		}
		got, inserted, err := e.SubmitTurnOnce(ctx, "s", "plain", "hello", "changed skill")
		must(t, err)
		if got != id || inserted {
			t.Errorf("duplicate turn: id=%d want=%d inserted=%t", got, id, inserted)
		}
		_, inserted, err = e.SubmitTurnOnce(ctx, "s", "plain", "different prompt", "")
		if !errors.Is(err, ErrConflict) || inserted {
			t.Errorf("conflicting turn: inserted=%t err=%v", inserted, err)
		}
		wantEq(t, "original input", q[string](t, e, `SELECT input->>'prompt' FROM arclet_core.task WHERE id=$1`, id), `hello`)
	})
	t.Run("lost_commit_reply", func(t *testing.T) {
		var dropped atomic.Int32
		cfg := e.Pool.Config()
		dial := cfg.ConnConfig.DialFunc
		cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := dial(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &dropCommitReply{Conn: c, dropped: &dropped}, nil
		}
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		must(t, err)
		t.Cleanup(pool.Close)
		fault := &Engine{Pool: pool}
		_, inserted, err := fault.SubmitTurnOnce(ctx, "s", "lost", "hello", "")
		wantEq(t, "discarded COMMIT replies", dropped.Load(), int32(1))
		if err == nil || inserted {
			t.Errorf("lost COMMIT reply: inserted=%t err=%v", inserted, err)
		}
		// Use an unaffected connection to prove the COMMIT actually happened.
		id := q[int64](t, e, `SELECT task_id FROM arclet_core.submission WHERE session_id='s' AND request_id='lost'`)
		got, inserted, err := e.SubmitTurnOnce(ctx, "s", "lost", "hello", "")
		must(t, err)
		if got != id || inserted {
			t.Errorf("recovered turn: id=%d want=%d inserted=%t", got, id, inserted)
		}
		wantEq(t, "one inbox/outbox pair", q[int](t, e, `SELECT count(*)::int FROM arclet_core.entry e
			JOIN arclet_core.outbox o ON o.entry_id=e.id WHERE e.task_id=$1 AND e.kind='inbox'`, id), 1)
	})
}

// On the disposable Unix socket, send COMMIT normally but hide its reply.
// Read first so the server has answered before the test drops the connection.
type dropCommitReply struct {
	net.Conn
	drop    atomic.Bool
	dropped *atomic.Int32
}

func (c *dropCommitReply) Write(b []byte) (int, error) {
	commit, _ := (&pgproto3.Query{String: "commit"}).Encode(nil)
	if bytes.Equal(b, commit) {
		c.drop.Store(true)
	}
	return c.Conn.Write(b)
}

func (c *dropCommitReply) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 && c.drop.Swap(false) {
		c.dropped.Add(1)
		_ = c.Conn.Close()
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

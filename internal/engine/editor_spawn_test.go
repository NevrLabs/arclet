package engine

import (
	"context"
	"net"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestSpawnCommitReceipt(t *testing.T) {
	for _, mode := range []string{"committed", "stopped", "lost_commit_reply"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			e := newEngine(t, newDB(t), "worker", fastLimits())
			must(t, e.CreateSession(ctx, "s"))
			id, err := e.SubmitTurn(ctx, "s", "r", "hello", "")
			must(t, err)
			lease, err := e.Acquire(ctx, "s")
			must(t, err)
			root, err := lease.pick(ctx)
			must(t, err)
			if root == nil || root.id != id {
				t.Fatal("fixture root was not picked")
			}

			if mode == "stopped" {
				must(t, e.Cancel(ctx, "s", "r"))
			}
			var dropped atomic.Int32
			if mode == "lost_commit_reply" {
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
				// Swap only the transaction transport, not the lease identity.
				lease.e = &Engine{Pool: pool, Runtime: e.Runtime}
			}

			child, err := lease.finishWithChild(ctx, root, Spawn(nil, "tool", toolInput{Tool: editorToolName}), nil)
			if mode == "lost_commit_reply" {
				wantEq(t, "discarded COMMIT replies", dropped.Load(), int32(1))
				if err == nil {
					t.Fatal("lost COMMIT reply returned no error")
				}
			} else {
				must(t, err)
			}
			stored := q[int64](t, e, `SELECT coalesce(max(id),0) FROM arclet_core.task
				WHERE parent_id=$1 AND session_id='s' AND kind='tool' AND input->>'tool'=$2`, id, editorToolName)
			if mode == "stopped" {
				wantEq(t, "no child inserted", stored, int64(0))
				wantJSON(t, e, id, `{"cancelled":true}`)
			} else {
				if stored == 0 {
					t.Fatal("spawn did not commit")
				}
				wantEq(t, "parent waiting", taskState(t, e, id), "waiting")
				wantEq(t, "picked attempt closed", attempts(t, e, id), "done")
			}
			if mode == "committed" {
				wantEq(t, "receipt identifies exact committed child", child, stored)
			} else {
				wantEq(t, "no child receipt", child, int64(0))
			}
		})
	}
}

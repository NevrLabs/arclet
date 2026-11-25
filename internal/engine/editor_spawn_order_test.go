package engine

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Only the connection that starts the exact reserved insert may drop its COMMIT reply.
type spawnOrderConn struct {
	dropCommitReply
	armed atomic.Bool
}

func (c *spawnOrderConn) Write(b []byte) (int, error) {
	if c.armed.Load() {
		return c.dropCommitReply.Write(b)
	}
	return c.Conn.Write(b)
}

type spawnOrderTrace struct {
	root    int64
	onSpawn func(*pgx.Conn)
}

func (tr spawnOrderTrace) TraceQueryStart(ctx context.Context, c *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(q.SQL, "INSERT INTO arclet_core.task(session_id, parent_id, kind, input)") &&
		len(q.Args) == 4 && q.Args[0] == "s" && q.Args[1] == tr.root && q.Args[2] == "tool" {
		if raw, ok := q.Args[3].(json.RawMessage); ok {
			var in toolInput
			if json.Unmarshal(raw, &in) == nil && in.Tool == editorToolName && string(in.Args) == "{}" {
				tr.onSpawn(c)
			}
		}
	}
	return ctx
}

func (spawnOrderTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestEditorSpawnOrder(t *testing.T) {
	for _, order := range []string{"revoke_first", "cancel_first", "same_phase_retry", "takeover", "spawn_then_revoke", "spawn_then_cancel", "lost_spawn_ack"} {
		t.Run(order, func(t *testing.T) {
			ctx := t.Context()
			dsn := newDB(t)
			e := newEngine(t, dsn, "worker", fastLimits())
			read := newEngine(t, dsn, "observer", fastLimits())
			must(t, e.CreateSession(ctx, "s"))
			root, err := e.SubmitTurn(ctx, "s", "r", "spawn order fixture", "")
			must(t, err)
			lease, err := e.Acquire(ctx, "s")
			must(t, err)
			defer lease.Release(ctx)
			deadline := time.Now().Add(30 * time.Second)
			var revoked atomic.Bool
			e.EditorReady = func(_ context.Context, s string, id int64) time.Time {
				if s == "s" && id == root {
					return deadline
				}
				return time.Time{}
			}
			e.EditorDeclarationCurrent = func(s string, id int64, original time.Time) bool {
				return s == "s" && id == root && original.Equal(deadline) && !revoked.Load() && time.Now().Before(deadline)
			}
			model := &toolModel{step: oneRound(callJSON("exact", editorToolName, "{}"))}
			e.Model = model
			pickRoot := func(phase, attempt int) *task {
				t.Helper()
				picked, err := lease.pick(ctx)
				must(t, err)
				if picked == nil || picked.id != root || picked.phase != phase || picked.attempt != attempt {
					t.Fatalf("expected exact root at phase %d attempt %d", phase, attempt)
				}
				return picked
			}
			must(t, lease.runAdmission(ctx, pickRoot(0, 1)))
			wantEq(t, "initial model opens", model.requests(), 1)
			wantEq(t, "initial declarations", len(model.reqs[0].Tools), 1)
			wantEq(t, "initial declaration name", model.reqs[0].Tools[0].Function.Name, editorToolName)
			var inserts, dropped atomic.Int32
			if order == "spawn_then_revoke" || order == "lost_spawn_ack" {
				cfg := e.Pool.Config()
				cfg.ConnConfig.Tracer = spawnOrderTrace{root: root, onSpawn: func(c *pgx.Conn) {
					inserts.Add(1)
					if order == "spawn_then_revoke" {
						revoked.Store(true)
					} else if wire, ok := c.PgConn().Conn().(*spawnOrderConn); ok {
						wire.armed.Store(true)
					}
				}}
				if order == "lost_spawn_ack" {
					dial := cfg.ConnConfig.DialFunc
					cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
						c, err := dial(ctx, network, addr)
						if err != nil {
							return nil, err
						}
						return &spawnOrderConn{dropCommitReply: dropCommitReply{Conn: c, dropped: &dropped}}, nil
					}
				}
				pool, err := pgxpool.NewWithConfig(ctx, cfg)
				must(t, err)
				t.Cleanup(pool.Close)
				original := e.Pool
				e.Pool = pool
				defer func() { e.Pool = original }()
			}
			newOwner := func() *Lease {
				t.Helper()
				expire(t, read, "s")
				// Keep the live lookup available: only lease-local origin is lost.
				read.Model, read.EditorReady, read.EditorDeclarationCurrent = model, e.EditorReady, e.EditorDeclarationCurrent
				other, err := read.Acquire(ctx, "s")
				must(t, err)
				if other.Gen <= lease.Gen {
					t.Fatal("fixture did not acquire a newer lease generation")
				}
				return other
			}
			if order == "takeover" {
				// Take over a ready phase: attempt arithmetic is still eligible.
				lease = newOwner()
				defer lease.Release(ctx)
			}
			pending := pickRoot(1, 2)
			switch order {
			case "revoke_first":
				revoked.Store(true)
			case "cancel_first":
				must(t, read.Cancel(ctx, "s", "r"))
			case "same_phase_retry":
				must(t, lease.interruptSelf(ctx, pending))
				pending = pickRoot(1, 3)
			}
			// Bypass admission's preflight in the Cancel-first case so finish's
			// durable running-root fence must see the committed cancellation.
			if order == "cancel_first" {
				err = lease.run(ctx, pending)
			} else {
				err = lease.runAdmission(ctx, pending)
			}
			if order != "lost_spawn_ack" {
				must(t, err)
			}
			if !time.Now().Before(deadline) {
				t.Fatal("fixture crossed the original custody deadline")
			}
			childCount := func() int {
				return q[int](t, read, `SELECT count(*)::int FROM arclet_core.task
					WHERE session_id='s' AND parent_id=$1 AND kind='tool' AND input->>'tool'=$2`, root, editorToolName)
			}
			spawned := order == "spawn_then_revoke" || order == "spawn_then_cancel" || order == "lost_spawn_ack"
			if spawned {
				wantEq(t, "exact reserved child committed before the next pick", childCount(), 1)
				wantEq(t, "root waiting", taskState(t, read, root), "waiting")
				wantEq(t, "no continuation opened yet", model.requests(), 1)
				if order == "spawn_then_revoke" || order == "lost_spawn_ack" {
					wantEq(t, "exact insert traced", inserts.Load(), int32(1))
				}
				stored := q[int64](t, read, `SELECT id FROM arclet_core.task
					WHERE session_id='s' AND parent_id=$1 AND kind='tool' AND input->>'tool'=$2`, root, editorToolName)
				wantEq(t, "no reserved intent before the next pick", q[int](t, read,
					`SELECT count(*)::int FROM arclet_core.intent WHERE task_id=$1`, stored), 0)
				wantEq(t, "lease-local allowance spent", lease.editorSpawnSpent, true)
				if order != "lost_spawn_ack" {
					wantEq(t, "acknowledged receipt identifies the stored child", lease.editorChild, stored)
				}
			} else {
				wantEq(t, "no reserved spawn after denial", childCount(), 0)
				wantEq(t, "no receipt after denial or stop", lease.editorChild, int64(0))
			}
			if order == "lost_spawn_ack" {
				wantEq(t, "no receipt before takeover after lost reply", lease.editorChild, int64(0))
				wantEq(t, "discarded spawn COMMIT reply", dropped.Load(), int32(1))
				if err == nil {
					t.Fatal("lost spawn acknowledgement reported success")
				}
				lease = newOwner()
				defer lease.Release(ctx)
			}
			if order == "spawn_then_cancel" {
				child := q[int64](t, read, `SELECT id FROM arclet_core.task WHERE parent_id=$1 AND input->>'tool'=$2`, root, editorToolName)
				must(t, read.Cancel(ctx, "s", "r"))
				wantJSON(t, read, child, `{"cancelled":true}`)
				wantEq(t, "cancelled before child pick", attempts(t, read, child), "")
			}
			must(t, lease.Drive(ctx))
			if order == "cancel_first" || order == "spawn_then_cancel" {
				wantJSON(t, read, root, `{"cancelled":true}`)
				wantEq(t, "no answer after Cancel", q[int](t, read, `SELECT count(*)::int FROM arclet_core.entry
					WHERE task_id=$1 AND kind='answer'`, root), 0)
			} else {
				wantJSON(t, read, root, `{"text":"exact={\"error\":\"tool not offered\"}"}`)
			}
			if spawned {
				wantEq(t, "no second reserved child", childCount(), 1)
			}
			wantEq(t, "no reserved intent", q[int](t, read, `SELECT count(*)::int FROM arclet_core.intent i
				JOIN arclet_core.task c ON c.id=i.task_id WHERE c.parent_id=$1`, root), 0)
		})
	}
}

package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/jackc/pgx/v5"
)

const (
	b6QueueBot     = "100000000000000001"
	b6QueueChannel = "100000000000000002"
	b6QueueHuman   = "100000000000000003"
	b6QueueMessage = "100000000000000004"
	b6QueuePrompt  = "synthetic DM prompt"
	b6QueueReply   = "synthetic DM reply"
)

// TestMessagingQueue exercises admission and fenced answer settlement only.
// The future migration owns these relations; the fixture never creates them,
// writes receipts, or starts dispatch. A partial catalog is a setup failure.
func TestMessagingQueue(t *testing.T) {
	for _, mode := range []string{"committed", "ordinary", "aborted"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			dsn := newDB(t)
			e := newEngine(t, dsn, "b6-worker", fastLimits())
			read := newEngine(t, dsn, "b6-observer", fastLimits())
			const session = "b6-session"
			must(t, e.CreateSession(ctx, session))
			relations := q[int](t, read, `SELECT count(*)::int FROM unnest(ARRAY[
				to_regclass('arclet_core.messaging_route'), to_regclass('arclet_core.messaging_ingress'),
				to_regclass('arclet_core.delivery_receipt')]) AS r(rel) WHERE rel IS NOT NULL`)
			if relations != 0 && relations != 3 {
				t.Fatalf("incomplete messaging catalog: %d of 3 relations", relations)
			}
			hasSchema := relations == 3
			t.Logf("setup: migrated disposable database, messaging catalog %d/3", relations)

			routed := mode != "ordinary"
			requestID := "ordinary-turn"
			if routed {
				requestID = "msg-" + b6QueueMessage
			}
			intent := func(prompt string) json.RawMessage {
				if !routed {
					return mustJSON(prompt)
				}
				return mustJSON(map[string]string{"text": prompt, "author_id": b6QueueHuman})
			}
			admit := func(prompt string, seed bool) (int64, bool, error) {
				var root int64
				var inserted bool
				err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
					var err error
					request := intent(prompt)
					root, inserted, err = e.submitTx(ctx, tx, session, requestID, TurnKind, mustJSON(prompt), request, nil, false, false)
					if err != nil || !inserted || !seed {
						return err
					}
					// Manual seed of already accepted lineage, not an ingress test.
					if _, err := tx.Exec(ctx, `INSERT INTO arclet_core.messaging_route
						(bot_id, channel_id, human_id, session_id, enabled) VALUES ($1,$2,$3,$4,true)`,
						b6QueueBot, b6QueueChannel, b6QueueHuman, session); err != nil {
						return err
					}
					hash := sha256.Sum256(request)
					_, err = tx.Exec(ctx, `INSERT INTO arclet_core.messaging_ingress
						(bot_id, channel_id, message_id, author_id, intent_hash, root_task_id)
						VALUES ($1,$2,$3,$4,$5,$6)`, b6QueueBot, b6QueueChannel, b6QueueMessage, b6QueueHuman, hash[:], root)
					return err
				})
				return root, inserted, err
			}
			root, inserted, err := admit(b6QueuePrompt, routed && hasSchema)
			must(t, err)
			wantEq(t, "fresh committed admission", inserted, true)
			wantEq(t, "submission identifies original root", q[int64](t, read, `SELECT s.task_id
				FROM arclet_core.submission s JOIN arclet_core.task t ON t.id=s.task_id
				WHERE s.session_id=$1 AND s.request_id=$2 AND t.session_id=$1 AND t.kind=$3 AND t.parent_id IS NULL`,
				session, requestID, TurnKind), root)
			ready, err := e.ReadySessions(ctx)
			must(t, err)
			wantEq(t, "ready sessions", strings.Join(ready, ","), session)
			t.Log("setup: original TurnKind admission committed and ready")

			calls := 0
			model := recordingModel(t, []testMessage{{"user", b6QueuePrompt}}, b6QueueReply)
			e.Model = fixtureModel(func(ctx context.Context, in json.RawMessage) (io.ReadCloser, error) {
				calls++
				s, err := model.Open(ctx, in)
				if err != nil || mode != "aborted" {
					return s, err
				}
				return io.NopCloser(io.MultiReader(s, iotest.ErrReader(errors.New("synthetic stream failure")))), nil
			})
			lease, err := e.Acquire(ctx, session)
			must(t, err)
			defer lease.Release(ctx)
			must(t, lease.Drive(ctx))
			wantEq(t, "model opens", calls, 1)
			wantEq(t, "original root state", taskState(t, read, root), "done")
			receiptCount := func() int {
				if !hasSchema {
					return 0 // No visible rows only after the catalog probe succeeded.
				}
				return q[int](t, read, `SELECT count(*)::int FROM arclet_core.delivery_receipt`)
			}
			result, kind := `{"text":"`+b6QueueReply+`"}`, "answer"
			if mode == "aborted" {
				result, kind = `{"error":"synthetic stream failure"}`, "aborted"
				wantEq(t, "answer rows for aborted root", q[int](t, read, `SELECT count(*)::int
					FROM arclet_core.entry WHERE task_id=$1 AND kind='answer'`, root), 0)
			}
			wantJSON(t, read, root, result)
			wantEq(t, "committed "+kind+" entries for original root", q[int](t, read, `SELECT count(*)::int
				FROM arclet_core.entry WHERE task_id=$1 AND kind=$2`, root, kind), 1)
			entry := q[int64](t, read, `SELECT id FROM arclet_core.entry
				WHERE task_id=$1 AND session_id=$2 AND kind=$3 AND body->>'text'=$4`, root, session, kind, b6QueueReply)
			wantEq(t, "committed "+kind+" outbox entries", q[int](t, read,
				`SELECT count(*)::int FROM arclet_core.outbox WHERE entry_id=$1`, entry), 1)
			t.Logf("setup: original root done with exact %s result and committed transcript outbox", kind)
			if mode != "committed" {
				wantEq(t, "delivery receipts for "+mode+" turn", receiptCount(), 0)
				return
			}

			queuedReceiptCount := func() int {
				if !hasSchema {
					return 0
				}
				return q[int](t, read, `SELECT count(*)::int FROM arclet_core.delivery_receipt
					WHERE root_task_id=$1 AND answer_entry_id=$2 AND state='queued'`, root, entry)
			}
			// First behavioral assertion: unchanged bytes reach this with zero.
			wantEq(t, "queued delivery receipts for committed answer", queuedReceiptCount(), 1)

			// GREEN continuation: the only receipt is queued (not sent, delivered,
			// or failed) and bound to the original accepted route and message.
			wantEq(t, "all delivery receipts", receiptCount(), 1)
			wantEq(t, "receipt has exact accepted ingress and answer lineage", q[int](t, read, `SELECT count(*)::int
				FROM arclet_core.delivery_receipt d JOIN arclet_core.messaging_ingress i
				USING (bot_id, channel_id, message_id, root_task_id)
				JOIN arclet_core.messaging_route r USING (bot_id, channel_id)
				WHERE d.root_task_id=$1 AND d.answer_entry_id=$2 AND d.state='queued'
				AND r.session_id=$3 AND i.bot_id=$4 AND i.channel_id=$5 AND i.message_id=$6
				AND i.author_id=$7 AND r.human_id=$7`, root, entry, session, b6QueueBot, b6QueueChannel, b6QueueMessage, b6QueueHuman), 1)
			replayed, inserted, err := admit(b6QueuePrompt, false)
			must(t, err)
			wantEq(t, "duplicate returns original root", replayed, root)
			wantEq(t, "duplicate admitted", inserted, false)
			_, inserted, err = admit("changed synthetic message", false)
			wantEq(t, "changed intent conflicts", errors.Is(err, ErrConflict), true)
			wantEq(t, "conflict admitted", inserted, false)
			must(t, lease.Drive(ctx))
			wantEq(t, "model opens after replay and conflict", calls, 1)
			wantEq(t, "queued receipts for original answer after replay and conflict", queuedReceiptCount(), 1)
			wantEq(t, "all receipts after replay and conflict", receiptCount(), 1)
		})
	}
}

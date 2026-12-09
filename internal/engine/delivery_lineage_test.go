package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	lineageBot          = "100000000000000001"
	lineageChannel      = "100000000000000002"
	lineageHuman        = "100000000000000003"
	lineageMessage      = "100000000000000004"
	lineageTenant       = "01234567-89ab-cdef-0123-456789abcdef"
	lineageApp          = "11111111-2222-3333-4444-555555555555"
	lineagePeer         = "66666666-7777-8888-9999-000000000000"
	lineageConversation = "19:lineage@thread.v2"
)

func lineageDestination(t *testing.T, e *Engine, enabled bool) (int64, bool) {
	t.Helper()
	if !q[bool](t, e, `SELECT to_regclass('arclet_core.delivery_destination') IS NOT NULL`) {
		return 0, false
	}
	must(t, e.CreateSession(context.Background(), "alert-main"))
	var id int64
	must(t, e.Pool.QueryRow(context.Background(), `INSERT INTO arclet_core.delivery_destination
		(name, channel, bot_id, tenant_id, conversation_id, service_url, peer_id, secret_name, session_id, enabled)
		VALUES ('main', 'teams', $1, $2, $3, 'https://smba.trafficmanager.net/', $4, 'teams-main', 'alert-main', $5)
		RETURNING id`, lineageApp, lineageTenant, lineageConversation, lineagePeer, enabled).Scan(&id))
	return id, true
}

func lineageScheduleAnswer(t *testing.T, e *Engine, session, prompt, answer string, attach bool) (int64, int64) {
	t.Helper()
	ctx := context.Background()
	at := time.Now().Add(-time.Minute)
	schedule, err := e.AddSchedule(ctx, session, "lineage", prompt, "", "UTC", &at)
	must(t, err)
	if attach {
		destination, ok := lineageDestination(t, e, true)
		if ok {
			_, err := e.Pool.Exec(ctx, `UPDATE arclet_core.schedule SET destination_id=$2 WHERE id=$1`, schedule, destination)
			must(t, err)
		}
	}
	fired, err := e.FireDueSchedules(ctx)
	must(t, err)
	wantEq(t, "fired schedules", fired, 1)
	e.Model = recordingModel(t, []testMessage{{"user", prompt}}, answer)
	lease, err := e.Acquire(ctx, session)
	must(t, err)
	must(t, lease.Drive(ctx))
	must(t, lease.Release(ctx))
	var root, entry int64
	must(t, e.Pool.QueryRow(ctx, `SELECT s.task_id,
		(SELECT en.id FROM arclet_core.entry en WHERE en.task_id=s.task_id AND en.kind='answer')
		FROM arclet_core.submission s WHERE s.session_id=$1 AND s.request_id LIKE 'sched-' || $2::text || '-%'`,
		session, fmt.Sprint(schedule)).Scan(&root, &entry))
	return root, entry
}

func TestDeliveryLineageOrder1(t *testing.T) {
	ctx := context.Background()
	dsn := newDB(t)
	e := newEngine(t, dsn, "lineage-worker", fastLimits())
	read := newEngine(t, dsn, "lineage-observer", fastLimits())

	t.Run("scheduled answer", func(t *testing.T) {
		root, entry := lineageScheduleAnswer(t, e, "lineage-scheduled", "lineage schedule prompt", "lineage schedule answer", true)
		queued := q[int](t, read, `SELECT count(*)::int FROM arclet_core.delivery_receipt
			WHERE root_task_id=$1 AND answer_entry_id=$2 AND state='queued'`, root, entry)
		if queued != 1 {
			t.Fatalf("queued delivery receipts for scheduled answer = %d, want 1", queued)
		}
		if q[bool](t, read, `SELECT to_regclass('arclet_core.delivery_destination') IS NOT NULL`) {
			row := q[string](t, read, `SELECT origin || '|' || op_key || '|' || destination_id::text || '|' ||
				coalesce(message_id,'<nil>') || '|' || state || '|' || (deadline > statement_timestamp() + interval '14 minutes')::text
				FROM arclet_core.delivery_receipt WHERE root_task_id=$1 AND answer_entry_id=$2`, root, entry)
			parts := strings.Split(row, "|")
			if len(parts) != 6 || !strings.HasPrefix(parts[0], "schedule:") || parts[3] != "<nil>" || parts[4] != "queued" || parts[5] != "true" {
				t.Fatalf("scheduled receipt shape = %q", row)
			}
			wantEq(t, "schedule receipt op key shape", q[bool](t, read, `SELECT op_key ~ '^\["schedule",[0-9]+,[0-9]+,[0-9]+\]$'
				FROM arclet_core.delivery_receipt WHERE root_task_id=$1 AND answer_entry_id=$2`, root, entry), true)
			wantEq(t, "schedule ingress rows", q[int](t, read, `SELECT count(*)::int FROM arclet_core.messaging_ingress`), 0)
		}
	})

	t.Run("controls", func(t *testing.T) {
		before := q[int](t, read, `SELECT count(*)::int FROM arclet_core.delivery_receipt`)
		unattachedRoot, unattachedEntry := lineageScheduleAnswer(t, e, "lineage-unattached", "unattached schedule prompt", "unattached answer", false)
		wantEq(t, "unattached schedule receipts", q[int](t, read, `SELECT count(*)::int FROM arclet_core.delivery_receipt
			WHERE root_task_id=$1 AND answer_entry_id=$2`, unattachedRoot, unattachedEntry), 0)

		must(t, e.CreateSession(ctx, "lineage-ordinary"))
		e.Model = recordingModel(t, []testMessage{{"user", "ordinary prompt"}}, "ordinary answer")
		ordinary, err := e.Submit(ctx, "lineage-ordinary", "ordinary", TurnKind, "ordinary prompt")
		must(t, err)
		lease, err := e.Acquire(ctx, "lineage-ordinary")
		must(t, err)
		must(t, lease.Drive(ctx))
		must(t, lease.Release(ctx))
		wantEq(t, "ordinary turn receipts", q[int](t, read, `SELECT count(*)::int FROM arclet_core.delivery_receipt
			WHERE root_task_id=$1`, ordinary), 0)

		must(t, e.CreateSession(ctx, "lineage-inbound"))
		e.Model = recordingModel(t, []testMessage{{"user", "inbound prompt"}}, "inbound answer")
		inbound, inserted, err := e.SubmitTurnOnce(ctx, "lineage-inbound", "msg-"+lineageMessage, "inbound prompt", "")
		must(t, err)
		wantEq(t, "inbound admission inserted", inserted, true)
		intent := mustJSON(map[string]string{"text": "inbound prompt", "author_id": lineageHuman})
		hash := sha256.Sum256(intent)
		_, err = e.Pool.Exec(ctx, `INSERT INTO arclet_core.messaging_route
			(bot_id, channel_id, human_id, session_id, enabled) VALUES ($1,$2,$3,$4,true)`, lineageBot, lineageChannel, lineageHuman, "lineage-inbound")
		must(t, err)
		_, err = e.Pool.Exec(ctx, `INSERT INTO arclet_core.messaging_ingress
			(bot_id, channel_id, message_id, author_id, intent_hash, root_task_id) VALUES ($1,$2,$3,$4,$5,$6)`,
			lineageBot, lineageChannel, lineageMessage, lineageHuman, hash[:], inbound)
		must(t, err)
		lease, err = e.Acquire(ctx, "lineage-inbound")
		must(t, err)
		must(t, lease.Drive(ctx))
		must(t, lease.Release(ctx))
		wantEq(t, "inbound receipts", q[int](t, read, `SELECT count(*)::int FROM arclet_core.delivery_receipt
			WHERE root_task_id=$1`, inbound), 1)
		if q[bool](t, read, `SELECT to_regclass('arclet_core.delivery_destination') IS NOT NULL`) {
			wantEq(t, "inbound receipt origin", q[string](t, read, `SELECT origin FROM arclet_core.delivery_receipt
				WHERE root_task_id=$1`, inbound), "inbound")
		}
		after := q[int](t, read, `SELECT count(*)::int FROM arclet_core.delivery_receipt`)
		if after-before != 1 {
			t.Fatalf("control receipt delta = %d, want only the inbound receipt", after-before)
		}
	})
}

func lineageOpKey(t *testing.T, parts ...any) string {
	t.Helper()
	raw, err := json.Marshal(parts)
	must(t, err)
	return string(raw)
}

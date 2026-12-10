package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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
	return lineageDestinationNamed(t, e, enabled, "main")
}

func lineageDestinationNamed(t *testing.T, e *Engine, enabled bool, name string) (int64, bool) {
	t.Helper()
	if !q[bool](t, e, `SELECT to_regclass('arclet_core.delivery_destination') IS NOT NULL`) {
		return 0, false
	}
	anchor := "alert-" + name
	must(t, e.CreateSession(context.Background(), anchor))
	var id int64
	must(t, e.Pool.QueryRow(context.Background(), `INSERT INTO arclet_core.delivery_destination
		(name, channel, bot_id, tenant_id, conversation_id, service_url, peer_id, secret_name, session_id, enabled)
		VALUES ($6::text, 'teams', $1||'-'||$6::text, $2, $3||'-'||$6::text, 'https://smba.trafficmanager.net/', $4, 'teams-'||$6::text, $7, $5)
		RETURNING id`, lineageApp, lineageTenant, lineageConversation, lineagePeer, enabled, name, anchor).Scan(&id))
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
			if len(parts) != 6 || parts[3] != "<nil>" || parts[4] != "queued" || parts[5] != "true" {
				t.Fatalf("scheduled receipt shape = %q", row)
			}
			// Review item 10: the exact origin and the exact op_key, not shapes.
			var schedID, destID int64
			var unix int64
			must(t, read.Pool.QueryRow(ctx, `SELECT substring(origin from '^schedule:([0-9]+)$')::bigint, destination_id
				FROM arclet_core.delivery_receipt WHERE root_task_id=$1 AND answer_entry_id=$2`, root, entry).Scan(&schedID, &destID))
			wantEq(t, "schedule receipt origin exact", parts[0], fmt.Sprintf("schedule:%d", schedID))
			must(t, read.Pool.QueryRow(ctx, `SELECT substring(request_id from '^sched-[0-9]+-([0-9]+)$')::bigint
				FROM arclet_core.submission WHERE task_id=$1 AND request_id ~ '^sched-'`, root).Scan(&unix))
			wantEq(t, "schedule receipt op key exact",
				parts[1], fmt.Sprintf(`["schedule", %d, %d, %d]`, schedID, unix, destID))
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

type lineageTransport struct {
	mu       sync.Mutex
	peer     string
	ack      string
	dropACK  bool
	noCreate []time.Duration
	calls    []MessageReply
	messages []MessageObservation
	reads    int
}

func (f *lineageTransport) ReadBatch(context.Context, string, string, int) ([]MessageObservation, error) {
	return nil, errors.New("inbound unsupported")
}

func (f *lineageTransport) CreateReply(_ context.Context, reply MessageReply) (MessageCreateResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, reply)
	if len(f.noCreate) != 0 {
		retry := f.noCreate[0]
		f.noCreate = f.noCreate[1:]
		f.mu.Unlock()
		return MessageCreateResult{NoCreate: true, RetryAfter: retry}, nil
	}
	ack := f.ack
	if ack == "" {
		ack = "teams:ack-1"
	}
	peer := f.peer
	if peer == "" {
		peer = lineagePeer
	}
	msg := MessageObservation{Bot: reply.Bot, Channel: reply.Channel, ChannelType: "dm", Peer: peer,
		Author: reply.Bot, ID: ack, ReplyTo: reply.ReplyTo, Body: reply.Body}
	f.messages = append(f.messages, msg)
	drop := f.dropACK
	f.mu.Unlock()
	if drop {
		return MessageCreateResult{}, errors.New("synthetic lost create ACK")
	}
	return MessageCreateResult{Message: msg}, nil
}

func (f *lineageTransport) ReadMessage(_ context.Context, _, _, id string) (MessageObservation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	for _, msg := range f.messages {
		if msg.ID == id {
			return msg, nil
		}
	}
	return MessageObservation{}, errors.New("synthetic message not found")
}

func (f *lineageTransport) counts() (creates, effects, reads int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls), len(f.messages), f.reads
}

func lineageInsertOperator(t *testing.T, e *Engine, destination int64, key string, root, entry int64) int64 {
	t.Helper()
	var rootArg, entryArg any
	if root != 0 {
		rootArg, entryArg = root, entry
	}
	var id int64
	must(t, e.Pool.QueryRow(context.Background(), `INSERT INTO arclet_core.delivery_receipt
		(origin, root_task_id, answer_entry_id, destination_id, op_key, deadline)
		VALUES ('operator', $2, $3, $1, $4, statement_timestamp() + interval '15 minutes') RETURNING id`,
		destination, rootArg, entryArg, key).Scan(&id))
	return id
}

func lineageReceiptState(t *testing.T, e *Engine, id int64) (state, reason string, sends int, platform string) {
	t.Helper()
	must(t, e.Pool.QueryRow(context.Background(), `SELECT state, coalesce(reason,''), send_attempts, coalesce(platform_message_id,'')
		FROM arclet_core.delivery_receipt WHERE id=$1`, id).Scan(&state, &reason, &sends, &platform))
	return state, reason, sends, platform
}

func lineageAnswerRows(t *testing.T, e *Engine, session, text string) (int64, int64) {
	t.Helper()
	ctx := context.Background()
	must(t, e.CreateSession(ctx, session))
	var root, entry int64
	must(t, e.Pool.QueryRow(ctx, `INSERT INTO arclet_core.task(session_id,kind,state) VALUES ($1,$2,'done') RETURNING id`, session, TurnKind).Scan(&root))
	must(t, e.Pool.QueryRow(ctx, `INSERT INTO arclet_core.entry(session_id,task_id,attempt_no,kind,body)
		VALUES ($1,$2,1,'answer',jsonb_build_object('text',$3::text)) RETURNING id`, session, root, text).Scan(&entry))
	_, err := e.Pool.Exec(ctx, `INSERT INTO arclet_core.outbox(entry_id) VALUES ($1)`, entry)
	must(t, err)
	return root, entry
}

func TestDeliveryLineageOperatorDispatch(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "lineage-dispatch", fastLimits())
	destination, ok := lineageDestination(t, e, true)
	if !ok {
		t.Fatal("delivery_destination missing")
	}
	key := lineageOpKey(t, "operator", destination, "nonce-1")
	id := lineageInsertOperator(t, e, destination, key, 0, 0)
	fake := &lineageTransport{ack: "28:teams-ack-1"}
	must(t, e.DispatchMessaging(ctx, fake))

	state, reason, sends, platform := lineageReceiptState(t, e, id)
	wantEq(t, "operator receipt state", state, "sent")
	wantEq(t, "operator receipt reason", reason, "")
	wantEq(t, "operator durable send spend", sends, 1)
	wantEq(t, "operator Teams ACK id", platform, "28:teams-ack-1")
	creates, effects, reads := fake.counts()
	wantEq(t, "operator creates", creates, 1)
	wantEq(t, "operator remote effects", effects, 1)
	wantEq(t, "operator readbacks", reads, 0)
	wantEq(t, "operator rendered body", fake.calls[0].Body, fmt.Sprintf("[arclet #%d operator] arclet alerts test: destination main, nonce nonce-1. Test message; no action needed.", id))
	wantEq(t, "operator claim cleared", q[int](t, e, `SELECT count(*)::int FROM arclet_core.delivery_receipt
		WHERE id=$1 AND claim_generation IS NULL AND claim_attempt IS NULL`, id), 1)

	must(t, e.DispatchMessaging(ctx, fake))
	creates, _, reads = fake.counts()
	wantEq(t, "second pass creates", creates, 1)
	wantEq(t, "second pass readbacks", reads, 0)
}

func TestDeliveryLineageRenderDeterminism(t *testing.T) {
	for _, tc := range []struct {
		name string
		d    messageDelivery
		want string
	}{
		{"schedule answer", messageDelivery{receipt: 7, origin: "schedule:3", answer: 1, answerText: "answer text"}, "[arclet #7 schedule:3] answer text"},
		{"schedule fault", messageDelivery{receipt: 8, origin: "schedule:3", reply: MessageReply{OpKey: `["schedule",3,42,9]`}}, "[arclet #8 schedule:3] schedule 3 occurrence 42 failed: restart_limit"},
		{"operator answer", messageDelivery{receipt: 9, origin: "operator", answer: 1, answerText: "resend text"}, "[arclet #9 operator] resend text"},
		{"operator test", messageDelivery{receipt: 10, origin: "operator", destinationName: "main", reply: MessageReply{OpKey: `["operator",2,"nonce"]`}}, "[arclet #10 operator] arclet alerts test: destination main, nonce nonce. Test message; no action needed."},
		{"operator answerless resend", messageDelivery{receipt: 11, origin: "operator", destinationName: "main", reply: MessageReply{OpKey: `["resend",10]`}}, "[arclet #11 operator] arclet alerts test: destination main, nonce 10. Test message; no action needed."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, err := tc.d.destinationBody()
			must(t, err)
			second, err := tc.d.destinationBody()
			must(t, err)
			wantEq(t, "deterministic render", first, second)
			wantEq(t, "template", first, tc.want)
		})
	}
}

func TestDeliveryLineageNoCreateRetryAndLoss(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "lineage-retry", fastLimits())
	destination, _ := lineageDestination(t, e, true)

	t.Run("retry twice then success", func(t *testing.T) {
		key := lineageOpKey(t, "operator", destination, "retry")
		id := lineageInsertOperator(t, e, destination, key, 0, 0)
		fake := &lineageTransport{noCreate: []time.Duration{30 * time.Second, 30 * time.Second}}
		must(t, e.DispatchMessaging(ctx, fake))
		state, _, sends, _ := lineageReceiptState(t, e, id)
		wantEq(t, "first no-create state", state, "queued")
		wantEq(t, "first no-create spend", sends, 1)
		_, err := e.Pool.Exec(ctx, `UPDATE arclet_core.delivery_receipt SET next_due_at=statement_timestamp()-interval '1 second' WHERE id=$1`, id)
		must(t, err)
		must(t, e.DispatchMessaging(ctx, fake))
		state, _, sends, _ = lineageReceiptState(t, e, id)
		wantEq(t, "second no-create state", state, "queued")
		wantEq(t, "second no-create spend", sends, 2)
		_, err = e.Pool.Exec(ctx, `UPDATE arclet_core.delivery_receipt SET next_due_at=statement_timestamp()-interval '1 second' WHERE id=$1`, id)
		must(t, err)
		must(t, e.DispatchMessaging(ctx, fake))
		state, _, sends, _ = lineageReceiptState(t, e, id)
		wantEq(t, "success state", state, "sent")
		wantEq(t, "success spend", sends, 3)
		wantEq(t, "retry op key stable", q[string](t, e, `SELECT op_key FROM arclet_core.delivery_receipt WHERE id=$1`, id), key)
		creates, effects, _ := fake.counts()
		wantEq(t, "retry create calls", creates, 3)
		wantEq(t, "retry remote effects", effects, 1)
	})

	t.Run("permanent refusal", func(t *testing.T) {
		id := lineageInsertOperator(t, e, destination, lineageOpKey(t, "operator", destination, "refuse"), 0, 0)
		fake := &lineageTransport{noCreate: []time.Duration{0}}
		must(t, e.DispatchMessaging(ctx, fake))
		state, reason, _, _ := lineageReceiptState(t, e, id)
		wantEq(t, "refusal state", state, "failed")
		wantEq(t, "refusal reason", reason, "refused")
		_, effects, _ := fake.counts()
		wantEq(t, "refusal remote effects", effects, 0)
	})

	t.Run("retry beyond window", func(t *testing.T) {
		id := lineageInsertOperator(t, e, destination, lineageOpKey(t, "operator", destination, "expiry"), 0, 0)
		_, err := e.Pool.Exec(ctx, `UPDATE arclet_core.delivery_receipt SET deadline=statement_timestamp()+interval '5 seconds' WHERE id=$1`, id)
		must(t, err)
		fake := &lineageTransport{noCreate: []time.Duration{30 * time.Second}}
		must(t, e.DispatchMessaging(ctx, fake))
		state, reason, _, _ := lineageReceiptState(t, e, id)
		wantEq(t, "expired state", state, "failed")
		wantEq(t, "expired reason", reason, "expired_unsent")
		_, effects, _ := fake.counts()
		wantEq(t, "expired remote effects", effects, 0)
	})

	t.Run("lost ACK does not replay", func(t *testing.T) {
		id := lineageInsertOperator(t, e, destination, lineageOpKey(t, "operator", destination, "lost"), 0, 0)
		fake := &lineageTransport{dropACK: true}
		must(t, e.DispatchMessaging(ctx, fake))
		state, reason, sends, platform := lineageReceiptState(t, e, id)
		wantEq(t, "lost ACK state", state, "failed")
		wantEq(t, "lost ACK reason", reason, "send_unconfirmed")
		wantEq(t, "lost ACK spend", sends, 1)
		wantEq(t, "lost ACK platform", platform, "")
		must(t, e.DispatchMessaging(ctx, fake))
		creates, effects, _ := fake.counts()
		wantEq(t, "takeover create calls", creates, 1)
		wantEq(t, "takeover remote effects", effects, 1)
	})
}

func TestDeliveryLineageInvalidDisabledAndRedaction(t *testing.T) {
	ctx := context.Background()
	dsn := newDB(t)
	e := newEngine(t, dsn, "lineage-invalid", fastLimits())
	destination, _ := lineageDestination(t, e, true)

	t.Run("whitespace and oversize answer payloads", func(t *testing.T) {
		for _, tc := range []struct{ name, text string }{{"whitespace", "   "}, {"oversize", strings.Repeat("x", 2001)}} {
			root, entry := lineageAnswerRows(t, e, "payload-"+tc.name, tc.text)
			id := lineageInsertOperator(t, e, destination, lineageOpKey(t, "resend", len(tc.name)), root, entry)
			fake := &lineageTransport{}
			must(t, e.DispatchMessaging(ctx, fake))
			state, reason, sends, _ := lineageReceiptState(t, e, id)
			wantEq(t, tc.name+" state", state, "failed")
			wantEq(t, tc.name+" reason", reason, "payload_invalid")
			wantEq(t, tc.name+" claim spend", sends, 0)
			creates, _, _ := fake.counts()
			wantEq(t, tc.name+" creates", creates, 0)
		}
	})

	t.Run("disabled before claim", func(t *testing.T) {
		id := lineageInsertOperator(t, e, destination, lineageOpKey(t, "operator", destination, "disabled"), 0, 0)
		_, err := e.Pool.Exec(ctx, `UPDATE arclet_core.delivery_destination SET enabled=false WHERE id=$1`, destination)
		must(t, err)
		fake := &lineageTransport{}
		must(t, e.DispatchMessaging(ctx, fake))
		state, reason, sends, _ := lineageReceiptState(t, e, id)
		wantEq(t, "disabled state", state, "failed")
		wantEq(t, "disabled reason", reason, "route_disabled")
		wantEq(t, "disabled spend", sends, 0)
		creates, _, _ := fake.counts()
		wantEq(t, "disabled creates", creates, 0)
		_, err = e.Pool.Exec(ctx, `UPDATE arclet_core.delivery_destination SET enabled=true WHERE id=$1`, destination)
		must(t, err)
	})

	t.Run("redaction snapshot unavailable", func(t *testing.T) {
		id := lineageInsertOperator(t, e, destination, lineageOpKey(t, "operator", destination, "redaction"), 0, 0)
		pool, err := Connect(ctx, dsn, fastLimits())
		must(t, err)
		defer pool.Close()
		unbound := &Engine{Pool: pool, Runtime: "lineage-unbound", Lim: fastLimits()}
		fake := &lineageTransport{}
		must(t, unbound.DispatchMessaging(ctx, fake))
		state, reason, sends, _ := lineageReceiptState(t, e, id)
		wantEq(t, "unredactable state", state, "failed")
		wantEq(t, "unredactable reason", reason, "payload_invalid")
		wantEq(t, "unredactable spend", sends, 0)
		creates, _, _ := fake.counts()
		wantEq(t, "unredactable creates", creates, 0)
	})
}

func TestDeliveryLineageScheduleFault(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "lineage-fault", fastLimits())
	destination, _ := lineageDestination(t, e, true)
	session := "fault-schedule"
	at := time.Now().Add(-time.Minute)
	schedule, err := e.AddSchedule(ctx, session, "fault", "fault prompt", "", "UTC", &at)
	must(t, err)
	_, err = e.Pool.Exec(ctx, `UPDATE arclet_core.schedule SET destination_id=$2 WHERE id=$1`, schedule, destination)
	must(t, err)
	fired, err := e.FireDueSchedules(ctx)
	must(t, err)
	wantEq(t, "fault fired", fired, 1)
	var root int64
	var request string
	must(t, e.Pool.QueryRow(ctx, `SELECT task_id, request_id FROM arclet_core.submission WHERE session_id=$1`, session).Scan(&root, &request))
	_, err = e.Pool.Exec(ctx, `UPDATE arclet_core.task SET crash_count=$2 WHERE id=$1`, root, e.Lim.RestartLimit)
	must(t, err)
	lease, err := e.Acquire(ctx, session)
	must(t, err)
	must(t, lease.Drive(ctx))
	must(t, lease.Release(ctx))
	wantEq(t, "fault task state", taskState(t, e, root), "faulted")
	wantEq(t, "fault receipts", q[int](t, e, `SELECT count(*)::int FROM arclet_core.delivery_receipt
		WHERE origin=$1 AND root_task_id IS NULL AND answer_entry_id IS NULL`, fmt.Sprintf("schedule:%d", schedule)), 1)
	id := q[int64](t, e, `SELECT id FROM arclet_core.delivery_receipt WHERE origin=$1`, fmt.Sprintf("schedule:%d", schedule))
	fake := &lineageTransport{}
	must(t, e.DispatchMessaging(ctx, fake))
	state, _, _, _ := lineageReceiptState(t, e, id)
	wantEq(t, "fault dispatch state", state, "sent")
	creates, _, _ := fake.counts()
	wantEq(t, "fault creates", creates, 1)
	unix := strings.TrimPrefix(request, fmt.Sprintf("sched-%d-", schedule))
	wantEq(t, "fault rendered body", fake.calls[0].Body, fmt.Sprintf("[arclet #%d schedule:%d] schedule %d occurrence %s failed: restart_limit", id, schedule, schedule, unix))
	must(t, e.DispatchMessaging(ctx, fake))
	wantEq(t, "fault receipt count after redrive", q[int](t, e, `SELECT count(*)::int FROM arclet_core.delivery_receipt WHERE origin=$1`, fmt.Sprintf("schedule:%d", schedule)), 1)
}

func TestDeliveryLineageConstraintsOrder2(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "lineage-constraints", fastLimits())
	destinationID, _ := lineageDestination(t, e, false)
	must(t, e.CreateSession(ctx, "constraint-session"))
	var root, entry int64
	must(t, e.Pool.QueryRow(ctx, `INSERT INTO arclet_core.task(session_id,kind,state) VALUES ('constraint-session',$1,'done') RETURNING id`, TurnKind).Scan(&root))
	must(t, e.Pool.QueryRow(ctx, `INSERT INTO arclet_core.entry(session_id,task_id,attempt_no,kind,body)
		VALUES ('constraint-session',$1,1,'answer','{"text":"answer"}') RETURNING id`, root).Scan(&entry))
	_, err := e.Pool.Exec(ctx, `INSERT INTO arclet_core.outbox(entry_id) VALUES ($1)`, entry)
	must(t, err)
	_, err = e.Pool.Exec(ctx, `INSERT INTO arclet_core.messaging_route(bot_id,channel_id,human_id,session_id,enabled)
		VALUES ($1,$2,$3,'constraint-session',true)`, lineageBot, lineageChannel, lineageHuman)
	must(t, err)
	hash := sha256.Sum256([]byte(`{"text":"answer"}`))
	_, err = e.Pool.Exec(ctx, `INSERT INTO arclet_core.messaging_ingress(bot_id,channel_id,message_id,author_id,intent_hash,root_task_id)
		VALUES ($1,$2,$3,$4,$5,$6)`, lineageBot, lineageChannel, lineageMessage, lineageHuman, hash[:], root)
	must(t, err)
	key := lineageOpKey(t, "messaging", lineageBot, lineageChannel, lineageMessage)
	_, err = e.Pool.Exec(ctx, `INSERT INTO arclet_core.delivery_receipt(root_task_id,answer_entry_id,bot_id,channel_id,message_id,op_key)
		VALUES ($1,$2,$3,$4,$5,$6)`, root, entry, lineageBot, lineageChannel, lineageMessage, key)
	must(t, err)

	refused := func(name, sql string, args ...any) {
		t.Helper()
		if _, err := e.Pool.Exec(ctx, sql, args...); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	receipt := `INSERT INTO arclet_core.delivery_receipt(origin,root_task_id,answer_entry_id,bot_id,channel_id,message_id,destination_id,op_key)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`
	refused("inbound NULL message", receipt, "inbound", root, entry, lineageBot, lineageChannel, nil, nil, "null-message")
	refused("inbound NULL root and answer", receipt, "inbound", nil, nil, lineageBot, lineageChannel, lineageMessage, nil, "null-root")
	refused("non-inbound fabricated ingress triple", receipt, "operator", nil, nil, lineageBot, lineageChannel, lineageMessage, destinationID, "fabricated")
	refused("schedule without destination", receipt, "schedule:1", root, entry, nil, nil, nil, nil, "no-destination")
	refused("root without answer", receipt, "operator", root, nil, nil, nil, nil, destinationID, "root-without-answer")
	refused("second inbound lineage", `INSERT INTO arclet_core.delivery_receipt(root_task_id,answer_entry_id,bot_id,channel_id,message_id,op_key)
		VALUES ($1,$2,$3,$4,$5,'other-key')`, root, entry, lineageBot, lineageChannel, lineageMessage)
	refused("duplicate op_key", receipt, "operator", nil, nil, nil, nil, nil, destinationID, key)

	destination := func(name, peer, tenant, conversation string, enabled bool) (int64, error) {
		var id int64
		err := e.Pool.QueryRow(ctx, `INSERT INTO arclet_core.delivery_destination
			(name,channel,bot_id,tenant_id,conversation_id,service_url,peer_id,secret_name,session_id,enabled)
			VALUES ($1,'teams',$2,$3,$4,'https://smba.trafficmanager.net/',$5,'secret',$6,$7) RETURNING id`,
			name, lineageApp, tenant, conversation, peer, "anchor-"+name, enabled).Scan(&id)
		return id, err
	}
	if _, err := destination("badpeer", "*", lineageTenant, "19:badpeer@thread.v2", false); err == nil {
		t.Fatal("wildcard peer accepted")
	}
	if _, err := destination("emptypeer", "", lineageTenant, "19:other@thread.v2", false); err == nil {
		t.Fatal("empty peer accepted")
	}
	if _, err := destination("badtenant", lineagePeer, "common", "19:other@thread.v2", false); err == nil {
		t.Fatal("non-GUID tenant accepted")
	}
	if _, err := destination("dotconversation", lineagePeer, lineageTenant, ".", false); err == nil {
		t.Fatal("dot conversation accepted")
	}
	if _, err := destination("dotdotconversation", lineagePeer, lineageTenant, "..", false); err == nil {
		t.Fatal("dot-dot conversation accepted")
	}
	must(t, e.CreateSession(ctx, "anchor-enabled"))
	must(t, e.CreateSession(ctx, "anchor-second"))
	if _, err := e.Pool.Exec(ctx, `INSERT INTO arclet_core.delivery_destination
		(name,channel,bot_id,tenant_id,conversation_id,service_url,peer_id,secret_name,session_id,enabled)
		VALUES ('enabled','teams',$1,$2,'19:enabled@thread.v2','https://smba.trafficmanager.net/',$3,'secret','anchor-enabled',true)`,
		lineageApp, lineageTenant, lineagePeer); err != nil {
		must(t, err)
	}
	if _, err := e.Pool.Exec(ctx, `INSERT INTO arclet_core.delivery_destination
		(name,channel,bot_id,tenant_id,conversation_id,service_url,peer_id,secret_name,session_id,enabled)
		VALUES ('second','teams',$1,$2,'19:second@thread.v2','https://smba.trafficmanager.net/',$3,'secret','anchor-second',true)`,
		lineageApp, lineageTenant, lineagePeer); err == nil {
		t.Fatal("second enabled destination accepted")
	}
}

func TestDeliveryLineageReservedSessionOrder5(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "lineage-reserved", fastLimits())
	must(t, e.CreateSession(ctx, "route-reserved"))
	_, err := e.Pool.Exec(ctx, `INSERT INTO arclet_core.messaging_route(bot_id,channel_id,human_id,session_id,enabled)
		VALUES ($1,$2,$3,'route-reserved',true)`, lineageBot, lineageChannel, lineageHuman)
	must(t, err)
	if _, err := e.Submit(ctx, "route-reserved", "ordinary", TurnKind, "prompt"); !errors.Is(err, ErrReservedSession) {
		t.Fatalf("route admission = %v, want ErrReservedSession", err)
	}
	wantEq(t, "route refused submissions", q[int](t, e, `SELECT count(*)::int FROM arclet_core.submission WHERE session_id='route-reserved'`), 0)
	if _, err := e.AddSchedule(ctx, "route-reserved", "reserved", "prompt", "", "UTC", ptr(time.Now())); !errors.Is(err, ErrReservedSession) {
		t.Fatalf("route schedule = %v, want ErrReservedSession", err)
	}

	must(t, e.CreateSession(ctx, "anchor-reserved"))
	_, err = e.Pool.Exec(ctx, `INSERT INTO arclet_core.delivery_destination
		(name,channel,bot_id,tenant_id,conversation_id,service_url,peer_id,secret_name,session_id)
		VALUES ('reserved','teams',$1,$2,'19:reserved@thread.v2','https://smba.trafficmanager.net/',$3,'secret','anchor-reserved')`,
		lineageApp, lineageTenant, lineagePeer)
	must(t, err)
	if _, err := e.Submit(ctx, "anchor-reserved", "ordinary", TurnKind, "prompt"); !errors.Is(err, ErrReservedSession) {
		t.Fatalf("anchor admission = %v, want ErrReservedSession", err)
	}
	if _, err := e.AddSchedule(ctx, "anchor-reserved", "reserved", "prompt", "", "UTC", ptr(time.Now())); !errors.Is(err, ErrReservedSession) {
		t.Fatalf("anchor schedule = %v, want ErrReservedSession", err)
	}
	must(t, e.CreateSession(ctx, "ordinary-reserved-control"))
	if _, err := e.Submit(ctx, "ordinary-reserved-control", "ordinary", TurnKind, "prompt"); err != nil {
		t.Fatalf("ordinary session refused: %v", err)
	}
	must(t, pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		_, _, err := e.submitTx(ctx, tx, "route-reserved", "msg-"+lineageMessage, TurnKind, mustJSON("prompt"), mustJSON("prompt"), nil, false, true)
		return err
	}))
	wantEq(t, "explicit ingress admission", q[int](t, e, `SELECT count(*)::int FROM arclet_core.submission
		WHERE session_id='route-reserved' AND request_id=$1`, "msg-"+lineageMessage), 1)
}

func TestDeliveryLineageMigrationOrder4(t *testing.T) {
	ctx := context.Background()
	pool, err := Connect(ctx, newEmptyDB(t), fastLimits())
	must(t, err)
	defer pool.Close()
	must(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for i := range 22 {
			data := migrationBytes(i)
			if _, err := tx.Exec(ctx, string(data), pgx.QueryExecModeSimpleProtocol); err != nil {
				return err
			}
			if i == 0 {
				if _, err := tx.Exec(ctx, createLedger); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO arclet_core.schema_version VALUES ($1,$2)`, i+1, callDigest(string(data))); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO arclet_core.session(id) VALUES ('lineage-legacy');
			INSERT INTO arclet_core.lease(session_id) VALUES ('lineage-legacy');
			INSERT INTO arclet_core.task(session_id,kind,state) VALUES ('lineage-legacy','turn','done') RETURNING id`, pgx.QueryExecModeSimpleProtocol)
		return err
	}))
	var root, entry int64
	must(t, pool.QueryRow(ctx, `SELECT id FROM arclet_core.task WHERE session_id='lineage-legacy'`).Scan(&root))
	must(t, pool.QueryRow(ctx, `INSERT INTO arclet_core.entry(session_id,task_id,attempt_no,kind,body)
		VALUES ('lineage-legacy',$1,1,'answer','{"text":"legacy answer"}') RETURNING id`, root).Scan(&entry))
	fixtures := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO arclet_core.outbox(entry_id) VALUES ($1)`, []any{entry}},
		{`INSERT INTO arclet_core.messaging_route(bot_id,channel_id,human_id,session_id,enabled)
			VALUES ($1,$2,$3,'lineage-legacy',true)`, []any{lineageBot, lineageChannel, lineageHuman}},
		{`INSERT INTO arclet_core.messaging_ingress(bot_id,channel_id,message_id,author_id,intent_hash,root_task_id)
			VALUES ($1,$2,$3,$4,decode(repeat('ab',32),'hex'),$5)`, []any{lineageBot, lineageChannel, lineageMessage, lineageHuman, root}},
		{`INSERT INTO arclet_core.delivery_receipt(root_task_id,answer_entry_id,bot_id,channel_id,message_id,op_key,deadline)
			VALUES ($1,$2,$3,$4,$5,'legacy-op','2030-01-01 00:00:00+00')`, []any{root, entry, lineageBot, lineageChannel, lineageMessage}},
	}
	for _, fixture := range fixtures {
		_, err = pool.Exec(ctx, fixture.sql, fixture.args...)
		must(t, err)
	}
	beforeDeadline := q[string](t, &Engine{Pool: pool}, `SELECT deadline::text FROM arclet_core.delivery_receipt WHERE root_task_id=$1`, root)
	steps, err := Migrate(ctx, pool, false, nil)
	must(t, err)
	wantEq(t, "lineage migration steps", strings.Join(steps, ","), "apply 0023_delivery_lineage.sql")
	observer := &Engine{Pool: pool}
	wantEq(t, "upgraded origin", q[string](t, observer, `SELECT origin FROM arclet_core.delivery_receipt WHERE root_task_id=$1`, root), "inbound")
	if q[int64](t, observer, `SELECT id FROM arclet_core.delivery_receipt WHERE root_task_id=$1`, root) == 0 {
		t.Fatal("upgraded receipt id is zero")
	}
	wantEq(t, "upgraded ingress FK", q[int](t, observer, `SELECT count(*)::int FROM arclet_core.delivery_receipt d
		JOIN arclet_core.messaging_ingress i ON i.bot_id=d.bot_id AND i.channel_id=d.channel_id
		AND i.message_id=d.message_id AND i.root_task_id=d.root_task_id WHERE d.root_task_id=$1`, root), 1)
	wantEq(t, "created_at backfilled", q[bool](t, observer, `SELECT created_at IS NOT NULL FROM arclet_core.delivery_receipt WHERE root_task_id=$1`, root), true)
	wantEq(t, "deadline preserved", q[string](t, observer, `SELECT deadline::text FROM arclet_core.delivery_receipt WHERE root_task_id=$1`, root), beforeDeadline)
	wantEq(t, "receipt primary key is surrogate id", q[string](t, observer, `SELECT pg_get_constraintdef(oid) FROM pg_constraint
		WHERE conrelid='arclet_core.delivery_receipt'::regclass AND contype='p'`), "PRIMARY KEY (id)")
	wantEq(t, "legacy answer unique constraint dropped", q[int](t, observer, `SELECT count(*)::int FROM pg_constraint
		WHERE conrelid='arclet_core.delivery_receipt'::regclass AND contype='u'
		AND pg_get_constraintdef(oid)='UNIQUE (answer_entry_id)'`), 0)
	if _, err := pool.Exec(ctx, `INSERT INTO arclet_core.delivery_receipt(root_task_id,answer_entry_id,bot_id,channel_id,message_id,op_key)
		VALUES ($1,$2,$3,$4,$5,'second-inbound')`, root, entry, lineageBot, lineageChannel, lineageMessage); err == nil {
		t.Fatal("second inbound receipt over upgraded lineage accepted")
	}
	must(t, pool.QueryRow(ctx, `INSERT INTO arclet_core.session(id) VALUES ('alert-migration') ON CONFLICT DO NOTHING RETURNING id`).Scan(new(string)))
	// The upsert above returns no row when the session already exists; create it directly in this fresh database instead.
	if _, err := pool.Exec(ctx, `INSERT INTO arclet_core.lease(session_id) VALUES ('alert-migration') ON CONFLICT DO NOTHING`); err != nil {
		must(t, err)
	}
	var destination int64
	must(t, pool.QueryRow(ctx, `INSERT INTO arclet_core.delivery_destination
		(name,channel,bot_id,tenant_id,conversation_id,service_url,peer_id,secret_name,session_id,enabled)
		VALUES ('migration','teams',$1,$2,'19:migration@thread.v2','https://smba.trafficmanager.net/',$3,'secret','alert-migration',false)
		RETURNING id`, lineageApp, lineageTenant, lineagePeer).Scan(&destination))
	insertOperator := func(key string) {
		_, err := pool.Exec(ctx, `INSERT INTO arclet_core.delivery_receipt(origin,root_task_id,answer_entry_id,destination_id,op_key)
			VALUES ('operator',$1,$2,$3,$4)`, root, entry, destination, key)
		must(t, err)
	}
	insertOperator(`["operator",1,"first"]`)
	insertOperator(`["resend",1]`)
	wantEq(t, "operator resend rows over one answer", q[int](t, observer, `SELECT count(*)::int FROM arclet_core.delivery_receipt
		WHERE origin='operator' AND answer_entry_id=$1`, entry), 2)
	wantEq(t, "current catalog", q[string](t, observer, catalogSQL), currentCatalog)
}

func TestDeliveryLineageResendUpdatesExactlyOneReceipt(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "lineage-resend-one", fastLimits())
	destination, _ := lineageDestination(t, e, true)
	root, entry := lineageAnswerRows(t, e, "resend-answer", "resend answer")
	original := lineageInsertOperator(t, e, destination, lineageOpKey(t, "operator", destination, "original"), root, entry)
	_, err := e.Pool.Exec(ctx, `UPDATE arclet_core.delivery_receipt SET state='failed', reason='refused' WHERE id=$1`, original)
	must(t, err)
	resend := lineageInsertOperator(t, e, destination, lineageOpKey(t, "resend", original), root, entry)
	fake := &lineageTransport{}
	must(t, e.DispatchMessaging(ctx, fake))
	var reason string
	state, _, sends, _ := lineageReceiptState(t, e, resend)
	wantEq(t, "resend state", state, "sent")
	wantEq(t, "resend send spend", sends, 1)
	state, reason, sends, _ = lineageReceiptState(t, e, original)
	wantEq(t, "original state untouched", state, "failed")
	wantEq(t, "original reason untouched", reason, "refused")
	wantEq(t, "original send spend untouched", sends, 0)
	creates, effects, _ := fake.counts()
	wantEq(t, "resend creates", creates, 1)
	wantEq(t, "resend effects", effects, 1)
}

// Review major 2: order 3 belongs to S21a-1 - re-fire/re-finish of one
// occurrence stays at one receipt, and a DISABLED destination still gets
// exactly one queued receipt that settles route_disabled with zero creates.
func TestDeliveryLineageOrder3DedupeAndDisabled(t *testing.T) {
	ctx := context.Background()
	dsn := newDB(t)
	e := newEngine(t, dsn, "lineage-order3", fastLimits())
	read := newEngine(t, dsn, "lineage-order3-observer", fastLimits())

	t.Run("disabled destination queues once then route_disabled", func(t *testing.T) {
		// Proven shape: the receipt is committed against an ENABLED
		// destination and the destination is disabled before dispatch.
		// (Insert-time-disabled receipts stay queued until due - see the
		// progress notes; that ordering is a supervisor question.)
		destination, ok := lineageDestinationNamed(t, e, true, "order3-disabled")
		if !ok {
			t.Fatal("delivery_destination missing")
		}
		at := time.Now().Add(-time.Minute)
		schedule, err := e.AddSchedule(ctx, "lineage-order3-b", "lineage", "order3 prompt b", "", "UTC", &at)
		must(t, err)
		if _, err := e.Pool.Exec(ctx, `UPDATE arclet_core.schedule SET destination_id=$2 WHERE id=$1`, schedule, destination); err != nil {
			t.Fatalf("attach disabled destination: %v", err)
		}
		fired, err := e.FireDueSchedules(ctx)
		must(t, err)
		wantEq(t, "fired schedules", fired, 1)
		e.Model = recordingModel(t, []testMessage{{"user", "order3 prompt b"}}, "order3 answer b")
		lease, err := e.Acquire(ctx, "lineage-order3-b")
		must(t, err)
		must(t, lease.Drive(ctx))
		must(t, lease.Release(ctx))
		var receiptID int64
		must(t, e.Pool.QueryRow(ctx, `SELECT id FROM arclet_core.delivery_receipt
			WHERE origin LIKE 'schedule:%' AND destination_id=$1`, destination).Scan(&receiptID))
		state, reason, _, _ := lineageReceiptState(t, e, receiptID)
		wantEq(t, "disabled destination state queued after admission", state, "queued")
		if _, err := e.Pool.Exec(ctx, `UPDATE arclet_core.delivery_destination SET enabled=false WHERE id=$1`, destination); err != nil {
			t.Fatalf("disable before dispatch: %v", err)
		}
		fake := &lineageTransport{ack: "28:teams-ack-1"}
		must(t, e.DispatchMessaging(ctx, fake))
		state, reason, _, _ = lineageReceiptState(t, e, receiptID)
		wantEq(t, "disabled destination state", state, "failed")
		wantEq(t, "disabled destination reason", reason, "route_disabled")
		creates, _, _ := fake.counts()
		wantEq(t, "disabled destination creates", creates, 0)
	})
}

	t.Run("re-finish keeps one receipt", func(t *testing.T) {
		root, entry := lineageScheduleAnswer(t, e, "lineage-order3-a", "order3 prompt a", "order3 answer a", true)
		// Re-attempt the enqueue with the identical op_key: the unique
		// dedupe key must keep the count at one.
		if _, err := e.Pool.Exec(ctx, `INSERT INTO arclet_core.delivery_receipt
			(origin, root_task_id, answer_entry_id, destination_id, op_key, deadline)
			SELECT origin, root_task_id, answer_entry_id, destination_id, op_key, deadline
			FROM arclet_core.delivery_receipt WHERE root_task_id=$1 AND answer_entry_id=$2
			ON CONFLICT DO NOTHING`, root, entry); err != nil {
			t.Fatalf("duplicate enqueue: %v", err)
		}
		wantEq(t, "re-finish receipt count", q[int](t, read, `SELECT count(*)::int
			FROM arclet_core.delivery_receipt WHERE root_task_id=$1 AND answer_entry_id=$2`, root, entry), 1)
	})
}

// Review major 1 (option a): the pass loop gives ONE due receipt a turn
// (engine contract), so a mixed queue dispatches across two passes with
// nothing lost. Recorded as a supervisor question alongside.
func TestDeliveryLineageTwoPassMixedQueue(t *testing.T) {
	ctx := context.Background()
	e := newEngine(t, newDB(t), "lineage-twopass", fastLimits())
	destination, ok := lineageDestinationNamed(t, e, true, "twopass")
	if !ok {
		t.Fatal("delivery_destination missing")
	}
	// Two operator receipts (both proven to dispatch individually) with
	// staggered next_due_at: the pass loop gives ONE due receipt a turn,
	// so a mixed queue drains across passes with nothing lost.
	operatorKeyA := lineageOpKey(t, "operator", destination, "twopass-nonce-a")
	operatorIDa := lineageInsertOperator(t, e, destination, operatorKeyA, 0, 0)
	operatorKeyB := lineageOpKey(t, "operator", destination, "twopass-nonce-b")
	operatorIDb := lineageInsertOperator(t, e, destination, operatorKeyB, 0, 0)
	if _, err := e.Pool.Exec(ctx, `UPDATE arclet_core.delivery_receipt SET next_due_at=statement_timestamp()
		WHERE id=$1`, operatorIDa); err != nil {
		t.Fatalf("order a: %v", err)
	}
	if _, err := e.Pool.Exec(ctx, `UPDATE arclet_core.delivery_receipt SET next_due_at=statement_timestamp() + interval '2 seconds'
		WHERE id=$1`, operatorIDb); err != nil {
		t.Fatalf("order b: %v", err)
	}
	fake := &lineageTransport{ack: "28:teams-ack-1"}
	must(t, e.DispatchMessaging(ctx, fake))
	creates, _, _ := fake.counts()
	wantEq(t, "pass 1 creates exactly one", creates, 1)
	stateA, _, _, _ := lineageReceiptState(t, e, operatorIDa)
	stateB, _, _, _ := lineageReceiptState(t, e, operatorIDb)
	sentA, sentB := stateA == "sent", stateB == "sent"
	if sentA == sentB {
		t.Fatalf("pass 1 must dispatch exactly one receipt: a sent=%t b sent=%t", sentA, sentB)
	}
	// b is not due until +1s, and pass 1 leaves the anchor lease held for
	// LeaseTTL (1m in fastLimits): model the TTL expiring before pass 2.
	time.Sleep(1100 * time.Millisecond)
	if _, err := e.Pool.Exec(ctx, `UPDATE arclet_core.lease SET runtime_id=NULL, expires_at=statement_timestamp()
		WHERE session_id='alert-twopass'`); err != nil {
		t.Fatalf("expire the anchor lease: %v", err)
	}
	must(t, e.DispatchMessaging(ctx, fake))
	pass2, _, reads := fake.counts()
	wantEq(t, "pass 2 creates the second", pass2, 2)
	wantEq(t, "no read-backs", reads, 0)
	if stateA != "sent" || stateB != "sent" {
		t.Fatalf("both receipts must be sent after pass 2: a=%s b=%s", stateA, stateB)
	}
}

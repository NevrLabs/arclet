package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	b6Bot           = "100000000000000001"
	b6DM            = "100000000000000002"
	b6Human         = "100000000000000003"
	b6Inbound       = "100000000000000004"
	b6FirstReply    = "100000000000000010"
	b6DispatchInput = "synthetic DM prompt"
	b6DispatchText  = "synthetic DM answer <@100000000000000003>"
	b6Abort         = "synthetic stream failure"
)

// §4 describes operations, not Go names. These aliases specify the proposed
// injectable serve contract without importing symbols missing on queue RED.
// The GREEN serve signature may use identical aliases in production.
type b6Observation = struct {
	Bot, Channel, ChannelType, Peer, Author, ID, ReplyTo, Body string
}

type b6Reply = struct {
	Bot, Channel, ReplyTo, OpKey, Body string
	AllowMentions                      bool
}

type b6CreateResult = struct {
	Message    b6Observation
	NoCreate   bool
	RetryAfter time.Duration // positive only for proven transient no-create
}

type b6DiscordClient = interface {
	ReadBatch(context.Context, string, string, int) ([]b6Observation, error)
	CreateReply(context.Context, b6Reply) (b6CreateResult, error)
	ReadMessage(context.Context, string, string, string) (b6Observation, error)
}

func b6Serve(t *testing.T, red bool, client b6DiscordClient) func(context.Context, *engine.Engine) error {
	t.Helper()
	switch run := any(serve).(type) {
	case func(context.Context, *engine.Engine, ...b6DiscordClient) error:
		return func(ctx context.Context, e *engine.Engine) error { return run(ctx, e, client) }
	case func(context.Context, *engine.Engine) error:
		// Queue-only RED runs the unchanged gateway. Nothing calls the fake
		// from the harness or stands in for dispatch.
		if red {
			return run
		}
	}
	t.Fatal("setup: no matching serve transport injection seam")
	return nil
}

type b6Call struct {
	operation, bot, channel, id string
	limit                       int
	reply                       b6Reply
	at, deadline                time.Time
}

type b6Discord struct {
	mu                                 sync.Mutex
	calls                              []b6Call
	messages                           []b6Observation
	createHold, readHold               <-chan struct{}
	dropACK, refuseCreate, wrongReadID bool
}

var _ b6DiscordClient = (*b6Discord)(nil)

func (f *b6Discord) record(ctx context.Context, call b6Call) {
	call.at = time.Now()
	call.deadline, _ = ctx.Deadline()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *b6Discord) ReadBatch(ctx context.Context, bot, channel string, limit int) ([]b6Observation, error) {
	f.record(ctx, b6Call{operation: "batch", bot: bot, channel: channel, limit: limit})
	return nil, nil // Dispatch starts with an already accepted message.
}

func b6Hold(ctx context.Context, release <-chan struct{}) error {
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	return ctx.Err()
}

func (f *b6Discord) CreateReply(ctx context.Context, reply b6Reply) (b6CreateResult, error) {
	f.record(ctx, b6Call{operation: "create", reply: reply})
	if err := b6Hold(ctx, f.createHold); err != nil {
		return b6CreateResult{}, err
	}
	if f.refuseCreate {
		return b6CreateResult{NoCreate: true, RetryAfter: 4 * time.Second}, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// Every accepted create has its own effect, even with a repeated op key.
	msg := b6Observation{Bot: reply.Bot, Channel: reply.Channel, ChannelType: "dm", Peer: b6Human,
		Author: reply.Bot, ID: fmt.Sprint(100000000000000010 + int64(len(f.messages))), ReplyTo: reply.ReplyTo, Body: reply.Body}
	f.messages = append(f.messages, msg)
	if f.dropACK {
		return b6CreateResult{}, errors.New("synthetic lost create ACK")
	}
	return b6CreateResult{Message: msg}, nil
}

func (f *b6Discord) ReadMessage(ctx context.Context, bot, channel, id string) (b6Observation, error) {
	f.record(ctx, b6Call{operation: "readback", bot: bot, channel: channel, id: id})
	if err := b6Hold(ctx, f.readHold); err != nil {
		return b6Observation{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, msg := range f.messages {
		if msg.ID == id {
			if f.wrongReadID {
				msg.ID = "100000000000000099"
			}
			return msg, nil
		}
	}
	return b6Observation{}, errors.New("synthetic message not found")
}

func (f *b6Discord) observed(operation string) (calls []b6Call) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if operation == "" || call.operation == operation {
			calls = append(calls, call)
		}
	}
	return calls
}

func (f *b6Discord) effects() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.messages)
}

// FireDueSchedules starts each existing gateway worker pass. Two observed
// starts after a checkpoint bracket at least one whole pass after it. This
// uses a driver observation, not a delay chosen to guess a worker's state.
type b6Passes struct{ started atomic.Int64 }

func (p *b6Passes) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.Contains(q.SQL, "FROM arclet_core.schedule WHERE enabled AND next_run_at") {
		p.started.Add(1)
	}
	return ctx
}

func (*b6Passes) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (p *b6Passes) fence(t *testing.T) {
	t.Helper()
	end := p.started.Load() + 2
	stepWait(t, "a complete gateway worker pass", func() bool { return p.started.Load() >= end })
}

func b6Gateway(t *testing.T, cfg *pgxpool.Config, model modelOpener, fake *b6Discord, red bool) (*http.Client, *b6Passes, func()) {
	t.Helper()
	run := b6Serve(t, red, fake)
	cfg = cfg.Copy()
	passes := new(b6Passes)
	cfg.ConnConfig.Tracer = passes
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	stepMust(t, err)
	t.Cleanup(pool.Close)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	e := &engine.Engine{Pool: pool, Runtime: newID(), Lim: engine.DefaultLimits, Model: model}
	go func() { done <- run(ctx, e) }()
	stop := sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			stepMust(t, err)
		case <-time.After(9 * time.Second):
			t.Error("gateway did not stop")
		}
	})
	t.Cleanup(stop)
	client, err := gatewayClient()
	stepMust(t, err)
	t.Cleanup(client.CloseIdleConnections)
	stepWait(t, "gateway ready on the disposable Unix socket", func() bool {
		probe, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		req, err := http.NewRequestWithContext(probe, http.MethodGet, "http://arclet/status", nil)
		stepMust(t, err)
		res, err := client.Do(req)
		if err != nil {
			return false
		}
		defer res.Body.Close()
		return res.StatusCode == http.StatusOK
	})
	return client, passes, stop
}

func b6Want[T comparable](t *testing.T, label string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
}

func b6Count(t *testing.T, p *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	stepMust(t, p.QueryRow(t.Context(), sql, args...).Scan(&n))
	return n
}

type b6Receipt struct {
	state, reason, platform, key string
	sends, reads                 int
	due, deadline                time.Time
	generation, attempt          int64
}

func b6ReceiptFor(t *testing.T, p *pgxpool.Pool, root int64) b6Receipt {
	t.Helper()
	var r b6Receipt
	stepMust(t, p.QueryRow(t.Context(), `SELECT state, coalesce(reason,''), coalesce(platform_message_id,''), op_key,
		send_attempts, readback_attempts, next_due_at, deadline, coalesce(claim_generation,0), coalesce(claim_attempt,0)
		FROM arclet_core.delivery_receipt WHERE root_task_id=$1`, root).
		Scan(&r.state, &r.reason, &r.platform, &r.key, &r.sends, &r.reads, &r.due, &r.deadline, &r.generation, &r.attempt))
	return r
}

func b6WaitReceipt(t *testing.T, p *pgxpool.Pool, root int64, state string) b6Receipt {
	t.Helper()
	// Two retries separated by 1s/4s (or qualified longer delays) can
	// take more than the usual gateway-readiness wait.
	for deadline := time.Now().Add(13 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		r := b6ReceiptFor(t, p, root)
		if r.state == state {
			return r
		}
		if r.state == "failed" || r.state == "delivered" {
			t.Fatalf("receipt settled as %s/%s, want %s", r.state, r.reason, state)
		}
	}
	t.Fatalf("timed out waiting for receipt state %s", state)
	return b6Receipt{}
}

func b6CheckCallDeadline(t *testing.T, call b6Call, cutoff time.Time) {
	t.Helper()
	if !call.deadline.After(call.at) || call.deadline.After(call.at.Add(5*time.Second)) || call.deadline.After(cutoff) {
		t.Fatalf("%s context is not bounded by both the I/O cap and original receipt deadline", call.operation)
	}
}

func b6CheckCreate(t *testing.T, call b6Call, r b6Receipt) {
	t.Helper()
	b6Want(t, "create request", call.reply, b6Reply{Bot: b6Bot, Channel: b6DM, ReplyTo: b6Inbound, OpKey: r.key, Body: b6DispatchText})
	b6CheckCallDeadline(t, call, r.deadline)
}

// TestMessagingDispatch seeds already accepted route/ingress lineage only;
// the production turn creates the receipt and only serve may dispatch it.
// red: committed, unrouted, aborted. green: those plus ladder continuation,
// restart/re-drive, lost ACK, mismatched readback, retry budget, expiry and R2.
func TestMessagingDispatch(t *testing.T) {
	mode := os.Getenv("ARCLET_B6_DISPATCH_MODE")
	orders := []string{"committed", "unrouted", "aborted"}
	switch mode {
	case "red":
	case "", "green":
		orders = append(orders, "lost_ack", "wrong_readback", "retry_budget", "expired", "reserved_prefix")
	default:
		t.Fatalf("unknown dispatch fixture mode %q", mode)
	}
	if os.Getenv("ARCLET_TEST_DSN") == "" {
		t.Fatal("setup: disposable PostgreSQL DSN required")
	}
	for _, order := range orders {
		t.Run(order, func(t *testing.T) { b6DispatchOrder(t, order, mode == "red") })
	}
}

func b6DispatchOrder(t *testing.T, order string, red bool) {
	ctx := t.Context()
	dsn := doctorTestDB(t, true)
	observer, err := engine.Connect(ctx, dsn, engine.DefaultLimits)
	stepMust(t, err)
	t.Cleanup(observer.Close)
	home := doctorHome(t)
	stepMust(t, secrets.InitKey(home))
	t.Setenv("ARCLET_HOME", home)
	t.Setenv("ARCLET_SKILL", "")
	var opens atomic.Int64
	model := modelOpener(func(context.Context, json.RawMessage) (io.ReadCloser, error) {
		opens.Add(1)
		var body io.Reader = strings.NewReader(b6DispatchText)
		if order == "aborted" {
			body = io.MultiReader(body, iotest.ErrReader(errors.New(b6Abort)))
		}
		return io.NopCloser(body), nil
	})
	fake := &b6Discord{dropACK: order == "lost_ack", wrongReadID: order == "wrong_readback", refuseCreate: order == "retry_budget"}
	create, read := sync.OnceFunc(func() {}), sync.OnceFunc(func() {})
	if order == "committed" {
		c, r := make(chan struct{}), make(chan struct{})
		fake.createHold, fake.readHold = c, r
		create, read = sync.OnceFunc(func() { close(c) }), sync.OnceFunc(func() { close(r) })
		defer create()
		defer read()
	}
	start := func() (*http.Client, *b6Passes, func()) { return b6Gateway(t, observer.Config(), model, fake, red) }
	if order == "reserved_prefix" {
		client, passes, stop := start()
		b6Prefix(t, observer, client)
		passes.fence(t)
		stop()
		b6Want(t, "transport calls from prefix control", len(fake.observed("")), 0)
		return
	}

	const session = "dispatch-fixture"
	writer, err := engine.Connect(ctx, dsn, engine.DefaultLimits)
	stepMust(t, err)
	t.Cleanup(writer.Close)
	e := &engine.Engine{Pool: writer, Runtime: newID(), Lim: engine.DefaultLimits, Model: model}
	key, err := secrets.ReadKey(home)
	stepMust(t, err)
	clearRedaction, err := e.BindRedaction(ctx, key)
	clear(key)
	stepMust(t, err)
	t.Cleanup(clearRedaction)
	stepMust(t, e.CreateSession(ctx, session))
	request := "ordinary-turn"
	if order != "unrouted" {
		request = "msg-" + b6Inbound
	}
	root, inserted, err := e.SubmitTurnOnce(ctx, session, request, b6DispatchInput, "")
	stepMust(t, err)
	b6Want(t, "original admission inserted", inserted, true)
	if order != "unrouted" {
		// No worker is running yet. SQL supplies only accepted lineage, not
		// ingress policy or a fabricated queue/dispatch result.
		intent, err := json.Marshal(map[string]string{"text": b6DispatchInput, "author_id": b6Human})
		stepMust(t, err)
		hash := sha256.Sum256(intent)
		stepMust(t, pgx.BeginFunc(ctx, writer, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO arclet_core.messaging_route
				(bot_id,channel_id,human_id,session_id,enabled) VALUES ($1,$2,$3,$4,true)`, b6Bot, b6DM, b6Human, session); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO arclet_core.messaging_ingress
				(bot_id,channel_id,message_id,author_id,intent_hash,root_task_id) VALUES ($1,$2,$3,$4,$5,$6)`,
				b6Bot, b6DM, b6Inbound, b6Human, hash[:], root)
			return err
		}))
	}

	// Complete the real turn before starting a new gateway runtime, forcing
	// the restart-after-queue/before-claim order (design review R1).
	lease, err := e.Acquire(ctx, session)
	stepMust(t, err)
	driveErr := lease.Drive(ctx)
	stepMust(t, lease.Release(ctx))
	stepMust(t, driveErr)
	b6Want(t, "model opens", opens.Load(), int64(1))
	kind, resultField, result := "answer", "text", b6DispatchText
	if order == "aborted" {
		kind, resultField, result = "aborted", "error", b6Abort
		b6Want(t, "answers for aborted root", b6Count(t, observer,
			`SELECT count(*) FROM arclet_core.entry WHERE task_id=$1 AND kind='answer'`, root), 0)
	}
	var entry int64
	stepMust(t, observer.QueryRow(ctx, `SELECT en.id FROM arclet_core.submission s
		JOIN arclet_core.task t ON t.id=s.task_id JOIN arclet_core.entry en ON en.task_id=t.id
		JOIN arclet_core.outbox o ON o.entry_id=en.id
		WHERE s.session_id=$1 AND s.request_id=$2 AND t.id=$3 AND t.session_id=$1 AND t.parent_id IS NULL
		AND t.kind=$4 AND t.state='done' AND t.result->>($5::text)=$6 AND en.session_id=$1 AND en.kind=$7 AND en.body->>'text'=$8`,
		session, request, root, engine.TurnKind, resultField, result, kind, b6DispatchText).Scan(&entry))
	b6Want(t, "exact transcript outbox count", b6Count(t, observer, `SELECT count(*) FROM arclet_core.outbox WHERE entry_id=$1`, entry), 1)

	if order == "unrouted" || order == "aborted" {
		_, passes, stop := start()
		passes.fence(t)
		stop()
		b6Want(t, "delivery receipts for "+order+" answer", b6Count(t, observer, `SELECT count(*) FROM arclet_core.delivery_receipt`), 0)
		b6Want(t, "transport calls for "+order+" answer", len(fake.observed("")), 0)
		return
	}

	b6Want(t, "queued receipts for original answer", b6Count(t, observer, `SELECT count(*) FROM arclet_core.delivery_receipt
		WHERE root_task_id=$1 AND answer_entry_id=$2 AND bot_id=$3 AND channel_id=$4 AND message_id=$5 AND state='queued'`,
		root, entry, b6Bot, b6DM, b6Inbound), 1)
	queued := b6ReceiptFor(t, observer, root)
	b6Want(t, "queued create spend", queued.sends, 0)
	b6Want(t, "queued readback spend", queued.reads, 0)
	b6Want(t, "original receipt window", queued.deadline.Sub(queued.due), time.Minute)
	if queued.key == "" {
		t.Fatal("setup: missing operation key")
	}
	t.Log("setup: original root done, exact answer and outbox committed, one linked queued receipt")
	if order == "expired" {
		// Age the already queued receipt in PostgreSQL without spending budget.
		_, err := observer.Exec(ctx, `UPDATE arclet_core.delivery_receipt SET
			deadline=statement_timestamp(), next_due_at=statement_timestamp()-interval '60 seconds' WHERE root_task_id=$1`, root)
		stepMust(t, err)
	}
	_, passes, stop := start()

	switch order {
	case "committed":
		// The unchanged queue worker does full passes without entering
		// create. A fixture failure to make progress is not behavioral RED.
		end := passes.started.Load() + 2
		stepWait(t, "dispatch entry or a complete gateway worker pass", func() bool {
			return len(fake.observed("create")) > 0 || passes.started.Load() >= end
		})
		calls := fake.observed("create")
		// First behavioral assertion on unchanged product bytes (B6-F5).
		b6Want(t, "dispatch transport calls for queued receipt", len(calls), 1)
		b6CheckCreate(t, calls[0], queued)
		claimed := b6ReceiptFor(t, observer, root)
		b6Want(t, "receipt state at held create", claimed.state, "queued")
		b6Want(t, "durable create spend before I/O", claimed.sends, 1)
		b6Want(t, "durable intent attempt before I/O", claimed.attempt, int64(1))
		if claimed.generation <= 0 {
			t.Fatal("missing durable create generation")
		}
		b6Want(t, "deadline after claim", claimed.deadline, queued.deadline)
		b6Want(t, "remote effects before create release", fake.effects(), 0)
		b6Want(t, "readbacks before create ACK", len(fake.observed("readback")), 0)
		create()
		stepWait(t, "held readback entry", func() bool { return len(fake.observed("readback")) > 0 })
		sent := b6ReceiptFor(t, observer, root)
		b6Want(t, "receipt state before readback returns", sent.state, "sent")
		b6Want(t, "sent platform ID", sent.platform, b6FirstReply)
		b6Want(t, "readback spend before I/O", sent.reads, 1)
		reads := fake.observed("readback")
		b6Want(t, "readback calls", len(reads), 1)
		b6Want(t, "readback exact target", [3]string{reads[0].bot, reads[0].channel, reads[0].id}, [3]string{b6Bot, b6DM, b6FirstReply})
		b6CheckCallDeadline(t, reads[0], queued.deadline)
		read()
		settled := b6WaitReceipt(t, observer, root, "delivered")
		b6Want(t, "delivered platform ID", settled.platform, b6FirstReply)
		stop()
		// Exercise legacy admission's replay/conflict, not fake Discord ingress.
		replay, fresh, err := e.SubmitTurnOnce(ctx, session, request, b6DispatchInput, "")
		stepMust(t, err)
		b6Want(t, "replay root", replay, root)
		b6Want(t, "replay admission", fresh, false)
		_, fresh, err = e.SubmitTurnOnce(ctx, session, request, "changed synthetic prompt", "")
		b6Want(t, "conflicting replay disposition", errors.Is(err, engine.ErrConflict), true)
		b6Want(t, "conflicting replay admission", fresh, false)
		_, passes, stop = start()
		passes.fence(t)
		stop()
		b6Want(t, "model opens after restart/re-drive", opens.Load(), int64(1))
		b6Want(t, "submissions after replay/conflict", b6Count(t, observer, `SELECT count(*) FROM arclet_core.submission`), 1)
		b6Want(t, "receipts after replay/conflict", b6Count(t, observer, `SELECT count(*) FROM arclet_core.delivery_receipt`), 1)
		b6Want(t, "receipt after restart/re-drive", b6ReceiptFor(t, observer, root), settled)
		b6Want(t, "creates after restart/re-drive", len(fake.observed("create")), 1)
		b6Want(t, "readbacks after restart/re-drive", len(fake.observed("readback")), 1)
		b6Want(t, "remote effects after restart/re-drive", fake.effects(), 1)
	case "lost_ack":
		failed := b6WaitReceipt(t, observer, root, "failed")
		b6Want(t, "ambiguous send reason", failed.reason, "send_unconfirmed")
		b6Want(t, "inferred platform ID", failed.platform, "")
		b6Want(t, "ambiguous send spend", failed.sends, 1)
		b6Want(t, "deadline after ambiguous send", failed.deadline, queued.deadline)
		stop()
		_, passes, stop = start()
		passes.fence(t)
		stop()
		b6Want(t, "ambiguous receipt after restart", b6ReceiptFor(t, observer, root), failed)
		calls := fake.observed("create")
		b6Want(t, "creates after lost ACK", len(calls), 1)
		b6CheckCreate(t, calls[0], queued)
		b6Want(t, "readbacks without a trusted ID", len(fake.observed("readback")), 0)
		b6Want(t, "remote effects after lost ACK", fake.effects(), 1)
	case "wrong_readback":
		failed := b6WaitReceipt(t, observer, root, "failed")
		b6Want(t, "wrong-ID readback reason", failed.reason, "delivery_unconfirmed")
		b6Want(t, "confirmed ID retained", failed.platform, b6FirstReply)
		passes.fence(t)
		stop()
		b6Want(t, "creates after wrong readback", len(fake.observed("create")), 1)
		reads := fake.observed("readback")
		if len(reads) < 1 || len(reads) > 3 {
			t.Fatalf("readback entries = %d, want 1 to 3", len(reads))
		}
		b6Want(t, "persisted readback spend", failed.reads, len(reads))
		for _, call := range reads {
			b6Want(t, "retry targets original platform ID", [3]string{call.bot, call.channel, call.id}, [3]string{b6Bot, b6DM, b6FirstReply})
			b6CheckCallDeadline(t, call, queued.deadline)
		}
	case "retry_budget":
		var first b6Receipt
		stepWait(t, "first proven no-create persisted with a new due time", func() bool {
			first = b6ReceiptFor(t, observer, root)
			calls := fake.observed("create")
			return len(calls) == 1 && first.state == "queued" && first.sends == 1 &&
				!first.due.Before(calls[0].at.Add(4*time.Second).Truncate(time.Microsecond))
		})
		stop()
		_, passes, stop = start()
		passes.fence(t)
		b6Want(t, "retry due time and spend survived restart", b6ReceiptFor(t, observer, root), first)
		b6Want(t, "creates before durable retry due time", len(fake.observed("create")), 1)
		failed := b6WaitReceipt(t, observer, root, "failed")
		b6Want(t, "budget exhaustion reason", failed.reason, "retry_exhausted")
		b6Want(t, "persisted create spend", failed.sends, 3)
		b6Want(t, "deadline after retries", failed.deadline, queued.deadline)
		passes.fence(t)
		stop()
		calls := fake.observed("create")
		b6Want(t, "total retry creates", len(calls), 3)
		for i, call := range calls {
			b6CheckCreate(t, call, queued)
			if i != 0 && call.at.Sub(calls[i-1].at) < 4*time.Second {
				t.Fatal("retry entered transport before the qualified delay")
			}
		}
		b6Want(t, "readbacks after proven no-create", len(fake.observed("readback")), 0)
		b6Want(t, "effects after proven no-create", fake.effects(), 0)
	case "expired":
		failed := b6WaitReceipt(t, observer, root, "failed")
		b6Want(t, "expired receipt reason", failed.reason, "expired_unsent")
		b6Want(t, "expired receipt spend", failed.sends, 0)
		passes.fence(t)
		stop()
		b6Want(t, "creates after cutoff", len(fake.observed("create")), 0)
		b6Want(t, "readbacks after cutoff", len(fake.observed("readback")), 0)
	}
}

func b6Prefix(t *testing.T, observer *pgxpool.Pool, client *http.Client) {
	t.Helper()
	// Use unbound sessions: the dedicated-session refusal cannot mask R2.
	// Enforcement point: POST /session/{session}, beside the sched- guard
	// in cmd/arclet/main.go:507-509 on the adopted baseline.
	for _, tc := range []struct {
		session, request string
		status           int
	}{
		{"prefix-msg", "msg-" + b6Inbound, http.StatusBadRequest},
		{"prefix-sched", "sched-fixture", http.StatusBadRequest},
		{"prefix-plain", "plain-fixture", http.StatusAccepted},
	} {
		payload, err := json.Marshal(turn{Request: tc.request, Prompt: b6DispatchInput})
		stepMust(t, err)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://arclet/session/"+tc.session, strings.NewReader(string(payload)))
		stepMust(t, err)
		res, err := client.Do(req)
		stepMust(t, err)
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		stepMust(t, err)
		b6Want(t, tc.request+" HTTP status", res.StatusCode, tc.status)
		if tc.status == http.StatusBadRequest {
			b6Want(t, "reserved-prefix refusal", string(body), "invalid turn\n")
			b6Want(t, "session created for refused prefix", b6Count(t, observer, `SELECT count(*) FROM arclet_core.session WHERE id=$1`, tc.session), 0)
		} else {
			b6Want(t, "plain admission", b6Count(t, observer, `SELECT count(*) FROM arclet_core.submission WHERE session_id=$1 AND request_id=$2`, tc.session, tc.request), 1)
		}
	}
}

// Package engine is the durable task engine on Postgres: checkpointed task
// steps, and session leases fenced by generation so one runtime owns a session.
package engine

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NevrLabs/arclet/internal/memory"
	"github.com/NevrLabs/arclet/internal/redact"
	"github.com/NevrLabs/arclet/internal/workspace"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Limits are unmeasured defaults; tests shorten some.
type Limits struct {
	LeaseTTL        time.Duration
	LockTimeout     time.Duration
	TxTimeout       time.Duration
	RestartLimit    int
	CheckpointBytes int
	CheckpointEvery time.Duration
	StopBytes       int
	StopAge         time.Duration
	ChunkMax        int
	CancelAfter     time.Duration
}

var DefaultLimits = Limits{
	LeaseTTL: 30 * time.Second, LockTimeout: 2 * time.Second, TxTimeout: 10 * time.Second,
	RestartLimit: 5, CheckpointBytes: 4 << 10, CheckpointEvery: time.Second,
	StopBytes: 64 << 10, StopAge: 5 * time.Second, ChunkMax: 64 << 10, CancelAfter: 10 * time.Second,
}

var (
	ErrFenced          = errors.New("lease fence failed")
	ErrLeaseHeld       = errors.New("lease held by another runtime")
	ErrConflict        = errors.New("request_id reused with a different payload")
	ErrNoSession       = errors.New("no such session")
	ErrReservedSession = errors.New("reserved messaging session")
	// ErrInsecureTransport carries no DSN text, so callers may show it.
	ErrInsecureTransport = errors.New("non-loopback PostgreSQL TCP requires sslmode=verify-full or verify-ca")
)

// Connect requires verified TLS for remote TCP and uses a catalog-only search
// path, lock_timeout and transaction_timeout (PostgreSQL 17+).
func Connect(ctx context.Context, dsn string, lim Limits) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	c := cfg.ConnConfig
	if !safePostgresTransport(c.Host, c.Port, c.TLSConfig) {
		return nil, ErrInsecureTransport
	}
	for _, fallback := range c.Fallbacks {
		if !safePostgresTransport(fallback.Host, fallback.Port, fallback.TLSConfig) {
			return nil, ErrInsecureTransport
		}
	}
	c.RuntimeParams["search_path"] = "pg_catalog"
	c.RuntimeParams["lock_timeout"] = strconv.FormatInt(lim.LockTimeout.Milliseconds(), 10)
	c.RuntimeParams["transaction_timeout"] = strconv.FormatInt(lim.TxTimeout.Milliseconds(), 10)
	return pgxpool.NewWithConfig(ctx, cfg)
}

func safePostgresTransport(host string, port uint16, conf *tls.Config) bool {
	network, _ := pgconn.NetworkAddress(host, port)
	ip, _ := netip.ParseAddr(host)
	if network == "unix" || strings.EqualFold(host, "localhost") || ip.Unmap().IsLoopback() {
		return true
	}
	// pgx consumes sslmode while parsing. Inspect the effective policy:
	// verify-full uses built-in verification, verify-ca a chain callback.
	return conf != nil && (!conf.InsecureSkipVerify || conf.VerifyPeerCertificate != nil)
}

// WithDatabase returns dsn (URL form) pointing at database name.
func WithDatabase(dsn, name string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", err
	}
	u.Path = "/" + name
	return u.String(), nil
}

// WorkspaceBinding identifies the approved workspace and its protected key.
type WorkspaceBinding struct {
	Scope string
	Key   os.FileInfo
	Root  os.FileInfo
	Path  string
	Mount string
}

// firedLookupFunc reads whether a task's root turn is scheduler-fired.
type firedLookupFunc func(context.Context, contextQuery, int64) (bool, error)

type Engine struct {
	Pool          *pgxpool.Pool
	Runtime       string
	Lim           Limits
	Handlers      map[string]Handler
	Tools         map[string]Tool // built-ins; immutable once workers start
	mcpTools      atomic.Pointer[map[string]Tool]
	Model         Model
	redactKey     []byte        // validated install key, bound before workers start
	ModelRegistry ModelRegistry // nil keeps legacy routing for unpinned work
	Skill         string        // operator skill for schedules and delegated turns

	// Workspace is bound at startup independently of the tool registry.
	Workspace       WorkspaceBinding
	runTests        *runTestsRegistration // bound at startup with the workspace
	shell           *shellRegistration
	workspaceOpen   WorkspaceOpen
	workspaceCWD    bool
	workspaceWrites func() bool
	writeObserve    func(context.Context, string, string) error
	// ponytail: serialize all roots; shard only with measured contention.
	workspaceWriteLock sync.Mutex

	ContextTokens int            // zero uses the default; set before admitting work
	InputProfile  *InputProfile  // immutable operator-installed route; nil means text only
	standing      *memoryInstall // bound by the standalone gateway before workers start

	// Advisory last-dispatch context meter, kept in-process (see recordUsage).
	usageMu sync.Mutex
	usage   map[string]sessionUsage

	// EditorReady waits for local holder confirmation of a picked root and
	// returns its original deadline, or zero. Set before starting workers.
	EditorReady func(context.Context, string, int64) time.Time
	// EditorDeclarationCurrent checks the exact live gateway entry for the
	// fixed declaration, inert spawn and intent. No I/O or wait; set before workers.
	EditorDeclarationCurrent func(session string, root int64, originalDeadline time.Time) bool
	// EditorRelay is called only by the child attempt that acknowledged fresh
	// intent. It owns the in-memory gateway slot, not durable settlement.
	EditorRelay func(EditorStart) (EditorReceipt, error)

	// test hooks
	noRenew            bool              // no background renewal
	trace              func(string, int) // engine events
	afterLock          func()            // pause inside Acquire after the row lock
	afterTool          func()            // pause after a tool succeeded, before its result commit
	beforeSubmitCommit func()            // pause inside Submit after the new rows are written
	afterSignalLock    func()            // pause inside Signal after the task row lock
	afterPickLock      func()            // pause inside pick after the task row lock
	firedLookup        firedLookupFunc   // override the fired-origin read
	beforeCheckpoint   func()            // pause before a stream checkpoint commit
	streamTick         func()            // top of each stream-loop iteration, before its clock sample
	afterCommitPublish func()            // a checkpoint result was handed to the stream loop
}

func (e *Engine) tr(ev string, n int) {
	if e.trace != nil {
		e.trace(ev, n)
	}
}

// ---- handlers -------------------------------------------------------------

type Handler func(ctx context.Context, s Step) (Outcome, error)

type Step struct {
	TaskID      int64
	SessionID   string
	Phase       int
	Input       json.RawMessage
	Checkpoint  json.RawMessage
	WaitResult  string // "", "signal", "timeout", "child"
	SignalValue json.RawMessage
}

type outKind int

const (
	outNext outKind = iota
	outDone
	outSleep
	outSpawn
	outNoop // no further settlement (reserved child already handled)
)

type Outcome struct {
	kind           outKind
	checkpoint     json.RawMessage
	result         json.RawMessage
	signal         string
	until          *time.Time
	childKind      string
	childInput     json.RawMessage
	bind           *string
	omission       *contextOmission
	compact        *compactInput // only the turn planner may spawn this kind
	contextRefusal bool
	memoryBound    bool
	memoryStep     *toolInput // settle a standing-memory prepare or effect under the attempt fence
}

// Bound binds a sleep to the hash of the resolved arguments it approves; a
// signal carrying another hash is rejected.
func (o Outcome) Bound(hash string) Outcome { o.bind = &hash; return o }

func mustJSON(v any) json.RawMessage {
	if raw, ok := v.(json.RawMessage); ok && raw != nil {
		return raw
	}
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// Next commits cp and continues with the next phase.
func Next(cp any) Outcome { return Outcome{kind: outNext, checkpoint: mustJSON(cp)} }

// Done ends the task with res.
func Done(res any) Outcome { return Outcome{kind: outDone, result: mustJSON(res)} }

// Sleep commits cp and waits for signal or until (zero = no timeout). The wait
// id is the phase the task resumes at.
func Sleep(cp any, signal string, until time.Time) Outcome {
	o := Outcome{kind: outSleep, checkpoint: mustJSON(cp), signal: signal}
	if !until.IsZero() {
		o.until = &until
	}
	return o
}

// Spawn commits cp, starts a child task and waits for its result.
func Spawn(cp any, kind string, input any) Outcome {
	return Outcome{kind: outSpawn, checkpoint: mustJSON(cp), childKind: kind, childInput: mustJSON(input)}
}

// ---- sessions and admission -------------------------------------------------

func (e *Engine) CreateSession(ctx context.Context, id string) error {
	return createSession(ctx, e.Pool, id)
}

func createSession(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, id string) error {
	_, err := insertSession(ctx, db, id, nil, nil)
	return err
}

func insertSession(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, id string, parent *string, pin json.RawMessage) (bool, error) {
	tag, err := db.Exec(ctx, `WITH s AS (INSERT INTO arclet_core.session(id,parent_id,workspace_binding) VALUES ($1,$2,$3)
		ON CONFLICT DO NOTHING RETURNING id) INSERT INTO arclet_core.lease(session_id) SELECT id FROM s`, id, parent, pin)
	return tag.RowsAffected() == 1, err
}

func lockSessionAdmission(ctx context.Context, tx pgx.Tx, session string) error {
	var one int
	return tx.QueryRow(ctx, `SELECT 1 FROM arclet_core.session WHERE id=$1 FOR NO KEY UPDATE`, session).Scan(&one)
}

func reservedMessagingSession(ctx context.Context, tx pgx.Tx, session string) (bool, error) {
	var reserved bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM arclet_core.delivery_destination WHERE session_id=$1)
		OR EXISTS(SELECT 1 FROM arclet_core.messaging_route WHERE session_id=$1)`, session).Scan(&reserved)
	return reserved, err
}

// Submit admits a task and its inbox entry exactly once per (session, requestID).
func (e *Engine) Submit(ctx context.Context, session, requestID, kind string, input any) (int64, error) {
	raw := mustJSON(input)
	id, _, err := e.submit(ctx, session, requestID, kind, raw, raw, nil)
	return id, err
}

func (e *Engine) submit(ctx context.Context, session, requestID, kind string, raw, request json.RawMessage, candidate func(int64)) (int64, bool, error) {
	if IsChildReportRequest(requestID) {
		return 0, false, errors.New("reserved request_id")
	}
	var id int64
	var inserted bool
	err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		var err error
		id, inserted, err = e.submitTx(ctx, tx, session, requestID, kind, raw, request, candidate, false, false)
		return err
	})
	return id, inserted && err == nil, err
}

// submitTx is admission inside an existing transaction; FireDueSchedules uses
// it so the occurrence claim and its admission commit together. The insert
// flag is provisional until the caller successfully commits.
func (e *Engine) submitTx(ctx context.Context, tx pgx.Tx, session, requestID, kind string, raw, request json.RawMessage, candidate func(int64), report, ingress bool) (int64, bool, error) {
	if requestID == "" {
		return 0, false, errors.New("request_id is required")
	}
	if kind == compactKind {
		return 0, false, errors.New("reserved task kind")
	}
	var media storedTurn
	var structured bool
	if kind == TurnKind {
		var refusal *InputRefusal
		media, structured, refusal = decodePartsTurn(raw, false)
		if refusal != nil {
			return 0, false, refusal
		}
		if structured {
			request = mustJSON(media.partInput)
		}
	}
	namespace := kind + "\x00"
	if report {
		namespace += "report\x00"
	}
	h := sha256.Sum256(append([]byte(namespace), request...))
	if kind == TurnKind || kind == MemoryKind {
		// Allocate in commit order within a conversation. A higher turn ID
		// must not become runnable while a lower turn ID is still invisible.
		if err := lockSessionAdmission(ctx, tx, session); err != nil {
			return 0, false, err
		}
	}
	var id int64
	if err := tx.QueryRow(ctx, `SELECT nextval('arclet_core.task_id_seq')`).Scan(&id); err != nil {
		return 0, false, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO arclet_core.submission(session_id, request_id, payload_hash, task_id, report)
		VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, session, requestID, h[:], id, report)
	if err != nil {
		return 0, false, err
	}
	if tag.RowsAffected() == 1 {
		if !ingress {
			reserved, err := reservedMessagingSession(ctx, tx, session)
			if err != nil {
				return 0, false, err
			}
			if reserved {
				return 0, false, ErrReservedSession
			}
		}
		if kind == "model" && e.ModelRegistry != nil {
			return 0, false, ErrPinnedModelUnavailable
		}
		if kind == TurnKind {
			if err := e.initWorkspace(ctx, tx, session); err != nil {
				return 0, false, err
			}
			policy := defaultContextPolicy()
			var selection *modelSelection
			if e.ModelRegistry != nil {
				var tokens int
				selection, tokens, err = e.freezeSessionModel(ctx, tx, session)
				if err != nil {
					return 0, false, err
				}
				policy.Tokens, policy.Explicit = tokens, true
			} else if e.ContextTokens != 0 {
				policy.Tokens, policy.Explicit = e.ContextTokens, true
			}
			profile := e.turnInputProfile()
			if structured {
				// Recheck authority only for a new insert. An exact retry can
				// recover its original ID even after the route is withdrawn.
				if refusal := profile.checkAdmission(media.Parts); refusal != nil {
					return 0, false, refusal
				}
				media.InputRoute = profile.route()
			} else {
				in, _, ok := decodeTurn(raw)
				if !ok {
					return 0, false, errors.New("invalid turn input")
				}
				media.turnInput = in
			}
			if !policy.valid() {
				return 0, false, errors.New("invalid context window")
			}
			skill, err := freezeSkill(ctx, tx, session, &media)
			if err != nil {
				return 0, false, err
			}
			pin, err := e.freezeMemory(ctx, tx)
			if err != nil {
				return 0, false, err
			}
			media.ChildReport = IsChildReportRequest(requestID)
			raw = mustJSON(struct {
				storedTurn
				Budget         contextPolicy    `json:"context_budget"`
				Memory         *memory.Snapshot `json:"memory_snapshot,omitempty"`
				SkillSnapshot  *skillSnapshot   `json:"skill_snapshot,omitempty"`
				ModelSelection *modelSelection  `json:"model_selection,omitempty"`
			}{media, policy, pin, skill, selection})
		}
		_, err = tx.Exec(ctx, `WITH task AS (
			INSERT INTO arclet_core.task(id, session_id, kind, input) VALUES ($1,$2,$3,$4) RETURNING id
		), inbox AS (
			INSERT INTO arclet_core.entry(session_id, task_id, kind, body)
			SELECT $2, id, 'inbox', jsonb_build_object('request_id', $5::text, 'kind', $3::text, 'input', CASE WHEN $3::text='turn' THEN $4::jsonb-ARRAY['memory_snapshot','skill_snapshot','skill','model_selection'] ELSE $4::jsonb END)
			FROM task RETURNING id
		)
		INSERT INTO arclet_core.outbox(entry_id) SELECT id FROM inbox`, id, session, kind, raw, requestID)
		if err != nil {
			return 0, false, err
		}
		if candidate != nil && kind == TurnKind {
			candidate(id)
		}
		if e.beforeSubmitCommit != nil {
			e.beforeSubmitCommit()
		}
		return id, true, nil
	}
	var prev []byte
	if err := tx.QueryRow(ctx, `SELECT payload_hash, task_id FROM arclet_core.submission WHERE session_id=$1 AND request_id=$2`,
		session, requestID).Scan(&prev, &id); err != nil {
		return 0, false, err
	}
	if string(prev) != string(h[:]) {
		return 0, false, ErrConflict
	}
	return id, false, nil
}

// Cancel settles one admitted turn or memory command and its unfinished engine
// children, and discards settled editor projections. It takes
// the lease lock before the root and children, without requiring ownership.
// A terminal admission is untouched; a missing pair returns pgx.ErrNoRows.
func (e *Engine) Cancel(ctx context.Context, session, request string) error {
	return pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		if err := lockRow(ctx, tx, "NO KEY UPDATE", session); errors.Is(err, ErrNoSession) {
			return pgx.ErrNoRows
		} else if err != nil {
			return err
		}
		var id int64
		var state string
		if err := tx.QueryRow(ctx, `SELECT t.id, t.state FROM arclet_core.submission s
			JOIN arclet_core.task t ON t.id=s.task_id
			WHERE s.session_id=$1 AND s.request_id=$2 AND t.kind IN ($3,$4)
			FOR NO KEY UPDATE OF t`, session, request, TurnKind, MemoryKind).Scan(&id, &state); err != nil {
			return err
		}
		if state == "done" || state == "faulted" {
			return nil
		}
		// Only unfinished tasks are stopped. Discard settled editor projections
		// separately in the same transaction, without rewriting their attempts.
		if _, err := tx.Exec(ctx, `WITH editor_children AS (
			SELECT id FROM arclet_core.task WHERE parent_id=$1 AND session_id=$2
			AND kind='tool' AND input->>'tool'=$3
		), stopped AS (
			UPDATE arclet_core.task SET state='done', result='{"cancelled":true}',
				checkpoint=CASE WHEN id=$1 AND EXISTS (SELECT 1 FROM editor_children)
					THEN jsonb_build_object('steps', checkpoint->'steps')
					WHEN wait_signal=$4 AND jsonb_typeof(checkpoint)='object'
					THEN checkpoint - ARRAY['approval','approval_draft','approval_operation']
					WHEN checkpoint ? 'context_child_id' THEN checkpoint - ARRAY['context_child_id','context_wait_phase']
					ELSE checkpoint END,
			signal_value=CASE WHEN wait_signal=$4 OR checkpoint ? 'context_child_id'
						OR (id=$1 AND EXISTS (SELECT 1 FROM editor_children)) THEN NULL ELSE signal_value END,
			wait_result=CASE WHEN wait_signal=$4 OR checkpoint ? 'context_child_id'
						OR (id=$1 AND EXISTS (SELECT 1 FROM editor_children)) THEN NULL ELSE wait_result END
			WHERE (id=$1 OR (parent_id=$1 AND kind IN ('tool',$5) AND session_id=$2))
			AND state NOT IN ('done','faulted') RETURNING id
		), discarded AS (
			UPDATE arclet_core.task SET result='{"discarded":"parent_cancelled"}'
			WHERE id IN (SELECT id FROM editor_children) AND state IN ('done','faulted')
			AND result->'providers' IS NOT NULL
		)
		UPDATE arclet_core.attempt SET state='done'
		WHERE task_id IN (SELECT id FROM stopped) AND state='running'`, id, session, editorToolName, approvalSignal, compactKind); err != nil {
			return err
		}
		if err := e.reportChildTurn(ctx, tx, session, id, "cancelled", nil); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `SELECT pg_notify('arclet_session', $1)`, session)
		return err
	})
}

var errAdmissionCancelled = errors.New("admission cancelled")

func (l *Lease) runAdmission(ctx context.Context, t *task) error {
	work, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	// ponytail: short bounded reads of the durable result work across runtimes;
	// switch to NOTIFY plus polling if the number of active sessions grows.
	poll := min(100*time.Millisecond, l.e.Lim.CancelAfter/4)
	if poll <= 0 {
		poll = 100 * time.Millisecond
	}
	cancelled := func() bool {
		query, cancel := context.WithTimeout(work, poll)
		defer cancel()
		var yes bool
		return l.e.Pool.QueryRow(query, `SELECT coalesce(result @> '{"cancelled":true}', false)
			FROM arclet_core.task WHERE id=$1`, t.id).Scan(&yes) == nil && yes
	}
	if cancelled() {
		return nil // Cancel won between pick and the provider call.
	}
	go func() {
		ticker := time.NewTicker(poll)
		defer ticker.Stop()
		for {
			select {
			case <-work.Done():
				return
			case <-ticker.C:
				if cancelled() {
					stop(errAdmissionCancelled)
					return
				}
			}
		}
	}()
	var err error
	firstClaim := t.kind == TurnKind && t.parent == nil && t.phase == 0 && t.attempt == 1 && l.e.EditorReady != nil
	if firstClaim {
		err = l.claimEditor(work, t)
		if cancelled() {
			return nil
		}
	}
	if err == nil && work.Err() == nil {
		if firstClaim && l.draining.Load() {
			err = l.drainAttempt(work, t, nil)
		} else {
			err = l.run(work, t)
		}
	} else if err == nil {
		err = context.Cause(work)
	}
	if errors.Is(context.Cause(work), errAdmissionCancelled) {
		return nil // Already durable; keep driving other admissions.
	}
	return err
}

// claimEditor waits without a transaction. The lease lock then orders the
// exact running attempt check against Cancel and takeover. Later actions must
// recheck both durable and live state; this is only the initial claim.
func (l *Lease) claimEditor(ctx context.Context, t *task) error {
	if l.draining.Load() {
		return nil
	}
	// Wake only the holder wait. Drain still needs ctx to settle the attempt.
	wait, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(l.drainCtx, cancel)
	deadline := l.e.EditorReady(wait, l.Session, t.id)
	stop()
	cancel()
	if ctx.Err() != nil || l.draining.Load() || !time.Now().Before(deadline) {
		return nil
	}
	var current bool
	err := l.Commit(ctx, func(tx pgx.Tx) (err error) {
		current, err = l.turnAttemptCurrent(ctx, tx, t.id, 0, 1)
		return err
	})
	if err != nil {
		return err
	}
	if !current {
		return ErrFenced
	}
	if ctx.Err() == nil && !l.draining.Load() && time.Now().Before(deadline) {
		l.editorRoot, l.editorDeadline = t.id, deadline
		l.editorBatch, l.editorSpawnSpent, l.editorChild, l.editorPending = nil, false, 0, false
	}
	return nil
}

// turnAttemptCurrent checks the exact current root/attempt under the lease fence.
func (l *Lease) turnAttemptCurrent(ctx context.Context, tx pgx.Tx, id int64, phase, attempt int) (current bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM arclet_core.task t JOIN arclet_core.attempt a ON a.task_id=t.id
		WHERE t.id=$1 AND t.session_id=$2 AND t.parent_id IS NULL AND t.kind=$3
		AND t.phase=$6 AND t.state='running' AND a.attempt_no=$7 AND a.state='running'
		AND a.runtime_id=$4 AND a.lease_generation=$5
		AND a.attempt_no=(SELECT max(attempt_no) FROM arclet_core.attempt WHERE task_id=t.id)
		)`, id, l.Session, TurnKind, l.e.Runtime, l.Gen, phase, attempt).Scan(&current)
	return current, err
}

func (l *Lease) editorDeclarationLive(ctx context.Context) bool {
	return ctx.Err() == nil && l.ctx.Err() == nil && !l.draining.Load() && time.Now().Before(l.editorDeadline)
}

func (l *Lease) editorDeclarationCurrent(ctx context.Context, root int64) bool {
	return l.editorDeclarationLive(ctx) && l.e.EditorDeclarationCurrent(l.Session, root, l.editorDeadline) && l.editorDeclarationLive(ctx)
}

func (l *Lease) checkEditorDeclaration(ctx context.Context, t *task) (bool, error) {
	if t.id != l.editorRoot || t.kind != TurnKind || t.parent != nil || t.phase != 0 || t.attempt != 1 ||
		l.e.EditorDeclarationCurrent == nil || !l.editorDeclarationLive(ctx) {
		return false, nil
	}
	var declare bool
	err := pgx.BeginFunc(ctx, l.e.Pool, func(tx pgx.Tx) error {
		ok, err := lockLease(ctx, tx, "SHARE", l.Session, l.e.Runtime, l.Gen)
		if err != nil {
			return err
		}
		if !ok {
			return ErrFenced
		}
		// Same lock order as settlement. Inspect the attempt and lease clock
		// after waiting for the root, before consulting the gateway map.
		if ok, err = taskRunning(ctx, tx, t.id); err != nil {
			return err
		}
		if !ok {
			return ErrFenced
		}
		if ok, err = l.turnAttemptCurrent(ctx, tx, t.id, 0, 1); err != nil {
			return err
		}
		if !ok {
			return ErrFenced
		}
		if ok, err = leaseCurrent(ctx, tx, l.Session, l.e.Runtime, l.Gen); err != nil {
			return err
		}
		if !ok {
			return ErrFenced
		}
		declare = l.editorDeclarationCurrent(ctx, t.id)
		return nil
	})
	return declare && err == nil, err
}

// ---- leases -------------------------------------------------------------------

type Lease struct {
	e         *Engine
	Session   string
	Gen       int64
	ctx       context.Context
	cancel    context.CancelCauseFunc
	drainCtx  context.Context
	wakeDrain context.CancelFunc
	draining  atomic.Bool
	pickMu    sync.Mutex // serializes Drain with starting a new attempt

	// Local first-attempt claim, scoped to this lease instance and generation.
	editorRoot       int64
	editorDeadline   time.Time
	editorBatch      map[string]struct{} // IDs from a declared batch's acknowledged Next
	editorPending    bool                // acknowledged batch contains a reserved call not yet processed
	editorSpawnSpent bool
	editorChild      int64 // acknowledged spawn receipt, not start authority
}

func ms(d time.Duration) int64 { return d.Milliseconds() }

// lockRow locks the session's lease row and fails if there is none.
func lockRow(ctx context.Context, tx pgx.Tx, mode, session string) error {
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM arclet_core.lease WHERE session_id=$1 FOR `+mode, session).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNoSession
	}
	return err
}

// lockLease locks the lease row, then evaluates the ownership check in a
// SECOND statement. A single locking SELECT does not guarantee a post-lock
// timestamp: PostgreSQL computes the select list before waiting for the row
// lock and does not re-evaluate it after a lock-only wait, so
// clock_timestamp() can predate the lock (found by spike S1).
func lockLease(ctx context.Context, tx pgx.Tx, mode, session, runtime string, gen int64) (bool, error) {
	if err := lockRow(ctx, tx, mode, session); err != nil {
		if errors.Is(err, ErrNoSession) {
			return false, nil
		}
		return false, err
	}
	return leaseCurrent(ctx, tx, session, runtime, gen)
}

// leaseCurrent requires the lease row lock to have been taken already.
func leaseCurrent(ctx context.Context, tx pgx.Tx, session, runtime string, gen int64) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT coalesce(runtime_id = $2 AND generation = $3 AND expires_at > clock_timestamp(), false)
		FROM arclet_core.lease WHERE session_id=$1`, session, runtime, gen).Scan(&ok)
	return ok, err
}

// Acquire takes the session's lease if it is free, released or expired, and
// reconciles attempts of older generations in the same transaction.
func (e *Engine) Acquire(ctx context.Context, session string) (*Lease, error) {
	var gen int64
	started := time.Now()
	err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		if err := lockRow(ctx, tx, "UPDATE", session); err != nil {
			return err
		}
		if e.afterLock != nil {
			e.afterLock()
		}
		var holder *string
		var expired bool
		if err := tx.QueryRow(ctx, `SELECT runtime_id, coalesce(expires_at < clock_timestamp(), true)
			FROM arclet_core.lease WHERE session_id=$1`, session).Scan(&holder, &expired); err != nil {
			return err
		}
		if holder != nil && !expired {
			return ErrLeaseHeld
		}
		if err := tx.QueryRow(ctx, `UPDATE arclet_core.lease SET runtime_id=$2, generation=generation+1,
			expires_at=clock_timestamp() + $3::bigint * interval '1 millisecond'
			WHERE session_id=$1 RETURNING generation`, session, e.Runtime, ms(e.Lim.LeaseTTL)).Scan(&gen); err != nil {
			return err
		}
		return e.reconcile(ctx, tx, session, gen)
	})
	if err != nil {
		return nil, err
	}
	lctx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	drainCtx, wakeDrain := context.WithCancel(context.Background())
	l := &Lease{e: e, Session: session, Gen: gen, ctx: lctx, cancel: cancel, drainCtx: drainCtx, wakeDrain: wakeDrain}
	if !e.noRenew {
		go l.keep(started)
	}
	return l, nil
}

// RecoverLeases makes abandoned attempts runnable without occupying a task slot.
func (e *Engine) RecoverLeases(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for range 32 {
		var found bool
		err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
			var session string
			err := tx.QueryRow(ctx, `SELECT l.session_id FROM arclet_core.lease l
				WHERE (l.runtime_id IS NULL OR l.expires_at < clock_timestamp())
				AND EXISTS (SELECT 1 FROM arclet_core.task t JOIN arclet_core.attempt a ON a.task_id=t.id
					WHERE t.session_id=l.session_id AND a.state='running' AND a.lease_generation<=l.generation)
				ORDER BY l.expires_at NULLS FIRST, l.session_id LIMIT 1 FOR UPDATE OF l SKIP LOCKED`).Scan(&session)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			found = true
			// Check the DB clock and owner after the row lock, as Acquire does.
			var gen int64
			err = tx.QueryRow(ctx, `UPDATE arclet_core.lease SET runtime_id=NULL, generation=generation+1
				WHERE session_id=$1 AND (runtime_id IS NULL OR expires_at < clock_timestamp())
				RETURNING generation`, session).Scan(&gen)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			return e.reconcile(ctx, tx, session, gen)
		})
		if err != nil || !found {
			return err
		}
	}
	return nil
}

func (e *Engine) reconcile(ctx context.Context, tx pgx.Tx, session string, gen int64) error {
	rows, err := tx.Query(ctx, `SELECT a.task_id, a.attempt_no FROM arclet_core.attempt a
		JOIN arclet_core.task t ON t.id = a.task_id
		WHERE t.session_id=$1 AND a.state='running' AND a.lease_generation < $2 ORDER BY a.task_id`, session, gen)
	if err != nil {
		return err
	}
	stale, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]int64, error) {
		var a [2]int64
		return a, r.Scan(&a[0], &a[1])
	})
	if err != nil {
		return err
	}
	for _, a := range stale {
		if err := closeInterrupted(ctx, tx, a[0], int(a[1])); err != nil {
			return err
		}
	}
	return nil
}

// closeInterrupted closes a running attempt as one crash and turns its stream,
// if any, into an aborted entry. Repeating it changes nothing.
func closeInterrupted(ctx context.Context, tx pgx.Tx, taskID int64, attempt int) error {
	// Lock task before attempt, as Cancel and finish do. A cancelled task's
	// attempt is already closed, so there is no crash or aborted entry.
	if _, err := tx.Exec(ctx, `SELECT id FROM arclet_core.task WHERE id=$1 FOR NO KEY UPDATE`, taskID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE arclet_core.attempt SET state='interrupted'
		WHERE task_id=$1 AND attempt_no=$2 AND state='running'`, taskID, attempt)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE arclet_core.task SET crash_count = crash_count + 1,
		state = CASE WHEN state='running' THEN 'ready' ELSE state END WHERE id=$1`, taskID); err != nil {
		return err
	}
	return closeAborted(ctx, tx, taskID, attempt)
}

// closeAborted writes the attempt's committed partial stream as an aborted
// transcript entry plus its outbox row, at most once.
func closeAborted(ctx context.Context, tx pgx.Tx, taskID int64, attempt int) error {
	_, err := tx.Exec(ctx, `WITH e AS (
		INSERT INTO arclet_core.entry(session_id, task_id, attempt_no, kind, body)
		SELECT t.session_id, l.task_id, l.attempt_no, 'aborted', jsonb_build_object('text', l.text)
		FROM arclet_core.live l JOIN arclet_core.task t ON t.id = l.task_id
		WHERE l.task_id=$1 AND l.attempt_no=$2
		ON CONFLICT DO NOTHING RETURNING id)
		INSERT INTO arclet_core.outbox(entry_id) SELECT id FROM e`, taskID, attempt)
	return err
}

// Ctx is cancelled when the lease is lost (self-fencing) or released.
func (l *Lease) Ctx() context.Context { return l.ctx }

// Commit runs fn in one transaction that first passes the lease fence.
func (l *Lease) Commit(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, l.e.Pool, func(tx pgx.Tx) error {
		ok, err := lockLease(ctx, tx, "SHARE", l.Session, l.e.Runtime, l.Gen)
		if err != nil {
			return err
		}
		if !ok {
			return ErrFenced
		}
		if err := fn(tx); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `SELECT pg_notify('arclet_session', $1)`, l.Session)
		return err
	})
}

func (l *Lease) renew(ctx context.Context) error {
	return pgx.BeginFunc(ctx, l.e.Pool, func(tx pgx.Tx) error {
		ok, err := lockLease(ctx, tx, "UPDATE", l.Session, l.e.Runtime, l.Gen)
		if err != nil {
			return err
		}
		if !ok {
			return ErrFenced
		}
		_, err = tx.Exec(ctx, `UPDATE arclet_core.lease SET expires_at = clock_timestamp() + $2::bigint * interval '1 millisecond'
			WHERE session_id=$1`, l.Session, ms(l.e.Lim.LeaseTTL))
		return err
	})
}

// keep renews at ttl/3 and self-fences (cancels the lease context, which
// kills the session's tools) as soon as one renewal fails, or when ttl/2
// passes since the start of the last successful renewal — measured by its own
// timer, so a renewal that hangs cannot postpone it.
func (l *Lease) keep(acquired time.Time) {
	ttl := l.e.Lim.LeaseTTL
	tick := time.NewTicker(ttl / 3)
	defer tick.Stop()
	last := acquired // start of the last successful renewal (or of acquisition)
	watchdog := time.NewTimer(time.Until(last.Add(ttl / 2)))
	defer watchdog.Stop()
	result := make(chan error, 1)
	var started time.Time
	inflight := false
	fence := func(cause error) {
		l.e.tr("self-fence", 0)
		l.cancel(cause)
	}
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-watchdog.C:
			fence(errors.New("lease not renewed within ttl/2"))
			return
		case <-tick.C:
			if inflight {
				continue
			}
			inflight, started = true, time.Now()
			l.e.tr("renew-start", 0)
			go func() { result <- l.renew(l.ctx) }()
		case err := <-result:
			inflight = false
			if err != nil {
				fence(fmt.Errorf("lease renewal failed: %w", err))
				return
			}
			if !time.Now().Before(last.Add(ttl / 2)) { // succeeded, but too late
				fence(errors.New("lease not renewed within ttl/2"))
				return
			}
			last = started
			watchdog.Reset(time.Until(last.Add(ttl / 2)))
			l.e.tr("renewed", 0)
		}
	}
}

// Release gives the lease up; a delayed release from an old owner matches nothing.
func (l *Lease) Release(ctx context.Context) error {
	l.cancel(errors.New("released"))
	_, err := l.e.Pool.Exec(ctx, `UPDATE arclet_core.lease SET runtime_id=NULL, generation=generation+1
		WHERE session_id=$1 AND runtime_id=$2 AND generation=$3`, l.Session, l.e.Runtime, l.Gen)
	return err
}

// Drain asks Drive to start no new attempt; a running model stream commits its
// checkpoint and its attempt as drained (not a crash). Once Drain returns, no
// attempt that was not already decided can start.
func (l *Lease) Drain() {
	l.pickMu.Lock()
	l.draining.Store(true)
	l.pickMu.Unlock()
	l.wakeDrain()
}

type MessageObservation = struct {
	Bot, Channel, ChannelType, Peer, Author, ID, ReplyTo, Body string
}

type MessageReply = struct {
	Bot, Channel, ReplyTo, OpKey, Body string
	AllowMentions                      bool
}

type MessageCreateResult = struct {
	Message    MessageObservation
	NoCreate   bool          // authoritative non-acceptance of this create
	RetryAfter time.Duration // positive only for transient non-acceptance
}

// MessagingTransport is the in-process seam. Implementations must honor
// cancellation, authenticate observations, and never retry a create internally.
// ReadBatch is reserved for ingress; dispatch never calls it.
type MessagingTransport = interface {
	ReadBatch(context.Context, string, string, int) ([]MessageObservation, error)
	CreateReply(context.Context, MessageReply) (MessageCreateResult, error)
	ReadMessage(context.Context, string, string, string) (MessageObservation, error)
}

// DispatchMessaging gives one due receipt a turn in the gateway's worker pass.
// Discovery is advisory; the lease and locked receipt decide who can dispatch.
func (e *Engine) DispatchMessaging(ctx context.Context, transport MessagingTransport) error {
	rows, err := e.Pool.Query(ctx, `SELECT c.id, c.session_id, c.bot_id, c.channel_id, c.origin, c.destination_id
		FROM (
			SELECT d.id, r.session_id, d.bot_id, d.channel_id, d.origin, 0::bigint AS destination_id, d.next_due_at
			FROM arclet_core.delivery_receipt d JOIN arclet_core.messaging_route r USING (bot_id, channel_id)
			JOIN arclet_core.lease l ON l.session_id=r.session_id
			WHERE d.origin='inbound' AND (d.state='queued' OR (d.state='sent' AND d.destination_id IS NULL))
			AND (l.runtime_id IS NULL OR l.expires_at < clock_timestamp())
			AND (d.next_due_at <= clock_timestamp() OR d.deadline <= clock_timestamp() OR NOT r.enabled
				OR (d.state='queued' AND (d.claim_generation IS NOT NULL OR d.claim_attempt IS NOT NULL)))
			UNION ALL
			SELECT d.id, x.session_id, x.bot_id, x.conversation_id, d.origin, x.id, d.next_due_at
			FROM arclet_core.delivery_receipt d JOIN arclet_core.delivery_destination x ON x.id=d.destination_id
			JOIN arclet_core.lease l ON l.session_id=x.session_id
			WHERE d.origin<>'inbound' AND d.state='queued'
			AND (l.runtime_id IS NULL OR l.expires_at < clock_timestamp())
			AND (d.next_due_at <= clock_timestamp() OR d.deadline <= clock_timestamp() OR NOT x.enabled
				OR d.claim_generation IS NOT NULL OR d.claim_attempt IS NOT NULL)
		) c
		ORDER BY c.next_due_at, c.id LIMIT 32`)
	if err != nil {
		return err
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (messageTarget, error) {
		var target messageTarget
		err := row.Scan(&target.id, &target.session, &target.bot, &target.channel, &target.origin, &target.destination)
		return target, err
	})
	if err != nil {
		return err
	}
	for _, target := range candidates {
		lease, err := e.Acquire(ctx, target.session)
		if errors.Is(err, ErrLeaseHeld) {
			continue
		}
		if err != nil {
			return err
		}
		worked, err := lease.dispatchMessage(ctx, transport, target)
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		releaseErr := lease.Release(release)
		cancel()
		if worked || err != nil || releaseErr != nil {
			return errors.Join(err, releaseErr)
		}
	}
	return nil
}

// ---- running tasks -------------------------------------------------------------

type task struct {
	id, attemptID int64
	parent        *int64
	kind          string
	phase, crash  int
	attempt       int
	input, cp     []byte
	sigval        []byte
	waitResult    *string
	waitSignal    *string
	waitBind      *string
	faulted       bool
}

// Drive runs the session's ready and due tasks until none is left, the lease
// is lost or a drain completes.
func (l *Lease) Drive(ctx context.Context) error { return l.drive(ctx, false) }

// DriveQuantum runs one pick, except for runnable work needed to keep a live
// editor call on its original lease. The ordinary picker still decides order.
func (l *Lease) DriveQuantum(ctx context.Context) error { return l.drive(ctx, true) }

func (l *Lease) drive(ctx context.Context, quantum bool) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop := context.AfterFunc(l.ctx, func() { cancel(context.Cause(l.ctx)) })
	defer stop()
	var root int64
	for !l.draining.Load() {
		t, err := l.pickForRoot(ctx, root)
		if err != nil {
			return errOr(ctx, err)
		}
		if t == nil {
			return nil
		}
		editorChild := t.id == l.editorChild
		if !t.faulted {
			run := l.run
			if t.kind == TurnKind || t.kind == MemoryKind || t.kind == compactKind ||
				(t.kind == "tool" && t.parent != nil) {
				run = l.runAdmission
			}
			if err := run(ctx, t); err != nil {
				return errOr(ctx, err)
			}
		}
		if quantum {
			if editorChild || (!l.editorPending && l.editorChild == 0) {
				return nil
			}
			root = l.editorRoot
		}
	}
	return nil
}

func errOr(ctx context.Context, err error) error {
	if c := context.Cause(ctx); c != nil {
		return c
	}
	return err
}

func (l *Lease) pick(ctx context.Context) (*task, error) { return l.pickForRoot(ctx, 0) }

func (l *Lease) pickForRoot(ctx context.Context, root int64) (*task, error) {
	var t *task
	locked := false
	defer func() {
		if locked {
			l.pickMu.Unlock()
		}
	}()
	err := l.Commit(ctx, func(tx pgx.Tx) error {
		t = nil
		var x task
		var state string
		var sigval []byte
		// A child sorts with its parent, so a turn's tool runs before any later turn.
		// ponytail: one level of nesting; order by root id if children spawn children.
		err := tx.QueryRow(ctx, `SELECT id, parent_id, kind, phase, crash_count, input, checkpoint, signal_value, wait_result, state, wait_signal, wait_bind
			FROM arclet_core.task WHERE session_id=$1
			AND (state='ready' OR (state='sleeping' AND wake_at <= clock_timestamp()))
			ORDER BY coalesce(parent_id, id), id LIMIT 1 FOR UPDATE`, l.Session).Scan(
			&x.id, &x.parent, &x.kind, &x.phase, &x.crash, &x.input, &x.cp, &sigval, &x.waitResult, &state, &x.waitSignal, &x.waitBind)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		x.sigval = sigval
		if l.e.afterPickLock != nil {
			l.e.afterPickLock()
		}
		// Checked after the row wait and held until COMMIT, so a Drain that
		// returned before this point is always seen.
		l.pickMu.Lock()
		locked = true
		if l.draining.Load() {
			return nil
		}
		if root != 0 {
			// Do not filter the SELECT by root: a newly runnable older task
			// wins the normal order and ends this editor quantum instead.
			if (x.id != root && (x.parent == nil || *x.parent != root)) ||
				!l.editorDeclarationCurrent(ctx, root) {
				return nil
			}
		}
		t = &x
		if state == "sleeping" { // due: the timeout wins this race
			to := "timeout"
			x.waitResult, x.sigval = &to, nil
			if _, err := tx.Exec(ctx, `UPDATE arclet_core.task SET wait_result='timeout', signal_value=NULL WHERE id=$1`, x.id); err != nil {
				return err
			}
		}
		if x.crash >= l.e.Lim.RestartLimit {
			x.faulted = true
			res := json.RawMessage(`{"error":"restart_limit"}`)
			if _, err := tx.Exec(ctx, `UPDATE arclet_core.task SET state='faulted', result=$2 WHERE id=$1`, x.id, res); err != nil {
				return err
			}
			if x.kind == compactKind {
				return wakeCompaction(ctx, tx, l.Session, &x, compactWake{Failure: "restart_limit"})
			}
			if x.kind == TurnKind && x.parent == nil {
				if err := insertScheduleFaultReceipt(ctx, tx, l.Session, x.id); err != nil {
					return err
				}
				return l.e.reportChildTurn(ctx, tx, l.Session, x.id, "failed", nil)
			}
			return settleParent(ctx, tx, x.parent, res)
		}
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(attempt_no), 0) + 1 FROM arclet_core.attempt WHERE task_id=$1`, x.id).Scan(&x.attempt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO arclet_core.attempt(task_id, attempt_no, runtime_id, lease_generation, state)
			VALUES ($1,$2,$3,$4,'running')`, x.id, x.attempt, l.e.Runtime, l.Gen); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE arclet_core.task SET state='running' WHERE id=$1`, x.id)
		return err
	})
	return t, err
}

func insertScheduleFaultReceipt(ctx context.Context, tx pgx.Tx, session string, root int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO arclet_core.delivery_receipt(origin, destination_id, op_key, deadline)
		SELECT 'schedule:' || sc.id, sc.destination_id,
			jsonb_build_array('schedule', sc.id, substring(s.request_id from '^sched-[0-9]+-([0-9]+)$')::bigint, sc.destination_id)::text,
			statement_timestamp() + interval '15 minutes'
		FROM arclet_core.submission s
		JOIN arclet_core.schedule sc ON sc.session_id=s.session_id AND sc.id = substring(s.request_id from '^sched-([0-9]+)-[0-9]+$')::bigint
		WHERE s.session_id=$1 AND s.task_id=$2 AND s.request_id ~ '^sched-[0-9]+-[0-9]+$' AND sc.destination_id IS NOT NULL
		ON CONFLICT (op_key) DO NOTHING`, session, root)
	return err
}

func settleParent(ctx context.Context, tx pgx.Tx, parent *int64, res json.RawMessage) error {
	if parent == nil {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE arclet_core.task SET state='ready', wait_result='child', signal_value=$2
		WHERE id=$1 AND state='waiting'`, *parent, res)
	return err
}

func finishDone(ctx context.Context, tx pgx.Tx, id int64, parent *int64, result json.RawMessage) error {
	if _, err := tx.Exec(ctx, `UPDATE arclet_core.task SET state='done', result=$2 WHERE id=$1`, id, result); err != nil {
		return err
	}
	return settleParent(ctx, tx, parent, result)
}

func (l *Lease) run(ctx context.Context, t *task) error {
	var writeInput toolInput
	parsedTool := t.kind == "tool" && json.Unmarshal(t.input, &writeInput) == nil
	if parsedTool && redact.HasPlaceholder(string(writeInput.Args)) {
		return l.refuseToolPlaceholder(ctx, t, writeInput)
	}
	if parsedTool && writeInput.Tool == memory.ToolName {
		return l.runStandingWrite(ctx, t, writeInput)
	}
	if parsedTool && workspace.IsWrite(writeInput.Tool) {
		return l.runWorkspaceWrite(ctx, t, writeInput, false)
	}
	if t.approvalWake() {
		var cp approvalCheckpoint
		if !parsedTool || t.parent == nil || json.Unmarshal(t.cp, &cp) != nil || !toolCallVariant(cp.Operation) {
			return l.resumeApproval(ctx, t)
		}
	}
	var out Outcome
	var err error
	switch t.kind {
	case "model":
		return l.runModel(ctx, t)
	case TurnKind:
		return l.runTurn(ctx, t)
	case MemoryKind:
		return l.runMemory(ctx, t)
	case compactKind:
		return l.runCompaction(ctx, t)
	case "tool":
		if out, err = l.runTool(ctx, t); err != nil {
			return err // fence or storage, not a tool result
		}
	default:
		h, ok := l.e.Handlers[t.kind]
		if !ok {
			out = Done(map[string]string{"error": "unknown task kind " + t.kind})
			break
		}
		s := Step{TaskID: t.id, SessionID: l.Session, Phase: t.phase, Input: t.input, Checkpoint: t.cp, SignalValue: t.sigval}
		if t.waitResult != nil {
			s.WaitResult = *t.waitResult
		}
		out, err = h(ctx, s)
	}
	if ctx.Err() != nil {
		return context.Cause(ctx) // attempt stays running; the next owner counts it
	}
	if err != nil {
		out = Done(map[string]string{"error": err.Error()})
	}
	if out.kind == outNoop {
		return nil
	}
	return l.finish(ctx, t, out, nil)
}

const editorToolName = "orchestrator_capabilities"

func (l *Lease) finish(ctx context.Context, t *task, out Outcome, extra func(pgx.Tx) error) error {
	_, err := l.finishWithChild(ctx, t, out, extra)
	return err
}

// finishWithChild returns the spawned child ID only after an acknowledged commit.
// Zero means no confirmed spawn, including when the commit outcome is unknown.
func (l *Lease) finishWithChild(ctx context.Context, t *task, out Outcome, extra func(pgx.Tx) error) (int64, error) {
	child, _, err := l.finishAttempt(ctx, t, out, extra, nil)
	return child, err
}

var errEditorSpawnDeclined = errors.New("editor spawn declined")

// finishAttempt also reports an acknowledged Next that actually advanced the task.
// An editorCall asks the same settlement transaction to decide an inert spawn.
func (l *Lease) finishAttempt(ctx context.Context, t *task, out Outcome, extra func(pgx.Tx) error, editorCall *toolCall) (int64, bool, error) {
	if out.kind == outSleep && out.bind != nil && *out.bind == "" {
		// '' is the unbound marker in signal rows; a bound wait needs a real hash.
		out = Done(map[string]string{"error": "bound wait with an empty hash"})
	}
	var in toolInput
	toolChild := t.kind == "tool" && t.parent != nil && json.Unmarshal(t.input, &in) == nil
	editor := out.kind == outDone && toolChild && in.Tool == editorToolName
	writeChild := toolChild && (workspace.IsWrite(in.Tool) || in.Tool == memory.ToolName)
	approvalChild := false
	if toolChild && t.approvalWake() {
		var cp approvalCheckpoint
		approvalChild = json.Unmarshal(t.cp, &cp) == nil && toolCallVariant(cp.Operation)
	}
	if toolChild && out.kind == outSleep && out.signal == approvalSignal {
		approvalChild = true
	}
	var childID int64
	var advanced, declined bool
	spawnCompact := out.kind == outSpawn && out.childKind == compactKind
	if spawnCompact && (out.compact == nil || t.kind != TurnKind || t.parent != nil) {
		return 0, false, errors.New("reserved task kind")
	}
	checkRoot := out.contextRefusal || spawnCompact || editorCall != nil ||
		(out.kind == outNext && t.id == l.editorRoot)
	err := l.Commit(ctx, func(tx pgx.Tx) error {
		var waiting bool
		if editor || writeChild || approvalChild {
			// Take the parent lock before the child, under the lease fence.
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.task
				WHERE id=$1 AND session_id=$2 AND parent_id IS NULL AND kind=$3
				AND state='waiting' FOR NO KEY UPDATE)`, *t.parent, l.Session, TurnKind).Scan(&waiting); err != nil {
				return err
			}
		}
		state, err := lockTaskState(ctx, tx, t.id)
		if err != nil {
			return err
		}
		if checkRoot && state != "done" && state != "faulted" {
			ok, err := l.turnAttemptCurrent(ctx, tx, t.id, t.phase, t.attempt)
			if err != nil {
				return err
			}
			if !ok {
				return ErrFenced
			}
			// Resample the database clock after acquiring the root lock.
			ok, err = leaseCurrent(ctx, tx, l.Session, l.e.Runtime, l.Gen)
			if err != nil {
				return err
			}
			if !ok {
				return ErrFenced
			}
		}
		if state != "running" {
			return nil // Do not write reply entries on a stopped task.
		}
		if writeChild && !waiting {
			return ErrFenced
		}
		if writeChild && workspace.IsWrite(in.Tool) && out.kind == outSleep && out.signal == approvalSignal {
			tool, known, mcp, _, closeRoot := l.e.sessionTool(ctx, tx, l.Session, in.Tool)
			closeRoot()
			if !known || mcp || !matchesToolOffer(in.Authority, writeAuthority(tool)) {
				out = writeError("tool not offered", false)
			} else {
				decision, err := workspacePolicy(ctx, tx, l.Session, in, tool)
				if err != nil {
					return err
				}
				if decision == ToolDenied {
					out = writeError("tool not offered", false)
				}
			}
		}
		if out.memoryStep != nil {
			in := *out.memoryStep
			out, err = l.standingWrite(ctx, tx, t, in, t.phase != 0)
			if err == nil && out.kind == outDone && out.omission == nil && !out.memoryBound {
				out, err = l.boundMemoryResult(ctx, tx, in, out)
			}
			if err != nil {
				return err
			}
		}
		if spawnCompact {
			reason, err := l.compactionSpawnReason(ctx, tx, out.compact.Predecessor)
			if err != nil {
				return err
			}
			if reason != "" {
				if err := l.writeContextEvent(ctx, tx, t, contextEvent{disposition: "context_compaction_failed", reason: reason}); err != nil {
					return err
				}
				out = Done(map[string]string{"error": "context_compaction_failed"})
				spawnCompact = false
			}
		}
		if editorCall != nil {
			_, inBatch := l.editorBatch[editorCall.ID]
			allowed := t.id == l.editorRoot && t.attempt == t.phase+1 && inBatch &&
				!l.editorSpawnSpent && editorCall.Function.Arguments == "{}" &&
				l.e.EditorDeclarationCurrent != nil && l.editorDeclarationCurrent(ctx, t.id)
			if ctx.Err() != nil || l.ctx.Err() != nil {
				return errOr(ctx, ErrFenced)
			}
			if !allowed {
				declined = true
				return nil // Continue only after the fence transaction ends successfully.
			}
			l.editorSpawnSpent = true // Never restore, even on rollback or lost COMMIT reply.
		}
		if editor {
			if !waiting {
				return ErrFenced
			}
			if err := l.finishEditorAttempt(ctx, tx, t); err != nil {
				return err
			}
		} else if writeChild || (out.kind == outSleep && out.signal == approvalSignal) || t.approvalWake() {
			ok, err := leaseCurrent(ctx, tx, l.Session, l.e.Runtime, l.Gen)
			if err != nil {
				return err
			}
			if !ok {
				return ErrFenced
			}
			closed, err := tx.Exec(ctx, `UPDATE arclet_core.attempt SET state='done'
				WHERE task_id=$1 AND attempt_no=$2 AND runtime_id=$3 AND lease_generation=$4 AND state='running'
				AND attempt_no=(SELECT max(attempt_no) FROM arclet_core.attempt WHERE task_id=$1)
				AND EXISTS (SELECT 1 FROM arclet_core.task WHERE id=$1 AND session_id=$5 AND phase=$6)`,
				t.id, t.attempt, l.e.Runtime, l.Gen, l.Session, t.phase)
			if err != nil {
				return err
			}
			if closed.RowsAffected() != 1 {
				return ErrFenced
			}
		} else if _, err := tx.Exec(ctx, `UPDATE arclet_core.attempt SET state='done' WHERE task_id=$1 AND attempt_no=$2`, t.id, t.attempt); err != nil {
			return err
		}
		if out.omission != nil {
			if err := l.writeContextEvent(ctx, tx, t, out.omission.event()); err != nil {
				return err
			}
		}
		if extra != nil {
			if err := extra(tx); err != nil {
				return err
			}
		}
		switch out.kind {
		case outDone:
			if t.kind == TurnKind && t.parent == nil {
				if _, err := tx.Exec(ctx, `UPDATE arclet_core.task SET checkpoint=checkpoint-ARRAY['context_child_id','context_wait_phase'],
     signal_value=NULL, wait_result=NULL WHERE id=$1 AND checkpoint ? 'context_child_id'`, t.id); err != nil {
					return err
				}
			}
			if err := finishDone(ctx, tx, t.id, t.parent, out.result); err != nil {
				return err
			}
			if t.kind == TurnKind && t.parent == nil {
				return l.e.reportChildTurn(ctx, tx, l.Session, t.id, "done", out.result)
			}
			return nil
		case outNext:
			updated, err := tx.Exec(ctx, `UPDATE arclet_core.task SET phase=phase+1, checkpoint=$2, crash_count=0, state='ready',
				wait_result=NULL, signal_value=NULL WHERE id=$1`, t.id, out.checkpoint)
			advanced = err == nil && updated.RowsAffected() == 1
			return err
		case outSpawn:
			if spawnCompact {
				if err := l.writeContextEvent(ctx, tx, t, contextEvent{disposition: "context_estimated", reason: "compaction", after: &out.compact.Before}); err != nil {
					return err
				}
			}
			if err = tx.QueryRow(ctx, `INSERT INTO arclet_core.task(session_id, parent_id, kind, input)
						VALUES ($1,$2,$3,$4) RETURNING id`, l.Session, t.id, out.childKind, out.childInput).Scan(&childID); err == nil {
				if spawnCompact {
					var st turnState
					if err := json.Unmarshal(out.checkpoint, &st); err != nil {
						return err
					}
					st.ContextChild, st.ContextPhase = childID, t.phase+1
					out.checkpoint = mustJSON(st)
				}
				_, err = tx.Exec(ctx, `UPDATE arclet_core.task SET phase=phase+1, checkpoint=$2, crash_count=0, state='waiting',
					wait_result=NULL, signal_value=NULL WHERE id=$1`, t.id, out.checkpoint)
			}
		case outSleep:
			wait := t.phase + 1
			if out.signal == approvalSignal {
				// The one place an approval wait is published, so the one place
				// a fired turn is refused: it has no client to answer (B6).
				refusal, refused, err := l.publicationRefusal(ctx, tx, t, in)
				if err != nil {
					return err
				}
				if refused {
					return finishDone(ctx, tx, t.id, t.parent, refusal.result)
				}
				if err := l.publishApproval(ctx, tx, t, &out); err != nil {
					return err
				}
			}
			if _, err = tx.Exec(ctx, `UPDATE arclet_core.task SET phase=$2, checkpoint=$3, crash_count=0, state='sleeping',
				wait_signal=$4, wake_at=$5, wait_bind=$6, wait_result=NULL, signal_value=NULL WHERE id=$1`,
				t.id, wait, out.checkpoint, out.signal, out.until, out.bind); err != nil || out.signal == approvalSignal {
				// Reserved waits never consume an early signal, even with an exact bind.
				break
			}
			// Early signals are stored per binding. Under this task-row lock,
			// drop the ones bound to other arguments (a resend is then
			// rejected, as at a sleeping wait) and consume the matching one.
			if _, err = tx.Exec(ctx, `DELETE FROM arclet_core.signal WHERE task_id=$1 AND wait_id=$2 AND name=$3
				AND bind <> coalesce($4, '')`, t.id, wait, out.signal, out.bind); err != nil {
				break
			}
			_, err = tx.Exec(ctx, `UPDATE arclet_core.task t SET state='ready', wait_result='signal', signal_value=s.value
				FROM arclet_core.signal s WHERE t.id=$1 AND s.task_id=$1 AND s.wait_id=$2 AND s.name=$3
				AND s.bind = coalesce($4, '')`, t.id, wait, out.signal, out.bind)
		}
		return err
	})
	if err != nil {
		return 0, false, err
	}
	if declined {
		return 0, false, errEditorSpawnDeclined
	}
	return childID, advanced, nil
}

// finishEditorAttempt requires the lease, root and child to be locked in that order.
func (l *Lease) finishEditorAttempt(ctx context.Context, tx pgx.Tx, t *task) error {
	updated, err := tx.Exec(ctx, `UPDATE arclet_core.attempt SET state='done'
		WHERE task_id=$1 AND attempt_no=$2 AND runtime_id=$3 AND lease_generation=$4
		AND state='running' AND attempt_no=(SELECT max(attempt_no) FROM arclet_core.attempt WHERE task_id=$1)
		AND EXISTS (SELECT 1 FROM arclet_core.task WHERE id=$1 AND session_id=$5 AND parent_id=$6
			AND kind='tool' AND input->>'tool'=$7)`,
		t.id, t.attempt, l.e.Runtime, l.Gen, l.Session, *t.parent, editorToolName)
	if err != nil {
		return err
	}
	if updated.RowsAffected() != 1 {
		return ErrFenced
	}
	return nil
}

// publicationRefusal settles a call that would publish an approval wait. The
// origin read runs in a savepoint of this transaction: a statement error rolls
// back only the savepoint, so the refusal and the parent wake still commit
// (F1). A known fired turn gets B6, and schedule_create B3's literal. Arguments
// that went stale while the call waited for its first review never park (F3).
func (l *Lease) publicationRefusal(ctx context.Context, tx pgx.Tx, t *task, in toolInput) (Outcome, bool, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return Outcome{}, false, err
	}
	fired, err := l.e.fired(ctx, sp, t.id)
	if err != nil {
		// A savepoint that cannot roll back is infrastructure, not a refusal.
		if rerr := sp.Rollback(ctx); rerr != nil {
			return Outcome{}, false, rerr
		}
		return Done(map[string]string{"error": approvalUnavailableFault}), true, nil
	}
	if err := sp.Commit(ctx); err != nil {
		return Outcome{}, false, err
	}
	if fired {
		code := approvalUnavailable
		if in.Tool == ScheduleCreateName {
			code = "schedule unavailable"
		}
		return Done(map[string]string{"error": code}), true, nil
	}
	if tool, known, mcp := l.e.registeredTool(in.Tool); known && tool.ValidateFresh != nil && !tool.ValidateFresh(in.Args) {
		return Done(json.RawMessage(tool.invalidArgsReply(mcp, in.Args))), true, nil
	}
	return Outcome{}, false, nil
}

func taskRunning(ctx context.Context, tx pgx.Tx, id int64) (bool, error) {
	state, err := lockTaskState(ctx, tx, id)
	return state == "running", err
}

// lockTaskState serializes a worker transition with Cancel without conflicting
// with foreign-key references to this task.
func lockTaskState(ctx context.Context, tx pgx.Tx, id int64) (string, error) {
	var state string
	err := tx.QueryRow(ctx, `SELECT state FROM arclet_core.task WHERE id=$1 FOR NO KEY UPDATE`, id).Scan(&state)
	return state, err
}

// ---- signals ------------------------------------------------------------------

type SignalStatus string

const (
	Delivered SignalStatus = "delivered" // woke the matching wait
	Stored    SignalStatus = "stored"    // early: kept for the matching wait
	Duplicate SignalStatus = "duplicate"
	Closed    SignalStatus = "closed"
	NotFound  SignalStatus = "not_found"
	Rejected  SignalStatus = "rejected" // bound to other arguments than the wait approves
)

// Signal accepts a trusted session and server-derived sender from its caller.
// Approval also requires the exact admitted request; generic waits are scoped
// to the session and retain early delivery. No status is confirmed on error.
func (e *Engine) Signal(ctx context.Context, session, request, sender string, taskID int64, waitID int, name, bind string, value any) (SignalStatus, error) {
	var st SignalStatus
	err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		var root int64
		var rootState string
		approval := name == approvalSignal
		if approval {
			// Same lease lock as Cancel, without a claim to worker ownership.
			if err := lockRow(ctx, tx, "NO KEY UPDATE", session); errors.Is(err, ErrNoSession) {
				st = NotFound
				return nil
			} else if err != nil {
				return err
			}
			err := tx.QueryRow(ctx, `SELECT r.id, r.state FROM arclet_core.submission s
				JOIN arclet_core.task r ON r.id=s.task_id AND r.session_id=s.session_id
				WHERE s.session_id=$1 AND s.request_id=$2 AND r.parent_id IS NULL AND r.kind IN ($4,$5)
				AND EXISTS (SELECT 1 FROM arclet_core.task t WHERE t.id=$3 AND t.session_id=$1
					AND (t.id=r.id OR (t.parent_id=r.id AND t.kind='tool')))
				FOR NO KEY UPDATE OF r`, session, request, taskID, TurnKind, MemoryKind).Scan(&root, &rootState)
			if errors.Is(err, pgx.ErrNoRows) {
				st = NotFound
				return nil
			}
			if err != nil {
				return err
			}
		}
		var state string
		var phase int
		var waitSig, waitBind *string
		err := tx.QueryRow(ctx, `SELECT state, phase, wait_signal, wait_bind FROM arclet_core.task
			WHERE id=$1 AND session_id=$2 FOR UPDATE`, taskID, session).Scan(&state, &phase, &waitSig, &waitBind)
		if errors.Is(err, pgx.ErrNoRows) {
			st = NotFound
			return nil
		}
		if err != nil {
			return err
		}
		if e.afterSignalLock != nil {
			e.afterSignalLock()
		}
		if session == "" || !approvalDisplayText(sender) {
			st = Rejected
			return nil
		}
		sleepingHere := phase == waitID && state == "sleeping" && waitSig != nil && *waitSig == name
		wrongBind := (waitBind == nil) != (bind == "") || (waitBind != nil && *waitBind != bind)
		if approval {
			st = Closed
			if (taskID != root && rootState != "waiting") || phase != waitID || waitSig == nil || *waitSig != name ||
				(state != "sleeping" && state != "ready") {
				return nil
			}
			// Sample time in a separate statement: a locking SELECT may evaluate
			// its clock expression before the lock-only wait has ended.
			var cp []byte
			var deadline *time.Time
			var wake *string
			var unexpired bool
			if err := tx.QueryRow(ctx, `SELECT checkpoint, wake_at, wait_result, coalesce(clock_timestamp() < wake_at, false)
				FROM arclet_core.task WHERE id=$1`, taskID).Scan(&cp, &deadline, &wake, &unexpired); err != nil {
				return err
			}
			descriptor := committedApproval(cp, session, root, taskID, phase, waitBind, deadline)
			var variant string
			if descriptor != nil {
				var authorized bool
				variant, authorized = e.approvalInstall(ctx, tx, session, cp)
				if !authorized {
					st = NotFound
					return nil
				}
			}
			if (sleepingHere && !unexpired) || (!sleepingHere && (wake == nil || *wake != "signal")) {
				return nil
			}
			decision, _ := value.(string)
			if descriptor == nil || wrongBind || (decision != "allow_once" && decision != "reject_once") ||
				(variant == memory.Format && sender != memorySender()) ||
				(decision == "allow_once" && (variant == workspace.WriteFormat && !writeReviewAllows(descriptor) ||
					variant == memory.Format && !memoryReviewAllows(descriptor))) {
				st = Rejected
				return nil
			}
		}
		raw, err := json.Marshal(value)
		if err != nil {
			return err
		}
		if !approval || !sleepingHere {
			var same bool // one signal per (task, wait, name, binding)
			err := tx.QueryRow(ctx, `SELECT value = $5::jsonb FROM arclet_core.signal
				WHERE task_id=$1 AND wait_id=$2 AND name=$3 AND bind=$4`, taskID, waitID, name, bind, raw).Scan(&same)
			if err == nil {
				st = Closed
				if same {
					st = Duplicate
				}
				return nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		switch {
		case state == "done" || state == "faulted", phase > waitID, phase == waitID && !sleepingHere:
			st = Closed
			return nil
		case sleepingHere && wrongBind:
			st = Rejected
			return nil
		case sleepingHere:
			st = Delivered
		default:
			st = Stored
		}
		inserted, err := tx.Exec(ctx, `INSERT INTO arclet_core.signal(task_id, wait_id, name, value, bind, sender) VALUES ($1,$2,$3,$4,$5,$6)
			ON CONFLICT DO NOTHING`, taskID, waitID, name, raw, bind, sender)
		if err != nil {
			return err
		}
		if inserted.RowsAffected() != 1 {
			st = Closed // An early reserved row is not a decision receipt.
			return nil
		}
		if sleepingHere {
			if _, err := tx.Exec(ctx, `UPDATE arclet_core.task SET state='ready', wait_result='signal', signal_value=$2 WHERE id=$1`,
				taskID, raw); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `SELECT pg_notify('arclet_session', $1)`, session)
		return err
	})
	if err != nil {
		return "", err
	}
	return st, nil
}

// approvalInstall checks an already validated committed approval. Persistent
// variants must never take the inert approval's install-independent path.
func (e *Engine) approvalInstall(ctx context.Context, q contextQuery, session string, cp []byte) (variant string, authorized bool) {
	var c approvalCheckpoint
	if json.Unmarshal(cp, &c) != nil {
		return "", false
	}
	if memory.Variant(c.Operation) {
		var p memory.Plan
		tool, authority := e.memoryTool()
		return memory.Format, authority != "" && json.Unmarshal(c.Operation, &p) == nil &&
			p.Scope == tool.Scope && p.Authority == authority
	}
	if toolCallVariant(c.Operation) {
		var p toolCallPlan
		if json.Unmarshal(c.Operation, &p) != nil {
			return toolCallFormat, false
		}
		tool, known, mcp, _, closeRoot := e.sessionTool(ctx, q, session, p.Tool)
		defer closeRoot()
		return toolCallFormat, known && managedToolPolicy(p.Tool) && matchesToolOffer(p.Authority, e.toolAuthority(p.Tool, tool, mcp))
	}
	if !workspace.WriteVariant(c.Operation) {
		return "", true
	}
	var plan workspace.WritePlan
	if json.Unmarshal(c.Operation, &plan) != nil {
		return workspace.WriteFormat, false
	}
	tool, known, mcp, binding, closeRoot := e.sessionTool(ctx, q, session, plan.Tool)
	defer closeRoot()
	return workspace.WriteFormat, known && !mcp && binding.Scope == plan.Scope && matchesToolOffer(plan.Authority, writeAuthority(tool)) &&
		plan.Post.UID == uint32(os.Geteuid())
}

// PendingApproval reads the current pending descriptor for a trusted exact
// admission. It does not expose the private operation, wakes or receipts.
func (e *Engine) PendingApproval(ctx context.Context, session, request string) (json.RawMessage, error) {
	var root, target int64
	var phase int
	var bind *string
	var deadline *time.Time
	var cp []byte
	err := e.Pool.QueryRow(ctx, `SELECT r.id, t.id, t.phase, t.wait_bind, t.wake_at, t.checkpoint
		FROM arclet_core.submission s JOIN arclet_core.task r ON r.id=s.task_id AND r.session_id=s.session_id
		JOIN arclet_core.task t ON t.session_id=r.session_id
			AND (t.id=r.id OR (t.parent_id=r.id AND t.kind='tool' AND r.state='waiting'))
		WHERE s.session_id=$1 AND s.request_id=$2 AND r.parent_id IS NULL AND r.kind IN ($4,$5)
		AND t.state='sleeping' AND t.wait_signal=$3 AND t.wait_result IS NULL AND t.signal_value IS NULL
		AND clock_timestamp() < t.wake_at
		AND jsonb_typeof(t.checkpoint->'approval')='object'`, session, request, approvalSignal, TurnKind, MemoryKind).
		Scan(&root, &target, &phase, &bind, &deadline, &cp)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	descriptor := committedApproval(cp, session, root, target, phase, bind, deadline)
	if descriptor != nil {
		if _, authorized := e.approvalInstall(ctx, e.Pool, session, cp); !authorized {
			return nil, nil
		}
	}
	return descriptor, nil
}

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/redact"
	"github.com/NevrLabs/arclet/internal/workspace"
	"github.com/jackc/pgx/v5"
)

const autoWriteFormat = "workspace-auto-write/v1"

const (
	approvalSourceModeAcceptEdits = "mode_accept_edits"
	approvalSourceRuleAllow       = "rule_allow"
	approvalSourceAllowOnce       = "allow_once"
)

var errJournalUnavailable = errors.New("workspace undo journal unavailable before intent")
var errUndoRefused = errors.New("workspace undo refused: missing, changed, superseded or unresolved operation")
var errAbandonRefused = errors.New("workspace abandon refused: missing, running, settled or unresolved operation")

func workspaceApprovalAttribution(ctx context.Context, tx pgx.Tx, id int64, plan workspace.WritePlan) (string, string, error) {
	var session string
	var receipt bool
	err := tx.QueryRow(ctx, `SELECT t.session_id, coalesce(t.wait_signal=$2 AND t.wait_result='signal'
		AND t.signal_value='"allow_once"'::jsonb
		AND EXISTS (SELECT 1 FROM arclet_core.signal s WHERE s.task_id=t.id AND s.wait_id=t.phase
		AND s.name=$2 AND s.bind=t.wait_bind AND s.value=t.signal_value), false)
		FROM arclet_core.task t WHERE t.id=$1`, id, approvalSignal).Scan(&session, &receipt)
	if err != nil {
		return "", "", err
	}
	policy, err := sessionToolRules(ctx, tx, session)
	if err != nil {
		return "", "", err
	}
	if plan.Format == workspace.WriteFormat {
		if !receipt {
			return "", "", ErrFenced
		}
		return policy.mode, approvalSourceAllowOnce, nil
	}
	if plan.Format != autoWriteFormat {
		return "", "", ErrFenced
	}
	// Built-in writes are never AlwaysAsk; the empty registration only carries
	// that zero value through the shared rule matcher.
	decision := toolDecision(policy, plan.Tool, Tool{}, false)
	if decision == ToolDenied {
		return "", "", errWorkspaceDenied
	}
	if decision != ToolApproved {
		return "", "", errWorkspaceAsk
	}
	if matchingToolRule(policy.rules, plan.Tool, Tool{}) != nil {
		return policy.mode, approvalSourceRuleAllow, nil
	}
	return policy.mode, approvalSourceModeAcceptEdits, nil
}

func insertWorkspaceIntent(ctx context.Context, tx pgx.Tx, id int64, plan workspace.WritePlan, args json.RawMessage, key string) error {
	mode, source, err := workspaceApprovalAttribution(ctx, tx, id, plan)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO arclet_core.intent(task_id,tool,tool_version,replay,args,op_key,workspace_order,approval_mode,approval_source)
        VALUES ($1,$2,$3,'unsafe',$4,$5,nextval('arclet_core.workspace_write_order'),$6,$7)`, id, plan.Tool, plan.Version, args, key, mode, source)
	return err
}

// A root's existing guard is deliberately broader than the physical target
// guard. The latter joins nested roots without weakening same-root rules.
const sameWorkspaceTarget = `(coalesce(i.args#>>'{plan,parent_dev_ino,0}',i.args#>>'{parent_dev_ino,0}')=$3
        AND coalesce(i.args#>>'{plan,parent_dev_ino,1}',i.args#>>'{parent_dev_ino,1}')=$4
        AND lower(regexp_replace(coalesce(i.args#>>'{plan,path}',i.args->>'path'), '^.*/', ''))=lower($5))`

func workspaceOverlapArgs(id any, plan workspace.WritePlan) []any {
	return []any{id, plan.Scope, fmt.Sprint(plan.Parent[0]), fmt.Sprint(plan.Parent[1]), path.Base(plan.Path), plan.Path}
}

func workspaceWriteOverlap(ctx context.Context, q contextQuery, id int64, plan workspace.WritePlan) (found bool, err error) {
	args := workspaceOverlapArgs(id, plan)
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT FROM arclet_core.intent i JOIN arclet_core.task t ON t.id=i.task_id
        WHERE t.id<>$1 AND i.tool IN ('write_file','edit_file') AND i.args#>>'{plan,format}'='workspace-write/v1'
        AND ((i.args#>>'{plan,scope}'=$2 AND t.state NOT IN ('done','faulted'))
            OR (((i.args#>>'{plan,scope}'=$2 AND lower(i.args#>>'{plan,path}')=lower($6)) OR `+sameWorkspaceTarget+`)
            AND NOT (t.result @> '{"status":"written"}'::jsonb OR t.result @> '{"cancelled":true}'::jsonb
			OR t.result @> '{"discarded":true}'::jsonb OR t.result @> '{"interrupted":true}'::jsonb)))))`, args...).Scan(&found)
	if err != nil || found {
		return
	}
	const relatedAuto = `i.args->>'format'='workspace-auto-write/v1' AND i.task_id<>$1
        AND (i.args->>'scope'=$2 OR ` + sameWorkspaceTarget + `)`
	// Preserve review fallback when no automatic intent needs journal proof.
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT FROM arclet_core.intent i WHERE `+relatedAuto+`)`, args[:5]...).Scan(&found)
	if err != nil || !found {
		return
	}
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT FROM arclet_core.intent i JOIN arclet_core.task t ON t.id=i.task_id
        LEFT JOIN arclet_core.workspace_undo u USING (op_key) WHERE `+relatedAuto+`
        AND (u.disposition IN ('pending','restoring') OR
            (u.op_key IS NULL AND (t.state <> 'done' OR NOT (t.result @> '{"status":"written"}'::jsonb OR t.result @> '{"cancelled":true}'::jsonb
			OR t.result @> '{"discarded":true}'::jsonb OR t.result @> '{"interrupted":true}'::jsonb))))))`, args[:5]...).Scan(&found)
	return
}

type undoRecord struct {
	key, tool                                     string
	version                                       int
	order                                         *int64
	raw                                           json.RawMessage
	install, scope, path, disposition, postHash   string
	rootPath                                      string
	absent                                        bool
	before                                        []byte
	mode                                          *uint32
	uid, gid                                      *uint32
	preStamp, applyStage, postStamp, restoreStage *string
}

func newUndoRecord(key string, e *Engine, plan workspace.WritePlan, before string, stamp workspace.WriteStamp) undoRecord {
	u := undoRecord{key: key, scope: plan.Scope, path: plan.Path, disposition: "pending", postHash: plan.Post.SHA256, absent: plan.Pre.WriteImage == nil}
	if e.standing != nil {
		u.install = e.standing.scope
	}
	if !u.absent {
		im := plan.Pre.WriteImage
		s := stamp.String()
		u.before, u.mode, u.uid, u.gid, u.preStamp = []byte(before), &im.Mode, &im.UID, &im.GID, &s
	}
	return u
}

// Probe intent independently of the undo table: a broken journal may only
// fall back when no intent could have committed for this child.
func readAutoIntent(ctx context.Context, q contextQuery, taskID int64) (undoRecord, error) {
	var u undoRecord
	var replay string
	err := q.QueryRow(ctx, `SELECT op_key,tool,tool_version,workspace_order,args,replay FROM arclet_core.intent WHERE task_id=$1`, taskID).
		Scan(&u.key, &u.tool, &u.version, &u.order, &u.raw, &replay)
	if err != nil {
		return u, err
	}
	if replay != "unsafe" || u.order == nil {
		return u, errUndoRefused
	}
	err = q.QueryRow(ctx, `SELECT install_scope,root_scope,path,coalesce(root_path,''),disposition,post_sha256,pre_absent,pre_bytes,pre_mode,pre_uid,pre_gid,
        pre_stamp,apply_stage,post_stamp,restore_stage FROM arclet_core.workspace_undo WHERE op_key=$1`, u.key).
		Scan(&u.install, &u.scope, &u.path, &u.rootPath, &u.disposition, &u.postHash, &u.absent, &u.before, &u.mode, &u.uid, &u.gid,
			&u.preStamp, &u.applyStage, &u.postStamp, &u.restoreStage)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errUndoRefused
	}
	return u, err
}

func (u undoRecord) plan() (workspace.WritePlan, bool) {
	var plan workspace.WritePlan
	if len(u.raw) > 4096 || json.Unmarshal(u.raw, &plan) != nil || !equalWriteJSON(u.raw, mustJSON(plan)) ||
		plan.Format != autoWriteFormat || plan.Version != 1 || plan.Version != u.version || plan.Tool != u.tool || !workspace.IsWrite(plan.Tool) ||
		plan.Authority == "" || plan.ReviewSHA256 != "" || plan.Scope != u.scope || plan.Path != u.path || plan.Post.SHA256 != u.postHash ||
		plan.Post.Mode > 0777 || plan.Post.Length < 0 || plan.Post.Length > workspace.WriteLimit || plan.Post.UID != uint32(os.Geteuid()) {
		return plan, false
	}
	if normalized, ok := workspace.Path(plan.Path); !ok || normalized != plan.Path {
		return plan, false
	}
	if u.absent {
		return plan, plan.Pre.WriteImage == nil && plan.Tool == "write_file" && plan.Post.Mode == 0600
	}
	im := plan.Pre.WriteImage
	return plan, im != nil && u.preStamp != nil && u.mode != nil && u.uid != nil && u.gid != nil && len(u.before) <= workspace.WriteLimit &&
		im.Length == int64(len(u.before)) && im.SHA256 == callDigest(string(u.before)) && im.Mode == *u.mode && im.UID == *u.uid && im.GID == *u.gid &&
		im.Mode == plan.Post.Mode && im.UID == plan.Post.UID && im.GID == plan.Post.GID && *im != plan.Post
}

func (l *Lease) journalWrite(ctx context.Context, t *task, in toolInput, plan workspace.WritePlan, u undoRecord) (overlap bool, err error) {
	query, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = l.Commit(query, func(tx pgx.Tx) error {
		if err := l.workspaceFence(query, tx, t, in, plan, false); err != nil {
			return err
		}
		if overlap, err = workspaceWriteOverlap(query, tx, t.id, plan); err != nil || overlap {
			return err
		}
		if u.install == "" {
			return errJournalUnavailable
		}
		if _, err := tx.Exec(query, `SET LOCAL synchronous_commit = on`); err != nil {
			return err
		}
		// Standing memory supplies the existing immutable-at-runtime install
		// binding; serialize per-install budgets even across distinct roots.
		var scope string
		if err := tx.QueryRow(query, `SELECT encode(scope,'hex') FROM arclet_core.standing_memory WHERE singleton FOR NO KEY UPDATE`).Scan(&scope); err != nil {
			return err
		}
		if scope != u.install {
			return ErrFenced
		}
		if _, err := tx.Exec(query, `DELETE FROM arclet_core.workspace_undo WHERE install_scope=$1
            AND disposition IN ('applied','restored','abandoned') AND settled_at < clock_timestamp() - interval '30 days'`, u.install); err != nil {
			return err
		}
		var room bool
		if err := tx.QueryRow(query, `SELECT count(*) < 1024 AND coalesce(sum(octet_length(pre_bytes)),0)+$2::bigint <= 67108864
            FROM arclet_core.workspace_undo WHERE install_scope=$1`, u.install, len(u.before)).Scan(&room); err != nil {
			return err
		}
		if !room {
			return errJournalUnavailable
		}
		if err := insertWorkspaceIntent(query, tx, t.id, plan, mustJSON(plan), u.key); err != nil {
			return err
		}
		_, err := tx.Exec(query, `INSERT INTO arclet_core.workspace_undo
            (op_key,install_scope,root_scope,path,pre_absent,pre_bytes,pre_mode,pre_uid,pre_gid,pre_stamp,post_sha256,root_path)
            VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, u.key, u.install, u.scope, u.path, u.absent, u.before, u.mode, u.uid, u.gid, u.preStamp, u.postHash, u.rootPath)
		// A commit error is never a fallback signal. Recovery reads the intent first.
		return err
	})
	return
}

func (l *Lease) applyAutoWrite(ctx context.Context, t *task, in toolInput, w *workspaceWrites, p *os.File,
	plan workspace.WritePlan, u undoRecord, a workspace.WriteArgs, current workspace.WritePre, text string, stamp workspace.WriteStamp, closeRoot func() error, readbackOnly bool) (Outcome, error) {
	conflict := writeError("workspace_conflict", true)
	unconfirmed := writeError("workspace_effect_unconfirmed", true)
	if l.e.standing == nil || u.install != l.e.standing.scope || u.disposition != "pending" {
		return conflict, nil
	}
	leaf := path.Base(plan.Path)
	// A post-image is evidence of our rename only if it has the recorded
	// stage identity. Equal bytes in a third inode cannot settle this intent.
	already := current.MatchesApplied(plan.Post, stamp, u.applyStage)
	preMatches := func(im workspace.WritePre, bytes string, stamp workspace.WriteStamp) bool {
		return im.MatchesAutoPre(plan.Pre, bytes, string(u.before), stamp, u.preStamp, u.absent)
	}
	if !already && !preMatches(current, text, stamp) {
		return conflict, nil
	}
	fence := func(recordStage *string) error {
		query, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return l.Commit(query, func(tx pgx.Tx) error {
			if err := l.workspaceFence(query, tx, t, in, plan, already || readbackOnly); err != nil {
				return err
			}
			var current bool
			err := tx.QueryRow(query, `SELECT EXISTS (SELECT 1 FROM arclet_core.intent i JOIN arclet_core.workspace_undo u USING (op_key)
                WHERE i.task_id=$1 AND i.op_key=$2 AND i.args=$3::jsonb AND u.install_scope=$4 AND u.disposition='pending'
                AND u.apply_stage IS NOT DISTINCT FROM $5 AND coalesce(u.root_path,'')=$6)`, t.id, u.key, mustJSON(plan), u.install, u.applyStage, u.rootPath).Scan(&current)
			if err != nil {
				return err
			}
			if !current {
				return ErrFenced
			}
			if recordStage == nil {
				return nil
			}
			if _, err := tx.Exec(query, `SET LOCAL synchronous_commit = on`); err != nil {
				return err
			}
			_, err = tx.Exec(query, `UPDATE arclet_core.workspace_undo SET apply_stage=$2 WHERE op_key=$1`, u.key, recordStage)
			return err
		})
	}
	if readbackOnly && !already {
		// ponytail: the journal stays pending. workspaceWriteOverlap then
		// reports workspace_write_in_progress for later auto-writes in this
		// binding, and UndoWorkspaceWrite cannot act on it. If a coincidental
		// pre-v0.17.0 marker occurs in the field, migrate to a terminal
		// "abandoned" disposition. R1b and R2 ship together in v0.17.0.
		if err := fence(nil); err != nil {
			return Outcome{}, err
		}
		return Done(json.RawMessage(interruptedResult)), nil
	}
	if !already {
		post, code := a.Output(in.Tool, current, text)
		if code != "" || int64(len(post)) != plan.Post.Length || callDigest(post) != plan.Post.SHA256 {
			return conflict, nil
		}
		stage, err := w.Stage(ctx, p, plan.Path, u.key, post, plan.Post)
		if err != nil {
			return unconfirmed, nil
		}
		defer stage.Remove(p)
		stageID := stage.Identity()
		if err := fence(&stageID); errors.Is(err, errWorkspaceDenied) || errors.Is(err, errWorkspaceAsk) {
			return unconfirmed, nil
		} else if err != nil {
			return Outcome{}, err
		}
		u.applyStage = &stageID
		if err := w.Event(ctx, "before_start", u.key); err != nil {
			return Outcome{}, err
		}
		im, bytes, now, err := w.StampedSnapshot(ctx, p, leaf, false)
		if err != nil || !w.SameParent(ctx, plan) || !preMatches(im, bytes, now) || !stage.Matches(p) {
			return conflict, nil
		}
		if err := fence(nil); errors.Is(err, errWorkspaceDenied) || errors.Is(err, errWorkspaceAsk) {
			return unconfirmed, nil
		} else if err != nil {
			return Outcome{}, err
		}
		if !w.enabled() || ctx.Err() != nil || l.ctx.Err() != nil || l.draining.Load() {
			return unconfirmed, nil
		}
		if err := stage.Rename(p, leaf); err != nil {
			return unconfirmed, nil
		}
		if err := w.Event(ctx, "renamed", u.key); err != nil {
			return Outcome{}, err
		}
	} else if err := fence(nil); err != nil {
		return Outcome{}, err
	}
	final, _, stamp, err := w.StampedSnapshot(ctx, p, leaf, true)
	if err != nil || !w.SameParent(ctx, plan) || final.WriteImage == nil || *final.WriteImage != plan.Post ||
		*u.applyStage != stamp.Identity() {
		return unconfirmed, nil
	}
	if err := w.Event(ctx, "before_dirsync", u.key); err != nil {
		return Outcome{}, err
	}
	if p.Sync() != nil {
		return unconfirmed, nil
	}
	closeRoot()
	written := Done(json.RawMessage(`{"status":"written"}`))
	err = l.settleWorkspaceWrite(ctx, t, in, written, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL synchronous_commit = on`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE arclet_core.workspace_undo SET disposition='applied',post_stamp=$2,settled_at=clock_timestamp()
            WHERE op_key=$1 AND disposition='pending' AND apply_stage=$3`, u.key, stamp.String(), u.applyStage)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrFenced
		}
		return err
	})
	return Outcome{kind: outNoop}, err
}

// UndoWorkspaceWrite is offline only. The caller holds the gateway home lock
// and installs the current workspace selection policy.
func (e *Engine) UndoWorkspaceWrite(ctx context.Context, home, key string, taskID int64) error {
	if !e.workspaceWriteEnabled() || !e.workspaceWriteLock.TryLock() {
		return errUndoRefused
	}
	defer e.workspaceWriteLock.Unlock()
	install, err := standingMemoryScope(home)
	if err != nil {
		return errUndoRefused
	}
	if _, _, err := readStandingMemory(ctx, e.Pool, install, ""); err != nil {
		return errUndoRefused
	}
	u, err := readAutoIntent(ctx, e.Pool, taskID)
	if err != nil || u.key != key || u.install != install || (u.disposition != "applied" && u.disposition != "restoring") {
		return errUndoRefused
	}
	plan, ok := u.plan()
	if !ok {
		return errUndoRefused
	}
	var session string
	if err := e.Pool.QueryRow(ctx, `SELECT session_id FROM arclet_core.task WHERE id=$1 AND kind='tool'`, taskID).Scan(&session); err != nil || key != fmt.Sprintf("%s:%d", session, taskID) {
		return errUndoRefused
	}
	pin := e.Workspace.pin("default") // legacy NULL locator only
	if u.rootPath != "" {
		pin, err = workspacePin(ctx, e.Pool, session)
		if err != nil || pin.Path != u.rootPath || pin.Scope != u.scope {
			return errUndoRefused
		}
	}
	// For a new journal, the stored locator is authoritative. A former
	// default can be used only if the current allowlist authorizes it.
	if u.rootPath != "" && pin.Mode == "default" && pin != e.Workspace.pin("default") {
		pin.Mode = "cwd"
	}
	_, binding, closeRead, err := e.openWorkspace(pin)
	if err != nil {
		return errUndoRefused
	}
	closeRead()
	if binding.Scope != u.scope {
		return errUndoRefused
	}
	w, closeRoot, err := e.openWorkspaceWriter(binding)
	if err != nil {
		return errUndoRefused
	}
	defer closeRoot()
	lock, err := w.Lock()
	if err != nil {
		return errors.New("workspace undo cannot acquire workspace lock")
	}
	defer lock.Close()
	var superseded bool
	err = e.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM arclet_core.intent i WHERE i.workspace_order>$1
        AND ((coalesce(i.args#>>'{plan,scope}',i.args->>'scope')=$2
            AND lower(coalesce(i.args#>>'{plan,path}',i.args->>'path'))=lower($6)) OR `+sameWorkspaceTarget+`))`,
		workspaceOverlapArgs(u.order, plan)...).Scan(&superseded)
	if err != nil || superseded {
		return errUndoRefused
	}
	if overlap, err := workspaceWriteOverlap(ctx, e.Pool, taskID, plan); err != nil || overlap {
		return errUndoRefused
	}
	p, id, err := w.Parent(ctx, plan.Path)
	if err != nil {
		return errUndoRefused
	}
	defer p.Close()
	if id != plan.Parent {
		return errUndoRefused
	}
	return e.restoreWorkspaceWrite(ctx, w, p, plan, u)
}

func (e *Engine) AbandonWorkspaceWrite(ctx context.Context, home, key string, taskID int64) error {
	if !e.workspaceWriteEnabled() || !e.workspaceWriteLock.TryLock() {
		return errAbandonRefused
	}
	defer e.workspaceWriteLock.Unlock()
	install, err := standingMemoryScope(home)
	if err != nil {
		return errAbandonRefused
	}
	if _, _, err := readStandingMemory(ctx, e.Pool, install, ""); err != nil {
		return errAbandonRefused
	}
	u, err := readAutoIntent(ctx, e.Pool, taskID)
	if err != nil || u.key != key || u.install != install || u.disposition != "pending" {
		return errAbandonRefused
	}
	var session, state string
	if err := e.Pool.QueryRow(ctx, `SELECT session_id,state FROM arclet_core.task WHERE id=$1 AND kind='tool'`, taskID).Scan(&session, &state); err != nil ||
		key != fmt.Sprintf("%s:%d", session, taskID) || state != "done" && state != "faulted" {
		return errAbandonRefused
	}
	pin := e.Workspace.pin("default")
	if u.rootPath != "" {
		pin, err = workspacePin(ctx, e.Pool, session)
		if err != nil || pin.Path != u.rootPath || pin.Scope != u.scope {
			return errAbandonRefused
		}
	}
	if u.rootPath != "" && pin.Mode == "default" && pin != e.Workspace.pin("default") {
		pin.Mode = "cwd"
	}
	_, binding, closeRead, err := e.openWorkspace(pin)
	if err != nil {
		return errAbandonRefused
	}
	closeRead()
	if binding.Scope != u.scope {
		return errAbandonRefused
	}
	return pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL synchronous_commit = on`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE arclet_core.workspace_undo u
			SET disposition='abandoned',settled_at=clock_timestamp()
			FROM arclet_core.intent i JOIN arclet_core.task t ON t.id=i.task_id
			WHERE u.op_key=$1 AND i.op_key=u.op_key AND i.task_id=$2 AND t.id=$2
			AND u.disposition='pending' AND t.state IN ('done','faulted')`, key, taskID)
		if err == nil && tag.RowsAffected() != 1 {
			return errAbandonRefused
		}
		return err
	})
}

func (e *Engine) restoreWorkspaceWrite(ctx context.Context, w *workspaceWrites, p *os.File, plan workspace.WritePlan, u undoRecord) error {
	leaf := path.Base(plan.Path)
	matchesPost := func(im workspace.WritePre, stamp workspace.WriteStamp) bool {
		return im.MatchesUndoPost(plan.Post, stamp, u.postStamp)
	}
	matchesRestore := func(im workspace.WritePre, text string, stamp workspace.WriteStamp) bool {
		return im.MatchesRestore(plan.Pre, text, string(u.before), stamp, u.restoreStage, u.absent)
	}
	durable := func(next string, stage *string) error {
		err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL synchronous_commit = on`); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `UPDATE arclet_core.workspace_undo SET disposition=$3,restore_stage=$4,
                settled_at=CASE WHEN $3='restored' THEN clock_timestamp() ELSE NULL END
                WHERE op_key=$1 AND disposition=$2`, u.key, u.disposition, next, stage)
			if err == nil && tag.RowsAffected() != 1 {
				return errUndoRefused
			}
			return err
		})
		if err != nil {
			return errors.New("workspace undo journal update unconfirmed; retry with the same operation key")
		}
		u.disposition, u.restoreStage = next, stage
		return nil
	}
	im, text, stamp, err := w.StampedSnapshot(ctx, p, leaf, false)
	if err != nil {
		return errUndoRefused
	}
	if u.disposition != "restoring" || !matchesRestore(im, text, stamp) {
		if !matchesPost(im, stamp) {
			return errUndoRefused
		}
		if u.disposition == "applied" {
			if err := durable("restoring", nil); err != nil {
				return err
			}
		}
		var stage workspace.WriteStage
		if !u.absent {
			stage, err = w.Stage(ctx, p, plan.Path, u.key, string(u.before), *plan.Pre.WriteImage)
			if err != nil {
				return errors.New("workspace undo could not stage the pre-image")
			}
			defer stage.Remove(p)
			stageID := stage.Identity()
			if err := durable("restoring", &stageID); err != nil {
				return err
			}
		}
		current, _, now, err := w.StampedSnapshot(ctx, p, leaf, false)
		if err != nil || !matchesPost(current, now) || !w.SameParent(ctx, plan) || !w.enabled() || ctx.Err() != nil {
			return errUndoRefused
		}
		if u.absent {
			err = workspace.UnlinkWrite(p, leaf)
		} else if stage.Matches(p) {
			err = stage.Rename(p, leaf)
		} else {
			return errUndoRefused
		}
		if err != nil {
			return errors.New("workspace undo filesystem effect unconfirmed; retry with the same operation key")
		}
	}
	im, text, stamp, err = w.StampedSnapshot(ctx, p, leaf, true)
	if err != nil || !matchesRestore(im, text, stamp) || !w.SameParent(ctx, plan) || p.Sync() != nil {
		return errors.New("workspace undo filesystem effect unconfirmed; retry with the same operation key")
	}
	return durable("restored", u.restoreStage)
}

// ToolCard is display metadata, not an approval descriptor or a tool result.
type ToolCard struct {
	ID        string             `json:"id"`
	Title     string             `json:"title"`
	Kind      string             `json:"kind"`
	Status    string             `json:"status"`
	Locations []ToolCardLocation `json:"locations"`
	Diff      *ToolCardDiff      `json:"diff,omitempty"`
}

type ToolCardLocation struct {
	Path string `json:"path"`
	Line int64  `json:"line,omitempty"`
}

type ToolCardDiff struct {
	Path    string  `json:"path"`
	OldText *string `json:"oldText"`
	NewText string  `json:"newText"`
}

// ReadToolCards projects the direct children of the exact submission. The
// caller reads the live root in the same read-only repeatable-read transaction.
// The plan, when the turn published one, comes from the same bounded child
// rows: no second checkout and no second snapshot.
func (e *Engine) ReadToolCards(ctx context.Context, tx pgx.Tx, session, request string, root int64, diffs bool) ([]ToolCard, []PlanEntry, error) {
	const limit = MaxToolSteps * maxStepCalls
	rows, err := tx.Query(ctx, `SELECT c.id, c.state, coalesce(a.state,''), c.input, c.result
		FROM arclet_core.submission s JOIN arclet_core.task c ON c.parent_id=s.task_id AND c.session_id=s.session_id
		LEFT JOIN LATERAL (SELECT state FROM arclet_core.attempt WHERE task_id=c.id ORDER BY attempt_no DESC LIMIT 1) a ON true
		WHERE s.session_id=$1 AND s.request_id=$2 AND s.task_id=$3 AND c.kind='tool'
		ORDER BY c.id LIMIT $4`, session, request, root, limit+1)
	if err != nil {
		return nil, nil, err
	}
	type child struct {
		id             int64
		state, attempt string
		input, result  json.RawMessage
	}
	// Close the rows before looking up journal proof on this same connection.
	children, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (child, error) {
		var c child
		err := row.Scan(&c.id, &c.state, &c.attempt, &c.input, &c.result)
		return c, err
	})
	if err != nil {
		return nil, nil, err
	}
	if len(children) > limit {
		return nil, nil, errors.New("tool card child limit exceeded")
	}
	var cards []ToolCard
	var plan []PlanEntry
	for _, c := range children {
		var in toolInput
		if json.Unmarshal(c.input, &in) != nil {
			continue
		}
		// Only a settled, accepted plan call is state; a refused, cancelled,
		// interrupted or expired child never becomes the plan.
		if in.Tool == PlanToolName && c.state == "done" && c.attempt == "done" && planAccepted(c.result) {
			if entries, ok := PlanEntries(in.Args); ok {
				plan = entries // children are ordered by id: the newest accepted call wins
			}
		}
		card := ToolCard{ID: fmt.Sprintf("arclet:%d:%d", root, c.id), Locations: []ToolCardLocation{}, Status: "pending"}
		switch in.Tool {
		case "edit_file":
			card.Title, card.Kind = "Edit file", "edit"
		case "read_file":
			card.Title, card.Kind = "Read file", "read"
		default:
			continue // Slice 1: no editor, relay, or other tool cards.
		}
		result, success := toolCardResult(in.Tool, c.result)
		switch {
		case c.state == "faulted" || c.state == "done" && (c.attempt != "done" || !success):
			card.Status = "failed"
		case c.state == "done":
			card.Status = "completed"
		case c.state == "running" && c.attempt == "running":
			card.Status = "in_progress"
		}
		tool, _, mcp, binding, closeRoot := e.sessionTool(ctx, tx, session, in.Tool)
		closeRoot()
		if !mcp && tool.Scope != "" && matchesToolOffer(in.Authority, e.toolAuthority(in.Tool, tool, mcp)) {
			if in.Tool == "read_file" {
				if loc, ok := toolCardReadLocation(in.Args); ok {
					card.Locations = append(card.Locations, loc)
				}
			} else if args, code := workspace.DecodeWriteArgs(in.Tool, string(in.Args)); code == "" && toolCardSafePath(args.Path) {
				loc := ToolCardLocation{Path: args.Path}
				if card.Status == "completed" && result == "written" {
					card.Diff, loc.Line, err = e.toolCardEdit(ctx, tx, session, c.id, in, tool, binding, args, diffs)
					if err != nil {
						return nil, nil, err
					}
				}
				card.Locations = append(card.Locations, loc)
			}
		}
		cards = append(cards, card)
	}
	return cards, plan, nil
}

func toolCardResult(tool string, raw json.RawMessage) (status string, success bool) {
	fields, ok := InputFields(raw)
	if !ok {
		return "", false
	}
	if tool == "edit_file" {
		ok := len(fields) == 1 && InputString(fields["status"], &status)
		return status, ok && (status == "written" || status == "unchanged")
	}
	// The built-in read's success envelope is distinct from every error,
	// cancellation, interruption, and omitted-result envelope.
	var result struct {
		Content   *string `json:"content"`
		Start     *int64  `json:"start_line"`
		End       *int64  `json:"end_line"`
		Total     *int64  `json:"total_lines"`
		Truncated *bool   `json:"truncated"`
	}
	return "", len(fields) == 5 && json.Unmarshal(raw, &result) == nil && result.Content != nil &&
		result.Start != nil && result.End != nil && result.Total != nil && result.Truncated != nil &&
		*result.Start >= 1 && *result.End >= *result.Start-1 && *result.Total >= *result.End
}

func toolCardReadLocation(raw json.RawMessage) (ToolCardLocation, bool) {
	var label string
	var line, count int64
	fields, ok := InputFields(raw)
	if !ok {
		return ToolCardLocation{}, false
	}
	for name, value := range fields {
		switch name {
		case "path":
			if !InputString(value, &label) {
				return ToolCardLocation{}, false
			}
		case "start_line":
			if json.Unmarshal(value, &line) != nil || line < 0 {
				return ToolCardLocation{}, false
			}
		case "max_lines":
			if json.Unmarshal(value, &count) != nil || count < 0 || count > 2000 {
				return ToolCardLocation{}, false
			}
		default:
			return ToolCardLocation{}, false
		}
	}
	label, ok = workspace.Path(label)
	return ToolCardLocation{Path: label, Line: max(1, line)}, ok && toolCardSafePath(label)
}

func (e *Engine) toolCardEdit(ctx context.Context, tx pgx.Tx, session string, child int64, in toolInput, tool Tool, binding WorkspaceBinding, args workspace.WriteArgs, diffs bool) (*ToolCardDiff, int64, error) {
	if binding.Root == nil || e.standing == nil {
		return nil, 0, nil
	}
	// An expired settled row may still be present until the next write prunes
	// it. Apply the journal's retention window here without mutating it.
	var retained bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.intent i
		JOIN arclet_core.workspace_undo u USING (op_key)
		WHERE i.task_id=$1 AND u.install_scope=$2 AND u.root_scope=$3
		AND (u.disposition='restoring' OR (u.disposition IN ('applied','restored')
			AND u.settled_at >= transaction_timestamp() - interval '30 days')))`, child, e.standing.scope, binding.Scope).Scan(&retained)
	if err != nil || !retained {
		return nil, 0, err
	}
	u, err := readAutoIntent(ctx, tx, child)
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, errUndoRefused) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if u.key != fmt.Sprintf("%s:%d", session, child) || u.install != e.standing.scope || u.scope != binding.Scope || (u.rootPath != "" && u.rootPath != binding.Path) ||
		u.path != args.Path || u.tool != in.Tool || u.version != tool.Version || u.postStamp == nil || u.applyStage == nil ||
		!strings.HasPrefix(*u.postStamp, *u.applyStage+":") ||
		(u.disposition != "applied" && u.disposition != "restoring" && u.disposition != "restored") {
		return nil, 0, nil
	}
	plan, ok := u.plan()
	if !ok || plan.Authority != in.Authority || !reflect.DeepEqual(args.Fingerprints(in.Tool), plan.Args) {
		return nil, 0, nil
	}
	before := string(u.before)
	post, code := args.Output(in.Tool, plan.Pre, before)
	if code != "" || int64(len(post)) != plan.Post.Length || callDigest(post) != u.postHash || post == before {
		return nil, 0, nil
	}
	var first int
	for first < min(len(before), len(post)) && before[first] == post[first] {
		first++
	}
	line := int64(strings.Count(before[:first], "\n")) + 1
	if !diffs || !toolCardSafeText(before) || !toolCardSafeText(post) {
		return nil, line, nil
	}
	return &ToolCardDiff{Path: plan.Path, OldText: &before, NewText: post}, line, nil
}

// This is a conservative display filter, not a guarantee that arbitrary
// workspace text contains no credentials. Suppress both sides on any match.
func toolCardSafeText(s string) bool {
	return len(s) <= 4<<10 && utf8.ValidString(s) && !redact.CardCredential(s) &&
		strings.IndexFunc(s, func(r rune) bool { return r != '\n' && r != '\r' && r != '	' && unsafeReviewRune(r) }) < 0
}

func toolCardSafePath(label string) bool {
	if !toolCardSafeText(label) || strings.IndexFunc(label, unsafeReviewRune) >= 0 {
		return false
	}
	for part := range strings.SplitSeq(strings.ToLower(label), "/") {
		if strings.HasPrefix(part, ".env") || strings.HasPrefix(part, "id_") || strings.Contains(part, "credential") || strings.Contains(part, "secret") {
			return false
		}
		switch part {
		case ".ssh", ".gnupg", ".aws", ".kube", ".docker", ".netrc", ".npmrc", ".pypirc", ".git-credentials", "key", "keys", "token", "tokens", "auth.json":
			return false
		}
		switch path.Ext(part) {
		case ".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".kdbx":
			return false
		}
	}
	return true
}

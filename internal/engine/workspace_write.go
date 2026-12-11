package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sys/unix"

	"github.com/NevrLabs/arclet/internal/reviewtext"
	"github.com/NevrLabs/arclet/internal/strictjson"
	"github.com/NevrLabs/arclet/internal/workspace"
)

type workspaceWrites struct {
	*workspace.Writer
	scope   string
	enabled func() bool
}

func (e *Engine) registerWriteDefinitions() {
	// These descriptions are part of the persisted v1 offer hash.
	e.Tools["write_file"] = Tool{Version: 1, Replay: "unsafe",
		Description: "Create or replace a workspace text file after review and one-time approval.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"],"additionalProperties":false}`)}
	e.Tools["edit_file"] = Tool{Version: 1, Replay: "unsafe",
		Description: "Replace exactly one occurrence of old_string in a workspace text file after review and one-time approval.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"old_string":{"type":"string"},"new_string":{"type":"string"}},"required":["path","old_string","new_string"],"additionalProperties":false}`)}
}

func (e *Engine) workspaceWriteEnabled() bool {
	return e.workspaceWrites != nil && e.workspaceWrites()
}

func (e *Engine) openWorkspaceWriter(binding WorkspaceBinding) (*workspaceWrites, func() error, error) {
	writer, closeRoot, err := workspace.OpenWriter(binding.Path, binding.Root, binding.Mount, binding.Key, e.writeObserve)
	if err != nil {
		return nil, nil, ErrWorkspaceRefused
	}
	return &workspaceWrites{Writer: writer, scope: binding.Scope, enabled: e.workspaceWriteEnabled}, closeRoot, nil
}

func writeAuthority(t Tool) string {
	if t.Schema == nil || t.Scope == "" {
		return ""
	}
	return callDigest(string(mustJSON([]any{t.Version, t.replay(), t.Description, t.Schema, t.Scope, workspace.WriteFormat})))
}

// Shared with engine approvals, definitions, and tool cards.
func unsafeReviewRune(r rune) bool { return reviewtext.UnsafeRune(r) }

func escapeReview(text string, limit int) (string, bool) { return reviewtext.Escape(text, limit) }

func equalWriteJSON(a, b []byte) bool { return strictjson.Equal(a, b) }

var errWorkspaceDenied = errors.New("workspace write denied by session policy")
var errWorkspaceAsk = errors.New("workspace write requires review")

func (l *Lease) runWorkspaceWrite(ctx context.Context, t *task, in toolInput, readbackOnly bool) error {
	if workspace.IsPatch(in.Tool) {
		// Internal hook until slice c registers the patch tool and widens
		// the write classifier at every IsWrite site.
		return l.runWorkspacePatch(ctx, t, in, readbackOnly)
	}
	if !l.e.workspaceWriteLock.TryLock() {
		return l.finishWorkspaceWrite(ctx, t, in, writeError("workspace_lock_unavailable", true))
	}
	defer l.e.workspaceWriteLock.Unlock()
	if t.approvalWake() || t.phase != 0 {
		return l.resumeWorkspaceWrite(ctx, t, in, readbackOnly)
	}
	out, err := l.prepareWorkspaceWrite(ctx, t, in, readbackOnly)
	if err != nil {
		return err
	}
	if out.kind == outSleep {
		return l.finish(ctx, t, out, nil)
	}
	return l.finishWorkspaceWrite(ctx, t, in, out)
}

// readbackOnly may verify an existing intent, never produce a new one.
func (l *Lease) prepareWorkspaceWrite(ctx context.Context, t *task, in toolInput, readbackOnly bool) (Outcome, error) {
	if t.parent == nil {
		if readbackOnly {
			return writeError("workspace_effect_unconfirmed", true), nil
		}
		return writeError("workspace_write_requires_turn", false), nil
	}
	tool, known, mcp, binding, closeRead := l.e.sessionTool(ctx, l.e.Pool, l.Session, in.Tool)
	closeRead()
	if !known || mcp || !matchesToolOffer(in.Authority, writeAuthority(tool)) {
		// Phase-zero replays also reach here after restarting with writes off.
		var stored bool
		if err := l.e.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.intent WHERE task_id=$1)`, t.id).Scan(&stored); err != nil {
			return Outcome{}, err
		}
		if stored {
			return writeError("workspace_effect_unconfirmed", true), nil
		}
		return writeError("tool not offered", false), nil
	}
	a, code := workspace.DecodeWriteArgs(in.Tool, string(in.Args))
	if code != "" {
		return writeError(code, false), nil
	}
	key := fmt.Sprintf("%s:%d", l.Session, t.id)
	w, closeRoot, err := l.e.openWorkspaceWriter(binding)
	if err != nil {
		return writeError("workspace_effect_unconfirmed", true), nil
	}
	defer closeRoot()
	if err := w.Event(ctx, "before_lock", key); err != nil {
		return Outcome{}, err
	}
	lock, err := w.Lock()
	if err != nil {
		return writeError("workspace_lock_unavailable", false), nil
	}
	defer lock.Close()
	if l.draining.Load() {
		return Outcome{kind: outNoop}, l.drainAttempt(ctx, t, nil)
	}
	stored, err := readAutoIntent(ctx, l.e.Pool, t.id)
	if errors.Is(err, errUndoRefused) {
		return writeError("workspace_effect_unconfirmed", true), nil
	}
	replay := err == nil
	if !replay && !errors.Is(err, pgx.ErrNoRows) {
		return Outcome{}, err
	}
	conflict := writeError("workspace_conflict", true)
	var plan workspace.WritePlan
	if replay {
		var ok bool
		plan, ok = stored.plan()
		if !ok || stored.key != key || stored.scope != w.scope || plan.Path != a.Path ||
			plan.Tool != in.Tool || plan.Authority != in.Authority || (stored.rootPath != "" && stored.rootPath != binding.Path) ||
			!reflect.DeepEqual(a.Fingerprints(in.Tool), plan.Args) {
			return writeError("workspace_effect_unconfirmed", true), nil
		}
	}
	p, id, err := w.Parent(ctx, a.Path)
	if err != nil {
		if replay {
			return conflict, nil
		}
		return writeError("workspace_path_refused", false), nil
	}
	defer p.Close()
	pre, before, stamp, err := w.StampedSnapshot(ctx, p, path.Base(a.Path), false)
	if replay {
		if err != nil || id != plan.Parent {
			return conflict, nil
		}
		return l.applyAutoWrite(ctx, t, in, w, p, plan, stored, a, pre, before, stamp, closeRoot, readbackOnly)
	}
	if readbackOnly {
		return writeError("workspace_effect_unconfirmed", true), nil
	}
	if errors.Is(err, workspace.ErrWriteSize) {
		return writeError(workspace.ErrWriteSize.Error(), false), nil
	}
	if err != nil {
		return writeError("workspace_path_refused", false), nil
	}
	post, code := a.Output(in.Tool, pre, before)
	if code != "" {
		return writeError(code, false), nil
	}
	decision, err := workspacePolicy(ctx, l.e.Pool, l.Session, in, tool)
	if err != nil {
		return Outcome{}, err
	}
	if decision == ToolDenied {
		return writeError("tool not offered", false), nil
	}
	if pre.WriteImage != nil && post == before {
		return Done(json.RawMessage(`{"status":"unchanged"}`)), nil
	}
	im := workspace.WriteImage{Length: int64(len(post)), SHA256: callDigest(post), Mode: 0600, UID: uint32(os.Geteuid()), GID: uint32(os.Getegid())}
	if pre.WriteImage != nil {
		im.Mode, im.UID, im.GID = pre.Mode, pre.UID, pre.GID
	}
	plan = workspace.WritePlan{Format: autoWriteFormat, Tool: in.Tool, Version: tool.Version, Authority: in.Authority,
		Scope: w.scope, Path: a.Path, Parent: id, Pre: pre, Post: im, Args: a.Fingerprints(in.Tool)}
	if !w.enabled() || ctx.Err() != nil {
		return writeError("workspace_path_refused", false), nil
	}
	if decision == ToolApproved && len(before) <= workspace.WriteLimit {
		stored = newUndoRecord(key, l.e, plan, before, stamp)
		stored.rootPath = binding.Path
		overlap, err := l.journalWrite(ctx, t, in, plan, stored)
		switch {
		case err == nil && overlap:
			return writeError("workspace_write_in_progress", false), nil
		case err == nil:
			if err := w.Event(ctx, "intent_ack", key); err != nil {
				return Outcome{}, err
			}
			return l.applyAutoWrite(ctx, t, in, w, p, plan, stored, a, pre, before, stamp, closeRoot, false)
		case errors.Is(err, errWorkspaceDenied):
			return writeError("tool not offered", false), nil
		case ctx.Err() != nil || !errors.Is(err, errJournalUnavailable) && !errors.Is(err, errWorkspaceAsk):
			return Outcome{}, err
		}
	}
	return workspaceWriteReview(plan, before, post), nil
}

func workspaceWriteReview(plan workspace.WritePlan, before, post string) Outcome {
	plan, r := workspace.ReviewWrite(plan, before, post)
	if !r.Complete {
		return writeError("workspace_review_incomplete", false)
	}
	return Sleep(map[string]any{"approval_draft": map[string]any{"operation": plan, "review": r}}, approvalSignal, time.Time{}).Bound(plan.Bind())
}

func writeError(code string, interrupted bool) Outcome {
	return Done(struct {
		Error       string `json:"error"`
		Interrupted bool   `json:"interrupted,omitempty"`
	}{code, interrupted})
}

func (l *Lease) finishWorkspaceWrite(ctx context.Context, t *task, in toolInput, out Outcome) error {
	if out.kind == outNoop {
		return nil
	}
	return l.settleWorkspaceWrite(ctx, t, in, out, nil)
}

func (l *Lease) settleWorkspaceWrite(ctx context.Context, t *task, in toolInput, out Outcome, settle func(pgx.Tx) error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	limit := in.ReplyBytes
	if limit == 0 {
		limit = maxTurnContext
	}
	bounded, err := l.boundedToolResult(ctx, out.result, limit)
	if err != nil {
		return err
	}
	if bounded.omission != nil {
		bounded.omission.call = in.Call
	}
	return l.finish(ctx, t, bounded, settle)
}

type workspaceIntent struct {
	Plan workspace.WritePlan `json:"plan"`
	Wait int                 `json:"wait_id"`
	Bind string              `json:"bind"`
}

// Lock lease (Commit) -> exact admitted waiting root -> running child. The
// locked snapshots also prove the original offer, committed wake, and receipt.
func (l *Lease) workspaceFence(ctx context.Context, tx pgx.Tx, t *task, in toolInput, plan workspace.WritePlan, alreadyApplied bool) error {
	return l.workspaceFenceCore(ctx, tx, t, in, plan.Format, plan.Scope, plan.Authority, plan.Bind(), func(rootArgs, childArgs string) bool {
		args, code := workspace.DecodeWriteArgs(in.Tool, rootArgs)
		childArgsDecoded, childCode := workspace.DecodeWriteArgs(in.Tool, childArgs)
		return code == "" && childCode == "" && args == childArgsDecoded
	}, alreadyApplied)
}

// workspaceFenceCore is the format-shared fence body. The decode closure
// compares the root's pending call arguments with the child's; planFormat
// selects the auto-shaped phase checks (single-file auto and patch) versus
// the approval-bind checks. A patch never reaches the approval arm in this
// slice: it is refused ErrFenced there, fail closed.
func (l *Lease) workspaceFenceCore(ctx context.Context, tx pgx.Tx, t *task, in toolInput, planFormat, planScope, planAuthority, planBind string, decode func(rootArgs, childArgs string) bool, alreadyApplied bool) error {
	if t.parent == nil || t.kind != "tool" {
		return ErrFenced
	}
	var parentCP []byte
	var state string
	if err := tx.QueryRow(ctx, `SELECT state, checkpoint FROM arclet_core.task r
		WHERE r.id=$1 AND r.session_id=$2 AND r.parent_id IS NULL AND r.kind=$3
		AND EXISTS (SELECT 1 FROM arclet_core.submission s WHERE s.task_id=r.id AND s.session_id=r.session_id)
		FOR NO KEY UPDATE`, *t.parent, l.Session, TurnKind).Scan(&state, &parentCP); err != nil {
		return err
	}
	if state != "waiting" {
		return ErrFenced
	}
	var root turnState
	if json.Unmarshal(parentCP, &root) != nil || len(root.Pending) == 0 || root.Offered[in.Tool] != in.Authority {
		return ErrFenced
	}
	call := root.Pending[0]
	if call.Function.Name != in.Tool || callDigest(call.ID) != in.Call || !decode(call.Function.Arguments, string(in.Args)) {
		return ErrFenced
	}
	var cp []byte
	var bind *string
	var deadline *time.Time
	var current bool
	if err := tx.QueryRow(ctx, `SELECT checkpoint, wait_bind, wake_at, state='running' AND phase=$4 AND input=$5::jsonb
		AND EXISTS (SELECT 1 FROM arclet_core.attempt a WHERE a.task_id=t.id AND a.attempt_no=$6
			AND a.runtime_id=$7 AND a.lease_generation=$8 AND a.state='running'
			AND a.attempt_no=(SELECT max(attempt_no) FROM arclet_core.attempt WHERE task_id=t.id))
		AND ($9 OR (phase=0 AND wait_signal IS NULL AND wait_result IS NULL AND signal_value IS NULL))
		FROM arclet_core.task t WHERE t.id=$1 AND t.session_id=$2 AND t.parent_id=$3 AND t.kind='tool' FOR NO KEY UPDATE`,
		t.id, l.Session, *t.parent, t.phase, t.input, t.attempt, l.e.Runtime, l.Gen, planFormat == workspace.WriteFormat).Scan(&cp, &bind, &deadline, &current); err != nil {
		return err
	}
	if !current {
		return ErrFenced
	}
	current, err := leaseCurrent(ctx, tx, l.Session, l.e.Runtime, l.Gen)
	if err != nil {
		return err
	}
	if !current || ctx.Err() != nil || l.ctx.Err() != nil {
		return ErrFenced
	}
	tool, known, mcp, binding, closeRoot := l.e.sessionWriteTool(ctx, tx, l.Session, in.Tool)
	closeRoot()
	if !known || mcp || binding.Scope != planScope || !matchesToolOffer(planAuthority, writeAuthority(tool)) || l.draining.Load() {
		return ErrFenced
	}
	if !alreadyApplied {
		decision, err := workspacePolicy(ctx, tx, l.Session, in, tool)
		if err != nil {
			return err
		}
		if decision == ToolDenied {
			return errWorkspaceDenied
		}
		if decision == ToolAsk && (planFormat == autoWriteFormat || planFormat == workspace.PatchFormat) {
			return errWorkspaceAsk
		}
	}
	if planFormat == autoWriteFormat || planFormat == workspace.PatchFormat {
		if t.phase != 0 || bind != nil || deadline != nil || string(cp) != "null" || string(t.cp) != "null" {
			return ErrFenced
		}
		return nil
	}
	if planFormat != workspace.WriteFormat || !equalWriteJSON(cp, t.cp) || bind == nil || *bind != planBind {
		return ErrFenced
	}
	descriptor := committedApproval(cp, l.Session, *t.parent, t.id, t.phase, bind, deadline)
	if descriptor == nil || !writeReviewAllows(descriptor) {
		return ErrFenced
	}
	if err := tx.QueryRow(ctx, `SELECT coalesce(t.wait_signal=$2 AND t.wait_result='signal' AND t.signal_value='"allow_once"'::jsonb, false)
		AND EXISTS (SELECT 1 FROM arclet_core.signal s WHERE s.task_id=t.id AND s.wait_id=t.phase AND s.name=$2
		AND s.bind=t.wait_bind AND s.value=t.signal_value) FROM arclet_core.task t WHERE id=$1`, t.id, approvalSignal).Scan(&current); err != nil {
		return err
	}
	if !current {
		return ErrFenced
	}
	return nil
}

func writeReviewAllows(raw json.RawMessage) bool {
	var d struct {
		Review workspace.WriteReview `json:"review"`
	}
	return json.Unmarshal(raw, &d) == nil && d.Review.Complete
}

func (l *Lease) resumeWorkspaceWrite(ctx context.Context, t *task, in toolInput, readbackOnly bool) error {
	finish := func(out Outcome) error { return l.finishWorkspaceWrite(ctx, t, in, out) }
	unconfirmed := writeError("workspace_effect_unconfirmed", true)
	changed := writeError("approval_operation_changed", false)
	var stored json.RawMessage
	var storedTool, storedReplay, storedKey string
	var version int
	err := l.e.Pool.QueryRow(ctx, `SELECT tool, tool_version, replay, op_key, args FROM arclet_core.intent WHERE task_id=$1`, t.id).
		Scan(&storedTool, &version, &storedReplay, &storedKey, &stored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	replay := err == nil
	if readbackOnly && !replay {
		return finish(unconfirmed)
	}
	badPlan := changed
	if replay {
		badPlan = unconfirmed
	}
	if t.parent == nil || !workspace.IsWrite(in.Tool) || !t.approvalWake() {
		return finish(badPlan)
	}
	var cp approvalCheckpoint
	var d approvalDescriptor
	if json.Unmarshal(t.cp, &cp) != nil || json.Unmarshal(cp.Descriptor, &d) != nil {
		return finish(badPlan)
	}
	plan, review, ok := workspace.CheckedWriteReview(cp.Operation, d.Review)
	if !ok || t.waitBind == nil || *t.waitBind != plan.Bind() || d.Bind != *t.waitBind || d.Session != l.Session ||
		d.Root != *t.parent || d.Task != t.id || d.Wait != t.phase || d.Version != 1 || d.Name != approvalSignal {
		return finish(badPlan)
	}
	if !replay {
		if *t.waitResult == "timeout" {
			return finish(writeError("approval_expired", false))
		}
		if string(t.sigval) == `"reject_once"` {
			return finish(writeError("approval_denied", false))
		}
	}
	if string(t.sigval) != `"allow_once"` || !review.Complete {
		return finish(badPlan)
	}
	tool, known, mcp, binding, closeRead := l.e.sessionTool(ctx, l.e.Pool, l.Session, in.Tool)
	closeRead()
	if !known || mcp {
		return finish(unconfirmed)
	}
	a, code := workspace.DecodeWriteArgs(in.Tool, string(in.Args))
	if code != "" || in.Tool != plan.Tool || in.Authority != plan.Authority || !matchesToolOffer(plan.Authority, writeAuthority(tool)) ||
		binding.Scope != plan.Scope || a.Path != plan.Path || !reflect.DeepEqual(a.Fingerprints(in.Tool), plan.Args) {
		return finish(badPlan)
	}
	key := fmt.Sprintf("%s:%d", l.Session, t.id)
	intent := mustJSON(workspaceIntent{plan, t.phase, *t.waitBind})
	if replay && (storedTool != plan.Tool || version != plan.Version || storedReplay != "unsafe" || storedKey != key || !equalWriteJSON(stored, intent)) {
		return finish(unconfirmed)
	}
	w, closeRoot, err := l.e.openWorkspaceWriter(binding)
	if err != nil {
		return finish(unconfirmed)
	}
	defer closeRoot()
	finish = func(out Outcome) error {
		closeRoot()
		return l.finishWorkspaceWrite(ctx, t, in, out)
	}
	if err := w.Event(ctx, "before_lock", key); err != nil {
		return err
	}
	lock, err := w.Lock()
	if err != nil {
		return finish(writeError("workspace_lock_unavailable", replay))
	}
	defer lock.Close()
	if l.draining.Load() {
		return l.drainAttempt(ctx, t, nil)
	}
	mismatch := writeError("workspace_stale", false)
	if replay {
		mismatch = writeError("workspace_conflict", true)
	}
	p, id, err := w.Parent(ctx, a.Path)
	if err != nil || id != plan.Parent {
		if p != nil {
			p.Close()
		}
		return finish(mismatch)
	}
	defer p.Close()
	leaf := path.Base(a.Path)
	pre, before, err := w.Snapshot(ctx, p, leaf, false)
	if err != nil {
		if replay && !errors.Is(err, unix.EPERM) && !errors.Is(err, unix.EINVAL) && !errors.Is(err, workspace.ErrWriteSize) {
			return finish(unconfirmed)
		}
		return finish(mismatch)
	}
	already := replay && pre.WriteImage != nil && *pre.WriteImage == plan.Post
	if !already && !pre.Matches(plan.Pre) {
		return finish(mismatch)
	}
	var post string
	if !already && !readbackOnly {
		post, code = a.Output(in.Tool, pre, before)
		if code != "" || int64(len(post)) != plan.Post.Length || callDigest(post) != plan.Post.SHA256 {
			return finish(badPlan)
		}
	}
	fence := func(insert bool) (string, error) {
		query, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var reason string
		err := l.Commit(query, func(tx pgx.Tx) error {
			if err := l.workspaceFence(query, tx, t, in, plan, already || readbackOnly); err != nil {
				return err
			}
			var found bool
			if insert {
				overlap, err := workspaceWriteOverlap(query, tx, t.id, plan)
				if err != nil {
					return err
				}
				if overlap {
					reason = "workspace_write_in_progress"
					return nil
				}
				return insertWorkspaceIntent(query, tx, t.id, plan.Format, plan.Tool, plan.Version, intent, key)
			}
			if err := tx.QueryRow(query, `SELECT EXISTS (SELECT 1 FROM arclet_core.intent WHERE task_id=$1 AND tool=$2
				AND tool_version=$3 AND replay='unsafe' AND args=$4::jsonb AND op_key=$5)`, t.id, in.Tool, plan.Version, intent, key).Scan(&found); err != nil {
				return err
			}
			if !found {
				return ErrFenced
			}
			return nil
		})
		return reason, err
	}
	if !replay {
		reason, err := fence(true)
		if errors.Is(err, errWorkspaceDenied) {
			return finish(writeError("tool not offered", false))
		}
		if err != nil {
			return err
		}
		if reason != "" {
			return finish(writeError(reason, false))
		}
		if err := w.Event(ctx, "intent_ack", key); err != nil {
			return err
		}
	}
	if readbackOnly && !already {
		// ponytail: the approval/v1 intent stays unresolved; it has no undo
		// journal. Like a pending auto-write journal, workspaceWriteOverlap
		// reports workspace_write_in_progress for later auto-writes to its
		// target, and UndoWorkspaceWrite cannot act on it. If this occurs in
		// the field, migrate to a terminal "abandoned" disposition.
		if _, err := fence(false); err != nil {
			return err
		}
		return finish(Done(json.RawMessage(interruptedResult)))
	}
	start := func() error {
		if !readbackOnly {
			if err := w.Event(ctx, "before_start", key); err != nil {
				return err
			}
		}
		_, err := fence(false)
		if err != nil {
			return err
		}
		return context.Cause(ctx)
	}
	if already {
		if err := start(); err != nil {
			return err
		}
	} else {
		stage, err := w.Stage(ctx, p, a.Path, key, post, plan.Post)
		if err != nil {
			return finish(unconfirmed)
		}
		defer stage.Remove(p)
		if !w.SameParent(ctx, plan) {
			return finish(mismatch)
		}
		current, _, err := w.Snapshot(ctx, p, leaf, false)
		if err != nil || !current.Matches(plan.Pre) {
			return finish(mismatch)
		}
		if !stage.Matches(p) {
			return finish(unconfirmed)
		}
		if err := start(); errors.Is(err, errWorkspaceDenied) {
			return finish(unconfirmed)
		} else if err != nil {
			return err
		}
		if !w.enabled() {
			return finish(unconfirmed)
		}
		if err := stage.Rename(p, leaf); err != nil {
			return finish(unconfirmed)
		}
		if err := w.Event(ctx, "renamed", key); err != nil {
			return finish(unconfirmed)
		}
	}
	if !w.enabled() || !w.SameParent(ctx, plan) {
		return finish(unconfirmed)
	}
	final, _, err := w.Snapshot(ctx, p, leaf, true)
	if err != nil || final.WriteImage == nil || *final.WriteImage != plan.Post ||
		w.Event(ctx, "before_dirsync", key) != nil || p.Sync() != nil {
		return finish(unconfirmed)
	}
	return finish(Done(json.RawMessage(`{"status":"written"}`)))
}

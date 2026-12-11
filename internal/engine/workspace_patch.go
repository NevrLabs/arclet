package engine

// S28b-1: patch engine apply + journal (docs/plans/patch-tool-design.md
// §7.3–§7.5). Reachable only through the internal write hook until slice c
// registers the tool and widens the write classifier at every IsWrite site.
// Patch-aware overlap, patch undo, and format gates are S28b-2.
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/NevrLabs/arclet/internal/workspace"
)

func patchOutcome(r *workspace.PatchRefusal) Outcome {
	return Done(struct {
		Error string `json:"error"`
		File  int    `json:"file,omitempty"`
		Hunk  int    `json:"hunk,omitempty"`
		Line  int    `json:"line,omitempty"`
		Hint  string `json:"hint,omitempty"`
	}{Error: r.Code, File: r.File, Hunk: r.Hunk, Line: r.Line, Hint: r.Hint})
}

// sessionWriteTool resolves a write or patch tool together with its session
// workspace binding. The patch arm mirrors lookupSessionTool's write branch;
// slice c widens the shared classifier instead.
func (e *Engine) sessionWriteTool(ctx context.Context, q contextQuery, session, name string) (Tool, bool, bool, WorkspaceBinding, func() error) {
	noop := func() error { return nil }
	tool, known, mcp, binding, closeRoot := e.sessionTool(ctx, q, session, name)
	if !known || mcp || !workspace.IsPatch(name) || binding.Root != nil {
		return tool, known, mcp, binding, closeRoot
	}
	closeRoot()
	pin, err := workspacePin(ctx, q, session)
	if err != nil {
		return Tool{}, false, false, WorkspaceBinding{}, noop
	}
	_, binding, closeRead, err := e.openWorkspace(pin)
	if err != nil {
		return Tool{}, false, false, WorkspaceBinding{}, noop
	}
	if !e.workspaceWriteEnabled() {
		closeRead()
		return Tool{}, false, false, WorkspaceBinding{}, noop
	}
	_, closeWriter, err := e.openWorkspaceWriter(binding)
	if err != nil {
		closeRead()
		return Tool{}, false, false, WorkspaceBinding{}, noop
	}
	closeWriter()
	tool.Scope = binding.Scope
	return tool, known, mcp, binding, closeRead
}

// patchEntry is one classified target. Its parent handle stays open for
// staging and rename under the workspace flock.
type patchEntry struct {
	idx      int
	path     string
	kind     string
	parent   [2]uint64
	p        *os.File
	base     string
	pre      workspace.WritePre
	stamp    workspace.WriteStamp
	text     string
	state    string // "pre" until observed applied
	post     workspace.WriteImage
	postText string
	stage    *workspace.WriteStage
	stageID  string
}

func (e *patchEntry) close() {
	if e.p != nil {
		e.p.Close()
		e.p = nil
	}
}

// preNow reports whether the entry still sits in its journaled pre-image.
func (e *patchEntry) preNow(im workspace.WritePre, text string, stamp workspace.WriteStamp) bool {
	if e.pre.WriteImage == nil {
		return im.WriteImage == nil
	}
	return im.Matches(e.pre) && text == e.text && stamp == e.stamp
}

func entryParentCurrent(ctx context.Context, w *workspaceWrites, e *patchEntry) bool {
	p, id, err := w.Parent(ctx, e.path)
	if p != nil {
		p.Close()
	}
	return err == nil && id == e.parent
}

type patchFileRow struct {
	idx        int
	path       string
	kind       string
	before     []byte
	preStamp   *string
	applyStage *string
	postStamp  *string
}

type patchRecord struct {
	key         string
	version     int
	install     string
	scope       string
	rootPath    string
	disposition string
	plan        workspace.PatchPlan
	files       []patchFileRow
}

// matches validates a committed patch intent against the incoming replay
// arguments; any mismatch is workspace_effect_unconfirmed, never a new apply.
// The patch text digest is deliberately NOT compared here: recovery re-derives
// the post-images from the incoming input and requires them to equal the
// plan's digests, so a tampered task.input lands on workspace_conflict (§7.5).
func (r *patchRecord) matches(key, scope, rootPath, authority string) bool {
	if r.key != key || r.scope != scope || r.rootPath != rootPath ||
		r.plan.Format != workspace.PatchFormat || r.plan.Tool != "patch" || r.plan.Version != 1 ||
		r.plan.Authority != authority ||
		len(r.plan.Entries) != len(r.files) {
		return false
	}
	for i, e := range r.plan.Entries {
		f := r.files[i]
		if e.Idx != f.idx || e.Path != f.path || e.Kind != f.kind {
			return false
		}
	}
	return true
}

func readPatchRecord(ctx context.Context, q contextQuery, taskID int64) (patchRecord, bool, error) {
	var r patchRecord
	var raw json.RawMessage
	var replay string
	err := q.QueryRow(ctx, `SELECT op_key,tool_version,replay,args FROM arclet_core.intent WHERE task_id=$1`, taskID).
		Scan(&r.key, &r.version, &replay, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	if replay != "unsafe" || len(raw) > workspace.PatchPlanCap || json.Unmarshal(raw, &r.plan) != nil {
		return r, true, nil
	}
	err = q.QueryRow(ctx, `SELECT p.install_scope,p.root_scope,coalesce(p.root_path,''),p.disposition
		FROM arclet_core.workspace_patch p WHERE p.op_key=$1`, r.key).
		Scan(&r.install, &r.scope, &r.rootPath, &r.disposition)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, true, nil
	}
	if err != nil {
		return r, false, err
	}
	rows, err := q.Query(ctx, `SELECT idx,path,kind,coalesce(pre_bytes,''::bytea),pre_stamp,apply_stage,post_stamp
		FROM arclet_core.workspace_patch_file WHERE op_key=$1 ORDER BY idx`, r.key)
	if err != nil {
		return r, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var f patchFileRow
		if err := rows.Scan(&f.idx, &f.path, &f.kind, &f.before, &f.preStamp, &f.applyStage, &f.postStamp); err != nil {
			return r, false, err
		}
		r.files = append(r.files, f)
	}
	return r, true, rows.Err()
}

func (l *Lease) runWorkspacePatch(ctx context.Context, t *task, in toolInput, readbackOnly bool) error {
	if !l.e.workspaceWriteLock.TryLock() {
		return l.finishWorkspaceWrite(ctx, t, in, writeError("workspace_lock_unavailable", true))
	}
	defer l.e.workspaceWriteLock.Unlock()
	if t.parent == nil {
		if readbackOnly {
			return l.finishWorkspaceWrite(ctx, t, in, writeError("workspace_effect_unconfirmed", true))
		}
		return l.finishWorkspaceWrite(ctx, t, in, writeError("workspace_write_requires_turn", false))
	}
	tool, known, mcp, binding, closeRead := l.e.sessionWriteTool(ctx, l.e.Pool, l.Session, in.Tool)
	closeRead()
	if !known || mcp || !matchesToolOffer(in.Authority, writeAuthority(tool)) {
		// Phase-zero replays also reach here after restarting with writes off.
		var stored bool
		if err := l.e.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.intent WHERE task_id=$1)`, t.id).Scan(&stored); err != nil {
			return err
		}
		if stored {
			return l.finishWorkspaceWrite(ctx, t, in, writeError("workspace_effect_unconfirmed", true))
		}
		return l.finishWorkspaceWrite(ctx, t, in, writeError("tool not offered", false))
	}
	a, code, hint := workspace.DecodePatchArgs(string(in.Args))
	if code != "" {
		return l.finishWorkspaceWrite(ctx, t, in, patchOutcome(&workspace.PatchRefusal{Code: code, Hint: hint}))
	}
	key := fmt.Sprintf("%s:%d", l.Session, t.id)
	w, closeRoot, err := l.e.openWorkspaceWriter(binding)
	if err != nil {
		return l.finishWorkspaceWrite(ctx, t, in, writeError("workspace_effect_unconfirmed", true))
	}
	defer closeRoot()
	if err := w.Event(ctx, "before_lock", key); err != nil {
		return err
	}
	lock, err := w.Lock()
	if err != nil {
		return l.finishWorkspaceWrite(ctx, t, in, writeError("workspace_lock_unavailable", false))
	}
	defer lock.Close()
	if l.draining.Load() {
		return l.drainAttempt(ctx, t, nil)
	}
	record, replay, err := readPatchRecord(ctx, l.e.Pool, t.id)
	if err != nil {
		return err
	}
	conflict := writeError("workspace_conflict", true)
	unconfirmed := writeError("workspace_effect_unconfirmed", true)
	if replay && (!record.matches(key, w.scope, binding.Path, in.Authority) || record.disposition != "pending") {
		return l.finishWorkspaceWrite(ctx, t, in, unconfirmed)
	}
	ops, refusal := workspace.ParsePatch(a.Patch)
	if refusal != nil {
		if replay {
			return l.finishWorkspaceWrite(ctx, t, in, conflict)
		}
		return l.finishWorkspaceWrite(ctx, t, in, patchOutcome(refusal))
	}
	var expect *workspace.PatchPlan
	if replay {
		expect = &record.plan
	}
	entries, inputs, refusal, conflictState, err := classifyPatch(ctx, w, ops, expect)
	if err != nil {
		return err
	}
	for i := range entries {
		defer entries[i].close()
	}
	if conflictState {
		return l.finishWorkspaceWrite(ctx, t, in, conflict)
	}
	if refusal != nil {
		return l.finishWorkspaceWrite(ctx, t, in, patchOutcome(refusal))
	}
	var plan workspace.PatchPlan
	if replay {
		plan = record.plan
	} else {
		var posts []string
		plan, posts, refusal = workspace.PlanPatch(ops, inputs, in.Tool, tool.Version, in.Authority, w.scope, workspace.PatchDigest(a.Patch))
		if refusal != nil {
			return l.finishWorkspaceWrite(ctx, t, in, patchOutcome(refusal))
		}
		for i := range entries {
			entries[i].postText = posts[i]
			entries[i].state = "pre"
		}
	}
	// Bind the plan onto the live entries; a replay whose observed parent
	// diverges from the committed plan is a conflict.
	for i := range entries {
		e := &plan.Entries[i]
		if entries[i].parent != e.Parent || entries[i].path != e.Path {
			return l.finishWorkspaceWrite(ctx, t, in, conflict)
		}
		entries[i].idx, entries[i].kind, entries[i].post = e.Idx, e.Kind, e.Post
	}
	decision, err := workspacePolicy(ctx, l.e.Pool, l.Session, in, tool)
	if err != nil {
		return err
	}
	// b-1 fails closed on anything but the approved auto path: the tool is
	// not offered by any real session until slice c, ask review is S28b-2,
	// and a patch never parks an un-undoable operation (§7.1, Q2).
	if decision != ToolApproved || !w.enabled() {
		return l.finishWorkspaceWrite(ctx, t, in, writeError("tool not offered", false))
	}
	install := ""
	if l.e.standing != nil {
		install = l.e.standing.scope
	}
	if replay {
		if !classifyPatchStates(entries, &record) || !rebuildPatchPosts(ops, inputs, entries) {
			return l.finishWorkspaceWrite(ctx, t, in, conflict)
		}
		return l.finishApplyPatch(ctx, t, in, w, plan, entries, key, install, binding.Path, readbackOnly, closeRoot)
	}
	overlap, err := l.journalPatch(ctx, t, in, plan, entries, key, binding.Path)
	switch {
	case err == nil && overlap:
		return l.finishWorkspaceWrite(ctx, t, in, writeError("workspace_write_in_progress", false))
	case errors.Is(err, errWorkspaceDenied), errors.Is(err, errWorkspaceAsk):
		return l.finishWorkspaceWrite(ctx, t, in, writeError("tool not offered", false))
	case errors.Is(err, errJournalUnavailable):
		return l.finishWorkspaceWrite(ctx, t, in, writeError("patch_journal_unavailable", false))
	case err != nil:
		return err
	}
	if err := w.Event(ctx, "intent_ack", key); err != nil {
		return err
	}
	return l.finishApplyPatch(ctx, t, in, w, plan, entries, key, install, binding.Path, false, closeRoot)
}

// finishApplyPatch drives the apply loop and finishes the child with the
// resulting outcome, mirroring runWorkspaceWrite's prepare/finish split.
func (l *Lease) finishApplyPatch(ctx context.Context, t *task, in toolInput, w *workspaceWrites, plan workspace.PatchPlan, entries []patchEntry, key, install, rootPath string, readbackOnly bool, closeRoot func() error) error {
	out, err := l.applyWorkspacePatch(ctx, t, in, w, plan, entries, key, install, rootPath, readbackOnly, closeRoot)
	if err != nil {
		return err
	}
	return l.finishWorkspaceWrite(ctx, t, in, out)
}

// classifyPatch opens each entry's parent (no-follow walk), takes a stamped
// snapshot, and enforces the §5.2 file-level rules. Read-only; any failure
// refuses the whole patch before a single write. On a replay, every mismatch
// against the committed plan is a conflict instead of a refusal.
func classifyPatch(ctx context.Context, w *workspaceWrites, ops []workspace.PatchOp, expect *workspace.PatchPlan) ([]patchEntry, []workspace.PatchEntryInput, *workspace.PatchRefusal, bool, error) {
	entries := make([]patchEntry, 0, len(ops))
	inputs := make([]workspace.PatchEntryInput, 0, len(ops))
	for i, op := range ops {
		p, id, err := w.Parent(ctx, op.Path)
		if err != nil {
			if p != nil {
				p.Close()
			}
			if expect != nil {
				return nil, nil, nil, true, nil
			}
			return nil, nil, &workspace.PatchRefusal{Code: "workspace_path_refused", File: i + 1}, false, nil
		}
		base := path.Base(op.Path)
		pre, before, stamp, err := w.StampedSnapshot(ctx, p, base, false)
		if err != nil {
			p.Close()
			if expect != nil {
				return nil, nil, nil, true, nil
			}
			if errors.Is(err, workspace.ErrWriteSize) {
				return nil, nil, &workspace.PatchRefusal{Code: workspace.WriteSizeCode}, false, nil
			}
			return nil, nil, &workspace.PatchRefusal{Code: "workspace_path_refused", File: i + 1}, false, nil
		}
		if expect != nil && id != expect.Entries[i].Parent {
			p.Close()
			return nil, nil, nil, true, nil
		}
		if expect == nil {
			if op.Kind == "update" && pre.WriteImage == nil {
				p.Close()
				return nil, nil, &workspace.PatchRefusal{Code: "patch_target_missing", File: i + 1}, false, nil
			}
			if op.Kind == "add" && pre.WriteImage != nil {
				p.Close()
				return nil, nil, &workspace.PatchRefusal{Code: "patch_target_exists", File: i + 1}, false, nil
			}
		}
		entries = append(entries, patchEntry{path: op.Path, kind: op.Kind, parent: id, p: p, base: base, pre: pre, stamp: stamp, text: before})
		inputs = append(inputs, workspace.PatchEntryInput{Path: op.Path, Parent: id, Pre: pre, PreStamp: stamp, PreText: before})
	}
	return entries, inputs, nil, false, nil
}

// classifyPatchStates maps each replayed entry onto one of the three §7.5
// crash states by the journaled stamps and the recorded stage identity:
// still-pre (roll forward), applied-by-us (skip the rename), else conflict.
func classifyPatchStates(entries []patchEntry, record *patchRecord) bool {
	for i := range entries {
		e := &entries[i]
		row := record.files[i]
		if e.pre.WriteImage == nil {
			if e.kind != "add" {
				return false
			}
			e.state = "pre"
			continue
		}
		if row.preStamp != nil && *row.preStamp == e.stamp.String() && e.text == string(row.before) {
			e.state = "pre"
			continue
		}
		if e.pre.WriteImage != nil && *e.pre.WriteImage == e.post && row.applyStage != nil && *row.applyStage == e.stamp.Identity() {
			e.state, e.stageID = "applied", *row.applyStage
			continue
		}
		return false
	}
	return true
}

// rebuildPatchPosts re-derives the post bytes of every still-pre entry from
// the immutable child input (§7.5): re-run the matcher, require the rebuilt
// image's length and digest to equal the plan's post, else conflict.
func rebuildPatchPosts(ops []workspace.PatchOp, inputs []workspace.PatchEntryInput, entries []patchEntry) bool {
	for i := range entries {
		e := &entries[i]
		if e.state != "pre" {
			continue
		}
		if e.kind == "add" {
			content := ""
			for _, line := range ops[i].Add {
				content += line + "\n"
			}
			if len(content) != int(e.post.Length) || workspace.PatchDigest(content) != e.post.SHA256 {
				return false
			}
			e.postText = content
			continue
		}
		post, _, refusal := workspace.MatchEntry(ops[i], inputs[i])
		if refusal != nil || int64(len(post)) != e.post.Length || workspace.PatchDigest(post) != e.post.SHA256 {
			return false
		}
		e.postText = post
	}
	return true
}

func verifyPatchJournal(ctx context.Context, tx pgx.Tx, taskID int64, key string, plan workspace.PatchPlan, install, rootPath string) error {
	var disposition, scope, storedPath string
	var raw json.RawMessage
	err := tx.QueryRow(ctx, `SELECT p.disposition,p.install_scope,coalesce(p.root_path,''),i.args
		FROM arclet_core.intent i JOIN arclet_core.workspace_patch p USING (op_key)
		WHERE i.task_id=$1 AND i.op_key=$2`, taskID, key).Scan(&disposition, &scope, &storedPath, &raw)
	if err != nil {
		return err
	}
	if disposition != "pending" || scope != install || storedPath != rootPath || !equalWriteJSON(raw, mustJSON(plan)) {
		return ErrFenced
	}
	var bad int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM arclet_core.workspace_patch_file
		WHERE op_key=$1 AND (post_stamp IS NOT NULL OR idx < 1 OR idx > $2)`, key, len(plan.Entries)).Scan(&bad); err != nil {
		return err
	}
	if bad != 0 {
		return ErrFenced
	}
	return nil
}

func (l *Lease) patchFenceCommit(ctx context.Context, t *task, in toolInput, plan workspace.PatchPlan, taskID int64, key, install, rootPath string, already bool, apply func(context.Context, pgx.Tx) error) error {
	query, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return l.Commit(query, func(tx pgx.Tx) error {
		if err := l.workspacePatchFence(query, tx, t, in, plan, already); err != nil {
			return err
		}
		if err := verifyPatchJournal(query, tx, taskID, key, plan, install, rootPath); err != nil {
			return err
		}
		return apply(query, tx)
	})
}

// journalPatch is the §7.4 single commit: one Lease.Commit inserting the
// intent, the workspace_patch header, and the N file rows with pre-images.
// The single-file overlap predicate runs per entry as-is; the patch-aware
// extensions are S28b-2.
func (l *Lease) journalPatch(ctx context.Context, t *task, in toolInput, plan workspace.PatchPlan, entries []patchEntry, key, rootPath string) (overlap bool, err error) {
	query, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	install := ""
	if l.e.standing != nil {
		install = l.e.standing.scope
	}
	args := mustJSON(plan)
	err = l.Commit(query, func(tx pgx.Tx) error {
		if err := l.workspacePatchFence(query, tx, t, in, plan, false); err != nil {
			return err
		}
		for i := range entries {
			single := workspace.WritePlan{Format: workspace.PatchFormat, Scope: plan.Scope, Path: entries[i].path, Parent: entries[i].parent}
			ov, err := workspaceWriteOverlap(query, tx, t.id, single)
			if err != nil {
				return err
			}
			if ov {
				overlap = true
				return nil
			}
		}
		if install == "" {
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
		if scope != install {
			return ErrFenced
		}
		if err := pruneJournal(query, tx, install); err != nil {
			return err
		}
		room, err := journalRoom(query, tx, install, int64(1+len(entries)), patchPreBytes(entries))
		if err != nil {
			return err
		}
		if !room {
			return errJournalUnavailable
		}
		if err := insertWorkspaceIntent(query, tx, t.id, plan.Format, plan.Tool, plan.Version, args, key); err != nil {
			return err
		}
		if _, err := tx.Exec(query, `INSERT INTO arclet_core.workspace_patch (op_key,install_scope,root_scope,root_path,n_files)
			VALUES ($1,$2,$3,$4,$5)`, key, install, plan.Scope, rootPath, len(entries)); err != nil {
			return err
		}
		for i := range entries {
			if i == len(entries)-1 {
				continue // mutation: drop the last file row
			}
			e := &entries[i]
			absent := e.pre.WriteImage == nil
			var before []byte
			var mode, uid, gid *uint32
			var stamp *string
			if !absent {
				im := e.pre.WriteImage
				before = []byte(e.text)
				s := e.stamp.String()
				mode, uid, gid, stamp = &im.Mode, &im.UID, &im.GID, &s
			}
			if _, err := tx.Exec(query, `INSERT INTO arclet_core.workspace_patch_file
				(op_key,idx,path,kind,pre_absent,pre_bytes,pre_mode,pre_uid,pre_gid,pre_stamp,post_sha256)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
				key, e.idx, e.path, e.kind, absent, before, mode, uid, gid, stamp, e.post.SHA256); err != nil {
				return err
			}
		}
		return nil
	})
	return
}

func patchPreBytes(entries []patchEntry) int64 {
	var n int64
	for i := range entries {
		if entries[i].pre.WriteImage != nil {
			n += int64(len(entries[i].text))
		}
	}
	return n
}

// pruneJournal drops settled rows past the 30-day window from both journal
// shapes (§7.6: pruning drops the patch rows together). File rows go first:
// their FK has no cascade.
func pruneJournal(ctx context.Context, tx pgx.Tx, install string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM arclet_core.workspace_patch_file f
		USING arclet_core.workspace_patch p WHERE f.op_key=p.op_key AND p.install_scope=$1
		AND p.disposition IN ('applied','restored','abandoned')
		AND p.settled_at < clock_timestamp() - interval '30 days'`, install); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM arclet_core.workspace_patch WHERE install_scope=$1
		AND disposition IN ('applied','restored','abandoned')
		AND settled_at < clock_timestamp() - interval '30 days'`, install); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM arclet_core.workspace_undo WHERE install_scope=$1
		AND disposition IN ('applied','restored','abandoned')
		AND settled_at < clock_timestamp() - interval '30 days'`, install)
	return err
}

// journalRoom applies the 1024-row / 64 MiB install budget across BOTH
// journal shapes (§7.6: the patch tables count, 1 + N rows per patch). The
// single-file caller passes extraRows=1, whose boundary (existing+1 <= 1024)
// is exactly the historical existing < 1024.
func journalRoom(ctx context.Context, tx pgx.Tx, install string, extraRows, extraBytes int64) (bool, error) {
	var room bool
	err := tx.QueryRow(ctx, `SELECT
		  (SELECT count(*) FROM arclet_core.workspace_undo WHERE install_scope=$1)
		+ (SELECT count(*) FROM arclet_core.workspace_patch WHERE install_scope=$1)
		+ $2 <= 1024
		AND (SELECT coalesce(sum(octet_length(pre_bytes)),0) FROM arclet_core.workspace_undo WHERE install_scope=$1)
		  + (SELECT coalesce(sum(octet_length(f.pre_bytes)),0) FROM arclet_core.workspace_patch_file f
			JOIN arclet_core.workspace_patch p USING (op_key) WHERE p.install_scope=$1)
		  + $3::bigint <= 67108864`, install, extraRows, extraBytes).Scan(&room)
	return room, err
}

// applyWorkspacePatch is the §7.5 apply order: stage everything, record every
// stage identity in one durable update before any rename, one final fence,
// renames in idx order each re-checking its own pre-image, then re-snapshot,
// directory syncs, and one settlement transaction.
func (l *Lease) applyWorkspacePatch(ctx context.Context, t *task, in toolInput, w *workspaceWrites, plan workspace.PatchPlan, entries []patchEntry, key, install, rootPath string, readbackOnly bool, closeRoot func() error) (Outcome, error) {
	conflict := writeError("workspace_conflict", true)
	unconfirmed := writeError("workspace_effect_unconfirmed", true)
	already := true
	for i := range entries {
		if entries[i].state != "applied" {
			already = false
			break
		}
	}
	verify := func(apply func(context.Context, pgx.Tx) error) error {
		if apply == nil {
			apply = func(context.Context, pgx.Tx) error { return nil }
		}
		return l.patchFenceCommit(ctx, t, in, plan, t.id, key, install, rootPath, already || readbackOnly, apply)
	}
	if readbackOnly || already {
		// A replacement attempt may only verify, never start a fresh rename
		// without a live fence (§7.5 readback rule); an all-applied replay
		// re-verifies under one fence and settles without further renames.
		if err := verify(nil); err != nil {
			return Outcome{}, err
		}
		if readbackOnly && !already {
			return Done(json.RawMessage(interruptedResult)), nil
		}
	} else {
		for i := range entries {
			e := &entries[i]
			if e.state == "applied" {
				continue
			}
			stage, err := w.Stage(ctx, e.p, e.path, key, e.postText, e.post)
			if err != nil {
				return unconfirmed, nil
			}
			e.stage = &stage
			defer stage.Remove(e.p)
		}
		err := verify(func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL synchronous_commit = on`); err != nil {
				return err
			}
			for i := range entries {
				e := &entries[i]
				if e.state == "applied" {
					continue
				}
				tag, err := tx.Exec(ctx, `UPDATE arclet_core.workspace_patch_file SET apply_stage=$2
					WHERE op_key=$1 AND idx=$3`, key, e.stage.Identity(), e.idx)
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return ErrFenced
				}
				e.stageID = e.stage.Identity()
			}
			return nil
		})
		switch {
		case errors.Is(err, errWorkspaceDenied), errors.Is(err, errWorkspaceAsk):
			return unconfirmed, nil
		case err != nil:
			return Outcome{}, err
		}
		if !readbackOnly {
			if err := w.Event(ctx, "before_start", key); err != nil {
				return Outcome{}, err
			}
		}
		for i := range entries {
			e := &entries[i]
			if e.state == "applied" {
				continue
			}
			im, text, now, err := w.StampedSnapshot(ctx, e.p, e.base, false)
			if err != nil || !e.preNow(im, text, now) || !e.stage.Matches(e.p) || !entryParentCurrent(ctx, w, e) {
				return conflict, nil
			}
		}
		err = verify(func(ctx context.Context, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT idx,apply_stage FROM arclet_core.workspace_patch_file
				WHERE op_key=$1 ORDER BY idx`, key)
			if err != nil {
				return err
			}
			defer rows.Close()
			i := 0
			for rows.Next() {
				var idx int
				var stage *string
				if err := rows.Scan(&idx, &stage); err != nil {
					return err
				}
				if i >= len(entries) || idx != entries[i].idx || stage == nil || *stage != entries[i].stageID {
					return ErrFenced
				}
				i++
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if i != len(entries) {
				return ErrFenced
			}
			return nil
		})
		switch {
		case errors.Is(err, errWorkspaceDenied), errors.Is(err, errWorkspaceAsk):
			return unconfirmed, nil
		case err != nil:
			return Outcome{}, err
		}
		if !w.enabled() || ctx.Err() != nil || l.ctx.Err() != nil || l.draining.Load() {
			return unconfirmed, nil
		}
	}
	for i := range entries {
		e := &entries[i]
		if e.state == "applied" {
			continue
		}
		im, text, now, err := w.StampedSnapshot(ctx, e.p, e.base, false)
		if err != nil || !e.preNow(im, text, now) || !entryParentCurrent(ctx, w, e) {
			return conflict, nil
		}
		if err := e.stage.Rename(e.p, e.base); err != nil {
			return unconfirmed, nil
		}
		if err := w.Event(ctx, "renamed", key); err != nil {
			return Outcome{}, err
		}
		e.state = "applied"
	}
	var stamps []string
	for i := range entries {
		e := &entries[i]
		im, _, stamp, err := w.StampedSnapshot(ctx, e.p, e.base, true)
		if err != nil || im.WriteImage == nil || *im.WriteImage != e.post || stamp.Identity() != e.stageID || !entryParentCurrent(ctx, w, e) {
			return unconfirmed, nil
		}
		stamps = append(stamps, stamp.String())
	}
	if w.Event(ctx, "before_dirsync", key) != nil {
		return unconfirmed, nil
	}
	synced := map[[2]uint64]bool{}
	for i := range entries {
		if synced[entries[i].parent] {
			continue
		}
		synced[entries[i].parent] = true
		if entries[i].p.Sync() != nil {
			return unconfirmed, nil
		}
	}
	if readbackOnly && !already {
		// The readback never settles the journal: a real replay drive does.
		// Mirror of the single-file path: when every entry is ALREADY
		// applied (rollback-only readback), settle exactly as a drive would.
		return Done(json.RawMessage(`{"status":"written","files":` + fmt.Sprint(len(entries)) + `}`)), nil
	}
	closeRoot()
	written := Done(json.RawMessage(fmt.Sprintf(`{"status":"written","files":%d}`, len(entries))))
	err := l.settleWorkspaceWrite(ctx, t, in, written, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL synchronous_commit = on`); err != nil {
			return err
		}
		for i := range entries {
			tag, err := tx.Exec(ctx, `UPDATE arclet_core.workspace_patch_file SET post_stamp=$2
				WHERE op_key=$1 AND idx=$3 AND apply_stage=$4`, key, stamps[i], entries[i].idx, entries[i].stageID)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return ErrFenced
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE arclet_core.workspace_patch SET disposition='applied',settled_at=clock_timestamp()
			WHERE op_key=$1 AND disposition='pending'`, key)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrFenced
		}
		return err
	})
	return Outcome{kind: outNoop}, err
}

// workspacePatchFence is the patch arm of the lease fence: identical rows and
// order, with the patch argument decode and the auto-shaped phase checks.
func (l *Lease) workspacePatchFence(ctx context.Context, tx pgx.Tx, t *task, in toolInput, plan workspace.PatchPlan, alreadyApplied bool) error {
	return l.workspaceFenceCore(ctx, tx, t, in, plan.Format, plan.Scope, plan.Authority, "", func(rootArgs, childArgs string) bool {
		a, code, _ := workspace.DecodePatchArgs(rootArgs)
		b, childCode, _ := workspace.DecodePatchArgs(childArgs)
		return code == "" && childCode == "" && a == b
	}, alreadyApplied)
}

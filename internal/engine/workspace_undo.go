package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/workspace"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sys/unix"
)

const autoWriteFormat = "workspace-auto-write/v1"

var errJournalUnavailable = errors.New("workspace undo journal unavailable before intent")
var errUndoRefused = errors.New("workspace undo refused: missing, changed, superseded or unresolved operation")

type writeStamp struct {
	id           [2]uint64
	mtime, ctime unix.Timespec
}

func stampOf(st unix.Stat_t) writeStamp {
	return writeStamp{[2]uint64{uint64(st.Dev), uint64(st.Ino)}, st.Mtim, st.Ctim}
}

func fileWriteStamp(f *os.File) (writeStamp, error) {
	var st unix.Stat_t
	err := unix.Fstat(int(f.Fd()), &st)
	return stampOf(st), err
}

func writeIdentity(id [2]uint64) string { return fmt.Sprintf("%d:%d", id[0], id[1]) }

func (s writeStamp) String() string {
	return fmt.Sprintf("%s:%d:%d:%d:%d", writeIdentity(s.id), s.mtime.Sec, s.mtime.Nsec, s.ctime.Sec, s.ctime.Nsec)
}

func (w *workspaceWrites) lock() (*os.File, error) {
	f, err := openWriteAt(int(w.root.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	// ponytail: one writer per workspace; narrow only if contention warrants it.
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (w *workspaceWrites) sameParent(ctx context.Context, plan workspace.WritePlan) bool {
	p, id, err := w.parent(ctx, plan.Path)
	if p != nil {
		p.Close()
	}
	return err == nil && id == plan.Parent
}

func insertWorkspaceIntent(ctx context.Context, tx pgx.Tx, id int64, plan workspace.WritePlan, args json.RawMessage, key string) error {
	_, err := tx.Exec(ctx, `INSERT INTO arclet_core.intent(task_id,tool,tool_version,replay,args,op_key,workspace_order)
        VALUES ($1,$2,$3,'unsafe',$4,$5,nextval('arclet_core.workspace_write_order'))`, id, plan.Tool, plan.Version, args, key)
	return err
}

// Keep the v1 overlap guard for both automatic writes and approvals.
func workspaceWriteOverlap(ctx context.Context, q contextQuery, id int64, scope, target string) (found bool, err error) {
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.intent i JOIN arclet_core.task t ON t.id=i.task_id
        WHERE t.id<>$1 AND i.tool IN ('write_file','edit_file')
        AND i.args#>>'{plan,format}'=$3 AND i.args#>>'{plan,scope}'=$2
        AND (t.state NOT IN ('done','faulted') OR (lower(i.args#>>'{plan,path}')=lower($4)
            AND t.result IS DISTINCT FROM '{"status":"written"}'::jsonb)))`,
		id, scope, workspace.WriteFormat, target).Scan(&found)
	return
}

// ponytail: unresolved writes block the root, including filesystem aliases;
// narrow to canonical per-target identity only if contention warrants it.
func unresolvedWorkspaceUndo(ctx context.Context, q contextQuery, key, scope string) (found bool, err error) {
	// With no prior automatic intent in this scope, approval can proceed even
	// when the journal is unavailable. Otherwise fail closed on lookup error.
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.intent WHERE args->>'format'=$1
        AND args->>'scope'=$2 AND op_key<>$3)`, autoWriteFormat, scope, key).Scan(&found)
	if err != nil || !found {
		return
	}
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.workspace_undo
        WHERE root_scope=$1 AND op_key<>$2 AND disposition IN ('pending','restoring'))`, scope, key).Scan(&found)
	return
}

type undoRecord struct {
	key, tool                                     string
	version                                       int
	order                                         *int64
	raw                                           json.RawMessage
	install, scope, path, disposition, postHash   string
	absent                                        bool
	before                                        []byte
	mode                                          *uint32
	uid, gid                                      *uint32
	preStamp, applyStage, postStamp, restoreStage *string
}

func newUndoRecord(key string, e *Engine, plan workspace.WritePlan, before string, stamp writeStamp) undoRecord {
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
	err = q.QueryRow(ctx, `SELECT install_scope,root_scope,path,disposition,post_sha256,pre_absent,pre_bytes,pre_mode,pre_uid,pre_gid,
        pre_stamp,apply_stage,post_stamp,restore_stage FROM arclet_core.workspace_undo WHERE op_key=$1`, u.key).
		Scan(&u.install, &u.scope, &u.path, &u.disposition, &u.postHash, &u.absent, &u.before, &u.mode, &u.uid, &u.gid,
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
		if err := l.workspaceFence(query, tx, t, in, plan); err != nil {
			return err
		}
		if overlap, err = workspaceWriteOverlap(query, tx, t.id, u.scope, u.path); err != nil || overlap {
			return err
		}
		if u.install == "" {
			return errJournalUnavailable
		}
		if overlap, err = unresolvedWorkspaceUndo(query, tx, u.key, u.scope); err != nil {
			return errJournalUnavailable
		} else if overlap {
			return nil
		}
		if _, err := tx.Exec(query, `SET LOCAL synchronous_commit = on`); err != nil {
			return errJournalUnavailable
		}
		// Standing memory supplies the existing immutable-at-runtime install
		// binding; serialize per-install budgets even across distinct roots.
		var scope string
		if err := tx.QueryRow(query, `SELECT encode(scope,'hex') FROM arclet_core.standing_memory WHERE singleton FOR NO KEY UPDATE`).Scan(&scope); err != nil {
			return errJournalUnavailable
		}
		if scope != u.install {
			return ErrFenced
		}
		if _, err := tx.Exec(query, `DELETE FROM arclet_core.workspace_undo WHERE install_scope=$1
            AND disposition IN ('applied','restored') AND settled_at < clock_timestamp() - interval '30 days'`, u.install); err != nil {
			return errJournalUnavailable
		}
		var room bool
		if err := tx.QueryRow(query, `SELECT count(*) < 1024 AND coalesce(sum(octet_length(pre_bytes)),0)+$2::bigint <= 67108864
            FROM arclet_core.workspace_undo WHERE install_scope=$1`, u.install, len(u.before)).Scan(&room); err != nil || !room {
			return errJournalUnavailable
		}
		if err := insertWorkspaceIntent(query, tx, t.id, plan, mustJSON(plan), u.key); err != nil {
			return errJournalUnavailable
		}
		_, err := tx.Exec(query, `INSERT INTO arclet_core.workspace_undo
            (op_key,install_scope,root_scope,path,pre_absent,pre_bytes,pre_mode,pre_uid,pre_gid,pre_stamp,post_sha256)
            VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, u.key, u.install, u.scope, u.path, u.absent, u.before, u.mode, u.uid, u.gid, u.preStamp, u.postHash)
		if err != nil {
			return errJournalUnavailable
		}
		// Once this callback succeeds, an error from Commit is never a
		// fallback signal. A later attempt reads the immutable intent first.
		return nil
	})
	return
}

func (l *Lease) applyAutoWrite(ctx context.Context, t *task, in toolInput, w *workspaceWrites, p *os.File,
	plan workspace.WritePlan, u undoRecord, a workspace.WriteArgs, current workspace.WritePre, text string, stamp writeStamp) (Outcome, error) {
	conflict := writeError("workspace_conflict", true)
	unconfirmed := writeError("workspace_effect_unconfirmed", true)
	if l.e.standing == nil || u.install != l.e.standing.scope || u.disposition != "pending" {
		return conflict, nil
	}
	leaf := path.Base(plan.Path)
	// A post-image is evidence of our rename only if it has the recorded
	// stage identity. Equal bytes in a third inode cannot settle this intent.
	already := current.WriteImage != nil && *current.WriteImage == plan.Post && u.applyStage != nil && *u.applyStage == writeIdentity(stamp.id)
	preMatches := func(im workspace.WritePre, bytes string, stamp writeStamp) bool {
		return reflect.DeepEqual(im, plan.Pre) && (u.absent || (u.preStamp != nil && *u.preStamp == stamp.String() && bytes == string(u.before)))
	}
	if !already && !preMatches(current, text, stamp) {
		return conflict, nil
	}
	fence := func(recordStage *string) error {
		query, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return l.Commit(query, func(tx pgx.Tx) error {
			if err := l.workspaceFence(query, tx, t, in, plan); err != nil {
				return err
			}
			var current bool
			err := tx.QueryRow(query, `SELECT EXISTS (SELECT 1 FROM arclet_core.intent i JOIN arclet_core.workspace_undo u USING (op_key)
                WHERE i.task_id=$1 AND i.op_key=$2 AND i.args=$3::jsonb AND u.install_scope=$4 AND u.disposition='pending'
                AND u.apply_stage IS NOT DISTINCT FROM $5)`, t.id, u.key, mustJSON(plan), u.install, u.applyStage).Scan(&current)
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
	if !already {
		post, code := a.Output(in.Tool, current, text)
		if code != "" || int64(len(post)) != plan.Post.Length || callDigest(post) != plan.Post.SHA256 {
			return conflict, nil
		}
		stage, err := w.stage(ctx, p, plan.Path, u.key, post, plan.Post)
		if err != nil {
			return unconfirmed, nil
		}
		defer stage.remove(p)
		stageID := writeIdentity(stage.id)
		if err := fence(&stageID); err != nil {
			return Outcome{}, err
		}
		u.applyStage = &stageID
		if err := w.event(ctx, "before_start", u.key); err != nil {
			return Outcome{}, err
		}
		im, bytes, now, err := w.stampedSnapshot(ctx, p, leaf, false)
		if err != nil || !w.sameParent(ctx, plan) || !preMatches(im, bytes, now) || !stage.matches(p) {
			return conflict, nil
		}
		if err := fence(nil); err != nil {
			return Outcome{}, err
		}
		if !w.enabled() || ctx.Err() != nil || l.ctx.Err() != nil || l.draining.Load() {
			return unconfirmed, nil
		}
		if err := unix.Renameat(int(p.Fd()), stage.name, int(p.Fd()), leaf); err != nil {
			return unconfirmed, nil
		}
		stage.name = ""
		if err := w.event(ctx, "renamed", u.key); err != nil {
			return Outcome{}, err
		}
	} else if err := fence(nil); err != nil {
		return Outcome{}, err
	}
	final, _, stamp, err := w.stampedSnapshot(ctx, p, leaf, true)
	if err != nil || !w.sameParent(ctx, plan) || final.WriteImage == nil || *final.WriteImage != plan.Post ||
		*u.applyStage != writeIdentity(stamp.id) {
		return unconfirmed, nil
	}
	if err := w.event(ctx, "before_dirsync", u.key); err != nil {
		return Outcome{}, err
	}
	if p.Sync() != nil {
		return unconfirmed, nil
	}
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
// and registered the same scoped workspace used at gateway startup.
func (e *Engine) UndoWorkspaceWrite(ctx context.Context, home, key string, taskID int64) error {
	w := e.Tools["write_file"].write
	if w == nil || !w.enabled() {
		return errUndoRefused
	}
	lock, err := w.lock()
	if err != nil {
		return errors.New("workspace undo cannot acquire workspace lock")
	}
	defer lock.Close()
	install, err := standingMemoryScope(home)
	if err != nil {
		return errUndoRefused
	}
	if _, _, err := readStandingMemory(ctx, e.Pool, install, ""); err != nil {
		return errUndoRefused
	}
	u, err := readAutoIntent(ctx, e.Pool, taskID)
	if err != nil || u.key != key || u.install != install || u.scope != w.scope || (u.disposition != "applied" && u.disposition != "restoring") {
		return errUndoRefused
	}
	plan, ok := u.plan()
	if !ok {
		return errUndoRefused
	}
	var superseded bool
	err = e.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.intent i WHERE i.workspace_order>$1
        AND coalesce(i.args#>>'{plan,scope}',i.args->>'scope')=$2
        AND lower(coalesce(i.args#>>'{plan,path}',i.args->>'path'))=lower($3))`, u.order, u.scope, u.path).Scan(&superseded)
	if err != nil || superseded {
		return errUndoRefused
	}
	if overlap, err := workspaceWriteOverlap(ctx, e.Pool, taskID, u.scope, u.path); err != nil || overlap {
		return errUndoRefused
	}
	if overlap, err := unresolvedWorkspaceUndo(ctx, e.Pool, key, u.scope); err != nil || overlap {
		return errUndoRefused
	}
	p, id, err := w.parent(ctx, plan.Path)
	if err != nil {
		return errUndoRefused
	}
	defer p.Close()
	if id != plan.Parent {
		return errUndoRefused
	}
	return e.restoreWorkspaceWrite(ctx, w, p, plan, u)
}

func (e *Engine) restoreWorkspaceWrite(ctx context.Context, w *workspaceWrites, p *os.File, plan workspace.WritePlan, u undoRecord) error {
	leaf := path.Base(plan.Path)
	matchesPost := func(im workspace.WritePre, stamp writeStamp) bool {
		return im.WriteImage != nil && *im.WriteImage == plan.Post && u.postStamp != nil && *u.postStamp == stamp.String()
	}
	matchesRestore := func(im workspace.WritePre, text string, stamp writeStamp) bool {
		if u.absent {
			return im.WriteImage == nil
		}
		return reflect.DeepEqual(im, plan.Pre) && text == string(u.before) &&
			u.restoreStage != nil && *u.restoreStage == writeIdentity(stamp.id)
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
	im, text, stamp, err := w.stampedSnapshot(ctx, p, leaf, false)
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
		var stage writeStage
		if !u.absent {
			stage, err = w.stage(ctx, p, plan.Path, u.key, string(u.before), *plan.Pre.WriteImage)
			if err != nil {
				return errors.New("workspace undo could not stage the pre-image")
			}
			defer stage.remove(p)
			stageID := writeIdentity(stage.id)
			if err := durable("restoring", &stageID); err != nil {
				return err
			}
		}
		current, _, now, err := w.stampedSnapshot(ctx, p, leaf, false)
		if err != nil || !matchesPost(current, now) || !w.sameParent(ctx, plan) || !w.enabled() || ctx.Err() != nil {
			return errUndoRefused
		}
		if u.absent {
			err = unix.Unlinkat(int(p.Fd()), leaf, 0)
		} else if stage.matches(p) {
			err = unix.Renameat(int(p.Fd()), stage.name, int(p.Fd()), leaf)
			if err == nil {
				stage.name = ""
			}
		} else {
			return errUndoRefused
		}
		if err != nil {
			return errors.New("workspace undo filesystem effect unconfirmed; retry with the same operation key")
		}
	}
	im, text, stamp, err = w.stampedSnapshot(ctx, p, leaf, true)
	if err != nil || !matchesRestore(im, text, stamp) || !w.sameParent(ctx, plan) || p.Sync() != nil {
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
func (e *Engine) ReadToolCards(ctx context.Context, tx pgx.Tx, session, request string, root int64, diffs bool) ([]ToolCard, error) {
	const limit = MaxToolSteps * maxStepCalls
	rows, err := tx.Query(ctx, `SELECT c.id, c.state, coalesce(a.state,''), c.input, c.result
		FROM arclet_core.submission s JOIN arclet_core.task c ON c.parent_id=s.task_id AND c.session_id=s.session_id
		LEFT JOIN LATERAL (SELECT state FROM arclet_core.attempt WHERE task_id=c.id ORDER BY attempt_no DESC LIMIT 1) a ON true
		WHERE s.session_id=$1 AND s.request_id=$2 AND s.task_id=$3 AND c.kind='tool'
		ORDER BY c.id LIMIT $4`, session, request, root, limit+1)
	if err != nil {
		return nil, err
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
		return nil, err
	}
	if len(children) > limit {
		return nil, errors.New("tool card child limit exceeded")
	}
	var cards []ToolCard
	for _, c := range children {
		var in toolInput
		if json.Unmarshal(c.input, &in) != nil {
			continue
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
		tool, _, mcp := e.registeredTool(in.Tool)
		if !mcp && tool.Scope != "" && in.Authority != "" && in.Authority == tool.authority() {
			if in.Tool == "read_file" {
				if loc, ok := toolCardReadLocation(in.Args); ok {
					card.Locations = append(card.Locations, loc)
				}
			} else if args, code := workspace.DecodeWriteArgs(in.Tool, string(in.Args)); code == "" && toolCardSafePath(args.Path) {
				loc := ToolCardLocation{Path: args.Path}
				if card.Status == "completed" && result == "written" {
					card.Diff, loc.Line, err = e.toolCardEdit(ctx, tx, session, c.id, in, tool, args, diffs)
					if err != nil {
						return nil, err
					}
				}
				card.Locations = append(card.Locations, loc)
			}
		}
		cards = append(cards, card)
	}
	return cards, nil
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

func (e *Engine) toolCardEdit(ctx context.Context, tx pgx.Tx, session string, child int64, in toolInput, tool Tool, args workspace.WriteArgs, diffs bool) (*ToolCardDiff, int64, error) {
	if tool.write == nil || e.standing == nil {
		return nil, 0, nil
	}
	// An expired settled row may still be present until the next write prunes
	// it. Apply the journal's retention window here without mutating it.
	var retained bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM arclet_core.intent i
		JOIN arclet_core.workspace_undo u USING (op_key)
		WHERE i.task_id=$1 AND u.install_scope=$2 AND u.root_scope=$3
		AND (u.disposition='restoring' OR (u.disposition IN ('applied','restored')
			AND u.settled_at >= transaction_timestamp() - interval '30 days')))`, child, e.standing.scope, tool.write.scope).Scan(&retained)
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
	if u.key != fmt.Sprintf("%s:%d", session, child) || u.install != e.standing.scope || u.scope != tool.write.scope ||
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
var toolCardCredential = regexp.MustCompile(`(?im)-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(?:sk-(?:proj-)?[a-z0-9_-]{16,}|gh[pousr]_[a-z0-9]{16,}|github_pat_[a-z0-9_]{16,}|xox[baprs]-[a-z0-9-]{12,}|(?:AKIA|ASIA)[A-Z0-9]{16})\b|\bbearer[ 	]+\S+|\b(?:api[_-]?key|access[_-]?token|client[_-]?secret|password|secret|token)["']?[ 	]*[:=][ 	]*\S+|://[^/\s:@]+:[^/\s@]+@`)

func toolCardSafeText(s string) bool {
	return len(s) <= 4<<10 && utf8.ValidString(s) && !toolCardCredential.MatchString(s) &&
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

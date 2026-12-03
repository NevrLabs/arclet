package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sys/unix"

	"github.com/NevrLabs/arclet/internal/reviewtext"
	"github.com/NevrLabs/arclet/internal/strictjson"
	"github.com/NevrLabs/arclet/internal/workspace"
)

type workspaceWrites struct {
	root       *os.File
	dir, scope string
	dev        uint64
	mount      string
	key        os.FileInfo
	enabled    func() bool
	observe    func(context.Context, string, string) error
}

// RegisterWorkspaceWrites pins the Arclet-local directory before starting workers.
// The operator must qualify the local filesystem and exclude non-Arclet writers.
func (e *Engine) RegisterWorkspaceWrites(root string, enabled func() bool, observe func(context.Context, string, string) error) (func() error, error) {
	refused := errors.New("cannot pin writable ARCLET_WORKSPACE")
	if !filepath.IsAbs(root) || enabled == nil || (runtime.GOOS != "linux" && runtime.GOOS != "darwin") {
		return nil, refused
	}
	dir, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, refused
	}
	for _, name := range []string{filepath.Clean(root), dir} {
		for part := range strings.SplitSeq(name, string(filepath.Separator)) {
			if strings.EqualFold(part, ".git") {
				return nil, refused
			}
		}
	}
	f, err := openWriteAt(unix.AT_FDCWD, dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, refused
	}
	info, err := f.Stat()
	current, statErr := os.Stat(dir)
	host, hostErr := os.Hostname()
	if err != nil || statErr != nil || !os.SameFile(info, current) || hostErr != nil || host == "" {
		f.Close()
		return nil, refused
	}
	st := info.Sys().(*syscall.Stat_t)
	scope := e.Workspace.Scope
	rootScope := fmt.Sprintf("%q:%d:%d", host, st.Dev, st.Ino)
	if !os.SameFile(e.Workspace.Root, info) || (scope != rootScope && !strings.HasPrefix(scope, rootScope+":")) {
		f.Close()
		return nil, refused
	}
	if e.Tools == nil {
		e.Tools = make(map[string]Tool)
	}
	_, hasWrite := e.Tools["write_file"]
	_, hasEdit := e.Tools["edit_file"]
	if hasWrite || hasEdit {
		f.Close()
		return nil, errors.New("workspace write tools already registered")
	}
	mount, err := writeMount(f)
	if err != nil {
		f.Close()
		return nil, refused
	}
	w := &workspaceWrites{root: f, dir: dir, scope: scope, dev: uint64(st.Dev), mount: mount,
		key: e.Workspace.Key, enabled: enabled, observe: observe}
	// These descriptions are part of the persisted v1 offer hash.
	e.Tools["write_file"] = Tool{Version: 1, Replay: "unsafe", Scope: scope, write: w,
		Description: "Create or replace a workspace text file after review and one-time approval.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"],"additionalProperties":false}`)}
	e.Tools["edit_file"] = Tool{Version: 1, Replay: "unsafe", Scope: scope, write: w,
		Description: "Replace exactly one occurrence of old_string in a workspace text file after review and one-time approval.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"old_string":{"type":"string"},"new_string":{"type":"string"}},"required":["path","old_string","new_string"],"additionalProperties":false}`)}
	return f.Close, nil
}

func (w *workspaceWrites) event(ctx context.Context, name, value string) error {
	if w.observe != nil {
		return w.observe(ctx, name, value)
	}
	return nil
}

// Shared with engine approvals, definitions, and tool cards.
func unsafeReviewRune(r rune) bool { return reviewtext.UnsafeRune(r) }

func escapeReview(text string, limit int) (string, bool) { return reviewtext.Escape(text, limit) }

func equalWriteJSON(a, b []byte) bool { return strictjson.Equal(a, b) }

func openWriteAt(dir int, name string, flags int, mode uint32) (*os.File, error) {
	fd, err := unix.Openat(dir, name, flags|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY, mode)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func writeDirID(f *os.File) ([2]uint64, error) {
	var st unix.Stat_t
	err := unix.Fstat(int(f.Fd()), &st)
	return [2]uint64{uint64(st.Dev), uint64(st.Ino)}, err
}

// Device IDs alone miss bind mounts on Linux. Require an actual mount ID there.
func writeMount(f *os.File) (string, error) {
	if runtime.GOOS != "linux" {
		return "", nil
	}
	info, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", f.Fd()))
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(info), "\n") {
		if id, ok := strings.CutPrefix(line, "mnt_id:\t"); ok && id != "" {
			return id, nil
		}
	}
	return "", unix.ENOTSUP
}

func (w *workspaceWrites) parent(ctx context.Context, target string) (*os.File, [2]uint64, error) {
	pinned, err := w.root.Stat()
	current, currentErr := os.Lstat(w.dir)
	if err != nil || currentErr != nil || !os.SameFile(pinned, current) {
		return nil, [2]uint64{}, unix.ESTALE
	}
	p, err := openWriteAt(int(w.root.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, [2]uint64{}, err
	}
	for _, part := range strings.Split(path.Dir(target), "/") {
		if part == "." {
			break
		}
		if ctx.Err() != nil {
			p.Close()
			return nil, [2]uint64{}, context.Cause(ctx)
		}
		next, err := openWriteAt(int(p.Fd()), part, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if err != nil {
			p.Close()
			return nil, [2]uint64{}, err
		}
		id, err := writeDirID(next)
		protected := gitEntry(p, id)
		p.Close()
		mount, mountErr := writeMount(next)
		if err != nil || protected || mountErr != nil || mount != w.mount || id[0] != w.dev {
			next.Close()
			return nil, [2]uint64{}, unix.EXDEV
		}
		p = next
	}
	id, err := writeDirID(p)
	if err != nil {
		p.Close()
		return nil, id, err
	}
	return p, id, nil
}

// Also reject filesystem-equivalent aliases (e.g. on a case-insensitive volume).
func gitEntry(parent *os.File, id [2]uint64) bool {
	var st unix.Stat_t
	err := unix.Fstatat(int(parent.Fd()), ".git", &st, unix.AT_SYMLINK_NOFOLLOW)
	if err != nil {
		return !errors.Is(err, unix.ENOENT)
	}
	return id == stampOf(st).id
}

// Reject access metadata rather than silently dropping it on replacement.
func plainWriteMetadata(fd int) bool {
	if n, err := unix.Flistxattr(fd, nil); err != nil || n != 0 {
		return false
	}
	if runtime.GOOS != "darwin" {
		return true
	} // Linux ACLs are xattrs.
	// Darwin ACLs and file flags are separate from xattrs. fgetattrlist:
	// bitmapcount=5, common=FLAGS|EXTENDED_SECURITY; output is length, flags,
	// and an attrreference (offset, length). An empty reference means no ACL.
	attrs := [6]uint32{5, 0x00040000 | 0x00400000}
	var out [4]uint32
	const fgetattrlist, reportFullSize = 228, 4
	_, _, errno := syscall.Syscall6(fgetattrlist, uintptr(fd), uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&out)), unsafe.Sizeof(out), reportFullSize, 0)
	return errno == 0 && out[0] >= uint32(unsafe.Sizeof(out)) && out[1] == 0 && out[3] == 0
}

func workspaceImage(f *os.File, w *workspaceWrites) (workspace.WriteImage, error) {
	var st unix.Stat_t
	fd := int(f.Fd())
	if err := unix.Fstat(fd, &st); err != nil {
		return workspace.WriteImage{}, err
	}
	mount, err := writeMount(f)
	if err != nil || mount != w.mount || uint64(st.Dev) != w.dev || st.Nlink != 1 ||
		uint32(st.Mode)&^uint32(0777) != unix.S_IFREG || st.Uid != uint32(os.Geteuid()) || !plainWriteMetadata(fd) {
		return workspace.WriteImage{}, unix.EPERM
	}
	if w.key != nil {
		fi, err := f.Stat()
		if err != nil || os.SameFile(w.key, fi) {
			return workspace.WriteImage{}, unix.EPERM
		}
	}
	if st.Size < 0 || st.Size > workspace.WriteReviewPreLimit {
		return workspace.WriteImage{}, errWriteSize
	}
	return workspace.WriteImage{Length: st.Size, Mode: uint32(st.Mode) & 0777, UID: st.Uid, GID: st.Gid}, nil
}

var errWriteSize = errors.New(workspace.WriteSizeCode)

func (w *workspaceWrites) snapshot(ctx context.Context, p *os.File, leaf string, syncFile bool) (workspace.WritePre, string, error) {
	pre, text, _, err := w.stampedSnapshot(ctx, p, leaf, syncFile)
	return pre, text, err
}

func (w *workspaceWrites) stampedSnapshot(ctx context.Context, p *os.File, leaf string, syncFile bool) (workspace.WritePre, string, writeStamp, error) {
	if ctx.Err() != nil {
		return workspace.WritePre{}, "", writeStamp{}, context.Cause(ctx)
	}
	var st unix.Stat_t
	err := unix.Fstatat(int(p.Fd()), leaf, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return workspace.WritePre{}, "", writeStamp{}, nil
	}
	if err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || uint64(st.Dev) != w.dev || gitEntry(p, stampOf(st).id) {
		return workspace.WritePre{}, "", writeStamp{}, unix.EPERM
	}
	f, err := openWriteAt(int(p.Fd()), leaf, unix.O_RDONLY, 0)
	if err != nil {
		return workspace.WritePre{}, "", writeStamp{}, err
	}
	defer f.Close()
	im, err := workspaceImage(f, w)
	if err != nil {
		return workspace.WritePre{}, "", writeStamp{}, err
	}
	if opened, err := fileWriteStamp(f); err != nil || opened != stampOf(st) {
		return workspace.WritePre{}, "", writeStamp{}, unix.ESTALE
	}
	buf := make([]byte, int(im.Length))
	if _, err := io.ReadFull(f, buf); err != nil {
		return workspace.WritePre{}, "", writeStamp{}, err
	}
	var extra [1]byte
	if n, err := f.Read(extra[:]); n != 0 || err != io.EOF {
		return workspace.WritePre{}, "", writeStamp{}, unix.EIO
	}
	if !utf8.Valid(buf) || bytes.IndexByte(buf, 0) >= 0 {
		return workspace.WritePre{}, "", writeStamp{}, unix.EINVAL
	}
	if ctx.Err() != nil {
		return workspace.WritePre{}, "", writeStamp{}, context.Cause(ctx)
	}
	if syncFile {
		if err := f.Sync(); err != nil {
			return workspace.WritePre{}, "", writeStamp{}, err
		}
	}
	text := string(buf)
	im.SHA256 = callDigest(text)
	if current, err := fileWriteStamp(f); err != nil || current != stampOf(st) {
		return workspace.WritePre{}, "", writeStamp{}, unix.ESTALE
	}
	return workspace.WritePre{WriteImage: &im}, text, stampOf(st), nil
}

func (l *Lease) prepareWorkspaceWrite(ctx context.Context, t *task, in toolInput, tool Tool) (Outcome, error) {
	if t.parent == nil {
		return writeError("workspace_write_requires_turn", false), nil
	}
	w := tool.write
	if w == nil || !w.enabled() || in.Authority == "" || in.Authority != tool.authority() {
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
	if err := w.event(ctx, "before_lock", key); err != nil {
		return Outcome{}, err
	}
	lock, err := w.lock()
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
			plan.Tool != in.Tool || plan.Authority != in.Authority || !reflect.DeepEqual(a.Fingerprints(in.Tool), plan.Args) {
			return writeError("workspace_effect_unconfirmed", true), nil
		}
	}
	p, id, err := w.parent(ctx, a.Path)
	if err != nil {
		if replay {
			return conflict, nil
		}
		return writeError("workspace_path_refused", false), nil
	}
	defer p.Close()
	pre, before, stamp, err := w.stampedSnapshot(ctx, p, path.Base(a.Path), false)
	if replay {
		if err != nil || id != plan.Parent {
			return conflict, nil
		}
		return l.applyAutoWrite(ctx, t, in, w, p, plan, stored, a, pre, before, stamp)
	}
	if errors.Is(err, errWriteSize) {
		return writeError(errWriteSize.Error(), false), nil
	}
	if err != nil {
		return writeError("workspace_path_refused", false), nil
	}
	post, code := a.Output(in.Tool, pre, before)
	if code != "" {
		return writeError(code, false), nil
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
	if len(before) <= workspace.WriteLimit {
		stored = newUndoRecord(key, l.e, plan, before, stamp)
		overlap, err := l.journalWrite(ctx, t, in, plan, stored)
		switch {
		case err == nil && overlap:
			return writeError("workspace_write_in_progress", false), nil
		case err == nil:
			if err := w.event(ctx, "intent_ack", key); err != nil {
				return Outcome{}, err
			}
			return l.applyAutoWrite(ctx, t, in, w, p, plan, stored, a, pre, before, stamp)
		case !errors.Is(err, errJournalUnavailable) || ctx.Err() != nil:
			return Outcome{}, err
		}
	}
	return workspaceWriteReview(plan, before, post), nil
}

func workspaceWriteReview(plan workspace.WritePlan, before, post string) Outcome {
	plan, r := workspace.ReviewWrite(plan, before, post)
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
func (l *Lease) workspaceFence(ctx context.Context, tx pgx.Tx, t *task, in toolInput, plan workspace.WritePlan) error {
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
	args, code := workspace.DecodeWriteArgs(in.Tool, call.Function.Arguments)
	childArgs, childCode := workspace.DecodeWriteArgs(in.Tool, string(in.Args))
	if call.Function.Name != in.Tool || callDigest(call.ID) != in.Call || code != "" || childCode != "" || args != childArgs {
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
		t.id, l.Session, *t.parent, t.phase, t.input, t.attempt, l.e.Runtime, l.Gen, plan.Format == workspace.WriteFormat).Scan(&cp, &bind, &deadline, &current); err != nil {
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
	tool, known, _ := l.e.registeredTool(in.Tool)
	if !known || tool.write == nil || !tool.write.enabled() || tool.authority() != plan.Authority || l.draining.Load() {
		return ErrFenced
	}
	if plan.Format == autoWriteFormat {
		if t.phase != 0 || bind != nil || deadline != nil || string(cp) != "null" || string(t.cp) != "null" {
			return ErrFenced
		}
		return nil
	}
	if plan.Format != workspace.WriteFormat || !equalWriteJSON(cp, t.cp) || bind == nil || *bind != plan.Bind() {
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

func (l *Lease) resumeWorkspaceWrite(ctx context.Context, t *task, in toolInput) error {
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
	tool, known, _ := l.e.registeredTool(in.Tool)
	if !known || tool.write == nil || !tool.write.enabled() {
		return finish(unconfirmed)
	}
	w := tool.write
	a, code := workspace.DecodeWriteArgs(in.Tool, string(in.Args))
	if code != "" || in.Tool != plan.Tool || in.Authority != plan.Authority || tool.authority() != plan.Authority ||
		w.scope != plan.Scope || a.Path != plan.Path || !reflect.DeepEqual(a.Fingerprints(in.Tool), plan.Args) {
		return finish(badPlan)
	}
	key := fmt.Sprintf("%s:%d", l.Session, t.id)
	intent := mustJSON(workspaceIntent{plan, t.phase, *t.waitBind})
	if replay && (storedTool != plan.Tool || version != plan.Version || storedReplay != "unsafe" || storedKey != key || !equalWriteJSON(stored, intent)) {
		return finish(unconfirmed)
	}
	if err := w.event(ctx, "before_lock", key); err != nil {
		return err
	}
	lock, err := w.lock()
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
	p, id, err := w.parent(ctx, a.Path)
	if err != nil || id != plan.Parent {
		if p != nil {
			p.Close()
		}
		return finish(mismatch)
	}
	defer p.Close()
	leaf := path.Base(a.Path)
	pre, before, err := w.snapshot(ctx, p, leaf, false)
	if err != nil {
		if replay && !errors.Is(err, unix.EPERM) && !errors.Is(err, unix.EINVAL) && !errors.Is(err, errWriteSize) {
			return finish(unconfirmed)
		}
		return finish(mismatch)
	}
	already := replay && pre.WriteImage != nil && *pre.WriteImage == plan.Post
	if !already && !reflect.DeepEqual(pre, plan.Pre) {
		return finish(mismatch)
	}
	var post string
	if !already {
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
			if err := l.workspaceFence(query, tx, t, in, plan); err != nil {
				return err
			}
			var found bool
			if insert {
				overlap, err := workspaceWriteOverlap(query, tx, t.id, w.scope, plan.Path)
				if err != nil {
					return err
				}
				if !overlap {
					overlap, err = unresolvedWorkspaceUndo(query, tx, key, w.scope)
					if err != nil {
						return err
					}
				}
				if overlap {
					reason = "workspace_write_in_progress"
					return nil
				}
				return insertWorkspaceIntent(query, tx, t.id, plan, intent, key)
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
		if err != nil {
			return err
		}
		if reason != "" {
			return finish(writeError(reason, false))
		}
		if err := w.event(ctx, "intent_ack", key); err != nil {
			return err
		}
	}
	start := func() error {
		if err := w.event(ctx, "before_start", key); err != nil {
			return err
		}
		_, err := fence(false)
		if err != nil {
			return err
		}
		return context.Cause(ctx)
	}
	verifyDir := func() bool {
		current, got, err := w.parent(ctx, a.Path)
		if current != nil {
			current.Close()
		}
		return err == nil && got == plan.Parent
	}
	if already {
		if err := start(); err != nil {
			return err
		}
	} else {
		stage, err := w.stage(ctx, p, a.Path, key, post, plan.Post)
		if err != nil {
			return finish(unconfirmed)
		}
		defer stage.remove(p)
		if !verifyDir() {
			return finish(mismatch)
		}
		current, _, err := w.snapshot(ctx, p, leaf, false)
		if err != nil || !reflect.DeepEqual(current, plan.Pre) {
			return finish(mismatch)
		}
		if !stage.matches(p) {
			return finish(unconfirmed)
		}
		if err := start(); err != nil {
			return err
		}
		if !w.enabled() {
			return finish(unconfirmed)
		}
		if err := unix.Renameat(int(p.Fd()), stage.name, int(p.Fd()), leaf); err != nil {
			return finish(unconfirmed)
		}
		stage.name = "" // The staging pathname no longer belongs to this attempt.
		if err := w.event(ctx, "renamed", key); err != nil {
			return finish(unconfirmed)
		}
	}
	if !w.enabled() || !verifyDir() {
		return finish(unconfirmed)
	}
	final, _, err := w.snapshot(ctx, p, leaf, true)
	if err != nil || final.WriteImage == nil || *final.WriteImage != plan.Post ||
		w.event(ctx, "before_dirsync", key) != nil || p.Sync() != nil {
		return finish(unconfirmed)
	}
	return finish(Done(json.RawMessage(`{"status":"written"}`)))
}

type writeStage struct {
	name string
	id   [2]uint64
}

func (s *writeStage) matches(p *os.File) bool {
	var st unix.Stat_t
	return s.name != "" && unix.Fstatat(int(p.Fd()), s.name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil &&
		st.Mode&unix.S_IFMT == unix.S_IFREG && st.Nlink == 1 && s.id == [2]uint64{uint64(st.Dev), uint64(st.Ino)}
}

func (s *writeStage) remove(p *os.File) {
	if s.matches(p) {
		_ = unix.Unlinkat(int(p.Fd()), s.name, 0)
	}
}

func (w *workspaceWrites) stage(ctx context.Context, p *os.File, target, key, post string, want workspace.WriteImage) (writeStage, error) {
	if ctx.Err() != nil {
		return writeStage{}, context.Cause(ctx)
	}
	s := writeStage{name: workspace.StagePrefix + callDigest(key) + "-" + rand.Text()}
	f, err := openWriteAt(int(p.Fd()), s.name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
	if err != nil {
		return writeStage{}, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			s.remove(p)
		}
	}()
	s.id, err = writeDirID(f)
	if err != nil {
		return writeStage{}, err
	}
	if _, err := io.WriteString(f, post); err != nil {
		return writeStage{}, err
	}
	if info, err := f.Stat(); err != nil {
		return writeStage{}, err
	} else if info.Sys().(*syscall.Stat_t).Gid != want.GID {
		if err := f.Chown(-1, int(want.GID)); err != nil {
			return writeStage{}, err
		}
	}
	if err := f.Chmod(os.FileMode(want.Mode)); err != nil {
		return writeStage{}, err
	}
	got, err := workspaceImage(f, w)
	if err != nil || got.Mode != want.Mode || got.UID != want.UID || got.GID != want.GID || got.Length != want.Length {
		return writeStage{}, unix.EPERM
	}
	if err := f.Sync(); err != nil {
		return writeStage{}, err
	}
	if err := f.Close(); err != nil {
		return writeStage{}, err
	}
	if err := w.event(ctx, "staged", filepath.Join(w.dir, path.Dir(target), s.name)); err != nil {
		return writeStage{}, err
	}
	ok = true
	return s, nil
}

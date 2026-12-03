package workspace

import (
	"bytes"
	"context"
	"crypto/rand"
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
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Writer operates on the root pinned and owned by the engine registration.
type Writer struct {
	root    *os.File
	dir     string
	dev     uint64
	mount   string
	key     os.FileInfo
	observe func(context.Context, string, string) error
}

func NewWriter(root *os.File, dir string, dev uint64, key os.FileInfo, observe func(context.Context, string, string) error) (*Writer, error) {
	mount, err := MountID(root)
	if err != nil {
		return nil, err
	}
	return &Writer{root: root, dir: dir, dev: dev, mount: mount, key: key, observe: observe}, nil
}

// OpenWriter uses only the directory verified by the session resolver.
func OpenWriter(dir string, expected os.FileInfo, expectedMount string, key os.FileInfo, observe func(context.Context, string, string) error) (*Writer, func() error, error) {
	if !filepath.IsAbs(dir) || expected == nil || (runtime.GOOS != "linux" && runtime.GOOS != "darwin") {
		return nil, nil, unix.EPERM
	}
	for part := range strings.SplitSeq(dir, string(filepath.Separator)) {
		if strings.EqualFold(part, ".git") {
			return nil, nil, unix.EPERM
		}
	}
	f, err := OpenWriteAt(unix.AT_FDCWD, dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	canonical, resolveErr := filepath.EvalSymlinks(dir)
	current, statErr := os.Lstat(dir)
	if err != nil || resolveErr != nil || canonical != dir || statErr != nil || !os.SameFile(expected, info) || !os.SameFile(info, current) {
		f.Close()
		return nil, nil, unix.ESTALE
	}
	id, err := writeDirID(f)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	w, err := NewWriter(f, dir, id[0], key, observe)
	if err != nil || expectedMount != "" && w.mount != expectedMount {
		f.Close()
		return nil, nil, unix.ESTALE
	}
	return w, f.Close, nil
}

func (w *Writer) Event(ctx context.Context, name, value string) error {
	if w.observe != nil {
		return w.observe(ctx, name, value)
	}
	return nil
}

func OpenWriteAt(dir int, name string, flags int, mode uint32) (*os.File, error) {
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

// MountID distinguishes Linux bind mounts that share device IDs.
func MountID(f *os.File) (string, error) {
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

func (w *Writer) Parent(ctx context.Context, target string) (*os.File, [2]uint64, error) {
	pinned, err := w.root.Stat()
	current, currentErr := os.Lstat(w.dir)
	if err != nil || currentErr != nil || !os.SameFile(pinned, current) {
		return nil, [2]uint64{}, unix.ESTALE
	}
	p, err := OpenWriteAt(int(w.root.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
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
		next, err := OpenWriteAt(int(p.Fd()), part, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if err != nil {
			p.Close()
			return nil, [2]uint64{}, err
		}
		id, err := writeDirID(next)
		protected := gitEntry(p, id)
		p.Close()
		mount, mountErr := MountID(next)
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

func workspaceImage(f *os.File, w *Writer) (WriteImage, error) {
	var st unix.Stat_t
	fd := int(f.Fd())
	if err := unix.Fstat(fd, &st); err != nil {
		return WriteImage{}, err
	}
	mount, err := MountID(f)
	if err != nil || mount != w.mount || uint64(st.Dev) != w.dev || st.Nlink != 1 ||
		uint32(st.Mode)&^uint32(0777) != unix.S_IFREG || st.Uid != uint32(os.Geteuid()) || !plainWriteMetadata(fd) {
		return WriteImage{}, unix.EPERM
	}
	if w.key != nil {
		fi, err := f.Stat()
		if err != nil || os.SameFile(w.key, fi) {
			return WriteImage{}, unix.EPERM
		}
	}
	if st.Size < 0 || st.Size > WriteReviewPreLimit {
		return WriteImage{}, ErrWriteSize
	}
	return WriteImage{Length: st.Size, Mode: uint32(st.Mode) & 0777, UID: st.Uid, GID: st.Gid}, nil
}

var ErrWriteSize = errors.New(WriteSizeCode)

func (w *Writer) Snapshot(ctx context.Context, p *os.File, leaf string, syncFile bool) (WritePre, string, error) {
	pre, text, _, err := w.StampedSnapshot(ctx, p, leaf, syncFile)
	return pre, text, err
}

func (w *Writer) StampedSnapshot(ctx context.Context, p *os.File, leaf string, syncFile bool) (WritePre, string, WriteStamp, error) {
	if ctx.Err() != nil {
		return WritePre{}, "", WriteStamp{}, context.Cause(ctx)
	}
	var st unix.Stat_t
	err := unix.Fstatat(int(p.Fd()), leaf, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return WritePre{}, "", WriteStamp{}, nil
	}
	if err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || uint64(st.Dev) != w.dev || gitEntry(p, stampOf(st).id) {
		return WritePre{}, "", WriteStamp{}, unix.EPERM
	}
	f, err := OpenWriteAt(int(p.Fd()), leaf, unix.O_RDONLY, 0)
	if err != nil {
		return WritePre{}, "", WriteStamp{}, err
	}
	defer f.Close()
	im, err := workspaceImage(f, w)
	if err != nil {
		return WritePre{}, "", WriteStamp{}, err
	}
	if opened, err := fileWriteStamp(f); err != nil || opened != stampOf(st) {
		return WritePre{}, "", WriteStamp{}, unix.ESTALE
	}
	buf := make([]byte, int(im.Length))
	if _, err := io.ReadFull(f, buf); err != nil {
		return WritePre{}, "", WriteStamp{}, err
	}
	var extra [1]byte
	if n, err := f.Read(extra[:]); n != 0 || err != io.EOF {
		return WritePre{}, "", WriteStamp{}, unix.EIO
	}
	if !utf8.Valid(buf) || bytes.IndexByte(buf, 0) >= 0 {
		return WritePre{}, "", WriteStamp{}, unix.EINVAL
	}
	if ctx.Err() != nil {
		return WritePre{}, "", WriteStamp{}, context.Cause(ctx)
	}
	if syncFile {
		if err := f.Sync(); err != nil {
			return WritePre{}, "", WriteStamp{}, err
		}
	}
	text := string(buf)
	im.SHA256 = digest(text)
	if current, err := fileWriteStamp(f); err != nil || current != stampOf(st) {
		return WritePre{}, "", WriteStamp{}, unix.ESTALE
	}
	return WritePre{WriteImage: &im}, text, stampOf(st), nil
}

type WriteStamp struct {
	id           [2]uint64
	mtime, ctime unix.Timespec
}

func stampOf(st unix.Stat_t) WriteStamp {
	return WriteStamp{[2]uint64{uint64(st.Dev), uint64(st.Ino)}, st.Mtim, st.Ctim}
}

func fileWriteStamp(f *os.File) (WriteStamp, error) {
	var st unix.Stat_t
	err := unix.Fstat(int(f.Fd()), &st)
	return stampOf(st), err
}

func writeIdentity(id [2]uint64) string { return fmt.Sprintf("%d:%d", id[0], id[1]) }

func (s WriteStamp) String() string {
	return fmt.Sprintf("%s:%d:%d:%d:%d", writeIdentity(s.id), s.mtime.Sec, s.mtime.Nsec, s.ctime.Sec, s.ctime.Nsec)
}

func (w *Writer) Lock() (*os.File, error) {
	f, err := OpenWriteAt(int(w.root.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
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

func (w *Writer) SameParent(ctx context.Context, plan WritePlan) bool {
	p, id, err := w.Parent(ctx, plan.Path)
	if p != nil {
		p.Close()
	}
	return err == nil && id == plan.Parent
}

type WriteStage struct {
	name string
	id   [2]uint64
}

func (s *WriteStage) Matches(p *os.File) bool {
	var st unix.Stat_t
	return s.name != "" && unix.Fstatat(int(p.Fd()), s.name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil &&
		st.Mode&unix.S_IFMT == unix.S_IFREG && st.Nlink == 1 && s.id == [2]uint64{uint64(st.Dev), uint64(st.Ino)}
}

func (s *WriteStage) Remove(p *os.File) {
	if s.Matches(p) {
		_ = unix.Unlinkat(int(p.Fd()), s.name, 0)
	}
}

func (w *Writer) Stage(ctx context.Context, p *os.File, target, key, post string, want WriteImage) (WriteStage, error) {
	if ctx.Err() != nil {
		return WriteStage{}, context.Cause(ctx)
	}
	s := WriteStage{name: StagePrefix + digest(key) + "-" + rand.Text()}
	f, err := OpenWriteAt(int(p.Fd()), s.name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
	if err != nil {
		return WriteStage{}, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			s.Remove(p)
		}
	}()
	s.id, err = writeDirID(f)
	if err != nil {
		return WriteStage{}, err
	}
	if _, err := io.WriteString(f, post); err != nil {
		return WriteStage{}, err
	}
	if info, err := f.Stat(); err != nil {
		return WriteStage{}, err
	} else if info.Sys().(*syscall.Stat_t).Gid != want.GID {
		if err := f.Chown(-1, int(want.GID)); err != nil {
			return WriteStage{}, err
		}
	}
	if err := f.Chmod(os.FileMode(want.Mode)); err != nil {
		return WriteStage{}, err
	}
	got, err := workspaceImage(f, w)
	if err != nil || got.Mode != want.Mode || got.UID != want.UID || got.GID != want.GID || got.Length != want.Length {
		return WriteStage{}, unix.EPERM
	}
	if err := f.Sync(); err != nil {
		return WriteStage{}, err
	}
	if err := f.Close(); err != nil {
		return WriteStage{}, err
	}
	if err := w.Event(ctx, "staged", filepath.Join(w.dir, path.Dir(target), s.name)); err != nil {
		return WriteStage{}, err
	}
	ok = true
	return s, nil
}

// Identity identifies the inode, independent of its timestamps.
func (s WriteStamp) Identity() string { return writeIdentity(s.id) }

func (s *WriteStage) Identity() string { return writeIdentity(s.id) }

func (s *WriteStage) Rename(p *os.File, leaf string) error {
	err := unix.Renameat(int(p.Fd()), s.name, int(p.Fd()), leaf)
	if err == nil {
		s.name = "" // The staging pathname no longer belongs to this attempt.
	}
	return err
}

func UnlinkWrite(p *os.File, leaf string) error { return unix.Unlinkat(int(p.Fd()), leaf, 0) }

func (im WritePre) Matches(want WritePre) bool { return reflect.DeepEqual(im, want) }

func (im WritePre) MatchesAutoPre(want WritePre, text, before string, stamp WriteStamp, preStamp *string, absent bool) bool {
	return im.Matches(want) && (absent || (preStamp != nil && *preStamp == stamp.String() && text == before))
}

// MatchesApplied requires the recorded stage inode, not just equal bytes.
func (im WritePre) MatchesApplied(post WriteImage, stamp WriteStamp, stage *string) bool {
	return im.WriteImage != nil && *im.WriteImage == post && stage != nil && *stage == stamp.Identity()
}

func (im WritePre) MatchesUndoPost(post WriteImage, stamp WriteStamp, postStamp *string) bool {
	return im.WriteImage != nil && *im.WriteImage == post && postStamp != nil && *postStamp == stamp.String()
}

func (im WritePre) MatchesRestore(want WritePre, text, before string, stamp WriteStamp, stage *string, absent bool) bool {
	if absent {
		return im.WriteImage == nil
	}
	return im.Matches(want) && text == before && stage != nil && *stage == stamp.Identity()
}

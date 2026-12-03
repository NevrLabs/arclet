//go:build linux

package sandbox

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	runTestsBwrap     = "/usr/bin/bwrap"
	runTestsScratch   = 256 << 20
	runTestsGuestPath = "/arclet-sandbox"
	// Only the dedicated status byte goes to this pipe, not the test output.
	runTestsStatusFD  = 8
	runTestsReleaseFD = 9
)

var (
	errRunTestsBwrap  = errors.New("restricted Bubblewrap profile is not usable")
	errRunTestsCgroup = errors.New("delegated cgroup v2 controllers are not usable")
	errRunTestsLimits = errors.New("sandbox resource limits could not be verified")
)

func init() {
	runTestsLinux.qualify = qualifyRunTestsLinux
	runTestsLinux.prepare = prepareRunTestsLinux
	runTestsLinux.recover = recoverRunTestsLinux
	runTestsLinux.guest = runTestsGuestLinux
}

func runTestsBoot() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if id := strings.TrimSpace(string(b)); err == nil && runTestsBootID.MatchString(id) {
		return id
	}
	return ""
}

// Pin each source by FD. Mount-input paths contain only read-only system
// runtimes and the explicitly configured workspace. The guest gets no source
// FDs: bwrap consumes them, and the helper closes everything else before exec.
func openRunTestsSource(path string, flags int) (*os.File, error) {
	fd, err := unix.Open(path, flags|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func runTestsDirAt(parent *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func runTestsReadAt(dir *os.File, name string) ([]byte, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 4096))
}

func runTestsWriteAt(dir *os.File, name, value string) error {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if n, err := unix.Write(fd, []byte(value)); err != nil || n != len(value) {
		return errRunTestsCgroup
	}
	return nil
}

func runTestsEmpty(dir *os.File) (bool, error) {
	b, err := runTestsReadAt(dir, "cgroup.events")
	if err != nil {
		return false, err
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		switch line {
		case "populated 0":
			return true, nil
		case "populated 1":
			return false, nil
		}
	}
	return false, ErrCleanup
}

func runTestsKill(dir *os.File, deadline time.Time) error {
	if runTestsWriteAt(dir, "cgroup.kill", "1") != nil {
		return ErrCleanup
	}
	for time.Now().Before(deadline) {
		empty, err := runTestsEmpty(dir)
		if err != nil {
			break
		}
		if empty {
			return nil
		}
		time.Sleep(5 * time.Millisecond)
	}
	return ErrCleanup
}

func runTestsUnlink(parent, dir *os.File, name string) error {
	// Only unlink the very directory we verified, never a replacement.
	var pinned, live unix.Stat_t
	if unix.Fstat(int(dir.Fd()), &pinned) != nil || unix.Fstatat(int(parent.Fd()), name, &live, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		pinned.Dev != live.Dev || pinned.Ino != live.Ino {
		return ErrCleanup
	}
	return unix.Unlinkat(int(parent.Fd()), name, unix.AT_REMOVEDIR)
}

func runTestsCgroupParent(path string) (*os.File, unix.Stat_t, error) {
	var st unix.Stat_t
	if !strings.HasPrefix(path, "/sys/fs/cgroup/") || filepath.Clean(path) != path {
		return nil, st, errRunTestsCgroup
	}
	root, err := openRunTestsSource("/sys/fs/cgroup", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW)
	if err != nil {
		return nil, st, err
	}
	defer root.Close()
	fd, err := unix.Openat2(int(root.Fd()), strings.TrimPrefix(path, "/sys/fs/cgroup/"), &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err != nil {
		return nil, st, err
	}
	var fstat unix.Statfs_t
	if unix.Fstatfs(fd, &fstat) != nil || fstat.Type != unix.CGROUP2_SUPER_MAGIC || unix.Fstat(fd, &st) != nil {
		unix.Close(fd)
		return nil, st, errRunTestsCgroup
	}
	return os.NewFile(uintptr(fd), path), st, nil
}

func runTestsSafeBind(dir *os.File, path string, protected []string, system bool, writable bool, key os.FileInfo) bool {
	// Read actual mount topology, including same-filesystem bind mounts.
	info, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for line := range strings.SplitSeq(strings.TrimSpace(string(info)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			return false
		}
		mount := unescape.Replace(fields[4])
		if mount != path && runTestsWithin(path, mount) {
			return false
		}
	}
	for _, p := range protected {
		if system && p == "/usr" {
			continue
		}
		if runTestsWithin(path, p) || runTestsWithin(p, path) {
			return false
		}
	}
	// Don't follow symlinks; they resolve only in the guest mount tree. Walk
	// the pinned root and rule out sockets, devices and FIFOs before bind.
	// Root the traversal at the descriptor, not at a mutable host pathname.
	root, err := os.OpenRoot("/proc/self/fd/" + strconv.Itoa(int(dir.Fd())))
	if err != nil {
		return false
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && !entry.Type().IsRegular() && entry.Type() != os.ModeSymlink {
			return errRunTestsConfig
		}
		// A writable bind must not modify a host file reachable by another
		// hard link. Also retain the pinned key check if its old name was removed.
		if writable && entry.Type().IsRegular() {
			info, err := entry.Info()
			if err != nil || info.Sys().(*syscall.Stat_t).Nlink != 1 || key != nil && os.SameFile(info, key) {
				return errRunTestsBwrap
			}
		}
		return nil
	}) == nil
}

func prepareRunTestsLinux(c *Config, p *Plan) (*Job, error) {
	parent, pst, err := runTestsCgroupParent(c.parent)
	if err != nil {
		return nil, errRunTestsCgroup
	}
	info, err := parent.Stat()
	if err != nil || !os.SameFile(info, c.parentID) || unix.Mkdirat(int(parent.Fd()), p.Leaf, 0700) != nil {
		parent.Close()
		return nil, errRunTestsCgroup
	}
	leaf, err := runTestsDirAt(parent, p.Leaf)
	if err != nil {
		unix.Unlinkat(int(parent.Fd()), p.Leaf, unix.AT_REMOVEDIR)
		parent.Close()
		return nil, errRunTestsCgroup
	}
	closed := false
	cleanup := func() error {
		if closed {
			return nil
		}
		closed = true
		defer leaf.Close()
		defer parent.Close()
		if empty, err := runTestsEmpty(leaf); err != nil || !empty || runTestsUnlink(parent, leaf, p.Leaf) != nil {
			return ErrCleanup
		}
		return nil
	}
	failed := func(err error) (*Job, error) {
		if cleanup() != nil {
			return nil, ErrCleanup
		}
		return nil, err
	}
	var st unix.Stat_t
	p.Boot = runTestsBoot()
	if p.Boot == "" || unix.Fstat(int(leaf.Fd()), &st) != nil {
		return failed(errRunTestsCgroup)
	}
	p.Device, p.Inode = uint64(st.Dev), st.Ino
	p.ParentDevice, p.ParentInode = uint64(pst.Dev), pst.Ino
	for _, attr := range [][2]string{{"cpu.max", "100000 100000"}, {"memory.max", "1073741824"}, {"memory.swap.max", "0"}, {"pids.max", "128"}} {
		if runTestsWriteAt(leaf, attr[0], attr[1]) != nil {
			return failed(errRunTestsCgroup)
		}
		b, err := runTestsReadAt(leaf, attr[0])
		if err != nil || strings.TrimSpace(string(b)) != attr[1] {
			return failed(errRunTestsCgroup)
		}
	}
	// Opening proves permission without writing: on Linux, killing an empty
	// leaf can leave a pending kill that hits the next atomically placed task.
	kill, err := unix.Openat(int(leaf.Fd()), "cgroup.kill", unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return failed(ErrCleanup)
	}
	unix.Close(kill)
	launch := func(ctx context.Context, argv []string, wall time.Duration, capture *shellCapture, start func(func() error) error) Result {
		return launchRunTestsLinux(ctx, c, leaf, cleanup, argv, wall, capture, start)
	}
	return &Job{Cleanup: cleanup, launch: launch, Launch: func(ctx context.Context, argv []string, start func(func() error) error) Result {
		return launch(ctx, argv, runTestsWall, nil, start)
	}}, nil
}

func recoverRunTestsLinux(home string, p Plan) error {
	prefix := "arclet-c9-" + runTestsHomeTag(home) + "-"
	if p.Profile != Profile && p.Profile != ShellProfile || !runTestsBootID.MatchString(p.Boot) || !strings.HasPrefix(p.Leaf, prefix) ||
		!runTestsLeafID.MatchString(strings.TrimPrefix(p.Leaf, prefix)) || p.Inode == 0 || p.ParentInode == 0 {
		return ErrCleanup
	}
	boot := runTestsBoot()
	if boot == "" {
		return ErrCleanup
	}
	if boot != p.Boot {
		return nil // A prior boot's processes and cgroup identities are gone.
	}
	parent, pst, err := runTestsCgroupParent(p.Parent)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return ErrCleanup
	}
	defer parent.Close()
	if uint64(pst.Dev) != p.ParentDevice || pst.Ino != p.ParentInode {
		return ErrCleanup
	}
	leaf, err := runTestsDirAt(parent, p.Leaf)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return ErrCleanup
	}
	defer leaf.Close()
	var st unix.Stat_t
	if unix.Fstat(int(leaf.Fd()), &st) != nil || uint64(st.Dev) != p.Device || st.Ino != p.Inode {
		return ErrCleanup
	}
	if runTestsKill(leaf, time.Now().Add(runTestsCleanup)) != nil {
		return ErrCleanup
	}
	return runTestsUnlink(parent, leaf, p.Leaf)
}

func qualifyRunTestsLinux(c *Config) (string, error) {
	if !c.Current() || os.Geteuid() == 0 {
		return "config", errRunTestsConfig
	}
	p := Plan{Leaf: "arclet-c9-probe-" + strconv.FormatUint(uint64(time.Now().UnixNano()), 16)}
	job, err := prepareRunTestsLinux(c, &p)
	switch {
	case errors.Is(err, ErrCleanup):
		return "kill-empty", ErrCleanup
	case err != nil:
		return "cgroup", errRunTestsCgroup
	}
	defer job.Cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	r := job.Launch(ctx, nil, func(effect func() error) error { return effect() })
	switch r.Status {
	case "qualified":
		return "", nil
	case "placement_failed":
		return "cgroup", errors.New("cannot start a process atomically in the delegated cgroup")
	case "binding_changed":
		return "config", errors.New("workspace, config or cgroup binding changed during qualification")
	case "qualification_deadline":
		return "bwrap", errors.New("sandbox qualification exceeded its deadline")
	case "limits_failed":
		return "limits", errRunTestsLimits
	case "cleanup_unverified":
		return "kill-empty", ErrCleanup
	default:
		return "bwrap", errRunTestsBwrap
	}
}

func runTestsTrustedExecutable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 || info.Mode().Perm()&022 != 0 ||
		info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return false
	}
	return info.Sys().(*syscall.Stat_t).Uid == 0
}

func launchRunTestsLinux(ctx context.Context, c *Config, leaf *os.File, cleanup func() error, argv []string, wall time.Duration, capture *shellCapture, start func(func() error) error) (result Result) {
	result.Status = "launcher_failed"
	defer func() {
		if cleanup() != nil {
			result = Result{Status: "cleanup_unverified", Duration: result.Duration}
		}
	}()
	if !runTestsTrustedExecutable(runTestsBwrap) || !runTestsTrustedExecutable("/usr/bin/prlimit") {
		return result
	}
	trusted := func(name string) bool {
		resolved, err := filepath.EvalSymlinks(name)
		return err == nil && strings.HasPrefix(resolved, "/usr/bin/") && runTestsTrustedExecutable(resolved)
	}
	if c.shell {
		if !trusted("/bin/sh") {
			return result
		}
	} else {
		for _, template := range c.templates {
			if !trusted(template.argv[0]) {
				return result
			}
		}
	}
	args := []string{"--unshare-all", "--unshare-user", "--disable-userns", "--uid", "65534", "--gid", "65534", "--cap-drop", "ALL",
		"--new-session", "--die-with-parent", "--hostname", "arclet-test", "--dev", "/dev", "--proc", "/proc",
		"--size", strconv.Itoa(runTestsScratch), "--tmpfs", "/tmp", "--perms", "0777", "--dir", "/tmp/home",
		"--symlink", "usr/bin", "/bin", "--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64",
		"--chdir", "/workspace", "--clearenv", "--setenv", "PATH", "/usr/bin:/bin", "--setenv", "HOME", "/tmp/home", "--setenv", "TMPDIR", "/tmp", "--setenv", "LC_ALL", "C.UTF-8", "--setenv", "PYTHONPYCACHEPREFIX", "/tmp/pycache", "--setenv", "XDG_CACHE_HOME", "/tmp/cache", "--setenv", "GOCACHE", "/tmp/cache/go-build", "--setenv", "GOPATH", "/tmp/go", "--setenv", "GOPROXY", "off", "--setenv", "GOSUMDB", "off", "--setenv", "GOTOOLCHAIN", "local"}
	var inputs []*os.File
	var writableRoot *os.File
	defer func() {
		for _, input := range inputs {
			input.Close()
		}
	}()
	for _, bind := range [][2]string{{"/usr/bin", "/usr/bin"}, {"/usr/lib", "/usr/lib"}, {"/usr/lib64", "/usr/lib64"}, {c.workspace, "/workspace"}, {"/proc/self/exe", runTestsGuestPath}} {
		flags := unix.O_RDONLY
		if bind[1] != runTestsGuestPath {
			flags = unix.O_PATH | unix.O_DIRECTORY | unix.O_NOFOLLOW
		}
		f, err := openRunTestsSource(bind[0], flags)
		if err != nil {
			return result
		}
		writable := c.shell && bind[1] == "/workspace"
		if bind[1] != runTestsGuestPath {
			info, err := f.Stat()
			if err != nil || bind[1] == "/workspace" && !os.SameFile(info, c.workspaceID) ||
				!runTestsSafeBind(f, bind[0], c.protected, bind[1] != "/workspace", writable, c.key) {
				f.Close()
				return result
			}
		}
		option := "--ro-bind-fd"
		if writable {
			option = "--bind-fd"
		}
		args = append(args, option, strconv.Itoa(3+len(inputs)), bind[1])
		inputs = append(inputs, f)
		if writable {
			writableRoot = f
		}
	}
	readStatus, writeStatus, err := os.Pipe()
	if err != nil {
		return result
	}
	defer readStatus.Close()
	defer writeStatus.Close()
	readRelease, writeRelease, err := os.Pipe()
	if err != nil {
		return result
	}
	defer readRelease.Close()
	defer writeRelease.Close()
	inputs = append(inputs, writeStatus, readRelease)
	if writableRoot != nil {
		// ponytail: nested repositories' .git stay writable until separately bound.
		fd, err := unix.Openat(int(writableRoot.Fd()), ".git", unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == nil {
			git := os.NewFile(uintptr(fd), ".git")
			info, err := git.Stat()
			if err != nil || !info.IsDir() && !info.Mode().IsRegular() {
				git.Close()
				return result
			}
			// Append after the handshake pipes to preserve their descriptor numbers.
			args = append(args, "--ro-bind-fd", strconv.Itoa(3+len(inputs)), "/workspace/.git")
			inputs = append(inputs, git)
		} else if !errors.Is(err, os.ErrNotExist) {
			return result
		}
	}
	// Review M1: bwrap's synthetic / and /dev are unsized tmpfs; only the 256 MiB /tmp stays writable.
	args = append(args, "--remount-ro", "/", "--remount-ro", "/dev")
	guest := "_run-tests-guest-v1"
	if c.shell {
		guest = shellGuest
	}
	args = append(args, "--", "/usr/bin/prlimit", "--core=0:0", "--", runTestsGuestPath, guest)
	if argv != nil {
		args = append(args, argv...)
	}
	readOutput, writeOutput, err := os.Pipe()
	if err != nil {
		return result
	}
	defer readOutput.Close()
	defer writeOutput.Close()
	cmd := exec.Command(runTestsBwrap, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(leaf.Fd())}
	cmd.ExtraFiles, cmd.Stdout, cmd.Stderr = inputs, writeOutput, writeOutput
	var tail runTestsTail
	var stdout io.Writer = &tail
	var readErr, writeErr *os.File
	if capture != nil {
		readErr, writeErr, err = os.Pipe()
		if err != nil {
			return result
		}
		defer readErr.Close()
		defer writeErr.Close()
		cmd.Stderr, stdout = writeErr, &capture.stdout
	}
	var started time.Time
	if err := start(func() error {
		if ctx.Err() != nil {
			result.Status = "qualification_deadline"
			return ErrNotStarted
		}
		if !c.Current() {
			result.Status = "binding_changed"
			return ErrNotStarted
		}
		started = time.Now()
		if err := cmd.Start(); err != nil {
			result.Status = "placement_failed"
			return err
		}
		return nil
	}); err != nil && cmd.Process == nil {
		return result
	} else if err != nil {
		result.Status = "interrupted"
	}
	writeOutput.Close()
	writeStatus.Close()
	readRelease.Close()
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	drained := make(chan error, 2)
	go func() { _, err := io.Copy(stdout, readOutput); drained <- err }()
	if capture != nil {
		writeErr.Close()
		go func() { _, err := io.Copy(&capture.stderr, readErr); drained <- err }()
	}
	wallDeadline := started.Add(wall)
	timer := time.NewTimer(max(0, time.Until(wallDeadline)))
	defer timer.Stop()
	var ready [1]byte
	if result.Status != "interrupted" {
		readyDeadline := time.Now().Add(3 * time.Second)
		if capture != nil && wallDeadline.Before(readyDeadline) {
			readyDeadline = wallDeadline
		}
		_ = readStatus.SetReadDeadline(readyDeadline)
		stopRead := context.AfterFunc(ctx, func() { _ = readStatus.SetReadDeadline(time.Now()) })
		_, err := io.ReadFull(readStatus, ready[:])
		stopRead()
		if capture != nil && !time.Now().Before(wallDeadline) {
			result.Status = "timeout"
		} else if err != nil || ready[0] != 'Q' {
			result.Status = "launcher_failed"
			if err == nil && ready[0] == 'L' {
				result.Status = "limits_failed"
			}
		} else if argv == nil {
			// Prove kill on a live, atomically placed trusted helper; killing
			// an already empty group is not a capability test.
			result.Status = "qualified"
		} else if err := start(func() error {
			if ctx.Err() != nil || !c.Current() {
				return ErrNotStarted
			}
			if capture != nil && !time.Now().Before(wallDeadline) {
				result.Status = "timeout"
				return ErrNotStarted
			}
			_, err := writeRelease.Write([]byte{'R'})
			return err
		}); err != nil {
			if result.Status != "timeout" {
				result.Status = "interrupted"
			}
		} else {
			result.Status = "running"
		}
	}
	var waited bool
	var processErr error
	if result.Status == "running" {
		select {
		case processErr = <-wait:
			waited = true
		case <-ctx.Done():
			result.Status = "cancelled"
		case <-timer.C:
			result.Status = "timeout"
		}
	}
	deadline := time.Now().Add(runTestsCleanup)
	defer func() { result.Duration = time.Since(started).Milliseconds() }()
	if runTestsKill(leaf, deadline) != nil {
		return Result{Status: "cleanup_unverified"}
	}
	writeRelease.Close()
	if !waited {
		t := time.NewTimer(max(0, time.Until(deadline)))
		defer t.Stop()
		select {
		case processErr = <-wait:
		case <-t.C:
			return Result{Status: "cleanup_unverified"}
		}
	}
	_ = readOutput.SetReadDeadline(deadline)
	streams := 1
	if capture != nil {
		_ = readErr.SetReadDeadline(deadline)
		streams++
	}
	drainTimer := time.NewTimer(max(0, time.Until(deadline)))
	defer drainTimer.Stop()
	for range streams {
		select {
		case err := <-drained:
			if err != nil {
				return Result{Status: "cleanup_unverified"}
			}
		case <-drainTimer.C:
			return Result{Status: "cleanup_unverified"}
		}
	}
	if result.Status != "running" && result.Status != "timeout" {
		return result
	}
	if capture == nil {
		result.Output, result.Truncated = tail.output()
	}
	if result.Status == "timeout" {
		return result
	}
	result.Status = "launcher_failed"
	_ = readStatus.SetReadDeadline(deadline)
	var marker [1]byte
	if _, err := io.ReadFull(readStatus, marker[:]); err != nil {
		result.Output, result.Truncated = "", false
		return result
	}
	if marker[0] == 'S' && processErr == nil {
		if _, err := io.ReadFull(readStatus, marker[:]); err == nil && marker[0] > 0 && marker[0] <= 64 {
			result.Status, result.Signal = "signal", int(marker[0])
			return result
		}
	}
	if marker[0] != 'X' || cmd.ProcessState == nil {
		return Result{Status: "launcher_failed"}
	}
	ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !ws.Exited() {
		return Result{Status: "launcher_failed"}
	}
	code := ws.ExitStatus()
	result.Status, result.Exit = "exited", &code
	return result
}

func runTestsGuestLinux(args []string) int {
	writable, argv := args[0] == shellGuest, args[1:]
	// Refuse the internal command when invoked outside the assembled profile.
	// Keep only the two handshake FDs until the test is released.
	if unix.CloseRange(3, runTestsStatusFD-1, 0) != nil || unix.CloseRange(runTestsReleaseFD+1, 1<<32-1, 0) != nil ||
		!runTestsGuestMounts(writable) {
		return 125
	}
	defer unix.Close(runTestsStatusFD)
	// Keep the adjudication pipe private from the test process, including
	// indirect access through its parent's procfs fd directory.
	if unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) != nil {
		return 125
	}
	var lim unix.Rlimit
	if unix.Getrlimit(unix.RLIMIT_CORE, &lim) != nil || lim.Cur != 0 || lim.Max != 0 {
		_, _ = unix.Write(runTestsStatusFD, []byte{'L'})
		return 125
	}
	f, err := os.CreateTemp("/tmp", "arclet-probe-")
	if err != nil {
		return 125
	}
	f.Close()
	if os.Remove(f.Name()) != nil {
		return 125
	}
	if _, err := unix.Write(runTestsStatusFD, []byte{'Q'}); err != nil {
		return 125
	}
	var release [1]byte
	var n int
	for {
		n, err = unix.Read(runTestsReleaseFD, release[:])
		if err != unix.EINTR {
			break
		}
	}
	unix.Close(runTestsReleaseFD)
	if n != 1 || err != nil || release[0] != 'R' || len(argv) == 0 {
		return 125
	}
	// A trusted parent inside the namespace can read a real wait status;
	// Bubblewrap alone cannot distinguish signal 9 from normal exit 137.
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = os.Environ() // This process received only the fixed sandbox environment.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	unix.CloseOnExec(runTestsStatusFD)
	if err := cmd.Start(); err != nil {
		return 125
	}
	_ = cmd.Wait()
	ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok {
		return 125
	}
	if ws.Signaled() {
		_, _ = unix.Write(runTestsStatusFD, []byte{'S', byte(ws.Signal())})
		return 0
	}
	if !ws.Exited() {
		return 125
	}
	_, _ = unix.Write(runTestsStatusFD, []byte{'X'})
	return ws.ExitStatus()
}

func runTestsGuestMounts(writable bool) bool {
	if os.Getuid() != 65534 || os.Getgid() != 65534 || os.Getpid() != 2 {
		return false
	}
	if nnp, err := unix.PrctlRetInt(unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0); err != nil || nnp != 1 {
		return false
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil || !strings.Contains(string(status), "CapEff:\t0000000000000000\n") || !strings.Contains(string(status), "CapBnd:\t0000000000000000\n") {
		return false
	}
	var w, tmp, root unix.Statfs_t
	if unix.Statfs("/workspace", &w) != nil || (w.Flags&unix.ST_RDONLY == 0) != writable || unix.Statfs("/tmp", &tmp) != nil ||
		tmp.Type != unix.TMPFS_MAGIC || uint64(tmp.Bsize)*tmp.Blocks != runTestsScratch || unix.Statfs("/", &root) != nil || root.Type != unix.TMPFS_MAGIC || root.Flags&unix.ST_RDONLY == 0 {
		return false
	}
	if dir, err := os.Getwd(); err != nil || dir != "/workspace" {
		return false
	}
	// Defense in depth against changes in the launcher mount profile: no
	// source or mount outside this fixed view and no submounts in its roots.
	info, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(info)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			return false
		}
		switch fields[4] {
		case "/", "/dev":
			if !strings.HasPrefix(fields[5], "ro,") {
				return false
			}
		case "/tmp", "/dev/null", "/dev/zero", "/dev/full", "/dev/random", "/dev/urandom", "/dev/tty", "/dev/pts", "/proc":
		case "/workspace":
			if writable && !strings.HasPrefix(fields[5], "rw,") || !writable && !strings.HasPrefix(fields[5], "ro,") {
				return false
			}
		case "/workspace/.git":
			if !writable || !strings.HasPrefix(fields[5], "ro,") {
				return false
			}
		case "/usr/bin", "/usr/lib", "/usr/lib64", runTestsGuestPath:
			if !strings.HasPrefix(fields[5], "ro,") {
				return false
			}
		default:
			return false
		}
	}
	return true
}

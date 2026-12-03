// Package sandbox owns the confined mechanics of Arclet's run_tests tool.
package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/strictjson"
	"golang.org/x/sys/unix"
)

const (
	Profile         = "linux-bwrap-cgroup/v1"
	runTestsWall    = 120 * time.Second
	runTestsCleanup = 2 * time.Second
	runTestsRaw     = 16 << 10
	runTestsOutput  = 8 << 10
)

var (
	runTestsSuiteName     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
	runTestsExtra         = regexp.MustCompile(`^--?[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
	runTestsLeafID        = regexp.MustCompile(`^[0-9a-f]{32}$`)
	runTestsBootID        = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	errRunTestsConfig     = errors.New("invalid config or workspace binding")
	ErrCleanup           = errors.New("sandbox cleanup could not be verified")
	ErrNotStarted        = errors.New("sandbox start not authorized")
)

// Only Linux registers the platform functions. Other builds keep the name
// reserved but cannot qualify, mount or execute anything.
var runTestsLinux struct {
	qualify func(*Config) (string, error)
	prepare func(*Config, *Plan) (*Job, error)
	recover func(string, Plan) error
	guest   func([]string) int
}

// RunTestsGuest is the internal entry point used by the exact binary mounted
// inside Bubblewrap. The Linux helper verifies its confinement before exec.
func RunTestsGuest(args []string) (int, bool) {
	if len(args) == 0 || args[0] != "_run-tests-guest-v1" {
		return 0, false
	}
	if runTestsLinux.guest == nil {
		return 1, true
	}
	return runTestsLinux.guest(args[1:]), true
}

type runTestsTemplate struct {
	argv, extra []string
}

type Config struct {
	file, digest          string
	workspace, parent     string
	workspaceID, parentID os.FileInfo
	protected             []string
	templates             map[string]runTestsTemplate
}

// Plan is persisted as-is in engine intents; keep its JSON shape stable.
type Plan struct {
	Argv         []string `json:"argv"`
	Scope        string   `json:"scope"`
	Config       string   `json:"config_sha256"`
	Profile      string   `json:"profile"`
	Workspace    string   `json:"workspace"`
	Boot         string   `json:"boot_id"`
	Parent       string   `json:"cgroup_parent"`
	Leaf         string   `json:"leaf"`
	Device       uint64   `json:"device"`
	Inode        uint64   `json:"inode"`
	ParentDevice uint64   `json:"parent_device"`
	ParentInode  uint64   `json:"parent_inode"`
}

type Job struct {
	Launch  func(context.Context, []string, func(func() error) error) Result
	Cleanup func() error
}

func readRunTestsConfig(file string) ([]byte, error) {
	if !filepath.IsAbs(file) || filepath.Clean(file) != file {
		return nil, errRunTestsConfig
	}
	fd, err := unix.Open(file, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, errRunTestsConfig
	}
	f := os.NewFile(uintptr(fd), file)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&022 != 0 {
		return nil, errors.New("config must be a regular file not writable by group or others")
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != 0 && owner.Uid != uint32(os.Geteuid()) {
		return nil, errRunTestsConfig
	}
	const limit = 32 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return nil, errRunTestsConfig
	}
	return data, nil
}

func runTestsStrings(raw json.RawMessage, maxCount, maxBytes int) ([]string, bool) {
	var values []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &values) != nil || len(values) > maxCount {
		return nil, false
	}
	out := make([]string, len(values))
	for i, v := range values {
		if !strictjson.String(v, &out[i]) || len(out[i]) > maxBytes || strings.ContainsFunc(out[i], unicode.IsControl) {
			return nil, false
		}
	}
	return out, true
}

func runTestsWithin(root, item string) bool {
	return root == item || strings.HasPrefix(item, strings.TrimSuffix(root, "/")+"/")
}

func LoadConfig(file, workspace, home string, sockets []string) (*Config, error) {
	data, err := readRunTestsConfig(file)
	if err != nil {
		return nil, err
	}
	fields, ok := strictjson.Fields(data)
	c := &Config{file: file, digest: digest(data), templates: make(map[string]runTestsTemplate)}
	if !ok || len(fields) != 2 || !strictjson.String(fields["cgroup_parent"], &c.parent) ||
		!strings.HasPrefix(c.parent, "/sys/fs/cgroup/") || filepath.Clean(c.parent) != c.parent {
		return nil, errors.New("expected a config object with an absolute delegated cgroup parent")
	}
	if !filepath.IsAbs(workspace) || !filepath.IsAbs(home) {
		return nil, errors.New("requires a bound workspace and install")
	}
	if c.workspace, err = filepath.EvalSymlinks(workspace); err != nil {
		return nil, errors.New("cannot resolve the bound workspace")
	}
	if resolved, err := filepath.EvalSymlinks(c.parent); err != nil || resolved != c.parent {
		return nil, errors.New("delegated cgroup parent must be a canonical path")
	}
	c.workspaceID, err = os.Stat(c.workspace)
	if err != nil || !c.workspaceID.IsDir() {
		return nil, errors.New("cannot pin the bound workspace")
	}
	c.parentID, err = os.Stat(c.parent)
	if err != nil || !c.parentID.IsDir() {
		return nil, errors.New("cannot pin the delegated cgroup parent")
	}
	for _, p := range append([]string{home, file, "/usr", "/proc", "/sys", "/run", "/dev"}, sockets...) {
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil || runTestsWithin(c.workspace, resolved) || runTestsWithin(resolved, c.workspace) {
			return nil, errors.New("workspace overlaps or cannot verify a protected path")
		}
		c.protected = append(c.protected, resolved)
	}
	templates, ok := strictjson.Fields(fields["templates"])
	if !ok || len(templates) == 0 || len(templates) > 8 {
		return nil, errRunTestsConfig
	}
	for name, raw := range templates {
		entry, ok := strictjson.Fields(raw)
		argv, good := runTestsStrings(entry["argv"], 64, 1024)
		if !ok || !good || len(argv) == 0 || !runTestsSuiteName.MatchString(name) ||
			!(strings.HasPrefix(argv[0], "/usr/bin/") || strings.HasPrefix(argv[0], "/bin/")) || filepath.Clean(argv[0]) != argv[0] {
			return nil, errors.New("invalid test template name or argv")
		}
		var extras []string
		if value, exists := entry["allow_extra"]; exists {
			if extras, good = runTestsStrings(value, 64, 64); !good || len(entry) != 2 {
				return nil, errors.New("invalid allow_extra array")
			}
		} else if len(entry) != 1 {
			return nil, errors.New("unknown test template fields")
		}
		for i, flag := range extras {
			// Exact, value-free tokens; operators must only list runner flags
			// that do not change executable, plugin or configuration selection.
			if !runTestsExtra.MatchString(flag) || slices.Contains(extras[:i], flag) {
				return nil, errRunTestsConfig
			}
		}
		c.templates[name] = runTestsTemplate{argv, extras}
	}
	return c, nil
}

func (c *Config) Current() bool {
	raw, err := readRunTestsConfig(c.file)
	if err != nil || digest(raw) != c.digest {
		return false
	}
	workspace, err := os.Stat(c.workspace)
	if err != nil || !os.SameFile(workspace, c.workspaceID) {
		return false
	}
	parent, err := os.Stat(c.parent)
	return err == nil && os.SameFile(parent, c.parentID)
}

func (c *Config) Resolve(raw json.RawMessage) []string {
	if len(raw) > 1024 {
		return nil
	}
	fields, ok := strictjson.Fields(raw)
	var name string
	if !ok || !strictjson.String(fields["name"], &name) {
		return nil
	}
	t, ok := c.templates[name]
	if !ok {
		return nil
	}
	argv := slices.Clone(t.argv)
	if value, exists := fields["extra"]; exists {
		extra, ok := runTestsStrings(value, 4, 64)
		if !ok || len(fields) != 2 {
			return nil
		}
		for i, flag := range extra {
			if !slices.Contains(t.extra, flag) || slices.Contains(extra[:i], flag) {
				return nil
			}
		}
		return append(argv, extra...)
	}
	if len(fields) == 1 {
		return argv
	}
	return nil
}

// CheckRunTests is the CLI's view of the exact product qualification path.
// An off reason means OFF; a failure names its stage and no private paths.
func CheckRunTests(file, workspace, home string, sockets []string) (off string, stage string, err error) {
	if runTestsLinux.qualify == nil {
		return "Linux only", "", nil
	}
	if file == "" {
		return "not configured", "", nil
	}
	config, err := LoadConfig(file, workspace, home, sockets)
	if err != nil {
		return "", "config", err
	}
	stage, err = runTestsLinux.qualify(config)
	return "", stage, err
}

// Supported reports whether this binary has a sandbox backend.
func Supported() bool { return runTestsLinux.qualify != nil }

func (c *Config) WorkspaceID() os.FileInfo { return c.workspaceID }
func (c *Config) Digest() string           { return c.digest }

func (c *Config) Qualify() (string, error) { return runTestsLinux.qualify(c) }

func (c *Config) NewPlan(home, scope string, argv []string) Plan {
	var id [16]byte
	rand.Read(id[:]) // crypto/rand.Read fills the buffer or terminates the program.
	return Plan{Argv: argv, Scope: scope, Config: c.digest, Profile: Profile, Workspace: c.workspace, Parent: c.parent,
		Leaf: "arclet-c9-" + runTestsHomeTag(home) + "-" + hex.EncodeToString(id[:])}
}

func (c *Config) Prepare(p *Plan) (*Job, error) { return runTestsLinux.prepare(c, p) }

func Recover(home string, p Plan) error {
	if runTestsLinux.recover == nil {
		return ErrCleanup
	}
	return runTestsLinux.recover(home, p)
}

func digest(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

func runTestsHomeTag(home string) string { return digest([]byte(home))[:16] }

type Result struct {
	Status    string `json:"status"`
	Exit      *int   `json:"exit_code"`
	Duration  int64  `json:"duration_ms"`
	Output    string `json:"output"`
	Truncated bool   `json:"truncated"`
	Signal    int    `json:"signal,omitempty"`
}

func (r Result) ReplySize() int {
	raw, err := json.Marshal(r)
	if err != nil {
		panic(err)
	}
	// All string keys other than output have fixed ASCII values; Postgres
	// emits string contents without Go's HTML escapes. Keeping those escapes
	// in this estimate is conservative. The fenced result path measures the
	// actual JSONB wire bytes again before publication.
	fields := 5
	if r.Signal != 0 {
		fields++
	}
	encoded, _ := json.Marshal(string(raw))
	return len(encoded) + fields*2 - 1
}

func (r *Result) Fit(limit int) {
	if r.ReplySize() <= limit {
		return
	}
	tail := r.Output
	r.Truncated = true
	start, end := 0, len(tail)
	for start < end {
		mid := (start + end) / 2
		r.Output = tail[mid:]
		if r.ReplySize() <= limit {
			end = mid
		} else {
			start = mid + 1
		}
	}
	for start < len(tail) && !utf8.RuneStart(tail[start]) {
		start++
	}
	r.Output = tail[start:]
}

type runTestsTail struct {
	data      []byte
	truncated bool
}

func (b *runTestsTail) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) >= runTestsRaw {
		b.truncated = b.truncated || len(b.data)+len(p) > runTestsRaw
		b.data = append(b.data[:0], p[len(p)-runTestsRaw:]...)
	} else if drop := len(b.data) + len(p) - runTestsRaw; drop > 0 {
		b.truncated = true
		b.data = b.data[:copy(b.data, b.data[drop:])]
		b.data = append(b.data, p...)
	} else {
		b.data = append(b.data, p...)
	}
	return n, nil
}

func (b *runTestsTail) output() (string, bool) {
	s := strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, string(bytes.ToValidUTF8(b.data, []byte("\uFFFD"))))
	if n := len(s) - runTestsOutput; n > 0 {
		for !utf8.RuneStart(s[n]) {
			n++
		}
		s, b.truncated = s[n:], true
	}
	lines := strings.SplitAfter(s, "\n")
	if n := len(lines) - 200; strings.HasSuffix(s, "\n") && n > 1 {
		s, b.truncated = strings.Join(lines[n-1:], ""), true
	} else if n > 0 && !strings.HasSuffix(s, "\n") {
		s, b.truncated = strings.Join(lines[n:], ""), true
	}
	return s, b.truncated
}

package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NevrLabs/arclet/internal/strictjson"
)

const (
	ShellProfile     = "linux-bwrap-cgroup/workspace-rw/v1"
	ShellReplyLimit  = 64 << 10 // encoded reply, also subject to the turn's reservation
	shellStreamLimit = 64 << 10
	shellGuest       = "_shell-guest-v1"
)

// LoadShellConfig reuses the operator's delegated cgroup configuration; test
// templates are not used as shell commands. The same pinned inputs and path
// exclusions apply to both mount profiles.
func LoadShellConfig(file, workspace, home string, sockets []string, key os.FileInfo) (*Config, string, error) {
	if !Supported() {
		return nil, "platform", errors.New("shell requires the Linux sandbox")
	}
	if workspace == "" {
		return nil, "config", errors.New("ARCLET_SHELL=1 requires ARCLET_WORKSPACE")
	}
	if file == "" {
		return nil, "config", errors.New("ARCLET_SHELL=1 requires ARCLET_RUN_TESTS to configure a delegated cgroup v2 parent")
	}
	c, err := LoadConfig(file, workspace, home, sockets)
	if err != nil {
		return nil, "config", err
	}
	c.shell, c.key = true, key
	return c, "", nil
}

// ShellArgs validates exact keys and the decoded command size before the call
// is stored in JSONB. A zero duration means invalid arguments.
func ShellArgs(raw json.RawMessage) (string, time.Duration) {
	fields, ok := strictjson.Fields(raw)
	var command string
	if !ok || !strictjson.String(fields["command"], &command) || len(command) > 4096 {
		return "", 0
	}
	seconds := 120
	if n, exists := fields["timeout_s"]; exists {
		if len(fields) != 2 || json.Unmarshal(n, &seconds) != nil || n[0] == 'n' || seconds < 1 || seconds > 300 {
			return "", 0
		}
	} else if len(fields) != 1 {
		return "", 0
	}
	return command, time.Duration(seconds) * time.Second
}

// ShellResult contains only model-visible execution data. The launcher status
// is checked separately so an infrastructure failure cannot look like an exit.
type ShellResult struct {
	Exit      *int   `json:"exit_code"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated"`
	Duration  int64  `json:"duration_ms"`
}

func (r ShellResult) ReplySize() int {
	raw, _ := json.Marshal(r)
	encoded, _ := json.Marshal(string(raw))
	return len(encoded) + 9 // JSONB adds a space after each key and comma.
}

func (r *ShellResult) Fit(limit int) {
	if r.ReplySize() <= limit {
		return
	}
	r.Truncated = true
	stdout, stderr := r.Stdout, r.Stderr
	// Keep as much of each tail as fits with a common per-stream budget.
	lo, hi := 0, max(len(stdout), len(stderr))
	for lo < hi {
		mid := (lo + hi + 1) / 2
		r.Stdout, r.Stderr = stringTail(stdout, mid), stringTail(stderr, mid)
		if r.ReplySize() <= limit {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	r.Stdout, r.Stderr = stringTail(stdout, lo), stringTail(stderr, lo)
}

func stringTail(s string, cap int) string {
	start := max(0, len(s)-cap)
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

type shellCapture struct{ stdout, stderr shellTail }

type shellTail struct {
	data      []byte
	truncated bool
}

func (b *shellTail) Write(p []byte) (int, error) {
	b.data, b.truncated = appendSandboxTail(b.data, p, shellStreamLimit, b.truncated)
	return len(p), nil
}

func (c *shellCapture) result(r Result) (out ShellResult) {
	out.Exit, out.Duration = r.Exit, r.Duration
	if r.Status == "signal" {
		exit := 128 + r.Signal
		out.Exit = &exit
	}
	out.Stdout, out.Stderr = c.stdout.output(), c.stderr.output()
	out.Truncated = c.stdout.truncated || c.stderr.truncated
	return out
}

func (b *shellTail) output() string {
	s := sanitizeSandboxOutput(b.data)
	if len(s) > shellStreamLimit {
		b.truncated = true
		s = stringTail(s, shellStreamLimit)
	}
	return s
}

func appendSandboxTail(data, p []byte, limit int, truncated bool) ([]byte, bool) {
	if n := len(p); n >= limit {
		return append(data[:0], p[n-limit:]...), truncated || len(data)+n > limit
	}
	if drop := len(data) + len(p) - limit; drop > 0 {
		data = data[:copy(data, data[drop:])]
		truncated = true
	}
	return append(data, p...), truncated
}

func sanitizeSandboxOutput(data []byte) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, string(bytes.ToValidUTF8(data, []byte("\uFFFD"))))
}

// LaunchShell shares the prepared leaf, launch/release fence and cleanup path
// with run_tests; only the argv, wall limit and output capture differ.
func (j *Job) LaunchShell(ctx context.Context, command string, timeout time.Duration, start func(func() error) error) (ShellResult, string) {
	var capture shellCapture
	r := j.launch(ctx, []string{"/bin/sh", "-c", command}, timeout, &capture, start)
	if r.Status != "exited" && r.Status != "signal" && r.Status != "timeout" {
		return ShellResult{}, r.Status
	}
	return capture.result(r), r.Status
}

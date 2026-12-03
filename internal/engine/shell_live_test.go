//go:build linux

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionWorkspaceShellStaysOnDefault(t *testing.T) {
	parent := os.Getenv("ARCLET_TEST_RUN_TESTS_CGROUP")
	if parent == "" {
		t.Skip("requires a delegated cgroup v2 parent")
	}
	ctx := t.Context()
	e := newEngine(t, newDB(t), "session-shell", fastLimits())
	fixture, root, home := workspaceBindingFixture(t)
	e.Workspace = fixture.Workspace
	config := filepath.Join(home, "shell.json")
	must(t, os.WriteFile(config, fmt.Appendf(nil, `{"cgroup_parent":%q,"templates":{"probe":{"argv":["/usr/bin/true"]}}}`, parent), 0600))
	must(t, e.RegisterShell(ctx, true, config, root, home, nil))
	for _, mode := range []string{"default", "cwd", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			must(t, e.CreateSession(ctx, mode))
			bound, scope := root, e.Workspace.Scope
			if mode == "cwd" {
				bound, scope = t.TempDir(), "different-root"
			}
			fixtureWorkspacePin(t, e, mode, mode, bound, scope)
			must(t, e.SetSessionToolRule(ctx, mode, shellName, ToolApproved))
			marker := "ran-" + mode
			l, id := workspaceTurn(t, e, mode, "r", shellName, fmt.Sprintf(`{"command":%q}`, "printf x >"+marker))
			defer l.Release(ctx)
			must(t, l.Drive(ctx))
			offered := false
			for _, decl := range e.Model.(*toolModel).reqs[0].Tools {
				offered = offered || decl.Function.Name == shellName
			}
			count := q[int](t, e, `SELECT count(*) FROM arclet_core.intent i JOIN arclet_core.task c ON c.id=i.task_id WHERE c.parent_id=$1 AND i.tool='shell'`, id)
			data, err := os.ReadFile(filepath.Join(root, marker))
			if mode == "default" {
				if !offered || count != 1 || err != nil || string(data) != "x" {
					t.Fatalf("default shell did not launch: offered=%v intents=%d file=%q err=%v", offered, count, data, err)
				}
			} else if offered || count != 0 || !errors.Is(err, os.ErrNotExist) {
				t.Errorf("non-default shell reached startup workspace: offered=%v intents=%d file=%q err=%v", offered, count, data, err)
			}
		})
	}
}

func TestShellLive(t *testing.T) {
	parent := os.Getenv("ARCLET_TEST_RUN_TESTS_CGROUP")
	if parent == "" {
		t.Skip("ARCLET_TEST_RUN_TESTS_CGROUP is not set; a delegated cgroup v2 parent is required")
	}
	if os.Getenv("ARCLET_TEST_DSN") == "" {
		t.Fatal("ARCLET_TEST_DSN is required for the live sandbox test")
	}
	dsn := newDB(t)
	for _, mode := range []string{"off", "approved", "ask", "denied", "timeout", "truncated", "lost_result"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			fixture, root, home := workspaceBindingFixture(t)
			must(t, os.Chmod(root, 0700))
			if mode == "approved" {
				git := filepath.Join(root, ".git")
				must(t, os.Mkdir(git, 0700))
				const original = "[core]\n	bare = false\n"
				config := filepath.Join(git, "config")
				must(t, os.WriteFile(config, []byte(original), 0600))
				t.Cleanup(func() {
					data, err := os.ReadFile(config)
					must(t, err)
					wantEq(t, "top-level git config unchanged", string(data), original)
				})
			}
			file := filepath.Join(home, "run-tests.json")
			must(t, os.WriteFile(file, fmt.Appendf(nil, `{"cgroup_parent":%q,"templates":{"probe":{"argv":["/usr/bin/true"]}}}`, parent), 0600))
			install := func(worker string) *Engine {
				e := newEngine(t, dsn, worker, fastLimits())
				e.Workspace = fixture.Workspace
				must(t, e.RegisterShell(ctx, mode != "off", file, root, home, nil))
				return e
			}
			e := install("before")
			must(t, e.CreateSession(ctx, mode))
			if mode != "off" && mode != "ask" {
				decision := ToolApproved
				if mode == "denied" {
					decision = ToolDenied
				}
				must(t, e.SetSessionToolRule(ctx, mode, "shell", decision))
			}
			command, timeout := `printf x >>ran; echo hi; exit 3`, 120
			switch mode {
			case "approved":
				listener, err := net.Listen("tcp4", "127.0.0.1:0")
				must(t, err)
				defer listener.Close()
				conn, err := net.DialTimeout("tcp4", listener.Addr().String(), time.Second)
				must(t, err)
				must(t, conn.Close())
				outside := filepath.Join(home, "host-only")
				must(t, os.WriteFile(outside, []byte("host original"), 0600))
				t.Cleanup(func() {
					data, err := os.ReadFile(outside)
					must(t, err)
					wantEq(t, "host-only file", string(data), "host original")
				})
				const network = `import socket, sys
s = socket.socket()
s.settimeout(0.5)
try:
    s.connect(('127.0.0.1', int(sys.argv[1])))
except OSError:
    sys.exit(0)
sys.exit(1)`
				command = fmt.Sprintf(`( : > /outside ) 2>/dev/null && exit 91
( : > "%s" ) 2>/dev/null && exit 92
: >/tmp/private-scratch || exit 93
/usr/bin/python3 -c "%s" %d || exit 94
( : > /workspace/.git/config ) 2>/dev/null && exit 95
printf x >>ran; echo hi; exit 3`, outside, network, listener.Addr().(*net.TCPAddr).Port)
			case "timeout":
				command, timeout = `setsid /usr/bin/sleep 45 & wait`, 3
			case "truncated":
				command = `head -c 70000 /dev/zero | tr '\000' x; printf stdout-tail; { head -c 70000 /dev/zero | tr '\000' y; printf stderr-tail; } >&2`
			}
			args := fmt.Sprintf(`{"command":%q,"timeout_s":%d}`, command, timeout)
			model := &toolModel{step: oneRound(callJSON("c", "shell", args))}
			if mode == "truncated" {
				step := model.step
				model.step = func(msgs []wireMsg) (string, string) {
					if len(msgs) > 1 {
						return "done", ""
					}
					return step(msgs)
				}
			}
			e.Model = model
			id, err := e.SubmitTurn(ctx, mode, "r", "run fixture", "")
			must(t, err)
			l, err := e.Acquire(ctx, mode)
			must(t, err)
			if mode == "off" || mode == "denied" {
				must(t, l.Drive(ctx))
				for _, d := range model.reqs[0].Tools {
					if d.Function.Name == "shell" {
						t.Fatal("disabled shell was offered")
					}
				}
				wantJSON(t, e, id, `{"text":"c={\"error\":\"tool not offered\"}"}`)
				wantEq(t, "intents", q[int](t, e, `SELECT count(*) FROM arclet_core.intent i JOIN arclet_core.task t ON t.id=i.task_id WHERE t.session_id=$1`, mode), 0)
				return
			}
			for range 2 {
				turn, err := l.pick(ctx)
				must(t, err)
				if turn == nil || turn.id != id {
					t.Fatal("turn not picked")
				}
				must(t, l.runAdmission(ctx, turn))
			}
			child := q[int64](t, e, `SELECT id FROM arclet_core.task WHERE parent_id=$1`, id)
			const leafQuery = `SELECT args->>'leaf' FROM arclet_core.intent WHERE task_id=$1 AND tool='shell' AND replay='unsafe'`
			assertAbsent := func(path string) {
				t.Helper()
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expected %s to be absent: %v", path, err)
				}
			}
			var sleepPID string
			switch mode {
			case "ask":
				must(t, l.Drive(ctx))
				assertAbsent(filepath.Join(root, "ran"))
				wantEq(t, "no intent before approval", q[int](t, e, `SELECT count(*) FROM arclet_core.intent WHERE task_id=$1`, child), 0)
				approval, err := e.PendingApproval(ctx, mode, "r")
				must(t, err)
				var d approvalDescriptor
				must(t, json.Unmarshal(approval, &d))
				st, err := e.Signal(ctx, mode, "r", "fixture", d.Task, d.Wait, d.Name, d.Bind, "allow_once")
				must(t, err)
				wantEq(t, "approval receipt", st, Delivered)
			case "timeout":
				drive := make(chan error, 1)
				go func() { drive <- l.Drive(ctx); close(drive) }()
				defer func() { cancel(); <-drive }()
				waitFor(t, "descendant running inside committed cgroup", 12*time.Second, func() bool {
					leaf := q[string](t, e, `SELECT COALESCE((`+leafQuery+`), '')`, child)
					if leaf == "" {
						return false
					}
					data, _ := os.ReadFile(filepath.Join(parent, leaf, "cgroup.procs"))
					for _, pid := range strings.Fields(string(data)) {
						comm, _ := os.ReadFile(filepath.Join("/proc", pid, "comm"))
						if string(comm) == "sleep\n" {
							sleepPID = pid
							return true
						}
					}
					return false
				})
				must(t, <-drive)
			case "lost_result":
				p, err := l.pick(ctx)
				must(t, err)
				if p == nil || p.id != child {
					t.Fatal("shell child not picked")
				}
				out, err := l.runTool(ctx, p) // Leave the result uncommitted.
				must(t, err)
				if !strings.Contains(string(out.result), `"hi\n"`) {
					t.Fatalf("shell did not run before lost result: %s", out.result)
				}
				wantEq(t, "uncommitted result", q[bool](t, e, `SELECT result IS NULL FROM arclet_core.task WHERE id=$1`, child), true)
				expire(t, e, mode)
				e = install("after")
				e.Model = &toolModel{step: model.step}
				l, err = e.Acquire(ctx, mode)
				must(t, err)
			}
			if mode != "timeout" {
				must(t, l.Drive(ctx))
			}
			assertAbsent(filepath.Join(parent, q[string](t, e, leafQuery, child)))
			if mode == "approved" || mode == "ask" || mode == "lost_result" {
				data, err := os.ReadFile(filepath.Join(root, "ran"))
				must(t, err)
				wantEq(t, "workspace effect exactly once", string(data), "x")
			}
			if mode == "lost_result" {
				wantJSON(t, e, child, interruptedResult)
				return
			}
			var result struct {
				Exit      *int   `json:"exit_code"`
				Stdout    string `json:"stdout"`
				Stderr    string `json:"stderr"`
				Truncated bool   `json:"truncated"`
				Duration  int64  `json:"duration_ms"`
			}
			raw := rawResult(t, e, child)
			must(t, json.Unmarshal([]byte(raw), &result))
			wantEq(t, "paired model reply", model.reqs[1].Messages[2].Content, raw)
			switch mode {
			case "timeout":
				if result.Exit != nil || result.Duration < 2900 || result.Duration > 5500 {
					t.Fatalf("unexpected timeout result: %s", raw)
				}
				assertAbsent(filepath.Join("/proc", sleepPID))
			case "truncated":
				if result.Exit == nil || *result.Exit != 0 || !result.Truncated || len(result.Stdout) > 64<<10 || len(result.Stderr) > 64<<10 ||
					!strings.HasSuffix(result.Stdout, "stdout-tail") || !strings.HasSuffix(result.Stderr, "stderr-tail") {
					t.Fatalf("unexpected truncation: exit=%v truncated=%t stdout_bytes=%d stderr_bytes=%d", result.Exit, result.Truncated, len(result.Stdout), len(result.Stderr))
				}
			default:
				if result.Exit == nil || *result.Exit != 3 || result.Stdout != "hi\n" || result.Stderr != "" || result.Truncated {
					t.Fatalf("unexpected shell result: %s", raw)
				}
			}
		})
	}
}

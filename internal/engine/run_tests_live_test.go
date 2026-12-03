//go:build linux

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/sandbox"
)

func TestMain(m *testing.M) {
	// The production launcher mounts and re-execs /proc/self/exe as the guest.
	if code, guest := sandbox.RunTestsGuest(os.Args[1:]); guest {
		os.Exit(code)
	}
	os.Exit(m.Run())
}

func TestSessionWorkspaceRunTestsStaysOnDefault(t *testing.T) {
	parent := os.Getenv("ARCLET_TEST_RUN_TESTS_CGROUP")
	if parent == "" {
		t.Skip("requires a delegated cgroup v2 parent")
	}
	ctx := t.Context()
	e := newEngine(t, newDB(t), "session-run-tests", fastLimits())
	fixture, root, home := workspaceBindingFixture(t)
	e.Workspace = fixture.Workspace
	config := filepath.Join(home, "run-tests.json")
	must(t, os.WriteFile(config, []byte(fmt.Sprintf(`{"cgroup_parent":%q,"templates":{"probe":{"argv":["/usr/bin/dash","-c","printf workspace-test-ran"]}}}`, parent)), 0600))
	must(t, e.RegisterRunTests(ctx, config, root, home, nil))
	tool := e.Tools[runTestsName]
	if e.runTests.authority(tool) == "" {
		t.Fatal("sandbox fixture is not qualified")
	}
	for _, mode := range []string{"default", "cwd", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			must(t, e.CreateSession(ctx, mode))
			if mode == "cwd" {
				fixtureWorkspacePin(t, e, mode, mode, t.TempDir(), "different-root")
			} else {
				fixtureWorkspacePin(t, e, mode, mode, root, e.Workspace.Scope)
			}
			l, id := workspaceTurn(t, e, mode, "r", "run_tests", `{"name":"probe"}`)
			defer l.Release(ctx)
			must(t, l.Drive(ctx))
			count := q[int](t, e, `SELECT count(*) FROM arclet_core.intent i JOIN arclet_core.task c ON c.id=i.task_id WHERE c.parent_id=$1`, id)
			offered := false
			for _, decl := range e.Model.(*toolModel).reqs[0].Tools {
				offered = offered || decl.Function.Name == runTestsName
			}
			if mode == "default" {
				wantEq(t, "default tool offered", offered, true)
				wantEq(t, "one default launch", count, 1)
				if !strings.Contains(rawResult(t, e, workspaceChild(t, e, id)), "workspace-test-ran") {
					t.Error("default template did not execute")
				}
			} else if offered || count != 0 {
				t.Errorf("non-default binding reached startup sandbox: offered=%v intents=%d", offered, count)
			}
		})
	}
}

func TestRunTestsLive(t *testing.T) {
	parent := os.Getenv("ARCLET_TEST_RUN_TESTS_CGROUP")
	if parent == "" {
		t.Skip("ARCLET_TEST_RUN_TESTS_CGROUP is not set; a delegated cgroup v2 parent is required")
	}
	if os.Getenv("ARCLET_TEST_DSN") == "" {
		t.Fatal("ARCLET_TEST_DSN is required for the live sandbox test")
	}
	dsn := newDB(t)
	for _, name := range []string{"exit", "stop"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			e := newEngine(t, dsn, "worker", fastLimits())
			fixture, root, home := workspaceBindingFixture(t)
			e.Workspace = fixture.Workspace
			// The guest UID could write here but for the read-only mount.
			must(t, os.Chmod(root, 0777))
			file := filepath.Join(home, "run-tests.json")
			// Invoke sleep inside the guest: on Ubuntu 26.04 it is a symlink
			// into /usr/lib, not an eligible top-level template executable.
			raw := fmt.Sprintf(`{"cgroup_parent":%q,"templates":{"exit":{"argv":["/usr/bin/dash","-c",%q]},"stop":{"argv":["/usr/bin/dash","-c","exec /usr/bin/sleep 60"]}}}`, parent,
				`if ( : > /workspace/writable ) 2>/dev/null; then exit 99; fi; printf workspace-read-only; exit 3`)
			must(t, os.WriteFile(file, []byte(raw), 0600))
			off, stage, err := sandbox.CheckRunTests(file, root, home, nil)
			if off != "" || err != nil {
				t.Fatalf("sandbox qualification: off=%q stage=%q err=%v", off, stage, err)
			}
			must(t, e.RegisterRunTests(ctx, file, root, home, nil))
			model := &toolModel{step: oneRound(callJSON("c1", "run_tests", fmt.Sprintf(`{"name":%q}`, name)))}
			e.Model = model
			must(t, e.CreateSession(ctx, name))
			id, err := e.SubmitTurn(ctx, name, "r", "run fixture", "")
			must(t, err)
			l, err := e.Acquire(ctx, name)
			must(t, err)
			for range 2 { // Persist the offer, then spawn the real tool child.
				turn, err := l.pick(ctx)
				must(t, err)
				if turn == nil || turn.id != id {
					t.Fatal("turn not picked")
				}
				must(t, l.runAdmission(ctx, turn))
			}
			child := q[int64](t, e, `SELECT id FROM arclet_core.task WHERE parent_id=$1`, id)
			const leafQuery = `SELECT args->>'leaf' FROM arclet_core.intent WHERE task_id=$1 AND tool='run_tests'`
			assertAbsent := func(path string) {
				t.Helper()
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expected %s to be absent: %v", path, err)
				}
			}
			if name == "exit" {
				must(t, l.Drive(ctx))
				var result struct {
					Status string `json:"status"`
					Exit   *int   `json:"exit_code"`
					Output string `json:"output"`
				}
				raw := rawResult(t, e, child)
				must(t, json.Unmarshal([]byte(raw), &result))
				if result.Status != "exited" || result.Exit == nil || *result.Exit != 3 || result.Output != "workspace-read-only" {
					t.Fatalf("unexpected runner result: %s", raw)
				}
				wantEq(t, "model reply", model.reqs[1].Messages[2].Content, raw)
				assertAbsent(filepath.Join(parent, q[string](t, e, leafQuery, child)))
				assertAbsent(filepath.Join(root, "writable"))
				return
			}

			drive := make(chan struct{})
			var driveErr error
			go func() {
				driveErr = l.Drive(ctx)
				close(drive)
			}()
			defer func() {
				cancel()
				<-drive
			}()
			var leaf, sleepPID string
			waitFor(t, "sleep running in its committed cgroup", 20*time.Second, func() bool {
				name := q[string](t, e, `SELECT COALESCE((`+leafQuery+`), '')`, child)
				if name == "" {
					return false
				}
				leaf = filepath.Join(parent, name)
				data, err := os.ReadFile(filepath.Join(leaf, "cgroup.procs"))
				if err != nil {
					return false
				}
				for _, pid := range strings.Fields(string(data)) {
					comm, _ := os.ReadFile(filepath.Join("/proc", pid, "comm"))
					if string(comm) == "sleep\n" {
						sleepPID = pid
						return true
					}
				}
				return false
			})
			api := newEngine(t, dsn, "api", fastLimits())
			must(t, api.Cancel(ctx, name, "r"))
			select {
			case <-drive:
				must(t, driveErr)
			case <-ctx.Done():
				t.Fatal("Stop did not drain the running sandbox")
			}
			wantJSON(t, e, child, `{"cancelled":true}`)
			wantJSON(t, e, id, `{"cancelled":true}`)
			// A populated cgroup cannot be removed. Also verify the observed
			// sleep process is gone and the persisted intent cannot run again.
			assertAbsent(leaf)
			assertAbsent(filepath.Join("/proc", sleepPID))
			input := q[json.RawMessage](t, e, `SELECT input FROM arclet_core.task WHERE id=$1`, child)
			replay, err := l.runTool(ctx, &task{id: child, parent: &id, input: input})
			must(t, err)
			wantEq(t, "replay result", canonical(string(replay.result)), canonical(interruptedResult))
			wantEq(t, "unchanged intent leaf", filepath.Join(parent, q[string](t, e, leafQuery, child)), leaf)
			assertAbsent(leaf)
		})
	}
}

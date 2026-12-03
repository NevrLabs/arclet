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

	"github.com/NevrLabs/arclet/internal/memory"
	"github.com/NevrLabs/arclet/internal/sandbox"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/jackc/pgx/v5"
)

const markerRefusal = `{"error":"redaction_placeholder"}`

func TestRedactionGuardPending(t *testing.T) {
	ctx := t.Context()
	e, root, home := newWorkspaceWriteTestEngine(t, true, nil)
	must(t, e.BindStandingMemory(ctx, home, func() bool { return true }))
	var shell, peer int
	e.Tools[shellName] = schemaTool("unsafe", func(context.Context, json.RawMessage, string) (any, error) {
		shell++
		return "unexpected shell effect", nil
	})
	must(t, e.SetMCPTools(map[string]Tool{"mcp__fixture__probe": schemaTool("unsafe", func(context.Context, json.RawMessage, string) (any, error) {
		peer++
		return "unexpected peer effect", nil
	})}))
	const canary = "fixture-hidden-value"
	key := make([]byte, 32)
	origin, err := secrets.ParseProviderOrigin("https://example.com", false)
	must(t, err)
	must(t, secrets.Set(ctx, e.Pool, key, "fixture", origin, []byte(canary)))
	clearKey, err := e.BindRedaction(ctx, key)
	must(t, err)
	defer clearKey()
	file := filepath.Join(root, "note.txt")
	const before = "hidden=" + canary + "\nanchor=old\n"
	must(t, os.WriteFile(file, []byte(before), 0600))
	for _, tc := range []struct{ name, tool, args string }{
		{"write", "write_file", `{"path":"note.txt","content":"before \u005bREDACTED:secret] after"}`},
		{"edit", "edit_file", `{"path":"note.txt","old_string":"anchor=old","new_string":"anchor=[REDACTED:credential]"}`},
		{"shell", shellName, `{"command":"printf '%s' '[REDACTED:secret]'"}`},
		{"mcp", "mcp__fixture__probe", `{"nested":[{"x\u005bREDACTED:credential]y":1}]}`},
		{"memory", "memory", `{"action":"add","kind":"memory","text":"copy [REDACTED:secret]"}`},
		{"memory-invalid", "memory", `{"unexpected":["copy [REDACTED:secret]"]}`},
		{"editor", editorToolName, `{"nested":["copy [REDACTED:secret]"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() { must(t, os.WriteFile(file, []byte(before), 0600)) })
			must(t, e.CreateSession(ctx, tc.name))
			if tc.name == "shell" {
				must(t, e.SetSessionToolRule(ctx, tc.name, shellName, ToolApproved))
			}
			m := &toolModel{step: oneRound(callJSON("fixture-call", tc.tool, tc.args))}
			e.Model = m
			l, err := e.Acquire(ctx, tc.name)
			must(t, err)
			defer l.Release(ctx)
			id := submitContextTurn(t, e, l, "r", "probe", "")
			if tc.name != "editor" {
				offered := false
				for _, tool := range m.reqs[0].Tools {
					offered = offered || tool.Function.Name == tc.tool
				}
				wantEq(t, "fixture offered the tool", offered, true)
			}
			wantGuardReply(t, m, "fixture-call")
			wantEq(t, "tool children (including approval waits)", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE parent_id=$1`, id), 0)
			wantEq(t, "tool intents", q[int](t, e, `SELECT count(*) FROM arclet_core.intent i JOIN arclet_core.task t ON t.id=i.task_id WHERE t.session_id=$1`, tc.name), 0)
			data, err := os.ReadFile(file)
			must(t, err)
			wantEq(t, "file unchanged", string(data), before)
		})
	}
	wantEq(t, "shell invocations", shell, 0)
	wantEq(t, "peer invocations", peer, 0)
	wantEq(t, "memory revision", q[int](t, e, `SELECT revision FROM arclet_core.standing_memory`), 0)

	// The clean edit is generated only after the model sees a masked file.
	e.Tools["fixture_read"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
		b, err := os.ReadFile(file)
		return string(b), err
	})
	e.Model = &toolModel{step: func(msgs []wireMsg) (string, string) {
		if len(msgs) == 1 {
			return "", "[" + callJSON("read", "fixture_read", `{}`) + "]"
		}
		if msg := msgs[len(msgs)-1]; msg.ToolCallID == "read" {
			if !strings.Contains(msg.Content, "hidden=[REDACTED:secret]") || strings.Contains(msg.Content, canary) {
				t.Error("edit control did not see the masked line")
			}
			return "", "[" + callJSON("edit", "edit_file", `{"path":"note.txt","old_string":"anchor=old","new_string":"anchor=new [REDACTED:other]"}`) + "]"
		}
		return "done", ""
	}}
	must(t, e.CreateSession(ctx, "clean"))
	l, err := e.Acquire(ctx, "clean")
	must(t, err)
	defer l.Release(ctx)
	id := submitContextTurn(t, e, l, "r", "edit the anchor", "")
	wantEq(t, "clean edit written", q[bool](t, e, `SELECT EXISTS (SELECT 1 FROM arclet_core.task WHERE parent_id=$1 AND result='{"status":"written"}')`, id), true)
	data, err := os.ReadFile(file)
	must(t, err)
	wantEq(t, "hidden line preserved", string(data), "hidden="+canary+"\nanchor=new [REDACTED:other]\n")
}

func wantGuardReply(t *testing.T, m *toolModel, call string) {
	t.Helper()
	if len(m.reqs) != 2 {
		t.Errorf("model requests = %d, want one paired refusal", len(m.reqs))
		return
	}
	msg := m.reqs[1].Messages[len(m.reqs[1].Messages)-1]
	wantEq(t, "refusal call ID", msg.ToolCallID, call)
	wantEq(t, "refusal result", canonical(msg.Content), markerRefusal)
}

func TestRedactionGuardDirect(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t, newDB(t), "direct", fastLimits())
	calls := 0
	e.Tools["fixture_tool"] = schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
		calls++
		return "ran", nil
	})
	must(t, e.CreateSession(ctx, "direct"))
	l, err := e.Acquire(ctx, "direct")
	must(t, err)
	defer l.Release(ctx)
	for _, tc := range []struct{ name, args, want string }{
		{"nested", `{"x":[["\u005bREDACTED:credential\u005d"]]}`, markerRefusal},
		{"key", `{"before [REDACTED:secret] after":true}`, markerRefusal},
		{"prefix", `{"x":"[REDACTED:secret"}`, `"ran"`},
		{"quoted-syntax", `{"x":"\\u005bREDACTED:secret]"}`, `"ran"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, err := e.Submit(ctx, "direct", tc.name, "tool", toolInput{Tool: "fixture_tool", Args: json.RawMessage(tc.args)})
			must(t, err)
			must(t, l.Drive(ctx))
			wantJSON(t, e, id, tc.want)
			count := 1
			if tc.want == markerRefusal {
				count = 0
			}
			wantEq(t, "direct intent count", q[int](t, e, `SELECT count(*) FROM arclet_core.intent WHERE task_id=$1`, id), count)
		})
	}
	wantEq(t, "only clean direct invocations", calls, 2)
	t.Run("write_file", func(t *testing.T) {
		ctx := t.Context()
		e, root, _ := newWorkspaceWriteTestEngine(t, true, nil)
		file := filepath.Join(root, "note.txt")
		must(t, os.WriteFile(file, []byte("original"), 0600))
		must(t, e.CreateSession(ctx, "direct"))
		id, err := e.Submit(ctx, "direct", "r", "tool", toolInput{
			Tool: "write_file", Args: json.RawMessage(`{"path":"note.txt","content":"[REDACTED:secret]"}`),
		})
		must(t, err)
		l, err := e.Acquire(ctx, "direct")
		must(t, err)
		defer l.Release(ctx)
		must(t, l.Drive(ctx))
		wantJSON(t, e, id, markerRefusal)
		wantEq(t, "no children", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE parent_id=$1`, id), 0)
		wantEq(t, "no intents", q[int](t, e, `SELECT count(*) FROM arclet_core.intent`), 0)
		data, err := os.ReadFile(file)
		must(t, err)
		wantEq(t, "file unchanged", string(data), "original")
	})
}

// Seed a child as a pre-upgrade worker would, retaining its actual offer and
// checkpoint but bypassing the new pending-call boundary during setup only.
func legacyGuardChild(t *testing.T, l *Lease, tool, args string) *task {
	t.Helper()
	ctx := t.Context()
	e := l.e
	e.Model = &toolModel{step: oneRound(callJSON("c", tool, args))}
	id, err := e.SubmitTurn(ctx, l.Session, "r", "legacy fixture", "")
	must(t, err)
	root, err := l.pick(ctx)
	must(t, err)
	if root == nil || root.id != id {
		t.Fatal("legacy root not picked")
	}
	must(t, l.runAdmission(ctx, root))
	root, err = l.pick(ctx)
	must(t, err)
	if root == nil || root.id != id {
		t.Fatal("checkpointed root not picked")
	}
	var st turnState
	must(t, json.Unmarshal(root.cp, &st))
	if len(st.Pending) != 1 || st.Pending[0].Function.Arguments != args || st.Offered[tool] == "" {
		t.Fatal("legacy fixture lacks original call and offer")
	}
	must(t, l.finish(ctx, root, Spawn(st, "tool", toolInput{
		Tool: tool, Call: callDigest("c"), Args: json.RawMessage(args), Authority: st.Offered[tool],
	}), nil))
	child, err := l.pick(ctx)
	must(t, err)
	if child == nil || child.parent == nil || *child.parent != id {
		t.Fatal("legacy child not picked")
	}
	return child
}

func TestRedactionGuardPriorIntent(t *testing.T) {
	for _, name := range []string{"memory", "mcp"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			e := newEngine(t, newDB(t), "prior-intent", fastLimits())
			home := t.TempDir()
			must(t, os.Chmod(home, 0700))
			must(t, e.BindStandingMemory(ctx, home, func() bool { return true }))
			must(t, e.CreateSession(ctx, name))
			peerCalls := 0
			tool, args := memory.ToolName, `{"action":"add","kind":"memory","text":"copy [REDACTED:secret]"}`
			if name == "mcp" {
				tool, args = "mcp__fixture__probe", `{"text":"copy [REDACTED:credential]"}`
				// A safe MCP intent with a matching registration and offer would replay
				// without the marker guard. An unsafe fixture could pass for free.
				must(t, e.SetMCPTools(map[string]Tool{tool: schemaTool("safe", func(context.Context, json.RawMessage, string) (any, error) {
					peerCalls++
					return "unexpected replay", nil
				})}))
			}
			l, err := e.Acquire(ctx, name)
			must(t, err)
			defer l.Release(ctx)
			child := legacyGuardChild(t, l, tool, args)
			key := fmt.Sprintf("%s:%d", name, child.id)
			if name == "memory" {
				// Publish and grant the original approval, then commit the intent
				// through the old prepare path without applying it.
				var in toolInput
				must(t, json.Unmarshal(child.input, &in))
				must(t, l.runStandingWrite(ctx, child, in))
				raw, err := e.PendingApproval(ctx, name, "r")
				must(t, err)
				var d approvalDescriptor
				must(t, json.Unmarshal(raw, &d))
				st, err := e.Signal(ctx, name, "r", memorySender(), d.Task, d.Wait, d.Name, d.Bind, "allow_once")
				must(t, err)
				wantEq(t, "original approval granted", st, Delivered)
				woken, err := l.pick(ctx)
				must(t, err)
				if woken == nil || woken.id != child.id || !woken.approvalWake() {
					t.Fatal("original memory child did not wake")
				}
				child = woken
				must(t, l.Commit(ctx, func(tx pgx.Tx) error {
					out, err := l.standingWrite(ctx, tx, child, in, false)
					if err == nil && out.kind != outNoop {
						return errors.New("legacy memory preparation did not commit an intent")
					}
					return err
				}))
			} else {
				_, err := e.Pool.Exec(ctx, `INSERT INTO arclet_core.intent(task_id,tool,tool_version,replay,args,op_key)
					VALUES ($1,$2,1,'safe',$3,$4)`, child.id, tool, json.RawMessage(args), key)
				must(t, err)
			}
			intent := q[string](t, e, `SELECT args::text FROM arclet_core.intent WHERE task_id=$1 AND op_key=$2`, child.id, key)
			must(t, l.Release(ctx))
			next, err := e.Acquire(ctx, name)
			must(t, err)
			defer next.Release(ctx)
			must(t, next.Drive(ctx))
			wantJSON(t, e, child.id, interruptedResult)
			wantEq(t, "memory revision unchanged", q[int64](t, e, `SELECT revision FROM arclet_core.standing_memory`), int64(0))
			wantEq(t, "peer not called", peerCalls, 0)
			approval, err := e.PendingApproval(ctx, name, "r")
			must(t, err)
			wantEq(t, "no pending approval", len(approval), 0)
			wantEq(t, "no new approval phase", q[int](t, e, `SELECT phase FROM arclet_core.task WHERE id=$1`, child.id), child.phase)
			wantEq(t, "only the original child", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE session_id=$1 AND parent_id IS NOT NULL`, name), 1)
			wantEq(t, "original intent unchanged", q[string](t, e, `SELECT args::text FROM arclet_core.intent WHERE task_id=$1 AND op_key=$2`, child.id, key), intent)
		})
	}
}

func allowGuardWrite(t *testing.T, e *Engine, l *Lease, child *task, in toolInput) *task {
	t.Helper()
	ctx := t.Context()
	out, err := l.prepareWorkspaceWrite(ctx, child, in, false)
	must(t, err)
	if out.kind != outSleep {
		t.Fatal("legacy write did not prepare an approval")
	}
	must(t, l.finish(ctx, child, out, nil))
	raw, err := e.PendingApproval(ctx, l.Session, "r")
	must(t, err)
	var d approvalDescriptor
	must(t, json.Unmarshal(raw, &d))
	st, err := e.Signal(ctx, l.Session, "r", "reviewer", d.Task, d.Wait, d.Name, d.Bind, "allow_once")
	must(t, err)
	wantEq(t, "legacy approval receipt", st, Delivered)
	woken, err := l.pick(ctx)
	must(t, err)
	if woken == nil || woken.id != child.id || !woken.approvalWake() {
		t.Fatal("legacy approval did not wake the original child")
	}
	return woken
}

func TestRedactionGuardWorkspaceRecovery(t *testing.T) {
	for _, mode := range []string{"auto", "approval"} {
		for _, point := range []string{"intent_ack", "renamed", "conflict", "approval_without_intent"} {
			if mode == "auto" && point == "approval_without_intent" {
				continue
			}
			t.Run(mode+"/"+point, func(t *testing.T) {
				ctx := t.Context()
				lost := errors.New("fixture interrupted before result")
				drive, cancel := context.WithCancelCause(ctx)
				defer cancel(nil)
				var stages, renames, hits int
				e, root, _ := newWorkspaceWriteTestEngine(t, mode == "auto", func(_ context.Context, event, _ string) error {
					if event == "staged" {
						stages++
					}
					if event == "renamed" {
						renames++
					}
					if hits == 0 && (event == point || point == "conflict" && event == "intent_ack") {
						hits++
						cancel(lost)
						return lost
					}
					return nil
				})
				file := filepath.Join(root, "note.txt")
				wantBytes := "before"
				must(t, os.WriteFile(file, []byte(wantBytes), 0600))
				must(t, e.CreateSession(ctx, "legacy"))
				l, err := e.Acquire(ctx, "legacy")
				must(t, err)
				defer l.Release(ctx)
				const args = `{"path":"note.txt","old_string":"before","new_string":"[REDACTED:secret]"}`
				child := legacyGuardChild(t, l, "edit_file", args)
				var in toolInput
				must(t, json.Unmarshal(child.input, &in))
				if mode == "approval" {
					child = allowGuardWrite(t, e, l, child, in)
				}
				want := markerRefusal
				intent := ""
				if point == "approval_without_intent" {
					must(t, l.runAdmission(ctx, child))
				} else {
					if mode == "auto" {
						_, err = l.prepareWorkspaceWrite(drive, child, in, false)
					} else {
						err = l.resumeWorkspaceWrite(drive, child, in, false)
					}
					if !errors.Is(err, lost) || hits != 1 {
						t.Fatalf("legacy attempt did not reach fault boundary: %v", err)
					}
					wantEq(t, "unsettled result", rawResult(t, e, child.id), "")
					intent = q[string](t, e, `SELECT args::text FROM arclet_core.intent WHERE task_id=$1`, child.id)
					want = interruptedResult
					switch point {
					case "renamed":
						want, wantBytes = `{"status":"written"}`, "[REDACTED:secret]"
					case "conflict":
						want, wantBytes = `{"error":"workspace_conflict","interrupted":true}`, "external edit"
						must(t, os.WriteFile(file, []byte(wantBytes), 0600))
					}
					beforeInfo, err := os.Stat(file)
					must(t, err)
					oldStages, oldRenames := stages, renames
					must(t, l.Release(ctx))
					next, err := e.Acquire(ctx, "legacy")
					must(t, err)
					defer next.Release(ctx)
					must(t, next.Drive(ctx))
					afterInfo, err := os.Stat(file)
					must(t, err)
					wantEq(t, "same pre/post-image inode", os.SameFile(beforeInfo, afterInfo), true)
					wantEq(t, "zero new stages", stages, oldStages)
					wantEq(t, "zero new renames", renames, oldRenames)
					if point == "intent_ack" || mode == "auto" && point == "renamed" {
						// A never-applied auto intent stays pending. Approval/v1 has
						// no journal; its interrupted intent remains unresolved.
						journal := "pending"
						if mode == "approval" {
							journal = ""
						} else if point == "renamed" {
							journal = "applied"
						}
						wantEq(t, "journal disposition or none", q[string](t, e, `SELECT coalesce((SELECT u.disposition
							FROM arclet_core.workspace_undo u JOIN arclet_core.intent i USING(op_key) WHERE i.task_id=$1),'')`, child.id), journal)
					}
				}
				wantJSON(t, e, child.id, want)
				wantEq(t, "intact intent or none", q[string](t, e, `SELECT coalesce((SELECT args::text FROM arclet_core.intent WHERE task_id=$1),'')`, child.id), intent)
				b, err := os.ReadFile(file)
				must(t, err)
				wantEq(t, "workspace bytes", string(b), wantBytes)
			})
		}
	}
}

func TestRedactionGuardJobs(t *testing.T) {
	parent := os.Getenv("ARCLET_TEST_RUN_TESTS_CGROUP")
	if parent == "" {
		t.Skip("requires delegated sandbox cgroup")
	}
	ctx := t.Context()
	e := newEngine(t, newDB(t), "jobs", fastLimits())
	fixture, root, home := workspaceBindingFixture(t)
	e.Workspace = fixture.Workspace
	file := filepath.Join(home, "run-tests.json")
	must(t, os.WriteFile(file, fmt.Appendf(nil, `{"cgroup_parent":%q,"templates":{"probe":{"argv":["/usr/bin/dash","-c","printf clean-suite"]}}}`, parent), 0600))
	must(t, e.RegisterRunTests(ctx, file, root, home, nil))
	if e.runTests.config == nil {
		t.Fatal("run_tests fixture not registered")
	}
	const blocked = `{"name":"[REDACTED:credential]"}`
	for _, tc := range []struct{ name, args string }{{"invalid", blocked}, {"allowed", `{"name":"probe"}`}} {
		t.Run(tc.name, func(t *testing.T) {
			must(t, e.CreateSession(ctx, tc.name))
			l, err := e.Acquire(ctx, tc.name)
			must(t, err)
			defer l.Release(ctx)
			m := &toolModel{step: oneRound(callJSON("c", runTestsName, tc.args))}
			e.Model = m
			id := submitContextTurn(t, e, l, "r", "test", "")
			if tc.name == "invalid" {
				wantGuardReply(t, m, "c")
				wantEq(t, "no test children", q[int](t, e, `SELECT count(*) FROM arclet_core.task WHERE parent_id=$1`, id), 0)
			} else {
				wantEq(t, "allowlisted suite executed", q[string](t, e, `SELECT result->>'output' FROM arclet_core.task WHERE parent_id=$1`, id), "clean-suite")
			}
		})
	}
	// A legacy intent with a real, still-present owned leaf. A direct task is
	// deliberately used here: normal run_tests refuses direct starts before
	// suite validation, but cleanup must not depend on launch eligibility.
	for _, name := range []string{runTestsName, shellName} {
		t.Run(name+"/recovery", func(t *testing.T) {
			must(t, e.CreateSession(ctx, name))
			if name == shellName {
				// Control: existing shell recovery also cleans this leaf without the guard.
				e.shell = &shellRegistration{home: home}
			}
			id, err := e.Submit(ctx, name, "r", "tool", toolInput{Tool: name, Args: json.RawMessage(blocked)})
			must(t, err)
			plan := e.runTests.config.NewPlan(home, "fixture", []string{"/usr/bin/dash", "-c", "printf unexpected"})
			job, err := e.runTests.config.Prepare(&plan)
			must(t, err)
			defer job.Cleanup()
			if name == shellName {
				plan.Profile = sandbox.ShellProfile
			}
			leaf := filepath.Join(parent, plan.Leaf)
			_, err = os.Stat(leaf)
			must(t, err)
			_, err = e.Pool.Exec(ctx, `INSERT INTO arclet_core.intent(task_id,tool,tool_version,replay,args,op_key) VALUES ($1,$2,1,'unsafe',$3,$4)`,
				id, name, plan, fmt.Sprintf("%s:%d", name, id))
			must(t, err)
			l, err := e.Acquire(ctx, name)
			must(t, err)
			defer l.Release(ctx)
			must(t, l.Drive(ctx))
			wantJSON(t, e, id, interruptedResult)
			_, err = os.Stat(leaf)
			wantEq(t, "prior cgroup removed", errors.Is(err, os.ErrNotExist), true)
			wantEq(t, "original leaf identity retained", q[string](t, e, `SELECT args->>'leaf' FROM arclet_core.intent WHERE task_id=$1`, id), plan.Leaf)
		})
	}
}

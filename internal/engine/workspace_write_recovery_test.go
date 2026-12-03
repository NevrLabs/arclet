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

	"github.com/NevrLabs/arclet/internal/workspace"
	"github.com/jackc/pgx/v5"
)

func newWorkspaceWriteTestEngine(t *testing.T, journal bool, observe func(context.Context, string, string) error) (*Engine, string, string) {
	t.Helper()
	e := newEngine(t, newDB(t), "workspace-write-test", fastLimits())
	fixture, root, home := workspaceBindingFixture(t)
	e.Workspace = fixture.Workspace
	if journal {
		must(t, os.Chmod(home, 0700))
		must(t, e.BindStandingMemory(t.Context(), home, func() bool { return false }))
	}
	closeRoot, err := e.RegisterWorkspaceWrites(root, func() bool { return true }, observe)
	must(t, err)
	t.Cleanup(func() { must(t, closeRoot()) })
	return e, root, home
}

func TestWorkspaceWriteRecovery(t *testing.T) {
	const (
		session = "recovery"
		request = "r"
		name    = "note.txt"
		before  = "alpha\nbefore\nomega\n"
		after   = "alpha\nafter\nomega\n"
	)
	for _, mode := range []string{"journaled", "approval"} {
		t.Run(mode, func(t *testing.T) {
			journal := mode == "journaled"
			for _, point := range []string{"intent_ack", "renamed", "staged"} {
				t.Run(point, func(t *testing.T) {
					ctx := t.Context()
					driveCtx, loseDrive := context.WithCancelCause(ctx)
					defer loseDrive(nil)
					lost := errors.New("injected loss of workspace write attempt")
					var target string
					var replacement os.FileInfo
					var hits, stages, renames int
					third := before
					if !journal {
						// The legacy approval/v1 pre-image binds bytes and metadata,
						// not the leaf inode (write-tools-design.md §2).
						third = "third-party bytes\n"
					}
					e, root, _ := newWorkspaceWriteTestEngine(t, journal, func(_ context.Context, event, _ string) error {
						switch event {
						case "staged":
							stages++
						case "renamed":
							renames++
						}
						if event != point {
							return nil
						}
						hits++
						if point == "staged" {
							// Replace rather than edit in place: the journaled case
							// leaves bytes and mode identical but changes the inode.
							tmp := target + ".third"
							must(t, os.WriteFile(tmp, []byte(third), 0600))
							must(t, os.Chmod(tmp, 0600))
							var err error
							replacement, err = os.Stat(tmp)
							must(t, err)
							must(t, os.Rename(tmp, target))
							return nil
						}
						// A live hook error after a legacy rename can settle an
						// unconfirmed result. Lose the Drive context too so the
						// attempt stays unsettled, like a vanished worker.
						loseDrive(lost)
						return lost
					})
					target = filepath.Join(root, name)
					must(t, os.WriteFile(target, []byte(before), 0600))
					must(t, os.Chmod(target, 0600))
					assertFile := func(want string) os.FileInfo {
						t.Helper()
						got, err := os.ReadFile(target)
						must(t, err)
						wantEq(t, "file bytes", string(got), want)
						info, err := os.Stat(target)
						must(t, err)
						wantEq(t, "file mode", info.Mode().Perm(), os.FileMode(0600))
						return info
					}
					assertNoStage := func() {
						t.Helper()
						entries, err := os.ReadDir(root)
						must(t, err)
						for _, entry := range entries {
							if strings.HasPrefix(entry.Name(), workspace.StagePrefix) {
								t.Fatalf("stage file left behind: %s", entry.Name())
							}
						}
					}
					original := assertFile(before)
					e.Model = &toolModel{step: oneRound(callJSON("c", "edit_file", `{"path":"note.txt","old_string":"before","new_string":"after"}`))}
					must(t, e.CreateSession(ctx, session))
					id, err := e.SubmitTurn(ctx, session, request, "edit note", "")
					must(t, err)
					lease, err := e.Acquire(ctx, session)
					must(t, err)
					defer func() { must(t, lease.Release(ctx)) }()
					if !journal {
						must(t, lease.Drive(ctx))
						raw, err := e.PendingApproval(ctx, session, request)
						must(t, err)
						var d approvalDescriptor
						must(t, json.Unmarshal(raw, &d))
						st, err := e.Signal(ctx, session, request, "reviewer", d.Task, d.Wait, d.Name, d.Bind, "allow_once")
						must(t, err)
						wantEq(t, "approval receipt", st, Delivered)
					}

					err = lease.Drive(driveCtx)
					wantEq(t, "fault boundary reached", hits, 1)
					child := q[int64](t, e, `SELECT id FROM arclet_core.task WHERE parent_id=$1 AND kind='tool'`, id)
					key := fmt.Sprintf("%s:%d", session, child)
					assertJournal := func(disposition string) {
						t.Helper()
						if journal {
							wantEq(t, "journal disposition", q[string](t, e, `SELECT disposition FROM arclet_core.workspace_undo WHERE op_key=$1`, key), disposition)
							wantEq(t, "journal row count", q[int](t, e, `SELECT count(*) FROM arclet_core.workspace_undo`), 1)
						} else {
							wantEq(t, "legacy approval has no undo row", q[int](t, e, `SELECT count(*) FROM arclet_core.workspace_undo`), 0)
						}
					}
					intent := q[string](t, e, `SELECT args::text FROM arclet_core.intent WHERE task_id=$1 AND op_key=$2`, child, key)
					assertNoStage()
					if point == "staged" {
						must(t, err)
						want := `{"error":"workspace_conflict","interrupted":true}`
						if !journal {
							want = `{"error":"workspace_stale"}`
						}
						wantJSON(t, e, child, want)
						wantEq(t, "third-party inode differs from original", os.SameFile(original, replacement), false)
						wantEq(t, "third-party inode preserved", os.SameFile(assertFile(third), replacement), true)
						wantEq(t, "stages", stages, 1)
						wantEq(t, "renames", renames, 0)
						assertJournal("pending")
						return
					}
					if !errors.Is(err, lost) {
						t.Fatalf("interrupted Drive = %v, want injected loss", err)
					}
					wantEq(t, "unsettled child state", taskState(t, e, child), "running")
					wantEq(t, "unsettled child result", rawResult(t, e, child), "")
					assertJournal("pending")
					var applied os.FileInfo
					if point == "renamed" {
						applied = assertFile(after)
						wantEq(t, "first rename replaced original inode", os.SameFile(original, applied), false)
					} else {
						wantEq(t, "lost intent acknowledgement preserves original inode", os.SameFile(original, assertFile(before)), true)
						wantEq(t, "no staging before intent acknowledgement", stages, 0)
						wantEq(t, "no rename before intent acknowledgement", renames, 0)
					}

					// write-default-design.md §2: a validated post-image settles
					// without a rename; the exact pre-image can apply under a
					// fresh fence. The legacy path retains the original grant.
					must(t, lease.Release(ctx))
					recovered, err := e.Acquire(ctx, session)
					must(t, err)
					defer func() { must(t, recovered.Release(ctx)) }()
					must(t, recovered.Drive(ctx))
					wantJSON(t, e, child, `{"status":"written"}`)
					wantJSON(t, e, id, `{"text":"c={\"status\":\"written\"}"}`)
					wantEq(t, "child settled", taskState(t, e, child), "done")
					wantEq(t, "recovery crash count", crashes(t, e, child), 1)
					wantEq(t, "one completed recovery attempt", q[int](t, e, `SELECT count(*) FROM arclet_core.attempt WHERE task_id=$1 AND lease_generation=$2 AND state='done'`, child, recovered.Gen), 1)
					wantEq(t, "intent preserved", q[string](t, e, `SELECT args::text FROM arclet_core.intent WHERE task_id=$1 AND op_key=$2`, child, key), intent)
					wantEq(t, "one intent", q[int](t, e, `SELECT count(*) FROM arclet_core.intent`), 1)
					wantEq(t, "one stage total", stages, 1)
					wantEq(t, "one rename total", renames, 1)
					post := assertFile(after)
					if applied != nil {
						wantEq(t, "recovery preserves applied inode", os.SameFile(post, applied), true)
					} else {
						wantEq(t, "recovery replaces pre-image inode", os.SameFile(post, original), false)
					}
					assertNoStage()
					assertJournal("applied")
				})
			}
		})
	}
}

func TestToolCardDiff(t *testing.T) {
	const credential = "ghp_" + "01234567890123456789" // Synthetic; never a live token.
	for _, tc := range []struct {
		name, path, old, new string
		diffs, want          bool
	}{
		{"disabled", "note.txt", "before", "after", false, false},
		{"credential_before", "note.txt", credential, "after", true, false},
		{"credential_after", "note.txt", "before", credential, true, false},
		{"sensitive_path", ".env", "before", "after", true, false},
		{"normal_edit", "note.txt", "before", "after", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			e, root, _ := newWorkspaceWriteTestEngine(t, true, nil)
			const session, request = "card", "r"
			before, after := "heading\n"+tc.old+"\n", "heading\n"+tc.new+"\n"
			target := filepath.Join(root, tc.path)
			must(t, os.WriteFile(target, []byte(before), 0600))
			args := fmt.Sprintf(`{"path":%q,"old_string":%q,"new_string":%q}`, tc.path, tc.old, tc.new)
			e.Model = &toolModel{step: oneRound(callJSON("c", "edit_file", args))}
			must(t, e.CreateSession(ctx, session))
			id, err := e.SubmitTurn(ctx, session, request, "edit note", "")
			must(t, err)
			lease, err := e.Acquire(ctx, session)
			must(t, err)
			defer func() { must(t, lease.Release(ctx)) }()
			must(t, lease.Drive(ctx))
			child := q[int64](t, e, `SELECT id FROM arclet_core.task WHERE parent_id=$1 AND kind='tool'`, id)
			wantJSON(t, e, child, `{"status":"written"}`)
			wantEq(t, "edit has an applied journal", q[bool](t, e, `SELECT u.disposition='applied' FROM arclet_core.workspace_undo u
				JOIN arclet_core.intent i USING (op_key) WHERE i.task_id=$1`, child), true)

			must(t, pgx.BeginTxFunc(ctx, e.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
				cards, err := e.ReadToolCards(ctx, tx, session, request, id, tc.diffs)
				must(t, err)
				wantEq(t, "tool card count", len(cards), 1)
				card := cards[0]
				wantEq(t, "card ID", card.ID, fmt.Sprintf("arclet:%d:%d", id, child))
				wantEq(t, "card status", card.Status, "completed")
				wantEq(t, "diff present", card.Diff != nil, tc.want)
				if tc.path == ".env" {
					wantEq(t, "no sensitive location", len(card.Locations), 0)
				} else {
					wantEq(t, "tool card location count", len(card.Locations), 1)
					wantEq(t, "tool card location", card.Locations[0], ToolCardLocation{Path: tc.path, Line: 2})
				}
				if tc.want {
					wantEq(t, "diff path", card.Diff.Path, tc.path)
					if card.Diff.OldText == nil {
						t.Fatal("diff missing pre-image")
					}
					wantEq(t, "diff old text", *card.Diff.OldText, before)
					wantEq(t, "diff new text", card.Diff.NewText, after)
				}
				return nil
			}))
		})
	}
}

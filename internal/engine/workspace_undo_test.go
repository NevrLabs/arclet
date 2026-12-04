package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestWorkspaceUndo(t *testing.T) {
	const (
		name    = "note.txt"
		before  = "αlpha\r\nbefore\r\nomega\n"
		after   = "αlpha\r\nafter\r\nomega\n"
		mode    = os.FileMode(0640)
		session = "undo"
	)
	for _, scenario := range []string{"restore_and_card", "changed_post_stamp", "superseded", "created_file"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			e, root, home := newWorkspaceWriteTestEngine(t, true, nil)
			must(t, e.CreateSession(ctx, session))

			target := filepath.Join(root, name)
			assertFile := func(want string) os.FileInfo {
				t.Helper()
				got, err := os.ReadFile(target)
				must(t, err)
				wantEq(t, "file bytes", string(got), want)
				info, err := os.Stat(target)
				must(t, err)
				wantEq(t, "file mode", info.Mode().Perm(), mode)
				return info
			}
			drive := func(request, tool, args string) (int64, int64) {
				t.Helper()
				e.Model = &toolModel{step: func(msgs []wireMsg) (string, string) {
					if msgs[len(msgs)-1].Role == "user" {
						return "", "[" + callJSON("c", tool, args) + "]"
					}
					return "done", ""
				}}
				root, err := e.SubmitTurn(ctx, session, request, "change note", "")
				must(t, err)
				l, err := e.Acquire(ctx, session)
				must(t, err)
				defer func() { must(t, l.Release(ctx)) }()
				must(t, l.Drive(ctx))
				child := q[int64](t, e, `SELECT id FROM arclet_core.task WHERE parent_id=$1 AND kind='tool'`, root)
				wantJSON(t, e, child, `{"status":"written"}`)
				return root, child
			}
			if scenario == "created_file" {
				_, child := drive("r1", "write_file", `{"path":"note.txt","content":"created\n"}`)
				got, err := os.ReadFile(target)
				must(t, err)
				wantEq(t, "created bytes", string(got), "created\n")
				key := fmt.Sprintf("%s:%d", session, child)
				wantEq(t, "absent pre-image", q[bool](t, e, `SELECT i.task_id=$2 AND i.args->>'format'='workspace-auto-write/v1'
					AND u.path=$3 AND u.disposition='applied' AND u.pre_absent AND u.pre_bytes IS NULL
					AND u.pre_mode IS NULL AND u.pre_uid IS NULL AND u.pre_gid IS NULL AND u.pre_stamp IS NULL
					FROM arclet_core.workspace_undo u JOIN arclet_core.intent i USING (op_key) WHERE u.op_key=$1`, key, child, name), true)

				must(t, e.UndoWorkspaceWrite(ctx, home, key, child))
				if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("stat after undo = %v, want absent", err)
				}
				if err := e.UndoWorkspaceWrite(ctx, home, key, child); !errors.Is(err, errUndoRefused) {
					t.Fatalf("second undo = %v, want workspace undo refusal", err)
				}
				if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("stat after refused undo = %v, want absent", err)
				}
				wantEq(t, "undo disposition", q[string](t, e, `SELECT disposition FROM arclet_core.workspace_undo WHERE op_key=$1`, key), "restored")
				return
			}

			must(t, os.WriteFile(target, []byte(before), mode))
			must(t, os.Chmod(target, mode))
			rootTask, child := drive("r1", "edit_file", `{"path":"note.txt","old_string":"before","new_string":"after"}`)
			post := assertFile(after)
			key := fmt.Sprintf("%s:%d", session, child)
			wantEq(t, "one undo record", q[int](t, e, `SELECT count(*) FROM arclet_core.workspace_undo`), 1)
			wantEq(t, "journal pre-image and original intent", q[bool](t, e, `
				SELECT i.task_id=$2 AND i.args->>'format'='workspace-auto-write/v1'
				AND u.path=$3 AND u.disposition='applied' AND NOT u.pre_absent
				AND u.pre_bytes=$4 AND u.pre_mode=$5 AND u.pre_stamp IS NOT NULL
				AND u.post_stamp LIKE u.apply_stage || ':%'
				FROM arclet_core.workspace_undo u JOIN arclet_core.intent i USING (op_key)
				WHERE u.op_key=$1`, key, child, name, []byte(before), int32(mode)), true)

			switch scenario {
			case "restore_and_card":
				must(t, pgx.BeginTxFunc(ctx, e.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
					cards, _, err := e.ReadToolCards(ctx, tx, session, "r1", rootTask, true)
					must(t, err)
					wantEq(t, "tool card count", len(cards), 1)
					card := cards[0]
					wantEq(t, "card ID", card.ID, fmt.Sprintf("arclet:%d:%d", rootTask, child))
					wantEq(t, "card title", card.Title, "Edit file")
					wantEq(t, "card kind", card.Kind, "edit")
					wantEq(t, "card status", card.Status, "completed")
					wantEq(t, "card location count", len(card.Locations), 1)
					wantEq(t, "card location", card.Locations[0], ToolCardLocation{Path: name, Line: 2})
					if card.Diff == nil || card.Diff.OldText == nil {
						t.Fatal("completed edit is missing the journal-backed diff")
					}
					wantEq(t, "diff path", card.Diff.Path, name)
					wantEq(t, "diff old text", *card.Diff.OldText, before)
					wantEq(t, "diff new text", card.Diff.NewText, after)
					return nil
				}))
				must(t, e.UndoWorkspaceWrite(ctx, home, key, child))
				assertFile(before)
				wantEq(t, "undo disposition", q[string](t, e, `SELECT disposition FROM arclet_core.workspace_undo WHERE op_key=$1`, key), "restored")
			case "changed_post_stamp", "superseded":
				want := after
				if scenario == "changed_post_stamp" {
					// Change the stamp without changing the inode, bytes or mode.
					when := post.ModTime().Add(-time.Hour)
					must(t, os.Chtimes(target, when, when))
					post = assertFile(want)
					wantEq(t, "mtime changed", post.ModTime().Equal(when), true)
				} else {
					_, newer := drive("r2", "write_file", `{"path":"note.txt","content":"newer\n"}`)
					wantEq(t, "newer write journaled", q[string](t, e, `SELECT disposition FROM arclet_core.workspace_undo WHERE op_key=$1`, fmt.Sprintf("%s:%d", session, newer)), "applied")
					want = "newer\n"
					post = assertFile(want)
				}
				if err := e.UndoWorkspaceWrite(ctx, home, key, child); !errors.Is(err, errUndoRefused) {
					t.Fatalf("undo = %v, want workspace undo refusal", err)
				}
				got := assertFile(want)
				wantEq(t, "refusal preserves file identity", os.SameFile(got, post), true)
				wantEq(t, "refusal preserves mtime", got.ModTime(), post.ModTime())
				wantEq(t, "refusal preserves undo disposition", q[string](t, e, `SELECT disposition FROM arclet_core.workspace_undo WHERE op_key=$1`, key), "applied")
			}
		})
	}
}

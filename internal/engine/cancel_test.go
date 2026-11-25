package engine

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestCancelAdmission(t *testing.T) {
	for _, mode := range []string{"queued", "streaming", "cancel wins", "commit wins"} {
		t.Run(mode, func(t *testing.T) {
			ctx, stop := context.WithTimeout(context.Background(), 8*time.Second)
			defer stop()
			lim := fastLimits()
			lim.CancelAfter = time.Second
			dsn := newDB(t)
			e := newEngine(t, dsn, "owner", lim)
			other := newEngine(t, dsn, "other", lim)
			m := &fakeModel{open: func(int) io.ReadCloser { return &stream{chunk: 5000, total: 5000, hang: true} }}
			e.Model = m
			for _, session := range []string{"s", "other"} {
				must(t, e.CreateSession(ctx, session))
			}
			id, err := e.SubmitTurn(ctx, "s", "r", "first", "")
			must(t, err)
			sibling, err := e.SubmitTurn(ctx, "other", "r", "other session", "")
			must(t, err)
			l, err := e.Acquire(ctx, "s")
			must(t, err)
			api, ok := any(other).(interface {
				Cancel(context.Context, string, string) error
			})
			if !ok {
				t.Fatal("engine cannot cancel an exact admission")
			}
			wantEq(t, "wrong pair", errIs(api.Cancel(ctx, "s", "missing"), pgx.ErrNoRows), true)
			answer := func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `INSERT INTO arclet_core.entry(session_id,task_id,attempt_no,kind,body) VALUES ('s',$1,1,'answer','{"text":"reply"}')`, id)
				return err
			}
			switch mode {
			case "queued":
				must(t, api.Cancel(ctx, "s", "r"))
				must(t, l.Drive(ctx))
				opens, _ := m.times()
				wantEq(t, "provider opens", len(opens), 0)
			case "streaming":
				drive := make(chan error, 1)
				go func() { drive <- l.Drive(ctx) }()
				waitFor(t, "live checkpoint", time.Second, func() bool {
					return q[bool](t, e, `SELECT EXISTS(SELECT 1 FROM arclet_core.live WHERE task_id=$1)`, id)
				})
				must(t, api.Cancel(ctx, "s", "r"))
				waitFor(t, "provider context cancellation", lim.CancelAfter, func() bool {
					_, stops := m.times()
					return len(stops) == 1
				})
				must(t, <-drive)
				must(t, l.Release(ctx))
				recovered, err := other.Acquire(ctx, "s")
				must(t, err)
				must(t, recovered.Drive(ctx))
				wantEq(t, "attempts after reacquisition", attempts(t, e, id), "done")
				wantEq(t, "crashes", crashes(t, e, id), 0)
			case "cancel wins", "commit wins":
				picked, err := l.pick(ctx)
				must(t, err)
				release := sqlBlocker(t, e, `SELECT 1 FROM arclet_core.task WHERE id=$1 FOR NO KEY UPDATE`, id)
				defer release()
				commit, cancel := make(chan error, 1), make(chan error, 1)
				startCommit := func() {
					go func() { commit <- l.finish(ctx, picked, Done(map[string]string{"text": "reply"}), answer) }()
				}
				startCancel := func() { go func() { cancel <- api.Cancel(ctx, "s", "r") }() }
				if mode == "cancel wins" {
					startCancel()
				} else {
					startCommit()
				}
				waitFor(t, "first task lock waiter", time.Second, func() bool { return pgWaitingN(t, e, "FOR NO KEY UPDATE") == 1 })
				if mode == "cancel wins" {
					startCommit()
				} else {
					startCancel()
				}
				waitFor(t, "both transitions blocked", time.Second, func() bool {
					// The first transition holds the lease lock while waiting on the
					// task. The second must wait for that lease lock.
					return pgWaitingN(t, e, "FOR NO KEY UPDATE")+pgWaitingN(t, e, "FOR SHARE") == 2
				})
				release()
				must(t, <-cancel)
				must(t, <-commit)
			}
			must(t, api.Cancel(ctx, "s", "r")) // idempotent on either terminal result
			wantEq(t, "terminal task state", taskState(t, e, id), "done")
			wantEq(t, "untouched sibling", taskState(t, e, sibling), "ready")
			entries := q[int](t, e, `SELECT count(*) FROM arclet_core.entry WHERE task_id=$1 AND kind <> 'inbox'`, id)
			if mode == "commit wins" {
				wantJSON(t, e, id, `{"text":"reply"}`)
				wantEq(t, "reply entries", entries, 1)
			} else {
				wantJSON(t, e, id, `{"cancelled":true}`)
				wantEq(t, "reply entries", entries, 0)
			}
		})
	}
}

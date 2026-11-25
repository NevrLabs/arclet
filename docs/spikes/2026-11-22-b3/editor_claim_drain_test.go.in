package engine

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEditorClaimDrain(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	e := newEngine(t, newDB(t), "drain-fixture", fastLimits())
	must(t, e.CreateSession(ctx, "s"))
	root, err := e.SubmitTurn(ctx, "s", "r", "hello", "")
	must(t, err)
	lease, err := e.Acquire(ctx, "s")
	must(t, err)
	defer lease.Release(t.Context())
	waiting := make(chan int64, 1)
	e.EditorReady = func(ctx context.Context, _ string, id int64) time.Time {
		waiting <- id
		<-ctx.Done() // no holder, no expiry during the drain observation
		return time.Time{}
	}
	var opens atomic.Int32
	e.Model = fixtureModel(func(context.Context, json.RawMessage) (io.ReadCloser, error) {
		opens.Add(1)
		return io.NopCloser(strings.NewReader("fixture answer")), nil
	})
	work, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	var driveErr error
	go func() {
		defer close(done)
		driveErr = lease.Drive(work)
	}()
	defer func() { cancel(); <-done }()
	select {
	case picked := <-waiting:
		wantEq(t, "picked root", picked, root)
	case <-ctx.Done():
		t.Fatal("worker never entered holder wait")
	}
	wantEq(t, "attempt before drain", attempts(t, e, root), "running")
	lease.Drain()
	select {
	case <-done:
		must(t, driveErr)
	case <-time.After(2 * time.Second):
		t.Fatal("drain left the worker parked waiting for the holder")
	}
	wantEq(t, "provider opens", opens.Load(), int32(0))
	wantEq(t, "attempt after drain", attempts(t, e, root), "drained")
	wantEq(t, "task after drain", taskState(t, e, root), "ready")
	wantEq(t, "crashes after drain", crashes(t, e, root), 0)
	must(t, lease.Release(ctx))
	resumed, err := e.Acquire(ctx, "s")
	must(t, err)
	defer resumed.Release(t.Context())
	must(t, resumed.Drive(ctx))
	wantEq(t, "attempts after recovery", attempts(t, e, root), "drained,done")
	wantJSON(t, e, root, `{"text":"fixture answer"}`)
	wantEq(t, "provider opens after recovery", opens.Load(), int32(1))
	wantEq(t, "claim on recovery", resumed.editorRoot, int64(0))
}

package main

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestPendingSubmissions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var pending pendingSubmissions
		key := editorAdmissionKey{"session", "request"}
		first := pending.begin(key)
		done := make(chan error, 1)
		go func() { done <- pending.wait(t.Context(), key) }()
		synctest.Wait()
		second := pending.begin(key)
		first()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("Cancel did not wait for the overlapping submit")
		default:
		}
		stepMust(t, pending.wait(t.Context(), editorAdmissionKey{"other", key.request}))
		stepMust(t, pending.wait(t.Context(), editorAdmissionKey{key.session, "other"}))
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := pending.wait(ctx, key); err != context.DeadlineExceeded {
			t.Fatal("Cancel wait did not return its deadline error")
		}
		second()
		stepMust(t, <-done)
		if len(pending.pairs) != 0 {
			t.Fatal("finished submissions left a stale entry")
		}
	})
}

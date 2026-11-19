package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Spike S2 (ADR 0001): 1,000 idle sessions + 20 actively streaming from a fake
// model; RSS at idle, all loaded, and after eviction. Runs only with ARCLET_S2=1.

func rssKiB(t *testing.T) int {
	t.Helper()
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
	must(t, err)
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	must(t, err)
	return n
}

func settle() {
	runtime.GC()
	debug.FreeOSMemory()
	time.Sleep(500 * time.Millisecond)
}

func TestS2Memory(t *testing.T) {
	if os.Getenv("ARCLET_S2") == "" {
		t.Skip("set ARCLET_S2=1")
	}
	const sessions, active = 1000, 20
	const streamBytes = 256 << 10
	ctx := context.Background()
	dsn := newDB(t)
	lim := DefaultLimits
	e := newEngine(t, dsn, "s2", lim)
	e.noRenew = false // real renewal goroutines, ttl 30 s
	e.Model = &fakeModel{open: func(int) io.ReadCloser { return &stream{chunk: 1024, every: 5 * time.Millisecond, total: streamBytes} }}
	report := func(phase string) {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		t.Logf("%-34s RSS %6.1f MiB  heap-inuse %6.1f MiB  goroutines %d",
			phase, float64(rssKiB(t))/1024, float64(m.HeapInuse)/(1<<20), runtime.NumGoroutine())
	}
	settle()
	report("baseline (pool open)")

	for i := 0; i < sessions; i++ {
		id := fmt.Sprintf("s%04d", i)
		must(t, e.CreateSession(ctx, id))
		if i < active {
			_, err := e.Submit(ctx, id, "r", "model", json.RawMessage(`{}`))
			must(t, err)
		}
	}
	settle()
	report("1,000 sessions idle (rows only)")

	leases := make([]*Lease, sessions)
	for i := range leases {
		l, err := e.Acquire(ctx, fmt.Sprintf("s%04d", i))
		must(t, err)
		leases[i] = l
	}
	settle()
	report("1,000 sessions loaded (leases held)")

	var wg sync.WaitGroup
	peak := 0
	stopPeak := make(chan struct{})
	go func() {
		for {
			select {
			case <-stopPeak:
				return
			case <-time.After(100 * time.Millisecond):
				if r := rssKiB(t); r > peak {
					peak = r
				}
			}
		}
	}()
	start := time.Now()
	for i := 0; i < active; i++ {
		wg.Add(1)
		go func(l *Lease) { defer wg.Done(); check(t, l.Drive(ctx)) }(leases[i])
	}
	time.Sleep(time.Second)
	report("+ 20 streaming (mid-stream)")
	wg.Wait()
	close(stopPeak)
	t.Logf("%-34s RSS %6.1f MiB  (20 x %d KiB in %v)", "peak while streaming", float64(peak)/1024, streamBytes>>10, time.Since(start).Round(time.Millisecond))
	if n := q[int64](t, e, `SELECT count(*) FROM arclet_core.entry WHERE kind='answer'`); n != active {
		t.Fatalf("answers %d, want %d", n, active)
	}

	for _, l := range leases {
		must(t, l.Release(ctx))
	}
	leases = nil
	settle()
	report("after eviction (all released)")
}

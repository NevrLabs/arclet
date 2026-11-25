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
// Measures this Go process only (not PostgreSQL). "Loaded" = a held lease and
// its renewal goroutine; no transcript is resident.

func rssKiB(t testing.TB) int {
	t.Helper()
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
	must(t, err)
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	must(t, err)
	return n
}

func TestS2Memory(t *testing.T) {
	if os.Getenv("ARCLET_S2") == "" {
		t.Skip("set ARCLET_S2=1")
	}
	const sessions, active = 1000, 20
	const streamBytes = 256 << 10
	ctx := context.Background()
	dsn := newDB(t)
	e := newEngine(t, dsn, "s2", DefaultLimits)
	e.noRenew = false // real renewal goroutines, ttl 30 s
	e.Model = &fakeModel{open: func(int) io.ReadCloser { return &stream{chunk: 1024, every: 5 * time.Millisecond, total: streamBytes} }}

	// settled: GC + return memory to the OS + 500 ms, then sample.
	settled := func(phase string) {
		runtime.GC()
		debug.FreeOSMemory()
		time.Sleep(500 * time.Millisecond)
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		t.Logf("settled  %-38s RSS %6.1f MiB  heap-inuse %6.1f MiB  heap-released %6.1f MiB  goroutines %d",
			phase, float64(rssKiB(t))/1024, float64(m.HeapInuse)/(1<<20), float64(m.HeapReleased)/(1<<20), runtime.NumGoroutine())
	}
	settled("baseline (pool open)")

	for i := 0; i < sessions; i++ {
		id := fmt.Sprintf("s%04d", i)
		must(t, e.CreateSession(ctx, id))
		if i < active {
			_, err := e.Submit(ctx, id, "r", "model", json.RawMessage(`{}`))
			must(t, err)
		}
	}
	settled("1,000 sessions, rows only")

	leases := make([]*Lease, sessions)
	for i := range leases {
		l, err := e.Acquire(ctx, fmt.Sprintf("s%04d", i))
		must(t, err)
		leases[i] = l
	}
	settled("1,000 leases held (renewal goroutines)")

	var peak int
	stopSampler := make(chan struct{})
	var sampler sync.WaitGroup
	sampler.Add(1)
	go func() {
		defer sampler.Done()
		for {
			select {
			case <-stopSampler:
				return
			case <-time.After(100 * time.Millisecond):
				peak = max(peak, rssKiB(t))
			}
		}
	}()
	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < active; i++ {
		wg.Add(1)
		go func(l *Lease) { defer wg.Done(); check(t, l.Drive(ctx)) }(leases[i])
	}
	time.Sleep(time.Second)
	t.Logf("live     %-38s RSS %6.1f MiB  goroutines %d", "20 of them streaming (mid-stream)", float64(rssKiB(t))/1024, runtime.NumGoroutine())
	wg.Wait()
	close(stopSampler)
	sampler.Wait()
	t.Logf("live     %-38s RSS %6.1f MiB  (sampled every 100 ms; 20 x %d KiB in %v)", "peak while streaming", float64(peak)/1024, streamBytes>>10, time.Since(start).Round(time.Millisecond))
	wantEq(t, "answers", q[int64](t, e, `SELECT count(*) FROM arclet_core.entry WHERE kind='answer'`), int64(active))
	settled("after streaming, leases still held")

	for _, l := range leases {
		must(t, l.Release(ctx))
	}
	leases = nil
	settled("all leases released (pool still open)")
}

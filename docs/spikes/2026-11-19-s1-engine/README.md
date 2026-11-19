# Spike S1 + S2: durable engine on PostgreSQL (2026-11-19)

ADR 0001 build order step 2. Engine: [`internal/engine/`](../../../internal/engine/). Gate: [`run.sh`](run.sh). Retained receipt: [`s1.log`](s1.log). Every number below is copied from `s1.log` unless marked otherwise.

## Scope of the evidence

- **Process-crash evidence against a surviving PostgreSQL.** The engine process is killed (`SIGKILL`, or a cancelled context standing in for a lost process); PostgreSQL keeps running. The cluster runs with `fsync=off`, so this says **nothing** about database or host crash durability.
- Single host; the database is on a local Unix socket. A "partitioned old owner" is simulated by expiring its lease while it keeps running.
- Not implemented, so not proven: the P2 **inbox entry** written at admission, documents, forks, the P4 compatibility registry, the keeper (P6). Those belong to later steps and S3/S4.

## Environment (from `s1.log`)

- MacBook: Darwin 25.6.0 arm64, macOS 26.6.2, 11 CPUs, 19,327,352,832 bytes of memory. Go 1.26.0.
- PostgreSQL 18.7 from `theseus-rs/postgresql-binaries` 18.7.0 (`aarch64-apple-darwin`). The archive's sha256 is checked against the pinned value on every run (`ASSERT PASS … 86456c0e…d216e7`), then unpacked fresh.
- `go mod verify`: all modules verified. The source manifest in the log is taken **after** dependency preparation; its hashes for `go.mod`, `go.sum`, `internal/engine/*`, the ADR and `run.sh` match the commit that adds this log.
- Every test uses its own database.

## Result

`go test -v -count=1`: **15 top-level tests PASS with 40 subtests PASS, 0 FAIL**, 38.7 s. Skipped by design: `TestHelperProcess` (the child the kill tests start) and `TestS2Memory` (runs separately). Then S2 alone: PASS, 4.4 s. The log ends `run.sh exit=0` (from the script) and `exit=0` (from the wrapper that took the shared lock).

History, from session notes, not retained in a log: the first run failed the commit-across-expiry case, which found the `clock_timestamp()` defect below. A second run passed, but an independent review (round 1, PR #2) found that several tests could pass without exercising their scenario, plus four engine defects. This run is the third, after those fixes.

## S1 pass conditions

Each test was written so that it fails if the property breaks. Where a race is claimed, the test forces the ordering (a test hook or a lock held by another connection) and checks in `pg_stat_activity` that the waiting transaction really waits.

| ADR 0001 S1 condition | Test | How the scenario is forced, what is asserted |
|---|---|---|
| `kill -9` during a `safe` tool → rerun with the same operation key | `TestKill9/safe_tool_killed_mid-run…` | Child engine killed while the tool runs. Exactly 2 invocations, both with key `session:task`; result `"ok"`; attempts `interrupted,done`; crash count 1 |
| `kill -9` during an `unsafe` tool → `interrupted` | `TestKill9/unsafe_tool_killed_mid-run…` | 1 invocation; result exactly `{"interrupted":true,…}`; attempts `interrupted,done` |
| Effect succeeded, result commit lost → `unsafe` interrupted, `safe` reruns with the same key | `TestKill9/…succeeded,_result_commit_lost…` (both), `TestReplay` | Child killed after the tool returned success, before the result commit |
| `kill -9` during model streaming → retried; committed partial kept | `TestKill9/model_stream…` | ≥ 8 KiB committed at the kill; the `aborted` entry equals the committed text; retry answer 2,000 bytes |
| `kill -9` during an approval wait → still waiting | `TestKill9/approval_wait…` | State `sleeping` after recovery, crash count 0; the signal is then delivered and completes the task |
| Replay change rules | `TestReplay` (7 cases) | unsafe→safe, safe→unsafe, version change without compatibility, and **tool removed** → `interrupted`, 1 invocation. Declared compatible and safe both times, or safe both times → rerun with the same key. One keyed effect in every case |
| Fence after expiry fails | `TestLeaseFence/fence_after_expiry…` | The fenced write is not visible |
| A commit waiting on the lease lock across expiry is rejected | `TestLeaseFence/commit_queued_before_expiry…` | The commit is observed **waiting while the lease is still valid**, the lease then expires, the lock is released → `ErrFenced`, write not visible. Same for **renewal**, and **acquire** succeeds after the same wait |
| Takeover vs in-flight commit, both lock orders | `TestLeaseLockOrders` | (1) The takeover is observed waiting until the old commit's `COMMIT`; the old write is visible; a later commit by the old owner is fenced. (2) A takeover holding the row, by the **same runtime** with a fresh expiry, fences the queued commit **by generation alone** |
| Late commit after takeover rejected; delayed release changes nothing | `TestLeaseLockOrders`, `TestLeaseFence/stale_generation…` | Delayed release from the stale generation leaves owner and generation unchanged |
| A held transaction is cut by `transaction_timeout` | `TestLeaseFence/transaction_timeout…` | Cut after 501 ms (limit 500 ms); the lease row is then free |
| Self-fencing kills the old owner's tools | `TestSelfFence` | Healthy renewals: no fence over 1.5 s. **One failed renewal** (ttl 6 s): fenced 154 ms after the renewal started, i.e. at its `lock_timeout`, long before ttl/2; storage recovering right after does not undo it. **A renewal hanging past ttl/2** (ttl 3 s): fenced at +1.501 s (ttl/2 = 1.5 s). The tool's child process is killed in both |
| Live partitioned old owner, and the same runtime reacquiring | `TestAttemptsReconcile` | Attempt state and crash count asserted after each step and after two reacquisitions: `interrupted`, crash count 1, then `interrupted,done` |
| Admission: one `request_id` → one submission; different payload → conflict | `TestAdmission` | 7 callers observed blocked behind an uncommitted first submission; all 8 get the same task id; 1 submission row pointing at it; 1 task |
| Early, duplicate, late signals; an old approval cannot satisfy a new wait | `TestSignals` | Exact returned statuses and persisted results |
| Approval bound to the resolved-argument hash | `TestSignals/approval_bound…`, `…early_approval…` | A wrong or missing hash is `rejected` and stores nothing; an early signal with the wrong hash is not consumed by the wait; the right one is |
| Timeout racing a signal | `TestTimeoutRacesSignal` | Both lock orders forced: signal first → `delivered` + signal result; timeout first → `closed` + timeout result |
| 5 interrupted attempts → `faulted`, parent settled, handler not run again | `TestCrashLimit` | 5 handler runs; child attempts `interrupted`×5; child result `{"error":"restart_limit"}`; parent `done` with exactly that child result |
| A clean drain is not counted | `TestDrain` | Drain requested while `pick` waits on the task row → **no attempt starts**. Drain mid-stream with crash count 2: attempt `drained`, crash count stays 2, persisted partial equals the committed bytes (11,776), then resume → `drained,done` |
| Storage blocked mid-stream: read stops at 64 KiB or 5 s, buffer ≤ 128 KiB, cancel 10 s after the stop, no retry until a commit succeeds | `TestStreamThresholds`, `TestStreamCancelDeadline` | Checkpoints held by a test gate. **Size:** stop at exactly 65,536 bytes after 4 reads of 16 KiB; no read requested after the stop; every read buffer 64 KiB. **Ceiling:** 60 KiB chunks stop at 122,880 bytes after 2 reads. **Age:** stop when the oldest uncommitted byte was 5,000 ms old. **Cancel:** a checkpoint started just before the deadline and committing 10.302 s after the stop does **not** postpone it: the engine cancelled, and the provider saw the cancellation, at 10.002 s. The retry opened 19 ms after storage came back, after the attempt was closed `interrupted` |
| Recovery run twice → one aborted entry and one outbox row | `TestRecoveryRunsTwice` | Two **acquisitions** by two runtimes: one `aborted` entry (5,000 bytes) with exactly one outbox row joined to it; crash count 1 |
| NOTIFY wake latency recorded | `TestNotifyLatency` | From the start of a commit to the listener's wake, same host, 200 trials: **p50 63 µs, p99 100 µs, max 198 µs** |

## Defects found

1. **`clock_timestamp()` in a single locking `SELECT` is not a post-lock time** (first run). PostgreSQL computes the select list before waiting for the row lock and does not re-evaluate it after a lock-only wait, so a commit that queued before expiry passed the fence after it. (After a committed *update* of the row, READ COMMITTED re-checks the row and may re-evaluate; that is not guaranteed for a lock-only wait.) Fix: lock in one statement, check in a second. ADR 0001 P3 records the rule.
2. **Stream deadlines depended on the commit they bound** (review SP1-01). Checkpoints now commit in the background; the read-stop and cancel deadlines are timers.
3. **Self-fencing ignored one failed renewal and had no ttl/2 watchdog** (review SP1-02). Now: any failed renewal fences at once; a watchdog fences at ttl/2 even while a renewal hangs, and a renewal that succeeds late does not revive the lease.
4. **`Acquire` could lock zero rows**, **a removed tool returned "unknown tool" instead of "interrupted"**, **a drain could start new work**, and **approvals were not bound to argument hashes** (review SP1-03 to SP1-06). All fixed; each has a test above.

## S2 memory (1,000 idle sessions + 20 streaming)

`TestS2Memory`, separate process, ADR default limits (ttl 30 s, real renewal goroutines), fake model streaming 20 × 256 KiB in 1 KiB chunks. Measures **the Go test process only**, not PostgreSQL. "Settled" = after `runtime.GC`, `debug.FreeOSMemory` and 500 ms; "live" = sampled while work runs.

| Sample | RSS | Go heap in use | Heap released to OS | Goroutines |
|---|---|---|---|---|
| settled: baseline (pool open) | 14.8 MiB | 1.1 MiB | 6.4 MiB | 3 |
| settled: 1,000 sessions, rows only | 15.6 MiB | 1.1 MiB | 6.3 MiB | 3 |
| settled: 1,000 leases held (one renewal goroutine each) | 21.8 MiB | 3.4 MiB | 4.7 MiB | 1,003 |
| live: 20 of them streaming, 1 s in | 38.9 MiB | — | — | 1,064 |
| live: peak while streaming (every 100 ms, sampler joined) | 41.4 MiB | — | — | — |
| settled: after streaming, leases still held | 54.2 MiB | 8.4 MiB | 31.9 MiB | 1,003 |
| settled: all leases released, pool still open | 54.2 MiB | 7.2 MiB | 34.0 MiB | 3 |

Reading it:

- "Loaded" here means a held lease and its parked renewal goroutine. No transcript is resident, so this is **not** the per-session cost P1 names.
- The rows-only step added 0.8 MiB and the lease step 6.2 MiB to the whole process. Dividing by 1,000 gives about 6 KiB per held lease, but that is an unisolated process-wide delta, **not a measured per-session cost**. Scaling beyond 1,000 sessions is **unmeasured**.
- RSS **rose** after streaming, to 54.2 MiB, 12.8 MiB above the live peak, and did not fall after releasing every lease, although the Go heap was 7–8 MiB and the runtime reports 32–34 MiB released to the OS. **Cause not established.** (Go 1.26 on Darwin releases memory with `MADV_FREE_REUSABLE`; whether macOS still counts those pages in RSS was not tested. The pool's connections stay open.)
- The run ends before the first 10 s renewal tick, so renewal traffic is not in these numbers.

## Not covered

See *Scope of the evidence* above. The model is a fake reader; there is no provider client and no tool sandbox.

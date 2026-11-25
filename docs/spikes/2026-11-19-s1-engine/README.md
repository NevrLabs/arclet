# Spike S1 + S2: durable engine on PostgreSQL (2026-11-19)

ADR 0001 build order step 2. Engine: [`internal/engine/`](../../../internal/engine/). Gate: [`run.sh`](run.sh). Retained receipt: [`s1.log`](s1.log). Every number below is copied from `s1.log` unless marked otherwise.

## Scope of the evidence

- **Process-crash evidence against a surviving PostgreSQL.** The engine process is killed (`SIGKILL`, or a cancelled context standing in for a lost process); PostgreSQL keeps running. The cluster runs with `fsync=off`, so this says **nothing** about database or host crash durability.
- Single host; the database is on a local Unix socket. A "partitioned old owner" is simulated by expiring its lease while it keeps running.
- Not implemented, so not proven: the P2 **inbox entry** written at admission, documents, forks, the P4 compatibility registry, the keeper (P6). Those belong to later steps and S3/S4.

## Environment (from `s1.log`)

- MacBook: Darwin 25.6.0 arm64, macOS 26.6.2, 11 CPUs, 19,327,352,832 bytes of memory. Go 1.26.0.
- PostgreSQL 18.7 from `theseus-rs/postgresql-binaries` 18.7.0 (`aarch64-apple-darwin`). The archive's sha256 is checked against the pinned value on every run (`ASSERT PASS … 86456c0e…d216e7`), then unpacked fresh.
- `go mod verify`: all modules verified. The source manifest was taken **after** dependency preparation. Against the reviewed head `c615178a92e67e6255911887c1f2ad2751242972`, 13 of 14 entries match, including all runtime and test inputs. The sole mismatch is this README, which was updated after the run. The raw receipt is unchanged.
- Every top-level test uses its own database; its subtests run one after another in it.

## Result

`go test -v -count=1`: **18 top-level tests PASS with 42 subtests PASS, 0 FAIL**; package time 60.785 s. Skipped by design: `TestHelperProcess` (the child the kill tests start) and `TestS2Memory` (runs separately). Then S2 alone: test 4.34 s, package 4.625 s, PASS. The log ends `run.sh exit=0` (from the script) and `exit=0` (from the wrapper that took the shared lock).

History, from session notes, not retained in a log:
1. First run: the commit-across-expiry case failed, which found the `clock_timestamp()` defect below.
2. Second run passed, but independent review round 1 (PR #2) found tests that could pass without exercising their scenario and four engine defects.
3. Third run passed; review round 2 found three more engine defects (SP2-01..03).
4. Fourth run passed after those fixes. (An intermediate attempt failed `TestDrain` because the new tail-flush test waited for the wrong trace event; the test was corrected, the engine was not changed.) Review round 3 found two more (SP3-01, SP3-02) and a remaining race in SP2-01.
5. Fifth run passed after those fixes; review round 4 found the timer race still open in another interleaving (a checkpoint finishing between the loop's check of the result channel and its clock sample) and that the test observed the database rather than the hand-off to the loop (SP4-01).
6. This run, after those fixes. The engine now takes its clock sample and the check for a finished checkpoint under one mutex that the checkpoint worker also holds while timing and publishing its result, so any result timestamped before the sample is visible before cancellation is decided.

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
| Self-fencing kills the old owner's tools | `TestSelfFence` | Healthy renewals: no fence over 1.5 s. **One failed renewal** (ttl 6 s): fenced 152 ms after the renewal started, i.e. at its `lock_timeout`, long before ttl/2; storage recovering right after does not undo it. **A renewal hanging past ttl/2** (ttl 3 s): fenced at +1.5 s (ttl/2 = 1.5 s). The tool's child process ended 1 ms after the fence in the first case and 2 ms after it in the second |
| Live partitioned old owner, and the same runtime reacquiring | `TestAttemptsReconcile` | Old owner: `interrupted` and crash count 1 after the takeover and after its fenced late commit, then `interrupted,done`. Same runtime: still `interrupted` with crash count 1 after each of two reacquisitions |
| Admission: one `request_id` → one submission; different payload → conflict | `TestAdmission` | 7 callers observed blocked behind an uncommitted first submission; all 8 get the same task id; 1 submission row pointing at it; 1 task |
| Early, duplicate, late signals; an old approval cannot satisfy a new wait | `TestSignals` | Exact returned statuses and persisted results |
| Approval bound to the resolved-argument hash | `TestSignals/approval_bound…`, `…early…` | A wrong or missing hash at a sleeping wait is `rejected` and stores nothing. Early signals are kept per hash: a wrong and a right one both arriving **before** the wait are both `stored`, and the wait consumes only the right one. Entering a bound wait drops early signals bound to anything else, so resending the wrong one is `rejected`, not `duplicate`. A wait bound to an empty hash is refused (the task ends with an error) rather than matched by an unbound early signal |
| Timeout racing a signal | `TestTimeoutRacesSignal` | Both lock orders forced: signal first → `delivered` + signal result; timeout first → `closed` + timeout result |
| 5 interrupted attempts → `faulted`, parent settled, handler not run again | `TestCrashLimit` | 5 handler runs; child attempts `interrupted`×5; child result `{"error":"restart_limit"}`; parent `done` with exactly that child result |
| A clean drain is not counted | `TestDrain` | Drain requested while `pick` waits on the task row → **no attempt starts**. Drain mid-stream with crash count 2, after an 8 KiB checkpoint and a buffered 1,000-byte tail: the drain flushes exactly the 1,000-byte tail, the persisted partial is 9,192 bytes, attempt `drained`, crash count stays 2; resume → `drained,done` |
| Storage blocked mid-stream: read stops at 64 KiB or 5 s, buffer ≤ 128 KiB, cancel 10 s after the stop, no retry until a commit succeeds | `TestStreamThresholds`, `TestStreamCancelDeadline` | Checkpoints held by a test gate. **Size:** stop at exactly 65,536 bytes after 4 reads of 16 KiB; no read requested after the stop; every read buffer 64 KiB. **Ceiling:** 60 KiB chunks stop at 122,880 bytes after 2 reads. **Age:** stop when the oldest uncommitted byte was 5,000 ms old. **Cancel:** a checkpoint started 9.9 s after the stop is held at the database until the test releases its blocker 10.302 s after the stop; it does **not** postpone the deadline. The engine's cancel trace, and the fake model's context being cancelled, are both at 10.002 s after the stop. The held checkpoint did land (its 16 KiB are in the aborted entry; the log does not time that commit). The retry opened 16 ms after the blocker was released, after the attempt was closed `interrupted`. **Progress resets the deadline:** the loop received the first checkpoint's success 9.903 s after a stop (engine trace), which ends that stop; the remaining 48 KiB, already older than 5 s, start a fresh stop at once; the second checkpoint, held until 11 s after the first stop, then completes the call with no cancellation (`TestStreamProgressResetsDeadline`). **A queued success beats the timer:** with the stream loop parked by a test hook before its clock sample, the worker publishes a successful result (observed by the post-send hook at +9.581 s). The test releases the parked loop at +10.202 s with the result queued and the deadline due; the stream is not cancelled. Neither marker measures database commit return or when the loop actually resumes (`TestStreamQueuedCommitBeatsDeadline`). **No hang:** with the model cancelled and a checkpoint that never returns, cancelling `Drive`'s context makes it return within the asserted 1 s and leaves the attempt `running` for reconciliation (`TestStreamCancelDoesNotHangOnCheckpoint`) |
| Recovery run twice → one aborted entry and one outbox row | `TestRecoveryRunsTwice` | Two **acquisitions** by two runtimes: one `aborted` entry (5,000 bytes) with exactly one outbox row joined to it; crash count 1 |
| NOTIFY wake latency recorded | `TestNotifyLatency` | From the start of a commit to the listener's wake, same host, 200 trials: **p50 65 µs, p99 122 µs, max 195 µs** (earlier runs: p99 100–300 µs) |

## Defects found

1. **`clock_timestamp()` in a single locking `SELECT` is not a post-lock time** (first run). PostgreSQL computes the select list before waiting for the row lock and does not re-evaluate it after a lock-only wait, so a commit that queued before expiry passed the fence after it. (After a committed *update* of the row, READ COMMITTED re-checks the row and may re-evaluate; that is not guaranteed for a lock-only wait.) Fix: lock in one statement, check in a second. ADR 0001 P3 records the rule.
2. **Stream deadlines depended on the commit they bound** (review SP1-01). Checkpoints now commit in the background; the read-stop and cancel deadlines are timers.
3. **Self-fencing ignored one failed renewal and had no ttl/2 watchdog** (review SP1-02). Now: any failed renewal fences at once; a watchdog fences at ttl/2 even while a renewal hangs, and a renewal that succeeds late does not revive the lease.
4. **`Acquire` could lock zero rows**, **a removed tool returned "unknown tool" instead of "interrupted"**, **a drain could start new work**, and **approvals were not bound to argument hashes** (review SP1-03 to SP1-06). All fixed; each has a test above.
5. **Timely checkpoint progress did not reset the cancel deadline** (review SP2-01): the call could be cancelled after progress. Now a successful result with a worker publication timestamp strictly before the deadline ends the stop; a backlog still over a threshold starts a fresh one.
6. **After cancelling the model, waiting for an in-flight checkpoint ignored cancellation** (SP2-02): a stalled connection could hang `Drive`. The wait now also ends on the lease or caller context, leaving the attempt for reconciliation.
7. **A wrong early approval crowded out the right one** (SP2-03): the second early signal for the same wait was refused. Early signals are now keyed by hash.
8. **The timer could win over an already-published success** (SP2-01 remainder, rounds 3 and 4): the worker takes its result timestamp immediately before sending under a mutex. The loop takes its clock sample and checks the channel under that same mutex, so a timely success cannot slip between the sample and the check. This is a publication timestamp, not a database commit-return timestamp.
9. **`Bound("")` matched an unbound early signal** (SP3-01) — now refused; **a wrong early signal survived the wait** so a resend read `duplicate` (SP3-02) — now dropped when the wait is entered.

## S2 memory (1,000 idle sessions + 20 streaming)

`TestS2Memory`, separate process, ADR default limits (ttl 30 s, real renewal goroutines), fake model streaming 20 × 256 KiB in 1 KiB chunks. Measures **the Go test process only**, not PostgreSQL. "Settled" = after `runtime.GC`, `debug.FreeOSMemory` and 500 ms; "live" = sampled while work runs.

| Sample | RSS | Go heap in use | Heap released to OS | Goroutines |
|---|---|---|---|---|
| settled: baseline (pool open) | 15.0 MiB | 1.0 MiB | 6.4 MiB | 3 |
| settled: 1,000 sessions, rows only | 15.8 MiB | 1.1 MiB | 6.3 MiB | 3 |
| settled: 1,000 leases held (one renewal goroutine each) | 21.8 MiB | 3.3 MiB | 4.8 MiB | 1,003 |
| live: 20 of them streaming, 1 s in | 38.8 MiB | — | — | 1,064 |
| live: peak while streaming (every 100 ms, sampler joined) | 60.5 MiB | — | — | — |
| settled: after streaming, leases still held | 60.5 MiB | 8.2 MiB | 38.0 MiB | 1,003 |
| settled: all leases released, pool still open | 60.5 MiB | 7.0 MiB | 40.2 MiB | 3 |

Reading it:

- "Loaded" here means a held lease and its parked renewal goroutine. No transcript is resident, so this is **not** the per-session cost P1 names.
- The rows-only step added 0.8 MiB and the lease step 6.0 MiB to the whole process. Dividing by 1,000 gives about 6 KiB per held lease, but that is an unisolated process-wide delta, **not a measured per-session cost**. Scaling beyond 1,000 sessions is **unmeasured**.
- RSS reached 60.5 MiB while streaming and **did not fall** after streaming ended or after every lease was released, although the Go heap was 7–8 MiB and the runtime reports 38–40 MiB released to the OS. In earlier runs the peak sample was lower (41–49 MiB) and RSS rose further after streaming, to 51–60 MiB; the 100 ms sampler can miss the true peak. **Cause not established.** (Go 1.26 on Darwin releases memory with `MADV_FREE_REUSABLE`; whether macOS still counts those pages in RSS was not tested. The pool's connections stay open.)
- The run ends before the first 10 s renewal tick, so renewal traffic is not in these numbers.

## Review closure

Round 5 accepted the runtime delta at `c615178a92e67e6255911887c1f2ad2751242972` with two evidence fixes. SP5-01 corrects the timing labels here, in code comments, and in future test output. SP5-02 records the README hash mismatch above. Neither changes behavior or test assertions; the retained MacBook run covers the reviewed head, not these later wording edits.

## Not covered

See *Scope of the evidence* above. The model is a fake reader; there is no provider client and no tool sandbox.

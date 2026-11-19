# Spike S1 + S2: durable engine on PostgreSQL (2026-11-19)

ADR 0001 build order step 2. Engine code: [`internal/engine/`](../../../internal/engine/). Raw log: [`s1.log`](s1.log). Gate script: [`run.sh`](run.sh).

## Environment (measured run)

- MacBook, Darwin 25.6.0 arm64 (macOS 26.6.2), 11 cores, 18 GiB.
- Go 1.26.0, `github.com/jackc/pgx/v5` v5.11.0.
- PostgreSQL 18.7 from `theseus-rs/postgresql-binaries` 18.7.0 (`aarch64-apple-darwin`, sha256 `86456c0e…d216e7` verified), throwaway cluster, Unix socket, `fsync=off`.
- Every test uses its own database. The kill tests run the engine in a child process and send it `SIGKILL`.
- Result: **34 PASS, 0 FAIL** (`go test -v -count=1`, 42 s), then S2 separately (4 s). Last log line `exit=0`.

## S1 pass conditions

| ADR 0001 S1 condition | Test | Result |
|---|---|---|
| `kill -9` during a `safe` tool → reruns with the same operation key | `TestKill9/safe_tool…` | PASS; 1 crash counted |
| `kill -9` during an `unsafe` tool → `interrupted`, no rerun | `TestKill9/unsafe_tool…` | PASS |
| `kill -9` during model streaming → retried; the committed partial becomes one `aborted` entry | `TestKill9/model_stream…` | PASS; aborted text = committed text at kill |
| `kill -9` during an approval wait → still waiting, then the signal completes it | `TestKill9/approval_wait…` | PASS; 0 crashes (no attempt was running) |
| Replay change: unsafe→safe interrupted; version change without compatibility interrupted; declared compatible + safe both times reruns with the same key | `TestReplayChange` | PASS |
| Fence check after expiry fails | `TestLeaseFence/fence_after_expiry…` | PASS |
| A commit that waits on the lease lock across the expiry instant is rejected | `TestLeaseFence/commit_waiting…` | PASS (waited 805 ms, then fenced) — **failed on the first run, see below** |
| Takeover vs in-flight commit, both lock orders; late commit after takeover rejected | `TestLeaseLockOrders` | PASS; takeover blocks until the commit ends; a commit queued behind a takeover is fenced |
| Delayed release from an old owner changes nothing | `TestLeaseFence/delayed_release…` | PASS |
| A held transaction is cut by `transaction_timeout` | `TestLeaseFence/transaction_timeout…` | PASS (cut at 512 ms with a 500 ms limit) |
| Self-fencing kills the old owner's tools | `TestSelfFenceKillsTools` | PASS; tool process killed 352 ms after renewals stalled (ttl 600 ms) |
| Live partitioned old owner, and the same runtime reacquiring, both closed and counted once | `TestAttemptsReconcile` | PASS |
| Concurrent submissions with one `request_id` → one submission; different payload → conflict | `TestAdmission` | PASS (20 concurrent callers) |
| Early, duplicate and late signals; an old approval cannot satisfy a new wait | `TestSignals` | PASS |
| Timeout racing a signal: exactly one wins, consistently | `TestSignals/timeout_races_signal` | PASS; 20 races, signal won 19, timeout 1 — both paths exercised |
| 5 interrupted attempts → `faulted`, parent settled, handler not run again | `TestCrashLimit` | PASS (handler ran exactly 5 times) |
| A clean drain is not counted | `TestCrashLimit/clean_drain…` | PASS (`drained`, crash count 0) |
| Storage blocked mid-stream: buffer ≤ 128 KiB, read stops at 64 KiB or 5 s, cancel 10 s after the stop, no retry until a commit succeeds | `TestStreamBackpressure`, `TestStreamAgeThreshold` | PASS: size stop at 120 KiB buffered (two 60 KiB chunks); age stop at 5.117 s; cancel 10.017 s after the stop; max buffer 120 KiB; retry opened only after storage recovered |
| Recovery run twice → one aborted entry and one outbox row | `TestRecoveryIdempotent` | PASS |
| NOTIFY wake latency recorded | `TestNotifyLatency` | commit + NOTIFY → LISTEN wake, 200 trials, same host: **p50 64 µs, p99 112 µs, max 223 µs** |

## Defect found: `clock_timestamp()` in a locking `SELECT` predates the lock

First run: "a commit that waits on the lease lock across expiry is rejected" **failed** — the commit succeeded after its lease had expired.

Cause: in `SELECT … expires_at > clock_timestamp() … FOR SHARE`, PostgreSQL evaluates the select list, then waits for the row lock. When the row was only locked (not updated) by the other transaction, it does not re-evaluate the list after the wait. So `clock_timestamp()` was taken **before** the wait. ADR 0001 P3 already requires the time check to run after the lock; this shows that requirement cannot be met with a single statement.

Fix (`lockLease` in `engine.go`): lock the row in one statement, evaluate the ownership and expiry check in a second statement. Applied to the commit fence, renewal and acquisition. The rerun passes. P3 gains one sentence recording this.

## S2 memory (1,000 idle sessions + 20 streaming)

`TestS2Memory`, separate process, ADR default limits (ttl 30 s, real renewal goroutines), fake model streaming 20 × 256 KiB in 1 KiB chunks. RSS from `ps`, after `runtime.GC` + `debug.FreeOSMemory` + 500 ms.

| Phase | RSS | Go heap in use | Goroutines |
|---|---|---|---|
| Baseline (pool open) | 14.9 MiB | 1.1 MiB | 3 |
| 1,000 sessions, rows only | 15.5 MiB | 1.2 MiB | 3 |
| 1,000 sessions loaded (lease + renewal goroutine each) | 21.0 MiB | 2.9 MiB | 1,003 |
| + 20 streaming, mid-stream | 36.2 MiB | 10.5 MiB | 1,044 |
| Peak while streaming (sampled every 100 ms) | 39.2 MiB | — | — |
| After eviction (all leases released) | 55.1 MiB | 6.9 MiB | 3 |

Reading it:

- One loaded session costs about **5.6 KiB of RSS** ((21.0 − 15.5) MiB / 1,000), mostly its renewal goroutine. An idle session (rows only) costs nothing in memory.
- **RSS after eviction did not fall** (55.1 MiB) although the Go heap did (6.9 MiB) and every goroutine exited. Cause not confirmed. Likely candidates: the Go runtime keeping freed spans and macOS counting pages released with `MADV_FREE` in RSS until there is memory pressure, plus pgx pool connections and buffers. Next step: repeat on Linux (cgroup memory accounting) and with `GODEBUG=madvdontneed=1`.
- Caveat: a "loaded" session here is a lease and its renewal goroutine. It holds no transcript, so this does not yet measure the transcript cost P1 names.
- One renewal goroutine per session does not scale past the measured 1,000. Batching renewals per runtime is the obvious fix if needed; not done.

## Not covered by this spike

- Leases and attempts are exercised; documents, forks, the schema compatibility registry (P4) and the keeper (P6) are not — those are S3/S4.
- The model is a fake reader; no provider client, no tool sandbox.
- Single host; no network partition between runtime and database (the "partitioned old owner" case is simulated by expiring the lease).

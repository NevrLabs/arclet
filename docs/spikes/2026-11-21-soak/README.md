# E4/E5: race detector and gateway crash soak

MacBook gate, Go 1.26.11 on darwin/arm64, disposable PostgreSQL 18.7, loopback SSE provider. No production DSN, provider, or service was used. No production Go files changed.

| Receipt | Exit | MacBook workspace suffix | SHA-256 |
| --- | ---: | --- | --- |
| [Race and preview smoke](race.log) | 0 | `vn7lX7` | `e47a777ebe5b7efff00fb3727dc53d2e8692279c57f218e693ed48e185603fb3` |
| [Initial harness setup failure](soak-setup-failure.log) | 1 | `dPy0VP` | `f7ec3e255f9f31a092639ccc47f63e4664caa232c25d073d1173366c4799f04e` |
| [Soak oracle RED](soak-red.log) | 1 (expected) | `7KGee1` | `f9f8079941d7422e66dd2669430eb9a00e144853c7138ba4b943e0170deedd41` |
| [Continuous soak: lease failure](soak-continuous-failure.log) | 1 | `XF0O3O` | `e4401097230c56752900398809c19938c929f1fc00975898a074f6f2425514f6` |
| [Bounded-burst soak GREEN](soak-green.log) | 0 | `DegPUI` | `a99e617866c088bd179c3ac36418b106800e349a0f42d1b2dfd5900c3122d193` |

- **E4:** `go test -race -v -count=1 -timeout 6m ./...` passed all five packages: 67 top-level tests and 142 subtests passed, two top-level skips (`TestHelperProcess`, opt-in `TestS2Memory`). No data race reported. `go vet`, the build, and preview smoke also passed. The instrumented suite took **80.15s** wall vs **66.72s** for the immediately following non-race suite (+13.43s); that comparison includes each invocation's build overhead, not a cold-cache estimate. The default runner stays unchanged; use the dedicated race runner under the shared lock.
- **E5 RED:** the first attempt stopped before any kill because the harness incorrectly expected an exact POST response object. The true negative control reached the oracle: seed `66`, one SIGKILL after a committed stream checkpoint, successful takeover after the original 30s lease TTL, then removal of the committed `answer` and its outbox row from the disposable database. PostgreSQL still had a `done` task with result text, and the oracle rejected it with `done turn lacks exactly one matching committed reply` (31.65s). No product code was mutated; this verifies that result text alone cannot satisfy the check.

- **Continuous-run finding:** seed `66` completed 200 random kills plus the checkpoint kill (201 restarts) in 135.52s, but failed during final drain: task 106 (`soak-direct-47`, session `direct-5`) was still running 8.071373s after its lease expired. This violates the oracle's 8s takeover grace under this workload. The preview runs sessions serially; queued turns may delay reconciliation of another expired session. The receipt does not establish whether this task would eventually have settled, because the harness stopped at the first violation. Follow-up: measure and bound reconciliation latency under backlog independently of turn execution. The bounded-burst variant preserves the same lease check but drains every 25 iterations; it is not a fix for the continuous-run finding.
- **E5 GREEN (bounded bursts):** seed `66`, 200 random SIGKILLs plus the checkpoint kill, 201 restarts, and 3,156 successful PostgreSQL snapshots in 339.35s. Of the random kills, 42 sampled an active attempt from the gateway about to be killed. All 241 admissions across 30 sessions settled: 211 direct POST IDs, 10 CLI chat IDs, and 20 one-shot occurrences; 231 committed replies, 10 cancellations without a committed reply, no faults. There were 45 interrupted attempts and 286 provider calls across 286 attempts, with no per-turn bound violations or other invariant failures.

## Reproduce

Run from the checkout root. `--out` must not exist; pick a fresh receipt name on reruns.

```sh
lane=docs/spikes/2026-11-21-soak
python3 scripts/macbook-gate.py --runner "$lane/run-race.sh" --timeout 1500 --out "$lane/race.log"
python3 scripts/macbook-gate.py --runner "$lane/run-soak.sh" --timeout 1500 --out "$lane/soak-red.log" -- --seed 66 --iterations 1 --oracle-red
python3 scripts/macbook-gate.py --runner "$lane/run-soak.sh" --timeout 1500 --out "$lane/soak-green.log" -- --seed 66 --iterations 200
```

The gate lists the checked-out commit and pins source inputs. `.../gate.sh` is the copy of the selected runner; the scratch `.../arclet` paths are built binaries. The source pin in the historical RED and setup receipts is for the earlier harness at their checkout commits, not for the final harness.

## Scope

[Soak harness](../../plans/soak.py) runs the built gateway and scriptable CLI against the preview smoke's actual SSE response bytes. PostgreSQL snapshots prove stable `(session, request, task)` identity and stable committed answer/outbox identities across restarts, cancellation without a final reply, and one admission per expected one-shot occurrence. Provider calls are counted by a unique turn tag and compared against durable attempt rows. Same-ID POST replays come *after* the first post-restart snapshot so replay can't hide a missing admission. The lease check matches attempt runtime and generation and allows up to 8s after database expiry for the worker to reconcile; the final snapshot requires all work to settle. `restart_limit` is accepted only when the interruption ledger explains it. Seed controls delays and session assignment, not OS/DB scheduling. Idle vs running is observed immediately before SIGKILL, not at the kernel's exact signal-delivery instant.

Not verified: crashes of PostgreSQL or the host, Linux runtime, external provider or tool side effects, recurring cron recovery, or a kill with an in-flight POST whose acknowledgment is ambiguous. The soak sends acknowledged requests and measures recovery of those admissions. No wave-2 sibling code was included.

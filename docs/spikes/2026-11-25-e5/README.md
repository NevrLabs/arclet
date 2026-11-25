# E5 — continuous SIGKILL soak on SR-03 fair drive

This reruns the [E5 backlog check](../../plans/backlog.md#L69) on the adopted dirty `integration/w2` checkout. The [old continuous run](../../../../arclet-lane-soak/docs/spikes/2026-11-21-soak/soak-continuous-failure.log#L260) found task 106 (`direct-5` / `direct-47`) still running 8.071373 s after lease expiry. The later bounded-burst pass gave recovery extra drain windows. Neither replaces this run. The separate [SR-03 fixture](../2026-11-25-sr03/sr03-green-1.log#L111) observed committed reconciliation about 136 ms after expiry with both task slots held.

## MacBook receipts

macOS arm64, Go 1.26.11, PostgreSQL 18.7. Baseline: dirty `integration/w2` at `15e22fc4d9609915c95c70a3de32c794dc99c471`. All four receipts match the adopted product pins (`main.go` `83462d9e…`, `engine.go` `a38c7bf6…`, `conversation.go` `2248cc58…`). The table counts successful oracle snapshots; kill/restart totals include the warm-up. Reconcile times are measured from DB lease expiry to first observed durable interruption.

| Receipt | Exit / result | Kills | Restarts | Admissions | Snapshots | Reconciled | Max (ms) | SHA-256 |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| [e5-red.log](e5-red.log) | 1 / expected lost reply | 1 | 1 | 1 | 342 | 1 | 87.254 | `2a2c25700745ed2f7bec2ea98d1175563f38d74c1eb234386762d24896ebcebc` |
| [e5-continuous-200.log](e5-continuous-200.log) | 1 / harness drift, not a product finding | 201 | 201 | 241 | 1,100 | 32 | 661.073 | `3f1827dcc86928085595e922a84d8483697605cac84220ccea08997b221e65d2` |
| [e5-continuous-200-retry1.log](e5-continuous-200-retry1.log) | 0 / seed 66 pass | 201 | 201 | 241 | 1,483 | 28 | 735.662 | `2fc73e4ffd676f013c817f54ac96b2bc633f42ec8d6cd6588bf72f36e0cb6d27` |
| [e5-continuous-seed7.log](e5-continuous-seed7.log) | 0 / seed 7 pass | 201 | 201 | 241 | 1,449 | 29 | 489.265 | `c3686d5f4434881d1fac142b3ab6b19a85527774bff829f0e8043d666268c2fb` |

Both passing runs settled all 241 admissions: 231 committed replies, 10 cancellations and no faulted turns. Each completed 50 safe tool children and 98 compaction publications. The runs observed 13 and 8 interrupted tool attempts, respectively. Both pin the final harness (`8bc9b3f960ba63c5069f528bf752d9490ed11115620002eea61df91d93bbc7be`).

RED reached the intended oracle on `warmup` / `crash-0`, task 1: after natural recovery the task was still `done` with the original result and no committed answer. The initial seed-66 run reached final drain, then the harness misclassified `context_compact` child 462 (parent 164, `direct-2` / `direct-72`) as a tool child. Current history limits legitimately create this child; the fixture correction serves the summary request and checks the child's durable publication, without changing the workload, recovery bound, or admission/reply assertions. The first two receipts pin the pre-correction harness (`c4c60a333740d9e4af0b33cd5ec7836204e99f3a008e9a658f9c8a9e051d7720`).

## Reproduce

Run from the checkout root. Use fresh `--out` names for reruns. The gate copies the runner to `gate.sh` and transfers its original path via `--include`; the runner compares both and prints SHA-256 pins before the build.

```sh
lane=docs/spikes/2026-11-25-e5
run() {
  local receipt=$1; shift
  python3 -u scripts/macbook-gate.py --runner "$lane/run-soak.sh" --include "$lane/run-soak.sh" \
    --timeout 1500 --out "$lane/$receipt.log" -- "$@"
}
run e5-red-retry1 --seed 66 --iterations 1 --oracle-red --continuous   # expected exit 1
run e5-continuous-200-retry2 --seed 66 --iterations 200 --continuous
# Only if the seed-66 continuous run passes:
run e5-continuous-seed7 --seed 7 --iterations 200 --continuous
```

## Oracle and scope

The [harness](../../plans/soak.py) initializes migrations `0001`–`0012` (owner re-pins after F6 and SR-07, which also added the required `secrets set --origin`; the four receipts above ran on `0001`–`0010`, soak.py `8bc9b3f9`) in a private Unix-socket PostgreSQL 18 fixture. It runs the real gateway, scriptable chat, and scheduler with the [preview smoke's SSE bytes](../../plans/preview-smoke.py#L398). Every fourth randomized request exercises one safe, local stdio MCP tool. Long sessions also exercise context compaction, using a fixture summary and normal `stop` SSE finish. Warm-up kills after an observed committed stream checkpoint. After warm-up, continuous mode (the default) takes a randomized series of kills without waiting for global settlement between them. Only `--no-continuous` adds a drain every 25 kills; it is not acceptance evidence.

Independent SQL snapshots check stable `(session, request, task)` identity, one submission per root, no duplicated child, no lost committed reply, exactly one answer and one outbox row with stable IDs, and cancellation without a final reply. Snapshots run before same-ID replay can hide a missing admission. The negative control deletes the committed answer and outbox row while leaving the `done` result intact.

The [SR-03 acceptance bound](../../plans/fair-drive-design.md#L22) is **strictly less than 8 s after DB lease expiry**, with a running replacement, healthy database/pool, no sustained conflicting lock, and recovery backlog within scan capacity. The harness captures the dead owner's lease before replacement, asserts that no running attempt passes that deadline, and measures expiry to the first independent snapshot of its durable interruption under a newer fence. That time includes observer lag: an upper bound on commit latency, not the exact commit timestamp. The 90 s final drain budget is separate and never relaxes the per-attempt check. No lease or TTL is edited. Seed fixes session selection and delay draws, not OS/DB scheduling. Running/idle/tool kill classifications use the last pre-signal snapshot, not the exact signal-delivery instant.

**Not verified:** PostgreSQL or host crashes or power loss; Linux/native amd64; a SIGKILL during a POST with ambiguous acknowledgment; real provider or external/unsafe tool effects and exactly-once invocation; recurring schedules; production latency outside the fixture. This soak does not isolate which recovery path won or prove a separate blocked-worker timing bound; see the focused SR-03 fixture for that.

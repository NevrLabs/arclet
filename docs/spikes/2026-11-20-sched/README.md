# Spike: B7 durable schedules (lane sched, 2026-11-20)

Design: [`docs/plans/schedules.md`](../../plans/schedules.md). Code:
[`internal/engine/schedule.go`](../../../internal/engine/schedule.go),
[`cmd/arclet/schedule.go`](../../../cmd/arclet/schedule.go). Receipts from
`scripts/macbook-gate.py` (MacBook, Go 1.26.0, PostgreSQL 18.7 scratch
cluster, runner `docs/spikes/2026-11-19-local-preview/run-fixture.sh`).

## Receipts

| File | Gate | Result | Proves |
|---|---|---|---|
| [`sched-red.log`](sched-red.log) | full, workspace `arclet-gate.WiXpyH`, exit 1, sha256 `c7c31395…c76747` | `vet: internal/engine/schedule_test.go:31:13: undefined: parseCron` | Against the unchanged engine, the lane's checks cannot even compile: the tests exercise an API (`parseCron`, `nextAfter`, `AddSchedule`, `FireDueSchedules`, …) that does not exist yet. It does **not** exercise the test bodies. |
| [`sched-green-1-month-assert.log`](sched-green-1-month-assert.log) | full, workspace `arclet-gate.B7bae3`, exit 1 | `TestCronParse/field_masks: month mask lacks 2` | Everything else already passed (all four DB test groups); the one failure was the test's own wrong assertion (`*/2` steps from the range minimum, so months 1,3,…11, not 2,4,…12). The implementation was not changed. |
| [`sched-green.log`](sched-green.log) | full, workspace `arclet-gate.3JSkug`, exit 0, sha256 `d0a6ebf5…db5c468` | 46 top-level tests PASS; fixture smoke ends `PASS: schedule fired once into history; add/list/pause/rm lifecycle held` | gofmt clean, `go mod verify`, `go vet ./...`, `go test -v -count=1 ./...`, build, and the extended preview smoke all pass with the implementation. |

## What the tests prove

- **Cron parser** (`TestCronParse`): bitmask fields, steps from the range
  minimum, dow 0/7 fold to Sunday, strict rejection of 17 malformed
  expressions; next-run table including the Vixie dom/dow OR rule and a
  never-matching cron.
- **DST** (`TestCronParse` subtests): spring-forward in `America/New_York`
  (2026-03-08) — the nonexistent 02:30 is skipped, the next run is the next
  day's; fall-back (2026-11-01) — 01:30 fires once, and the next occurrence
  is Nov 2, not the repeated hour.
- **Exactly once** (`TestScheduleFire`, `TestScheduleRace`,
  `TestScheduleClaimReplay`): a one-shot admits one submission with request
  ID `sched-<id>-<unix>` and runs to `done` as an ordinary turn through the
  fake model; eight `FireDueSchedules` calls across two engines (two
  runtimes) against one due schedule produce exactly one submission and one
  task; restoring the pre-fire row state and re-firing (a claim replay across
  a hypothetical crash between admission and advance) still admits once.
- **Catch-up and pause** (`TestScheduleFire/recurring…`,
  `TestSchedulePauseDelete`): six years of missed ticks fire exactly one
  catch-up run and `next_run_at` jumps past them; a paused schedule never
  fires even when due; resuming coalesces the missed ticks into one run;
  delete stops firing and returns `ErrNoSchedule` afterwards.
- **Validation** (`TestScheduleFire/validation`): blank/NUL/oversized prompt,
  bad name, missing session, unknown zone, malformed or never-matching cron,
  cron+at together, neither set — all refused; duplicate names per session
  are `ErrDuplicateSchedule` while other sessions may reuse the name.
- **End to end** (extended `preview-smoke.py`): through the real gateway, a
  one-shot added via the CLI fires into `arclet history` exactly once (the
  fixture model is called once), the fired row shows `paused`, duplicate
  names are refused with 409, pause/rm work and a deleted ID 404s.

## Scope of the evidence and what is not verified

- Process-crash evidence against a surviving PostgreSQL only (the spike S1
  caveat still applies): "restart between claim and admission" is exercised
  as transaction-atomic claim+admission plus an explicit claim replay; no
  `kill -9` of the gateway is performed by these receipts.
- No live recurring fire is awaited end to end (a ≥ 1-minute wait does not
  belong in the gate); recurring firing is covered by the DB tests, which
  move `next_run_at` directly.
- Two *gateways* racing is covered in-process (two engines over one pool
  each); two gateway *processes* on one socket cannot happen (flock), so the
  race test stands in for two hosts sharing the database.
- Failure of `FireDueSchedules` inside the gateway loop (a poison row's
  per-batch error path) is logged and retried by design but not exercised
  end to end.

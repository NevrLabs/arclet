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

## Review fixes (sched review v1: GO WITH FIXES)

| Finding | Change | Proof (RED on `f519d23` → GREEN) |
|---|---|---|
| F1 high: `nextAfter` could return a time not after its input across DST | a candidate counts only if `time.Date` kept the requested wall clock and it is strictly after the input | RED: `* * * * *` after `06:10Z` on fall-back returned `05:11Z`; `0 * * * *` across spring-forward returned its input. GREEN: `TestCronParse/next_runs` |
| F2 high: advance used the gateway clock | next occurrence computed from `max(occurrence, clock_timestamp())` read in the claim; the batch loop also stops on a short batch | source; covered by F1 strictness (a non-advancing next is impossible) |
| F3 high: no savepoints; a poison row blocked the queue | each row runs in a savepoint; transient DB errors leave only that row due; permanent ones (ID conflict, bad zone or cron, data/integrity SQLSTATE) disable the row; `sched-` request IDs are reserved at `POST /session` | RED: `TestSchedulePoisonRow` (row stayed enabled), `TestScheduleSQLErrorIsolated` (lock timeout rolled back the good row: fired 0). GREEN: both pass; smoke checks the reserved prefix (400) |
| F4: `-tz` default used a zone abbreviation | empty `-tz` = UTC; help text says to pass an IANA name | source |
| F5: scheduled turns skipped `ARCLET_SKILL` | `Engine.Skill` set by `serve`; scheduled turns use the same stored-skill/prompt-hash split as `SubmitTurn` | `TestScheduleReviewFixes` |
| F6: no migration; pre-sched DBs logged errors forever | `serve` refuses to start without `arclet_core.schedule`; `schedules.md` documents applying the block | source |
| F7 | `schedule list` prints the prompt through `display()` | source |
| F8 | `AddSchedule` validates, then creates session + schedule in one transaction; validation errors wrap `ErrInvalidSchedule` (400), others 503; `cron` length CHECK ≤ 128 | `TestScheduleReviewFixes` (rejected adds leave no session) |
| F9 | Vixie day rule decided by a leading `*` in the field text | RED: `0 0 1-31 * 1` and `0 0 */2 * 1` gave the wrong next day. GREEN |
| F10 | fired one-shots list as `done`, `resume` is refused (409); `fired` counts new admissions only; a recurring occurrence is skipped while an earlier one from the same schedule is unfinished | RED: `TestScheduleClaimReplay` counted a deduped replay, `TestScheduleBacklogCoalesces` queued a second turn. GREEN; smoke checks `done` and the 409 |
| F11 | `admit` closure inlined; one empty-ID check | gate |

| Receipt | Result |
|---|---|
| [review-fixes-red.log](review-fixes-red.log) | `f519d23` code with the new `schedule_test.go` and smoke: exit 1; the six failures above. `schedule_fix_test.go` (needs the new API) is not part of this run. sha256 `e7f808a6cf1befc06d0ba45a24fd01ab09b0839552caa0ae1f5ec26c1ffe0b1c` |
| [review-fixes-green.log](review-fixes-green.log) | fixed tree: exit 0, 50 top-level / 123 subtests PASS, 2 skips, 0 FAIL, all 28 input pins match; smoke PASS including the new schedule checks. sha256 `a786890c5b338d7be35043b3d23a5c8794bc36f9aa101dd3abb805b66f406c09` |

Not covered by a test: F2 clock-skew directly, F4, F6 (no test starts on a pre-sched database), F7. No `-race` run.

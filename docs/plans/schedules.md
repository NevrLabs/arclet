# B7 durable schedules (lane sched)

Design for `arclet schedule` — the Terminus cron replacement. One table, one
deterministic request ID, one claim transaction. Stdlib only.

## Model

DDL in [migration 0002](../../internal/engine/migrations/0002_schedules.sql):

    schedule(id, session_id, name, prompt, cron, tz, next_run_at, enabled, created_at)

- One-shot: `cron` is empty and `next_run_at` is the absolute fire time.
- Recurring: `cron` is a 5-field cron (`min hour dom month dow`), numeric
  fields only; `tz` is an IANA zone. `next_run_at` is the absolute instant of
  the next occurrence.
- `UNIQUE (session_id, name)`; partial index on `(next_run_at) WHERE enabled`.
- No occurrence table: the admission dedupe record **is** the occurrence
  record. Each occurrence's request ID is `sched-<schedule id>-<unix seconds of
  next_run_at>`, which is a valid request ID, deterministic, and strictly
  increasing per schedule (occurrence instants never repeat).

## Firing (exactly once)

`Engine.FireDueSchedules` claims due rows with
`SELECT … WHERE enabled AND next_run_at <= clock_timestamp() FOR UPDATE SKIP
LOCKED` and, **in the same transaction** per row, admits the occurrence via
the normal submission path (one task, inbox entry, outbox) and advances
`next_run_at` to the next occurrence strictly after the later of the fired
occurrence and the database clock read in the claim (never the gateway clock;
one-shot: sets `enabled = false`). Each row runs in its own savepoint: a
transient database error (lock timeout, deadlock) leaves only that row due for
the next tick; a permanent one (its occurrence ID already taken by a different
payload, or a zone or cron that no longer loads) disables that row and is
reported, so one bad row never blocks the others. Request IDs starting with
`sched-` are reserved: the gateway refuses them on `POST /session/{s}`.

A recurring occurrence is skipped (the schedule still advances) while an
earlier occurrence of the same schedule has not finished, so a busy session
never accumulates a queue of scheduled turns. Scheduled turns carry the
operator skill snapshot exactly like `POST /session` turns.

DST: a candidate wall minute counts only if it exists in the zone and is
strictly later than the previous fire. Times in a spring-forward gap never
fire; a wall minute repeated at fall-back fires once (at its first instant). A gateway crash or a second gateway can therefore
never double-fire: the claim and the admission commit together, and even a
hypothetical replay of the claim re-derives the same request ID, which the
submission dedupe collapses to the original admission (same payload hash) or
rejects as a conflict (never a new task).

Missed occurrences coalesce to one catch-up run: only the stored
`next_run_at` is ever fired, and the next occurrence is computed from now, so
downtime over N ticks produces exactly one run (at the stale occurrence's
request ID). Pausing stores `enabled = false`; resuming stores `enabled =
true` without touching `next_run_at`, so ticks missed while paused also
coalesce to one catch-up run, and nothing fires while disabled.

## DST

`nextAfter` walks candidate wall-clock minutes in `tz` (`time.Date` handles
rollover), skipping a month wholesale when the month field cannot match. Rules
(otherwise standard Vixie semantics):

- Spring-forward gap: a nonexistent wall time is skipped; the next run is the
  next matching wall time that exists.
- Fall-back repeat: a matching wall time fires **once**, at the earlier
  occurrence (the first instantiation); the repeated hour does not re-fire.
- dow rule: if both day-of-month and day-of-week are restricted, either may
  match; if only one is restricted, it must match.

## CLI

`arclet schedule add -session S -name N (-cron EXPR | -at RFC3339) [-tz ZONE]
PROMPT…`, `list [-session S]`, `pause ID`, `resume ID`, `rm ID`, over the same
gateway socket as everything else (`POST /schedule`, `GET /schedules`,
`POST /schedule/{id}/pause|resume|rm`). An occurrence is an ordinary `turn`
task, so its prompt and reply are visible through the existing
`arclet history <session>` (and `arclet history <session>
sched-<id>-<unix>`). Empty `-tz` means UTC; pass an IANA name (e.g. `Asia/Jakarta`) for local
time. `list` shows `done` for a one-shot whose occurrence was admitted;
`resume` refuses it. `add` validates before creating the target session.

## Existing databases

`arclet init` creates the schedule table on a new database. For an existing
preview database, back it up and stop Arclet writers, then run
`arclet migrate --plan` and `arclet migrate` before starting the new binary.
See the [A7 migration notes](../spikes/2026-11-21-migrate/README.md).

## Not in this lane

Notifications to idle sessions (the 250 ms drive poll is enough), retries of
failed occurrences (a failed occurrence is a failed turn, visible in
history), schedule editing (delete + re-add), named months/weekdays, `@`
shorthands, seconds.

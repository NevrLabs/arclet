# ADR 0013: Runtime owns the operator status projection

**Status:** accepted after independent design review on `6c65d28db17ac619502e8b53dbe8b98036bfab59`; implemented on top of AG-04 `4fde9e00176375cdbd7e2016c2d8a9ef886cfe67`, pending adoption.

## Context

[`writeStatus`](../../cmd/arclet/doctor.go) queries five runtime aggregates and task-state counts from HTTP. [`runStatus` and `printStatus`](../../cmd/arclet/doctor.go) consume the counts-only JSON report. This is a read of the running gateway, not the `doctor` install and readiness checks. The existing single statement keeps its counts and schedule projection on one database snapshot.

## Proposal

Move the query and scan together behind a typed `Engine.ReadStatus(ctx)` in the engine, reusing the existing aggregation and timestamp semantics. Return native metrics, not SQL rows or nullable SQL values. Preserve the current task-state report set as a single read-only engine-owned ordering used by the query and CLI renderer; do not expose a mutable package-level array. HTTP keeps runtime/uptime presentation, the `-1` idle age, non-null `tasks`, omission of `next_schedule` when no schedule is enabled, UTC RFC3339 formatting, and the fixed 503 diagnostic. CLI ordering and filtering of unknown fields/states, and install doctor checks, stay unchanged. Move the statement byte-for-byte, including the filters for the known states. Expose the ordered state names to the CLI as a copy or a value with no shared backing storage. The adapter-side edits to `doctor.go` and the direct-read guard must land only after AG-04 is adopted or isolated; recompile the contract on that basis. No production DDL, change to task state names, cancellation counts, or telemetry framework.

## Alternatives

- Leave the handler as-is: operationally safe today, but the transport remains responsible for knowing the storage layout and materializing aggregate rows.
- Introduce a generic metrics collector or reuse multiple existing engine queries: larger interface, different scope or consistency, and no second consumer needing a general framework.

## Verification

Preserve [`TestStatusHandlerCounts`, `TestStatusPrint`, `TestStatusCommandNeverLeaks`](../../cmd/arclet/doctor_test.go) and the composed [status smoke](../plans/preview-smoke.py). Add an HTTP contract test against a migrated disposable database: empty tasks must encode as `{}`; the idle age must be `-1`; disabled schedules must not produce `next_schedule`; after losing database access the exact fixed 503 must replace the entire report. With two enabled schedules and an earlier disabled schedule, the report must select the earliest enabled timestamp and emit it as UTC RFC3339 without fractional seconds. Before migration prove the wire behavior on unchanged production. Qualify the test with disposable controls that emit `null` for idle tasks or select the latest enabled schedule instead of the earliest. Extend the existing direct-read architecture guard to inspect `writeStatus` in `doctor.go`; show it rejects the pre-refactor handler while the wire tests still pass, then require both to pass in the complete candidate gate. Distinguish the narrow direct-access check from a transitive package rule. To exercise filtering of an unknown state, drop `task_state_check` only in the disposable test database, insert one unknown-state row and one known-state row, and require that only the known state appears in the response. The issued schema itself permits only the six reported states. Keep the SR-07 runner on its historical inputs: it binds the `doctor.go` pre-image, as recorded in ADR 0012. The B6 status probes require HTTP 200, not a specific source hash.

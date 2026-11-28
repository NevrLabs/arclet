# ADR 0005: The engine owns recent and exact history projections

**Status:** accepted after independent [design review](t3-thread://v2/6799043e-270b-42b7-b647-a0d093fbe319/thread:delegated-task:command%3Amcp%3Ab33137d4-e065-4aa7-8536-5256f3ebd810%3Adelegate-task%3Aarclet-architecture-recent-history-design-review-v1), with its four requirements incorporated below.

## Context

`GET /session/{session}` and `GET /session/{session}/{request}` read native and imported history. The [HTTP handler](../../cmd/arclet/main.go) owns decoding database rows, while the SQL lives in the [import command file](../../cmd/arclet/import.go). Import writes and history reads are different responsibilities.

## Decision

Move all three `historyRows` query branches, row decoding and recent ordering to the existing engine package. Return typed records (`Request`, `Prompt`, `State`, `Text`, `Error`), not pgx rows. One read method takes the session and the existing request selector (empty for recent, native ID or `hermes:<id>` for exact). Move the canonical archive ID parser with it and use it from the existing client/handler callers; keep identifier and status validation at the transport edge. HTTP retains the existing wire type, JSON fields and `200` array/object, `400`, `404`, and `503` behavior.

Keep recent's combined 16-row selection (native takes precedence, then newest archive rows to fill), its ascending display order, exact archive identity, cancellation projection, and unclipped error field. Map the engine record to the existing HTTP `turn` type; do not add structured parts or change the request context. Keep private engine SQL fragments for prompt/state/text. `readHistoryPage` and `readLive` temporarily retain their byte-identical copies until AG-02b/c migrate those reads; record this in the task pool with the move. No snapshot, schema, storage, importer-write or admission change. Preserve recent and exact statement semantics, even if later audit identifies a separate integrity improvement.

## Alternatives

- Leave SQL and pgx rows in the command package: cheapest diff, but storage shape and ordering remain spread across ingestion and presentation.
- Move every history and live projection together: removes the fragments in one step, but mixes a bounded read with revision-pinned snapshots and editor custody. Keep those separate, with focused tests.

## Verification

Characterize the unchanged handler with mixed persisted archive/native rows, selection and display order, cancellation, empty recent and exact lookup/refusal. Keep the real import and history continuation smokes. In the candidate, demonstrate the old row-returning query is gone and enforce that the migrated handler does not access the pool. Verify focused and full gates on disposable PostgreSQL before committing.

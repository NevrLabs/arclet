# ADR 0011: Schema readiness belongs to the migration module

**Status:** accepted after [independent design review](t3-thread://v2/6799043e-270b-42b7-b647-a0d093fbe319/thread:delegated-task:command%3Amcp%3Ab33137d4-e065-4aa7-8536-5256f3ebd810%3Adelegate-task%3Aarclet-architecture-schema-readiness-design-v1). Production baseline: `d0d412752806b8f2f52524d6eb4b64d408f19c4c`.

## Context

[`SchemaReady`](../../internal/engine/migrate.go) and [`searchHistoryScoped`](../../internal/engine/search.go) independently decide whether an inspected ledger is current and emit the same operator diagnostic. This is one rule, but these callers do not have the same transaction or error policy. History search must inspect readiness, install scope and matches in one read-only snapshot, and surface its statement timeout. The migrator needs the actual inspected state to plan and apply pending work.

## Decision

Add a private `requireCurrentSchema(ctx, tx)` in `migrate.go`. It calls `inspectSchema`, propagates the existing masked inspection error, and owns the current-ledger check and exact not-ready diagnostic. `SchemaReady` calls it in its existing transaction; search calls it through its existing error-tracking transaction in the search snapshot. Delete the duplicate condition and diagnostic in search. Search still translates its own timeout and retains its scope, query and output behavior. Leave `Migrate`, the ledger inventory, catalog fingerprint, and all issued migrations unchanged.

## Caller and change scope

- [`SchemaReady`](../../internal/engine/migrate.go) keeps its own read-only transaction. The [command wrapper](../../cmd/arclet/migrate.go) serves startup and maintenance checks, [doctor](../../cmd/arclet/doctor.go), scratch [restore verification](../../cmd/arclet/backup.go), and [workspace undo](../../cmd/arclet/workspace_undo.go). [Definition apply and memory activation](../../internal/engine/definitions.go) keep their existing readiness diagnostics and transaction order.
- [`searchHistoryScoped`](../../internal/engine/search.go) serves both [operator search](../../cmd/arclet/search.go) and [session recall](../../internal/engine/session_recall.go). Keep timeout translation, masking, scope and matching in that search path. Do not change either entry point.
- Only `internal/engine/migrate.go` and `internal/engine/search.go` need production edits. The current focused test is the behavior gate. No schema, index, config, deployment or API change.

## Alternatives

- Leave the check duplicated: a migration change can make search disagree with serve and doctor.
- Call public `SchemaReady` from search: a second transaction can observe a different revision or exhaust a one-connection pool.
- Rework the inspector to return raw PostgreSQL causes: unnecessary for ownership; it broadens the error contract and risks exposing details now masked by the inspector.

## Frozen fixture replay

Keep historical runners and receipts unchanged. [A9 model selector](../spikes/2026-11-25-a9/run-model-selector.sh), [F6 search](../spikes/2026-11-25-f6/run-session-search.sh), [F6b recall](../spikes/2026-11-25-f6b/run-recall-tool.sh), [SR-07 secret origin](../spikes/2026-11-25-sr07/run-secret-origin.sh), [write defaults](../spikes/2026-11-25-wd/run-write-default.sh), and [C1 context meter](../spikes/2026-11-26-c1-meter/run-context-meter.sh) bind one or both edited files by digest in at least one mode. The [D3s skill catalog](../spikes/2026-11-25-d3s/run-skill-catalog.sh) instead reconstructs a pinned v8 migrator from its input bytes. Replay old evidence on its original checkout. To exercise an old scenario on a new checkout, prepare and verify a separately bound runner; for D3s use the exact v8 source for the compatibility probe rather than editing the current migrator to match the historical reconstruction. None of these runners needs to change for this slice.

## Verification

Use the existing migration and doctor smoke checks and [the focused contract](../../internal/engine/search_readiness_test.go). A current ledger permits a scoped search; a pending ledger fails both entry points with the exact same existing diagnostic and no hits; the search still recognizes a statement timeout during ledger inspection and succeeds after release. Run search with a single-connection pool and hold the ledger lock from a separate pool. Qualify the fixture with two disposable controls: omit search’s version check and require the pending-ledger assertion to fail; call public `SchemaReady` inside the search transaction and require the initial successful-search assertion to fail. Also commit a pending ledger and changed matching excerpt together after the in-flight search has checked readiness. The in-flight search must return the original excerpt; the next search must refuse the pending ledger. Changing only the search transaction to `ReadCommitted` must expose the changed excerpt in the first read. With a current-length ledger containing an incorrect checksum, both readers must return the existing checksum diagnostic rather than treating it as a pending upgrade or falling back to a generic search error. Restore the disposable ledger before exercising the later cases. Qualify this assertion with a control that drops only search’s propagation of inspector errors. No upgrade, runtime deployment or storage-format change is part of this slice.

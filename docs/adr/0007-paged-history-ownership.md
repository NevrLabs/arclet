# ADR 0007: The engine owns paged history snapshots

**Status:** accepted after [independent design review](t3-thread://v2/6799043e-270b-42b7-b647-a0d093fbe319/thread:delegated-task:command%3Amcp%3Ab33137d4-e065-4aa7-8536-5256f3ebd810%3Adelegate-task%3Aarclet-architecture-paged-history-design-v1).

## Context

[`readHistoryPage`](../../cmd/arclet/main.go) implements both canonical and opt-in compacted history. It checks session existence, opens a compacted read-only repeatable-read transaction, verifies coverage, decodes PostgreSQL rows, and commits before sending JSON. The [ACP client](../../cmd/arclet/acp.go) is the production paging consumer; it independently validates cursor progress, page size and revision. Recent/exact display reads already live in the engine ([ADR 0005](0005-recent-history-ownership.md)). Model history pairs and live/editor custody are different projections.

## Decision

Expose `Engine.ReadHistoryPage(ctx, session, compacted, cursor)`; the cursor carries a typed archive/native key and optional revision pin, not HTTP text. Return a typed page with decoded turns and input parts, the next key when there is lookahead, and the optional revision and summary. Move the existing eight-row limit into `engine.HistoryPageSize`; remove the command-local constant and switch the ACP validator and its fixtures to the new constant. The HTTP adapter retains query syntax and cursor encoding, status and exact error text, field layout, and the marshaled response byte limit; ACP retains its defensive validation. No `pgx` capability crosses the interface.

Preserve the initial existence check outside the snapshot and the canonical pool read with no additional deadline. Only compacted reads use the existing transaction timeout, read-only repeatable-read snapshot and rollback/commit order. Verify published receipts and select uncovered rows in that same snapshot. Keep nil pin (latest) distinct from explicit zero (canonical rows, compacted revision 0); include the summary only on the first page. Return `engine.ErrSessionNotFound` only for an absent session. Wrap compacted open, verify, and commit failures with `ErrHistorySnapshotOpen`, `ErrHistorySnapshotVerify`, and `ErrHistorySnapshotCommit`, respectively. Return ordinary read/decoding errors unchanged. HTTP maps these outcomes to the existing 404/503 responses. Leave the coverage verifier's existing transaction-taking function in place for the frozen A10 fixture that calls it directly; do not add any new caller outside the engine.

Keep the archive-first ordering and per-source ID semantics, the ninth-row lookahead (scan it but do not decode its structured payload), `[]` for empty pages, cancellation projection, paged error clipping and structured input validation. Use the engine-owned prompt/state/text SQL terms shared with recent/exact history; `readLive` is the sole remaining transport consumer of its copies after this move. Make the structured SQL and parts decoder private once the paged handler migrates. Preserve the current parts version, empty prompt and field ordering in JSON. No schema, authorization, writer, recent/exact or live path changes.

## Alternatives

- Leave it alone: a simple-looking handler would still own storage isolation, coverage ordering and encoding policy at once.
- Extract paged and live together: would remove all projection copies immediately, but mixes repeatable-read replay with live draft and editor custody. Migrate live separately, then delete the duplicate SQL terms.
- Create a generic repository or snapshot interface: there is no second implementation; it would expose more lifetime rules instead of hiding them.

## Frozen fixtures

The [A6](../spikes/2026-11-23-b6/run-a6-compaction-red.sh) and [A10](../spikes/2026-11-23-b6/run-a10-image-red.sh) runners bind the unchanged handler signature, and the [A10 engine fixture](../spikes/2026-11-23-b6/a10_image_test.go.in) directly calls the unchanged coverage verifier. Replay historical evidence against the original source. Explicit source-digest consumers of this slice's changed files are model selector, model picker, recall tool, fair drive, secret origin, both write-default runners, context meter and cards Stop. Rebind these and any full-tree manifests before applying them to this branch; historical receipts are immutable.

## Verification

Exercise the unchanged HTTP handler against disposable PostgreSQL with mixed archive/native pages and conflicting timestamps, exact cursors and empty JSON, valid parts and invalid stored parts, and malformed query/missing-session/storage failures. Include a published nonzero revision, explicit zero, a pinned follow-up and unverifiable coverage, checking first-page-only summary and excluded IDs. Check a page rejected at the wire byte ceiling without returning a partial response. Run the same test on the candidate, plus the existing ACP tests, full suite and composed smoke. Extend the bounded AST ownership check to paged reads and prove it rejects the old handler without breaking the HTTP characterization. No general import or dependency freeze.

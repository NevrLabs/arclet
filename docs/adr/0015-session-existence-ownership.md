# ADR 0015: The engine owns exact session existence checks

**Status:** accepted after [independent design review](t3-thread://v2/6799043e-270b-42b7-b647-a0d093fbe319/thread:delegated-task:command%3Amcp%3Ab33137d4-e065-4aa7-8536-5256f3ebd810%3Adelegate-task%3Aarclet-architecture-session-existence-design-v1) on `a9161a5c34d5c2e797dd44465cd8589f6b5682b2` (AG-12).

## Context

[`openApproval`](../../cmd/arclet/main.go) is the remaining named HTTP handler that queries the engine pool directly. It and [`Engine.ReadHistoryPage`](../../internal/engine/history.go) run the same parameterized `SELECT EXISTS` against `arclet_core.session`. The query answers whether the exact row exists, not whether the ID is discoverable, the connection is trusted, or the session is authorized for any action. ACP's approval watch is the production client of `POST /session/{session}/approval/open`.

## Decision

Add `Engine.SessionExists(ctx context.Context, session string) (bool, error)` next to `ListSessions` in [`conversation.go`](../../internal/engine/conversation.go). Move the SQL and bool scan verbatim. Return the driver error unchanged. Both existing callers use it with their current contexts; delete both inline queries. No additional deadline, transaction, retry, ID validation or discoverability filter lives behind this interface. History keeps the existence check before its snapshot and maps absence to `ErrSessionNotFound`; preserve canonical and compacted history behavior.

The HTTP adapter retains the peer and HTTP/1 checks, already-bound conflict, empty-body/ID/query validation and order, eight-second timeout, and exact status/body mappings. Absent or untrusted: 404 `404 page not found\n`; invalid: 400 `invalid approval open\n`; already bound: 409 `approval connection already bound\n`; storage failure: 503 `approval open unconfirmed\n`; success: 204 with empty body. Preserve `Cache-Control: no-store` on every outcome. Assign the connection's session only after confirmed existence. Do not change socket peer verification, connection custody, approval GET/POST, authorization, schema, or startup wiring.

## Alternatives

- Leave both reads inline: keeps a duplicate exact-row lookup and the last direct pool query in an HTTP handler.
- Combine with discovery, model selection or approval authorization: these have different filtering, locking, or authority semantics. An existence result confers no permission; keep the interface narrow.

## Verification

Run the new `TestApprovalOpenHTTP` against baseline and candidate with disposable PostgreSQL. It calls the production handler with synthetic trusted-peer state, not the kernel peer-credential implementation. Check missing, unconfirmed, successful and already-bound outcomes, the validation/peer checks with storage unavailable, `no-store`, and unchanged custody on refusal. Run the existing `TestHistoryPageHTTP` on both. Extend `TestReadHandlersDoNotAccessPool` only by adding `openApproval` to its existing allowlist of checked handlers; prove it rejects the old direct query with both behavior tests passing. Run the full gate and review the exact candidate before adoption.

## Frozen evidence

A3 front-door, A2w reoffer, D3 memory, D3s skill catalog and SR-03 fair-drive fixtures exercise the existing approval-open route; its registration and wire contract do not change. B3's runner family records `cmd/arclet/main.go` via the shared [local-preview wrapper](../spikes/2026-11-19-local-preview/run-fixture.sh); editor declaration also lists it explicitly. A9s2 model picker, F6 session search, F6b recall tool, SR-03 fair drive, SR-07 secret origin, both write-default runners, context meter and cards Stop pin `cmd/arclet/main.go`. The [A9 model-selector runner](../spikes/2026-11-25-a9/run-model-selector.sh) explicitly pins `internal/engine/conversation.go` to a preimage that predates this slice. C7 and full-tree/soak projections bind the source set. Preserve all historical runners and receipts; project and bind new inputs separately before replaying on this branch. The B3 ACP/editor format-only checks are not fixed byte pins.

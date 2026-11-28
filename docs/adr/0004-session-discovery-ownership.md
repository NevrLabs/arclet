# ADR 0004: The engine owns session discovery

**Status:** accepted for the scoped extraction after independent GLM Flash [design review](t3-thread://v2/6799043e-270b-42b7-b647-a0d093fbe319/thread:delegated-task:command%3Amcp%3Ab33137d4-e065-4aa7-8536-5256f3ebd810%3Adelegate-task%3Aarclet-architecture-discovery-design-v1).

## Context

[`GET /sessions`](../../cmd/arclet/main.go) currently knows the PostgreSQL projection, filters persisted IDs before applying the page limit and maps the result to HTTP. CLI, TUI and ACP all consume the same view. [Session discovery](../plans/session-discovery.md) is not the scheduler's ready-session query, and reopening a session must not require a completed turn.

## Decision

Move the discovery query verbatim to `(*Engine).ListSessions(ctx context.Context, after string)` and share `engine.SessionPageSize` across SQL, CLI, TUI and ACP. The empty string is the first-page cursor; don't replace it with the scheduler's nullable cursor. Keep `pgx.CollectRows` so an empty page encodes as `[]`. Cursor rejection (400) and storage errors (503) stay with HTTP, and the existing route, validation and presentation remain unchanged. It remains a live keyset read, with no model call or lease, task or schema mutation. Remove the old query from the handler. Leave scheduler queries, archive and live projections, and unrelated command SQL alone. No new package, repository interface, schema or generic pagination layer.

## Alternatives

- **Leave SQL in the HTTP adapter:** least code now, but leaks session storage and filter ordering to a transport. The same seam will be needed for later read projections.
- **Extract a general repository or move all read models:** not justified by this query. It spreads migration risk across archive, compacted and live snapshots before their separate contracts are pinned.

The deletion test: removing the focused read method would force the caller to know tables, ordering, compatibility filtering and query bounds again; removing a generic pass-through repository would not lose any such information hiding.

## Verification

Run the existing composed preview smoke before and after. Pin empty arrays and HTTP error mapping; keep CLI discovery, mixed valid/invalid stored IDs, keyset pages, reopening, and absence of model calls and writes. Use a narrow architecture check to prevent the specific transport/storage coupling from returning if it can be enforced without freezing unrelated SQL. Keep history, scheduling, config, release and platform behavior out of the batch.

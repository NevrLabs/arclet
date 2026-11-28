# ADR 0008: The engine owns the live turn snapshot

**Status:** accepted after [independent design review](t3-thread://v2/6799043e-270b-42b7-b647-a0d093fbe319/thread:delegated-task:command%3Amcp%3Ab33137d4-e065-4aa7-8536-5256f3ebd810%3Adelegate-task%3Aarclet-architecture-live-snapshot-design-v1); based on `d30e5806c62b8f93a1f8f621f3db06a567e0d70c` ([ADR 0007](0007-paged-history-ownership.md)).

## Context

The [live HTTP handler](../../cmd/arclet/main.go) reads the root turn and tool cards in one PostgreSQL snapshot, then builds the response and optionally hands an editor result over. [Tool-card projection](../../internal/engine/workspace_undo.go) already lives in the engine but requires the transport to supply its transaction. Paged history does not own live attempt identity, provisional text or editor handoff.

## Decision

Move the read-only repeatable-read transaction, root query, card projection and commit into `Engine.ReadLiveTurn`. Take the session, request, validated attempt/offset, and caller-selected diff flag. Return a typed root ID, display fields, step/attempt/retry markers and cards, only after commit. Translate `pgx.ErrNoRows` at the engine method into `ErrLiveTurnNotFound`; propagate other errors unchanged. The HTTP adapter maps the sentinel to the existing 404 without depending on a driver error at this read interface. Make `ReadToolCards` private and document that it reuses the root snapshot; the live handler is its only caller. Use the existing engine prompt/state/text projection terms and delete their final transport copies. Keep distinct live rules: exact root identity, current attempt and retry detection, Unicode offsets, terminal text and unclipped terminal error.

The HTTP adapter keeps all cursor and header/body validation, editor holder lookup before the snapshot, cache policy and bounded encoding, then the existing post-commit terminal/context/holder confirmation and one-shot handoff. No PostgreSQL snapshot or durable effect may cross into editor custody, and no editor token, holder, or mailbox crosses into the engine read. Do not change cancellation or the unrelated error mapping for the cancel route.

## Alternatives

- Leave transaction ownership in HTTP: the transport still coordinates storage consistency and editor custody in the same function.
- Pass a callback to the engine for editor confirmation: leaks ownership across the seam and makes commit order less obvious. Keep the existing explicit call sequence instead.
- Merge history and live into one query module interface: shared SQL terms are not shared ordering, snapshot or custody semantics. Reuse only the projection terms.

## Verification

Pin live HTTP behavior before editing: latest attempt and retry visibility, Unicode offset, terminal/cancelled projection, unknown turn and storage failures, cache/error behavior, and cards in the same read. Keep existing editor custody and Stop tests and preserve the commit-before-encoding/confirm/take order by diff and independent review. Use the full MacBook gate, a focused DB-backed HTTP characterization, and an old-handler counterexample for the scoped AST guard. Do not claim a runtime concurrency test proved snapshot or editor ordering unless its barrier observes that boundary directly.

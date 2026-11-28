# ADR 0010: Share the gateway session-page fetch

**Status:** accepted after [independent design review](t3-thread://v2/6799043e-270b-42b7-b647-a0d093fbe319/thread:delegated-task:command%3Amcp%3Ab33137d4-e065-4aa7-8536-5256f3ebd810%3Adelegate-task%3Aarclet-architecture-session-page-design-v1). Baseline: `d30e5806c62b8f93a1f8f621f3db06a567e0d70c`.

## Context

The [CLI](../../cmd/arclet/main.go), [TUI picker](../../cmd/arclet/tui.go), and [ACP list](../../cmd/arclet/acp.go) build the same `/sessions?after=…` request and independently check the returned size and ID grammar. Their duplicate and continuation rules differ. The doctor requests `/sessions` as a reachability check; it does not consume a page and remains separate.

## Decision

Use one private client function in `cmd/arclet` to fetch a page through the existing `exchange`, using the existing escaped query, body/status handling, `engine.SessionPageSize`, and `validID`. Return an `exchange` error unchanged; on success check size before checking ID grammar. Return the existing CLI size and ID errors. Distinguish the invalid-ID error so the TUI can preserve its combined invalid-or-repeated diagnostic without parsing text. Migrate all three callers in one change; keep socket lifetime and presentation in the callers.

CLI keeps printing valid pages as received, including duplicate IDs. ACP still rejects the submitted cursor in the response, applies the same checks to its lookahead, and reports a continuation only when a nonempty next page exists. The TUI still rejects duplicates and the submitted cursor. Keep size-error precedence, no CLI partial output on refusal, and ACP’s existing JSON-RPC error. No changes to the gateway route, SQL, page shape, generic HTTP exchange, or client policy.

## Alternatives

- Share only a URL helper: it leaves the size/ID checks triplicated.
- Impose one repeat/cursor rule: it changes observable behavior, which is not needed to unify the fetch.
- Generalize transport across schedule, model, skill and editor operations: response bounds, redirects, and error contracts differ; out of scope.

## Verification

Exercise the existing callers over a disposable Unix HTTP socket before editing and after migration. Pin oversized pages, invalid IDs, repeat handling and empty/nonempty ACP lookahead after a full page. Confirm an intentionally uniform duplicate policy fails the characterization. Run the full gate and an independent implementation review; do not add an AST rule to count URL literals.

# Arclet slice 3e review: standing-memory domain out of the engine

> STATUS: COMPLETE

- Reviewer: Terminus (opus), a different model family from the GPT builder.
- Branch `feat/tools-out-3e`, head `2fd98a5`.
- Method:
  - read the full non-test diff `2e80d1f..2fd98a5` and the new `internal/memory/memory.go`;
  - grepped every former use of `Tool.memory`, `memoryTool()` and the moved helpers;
  - ran the new tracked test on the unchanged base.

## Holds
- **Pure code moved without change.** `internal/memory` holds the entry validation (32 entries, 512 B, 4,096 scalars), `DecodeArgs`, `Target`, `Change`, `PlanChange`, `CheckedReview`, `MemoryReview` and the snapshot `Block`/digest. Each body matches the removed engine code apart from the renames. The tool name, format string, description, schema, error codes and JSON tags are unchanged.
- **The engine still owns every effect:** the lease, the fence and lineage checks, the approval wait, the intent insert, the revision check, the apply/wake transaction, `approvalInstall`, binding and adoption, and all SQL.
- **`Tool.memory` is gone without changing the authority.**
  - `memoryTool()` now returns `(Tool, authority)`, with the authority computed by `declarationDigest()`. That's the same `sha256(Version, replay, Description, Schema, Scope)` that `Tool.authority()` produced for `memory: true`.
  - `approvalInstall` and `publishApproval` compare against that explicit authority. `Tool.authority()` drops the `!t.memory` term.
- **The pins are real pre-move values.** `TestStandingMemoryStaleReview` fixes the offered authority `b328dfbb…` and review bind `c55bac60…`, and checks the frozen prompt block exactly.
  - I ran the same test on the unchanged base `2e80d1f` (throwaway branch, since deleted), and it passed: [47078163964](https://github.com/NevrLabs/arclet/actions/runs/47078163964). So these hashes match what's already in existing data, and the test isn't only re-checking its own output.
  - It also covers the stale-target case: a newer revision replaces the target with a different ID matching the same literal. That refuses with `memory_stale`, writes no intent and leaves the entries alone.
- **Shared helpers moved byte-identical:** `reviewtext.Escape`/`UnsafeRune` and `strictjson.Equal`. Workspace writes keep thin wrappers around them.
- **Behavior control:** the frozen d3 fixture, run in CI only with the identical overlay (`RegisterMCPTools`→`SetMCPTools`), passes the same 13/16 arms on base ([47074668742](https://github.com/NevrLabs/arclet/actions/runs/47074668742)) and head ([47077247430](https://github.com/NevrLabs/arclet/actions/runs/47077247430)). The same three arms fail on both, for unrelated, pre-existing fixture drift:
  - O2: MCP tools now live in a separate registry;
  - O4: it assumes results come back in cross-session order;
  - O10: it expects 0008 to be the last migration.
- **Gates:**
  - RED [47075278804](https://github.com/NevrLabs/arclet/actions/runs/47075278804): `Tool.memory` and four helpers still in the engine;
  - GREEN [47077227125](https://github.com/NevrLabs/arclet/actions/runs/47077227125);
  - full gate [47077189255](https://github.com/NevrLabs/arclet/actions/runs/47077189255).

## Findings
None blocking.

- **m1:** the d3 fixture has drifted on three arms (O2, O4, O10) since November. That's unrelated to this slice. It's worth a small follow-up to refresh those arms, or to retire the archived fixture now that tracked tests cover memory.
- **m2:** `memory.MemoryReview` stutters. It was kept to minimise churn in `cmd/arclet`; rename it when something else touches it.

## Verdict

VERDICT: GO

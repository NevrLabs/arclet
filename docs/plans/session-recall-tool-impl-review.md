# Arclet F6b — implementation review: `session_search` recall tool (compact, exact-byte)

- Reviewer: Terminus (review sub-agent), 2026-11-25.
- Checkout: `/home/rpw/work/arclet-integration2`, branch `integration/w2` (adopted dirty baseline).
- Method: report-first; read set limited to the brief's allowlist ([session_recall.go](../../internal/engine/session_recall.go) whole; `git diff -U3 HEAD` recall/session_search hunks in main.go, conversation.go, run.go, search.go; the [spec](./session-recall-tool-design.md); the four `Owner repair` regions in the [fixture template](../spikes/2026-11-25-f6b/recall_tool_test.go.in)). No receipts opened; no builds, gates or network; no tracked-file edits.
- Owner-verified run evidence accepted as given, not re-derived.

> STATUS: COMPLETE

## BIND verification

`sha256sum` on the current tree; all six match the brief's prefixes — proceed.

| Input | Brief prefix | Observed | Match |
|---|---|---|---|
| [main.go](../../cmd/arclet/main.go) | `f9ba9bb0` | `f9ba9bb03d63778e…` | ✓ |
| [conversation.go](../../internal/engine/conversation.go) | `61973be9` | `61973be9e4c07ee0…` | ✓ |
| [run.go](../../internal/engine/run.go) | `e2fc0c3a` | `e2fc0c3ae50823e4…` | ✓ |
| [search.go](../../internal/engine/search.go) | `c8fb4c59` | `c8fb4c59000c84b1…` | ✓ |
| [session_recall.go](../../internal/engine/session_recall.go) | `a0cc2626` | `a0cc26263a5a6a67…` | ✓ |
| [recall_tool_test.go.in](../spikes/2026-11-25-f6b/recall_tool_test.go.in) | `8df72723` | `8df727230b891f83…` | ✓ |

## Evidence (owner-verified, not re-derived)

RED `f6b-red-owner2` `1113463f` (sole fail oracle) · GREEN `f6b-green-owner` `16fc72db` 19/19 PASS (105 pins) · full sweep `f6b-full` `2c44e1b2` 473/4/0, 27 drills, zero drift.

## Checks (file:line)

1. **Default off; only `1` enables; others refuse startup — PASS.** [main.go:797–800](../../cmd/arclet/main.go:797): `LookupEnv`; unset and `0` leave recall off; any other *set* value returns `ARCLET_SESSION_SEARCH must be 0 or 1` and aborts startup. Registration runs only under `recall == "1"` ([main.go:804–807](../../cmd/arclet/main.go:804)). Set-but-empty also refuses (fail-closed, consistent with the spec's "any other explicit value", [spec:16](./session-recall-tool-design.md:16)).
2. **Registration placement — PASS.** Inside `serve` under the acquired home lock: [main.go:789](../../cmd/arclet/main.go:789) `lockGatewayHome` → [main.go:801](../../cmd/arclet/main.go:801) `BindStandingMemory` (D3 home-locked bind) → [main.go:804–807](../../cmd/arclet/main.go:804) `RegisterSessionRecall` → D4 MCP composition ([main.go:819–831](../../cmd/arclet/main.go:819)) → listen ([main.go:837](../../cmd/arclet/main.go:837)). Repo-wide symbol grep (`session_search|SessionSearch|SESSION_SEARCH|sessionRecall|RegisterSessionRecall`, `*.go`) matched only session_recall.go, run.go:602/708–710, conversation.go:1294–1295, main.go:797–805, search.go:35 (migration-name comment), migrate.go:20 (migration list) — **no** `internal/tools/` hit; not in the workspace `tools.ReadOnly` map, no MCP export, no extra dispatcher. Name-collision guard at [session_recall.go:50–52](../../internal/engine/session_recall.go:50).
3. **Strict argument checks before the child row is stored, and again in the child — PASS.** Offered-call path: [conversation.go:1292–1297](../../internal/engine/conversation.go:1292) validates the original argument string *before* `Spawn` stores it as JSONB; invalid → fixed `{"error":"invalid arguments"}` reply, no child/intent. Validator [session_recall.go:21–43](../../internal/engine/session_recall.go:21): strict `InputFields`/`InputString`, unknown keys rejected, `null` limit → 0 → out of range via F6's `validSearchArgs` ([search.go:117](../../internal/engine/search.go:117)); schema matches spec exactly ([session_recall.go:16](../../internal/engine/session_recall.go:16) vs [spec:11](./session-recall-tool-design.md:11)). The child re-decodes with the same strict path before querying ([session_recall.go:64–67](../../internal/engine/session_recall.go:64)).
4. **Per-call scope/home binding; F6 bounded read-only snapshot with timeouts — PASS.** Registration captures the D3 scope under the home lock ([session_recall.go:53](../../internal/engine/session_recall.go:53)); every call re-derives the private-home identity and requires equality, else fixed `session search unavailable` with no adoption/fallback ([session_recall.go:70–72](../../internal/engine/session_recall.go:70)), under a 2 s outer deadline ([session_recall.go:68–69](../../internal/engine/session_recall.go:68)). The read is F6's `searchHistoryScoped` ([session_recall.go:74](../../internal/engine/session_recall.go:74), `""` session filter server-selected per [spec:20](./session-recall-tool-design.md:20)) = [search.go:122–140](../../internal/engine/search.go:122): RepeatableRead + `AccessMode: pgx.ReadOnly` ([search.go:125](../../internal/engine/search.go:125)), `statement_timeout '750ms'` ([search.go:126](../../internal/engine/search.go:126)), readiness/singleton inspection inside the same snapshot; timeout mapping preserves `ErrSearchTimeout` ([session_recall.go:75–82](../../internal/engine/session_recall.go:75); [search.go:166–167](../../internal/engine/search.go:166)). No partial hits on any error branch.
5. **16 KiB child cap, whole-result omission — PASS.** [run.go:708–711](../../internal/engine/run.go:708): `limit = min(parent reservation | maxTurnContext, sessionRecallResultLimit=16<<10 ([session_recall.go:13](../../internal/engine/session_recall.go:13)))`; [boundToolResultMeasured run.go:1038–1074](../../internal/engine/run.go:1038) with `measureEncoded=true` measures the canonical JSONB text even when over ([run.go:1050–1053](../../internal/engine/run.go:1050)), returns the standard whole-result omission (`toolContextError` + omission record, never cut JSON) at [run.go:1058–1063](../../internal/engine/run.go:1058). Legacy pre-T5 children are still capped (fallback `maxTurnContext` then the 16 KiB min).
6. **Hits labelled untrusted; delivered only as tool-message JSON data; never executed/activated — PASS.** Result envelope `{"trust":"untrusted_history","hits":[…]}`, zero hits `[]` ([session_recall.go:83–90](../../internal/engine/session_recall.go:83)); fixed description instructs evidence-only use ([session_recall.go:60](../../internal/engine/session_recall.go:60)). Delivery is exclusively the paired `Role:"tool"` message with the original call ID ([conversation.go:1225–1231](../../internal/engine/conversation.go:1225)); hit content enters history as an opaque JSON string — no code path dispatches, executes, or promotes it (spec [21](./session-recall-tool-design.md:21) framing confirmed in the implementation).
7. **Direct-root call refused — PASS.** [run.go:602](../../internal/engine/run.go:602): `allowed` requires `(root && !mcp && tool != sessionRecallName)` or `(child && Authority == tool.authority())` — a trusted direct/root `session_search` is never allowed; fresh start → `{"error":"tool not offered"}` with no child/intent ([run.go:655–660](../../internal/engine/run.go:655)); replay path yields `interrupted`, never a read.
8. **Privacy limit stated — PASS.** Spec states it outright: same-install sessions are not a privacy boundary once enabled ([spec:8](./session-recall-tool-design.md:8)); enabling grants the model/provider access to retained history, not a harmless local read ([spec:16](./session-recall-tool-design.md:16)); queries/results persist in ordinary turn records and reach the provider; curate history before enabling ([spec:21](./session-recall-tool-design.md:21)); echoed in the fixed tool description.

## Fixture repairs (all GREEN-only arms) — none weakens an assertion

1. **[recall_tool_test.go.in:935–936](../spikes/2026-11-25-f6b/recall_tool_test.go.in:935) (raw-args, absent query term).** The valid-surrogate control now uses a term absent from every row, so the zero-hit assertion (`…must reach the read`, :941) is deterministic instead of matching the committed prompt. The oracle (valid `\uD83D\uDE00` pair passes validation and reaches the read) is unchanged; the NUL/unpaired refusal arms are untouched. Repair follows the zero-hit-control rule; coverage preserved.
2. **[:1107](../spikes/2026-11-25-f6b/recall_tool_test.go.in:1107), [:1144](../spikes/2026-11-25-f6b/recall_tool_test.go.in:1144) (cap / small-budget, bind-first).** Adds `f.startReady().stop(t)` so the install binding exists through production startup before the corpus's CLI search. Setup-order only: the reservation-must-not-mask-cap check (:1116–1117), boundary arms, and the exact-omission-event assertion (:1140–1145) are all unchanged and now exercised through the legitimate bound read. Coverage preserved.
3. **[:1187–1190](../spikes/2026-11-25-f6b/recall_tool_test.go.in:1187) (timeout, provider barrier).** The advisory lock is taken only after the first provider request arrives and is released before the paired follow-up re-assembles history. This *strengthens* the arm: the 750 ms timeout now provably blocks the recall read itself (not an earlier history-assembly read), while the fixed `search timed out` / no-partial-hits assertions stay intact. Matches the prescribed barrier pattern.
4. **[:1284–1286](../spikes/2026-11-25-f6b/recall_tool_test.go.in:1284) (replay, separate-statement terminate).** Count-exactly-one blocked backend (:1288, unchanged) → separate PID select → separate `pg_terminate_backend` → confirm retired → release lock. Removes a scan-predicate side effect (57P01) without moving any assertion off its oracle; the exactly-one and unsettled-child assertions all remain.

All four repairs are in-file disclosed, fixture-only, GREEN-arm-confined, and each product-side oracle is still what its arm asserts.

## Findings

- Blockers: none.
- Majors: none.
- Minors: none.
- Confirmations (not defects): set-but-empty `ARCLET_SESSION_SEARCH` refuses startup (fail-closed); recall reads include the current turn's committed prompt by design ([session_recall.go:73](../../internal/engine/session_recall.go:73)); replay safety `Replay:"safe"` with scope-bound authority hash on children ([session_recall.go:57–62](../../internal/engine/session_recall.go:57); [run.go:602](../../internal/engine/run.go:602)).

## Verdict

**GO** — all eight brief dimensions verified on the bound bytes; the four disclosed fixture repairs preserve every assertion.
REPORT docs/plans/session-recall-tool-impl-review.md sha256 21d32a4cc95975499e7e688b5aa54ba595d8ff859fbb774f977901c18dca8920 VERDICT GO

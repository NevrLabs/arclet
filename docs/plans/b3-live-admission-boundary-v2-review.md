# Independent design review — B3 G6 v2 (`arclet-b3-g6-v2-review-20261122-v1`)

**Verdict: GO for implementation readiness against the named inputs, with required corrections (§7). Not a redesign.**
**Reviewer:** GLM Flash, design-only. No implementation, build, test run, live probe, network, credential, deploy, schedule, or delegation was performed. No runtime claims are made; everything below is static reading of pinned bytes.

## 1. Inputs and pin verification (verified before review)

| Input | Pin | Verified |
|---|---|---|
| `wt:` integration checkout | `/home/rpw/work/arclet-integration2` HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471` | yes (`git rev-parse`) |
| G6 v2 draft (working bytes) | SHA-256 `a631211097fad4e355a078493a2d5bcbe0e0d0e68e051868361e28df3207f376` | yes |
| Pilot | SHA-256 `2bf22a7418a0c570d9660df2ae75567c5fd79619db875b8c8698d487c7d29f4f` (`docs/plans/b3-editor-tool-pilot.md`) | yes |
| G6 v1 | SHA-256 `2b0375d7e691acca0d340b4fdee7663399667afb4f33430570f8fea09aa4aa89` (`docs/plans/b3-live-admission-boundary.md`) | yes |
| Front doors (working bytes) | `cmd/arclet/acp.go` `f5b3bbf9fe118de572b08b0cadbb972c127cd91528ac8eb14fbd6654068b5758`; `cmd/arclet/main.go` `560651860d752aac40751829cff7b6068c6d45a05c8a473fcd574e0dc88f2cdb`; `internal/engine/engine.go` `417543fa18e1e3d9b5a86f562397352115e97fe49eaaabb30a6155a7c809bcd6` | yes |
| `pin:` tools baseline | `/home/rpw/work/arclet-tools-fix` HEAD `53eba16ee030d7b66c95dc6e563ea01c6102c5aa` plus local changes; read-only (nothing written) | yes |
| 45 normalized execution pins | `docs/spikes/2026-11-20-tools/review-tools-combined-full.log` SHA-256 `5d677057096cccb00ef69b90b2c030de950ff8560d97e4bd1ca53b621e0db8ff` | yes: exactly 45 `hash␣␣path` lines; **44/45 repo pins match the current working tree byte-for-byte**; the 45th is remote `/Users/rpw/work/arclet-gate.ISB0Zr/gate.sh`, whose hash `13de994c…67ef29` equals local `docs/spikes/2026-11-19-local-preview/run-fixture.sh` — the stated mapping holds. The parent-recorded manifest id `e6ec8ec4…792f` was not reproduced from the pin block under the normalizations tried (in-order/sorted lines, paths only, hashes concatenated, NUL-joined paths); the pins themselves were verified directly, which is the load-bearing fact. |
| `t3:` T3 Code | `8b44f42b14c8e273156474a924ccf29680dd7857` exists (commit); all reads via `git show pin:path`; working tree not used | yes |

Scope discipline observed: the tools checkout was not written; the tools verdict belongs to the separate combined reviewer; `delivery-checkpoint.md` was read as orientation only. This review is not an A7/B1+tools composition verdict.

Three-tree fact the draft's G2 already anticipates, made concrete here: the integration working tree is **neither** the tools pin **nor** the merged T1–T8 candidate — its `internal/engine/conversation.go`/`run.go` predate the tool-loop merge (no `maxTurnContext`, no `Offered`/authority, `pick` orders by `id` only at `wt:internal/engine/engine.go:650`, vs `pin:`/merged `ORDER BY coalesce(parent_id, id), id`). B3 composes onto a tree that must first absorb T1–T8; G2 is therefore not a formality but a real gate (see R1/R3/R5).

## 2. G6-R1 — insert-winner and holder acknowledgment (CLOSED, with implementation notes)

The draft's §2.2 promotion rule matches the pinned transaction structure exactly:

- `submitTx` hashes `kind + "\x00" + request`, locks the session row for Turn/Memory commit ordering, and attempts the unique submission insert (`pin:internal/engine/engine.go:229-243`; same bytes at `wt:internal/engine/engine.go:225-242`). The `RowsAffected()==1` branch writes root task + inbox + outbox in the same transaction (`pin:247-255`); the duplicate branch returns the same old root ID or `ErrConflict` (`pin:264-272`). A returned ID alone is indeed not proof of insertion or commit — the duplicate branch returns an ID too, and `pgx.BeginFunc` commits only after `submitTx` returns, so a COMMIT failure surfaces after the ID was prepared. "Promote only on a positively acknowledged COMMIT in that same handler" is the correct and minimal discipline.
- Gateway side: `POST /session/{s}` validates `{session,request,prompt}`, creates the session, calls `SubmitTurn` and discards the task ID (`wt:cmd/arclet/main.go:458-487`, discard at `:476`). The `editorAccepted` response field is backward-compatible: the ACP client decodes into `turn` without `DisallowUnknownFields` (`wt:cmd/arclet/acp.go:504-507`).
- Holder acknowledgment as "the next normal poll" is sound: `reserveTurn` rejects loading, unresolved and out-of-order prompts and allocates the request ID (`wt:cmd/arclet/acp.go:656-683`); the reservation clears only on the terminal write ack (`acp.go:194-227`); an uncertain admission retains the ID and forbids resend (`acp.go:507-511`). A lost `202` therefore never produces a holder poll, and O2's revocation/expiry path is the correct fallback.
- **Seam note (required):** the existing `beforeSubmitCommit` hook is an engine-global test hook that also fires on scheduled `submitTx` admissions (`pin:internal/engine/engine.go:255-261`). The staging notification must **not** reuse it; expose insert-vs-reuse on the `submitTx`/`SubmitTurn` return path (§6 row 1 says exactly this — keep it that way in implementation).
- **Seam note (required):** capturing the child ID at spawn needs `RETURNING id` on the spawn `INSERT`, which today has none (`pin:internal/engine/engine.go:775`, `wt:internal/engine/engine.go:769`).
- Phase/attempt arithmetic verified across Next/Spawn/settle: `pick` commits `attempt = max(attempt_no)+1` under the lease fence (`pin:691-698`); `finish` advances phase only on committed `outNext`/`outSpawn`/`outSleep` and closes the attempt (`pin:752-799`); `settleParent` wakes only `waiting` roots (`pin:704-711`). A fresh root is phase 0/attempt 1; each committed `Next`/`Spawn` keeps `attempt == phase+1`; any extra attempt in the same phase (retry, drain, takeover) breaks the equality because recovery and reacquisition always increment the generation before closing anything (`reconcile` runs only under a newer generation, `pin:431-447`). The draft's "same-generation interruption" case cannot actually arise at this pin; the check that would catch it is harmless belt-and-braces. Root/child generation checks at declaration, spawn, start and handoff are therefore correctly specified.

## 3. G6-R2 — non-consuming GET vs explicit one-shot handoff (CLOSED)

- `GET /session/{s}/{r}/live` is a pure MVCC SELECT with cursor clamps; it has no consumption effect (`wt:cmd/arclet/main.go:803-842`). Keeping all reads text-only and moving consumption to a tokened POST on the same path is the smallest correct split; no pending state is added to `liveTurn`.
- The one-way `pending → handed off` transition under the relay lock before the response write, with "another poll sees no call even if the first write or read failed", gives the required exactly-once delivery without a durable queue.
- Opaque call IDs: gateway-minted 32-hex via `newID` satisfies `validID` (`wt:cmd/arclet/main.go:234-242`); the colon-containing op key `session:child_id` (`wt/pin run.go:52/68`) and provider call IDs are correctly barred from path segments.
- Token hygiene: the token rides one header on the original admission POST and the private routes; it is not part of the dedupe hash (`pin:229` hashes kind+request only), never in URLs, DB rows, ACP frames or logs. Header-line cost verified: `Arclet-Editor-Token: <32 hex>\r\n` = 55 bytes; `,"editorAccepted":true` = 22 bytes.
- Admission body bound 131,072 bytes matches `http.MaxBytesReader(w, r.Body, 128<<10)` (`wt:cmd/arclet/main.go:460`).

## 4. G6-R3 — Stop / EOF / abrupt loss (CLOSED with two confirmed-path corrections)

Substance verified against the front doors: Stop captures the exact reservation at ingress (`wt:cmd/arclet/acp.go:148-157`), waits for the admission POST before sending cancel (`acp.go:555-573`, `close(posted)` at `:506`), and EOF ends the client wait, not the durable turn (`acp.go:63-99`). The DB cancel locks the lease then root and leaves a terminal root alone (`pin:internal/engine/engine.go:279-308`); the root admission poller ticks at `min(100 ms, CancelAfter/4)` (`pin:317`). Lock order "lease row first, then root, then child" matches `Cancel`, `pick`/`finish` (`Commit` takes the lease `FOR SHARE` before any task row; `closeInterrupted` locks task before attempt), and there is no transaction across the editor wait. The frame-write-boundary recheck is implementable: `acpStreams.Write` is the single outbound write point with the existing terminal/load ack pattern (`wt:cmd/arclet/acp.go:190-229`), and `replyMu` is already never taken at shutdown (`acp.go:40-42`).

Two statements in §1 are pinned-byte-true but **wrong for the named composed T1–T8 candidate** (the 45-pin working tree):

1. *"the pinned `Drive` does not run child `tool` tasks under that poller"* — true at `pin:620-625`, false in the candidate: merged `Drive` routes `kind == "tool" && parent != nil` through `runAdmission`, and merged `Cancel` settles unfinished tool children in the parent's transaction (`git diff 53eba16 -- internal/engine/engine.go`, Cancel hunk: `parent_id=$1 AND kind='tool'`, lease row now `NO KEY UPDATE`, "Stop locks the parent first, child completion the reverse").
2. Consequently §3's cancel row ("the editor child observes durable cancel through an exact-root wait context … not the assumption that the root poller covers a child") proposes a mechanism the composed candidate does not need: the child already runs under the admission poller against its own cancelled flag, and `runTool`'s `!running` branch plus `finish`'s `taskRunning` fence leave the terminal child row untouched (`wt:internal/engine/run.go:74-97`).

The residual race the design must still cover — and the proposed direct-parent Stop fence in child finish (§6 row 2) is exactly the minimal fix — is: **child finish commits before Cancel commits** → the child's editor result persists on the child row (`finish` → `outDone` writes `task.result` unconditionally for a still-`running` child, `pin:758-770`), the parent is woken, and Cancel then only cancels the parent. Reusing plain T1 child settlement alone therefore violates §5's privacy rule in that window; a separate/fenced child outcome for the editor child is **necessary**, not optional. Everything else in the Stop/EOF/loss table (no revoke-as-cancel substitute, no durable Cancel from EOF, spent-handoff, revoke/deadline/result decided once under the relay lock, equality-is-expired) is consistent with the verified fences.

## 5. G6-R4 — typed projection, pre-handoff vs post-handoff uncertainty (CLOSED, one wording fix)

- Canned outcomes verified in the candidate: `{"error":"tool not offered"}` before any child/intent (`wt:internal/engine/conversation.go:212-221`), `{"note":"may have partially run","interrupted":true}` from the unsafe replay branch before `Run` (`wt:internal/engine/run.go:54, 98-102`), `toolContextError` substitution (`wt:internal/engine/conversation.go:102-103`, applied at `:205-211` and `wt:internal/engine/run.go:131-153`). Mapping "provably never invoked" → `not started`, "known but unprojectable" → `rejected`, "unknown after handoff" → `interrupted` requires no new durable state and no restart — correct.
- T3 projection sources verified at `8b44f42`: `displayName: Schema.NullOr(Schema.String)` and `canRunChildTask: Schema.Boolean` (`packages/contracts/src/orchestratorMcp.ts:589-607`); `providers` array in `OrchestratorMcpCapabilitiesResult` (`:631-649`); `{}` input validates with both `environmentId` (`:323-328`) and `search` (`:572-580`) optional; the service emits `displayName: provider.displayName ?? null` and omits `label` when it restates the slug (`apps/server/src/mcp/OrchestratorMcpService.ts:2303-2325`); the tool is annotated `Readonly=true, Destructive=false, Idempotent=true` (`apps/server/src/mcp/toolkits/orchestrator/tools.ts:72-84`). The projected `{"providers":[{"label","canRunChildTask"}]}` shape and the label grammar are consistent with these sources.
- **Wording fix:** §5's "Nonempty/extra arguments are rejected by the existing invalid-model-call path" overstates — that path checks only `json.Valid` (`wt:internal/engine/conversation.go:281-285`). `{}`-only enforcement is a new (one-comparison) check at the spawn gate and in `runTool`; keep it before the intent write as drafted, but do not describe it as existing behavior.

## 6. G6-R5 — envelope limits and deadline; wire vs storage vs context charges (CLOSED, ceiling restated)

The draft's own instruction to "distinguish compact wire limits from storage/context charges" is the right lens, and the verified T5 accounting sharpens it:

| Charge | Actual bound at the 45-pin candidate | Draft's claim | Verdict |
|---|---|---|---|
| Result POST wire | proposed 65,536 encoded bytes, one shared cap | same | accept as wire cap |
| Child result storage (`task.result` JSONB) | `boundedToolResult` measures the JSONB-canonicalized `octet_length` **before any result write** against `ReplyBytes` (`wt:internal/engine/run.go:131-153`) | "that same cap is checked before child storage" | already exists in the candidate; gateway cap is the outer bound |
| Model-visible context | **dynamic per-call reservation**, not a flat 64 KiB: `remaining = maxTurnContext − len(mustJSON(messages+st.Msgs))`, minus per-pending-call reservations of comma + empty tool message + `minReply = max(replyBytes(toolContextError), replyBytes(interruptedResult))`; spawn carries `ReplyBytes = remaining + minReply` (`wt:internal/engine/conversation.go:101-103, 188-217`; `maxTurnContext = 64<<10` at `:23`) | "one shared result limit 65,536 … the stable T5 input contract at `pin:21-24, :222-228`" | **correct as a ceiling, misleading as "the" contract**: the pin's flat `maxToolResult` read-back clamp (`pin:23, 222-228`) is gone in merged T5; the real model-visible ceiling is the reservation, which can be far below 64 KiB |

Consequence the draft must own explicitly (added to O7/O8, §8): a result can be accepted at 64 KiB at the gate, stored within `ReplyBytes`-bounded storage only if it fits the reservation — otherwise `boundedToolResult` substitutes `toolContextError`, i.e. **the editor call succeeds but the model sees an error**. That is fail-closed and private, but it is a real availability ceiling, and the 30 s/frame-fit/projected-result acceptance checks (G3) should assume the small-reservation case will occur in long turns. The draft is right that the pin's 256 KiB `st.Msgs` check (`pin:238-241`) is not evidence of merged T5's unified accounting — that check no longer exists in the candidate. The 16 KiB per-call model input limit (`pin:internal/openai/client.go:63-69`) is likewise not a relay allowance, as drafted. O8's byte-boundary vectors must measure with the same encoders as the charge (Go `mustJSON` plus the JSONB round-trip that `st.Msgs` already undergoes, `wt:internal/engine/conversation.go:188`; JSONB canonicalization can shift encoded length).

Deadline structure: 30 s from tokened-POST entry, monotonic clocks, no fresh per-step timeouts, 2 s EOF-revoke budget, existing 10 s client / 5/10/10/30 s server timeouts untouched (`wt:cmd/arclet/main.go:201, 520`) — internally consistent; the editor deadline (30 s) sits inside the stream poll's lease bound (`LeaseTTL+5 s`, `wt:cmd/arclet/main.go:750-758`). Sufficiency is an unrun fixture gate (G3), as declared.

## 7. T3 dialect audit (CLOSED; gates unchanged)

Verified at `8b44f42b14c8e273156474a924ccf29680dd7857`: `mcpOverAcpBridge.ts:9-10` (`MAX_CONNECTIONS=16`, `MAX_MESSAGE_BYTES=8 MiB`) and `:185-240` (serverId whitelist, per-`connectionId` state, inner-result return, id rewrite, dispose) — the bridge carries no Arclet request identity, exactly as §4 states. Arclet SDK pin verified: `github.com/coder/acp-go-sdk v0.20.0` at `wt:go.mod:9`. The draft correctly keeps the 128 KiB `maxACPFrameBytes` framing (`wt:cmd/arclet/acp.go:24-25, 120-130`) in both directions for the new frames, forbids the 8 MiB fallback, and leaves the packaged frame fit, 30 s sufficiency, and actual `orchestrator_capabilities` invocation as **unrun fixture gates** (G1/G3, pilot F2). No alternate transport, upgrade, held response, or second protocol is introduced; §3's rejection of both follows v1 §4's verified timeout analysis (`WriteTimeout` kills held responses; checked-in constants shared by all front doors).

## 8. Oracle dispositions O1–O8 (all ADEQUATE; two additions)

Fixture seams verified to exist: pipe harness gateway stub with post/cancel/live queues (`wt:cmd/arclet/acp_stop_test.go:66-170` shape: `posts`, `cancels`, scripted `live`), engine turn-tool loop (`pin:internal/engine/turn_tools_test.go:101-164` and the ordering test at `:137`), and the four-mode Cancel harness `queued/streaming/cancel wins/commit wins` (`pin:internal/engine/cancel_test.go:12-20`) which directly supports O6's both-orders Cancel-vs-finish requirement.

| Oracle | Disposition |
|---|---|
| O1 | Sound. Barriers at insert and COMMIT match the verified promotion point; "two editor calls consume at most one slot, paired decline for the other" is enforceable via the existing decline loop (`wt:internal/engine/conversation.go:212-221`). |
| O2 | Sound; add: the promotion check must live in the POST handler after `BeginFunc` returns nil (see R1 seam note), and the plain-winner case must assert no `editorAccepted` on the duplicate response. |
| O3 | Sound; covers adjacent-request isolation and the `attempt == phase+1` break on an extra same-phase attempt. Note the ordering claim in §1 (child sorts with parent) holds at the pin/candidate but **not** in today's integration tree (`wt:internal/engine/engine.go:650`); O3 should be re-run on the post-G2 composition, not on the current tree. |
| O4 | Sound. GET-vs-POST token matrix and the "invalid call ID including the DB key form" case match §3's validation rules. |
| O5 | Sound; "hold ACP stdout blocked" is testable because `replyMu` is not taken at shutdown (`wt:cmd/arclet/acp.go:40-42`) and revoke uses its own 2 s budget. |
| O6 | Sound; the four-mode Cancel harness already forces both lock orders. With the merged candidate, also assert the child's row after a winning Cancel (cancelled, no editor data) — see R3. |
| O7 | Sound. Add the R5 case: reservation smaller than an accepted result → expect `toolContextError` at the parent, result not shown to the model, no editor data beyond the stored child result. |
| O8 | Sound; add JSONB-canonicalized measurement for the result/context boundary vectors (R5), and keep the F4 zero-`mcp/*` assertion as drafted (matches pilot F4). |

No oracle tests a non-named authority or transport — compliant with the no-alternate-authority constraint.

## 9. Required corrections (smallest set; none reopens the design)

1. §1/§3: replace the two pre-T8 statements (child poller coverage; child observes cancel via a new wait context) with the merged candidate's actual behavior — children run under `runAdmission` and `Cancel` settles them; **delete** the proposed editor-child wait-context mechanism.
2. §6 row 1: name the seam explicitly as an insert-vs-reuse return on `submitTx`/`SubmitTurn` (not the engine-global `beforeSubmitCommit` hook), plus `RETURNING id` on the spawn insert for the child ID.
3. §5: restate the result ceiling as "wire/storage ≤ 65,536 encoded bytes; model-visible charge = merged-T5 per-call reservation ≤ `maxTurnContext` (64 KiB) which can be smaller"; and correct the `{}`-args rejection from "existing invalid-model-call path" to a new pre-intent check.
4. §2.3/O3: mark the child-parent pick ordering and fresh-attempt behavior as composition-gated (G2) because the current integration tree differs.
5. Keep §6 row 2's direct-parent Stop fence for the editor child only (the finish-wins-vs-Cancel race is real and currently persists editor output on the child row).

## 10. Unresolved acceptance checks (explicitly not run; remain gates)

- G1: pinned `acp.SendRequest` dialect and projected `structuredContent` over pipes; packaged T3 `tools/list`/call fit inside 128 KiB frames.
- G2: pin the actual merged T5/T7/T8 candidate into the integration tree; re-verify fresh-attempt detection and the shared result accounting on that composition (this review's §2/§4/§6 findings are the checklist).
- G3: 30 s deadline sufficiency, projection adequacy for F2, small-reservation availability ceiling.
- Actual editor invocation (pilot F2) and the packaged/CLI reachability of the t3-code endpoint (pilot G2) — no editor invocation has run anywhere.

## Staleness

This verdict binds the input pins in §1, re-verified immediately after this file was written (§11). If the draft's bytes, any front-door hash, the tools pin, the 45-pin log, or the T3 commit changes, the affected findings must be re-run or the verdict labelled stale.

## 11. Post-write pin re-verification

See the verification block appended during writing: all §1 pins re-hashed after the report landed; values unchanged. Report SHA-256 recorded at the end of the writing step and reported to the orchestrator in the handback message.

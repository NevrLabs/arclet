# Design review — docs/plans/redaction-layer-design.md (GLM Flash, cross-family to GPT author)

STATUS: COMPLETE

Reviewed bytes: `docs/plans/redaction-layer-design.md` (77 lines) on branch `integration/w2`, HEAD `c2d9f21bbf37890dd9ecb6da65ef23dee9fe5247`, adopted dirty working tree. No builds, gate runs, or network; no checkout mutations; exactly one new file (this report).

## 1. Binding verification

- Brief pin: design doc sha256 `421e10a039162fe0a17aa7a32ab72e1decaaaa4412962fa64a02c603b01645a4` — recomputed, **match**.
- Design line 3 basis: HEAD `c2d9f21bbf37890dd9ecb6da65ef23dee9fe5247` — recomputed via `git rev-parse`, **match**; branch `integration/w2` confirmed.
- Sources table (design lines 49–77): all **27/27** SHA-256 rows recomputed from current bytes — **match**, zero drift. Every row is a current byte pin, so every citation below resolves against the pinned bytes.

## 2. Citation audit

Method: backtick-aware extractor over the design (its citations are inline code spans, not markdown links), parsing `path:line–line,line` and same-row shorthand `:` ranges, with the brief's read-allowlist as a scope filter (checkout, `~/work/hermes-upstream`, `~/repos/t3code`, `~/repos/pi-mono` — source-only). Result: **53 verified / 0 stale / 0 not-found**. The three harness-tree citations (design line 46) resolved inside the permitted trees and were read there.

Meaning spot-checks (in-bounds + supports the claim, sampled across every boundary row):

- `internal/engine/engine.go:257–351` — `submitTx` validates, dedupes by payload hash, persists input verbatim into `task` + inbox entry (engine.go:344–351): "validate/serialize but persist text; no content scrub" is accurate.
- `internal/engine/engine.go:1102–1115` — `settleParent`/`finishDone` write the same result bytes to `task.result` and parent `signal_value`: "stores and forwards the same result" is accurate.
- `internal/engine/run.go:686–725` — child path calls `boundToolResultMeasured` (run.go:722); parent==nil returns `Done(res)` unbounded (run.go:712): "direct tools bypass the bound helper" is accurate.
- `internal/engine/run.go:944–969` — editor receipt bounded via `boundToolResult` (run.go:964). Accurate.
- `internal/engine/run_tests.go:468–469,533–567` + `run_tests_linux.go:428,455,526` — tail ring buffer discards head bytes, then `fit(limit)` + `boundToolResultMeasured` (run_tests.go:469): "strips controls and clips, not secrets/PII" is accurate.
- `internal/tools/mcp_stdio.go:475–546,590–618,680–687` — bounded projection (`mcpProject`, 16 KiB cap at :591–593), stderr discard loop at :680–687. Accurate.
- `cmd/arclet/acp.go:2133–2163` — `projectACPEditorResult` projects the editor reply to a compact providers JSON. Accurate.
- `internal/openai/client.go:199–240` — marshals the full body (:199), sets `Authorization: Bearer` separately (:218), fixed transport/status errors (:213,:231): no body scrub, auth not in body. Accurate.
- `internal/engine/workspace_undo.go:210–212` — raw `pre_bytes` persisted in `workspace_undo` (raw undo preimage). Accurate; "never alter undo bytes" is the correct requirement.
- `internal/engine/conversation.go:1230–1261,1413–1419` — parent wake feeds `t.sigval` into the tool reply (:1250–1261) and `encodeContext`→`streamModel` (:1413–1419). Accurate.
- `internal/secrets/store.go:304–378,392–432` — origin-bound AAD (`arclet:provider:v2:<name>\0<origin>`, legacy `aadPrefix+name`, :392–397), size-bounded read (:307–308), destination-verified `Resolve` (:369–378), `openToken` bounds checks (:418–433). Accurate; SR-07 claim holds.

Citation verdict: every cited anchor supports the claim it carries. No stale pin, no shifted anchor, no misread.

## 3. SECURITY — is the first-slice seam the single choke point?

**The seam is real.** Fresh tool results converge on exactly two return sites in `runTool` before settlement: the shared bounded helper (`boundToolResultMeasured`, run.go:1048–1084) and the direct-path return (run.go:712). Both then flow through `finish` → `finishAttempt` → `finishDone` (engine.go:1388→1111–1115) into `task.result` + parent `signal_value`, and the next provider request receives them from `signal_value` at conversation.go:1250–1261. Protecting at those two sites — before the JSONB `octet_length` measure, settlement, and parent signal — means protected bytes are what is stored, what wakes the parent, and what the provider sees. The design's placement ("protect direct path and shared bounded helper before SQL", design line 40; "Re-encode before the existing size checks", line 21) matches the code exactly.

Exact-match inventory of every tool-result path on adopted bytes (brief item 1):

| Path | Adopted flow | First-slice coverage |
|---|---|---|
| Child model-invoked tools (incl. workspace reads/list/search) | runTool → `boundToolResultMeasured` (run.go:722) | **Covered** — shared helper, allowlisted |
| MCP stdio results | child-only by admission rule (run.go:612: `t.parent == nil && !mcp` excluded) → shared helper | **Covered** — no mcp_stdio.go edit needed |
| Editor replies | runEditorTool → `boundToolResult` (run.go:964) | **Covered** |
| run_tests stdout/stderr | runTestsChild → `boundToolResultMeasured` (run_tests.go:469) — surviving tail only | **Covered for the tail**; discarded head is a residual (Minor 3) |
| Recall | child-only (run.go:612) → shared helper with recall limit (run.go:718–721) | **Covered** |
| Direct/root tools (`t.parent == nil`, submitted via `Engine.Submit`/`submitTx`, engine.go:237–257,344–351) | runTool → `Done(res)` unbounded (run.go:712) | **Covered** — "protect direct path" is in the allowlist; this is the one raw producer outside the helper (verified by exhaustive `Done(` sweep: all other returns carry fixed strings or status objects) |
| Subagent results | `runSubagent` → `Done(result)` (run.go:1748) → `settleSubagent` writes `task.result` (run.go:1693); parent reads it at run.go:1598–1599 | **Not covered** — echo-only risk (see below), named residual |
| Compaction summaries | `runCompaction` (run.go:1366) — model output over history | **Not covered** — quotes already-protected history after slice 1 |
| Historic/replayed signals | legacy_wake path reads pre-layer `signal_value` bytes (conversation.go:1250–1259) | **Not covered** — design explicitly defers to next slice (design line 9) |

Absence proofs: `e.Handlers` has no assignment anywhere in `cmd/` or `internal/` (grep zero hits), so the custom-handler result path (engine.go:1160–1169) is dead code — no bypass there. No other `INSERT INTO arclet_core.task` sites exist beyond `submitTx` (user/turn input, out of scope) and the child spawn (engine.go:1398).

Subagent residual, stated precisely: the subagent model gets no tools (run.go:1760–1763 — plain system+user messages), so raw secrets reach a subagent result only by echoing the parent prompt or its own generation. Parent prompts are assembled from context that already holds protected tool replies, so after slice 1 the echo path carries placeholders, not raw store values. Legitimate defer; Minor 4 asks for the exact anchors to be named in the design so the next slice's read-boundary work does not re-derive them.

**HMAC placeholder (design line 25):** key derivation from the private installation key with domain separation is the right construction (key separation from the AEAD key at store.go:403). 96 bits of HMAC-SHA-256 is sufficient: the tag's only adversary-visible use is equality, and tag equality confirms only a value the holder already possesses (producing a colliding tag requires the value itself; false positive 2⁻⁹⁶) — the "no oracle via tag equality that matters" claim is sound. Tag stability across an install/key epoch is correctly scoped. If tags are kept, name the KDF (HKDF-SHA-256 with a distinct info string) at fixture freeze (folded into Minor 1).

**Fail-closed:** design lines 24 and 26 cover it on every failure mode that matters — invalid encoding, detector/inventory failure, ambiguous framing, budget exhaustion, store/authentication/size failure, unterminated private-key block — with a fixed `redaction_unavailable` withhold and never a raw fallback. This matches the standing fail-closed policy. GREEN orders (line 42) require oversize/invalid/inventory-failure arms without raw fallback, so the behavior is gated, not just asserted.

**Streaming/clipping:** "Protect complete decoded units before clipping/paging" (line 27) is enforced by placement at the seam (protection wraps before the helper's own storage-limit clipping). Two honest residuals: run_tests discards head/tail bytes *before* the seam (undetectable fragments — disclosed at line 39, unscheduled placement, Minor 3), and provider-streaming protection is spec'd (buffer one completion) but correctly outside the slice-1 claim ("protection of the tool-result seam, not … every-egress coverage").

**Security grade: no Blocker.** The seam claim is accurate for fresh tool results; every bypass is either covered by the allowlisted edits or disclosed as a named residual.

## 4. USER-INTENT (grade 2)

User decision (binding, 2026-11-26): "we definitely [need] a secret and PII protector/redactor. should be a separate layer." Standing policy: useful out of the box (default ON, no approval prompts), fail closed, runtime evidence.

- **One separate layer, narrow API:** yes — `internal/redact` owns matching/replacements/limits/counts with a single `Protect(ctx, surface, payload)` entry (design line 21); callers select typed content fields; serialized-JSON regex and routing/auth/intent bytes are explicitly excluded. No scattered scrubbing. The allowlist (line 40) is five files, four of them existing, with "no edits to tool-specific matchers, conversation, provider or ACP" — the layer shape matches the decision.
- **Default ON:** yes — detectors ON at every covered sink including storage (line 22), no model override, no approval prompt, no blanket bypass; opt-out is operator-only, gateway-startup, prospective. Matches "useful out of the box" and "sensitive caps off by default" is not violated (the default is protection, not restriction of ordinary tool semantics: "without changing limits or tool semantics for clean input", line 39).
- **First slice delivers the incident class:** yes, for Arclet's own tool results. The 2026-11-26 class — a credential in tool output reaching model/transcript — is prevented post-adoption for fresh results: store-known values by exact match (the RED oracle uses exactly this path), provider-key/token/PEM/JWT shapes by the high-confidence detectors, before `task.result`, parent `signal_value`, and the provider request body. Not prevented (all disclosed or named above): discarded-head test output, subagent/compaction text, historic rows, user-typed input, provider responses, import/search/export surfaces. That is the tool-result seam the design claims — no more, no less — and the claim is honest (line 39).

**User-intent grade: delivered out of the box for the core class; no staged-subset trap.** The one intent-adjacent risk is the email/phone scope, handled as Major 1 below.

## 5. SIMPLICITY (grade 3) — over-built items and smallest safe cuts

**(a) HMAC-tagged placeholders vs plain `[REDACTED:<class>]` — over-built for slice 1.** The tag's only slice-1 consumer is the GREEN "stable tags" control, which a plain class placeholder satisfies trivially (same input → same literal output is inherently stable). Tags are not audited (line 26 excludes them), not used for dedupe (line 23 uses a keyed request digest), and no operator surface reads them. The tag drags in key derivation + HMAC code + an epoch concept before any consumer exists. **Smallest safe cut:** `[REDACTED:<class>]` for slice 1; keep the overlap winner rule (exact > stronger > longest > leftmost, line 25 — that rule is needed regardless); introduce tags when a consumer lands. Minor 1.

**(b) Per-PII-class operator opt-out at slice 1 — over-built.** It is a relief valve for false-positive pain on classes that (per (d)) should not ship in slice 1 at all. Config surface + prospective-only semantics + a GREEN isolation arm, defending against a problem the slice shouldn't have. **Smallest safe cut:** defer with (d). Part of Major 1.

**(c) Budgets/latency targets as gates — half over-built.** The structural limits are real guardrails and cheap to enforce fail-closed: 64 KiB per protected unit, 128×4 KiB inventory with 64 KiB combined cap, JSON depth 32 (line 28). Keep those as gates. The ≤10 ms p95 and ≤50 ms deadline are self-declared "gate, not measurements" (line 28) — freezing arbitrary unmeasured numbers into fixture assertions costs fixture effort and re-pins when the first real measurement disagrees. **Smallest safe cut:** structural limits stay enforced; p95/deadline become non-gating measurements in slice 1, gated only after a baseline exists. Minor 2.

**(d) Email/phone in slice 1 — wrong slice.** The covered surface is a coding agent's tool output: `read_file`/`search` over repositories full of `git log` author emails, package manifests, CODEOWNERS, commit metadata. Design line 35 concedes "Email aliases/examples can match". Default-ON email redaction there corrupts exactly the metadata the model needs (who authored a commit) with no measured false-positive baseline — that degrades the out-of-the-box experience the standing policy demands, and operators would respond by disabling classes, which is the failure mode the opt-out knob in (b) exists to paper over. The binding user decision requires a secret-and-PII protector to exist; it does not require email/phone in the first slice, and the incident class is credential-shaped. **Smallest safe cut:** slice 1 = store exact values + high-confidence credential shapes; email/phone move to slice 2 with measured FP data from slice-1 operation. **Major 1** (it is baked into the GREEN orders at line 42 — "exact/shape/email/phone controls" — so it must be amended before fixture freeze, not after).

**(e) Decrypt-for-match inventory — the new bounded reader is justified, not over-built.** The existing store API cannot serve it: `Resolve` (store.go:369–378) is endpoint-gated and single-value; `readRecord` (store.go:304–310) is by-name only; there is no list/iterate API. The design's reader reuses the existing primitives — `aad`/`openToken` for authenticated decrypt, the `minSealedBytes/maxSealedBytes` bound pattern, the existing transaction when present (no nested pool checkout) — inside the already-allowlisted store.go. Plaintext stays out of SQL (inventory SELECT returns sealed bytes only), logs, and redaction output. **Keep as designed; no cut.** The fresh-snapshot semantics (line 24) are also correct and are exercised by the RED order setting the value *after* gateway startup.

## 6. RED oracle quality (grade 4)

- **Single behavioral failure on adopted bytes:** yes — order (2) is the sole RED behavior; order (1)'s route/execution/follow-up-identity/readback checks are explicitly controls, and missing traffic/readback is classified setup failure, not RED (line 42). On adopted bytes the value must reach the follow-up request body (conversation.go:1250–1261 feeds the tool reply into `messages`), so the oracle fails behaviorally, not at setup.
- **Exact diagnostic:** "failing only with `FAIL: stored secret reached provider request body`" (line 41) — fixed, greppable, unique.
- **Independent readers:** RED scores the decoded, call-ID-paired provider request captured provider-side; GREEN holds the follow-up response while independently reading `task.result` and parent `signal_value` from the DB, then checks ACP live/reload frames without dumping payloads (line 42). Independent of the producing process.
- **Non-shape-matching synthetic:** yes — "full non-shape-matching value" (line 42) means only the exact-match store detector can catch it, so the RED→GREEN delta isolates the inventory+exact-match machinery end to end (provisioning, snapshot freshness — value set after gateway startup, matching, placeholder substitution, storage, context, provider body). This is a well-chosen oracle.
- GREEN preserves the payload-marker requirement ("require the marker and placeholder, never the value") so dropping whole payloads cannot pass, and the provider echo derives only from observed tool content — consistent with the standard fixture discipline.

**RED oracle grade: sound.**

## 7. Findings

**Blockers: 0.**

**Majors: 1.**
- **M1 (design line 42, orders; line 35, email/phone row; line 22, opt-out).** Slice 1 freezes email/phone PII detection plus the per-PII-class operator opt-out into the GREEN orders on a surface where benign matches dominate (author emails in git logs/manifests), with no measured false-positive baseline. Amendment (owner applies before fixture freeze): restrict slice 1 to store exact values + high-confidence credential shapes; move email/phone detection, the per-class opt-out, and their GREEN arms to slice 2. User intent is unaffected (credential class carries the incident).

**Minors: 4.**
- **m1 (design line 25).** HMAC-tagged placeholders over-built for slice 1 — no consumer beyond the stable-tag GREEN control. Cut to `[REDACTED:<class>]`; keep the overlap winner rule; add tags (plus named KDF, HKDF-SHA-256, distinct info string) when a consumer exists. Fixture impact: replace the stable-tags GREEN arm with identical-placeholder-text assertion.
- **m2 (design line 28).** ≤10 ms p95 / ≤50 ms deadline as gates are unmeasured numbers; keep structural limits (64 KiB unit, inventory caps, depth 32) as the enforced fail-closed gates and demote latency to non-gating measurement until a baseline exists.
- **m3 (design line 11 vs line 40 allowlist).** The run_tests required placement "scan before discarding head/tail bytes" is unschedulable in slice 1 (run_tests.go/run_tests_linux.go are not in the allowlist). State the deferral explicitly in the first-slice paragraph (or expand the allowlist) before fixture freeze. Residual to disclose: credentials wholly inside the discarded head of test output are undetected in slice 1; the surviving tail is protected via the shared helper (run_tests.go:469).
- **m4 (design line 9).** Name the deferred subagent/compaction anchors exactly — write at run.go:1693 (`settleSubagent`), context read at run.go:1598–1599, `runCompaction` at run.go:1366 — with the echo-only rationale (subagents have no tools, run.go:1760–1763; parent prompts contain already-protected tool replies), so the next slice's read-boundary work starts from exact sites instead of re-deriving them.

## 8. Verdict

GO-with-amendments (maps to GO in the trailer). No Blocker: the seam claim is verified accurate on the pinned bytes, the layer shape and default-ON posture match the binding user decision, fail-closed behavior is specified and gated, and the RED oracle is a clean single-behavioral instrument. Apply M1 and m1–m4 to the design doc (scripted unique-match replacements, re-pin the design hash, changelog line) before fixture authoring; M1 and m1 change GREEN arms, so they must land before the fixture freezes.

REPORT docs/plans/redaction-layer-design-review.md sha256 bce1eb4d461302b97bda63f2f3187090e582aad4ca7b0975036da56e0f01c3af VERDICT GO

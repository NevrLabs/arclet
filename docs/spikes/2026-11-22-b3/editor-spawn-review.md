# Independent implementation review — B3 C2 spawn receipt (`arclet-b3-editor-spawn-review-20261122-v1`)

**Verdict: GO** — scoped to the exact pinned source below: `Lease.finishWithChild` returns the spawned child ID obtained from `INSERT … RETURNING id` inside the existing fenced `finish` transaction, and only after that COMMIT is positively acknowledged; a stopped parent, a non-spawn outcome, any error, and an ambiguous commit (rows durable, reply lost) all report zero; every existing `finish` caller and the settlement SQL are behavior-preserving; and no editor registration, relay, live dispatch or child-ID authority beyond this receipt is introduced. This is a source-and-receipt review of synthetic fixture evidence only. It grants no runtime, real-editor, packaged-T3, dispatch/relay, release or publication clearance, and does not clear O2, the admission-side `editorAccepted` check, or C2's dispatch half. Unrun gates are §8.

**Reviewer:** independent review sub-agent (GLM Flash). Static source reading, Git, hashes and receipt parsing only. No builds, tests, gate reruns, SSH, network/service or live Hermes/Terminus/T3 probes, no `~/.hermes` access, no secrets, no delegation, PR actions or publication. The only file written is this one; analysis scratch lives outside the repo.

## 1. Inputs and pin verification (verified before review)

Basis: `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471` plus the frozen unstaged payload (the working tree is the review subject). All three receipts open with `checkout 15e22fc4d9609915c95c70a3de32c794dc99c471 (with uncommitted changes)`. Governing context read: [AGENTS.md](../../../AGENTS.md), [G6 v3](../../plans/b3-live-admission-boundary-v3.md) row C2 (spawn half: `RETURNING id`, bind the actual child ID only after spawn COMMIT succeeds, preserve ordinary callers), [ADR 0002](../../adr/0002-b3-editor-result-stop.md) (child-finish fence unchanged, editor-only), and the [checkpoint](../../plans/delivery-checkpoint.md) spawn-receipt paragraph.

| Input | Expected SHA-256 | Verified |
|---|---|---|
| [editor-spawn-red.log](editor-spawn-red.log) | `9559dcaa0c5e76fe00426fe0353ebe39f33e36e43dfa3ea82415639096ff85be` | yes |
| [editor-spawn-green.log](editor-spawn-green.log) | `9d1713aba0ee1c31ad19f732d10a97cdebd5439efe6fc22076a7ac926a221a0a` | yes |
| [editor-spawn-full.log](editor-spawn-full.log) | `779fc36d3ab8c93530ee00d3c23289a1b51449feb9d7b2469230416f9c6aaf5e` | yes |
| [editor-admission-full.log](editor-admission-full.log) (RED-preimage donor) | `dc5fbe0534b2fb830fee45dbfcf78dd715c7cb5a10c17ded7c35d3ee823f5507` | recorded |

Pin parse: RED 70, GREEN 69, FULL 69 — each a clean `hash␣␣path` map, no duplicate keys, no conflicting digests. Workspaces `R3uznn`/`B7SyTM`/`IxpBHZ` match the checkpoint's recorded runs.

**RED engine binding.** RED pins `engine.go` at `eb569ef6960a6f332279856ca4541179d88a0726484e3e6f88bc29d46f199a01`, byte-identical to the `editor-admission-full.log` engine pin: the spawn RED sat on the unchanged admission-slice engine, itself reached from the reserved-slice baseline by the previously reviewed deltas. Every other RED pin re-hashes clean against the current tree.

## 2. Manifest normalization (gate.sh remapped by hash)

Each receipt pins the foreign launcher once as `/Users/rpw/work/arclet-gate.<suffix>/gate.sh` with digest `2314942ba07b4e62d56c7196f714a0127ace1100ea41f5bf8298da46813514cc`, equal to [run-fixture.sh](../2026-11-19-local-preview/run-fixture.sh) byte-for-byte; `scripts/gate.sh` (`d55dbb0a…`) stays put. Remapping by hash equality and rebuilding each manifest as path-sorted `<hex>␣␣<repo-relative-path>\n` (trailing newline), exactly the briefed encoding — matched on the first computation, no variant search needed:

| Receipt | Pins | Rebuilt manifest SHA-256 | Expected | Result |
|---|---|---|---|---|
| RED | 70 | `380426482cf675f8ef2f275fa1d5265318af4e89ab6736c5bdcae35b6682ab19` | briefed | **exact match** |
| GREEN | 69 | `a494cc2533a9bba4bf06bdc26e0bcd866fa6964a57d7286e7308a0736e827bda` | briefed | **exact match** |
| FULL | 69 | `e9595660e8eebf4aebec1ee95009418d40a228848341333f71457fe4da6f1836` | briefed | **exact match** |

Worktree binding: GREEN and FULL bind 69/69 against the current tree, including [engine.go](../../../internal/engine/engine.go) at `e3ef36715807f922e100652b3921a442e20787cf7b99600d14dbeed846ba4c2b` (the shipping bytes) and the focused runner [run-editor-spawn.sh](run-editor-spawn.sh) at `cfc5c3b1421bb385ee43ca02979811e5f0032ac618ce7f5c76a3402eb2474c19` (`bash -n` clean). RED binds 69/69 against the tree with `engine.go` taken against the admission-full pin (§1) and the shim pin against its generation template (§3); the shim file is correctly absent from the tree.

## 3. Pin-map deltas

- **RED → GREEN:** content change is exactly `engine.go` (`eb569ef6…` → `e3ef3671…`); the only path removed is the ephemeral baseline shim `internal/engine/editor_spawn_baseline_test.go`, pinned at `3083c9962f042b0b1d55e1d95af6a291dea1df2b25ff70681db6fbecbeaa670f`. That pin is reproduced by hashing the exact template [run-editor-spawn.sh](run-editor-spawn.sh) `printf`s (`return 0, l.finish(ctx, t, out, extra)`), proving both the generator's exact output and its cleanup (`test ! -e`, `trap … rm`, file absent from the tree). The fixture ([editor_spawn_test.go](../../../internal/engine/editor_spawn_test.go), `54a097df…`) and every other input are pin-identical across RED and GREEN — same test: the shimmed baseline fails the receipt, the real implementation passes.
- **GREEN → FULL:** `+` `docs/spikes/2026-11-21-doctor/populated-v4.sql` (`f7238b32…`, the known composed-gate SQL fixture), `−` `run-editor-spawn.sh` (the focused-only staged runner input), zero changed shared pins — the expected focused-vs-composed accounting, path by path. All shared bytes identical.
- **Compilation proof of RED shape:** at RED the generated shim defines `finishWithChild`; had RED `engine.go` also defined it, the package would fail with a duplicate-method compile error instead of the observed behavioral failure — so `finishWithChild` (and the `finish` wrapper) are new in GREEN, and RED's `finish` carried the old error-only contract the shim mimics.

## 4. RED preimage — disclosure

An exact in-memory reversal of the GREEN `finish` → wrapper + `finishWithChild` restructure was attempted against the RED pin (`eb569ef6…`) and did not reproduce it across the plausible variant space (tail shape, INSERT statement form, fence comment, const placement — 11 hashed candidates, all in memory, none applied to the tree). The RED execution tree is instead bound by: (i) hash identity with the admission-full engine pin (§1), whose own delta chain is hash-proven in the adopted admission review; (ii) the pin-level input delta (§3); (iii) the compilation argument that `finishWithChild` is new in GREEN; and (iv) full-suite behavioral coverage of the GREEN bytes (§6). Consequently the RED→GREEN in-file delta outside the finish region is bounded by the receipt chain rather than by exact preimage reversal. Recorded as N1; not load-bearing for any briefed claim.

## 5. The spawn receipt path — source trace

- **Existing fences first** — [engine.go:781](../../../internal/engine/engine.go#L781) runs the body inside `Lease.Commit`, which takes the lease row (`lockLease … SHARE`, [engine.go:505-518](../../../internal/engine/engine.go#L505)) before anything else. For an editor-shaped finish (`outDone` tool child, [engine.go:778-779](../../../internal/engine/engine.go#L778)) the direct root is locked before the child (`FOR NO KEY UPDATE`, [engine.go:785-790](../../../internal/engine/engine.go#L785)), `taskRunning` locks the child row ([engine.go:791](../../../internal/engine/engine.go#L791), [861-865](../../../internal/engine/engine.go#L861)), and the editor attempt-done UPDATE is gated on exact lineage, current runtime and lease generation ([engine.go:799-810](../../../internal/engine/engine.go#L799)) — the ADR 0002 fence, untouched by this slice. Ordinary finishes keep their plain attempt-done update ([engine.go:811](../../../internal/engine/engine.go#L811)).
- **`RETURNING id`, no follow-up lookup** — the `outSpawn` branch scans the child ID straight from the insert: `INSERT … RETURNING id` → `Scan(&childID)` ([engine.go:827-829](../../../internal/engine/engine.go#L827)); the parent's `waiting` update runs only if the scan succeeded ([engine.go:829-832](../../../internal/engine/engine.go#L829)). No post-commit SELECT anywhere on the path.
- **Acknowledged commit only** — `childID` is returned only when `Commit` returns nil ([engine.go:853-856](../../../internal/engine/engine.go#L853)); `pgx.BeginFunc` surfaces a lost COMMIT reply as an error, so a committed-but-unacknowledged spawn returns `(0, err)` even though the row is durable. A stopped parent returns before the insert with `(0, nil)` ([engine.go:792-794](../../../internal/engine/engine.go#L792)); a non-spawn outcome never assigns `childID`; every error path returns zero. The doc comment states the contract ([engine.go:770-771](../../../internal/engine/engine.go#L770)).
- **Preserved callers and settlement** — `finish` ([engine.go:765-768](../../../internal/engine/engine.go#L765)) is now a wrapper that discards the ID; all eleven existing call sites are textually unchanged ([run.go:199,386,393,395,398](../../../internal/engine/run.go#L199), [conversation.go:76,173,176,195,207,226](../../../internal/engine/conversation.go#L76), [engine.go:760](../../../internal/engine/engine.go#L760)); the only settlement SQL delta in the file is the spawn INSERT gaining `RETURNING id`/`Scan`. `settleParent`, `outDone`/`outNext`/`outSleep` branches are unchanged.
- **No editor/relay authority** — `finishWithChild` is unexported; its only production caller discards the ID. The slice touches no `cmd/` file, registers no editor handler, dispatches nothing, and grants no token/phase/live-slot authority. The fixture's child is written through the ordinary `outSpawn` path (the editor fence branch requires `outDone` and is not exercised here); nothing picks or runs the child. O2 (`editorAccepted` on an editor-tokened duplicate) is explicitly out of scope and unimplemented here.

## 6. Observed outcomes — from the receipts only

- **Behavioral RED** ([editor-spawn-red.log](editor-spawn-red.log), workspace `R3uznn`): exit=1. Top-level `TestSpawnCommitReceipt` FAIL with subtests `committed` FAIL at [editor_spawn_test.go:71](../../../internal/engine/editor_spawn_test.go#L71) — the receipt assertion ("receipt identifies exact committed child = 0, want 2"), exactly the missing mechanism — while both controls PASS: `stopped` (no child inserted, root `{"cancelled":true}`, receipt zero) and `lost_commit_reply` (exactly one dropped COMMIT reply, error returned, durable row proven on a separate connection, receipt zero). No skips, no smoke, no setup fatal before the assertion.
- **Focused GREEN** ([editor-spawn-green.log](editor-spawn-green.log), workspace `B7SyTM`): exit=0, one test and all three subtests PASS, no skips, 69/69 pins.
- **FULL** ([editor-spawn-full.log](editor-spawn-full.log), composed gate on the GREEN tree, workspace `IxpBHZ`): exit=0, recounted from the log — **130 top-level PASS / 0 FAIL, 254 subtest PASS / 0 FAIL** (counted separately), four inherited skips (`TestReviewStepGatewayProcess`, `TestHelperProcess`, `TestS2Memory`, `TestTurnHelperProcess`), 388 `=== RUN` lines = 130+254+4, 27 column-zero `PASS:` smoke checks, "No vulnerabilities found." Census delta vs `editor-admission-full.log` is exactly `+TestSpawnCommitReceipt` with its three subtests; no test removed; same skips.
- **Fixture character** — [editor_spawn_test.go](../../../internal/engine/editor_spawn_test.go) is test-only on a disposable per-subtest database: the lost-reply fault reuses the admission slice's protocol-level `dropCommitReply` conn ([editor_admission_test.go:71-93](../../../internal/engine/editor_admission_test.go#L71)) — COMMIT is sent normally, its reply hidden once, the connection closed, the drop counted — and durability is proven by a query on an unaffected connection ([editor_spawn_test.go:58-59](../../../internal/engine/editor_spawn_test.go#L58)). The committed mode asserts the receipt equals the durable row (`child == stored`, line 71); its `max(id)` exactness rests on the fixture's fresh single-child-per-parent database, as designed. The `lost_commit_reply` mode swaps only the transaction transport (`lease.e` pool), keeping lease identity and generation.
- **Selector audit** — `-run '^TestSpawnCommitReceipt$'` matches exactly the one new test in the package inventory; no stale or removed test exists (census delta above).
- **No BLUE run exists** for this slice and none is claimed. All observations come from the receipt logs; nothing is extrapolated from source reading.

## 7. Findings

**Blockers: none. Design defects: none.**

- **N1 (Minor, evidence-bound, recorded):** the RED `engine.go` preimage was not byte-reconstructed (§4). Scope outside the finish region rests on the hash chain and full-suite behavior rather than exact reversal; the shipping GREEN bytes themselves are pinned by two receipts and reviewed in full at the changed region. No action required for this slice; re-prove by exact reversal on the next delta that touches `engine.go`.
- **N2 (recorded, intended):** a stopped parent yields `(0, nil)` — zero with a nil error. The doc comment defines zero as "no confirmed spawn"; production callers discard the ID and the fixture asserts it. Future callers must not read `0` as a receipt even when `err == nil`.
- **N3 (recorded, no action):** committed-mode exactness uses `max(id)` over that parent's editor-tool children; exact only under the fixture's fresh single-child guarantee, not a general lookup pattern — appropriate for a disposable fixture, not to be copied into product code.

## 8. Unrun gates — explicitly not run and not cleared by this review

- **Real dispatch** — no editor invocation, registration or live child execution has happened anywhere in this slice; the exact child ID is bound to a synthetic spawn only.
- **O2** — the editor-tokened duplicate / `editorAccepted` admission check: separate, unrun.
- **C2 dispatch/relay half**, packaged editor acceptance (pilot F1–F4), G1 frame fit, G3 projection bounds, remaining O1–O8 orders, native-platform, SR-03 soak, hosted-route and release acceptance: all unrun.
- No runtime, deployment, publication, live-registry-tool or packaged-T3 clearance is expressed or implied anywhere above.

## 9. Post-write re-verification

After this file lands: HEAD re-read as `15e22fc4d9609915c95c70a3de32c794dc99c471` on `integration/w2`; the working-tree status delta is exactly this report file; the three briefed receipt logs re-hashed — unchanged; the normalized manifest digests recomputed — unchanged. All analysis state lived in memory or scratch outside the repo; the only durable write is this report.

Report identity: `/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-spawn-review.md` — SHA-256 recorded at handback.

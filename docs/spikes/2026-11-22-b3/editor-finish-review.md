# Independent implementation review — B3 editor-child finish fence (`arclet-b3-editor-finish-review-20261122-v1`)

**Verdict: GO** — scoped to the exact pinned source below. The editor-child finish delta implements the ADR 0002 child-finish bullet correctly: the lease → root → child lock order holds on every settlement and picking path, the session+lineage+attempt predicates are exact, all three parent states (waiting / cancelled / missing-or-not-waiting) are handled fail-closed, recovery through takeover settles only canned outcomes through the same fence, and the Cancel parameter change is semantically identical. No blocker found. This is a source-only review: it grants no runtime, dispatch/relay, live-origin, real one-shot child-ID binding, packaged-editor, or release clearance. Unrun gates are listed in §8, not counted against the slice.

**Reviewer:** independent review sub-agent (GLM Flash, implementation review of GPT's builder slice). Static source reading, Git and hashes only. No builds, tests, gates, SSH, network/service or live Hermes/Terminus/T3 probes, `~/.hermes` access, config/state/secret access, delegation, schedules, PR actions or publication. The only file written is this one. No runtime or release verdict is expressed anywhere below.

## 1. Inputs and pin verification (verified before review)

Basis: `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471` plus the frozen working tree (148 changed/untracked/deleted rows captured at review start, `/tmp/b3finish-status-before.txt`, outside the repo). The working tree is the review subject, not drift; every source claim cites these working-tree bytes. All three receipts print `checkout 15e22fc4d9609915c95c70a3de32c794dc99c471 (with uncommitted changes)` as their first line.

| Input | Expected SHA-256 | Verified |
|---|---|---|
| [editor-finish-red.log](editor-finish-red.log) | `398d2c7a6ff0d7d4f94e637214e82e7fea1bbe5635e1a74b5dcc535f9cb6cc58` | yes |
| [editor-finish-green.log](editor-finish-green.log) | `325f93355d9b341401f4bfeb53b69e6d1e4d344baddf5577956e649e95edc12e` | yes |
| [editor-finish-full.log](editor-finish-full.log) | `0b3fadc7dc7ec383f9d69c594cfbf7f8f859a7cef6e7289e1d1a2f2d746c0851` | yes |
| RED engine.go preimage (`/home/rpw/work/arclet-c6-i5-red/internal/engine/engine.go`) | `c3a6325979800047fb04e5ebc24f08c31d0501cb657f1e42dab753fbf515603e` | yes |
| GREEN engine.go (owner worktree) | `e4b23be4c2f1bb07febed00087d2b639f30c9e841291c931747640fda3555223` | yes |
| [G6 v3](../../plans/b3-live-admission-boundary-v3.md), [ADR 0002](../../adr/0002-b3-editor-result-stop.md), [ADR 0002 review](../../adr/0002-b3-editor-result-stop-review.md), [ADR 0001](../../adr/0001-arclet-core.md) P2/P3, [AGENTS.md](../../../AGENTS.md) | read as governing docs (C1/C4/C5 + O6 delta) | yes |

**66-pin rebinding, all three receipts (independent reproduction):** each log parses to exactly 66 `hash␣␣path` records (a contiguous 66-line manifest block per log), no duplicate paths before or after remapping. The foreign launcher pin (`/Users/rpw/work/arclet-gate.P8DnzH/gate.sh` in RED, `…YKnzHM…` in GREEN, remapped by pattern, not by string) carries digest `2314942ba07b4e62d56c7196f714a0127ace1100ea41f5bf8298da46813514cc`, which equals the local [run-fixture.sh](../2026-11-19-local-preview/run-fixture.sh) byte-for-byte — the hash-equality proof the remap requires. Normalized manifests were rebuilt as `<hex>␣␣<repo-relative-path>\n` sorted by repo path (the **path-sorted** encoding; not line-sorted), trailing newline, with gate.sh mapped to the runner path above:

| Receipt | Rebuilt manifest SHA-256 | Expected | Result |
|---|---|---|---|
| RED | `4f5751c6f1af35447a18ea2bac9dfd2e4e56e1f74c77e06535777b89c7a7cb6b` | same | **exact match** |
| GREEN | `1c936fb1fdae361c9a46c0c52ed6d36508079af1d9a4a071c39a24a79e78536d` | same | **exact match** |
| FULL | `3c332e818dfec3bf208bcb86da1bc4e5da18f44650c3028e108f713f0fd39d22` | same | **exact match** |

Pin-to-tree verification: RED binds 66/66 (65 pins byte-equal to the owner worktree; `internal/engine/engine.go` equals the provided preimage in `/home/rpw/work/arclet-c6-i5-red`, not the owner worktree — as a RED pin must). GREEN and FULL each bind 66/66 against the owner worktree, including engine.go at `e4b23be4…`. Cross-receipt pin-map deltas:

- **RED → GREEN: exactly `internal/engine/engine.go`** (`c3a63259… → e4b23be4…`). No added, removed, or otherwise changed pin. The focused test bytes ([editor_finish_test.go](../../../internal/engine/editor_finish_test.go), `43cf0c13…`) are identical in both receipts, so the same test failed on the preimage and passes on the candidate.
- **GREEN → FULL: `+` `docs/spikes/2026-11-21-doctor/populated-v4.sql` (the known late smoke-only pin), `−` `docs/spikes/2026-11-22-b3/run-editor-finish.sh` (the focused-only staged runner input), zero changed pins** — the expected focused-vs-composed input accounting, path by path.

## 2. The delta under review

Two hunks in [engine.go](../../../internal/engine/engine.go), against the RED preimage:

1. **Cancel parameterization** ([engine.go:297](../../../internal/engine/engine.go#L297), [engine.go:314](../../../internal/engine/engine.go#L314)): the discard CTE's tool-name literal `'orchestrator_capabilities'` becomes `$3`, fed by the new package const `editorToolName` ([engine.go:760](../../../internal/engine/engine.go#L760)).
2. **Editor finish fence** ([engine.go:762-842](../../../internal/engine/engine.go#L762)): outcome/lineage detection, parent-first lock, exact attempt-close predicate with a rows-affected gate, and the refusal path. The non-editor branch is byte-identical to the preimage.

## 3. Cancel parameter change — semantically identical: confirmed

`editorToolName` is the compile-time const `"orchestrator_capabilities"` — byte-identical to the literal it replaces. pgx binds a Go string as a text parameter; `input->>'tool' = $3` compares text to text exactly as the unknown-type literal did. The substitution is the only change inside `Cancel`'s statement (verified by the full-file diff: one CTE line plus the added third `Exec` argument); the CTE shapes, the `discarded`/`stopped` predicates, the checkpoint/signal stripping, the attempt close, and the `pg_notify` are unchanged. No other occurrence of the literal exists in non-test source (grep over `internal/`, `cmd/`: only [engine.go:760](../../../internal/engine/engine.go#L760)). **Semantically identical.**

## 4. Independent trace of the finish fence

### 4.1 Detection is durable-fact-based

`editor` requires `out.kind == outDone && t.kind == "tool" && t.parent != nil` and `input.tool == editorToolName`, parsed from the task's own input ([engine.go:767-769](../../../internal/engine/engine.go#L767)). Task input is written once at spawn and never updated (no `UPDATE … SET input` exists; the only task-insert writers are `submitTx` for roots at [engine.go:245](../../../internal/engine/engine.go#L245) and `finish`'s spawn insert at [engine.go:817](../../../internal/engine/engine.go#L817), fed solely by the offered-authority gate at [conversation.go:212-221](../../../internal/engine/conversation.go#L212)). The fence keys on engine-written durable lineage — no token, live slot, phase heuristic, or message scan, exactly as ADR 0002 requires. All terminal editor outcomes — projection, `cancelled`, canned `interrupted`, error — are `outDone`, so every settlement of an editor child passes through the fence.

### 4.2 Lock order across all settlement and picking paths

Worker commits take the lease row `FOR SHARE` with a post-lock ownership check ([engine.go:502-517](../../../internal/engine/engine.go#L502)); `Cancel` takes it `FOR NO KEY UPDATE` first ([engine.go:277](../../../internal/engine/engine.go#L277)); `Acquire`/reconcile take it `FOR UPDATE` ([engine.go:413](../../../internal/engine/engine.go#L413)). Conflicting lease modes serialize Cancel against every worker commit and Acquire against everything, so no cross-path interleaving can split any of the orders below:

| Path | Task-row order |
|---|---|
| Cancel | lease → root (`FOR NO KEY UPDATE OF t`, [engine.go:284-287](../../../internal/engine/engine.go#L284)) → children → attempts |
| Editor finish (new) | lease → root (`FOR NO KEY UPDATE`, parent-first, [engine.go:771-779](../../../internal/engine/engine.go#L771)) → child (`taskRunning`, [engine.go:846-850](../../../internal/engine/engine.go#L846)) → attempt → root again (held) |
| Ordinary finish | lease → child → attempt → parent (settleParent, [engine.go:716-723](../../../internal/engine/engine.go#L716)) |
| Root answer / Next / Spawn / Sleep | lease → root → entries/outbox or children |
| Stream checkpoint / drain | lease → root guard → live row ([run.go:245-253](../../../internal/engine/run.go#L245), [run.go:338-363](../../../internal/engine/run.go#L338)) |
| pick / reconcile | lease `FOR UPDATE` → picked task `FOR UPDATE` ([engine.go:668](../../../internal/engine/engine.go#L668)) → attempts |
| Signal | task row only, no lease ([engine.go:875](../../../internal/engine/engine.go#L875)) — holds one row, waits for nothing else |
| Schedules | schedule rows `SKIP LOCKED` → session row ([schedule.go:312](../../../internal/engine/schedule.go#L312)) — disjoint from all task/lease orders |

The ordinary path's child→parent order and the editor path's parent→child order cannot cycle: the editor finish holds the parent and waits only on its own child; an ordinary sibling finish holds a different child and waits on the parent; no transaction ever waits on a row the other holds in reverse. Two concurrently running children of one parent are unreachable (spawn commits one child and parks the root `waiting`; [engine.go:816-821](../../../internal/engine/engine.go#L816)). `settleParent`'s `WHERE state='waiting'` is re-evaluated after the row lock, so a lost race writes nothing. **No deadlock surface and no ordering violation.**

### 4.3 Exact session+lineage+attempt predicates

- Parent gate: `id = child's parent AND session_id AND parent_id IS NULL AND kind='turn' AND state='waiting'` ([engine.go:774-776](../../../internal/engine/engine.go#L774)) — exact direct root, root-only, turn-only. A nested or non-turn parent would refuse (`ErrFenced`); no path produces those today (dormant-safe).
- Attempt close: `task_id, attempt_no, runtime_id, lease_generation, state='running'`, `attempt_no = max(attempt_no)` for the task, plus a full re-check of the child's session/parent/kind/name lineage — and `RowsAffected() != 1 → ErrFenced` ([engine.go:788-799](../../../internal/engine/engine.go#L788)). Settlement is bound to the current attempt under the fence-checked generation; a stale attempt (any cause) writes nothing. The `runtime_id`/`lease_generation` terms are redundant with the lease fence inside one transaction but harmless defense in depth.
- Cancel's discard predicate keeps its `(session, parent, kind='tool', input.tool)` lineage, now parameterized. **Exactness caveat (recorded, per the reserved-name rule):** no production registration offers `orchestrator_capabilities` yet — the name exists only as the const and in tests — so today no production writer can create a matching child; the predicate is dormant-safe and its exactness activates only when the gated editor admission lands. Re-grep every task-insert writer at that point (both writers are enumerated above; the importer inserts no task rows).

### 4.4 Waiting / cancelled / not-waiting parent, and recovery

- **waiting** (test mode `waiting`): parent locked, current attempt closed `done` (clean finish, no crash charge), child `done` with the projection, parent woken `ready` with `wait_result='child'` and the projection as `signal_value`. Asserted at [editor_finish_test.go:56-60](../../../internal/engine/editor_finish_test.go#L56).
- **cancelled** (`cancel_first`): Cancel committed first, so the parent is terminal (`waiting=false`) and the child is already `done`/`{"cancelled":true}`; the fence reaches `taskRunning=false` and returns nil, writing nothing ([engine.go:780-783](../../../internal/engine/engine.go#L780)). Asserted at [editor_finish_test.go:61-64](../../../internal/engine/editor_finish_test.go#L61). The reverse total order (finish commits first, Cancel second) is the stop-settlement slice's coverage, still passing on these bytes (`TestCancelSettledEditorResult/{signal,checkpoint_after_takeover}` in the full log).
- **not waiting** (`no_wait`): parent exists but is not `waiting` → `ErrFenced` before any write; the transaction rolls back, leaving the child and its attempt untouched. Asserted at [editor_finish_test.go:65-69](../../../internal/engine/editor_finish_test.go#L65) — this is the behavioral RED (below). No engine writer can produce this state while the child's attempt is running (settleParent requires the child to settle; Cancel closes the child in the same transaction; Signal cannot move a `waiting` root), so the guard fires only on out-of-band or mixed-writer state — the documented one-directional single-version boundary. The consequence is fail-closed: the child attempt stays `running` until a takeover reconciles it (`closeInterrupted` → `ready`, one crash charge), then replay rules settle a canned outcome — which passes through this same fence under the new attempt and generation. **Confirmed correct and consistent with ADR 0002's "a recovered child may settle a canned outcome, never generate a new projection".**
- **Recovery/takeover generally:** a pre-takeover finish dies at the lease fence; a post-takeover finish runs under the new generation and settles whatever the replay rules allow (unregistered/unsafe → `interruptedResult`, [run.go:98-108](../../../internal/engine/run.go#L98); cancelled → [run.go:95-97](../../../internal/engine/run.go#L95)), with `tool.Run` never reached — zero editor re-invocation by construction.

### 4.5 C1/C4/C5 conformance on these bytes

- **C1** unchanged and confirmed: editor/tool children run under `runAdmission` ([engine.go:633](../../../internal/engine/engine.go#L633)) and poll their durable `{"cancelled":true}` flag ([engine.go:333-341](../../../internal/engine/engine.go#L333)); Cancel closes unfinished children in the root transaction. The fence adds no new polling context or second settlement.
- **C4** predicates untouched: `pick` orders `coalesce(parent_id,id), id` ([engine.go:668](../../../internal/engine/engine.go#L668)), attempts take `max+1` with the recorded generation ([engine.go:703-707](../../../internal/engine/engine.go#L703)); the fence consumes but does not alter phase arithmetic. The real one-shot child-ID/phase binding remains unimplemented (declared; §8).
- **C5/ADR 0002** child-finish bullet implemented as specified: editor-only fence, exact direct root locked before the child under the lease fence, settle-and-wake in one transaction, ordinary tools byte-identical.

## 5. RED quality and receipt reconciliation

- **Behavioral RED confirmed.** On the preimage bytes, `TestEditorResultFinish/waiting` and `/cancel_first` PASS (they exercise pre-existing Cancel behavior) and `/no_wait` FAILs at [editor_finish_test.go:68](../../../internal/engine/editor_finish_test.go#L68) — "editor finish stored a projection without its waiting root" (red log line 74). That is the contract assertion for exactly the new fence; no fixture/setup fatal precedes it (fixture state assertions at test lines 25-38 passed), and the run exits 1. The test bytes are pinned identical across RED and GREEN.
- **GREEN:** all three subtests PASS, exit 0, same 66-pin input set.
- **FULL composed gate on the GREEN tree:** exit 0; 131 top-level results (127 PASS, 0 FAIL, 4 SKIP) plus 246 subtest results (246 PASS, 0 FAIL, 0 SKIP) across six `ok` packages (`cmd/arclet`, `internal/engine`, `internal/importer`, `internal/openai`, `internal/secrets`, `internal/tools`). The four skips — `TestReviewStepGatewayProcess`, `TestHelperProcess`, `TestS2Memory`, `TestTurnHelperProcess` (full log lines 228/435/490/591) — are the same four inherited from the 60-pin composition receipt (lines 126/319/374/475). `TestEditorResultFinish` (3 subtests), `TestCancelSettledEditorResult` (2), `TestCancelTurnTool` (4 modes) and `TestCancelAdmission` (4 modes) all PASS. Counts were recomputed from the log, not taken from any banner.

## 6. Limits of TestEditorResultFinish (classification)

| # | Limit | Classification |
|---|---|---|
| L1 | Injects the synthetic outcome at `finish` ([editor_finish_test.go:50](../../../internal/engine/editor_finish_test.go#L50)); no tool registration, no `runTool`, no editor call — tests the settlement boundary, not live origin | Intended scope per ADR/fixture rule; not a gap |
| L2 | Sequential orders only; no concurrent Cancel-vs-finish interleaving | Covered by the lease lock-mode argument (§4.2) — two total orders, each proven by a sequential deterministic case; acceptable per the fixture rule |
| L3 | `no_wait` state is manufactured by raw SQL (`UPDATE … state='ready'`, [editor_finish_test.go:46](../../../internal/engine/editor_finish_test.go#L46)); the test is labeled as isolating the parent guard | Valid unit oracle for the guard; it pins that the guard exists and fails closed, not a production interleaving (none exists — §4.4) |
| L4 | No takeover/recovery case inside this test (recovered child settling a canned outcome through the fence) | Unrun gate — belongs to ADR 0002's O6/O7 rows, still open (§8); verified here by code reading only |
| L5 | No assertion on intent immutability or `/live` step in this test (not applicable — finish touches neither) | Covered elsewhere (`TestCancelSettledEditorResult` asserts step/intent on the Cancel side); no gap |
| L6 | Real one-shot child-ID/phase binding, dispatch/relay (gateway Stop → Cancel wiring), live origin | Explicitly not implemented — declared scope boundary, unrun gates (§8) |

## 7. Findings

**Blockers: none. Design defects: none.**

- **N1 (Minor, comment only):** `Cancel`'s doc comment "Stop locks the parent first, child completion the reverse" ([engine.go:271-274](../../../internal/engine/engine.go#L271)) predates the delta and is now half-true: editor child completion locks the parent first, like Stop; only ordinary child completion is reversed. One-line comment fix, no behavior change.
- **N2 (recorded, no action):** the dormant-predicate caveat (§4.3) and the ErrFenced strand behavior (§4.4) are properties of the specified design, not defects; both are bounded by the documented single-version pilot scope.

## 8. Unrun gates — explicitly not run and not cleared by this review

- **O1–O8** on the pinned composition (ADR 0002's O6 table as amended; v3 C1–C5 oracle additions) — none has run as a full set; the focused slice covers only the finish-side three-mode oracle.
- **G1** SDK/editor wire dialect and packaged 128 KiB frame fit; **G3** 30 s deadline sufficiency, projection adequacy, small-reservation ceiling.
- **Real one-shot child-ID/phase binding** (v3 C4's `attempt == phase+1` authority, O3 same-phase extra pick) — not implemented.
- **Dispatch/relay** (gateway Stop → Cancel wiring, relay takeover) — not implemented. **Live origin / real editor invocation** — not implemented; pilot F1–F4 and the pilot's G2 endpoint reachability remain unrun. No editor invocation has happened anywhere.
- Mixed-version writer enablement remains forbidden per ADR 0002; re-grep the reserved-name predicate's writers when the gated editor admission lands.
- Per AGENTS.md and the brief: implementation clearance is scoped to this slice's source; the composed candidate still owes the parent's checkpoint update and the remaining gates. No runtime or release verdict is given.

## 9. Post-write pin re-verification

After this file landed: HEAD still `15e22fc4d9609915c95c70a3de32c794dc99c471`; the three receipt logs, the RED preimage and the GREEN engine.go re-hashed — unchanged; the 3×66 pins re-verified with the same remapping and all three normalized manifest digests recomputed — unchanged; working-tree status re-captured and compared as a set against `/tmp/b3finish-status-before.txt` — the only new row is this report. Scratch artifacts (`/tmp/b3finish_verify.py`, `/tmp/b3finish-status-before.txt`) live outside the repo.

Report identity: `/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-finish-review.md` — SHA-256 recorded at handback.

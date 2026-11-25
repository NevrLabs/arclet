# Independent implementation review — B3 reserved-name gate (`arclet-b3-editor-reserved-review-20261122-v1`)

**Verdict: GO** — scoped to the exact pinned source below: the reserved B3 tool name (`orchestrator_capabilities`) is withheld from ordinary registry authority at all three entry points, with no ordinary bypass, no collateral ordinary-tool change, the existing paired canned errors preserved, and no live capability. This is a source-and-receipt review of synthetic fixture evidence only. It grants no runtime, dispatch/relay, real editor acceptance, packaged-T3, release, live-registry-tool or publication clearance. GO does not enable live registry tools and does not clear packaged T3. Unrun gates are listed in §8.

**Reviewer:** independent review sub-agent (GLM Flash). Static source reading, Git, hashes and receipt parsing only. No builds, tests, gates, SSH, network/service or live Hermes/Terminus/T3 probes, no `~/.hermes` access, no delegation, PR actions or publication. The only file written is this one.

## 1. Inputs and pin verification (verified before review)

Basis: `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471` plus the frozen unstaged payload (the working tree is the review subject, not drift). All three receipts print `checkout 15e22fc4d9609915c95c70a3de32c794dc99c471 (with uncommitted changes)` as their first line.

| Input | Expected SHA-256 | Verified |
|---|---|---|
| [editor-reserved-red.log](editor-reserved-red.log) | `0b2aff0eb5f56c9b7307c55d9fd85ada38f05f8c44dfb426054e02f81c53239a` | yes |
| [editor-reserved-green.log](editor-reserved-green.log) | `dd295406b3f150f6adc1f56cfff5498716510dcf6af471c345a441b443a122b6` | yes |
| [editor-reserved-full.log](editor-reserved-full.log) | `f4551b774add6ac5dbd1cf9379fa2247fb3488d9fd2e5de957cd1a798a8eec9c` | yes |
| [ADR 0002](../../adr/0002-b3-editor-result-stop.md), [AGENTS.md](../../../AGENTS.md), [B3 pilot](../../plans/b3-editor-tool-pilot.md), [finish review](editor-finish-review.md) | read as governing context | yes |

Each log parses to exactly 67 contiguous `hash␣␣path` records, no duplicate paths. RED preimages of the engine trio are pinned by [editor-finish-full.log](editor-finish-full.log): its pins for `conversation.go` (`9e5f2993…`), `run.go` (`bbcace90…`), `engine.go` (`e4b23be4…`) equal the reserved-RED pins byte-for-byte. The finish slice changed only `engine.go` (its review §1), so the finish-RED tree in `/home/rpw/work/arclet-c6-i5-red` supplies the reserved-RED bytes of `conversation.go` and `run.go` — both hash-verified against the RED pins. Reserved-RED `engine.go` is an intermediate preimage present only as a hash pin; it is verified by exact reversal instead (§4).

## 2. Manifest normalization (67 pins, all three receipts)

The foreign launcher pin (`/Users/rpw/work/arclet-gate.{V5fFzy,8GLoOs,qGt0KT}/gate.sh` in RED/GREEN/FULL) carries digest `2314942ba07b4e62d56c7196f714a0127ace1100ea41f5bf8298da46813514cc` in every receipt, which equals [run-fixture.sh](../2026-11-19-local-preview/run-fixture.sh) byte-for-byte (`scripts/gate.sh` is separately pinned at `d55dbb0a…` and stays put). Remapping by hash equality (pattern-matched, not string-matched) and rebuilding each manifest as path-sorted `<hex>␣␣<repo-relative-path>\n` with a trailing newline:

| Receipt | Rebuilt manifest SHA-256 | Expected | Result |
|---|---|---|---|
| RED | `f5f79e7e875cd976599f53d424e27f3c1defc47009bec5f9c39d3f22b59e7bfc` | given pin | **exact match** |
| GREEN | `29768cf9abe8ca480995a898be43cfbcab3510dfd34d526bed31cd2f25aae5f3` | given pin | **exact match** |
| FULL | `e46197f59d41e439ed8ec23606e118be40dd98511ec5eb46866750e6ea88fade` | given pin | **exact match** |

Worktree binding: all 67 FULL pins hash-verify against the current working tree (67/67, none missing, none mismatched) — the frozen payload is the tested composition.

## 3. Pin-map deltas

- **RED → GREEN: exactly `conversation.go`, `run.go`, `engine.go`** (content changes; zero added/removed pins; zero other content changes). The focused test ([editor_reserved_test.go](../../../internal/engine/editor_reserved_test.go), `631ab8c0…`), the focused runner ([run-editor-reserved.sh](run-editor-reserved.sh), `36806d69…`) and every fixture byte are pin-identical across RED and GREEN — same test, preimage fails, candidate passes.
- **GREEN → FULL: `+` `docs/spikes/2026-11-21-doctor/populated-v4.sql` (`f7238b32…`, the known late smoke-only pin), `−` `run-editor-reserved.sh` (the focused-only staged runner input), zero changed shared pins** — the expected focused-vs-composed input accounting, path by path.
- GREEN == FULL == worktree bytes for every shared path, including the trio.

## 4. engine.go delta is the Cancel comment only — reversal proof

Against the RED preimage, GREEN `engine.go` differs in exactly one hunk: lines 2–3 of the `Cancel` doc comment change from *"// children. Stop does not need lease ownership, but takes a lock that conflicts / // with worker commits: Stop locks the parent first, child completion the reverse."* to *"// children, and discards settled editor projections. It takes the lease lock / // before the root and children, without requiring lease ownership."* Lines 1 and 4 are identical.

Reverse-verified mechanically: substituting the old comment text back into the GREEN bytes and hashing reproduces `e4b23be4c2f1bb07febed00087d2b639f30c9e841291c931747640fda3555223` — the reserved-RED pin — exactly. **The delta is comment-only; no change to settled source behavior.** The `$3` parameterization of the discard CTE, the `editorToolName` const and the editor finish fence all predate this slice (present in RED per the finish review §2 and confirmed by the finish-RED diff).

## 5. The reserved-name gate — source trace

The shared lookup ([run.go:47-54](../../../internal/engine/run.go#L47)) refuses `editorToolName` and otherwise reads the ordinary registry:

```go
func (e *Engine) registeredTool(name string) (Tool, bool) {
	if name == editorToolName { return Tool{}, false }
	t, ok := e.Tools[name]
	return t, ok
}
```

- **Offer** — [conversation.go:130](../../../internal/engine/conversation.go#L130) in `toolDecls`: the refused name yields the zero `Tool`, whose `authority()` is `""` ([run.go:40-44](../../../internal/engine/run.go#L40) — nil Schema/Run short-circuit), so it is never appended to the declarations nor entered into `Offered`.
- **Checkpoint dispatch** — [conversation.go:215](../../../internal/engine/conversation.go#L215): spawn requires a non-empty `st.Offered[name]` equal to `tool.authority()`; the zero Tool's `""` can never match, and the loop falls through to the existing canned `{"error":"tool not offered"}` reply. The checkpoint subtest forges a checkpoint whose `Offered` map contains the reserved name **with its real authority hash** — the adversarial stale-checkpoint case — and GREEN still refuses. The gate is not merely "absent from Offered"; it survives a forged entry.
- **Direct/replay start** — [run.go:75](../../../internal/engine/run.go#L75) in `runTool`: one lookup covers fresh and replayed starts. Refused name → `known=false`: a direct root gets the existing `{"error":"unknown tool <name>"}`; a child gets `{"error":"tool not offered"}`; an existing intent replays to the existing `interruptedResult` fail-closed (`!allowed` short-circuits before any compatibility check, and `tool.Run` is unreachable).

**Paired errors preserved:** every refusal reuses the exact canned error pair that an unknown ordinary tool already produces — no new error surface, nothing that reveals the name is reserved. **No ordinary bypass:** an exhaustive grep of non-test `e.Tools` references finds only [conversation.go:129](../../../internal/engine/conversation.go#L129) (iteration; each per-name read is gated at :130), [run.go:52](../../../internal/engine/run.go#L52) (inside the guard itself) and [cmd/arclet/main.go:398](../../../cmd/arclet/main.go#L398) (registry assignment, not a read). The production registry comes from `tools.ReadOnly(...)`; a grep over `internal/tools/` and `cmd/` finds no `orchestrator_capabilities` registration. **No collateral ordinary-tool change:** the RED→GREEN source delta is three lookup-site swaps plus the helper plus the comment; for ordinary names the lookups return identical values (same map, same ok), and the receipts corroborate — RED/fresh already shows the ordinary control running (`control="ok"`), GREEN asserts `ordinaryCalls == 1`. **No live capability:** nothing registers the name outside engine tests, the ACP layer advertises no `mcpCapabilities` (grep over `cmd/`: none), and the reserved-name predicates in `Cancel`/`finish` are dormant-safe: exactly two task-insert writers exist ([engine.go:245](../../../internal/engine/engine.go#L245) roots, [engine.go:817](../../../internal/engine/engine.go#L817) children fed solely by the gated dispatch), so no production writer can create a matching child today. Per the reserved-name rule, re-grep both writers when the gated editor admission lands.

## 6. Observed outcomes — from the receipts only

- **RED** ([editor-reserved-red.log](editor-reserved-red.log)): `TestReservedEditorTool/{fresh,checkpoint,direct}` all FAIL, exit=1. Every failure line is a contract assertion in the test file (lines 52, 58, 62, 66, 68, 70: name offered, child spawned, intent recorded, canned results wrong — the fixture tool actually ran and returned `"fixture"`). No setup fatal precedes any failure; the earlier fixture-state `must` assertions passed.
- **GREEN**: all three subtests PASS, exit=0, same 67-pin input set.
- **FULL** (composed gate on the GREEN tree): `TestReservedEditorTool` 3/3 PASS inside the composed run; recomputed from the log — 128 top-level PASS / 0 FAIL, 377 subtest PASS / 0 FAIL, four inherited skips (`TestReviewStepGatewayProcess`, `TestHelperProcess`, `TestS2Memory`, `TestTurnHelperProcess`), six `ok` packages, exit=0.
- **No BLUE run exists**: there is no BLUE receipt in the spike directory and none is claimed or inferred. All observations above come from the three receipt logs; nothing is extrapolated from source reading.

This is exact synthetic-fixture evidence: fake model, canned tool functions, disposable PostgreSQL — not real editor acceptance.

## 7. Findings

**Blockers: none. Design defects: none.**

- **N1 (recorded, intended scope):** the checkpoint subtest forges `Offered` via raw SQL checkpoint write. That is the declared oracle for the dispatch gate (it isolates a replayed pending call whose stale authority still matches), labeled as such in the test comment; not a gap.
- **N2 (recorded, no action):** the reserved-name predicate's exactness activates only when the gated editor admission lands (§5); today it is dormant-safe by the two-writer enumeration. This is a property of the specified design, bounded by ADR 0002's single-version pilot scope.

## 8. Unrun gates — explicitly not run and not cleared by this review

- **Real editor / packaged acceptance** — pilot F1–F4 and G2 endpoint reachability are unrun; no editor invocation has happened anywhere. This review's GO covers the synthetic fixture only.
- **G1** SDK/editor wire dialect and packaged frame fit; **G3** projection adequacy and small-reservation ceiling.
- **Dispatch/relay** (gateway Stop → Cancel wiring, relay takeover) and the **one-shot child-ID/phase binding** — not implemented.
- **Mixed-version writer enablement remains forbidden** per ADR 0002 until the writer-grep precondition is re-checked at the gated admission.
- The O6 oracle rows reach these bytes only through the composed gate's existing fixtures (finish/stop-settlement slices); this slice added only `TestReservedEditorTool`. No BLUE-phase run exists.
- No runtime, deployment, publication, live-registry-tool or packaged-T3 clearance is expressed or implied anywhere above.

## 9. Post-write re-verification

After this file landed: HEAD re-read as `15e22fc4d9609915c95c70a3de32c794dc99c471` on `integration/w2`; the three receipt logs re-hashed — unchanged; the normalized manifest digests recomputed — unchanged. Scratch artifacts live outside the repo; the only durable write is this report.

Report identity: `/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-reserved-review.md` — SHA-256 recorded at handback.

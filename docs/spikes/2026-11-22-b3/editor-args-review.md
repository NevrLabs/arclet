# Independent implementation review — B3 C3 pre-checkpoint model argument gate (`arclet-b3-editor-args-review-20261122-v1`)

**Verdict: GO** — scoped to the exact pinned source below: the `runTurn` model-step validation rejects any step whose decoded call batch contains a reserved editor call (`orchestrator_capabilities`) whose argument string is not the literal `{}`, with the existing `{"error":"invalid tool calls from model"}` outcome, before `Next` persists any part of the batch; a canonical `{}` editor call still takes the existing paired `tool not offered` refusal (no authority exists in this slice); ordinary tool calls keep their arguments and behavior; the generic invalid-call predicate, the provider SSE adapter, `engine.go` and every settlement path are byte-unchanged. This is a source-and-receipt review of synthetic fixture evidence only. It grants no live authority, no spawn/start recheck, no dispatch/relay, transport, real-editor, runtime, release or publication clearance. Unrun gates are §8.

**Reviewer:** independent review sub-agent (GLM Flash, reserved request `arclet-b3-editor-args-review-20261122-v1`). Static source reading, Git, hashes and receipt parsing only. No builds, tests, gate reruns, SSH/network or live Hermes/Terminus/T3 probes, no `~/.hermes` access, no secrets, no delegation, PR actions or publication. The only file written is this one; analysis scratch lives outside the repo (all reconstruction ran in memory).

## 1. Inputs and pin verification (verified before review)

Basis: `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471` plus the frozen unstaged payload (the working tree is the review subject). All three receipts open with `checkout 15e22fc4d9609915c95c70a3de32c794dc99c471 (with uncommitted changes)`. Governing context read: [AGENTS.md](../../../AGENTS.md), [delivery checkpoint](../../plans/delivery-checkpoint.md) (B3 C3 paragraph), [G6 v3](../../plans/b3-live-admission-boundary-v3.md) row C3 (canonical `{}` as a new editor-specific check before persisting editor model-call data; the spawn and `runTool`-before-intent rechecks belong to the live-authority slice), [G6 v2 §5](../../plans/b3-live-admission-boundary-v2.md) (editor args are only the canonical empty object; noncanonical arguments rejected by the existing invalid-model-call path without storing the raw editor arguments), current production [conversation.go](../../../internal/engine/conversation.go), the [fixture](../../../internal/engine/editor_args_test.go) and [runner](run-editor-args.sh).

| Input | Expected SHA-256 | Verified |
|---|---|---|
| [editor-args-red.log](editor-args-red.log) | `0295c7ffecbac36eef10f0f8077f915d242455ceec9bd4ba7d2311747f992074` | yes |
| [editor-args-green.log](editor-args-green.log) | `2f5747c0364016f3881523378c307def57fa0bec9507c1709090aa22f21cc161` | yes |
| [editor-args-full.log](editor-args-full.log) | `7a8b941abcfc0296c0b78160bb9c80ab9c97952a29e7bd89135cd9666ebc973c` | yes |
| [editor-spawn-full.log](editor-spawn-full.log) (prior-slice comparison receipt) | `779fc36d3ab8c93530ee00d3c23289a1b51449feb9d7b2469230416f9c6aaf5e` | yes |

Pin parse: RED 70, GREEN 70, FULL 70 — each a clean `hash␣␣path` map, zero duplicate keys, zero conflicting digests. Workspaces `jQxfJz` / `3nignw` / `MegK9T` match the briefed tokens and the checkpoint's recorded runs.

**RED binding.** RED binds 69/69 pins against the current tree; its `conversation.go` pin `5cbbf7f85d5454c4e313c7473179086bedf913f1eb8189520a338a2a061ef12b` is the pre-guard preimage, bound by exact in-memory reversal (§4) and independently by hash identity with the spawn-full `conversation.go` pin — the args RED sat on the unchanged spawn-slice tree. GREEN and FULL bind 70/70 against the current tree, including [conversation.go](../../../internal/engine/conversation.go) at `1237c97c70de46bd24600bae9c1ec2e3ffa0f5ea02e5ffefff1ffc822f30e876` (the shipping bytes), [engine.go](../../../internal/engine/engine.go) at `e3ef36715807f922e100652b3921a442e20787cf7b99600d14dbeed846ba4c2b`, the fixture at `7ad293b02c74fe10a65a3b6ecd8981108fc619f75c3699be91bc74fb727b9b07` and the runner at `92dac56181318f3a955567fcf7113cb59912c45d039aace1e3a543abedb5035b`.

## 2. Manifest normalization (gate.sh remapped by digest)

Each receipt pins the foreign staged wrapper once as `/Users/rpw/work/arclet-gate.<token>/gate.sh` with digest `2314942ba07b4e62d56c7196f714a0127ace1100ea41f5bf8298da46813514cc`, byte-equal to [run-fixture.sh](../2026-11-19-local-preview/run-fixture.sh); the remap keyed on that exact absolute path only (workspace-root anchored regex, so the repo-relative `scripts/gate.sh` at `d55dbb0a3e8edcda16671583feaaa004415a4a53f2580e0116ebda628cb543f9` stays a separate pin), verified by digest equality, and the wrapper digest is identical across RED, GREEN, FULL and spawn-full. Rebuilding each manifest as path-sorted `<hex>␣␣<repo-relative-path>\n` (LF, trailing newline; path-sorted, not digest-sorted) matched the briefed encodings on the first computation:

| Receipt | Pins | Rebuilt manifest SHA-256 | Expected | Result |
|---|---|---|---|---|
| RED | 70 | `3164e1798967fd4fceb8a23f194c15983a7c065ca2feb419e5cc8d74cb540a23` | briefed | **exact match** |
| GREEN | 70 | `f8ea8c5f74fa88275ccc8e884b86c8a26eb66df192aa3c2aa98cb30643ab208d` | briefed | **exact match** |
| FULL | 70 | `731c471b01bbd15798b6975ad2810ce862492ffe37ff6c7d7fc4ea1dff1db043` | briefed | **exact match** |

The spawn-full manifest recomputes under the same encoding to `e9595660e8eebf4aebec1ee95009418d40a228848341333f71457fe4da6f1836`, the digest its own review recorded — the normalization is reproducible across slices, not fitted to this one.

## 3. Pin-map deltas

- **RED → GREEN:** changed exactly `internal/engine/conversation.go` (`5cbbf7f8…` → `1237c97c…`); zero added, zero removed paths. Wrapper, runner, fixture, `engine.go` and all 66 other pins byte-identical — only the production guard differs between the focused phases, as briefed.
- **GREEN → FULL:** `+` `docs/spikes/2026-11-21-doctor/populated-v4.sql` (`f7238b32…`, the known composed-gate SQL fixture), `−` `run-editor-args.sh` (the focused-only staged runner input), zero changed shared pins — the expected focused-vs-composed accounting, path by path.
- **SPAWN-FULL → ARGS-FULL:** `+` `internal/engine/editor_args_test.go` (the new fixture, tree-equal in every receipt that pins it), changed exactly `conversation.go`, zero removed, and `engine.go` byte-identical (`e3ef3671…`) across all four logs — the full gate's only production delta is this slice's guard, and `engine.go` did not change, as briefed. `internal/openai/client.go` is `fc45e7f1…` in both full receipts: the provider adapter is untouched.

## 4. RED preimage — exact reversal

The guard region occurs exactly once in the current [conversation.go:292-293](../../../internal/engine/conversation.go#L292). Replacing in memory, on raw bytes, the two-line condition

```
\t\t\tif c.ID == "" || c.Function.Name == "" || !json.Valid([]byte(c.Function.Arguments)) ||
\t\t\t\t(c.Function.Name == editorToolName && c.Function.Arguments != "{}") {
```

with its single pre-guard line (dropping only the added conjunct) reproduces SHA-256 `5cbbf7f85d5454c4e313c7473179086bedf913f1eb8189520a338a2a061ef12b` — the RED pin. One replacement target, one result, no variant search, nothing applied to the tree. This proves at once: the RED→GREEN in-file delta is confined to the added conjunct (no behavior rode along), the RED execution tree's `conversation.go` equals the spawn-full pin (cross-receipt identity), and the shipping bytes differ from RED by exactly the guard.

## 5. The argument-gate path — source trace

- **Site and order** — the check lives in the `streamModel` outcome callback ([conversation.go:286-305](../../../internal/engine/conversation.go#L286)). The existing per-call predicate (empty call ID, empty name, non-valid JSON) gained exactly one conjunct: `(c.Function.Name == editorToolName && c.Function.Arguments != "{}")` ([conversation.go:292-293](../../../internal/engine/conversation.go#L292)). `json.Valid` is evaluated first in the same condition, so the editor comparison only ever sees a valid-JSON string and then demands the exact two-byte literal `{}` — `{ }`, `{\n}`, `null`, `{"search":"fixture marker"}` all fail it. `editorToolName = "orchestrator_capabilities"` is the reserved-name constant from the earlier reviewed slice ([engine.go:763](../../../internal/engine/engine.go#L763)); its bytes are pinned identical in all four receipts.
- **Before any persistence** — the rejection returns `Done(map[string]string{"error": "invalid tool calls from model"})` before `st.Steps++`, before the assistant message append, before `st.Pending = calls`, and before `Next(st)` ([conversation.go:297-304](../../../internal/engine/conversation.go#L297)). One bad call rejects the whole batch; no partial checkpoint, no phase advance. The outcome is the same `Done` shape the generic validation already returns for malformed batches ([conversation.go:288-290](../../../internal/engine/conversation.go#L288)) — the existing invalid-call result, unchanged.
- **Canonical-but-unoffered intact** — a `{}` editor call passes validation and reaches the pending loop ([conversation.go:221-231](../../../internal/engine/conversation.go#L221)). The `Offered` map committed with the same `Next` carries no editor entry (`toolDecls` offers only registered authority tools and this slice registers none), so the loop replies `{"error":"tool not offered"}` to the editor call while an ordinary sibling in the same batch executes normally.
- **Ordinary tools untouched** — the added conjunct is gated on `name == editorToolName`; every non-editor name takes the identical predicate as before the slice. The fixture pins this behaviorally: the ordinary `{"control":true}` sibling is invoked exactly once with unchanged canonical arguments in the canonical case, and zero times in the rejection cases.
- **Contract wording** — v2 §5 requires validation "before persisting the editor model call/child input" with noncanonical arguments "rejected by the existing invalid-model-call path without storing the raw editor arguments"; G6 v3 C3 places the first boundary "before persisting editor model-call data". The implemented site is that boundary, and only that one: the C3 rechecks "at spawn, and again in `runTool` before intent" are deliberately absent here, per the slice scope.
- **Dormant-safety of the single gate** — with no editor declaration offered, the pending loop cannot `Spawn` an editor child (it requires `Offered[name]` plus a matching current `tool.authority()`), and the reserved-name slice proved the registry, replay-fingerprint and direct-admission refusals. So while live authority is absent, no path can persist editor model-call data except the `Next` this guard now fences; pre-guard or foreign checkpoints carrying a noncanonical pending editor call still hit `tool not offered`, never spawn. This argument must be re-proven when the live-authority slice adds the spawn/start rechecks (N2).

## 6. Observed outcomes — from the receipts only

- **Behavioral RED** ([editor-args-red.log](editor-args-red.log), workspace `jQxfJz`): exit=1. Top-level `TestEditorModelArguments` FAIL; subtests `extra`, `spaced`, `null` each fail at [editor_args_test.go:44](../../../internal/engine/editor_args_test.go#L44) — the checkpoint assertion (`phase=0 AND checkpoint='null'::jsonb` was false, i.e. the pre-guard code had validated the noncanonical batch and persisted `Next`), exactly the missing mechanism, three lines all at the contract assertion with no setup fatal before them. `canonical` PASS; the existing-behavior controls PASS: `TestReservedEditorTool` (`fresh`, `checkpoint`, `direct` — the paired-refusal boundary from the reserved slice) and `TestTurnRejectsBadCalls` (the generic invalid-call result). No skips.
- **Focused GREEN** ([editor-args-green.log](editor-args-green.log), workspace `3nignw`): exit=0; three tests (`TestEditorModelArguments`, `TestReservedEditorTool`, `TestTurnRejectsBadCalls`), seven subtests, all PASS, no skips, one package `ok`. The runner's `gofmt -l` check on the fixture ran clean before the tests. Canonical subtests now assert the full valid path: root result `{"text":"editor={\"error\":\"tool not offered\"};control=\"ok\""}`, exactly one ordinary invocation.
- **FULL** ([editor-args-full.log](editor-args-full.log), composed gate on the GREEN tree, workspace `MegK9T`): exit=0, recounted from the log — **131 top-level PASS / 0 FAIL, 258 subtest PASS / 0 FAIL** (counted separately by indentation), four inherited skips (`TestReviewStepGatewayProcess`, `TestHelperProcess`, `TestS2Memory`, `TestTurnHelperProcess`), 393 `=== RUN` lines = 131+258+4, 27 column-zero `PASS:` smoke checks, 6 package `ok` lines, `go version go1.26.11 darwin/arm64`, "No vulnerabilities found."
- **Census delta vs [editor-spawn-full.log](editor-spawn-full.log)** (130 / 254 / 4 / 27 / 6, exit 0): added exactly `TestEditorModelArguments` with its four subtests; nothing removed; identical skips, smoke count and package count. With §3's pin delta this is the briefed "new fixture and only production delta, no changed engine.go".
- **Selector audit** — the focused selector `^(TestEditorModelArguments|TestReservedEditorTool|TestTurnRejectsBadCalls)$` names the new test plus the two control tests that exercise the same validation callback; the remaining package tests are compiled-not-run in the focused gate and owned by the FULL receipt, which passed on the same bytes.
- **Fixture character** — [editor_args_test.go](../../../internal/engine/editor_args_test.go) is test-only on a disposable per-subtest database, drives the real `SubmitTurn`/`Acquire`/`Drive` path with a synthetic one-round model, and asserts per case: for invalid arguments — no phase advance or persisted checkpoint, the exact `{"error":"invalid tool calls from model"}` result, exactly one model request (no retry), zero ordinary invocations, no child, no intent rows, no committed answer; for the canonical case — the paired editor refusal plus the ordinary `ok` and exactly one ordinary invocation.
- No BLUE run exists for this slice and none is claimed. All observations come from the receipt logs; nothing is extrapolated from source reading.

## 7. Findings

**Blockers: none. Design defects: none.**

- **N1 (Minor, recorded, no action):** the RED `conversation.go` pin is bound by exact reversal plus cross-receipt identity rather than by a retained preimage file; the reversal is single-target and hash-proven (§4), so the RED tree is fully determined. The prior slice's N1-style gap does not recur here.
- **N2 (recorded, intended scope):** only the first C3 boundary is implemented. The spawn-time and `runTool`-before-intent `{}` checks arrive with the exact live-authority path; until then they are unreachable (§5 dormant-safety), and that argument must be re-derived — with a re-grep of every task-insert writer — when dispatch lands.
- **N3 (recorded, intended):** the guard compares the raw decoded argument string, so any whitespace or encoding variation of the empty object (`{ }`, `{\n}`) is refused. That is the v2 §5 requirement ("only the canonical empty object `{}`"), not an accident; provider adapters that emit pretty-printed arguments will be refused by design.

## 8. Unrun gates — explicitly not run and not cleared by this review

- **Live authority** — no editor registration, token, admission POST / `editorAccepted` (O2), dispatch, relay or live editor invocation exists anywhere in this slice; the boundary is exercised with a synthetic model call only.
- **C3's spawn-time and `runTool`-before-intent rechecks** — deliberately deferred to the live-authority slice (N2).
- **Provider-level input handling** — the SSE adapter is byte-unchanged (`fc45e7f1…` in both full receipts): incomplete tool-call deltas remain bounded in memory and still cannot dispatch; this slice adds no decoding or transport behavior.
- **Packaged-T3 / ACP transport** (SDK write-boundary authority, frame fit, G1), **G3 projection bounds** (65,536-byte ceiling, reservation charging, O7/O8), **real editor journey**, remaining O1–O8 orders, **O7 recovery counting at the invocation boundary**, native-platform, SR-03 soak, hosted-route and release acceptance: all unrun.
- No runtime, deployment, publication, live-registry-tool or packaged-T3 clearance is expressed or implied anywhere above.

## 9. Post-write re-verification

After this file lands: HEAD re-read as `15e22fc4d9609915c95c70a3de32c794dc99c471` on `integration/w2`; the working-tree status delta is exactly this report file; the four receipt logs re-hashed — unchanged; the three normalized manifest digests recomputed — unchanged; all pin bindings re-checked — unchanged. All analysis state lived in memory or scratch outside the repo; the only durable write is this report.

Report identity: `/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-args-review.md` — SHA-256 recorded at handback.

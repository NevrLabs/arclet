# Editor relay-disposition orders fixture — independent review (Go holder failure paths)

**Verdict: GO** — orders-slice acceptance-grade, scoped to the exact pinned bytes below. The fixture's assertions trace to the governing spec, no expectation was copied from or weakened to match the implementation, both SKIPs are gated on observed evidence with the desired assertion left intact, and the adopted receipt ran on the current tree bytes. Findings are coverage gaps and adjudications, none a defect in the reviewed fixture bytes; F1–F3 are fixture-owner follow-ups.

Basis: `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471`, dirty tree = adopted baseline. This review is report-only: no builds, no gates, no test runs, no live probing, no `~/.hermes` reads, no secrets touched; the only file created is this report. The fixture was not authored by this reviewer.

## Sources

| Role | File | SHA-256 | Read method |
|---|---|---|---|
| Fixture under review | [docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in) | `49505080d5b9d738af951a94aa9a4431ba777f3d1c16f9ad7dd7819dca008335` | `sha256sum`, then full line-numbered read |
| Runner | [docs/spikes/2026-11-22-b3/run-editor-relay-orders.sh](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/run-editor-relay-orders.sh) | `6b00bbe2004e7e9ce659b2617dbc44a6c41a321ec8e7bb860e48fc5fff7684fc` | `sha256sum`, full read (manifest recipe taken from the script) |
| Setup-failure receipt (preserved) | [docs/spikes/2026-11-22-b3/editor-relay-orders.log](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-relay-orders.log) | `d14c4a2a6007788c2d44ca8d248a86e4cace32557a58c309c79f4d63ca5ff009` (brief supplied no pin; recorded here) | Full read |
| Adopted receipt | [docs/spikes/2026-11-22-b3/editor-relay-orders-retry1.log](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-relay-orders-retry1.log) | `1040b70e12677f571867468f36dfd49d46a289e53f402eb4bdf5aff16a230ed7` | Full read; pin manifest parsed mechanically |
| Spec (expectations source) | [docs/plans/editor-relay-adapter-v3.md](/home/rpw/work/arclet-integration2/docs/plans/editor-relay-adapter-v3.md) | `1e675f73183f1aa0ff909f0fe835eb56af257884fefc1c7d7db6cbcec49650a9` | Full read; §§4–8 traced clause by clause |
| Wire authority | [docs/spikes/2026-11-22-b3/editor-start-only-v2.md](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-start-only-v2.md) | `4aa576f4733eceb118cc652a744b3ff246403024b07372d3baf1a71b5b42b27d` | Full read |
| Implementation (adopted) | [cmd/arclet/acp.go](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go) | `df131a82c0eb45acd3db68831e882bf4db511114dbf0d3ae21cc6e28f739e09d` (16-char brief prefix confirmed) | `sha256sum`, full read |
| Implementation review (GO) | [docs/spikes/2026-11-22-b3/editor-relay-adapter-implementation-review.md](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-relay-adapter-implementation-review.md) | `6cd117c221ab1f259d19e8ebbc1effd4517aa6e71766b52519d1114d6b713a55` | Full read |
| Grammar donor | [docs/spikes/2026-11-22-b3/editor_relay_adapter_test.go.in](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_adapter_test.go.in) | `9287afaa4d779edb92edc52424481c3aebcd5c86fbd561fc3b85daf5cf94bbd2` | Header + key-string reads |
| Gateway bytes | [cmd/arclet/main.go](/home/rpw/work/arclet-integration2/cmd/arclet/main.go) `dd3023f65a8f602b822f4504d509c440b9b67845f463b18aecbc0aca7772a4ab`; [cmd/arclet/editor_ingress.go](/home/rpw/work/arclet-integration2/cmd/arclet/editor_ingress.go) `c80a220e3a5dc78589db0395abbeef5b8665cd944d5bef5bc29f5b43b944c5e3` | as pinned | Targeted reads (routes, take, ladder, admission) |
| Sweep receipt (adopted baseline) | [docs/spikes/2026-11-22-b3/editor-relay-full-retry.log](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-relay-full-retry.log) | `080a14eeb35cbf454cfafad41eeb4eae95ef88249bd8942a9a618c1aaab9aa0d` | Census read; pins `acp.go` at `df131a82…` (85 pin lines) |

## 1. Mechanical binding

All twelve brief pins bind at entry and were re-verified immediately before this write. `git rev-parse HEAD` = `15e22fc4…`, branch `integration/w2`, dirty tree matches the adopted baseline.

- **Census.** Parsed from the adopted receipt [editor-relay-orders-retry1.log:208–237](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-relay-orders-retry1.log:208) with indentation-aware patterns: 25 `--- PASS` lines = 1 parent + **8 top-level orders** + **16 nested subtests**; **2 SKIP** orders (`slow_step_exhaustion`, `busy_slot`); `exit=0`; `ok … 58.406s`. Exactly the brief's census.
- **Staged copy = template.** The runner copies [run-editor-relay-orders.sh:29–31](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/run-editor-relay-orders.sh:29) the template to `cmd/arclet/editor_relay_order_test.go`, verifies with `cmp -s`, prints its hash — the receipt's staged-copy pin ([retry1.log:178](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-relay-orders-retry1.log:178)) equals the template pin `49505080…`. The staged file is absent from the tree now (trap verified), as the runner requires.
- **Transfer manifest reproduces over the tree.** Re-executed the runner's own recipe ([run-editor-relay-orders.sh:17–26](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/run-editor-relay-orders.sh:17), repo-relative paths from the checkout root, wrapper record hashed from the local [run-fixture.sh](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-19-local-preview/run-fixture.sh) `2314942b…` = both receipts' staged `gate.sh` pin): 89 paths, **89/89 hash-identical** to the receipt's parsed pin block, and the rebuilt aggregate equals the printed `79e79edd71863c88eca7b17c65c06e652b4a67689d63060ce46d75431852520d` exactly. One reproduction binds every shipped file at current bytes; no post-run edit exists. (First pass of this check produced phantom set differences from an absolute-path walk and from counting the runner's staged-copy `shasum` line as a manifest record — the documented trap; corrected before concluding.)
- **acp.go pin = tree.** `df131a82c0eb45ac`d3db…e09d confirmed on working-tree bytes, identical in the receipt's pin block and the sweep receipt's pin block.
- **Setup failure correctly preserved and superseded.** [editor-relay-orders.log:131,179–180](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-relay-orders.log:131) ran the same fixture with runner digest `867fb034…` and died in environment setup (`golang.org/toolchain… checksum database disabled by GOSUMDB=off`), `exit=1` — a setup failure, not behavioral RED. The only pin delta between the two receipts is the runner line itself (`867fb034…` → `6b00bbe2…`); the fix (toolchain env) is setup-class, so preserving both receipts is the correct disposition.
- **Receipt age.** The adopted receipt pins `acp.go` at the current `df131a82…`, so the PASS census is evidence about the current bytes, not a stale baseline.

## 2. Arm's-length grade

**Provenance of every exact literal** (traced before grading):

| Fixture literal | Provenance |
|---|---|
| `{"interrupted":true,"note":"may have partially run"}` ([fixture:26](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:26)) | Spec bytes verbatim, [v3 §6](/home/rpw/work/arclet-integration2/docs/plans/editor-relay-adapter-v3.md:74) / [start-only v2:37](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-start-only-v2.md:37) |
| `{"error":"editor result rejected"}` ([fixture:27](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:27)) | [v3 §5](/home/rpw/work/arclet-integration2/docs/plans/editor-relay-adapter-v3.md:68) verbatim |
| `{"providers":[{"label":…,"canRunChildTask":…}]}` projection bodies ([fixture:28–29](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:28)) | [v3 §5](/home/rpw/work/arclet-integration2/docs/plans/editor-relay-adapter-v3.md:68) compact encoding shape |
| `orderCallReply` structuredContent shape ([fixture:30](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:30)) | [v3 §4](/home/rpw/work/arclet-integration2/docs/plans/editor-relay-adapter-v3.md:55) table ("the outer `result` is the inner CallToolResult value") + pinned `orchestratorMcp` contract fields |
| Six-step MCP dialect params ([fixture:35–44](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:35)) | [v3 §4](/home/rpw/work/arclet-integration2/docs/plans/editor-relay-adapter-v3.md:49) table verbatim |
| 131072 / 65536 / 5 s / 30 s / 1 s / 10 s budgets | [v3 §4](/home/rpw/work/arclet-integration2/docs/plans/editor-relay-adapter-v3.md:60), [§5](/home/rpw/work/arclet-integration2/docs/plans/editor-relay-adapter-v3.md:70), [§7](/home/rpw/work/arclet-integration2/docs/plans/editor-relay-adapter-v3.md:87) |
| `202` / `state:"accepted"` / `editorAccepted:true` ([fixture:448](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:448)) | [v3 §3.3](/home/rpw/work/arclet-integration2/docs/plans/editor-relay-adapter-v3.md:42) |
| Diagnostic substrings `"conflict"` / `"reject"` ([fixture:187–190,209](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:187)) | **Contract-adjacent**: the spec says only "a fixed conflict diagnostic" / "fixed diagnostic"; the substrings come from the adopted implementation's fixed strings ([acp.go:1221](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:1221), [:1223](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:1223)) via the GO'd implementation review chain. Safe — it fails closed if the product drifts — but it is a chain, not direct derivability. Disclosed, not a defect. |
| `editorTimeLive` direct call ([fixture:66–84](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:66)) | Probes the shipping §7 authority predicate ([acp.go:911–914](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:911)) rather than re-implementing it; compile-fails on drift (fail closed). |

No expectation is copied from the implementation's behavior where the spec spells the bytes; where the spec does not spell bytes (diagnostics only), the chain is named above.

**Posture checks:**
- **Counts are exact-equality everywhere.** `quiet(posts, cancels, revokes)` exact ints ([fixture:882–887](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:882)); exactly one paired model reply; `children != 1`/`attempts != 1` fatal; `taken > 1` fatal; lost-ack wants exactly 2 posts, never ≥2. The only range is the 4.75–6 s abandonment window ([fixture:56–58](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:56)) — a tolerance on a real-clock measurement of a 5 s timer, not a weakened count. Acceptable.
- **No sleeps.** `grep Sleep` over the template: zero hits. Ordering is channel- and atomic-gated (`orderRecv` budget selects, `canary()` ingress barrier, `admissionReleased`, `wireCall`), with `synctest.Test` for the equality probe.
- **Per-order budgets end before editor expiry.** Order budgets are 9–27 s against the 30 s authority ([fixture:50,87,121,137,150,159,170,193,229,242,258,273](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:50)); every result assertion re-checks `got.at.Before(f.cutoff)` ([fixture:733–738](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:733)). A fixture timeout can never masquerade as expiry.
- **t.Cleanup release.** Cancel, hold-release, pipes, log writer, holdFinish rollback and a bounded holder-close assertion are all `t.Cleanup`-bound ([fixture:400,418,421,564–577,777](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:400)); no `defer`-inside-helper lease bug.
- **Transport gating without races.** One admission under CAS ([fixture:439](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:439)); Cancel refused before the original POST returned or twice ([fixture:500–503](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:500)); polls rejected after take ([fixture:473–475](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:473)); the result path is bound to the actual take bytes by the transport ([fixture:524](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:524)); the lost-ack ladder race is made deterministic by holding the root row `FOR NO KEY UPDATE` so worker finish cannot retire the receipt before the retry ([fixture:765–782](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:765)). Note: the runner does not use `-race`; the design is sleep-free and channel-gated, and the receipt ran clean — a `-race` pass would be optional hardening, not a gap.

## 3. Per-order grades (against v3 §§4–8)

| Order (receipt outcome) | Grade | Evidence and spec anchor |
|---|---|---|
| `deadline_at_steps` ×4 + `equality` — PASS | **Conformant** | Steps connect/initialize/list/call held open (the notification has no reply to lose); the holder abandons each at its 5 s ceiling and POSTs `interrupted` inside [4.75 s, 6 s] of dispatch ([fixture:47–64](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:47), receipt timings 5.65–5.71 s); late replies are dropped and cannot resurrect the step; exactly one POST per order. `equality` proves at-equality authority is dead even with timer delivery absent ([fixture:66–84](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:66)) — v3 §7's "at equality authority is expired even if timer delivery is delayed", probed on the shipping predicate. |
| `slow_step_exhaustion` — SKIP | **Adjudicated: brief over-reach; skip over-cautious but procedurally correct** | See §4a. |
| `stop_mid_exchange/after_take` — PASS | **Conformant** | Stop captured at ingress; exact tokenless `/cancel` asserted at the transport (headerless, empty, no query — [fixture:500–504](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:500)); the matching completion delivered while Stop is captured but Cancel is still held cannot publish ([fixture:126–131](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:126)); `cancelled()` proves root `{"cancelled":true}`, no answer entry, no child projection, no model continuation ([fixture:841–853](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:841)); `quiet(0,1,0)` — zero post-Stop POSTs. v3 §6 Stop row + ADR 0002. |
| `stop_mid_exchange/before_original_post_returns` — PASS | **Conformant** | The posted barrier exercised separately: Stop while the admission POST is in flight; `cancels==0 && polls==0` asserted before release ([fixture:137–145](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:137)) — matches the holder's select on `posted` ([acp.go:750–757](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:750)). |
| `eof_unstopped/mid_wait` — PASS | **Conformant** | EOF → clean `runACP` return; tokened revoke fires exactly once (`quiet(0,0,1)`; transport requires 204/empty — [fixture:513–519](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:513), [acp.go:100–139](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:100)); the test-side result POST to the retired slot gets 404; child settles `interrupted` with one child/one attempt; diagnostic keeps only the recovery identity and never the token ([fixture:855–869](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:855)). Custody forgotten. |
| `eof_unstopped/late_take` — PASS | **Conformant** | The take is spent at the gateway but its response is still held in the transport when EOF lands (`hold-take`); release delivers the late take bytes to an already-shut-down holder — no POST, result route 404, `interrupted` settlement ([fixture:158–167](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:158)). "A late take cannot publish" proven end-to-end. |
| `lost_result_ack` — PASS | **Conformant** | First 204-ACK dropped (transport `io.ErrUnexpectedEOF`); exactly one identical-byte retry (`first.body == second.body`, `!second.dropped`, `second.at < cutoff` — [fixture:169–180](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:169), implementation [acp.go:1187–1200](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:1187)); `finish(projection, 2)` — exactly two POSTs, the receipt ladder accepted the duplicate without a second wake ([editor_ingress.go:441–442](/home/rpw/work/arclet-integration2/cmd/arclet/editor_ingress.go:441)). v3 §6 row 5. |
| `result_ladder_409_404_400` ×4 — PASS | **Conformant** | 409: prior accepted test-side, holder's different bytes → 409 → stop, original selection kept (settles `orderPrior`), fixed diagnostic ([editor_ingress.go:441–442](/home/rpw/work/arclet-integration2/cmd/arclet/editor_ingress.go:441), [acp.go:1220–1221](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:1220)). 404 selected/unselected: revoke → holder 404 → local disable **without** revoke, no fate inference, settles with whichever value durably won or `interrupted` ([acp.go:1224–1226](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:1224)). 400: the transport faults only the forwarded copy (a conforming holder cannot otherwise produce a real 400 — [fixture:533–537](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:533), disclosed as the only 400 source), holder takes the fixed diagnostic, no alternate payload, no retry ([acp.go:1222–1223](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:1222)), then revoke → bounded `interrupted` before expiry. Diagnostics asserted fixed single-line, never containing token, callID or peer material ([fixture:871–880](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:871)). v3 §6 row 4. |
| `projection_rejected` ×3 — PASS | **Conformant** | `isError:true` → rejected; missing providers → rejected; 65,587-byte projection (computed: `{"providers":[{"label":"A×65536",…}]}` = 65,587 > 65,536) replaced by the canned bytes — the POST body **is** `{"error":"editor result rejected"}`, never truncated, and settles that way. The order first proves it isolated the projection ceiling from the ACP frame ceiling (65,748 < 131,072 — [fixture:231–232](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:231)). v3 §5. |
| `frame_overflow` — PASS | **Conformant** | Exactly cap+1 bytes (131,073 incl. newline, arithmetic verified) written; the bounded reader consumed exactly 131,072 before the fixed local error `"ACP frame exceeds 128 KiB"` ([fixture:241–255](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:241) matches [acp.go:203–214](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:203)); authority ends (connection stop → revoke once → `interrupted`), not just the step. v3 §4 write/read boundary. |
| `foreign_reply_ids` — PASS | **Conformant** | Wrong ID, same number different encoding (`4` vs `4.0`), duplicate-late on a spent step, and the exact reply arriving after the step timed out: none completes a waiter (byte-equality at the read seam, [acp.go:974](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:974)); the held step POSTs `interrupted` at its ceiling; disconnect still closes; `finish(interrupted, 1)`. v3 §4 matching rules. |
| `busy_slot` — SKIP | **Adjudicated: skip correct as executed; branch source-verified only** | See §4b. The executed body is real §3 evidence: no `editorCall` redelivery while `tools/call` is outstanding ([fixture:272–287](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:272), gateway spend-once [editor_ingress.go:335–355](/home/rpw/work/arclet-integration2/cmd/arclet/editor_ingress.go:335)), plus a full verified completion before skipping. |

## 4. Adjudication of the two SKIPs

### 4a. `slow_step_exhaustion` — verdict: **fixture-brief over-reach** (not an implementation gap, not contract ambiguity)

Arithmetic (computed mechanically): the fixture's shape is 4 requests × 4.8 s + 0.95 s disconnect ≈ **20.15 s**, +~0.3 s take latency ≈ 20.45 s against the 30 s window — **~9.5 s margin**. Even the design's own worst case (4 × 5 s + 1 s = 21 s; the brief's ~26 s figure is more conservative still) fits with ≥ 4–9 s to spare. v3 §8's own sentence concedes this ("worst case ~26 s of the 30 s window"). Therefore a slow-but-successful sequence **legitimately completes** with the result POST still governed by the original cutoff — and that is exactly what the receipt observed ([retry1.log:187](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-relay-orders-retry1.log:187)): the projection was POSTed before the disconnect finished, inside the cutoff. The brief's original expectation (cutoff-before-POST for 4×~5 s steps + 1 s disconnect) is arithmetically unsatisfiable; it was over-reach, not a contract conflict.

What §8 actually requires of the forced slow-step order: (i) release each mock reply just under the 5 s step ceiling across all four MCP exchanges and the disconnect, and (ii) assert remaining-time cutoff behavior before the result POST. The fixture does (i) (under-ceiling release guards at [fixture:89–98](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:89)) and observed (ii), then skipped instead of asserting.

Is exhaustion-from-a-prompt-take reachable through the mock? **Accumulated exhaustion of the 30 s window is not reachable** while the per-step 5 s ceilings hold (max ≈ 21 s of steps + overhead); the only reachable "exhaustion" is per-step abandonment when a reply crosses its own ceiling — and that is already exercised by `deadline_at_steps` at every request index. So there is no missing outcome to force here.

The SKIP was **over-cautious but procedurally correct** under the arm's-length rule: it is gated on the exact observed discrepancy, and the desired `interrupted` assertion remains intact ([fixture:112–113](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:112)), so a regression to cutoff-before-POST would still earn a PASS there.

**Exact recommended rewrite** — promote the observed conformant outcome to the assertion; abandonment coverage stays with `deadline_at_steps`:

```go
t.Run("slow_steps_complete_within_window", func(t *testing.T) {
    f := newRelayOrder(t, 27*time.Second, "")
    f.takeCall()
    for i := range 5 {
        s := f.step(i)
        if s.ID != nil {
            orderClock(f.ctx, s.at.Add(4800*time.Millisecond))
            if at := time.Since(s.at); at >= 5*time.Second {
                t.Fatalf("fixture missed the under-ceiling release for %s", orderSteps[i].name)
            }
            f.reply(s.ID, orderSteps[i].reply)
        }
    }
    s := f.step(5)
    orderClock(f.ctx, s.at.Add(950*time.Millisecond))
    f.reply(s.ID, `{}`)
    post := f.result(orderProjection, 204) // §8: under-ceiling steps complete inside the original window
    if !post.at.Before(s.at) {             // §7: the disconnect never delays result delivery
        t.Fatal("§7: result POST did not precede the disconnect")
    }
    f.finish(orderProjection, 1) // re-asserts cutoff, settled projection, quiet(1,0,0)
})
```

This turns a guaranteed PASS into a guaranteed PASS with teeth; the genuine unmeasured item (30 s sufficiency in the packaged composition) is already claimed as §9 G2 territory and stays there.

### 4b. `busy_slot` — verdict: **skip correct as executed; do NOT reclassify to packaged-pilot (§9 G2)**

v3 §4's busy-slot clause ("if the slot is busy after a valid take, do not queue another sequence; known local pre-invocation failure for that take" → canned `{"error":"editor tool not started"}`) is implemented at [acp.go:1061–1068](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:1061) (plus the per-step guard [acp.go:999–1005](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:999)).

- Is it observable through `runACP` without product changes? For **the same reservation**: no, and the skip message is accurate — one take per reservation (spend-once), and a second prompt on the same session is refused while unresolved ([acp.go:1259–1260](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:1259)), so no second `editorCall` can arrive for that reservation. For **the connection**: the guard is pilot-level (`a.relaying`/`a.mcpSend`, [acp.go:52](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:52)) while reservations are per-session — so a **second session on the same ACP connection** prompting while the first relay is parked (its connect reply held by the test) *would* reach the branch through plain `runACP`, with session B's child settling `editor tool not started`. The branch is therefore reachable without product changes, but only through a two-session composition the shipped order does not build.
- Is SKIP the correct arm's-length disposition? Yes as executed: the order ran real §3 spend-once evidence (no redelivery while `tools/call` outstanding, full verified completion, `quiet(1,0,0)`) before skipping, and the skip is gated on the precise observed limitation. Nothing was weakened.
- Reclassify as packaged-pilot (SS9 G2)? **No.** G2 is the packaged T3 composition (real bridge, offer selection, frame fit); the busy-slot refusal is Go-internal mechanics the packaged pilot would not deterministically park across two reservations either. Its correct homes are (i) the existing source-verified GO ([implementation review §2c](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-relay-adapter-implementation-review.md:53)), plus optionally (ii) a two-session order in this fixture's next revision — recommended, since reachability is proven above: hold session A's connect reply, prompt session B, assert B's result POST is `{"error":"editor tool not started"}` with 204, B settles that canned body, release A, A completes normally.

## 5. Coverage check — what remains unexercised over the Go holder

**Exercised by this fixture:** per-step cutoffs at equality and under ceiling; captured Stop (both orders, exact tokenless `/cancel`, no post-Stop POST, no late completion); EOF/orderly close with one tokened revoke and custody forgotten; late take cannot publish; lost result ACK → one identical-byte retry within cutoff; the full result ladder 204/409/404×2/400 with fixed diagnostics and no fate inference; projection rejection incl. the >65,536 canned path; inbound frame cap+1 with authority ending; foreign/duplicate/late reply-ID non-completion; §3 spend-once positive evidence.

**Unexercised (named, severity-ranked):**

| Gap | Where it lives | Severity |
|---|---|---|
| Lost admission ACK disposition (disable + best-effort revoke + do-not-resend error, [acp.go:663–671](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:663)) — a distinct v3 §6 row with a canned recovery path, never executed over the real holder | Go holder; fits this fixture as a `drop-admit` fault order | **Medium** |
| Loaded-unresolved control (a loaded session with an unresolved turn gets no token, admission, take or MCP frame) — explicitly assigned to this fixture by the donor ([editor_relay_adapter_test.go.in:28](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_adapter_test.go.in:28)) and the implementation review (§7), absent here | Go holder; one order in this fixture | **Medium** |
| Busy-slot pre-invocation refusal (`editor tool not started`) — reachable via two-session composition (§4b), currently source-verified only | Go holder; one order in this fixture | **Low-Medium** |
| Failed tokened poll disposition (disable + revoke + GET fallback, [acp.go:788–793](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:788)) | Go holder | Low |
| 30 s gateway-side expiry/discard boundary (holder equality is proven synthetically; the gateway timer itself is not run to expiry here) | Gateway; historically covered by the start-only orders' admission side | Low |
| Outbound frame cap−1/cap boundary (only cap+1 inbound exercised) | Go holder writer seam | Low |

None of these belongs to the packaged pilot (§9 G2), which is specifically the real T3 bridge composition: real offer selection on the advertised bit, real authenticated `tools/call`, actual return-frame fit, 30 s sufficiency with packaged latency. All six gaps are Go-internal or gateway-internal and source-verified by the GO'd implementation review; none hides a wrong assertion in the reviewed fixture.

## 6. Scope guards

- **No product edits.** This review created exactly one file (this report). The slice under review added only the template, runner and receipts; the dirty product files are the pinned adopted baseline (`acp.go` pin = tree verified).
- **Expectations not weakened.** Both skip branches keep the desired assertion live and executed ([fixture:112–113](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor_relay_order_test.go.in:112); busy_slot completes its full verification before skipping); counts are exact-equality; the 400 case discloses its fault injection rather than asserting an unreachable outcome as product behavior.
- **O1–O8 unclaimed.** Grep over the template for O-references: zero hits. The header cites only v3 §§4–8 and the wire authority.

## Findings (severity-ranked, none gating the GO)

- **F1 — Minor (coverage).** The loaded-unresolved control assigned to this fixture (donor line 28; implementation review §7) is missing. Exact fix: add a `loaded_unresolved` order — `session/load` over a session with an unresolved history turn, assert zero admission POSTs at the transport, zero takes, zero `mcp/*` frames, and that `session/prompt` on that session is refused while unresolved; then re-pin the template and rerun the focused gate under a fresh receipt name.
- **F2 — Minor (fixture).** `slow_step_exhaustion` should be the PASS-shaped `slow_steps_complete_within_window` order of §4a; the current SKIP burns a permanent SKIP on behavior the spec demands. Same template revision as F1 can carry it.
- **F3 — Minor (fixture).** Busy-slot refusal: either add the two-session order of §4b or record it as source-verified-only in the next handback; do not move it to G2.
- **F4 — Metadata.** (i) The `"conflict"`/`"reject"` diagnostic literals are contract-adjacent through the adopted implementation chain (§2 table). (ii) Digest chain disclosed: v3 §1 records the pre-image `0e8faa3b…`; the implementation review graded `63965d2d…`; the tree's `df131a82…` is that review plus its F1 hardening applied at [acp.go:1203–1209](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:1203) (the F1 hazard — accepting a byte-carrying 204 — is closed; the applied shape retries once within §6's one-retry budget rather than returning without retry, which stays within the §6 row-5 allowance). Both the orders receipt and the sweep receipt pin `df131a82…`, so the GO chain is bound to current bytes. (iii) The skip message "runACP exposes no registration canary" holds for a single reservation only (see §4b).
- **N1 — Note.** The runner runs without `-race`; the fixture is sleep-free and channel/atomic-gated. A `-race` focused pass is optional hardening for the next revision.

## Mechanically verified vs judged

**Mechanically verified:** all twelve pins; census (8/16/2/exit 0) by regex over the receipt; staged-copy pin = template pin; 89/89 receipt pins hash-identical over the current tree with the rebuilt aggregate equal to the printed `79e79edd…`; `acp.go` prefix and full digest; staged file absent; wrapper pin equality; zero sleeps; zero O-references; the 20.15 s / 65,587-byte / 131,073-byte arithmetic.

**Judged (source reading):** per-order conformance grades, provenance grading, both skip adjudications, coverage-gap severities, and the F4 digest-chain interpretation.

---

**GO.** The orders slice is acceptance-grade for the Go holder's failure paths it exercises; F1–F3 are one fixture revision (new orders, re-pin, fresh focused receipt), and the §9 G2 packaged pilot remains separately owned before any live claim.

Handback: docs/spikes/2026-11-22-b3/editor-relay-orders-review.md — SHA-256 recorded in the handback reply (a file cannot carry its own digest; verify with `sha256sum` over the file as written).

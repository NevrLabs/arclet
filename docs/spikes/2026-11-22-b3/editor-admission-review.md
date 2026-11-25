# Independent implementation review — B3 C2 admission receipt (`arclet-b3-editor-admission-review-20261122-v1`)

**Verdict: GO** — scoped to the exact pinned source below: `SubmitTurnOnce` reports `inserted` only for an actual insert whose COMMIT is positively acknowledged; exact reuse, payload conflict and a lost COMMIT reply (including recovery of the committed row) never report an insert-winner; `Submit`, `SubmitTurn`, the scheduler path and the HTTP response are byte-for-byte behavior-preserving; and no relay, token or editor capability is introduced. This is a source-and-receipt review of synthetic fixture evidence only. It grants no runtime, real-editor, packaged-T3, dispatch/relay, release or publication clearance, and does not implement C2's spawn half. Unrun gates are listed in §8.

**Reviewer:** independent review sub-agent (GLM Flash). Static source reading, Git, hashes and receipt parsing only. No builds, tests, gates, verification reruns, SSH, network/service or live Hermes/Terminus/T3 probes, no `~/.hermes` access, no delegation, PR actions or publication. The only file written is this one.

## 1. Inputs and pin verification (verified before review)

Basis: `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471` plus the frozen unstaged payload (the working tree is the review subject, not drift). All three receipts print `checkout 15e22fc4d9609915c95c70a3de32c794dc99c471 (with uncommitted changes)` as their first line. Governing context read: [AGENTS.md](../../../AGENTS.md), [G6 v3](../../plans/b3-live-admission-boundary-v3.md) row C2, and the [checkpoint](../../plans/delivery-checkpoint.md) admission-receipt paragraph.

| Input | Expected SHA-256 | Verified |
|---|---|---|
| [editor-admission-oracle-red.log](editor-admission-oracle-red.log) | `2d39474cd15517d94169df5b9cfdbbed221f88950add79a784d8efc6db3062c4` | yes |
| [editor-admission-green.log](editor-admission-green.log) | `1fcfec32f50d60b3ebefe10c58c07d1548fc2ecec08561178fd12b01e18e3f12` | yes |
| [editor-admission-full.log](editor-admission-full.log) | `dc5fbe0534b2fb830fee45dbfcf78dd715c7cb5a10c17ded7c35d3ee823f5507` | yes |
| [editor-admission-red.log](editor-admission-red.log) (first RED, historical, not briefed) | `96b9c489ca677ca834d9efb6ec445acd75e4e8bb42f03912da0d199e2a30d70a` | recorded |
| [editor-reserved-full.log](editor-reserved-full.log) (RED-preimage donor) | `f4551b774add6ac5dbd1cf9379fa2247fb3488d9fd2e5de957cd1a798a8eec9c` | yes |

Pin parse: oracle-red 69, green 68, full 68, reserved-full 67 — each a clean `hash␣␣path` map, no duplicate keys, no conflicting digests.

**RED preimage chain.** The three Go files at RED (`engine.go` `81ea26ef…`, `conversation.go` `de358b66…`, `schedule.go` `a8ce30f9…`) equal the `editor-reserved-full.log` pins byte-for-byte: the admission RED sat on the unchanged registry-slice baseline. The first RED pins the same trio hashes, so the oracle correction between the two REDs changed only the fixture (`8327e1ce…` → `dc4a6c05…`), never product bytes.

## 2. Manifest normalization (gate.sh remapped by hash)

Every receipt pins the foreign launcher once as `/Users/rpw/work/arclet-gate.<suffix>/gate.sh` with digest `2314942ba07b4e62d56c7196f714a0127ace1100ea41f5bf8298da46813514cc`, which equals [run-fixture.sh](../2026-11-19-local-preview/run-fixture.sh) byte-for-byte (suffixes `sz5XYw`/`6uW3Ll`/`EDxZ4P` match the checkpoint's recorded workspaces; the first RED shows `GNb2AL`). `scripts/gate.sh` is separately pinned at `d55dbb0a…` and stays put. Remapping by hash equality and rebuilding each manifest as path-sorted `<hex>␣␣<repo-relative-path>\n` with a trailing newline (RED keeps its ephemeral shim pin at its repo-relative path):

| Receipt | Pins | Rebuilt manifest SHA-256 | Expected | Result |
|---|---|---|---|---|
| oracle RED | 69 | `91d041754d51416af7f266b9164aeebece7f7c2f22759974faeca15db62e8c90` | given pin | **exact match** |
| GREEN | 68 | `68a7e55a372d95cd096109e17e9c7a89b920649efd4b10680c09c8d83dc47be3` | given pin | **exact match** |
| FULL | 68 | `13583100491f30e6a350fdbf4e08bc5ed2bb3aced3df60480adad7d94da562f0` | given pin | **exact match** |

Worktree binding: every repo-relative GREEN and FULL pin hash-verifies against the current working tree (67/68 each; the 68th is the absolute workspace runner pin, bound via the run-fixture.sh hash above). RED binds 69/69 when the three trio pins are taken against their reversed preimages (§4) and the shim pin against its template (§3); the shim file is correctly absent from the tree.

## 3. Pin-map deltas

- **RED → GREEN:** path sets differ only by the ephemeral baseline shim (`internal/engine/editor_admission_baseline_test.go`), plus the workspace-named runner pin (same bytes, different random workspace suffix — receipt-specific, not a content change). Content changes: exactly `engine.go`, `conversation.go`, `schedule.go`. The fixture ([editor_admission_test.go](../../../internal/engine/editor_admission_test.go), `dc4a6c05…`) and focused runner ([run-editor-admission.sh](run-editor-admission.sh), `40fc09d7…`) are pin-identical across RED and GREEN — same test, preimage fails, candidate passes.
- **GREEN → FULL:** `+` `docs/spikes/2026-11-21-doctor/populated-v4.sql` (`f7238b32…`, the known late smoke-only pin), `−` `run-editor-admission.sh` (the focused-only staged runner input), zero changed shared pins — the expected focused-vs-composed accounting, path by path.
- **reserved-full → admission FULL:** `+` `internal/engine/editor_admission_test.go`, zero changed shared pins; the trio pins are the RED preimages — confirming the baseline was frozen between the two slices.
- The ephemeral shim is proven to be the ID-based baseline adapter itself: hashing the exact template the runner `printf`s (`package engine` … `return id, id != 0, err`) reproduces its pin `a4a4fb91c6a42a9797834d6a45e258c90cf6fcf40125383039e02e31c8f38ca9` exactly. No other `SubmitTurnOnce` existed at RED.

## 4. RED preimage reversal — exact proof

Reversing the C2 hunks in memory on the current tree bytes and re-hashing reproduces every RED pin:

- **schedule.go** — one token: `if _, _, err := e.submitTx(` back to `if _, err := e.submitTx(` ([schedule.go:407](../../../internal/engine/schedule.go#L407)). Reversed SHA `a8ce30f95196a320…` = RED pin. The scheduler's `admitted = !existed` logic and everything else in the file are untouched.
- **engine.go** — the `Submit`/`submit`/`submitTx` block back to its RED form: `Submit` drops the `_` discard (`id, err := e.submit(...)`), `submit` loses `inserted` and the commit gate (`return id, err`), `submitTx` returns `(int64, error)` with bare `return 0, err` / `return id, nil` and the two-line doc comment without the provisional-flag line. Reversed SHA `81ea26efe1ec1234…` = RED pin. The block replaced was taken byte-for-byte from the T5/T7 donor tree (`/home/rpw/work/arclet-tools-fix`), so the RED bytes there also equal the pre-C2 composition — no intermediate slice touched the submit path.
- **conversation.go** — `SubmitTurn` back to the donor body (`kind := PromptKind(prompt)` / early `e.Submit` fallback / direct `e.submit` for skill snapshots) and the `SubmitTurnOnce` function removed entirely. Reversed SHA `de358b664b1d7ab1…` = RED pin.

All three equal the `editor-reserved-full.log` pins (§1). Combined with §3 this proves the C2 delta is exactly: the submit-path block in `engine.go`, the `SubmitTurn`/`SubmitTurnOnce` restructure in `conversation.go`, the one token in `schedule.go`, and the dropped shim — nothing else, so no editor, relay or token capability rode along. The editor `finish` fence ([engine.go:765-804](../../../internal/engine/engine.go#L765)) and `Cancel` discard predate this slice and are byte-identical across RED and GREEN.

## 5. The commit-gated return path — source trace

- **Provisional insert flag** — [engine.go:246-261](../../../internal/engine/engine.go#L246): only the `RowsAffected()==1` branch of the `ON CONFLICT DO NOTHING` submission insert returns `inserted=true`, marked provisional by the doc comment; the `beforeSubmitCommit` hook at [engine.go:258](../../../internal/engine/engine.go#L258) is the unchanged test seam and the flag never derives from it — C2's "not via the engine-global hook" requirement is met structurally.
- **Commit gate** — [engine.go:210-219](../../../internal/engine/engine.go#L210): `submit` wraps `submitTx` in `pgx.BeginFunc` and returns `inserted && err == nil`. `BeginFunc` returns the COMMIT error when the commit reply is lost, so a real insert whose COMMIT is unacknowledged reports `(id, false, err)` even though the rows are durable. The exact-reuse branch returns `(id, false, nil)` ([engine.go:271](../../../internal/engine/engine.go#L271)); a payload mismatch returns `(0, false, ErrConflict)` ([engine.go:268-269](../../../internal/engine/engine.go#L268)). SQL is unchanged from RED — the flag is new plumbing on the existing return path, exactly what C2 asks for.
- **Preserved callers** — `Submit` ([engine.go:204-208](../../../internal/engine/engine.go#L204)) and `SubmitTurn` ([conversation.go:147-150](../../../internal/engine/conversation.go#L147)) discard `inserted`, signatures unchanged; the scheduler ([schedule.go:407-410](../../../internal/engine/schedule.go#L407)) discards both and keeps its own pre-check-derived `admitted`; the HTTP handler ([main.go:504-514](../../../cmd/arclet/main.go#L504)) still calls `SubmitTurn` with the same 202/409/503 responses. The `SubmitTurnOnce` payload split is semantically identical to the RED `SubmitTurn` body it replaced (skill snapshot as `raw`, prompt JSON as dedupe request; non-turn or skill-less turns carry `raw = request`). `main.go` and `schedule.go` are pin-identical where they must be, and `schedule.go`'s only change is the ignored extra return.
- **No new capability** — grep finds `SubmitTurnOnce` only in `conversation.go` (definition + `SubmitTurn` delegate) and the fixture; no registration, transport, relay, token or editor reference anywhere in the delta; the spawn path (C2's `RETURNING id` / post-commit child-ID binding half) is not implemented here and remains open (§8).

## 6. Observed outcomes — from the receipts only

- **First RED** ([editor-admission-red.log](editor-admission-red.log), historical): `TestSubmitTurnOnce/{duplicate,lost_commit_reply}` both FAIL, exit=1 — the ID-based shim adapter (`inserted = id != 0`) misclassified the duplicate, the unacknowledged committed insert and the recovery retry (`inserted=true` at fixture lines 29/53/60). Its oracle additionally matched the driver error against the fixture's raw EOF while pgx surfaces `conn closed` — an oracle observation mismatch, not a product result. Receipt preserved, never rerun.
- **Corrected behavioral RED** ([editor-admission-oracle-red.log](editor-admission-oracle-red.log)): same two subtests FAIL at fixture lines 29/55/62 — all contract assertions. The dropped-reply counter assertion (`wantEq("discarded COMMIT replies", 1)`, fixture line 53) passed before the failures, proving the fault injector dropped exactly one COMMIT reply and no setup fatal preceded. The lost-ack case proves durability separately: the committed submission row is read on an unaffected connection before the recovery assertion. Exit=1, zero passes.
- **GREEN** ([editor-admission-green.log](editor-admission-green.log)): 1 test / 2 subtests PASS, no skips, exit=0, same 68-pin input set plus the dropped shim.
- **FULL** ([editor-admission-full.log](editor-admission-full.log), composed gate on the GREEN tree): recounted from the log — **129 top-level PASS / 0 FAIL, 251 subtest PASS / 0 FAIL** (counted separately), four inherited skips (`TestReviewStepGatewayProcess`, `TestHelperProcess`, `TestS2Memory`, `TestTurnHelperProcess`), 384 `=== RUN` lines = 129+251+4, 27 column-zero `PASS:` smoke checks, "No vulnerabilities found.", exit=0. The test-name set delta vs `editor-reserved-full.log` is exactly `+TestSubmitTurnOnce` (census 128→129 top-level, 249→251 subtests, same skips).
- **Fixture character** — [editor_admission_test.go](../../../internal/engine/editor_admission_test.go) is test-only; the lost-reply fault is a real protocol-level injector (`dropCommitReply`) that forwards COMMIT on the wire, hides its reply once, closes the connection and counts the drop — exercised on the disposable Unix-socket database, with durability proven on a separate connection.
- **No BLUE run exists** for this slice and none is claimed. All observations come from the receipt logs; nothing is extrapolated from source reading.

## 7. Findings

**Blockers: none. Design defects: none.**

- **N1 (recorded, intended):** on conflict `submitTx` returns `id=0` with `ErrConflict`; the fixture asserts via `errors.Is` and database state, and the HTTP 409 path is unchanged. Callers must not read `id` as a receipt on error — the doc comment states this.
- **N2 (recorded, intended):** the scheduler keeps its pre-check-derived `admitted` and ignores the new flag; a schedule fire that loses its COMMIT reply propagates the error (occurrence claim rolls back) and the next fire coalesces onto the durably committed submission — pre-existing exactly-once semantics, unchanged by this slice and covered by the composed gate's schedule smoke.
- **N3 (recorded, no action):** the corrected oracle counts dropped replies instead of matching the driver's error string — the right fix, since pgx wraps the raw EOF as `conn closed`. The first RED remains valid evidence of the misclassification despite the stale oracle line.

## 8. Unrun gates — explicitly not run and not cleared by this review

- **C2 spawn half** — `RETURNING id` on the editor spawn insert and post-COMMIT child-ID binding, plus O2's editor-tokened duplicate case: not implemented in this slice.
- **Real editor / packaged acceptance** — pilot F1–F4, G2 endpoint reachability, G1 frame fit, G3 projection bounds: unrun; no editor invocation has happened anywhere.
- **Dispatch/relay** (gateway Stop → Cancel wiring, relay takeover) and the one-shot child-ID/phase binding: not implemented.
- **O1–O8 remaining orders** and any live, mixed-version, native-platform, SR-03 soak or hosted-route acceptance.
- No runtime, deployment, publication, live-registry-tool or packaged-T3 clearance is expressed or implied anywhere above.

## 9. Post-write re-verification

After this file landed: HEAD re-read as `15e22fc4d9609915c95c70a3de32c794dc99c471` on `integration/w2`; the working-tree status delta is exactly this report file; the three briefed receipt logs re-hashed — unchanged; the normalized manifest digests recomputed — unchanged. All analysis state lived in memory or scratch outside the repo; the only durable write is this report.

Report identity: `/home/rpw/work/arclet-integration2/docs/spikes/2026-11-22-b3/editor-admission-review.md` — SHA-256 recorded at handback.

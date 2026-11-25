# Independent source-and-receipt review — B3 G6 v2 §3 gateway revoke (`arclet-b3-editor-revoke-review-20261122-v1`)

**Verdict: GO** — scoped to the exact composed source: Arclet `integration/w2` at HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471` plus the frozen unstaged payload bound byte-for-byte by the [FULL receipt](editor-revoke-full.log) `xpG63Y` manifest (77/77, normalized `e70f4d61b76f09e3b74ee44f6b1ca471bb1136ffea9a554ffd3967ebdfa74006`) and [focused GREEN](editor-revoke-green.log) `owx1wZ` (77/77, normalized `85a0ffb75824e2e7b60de6f681726c3915d470f7b4348e6f0478ce3e3ea16456`). This is a source-and-receipt verdict for the G6 v2 §3 revoke slice only. It is **not** clearance for: an ACP revoke sender, editor declaration, spawn, dispatch, any engine consumer, capability advertisement, production, publication, or any downstream phase. Independent reviewer: GLM Flash medium via T3 (builder family differs), Terminus executing; read-only except this report; no builds, reruns, network, probes, SSH, or git mutation performed.

## 1. Briefed digests — all recomputed before reading

| Input | SHA-256 | Match |
|---|---|---|
| HEAD (`git rev-parse`) | `15e22fc4d9609915c95c70a3de32c794dc99c471`, branch `integration/w2` | yes |
| [Drain FULL receipt](editor-claim-drain-full.log) `Hcxt1r` (rebind base) | `25585094ae4b913ed9efd3b23260fadac8e76381a62f814941d33ce387571b15` | yes (checkpoint §127) |
| [Revoke RED receipt](editor-revoke-red.log) `eYAjvl` | `fcc8d2a90972899c672379f0b25221f72cbe01a52f696528bbe744a639f93396` | yes (checkpoint §133) |
| [Revoke GREEN receipt](editor-revoke-green.log) `owx1wZ` | `f37a93822715012151d8280884d65007acecef3c56e0339e8825888bfd86fba0` | yes (checkpoint §135) |
| [Revoke FULL receipt](editor-revoke-full.log) `xpG63Y` | `53d380a30762fbbee3912fd43ea5c55139cc68c0293bbd14acb7c9b0ab5d29fc` | yes (checkpoint §135) |
| [G6 v2 design](../../plans/b3-live-admission-boundary-v2.md) (§3 revoke contract) | `a631211097fad4e355a078493a2d5bcbe0e0d0e68e051868361e28df3207f376` | yes — unchanged design bytes |
| RED runner [run-editor-revoke.sh](run-editor-revoke.sh) | `fc93680b7911f3fdd3c46b85cffdc16a45419fef5ed3793a097a95da5e9b947b` | present; **not pinned in RED — no pin claimed** |
| GREEN runner [run-editor-revoke-green.sh](run-editor-revoke-green.sh) | `ff341bb8bc14e3172a64da8077a1a9cd1b3ec331b6ce73262bb7c0e264189f4e` | pinned in GREEN+FULL; binds to tree |

## 2. Freeze

Freeze before discovery: `git status --porcelain -uall` enumerated **268 changed/untracked files**, all hashed (manifest kept outside the repo; `internal/engine/schema.sql` recorded as deleted, status `D`). Repeated after the report write in §11.

## 3. Receipt parsing and manifest normalization (mechanical, all in one pass per receipt)

- Pin lines extracted as `^[0-9a-f]{64}  (\S+)$` only. Parsed counts: drain FULL **76**, RED **76**, GREEN **77**, FULL **77** — equal to the briefed counts (RED "76 printed" ✓; the RED runner transferred but did not self-print, so no RED runner pin exists or is claimed).
- Wrapper normalization: exactly one staged wrapper per receipt, matched only as `<remote-root>/arclet-gate.<token>/gate.sh` by full-match regex (never basename/suffix). All four receipts staged wrapper digest `2314942ba07b4e62d56c7196f714a0127ace1100ea41f5bf8298da46813514cc`, byte-identical to the shared portable runner at `docs/spikes/2026-11-19-local-preview/run-fixture.sh` (MacBook env + local PostgreSQL 18, execs the repo-pinned `scripts/gate.sh`). `scripts/gate.sh` remains independently pinned repo-relative in every manifest. Wrapper digest equality across receipts, distinct workspace paths — one shared input after normalization.
- Duplicate rejection: zero duplicate raw keys and zero duplicate normalized keys in all four receipts; normalized count == parsed count for each.
- Normalized manifest digest (repo-relative paths, sorted by path, `hash  path LF`): RED `ccb65d3c671e5e194d788fba199a04a5b16f124dcec276afefd279b113c1af16` ✓ checkpoint; GREEN `85a0ffb7…` ✓ reserved; FULL `e70f4d61…` ✓ reserved; drain FULL `9ff01a8d…` ✓ checkpoint.
- Launcher independence: RED runner selector `^TestEditor(Revoke|Holder|Admission|FirstAttempt)` over `./cmd/arclet`; GREEN runner adds `shasum -a 256 "$0"` (self-pin) and a `gofmt -l` gate over exactly the three delta files, then the same selector. Package inventory audit: exactly **5** tests in `cmd/arclet` match the selector (`TestEditorFirstAttemptHTTP`, `TestEditorAdmissionHTTP`, `TestEditorHolderHTTP`, `TestEditorRevokeStaged`, `TestEditorRevokeHTTP`) — GREEN's census is exactly those 5; no removed feature leaves a stale contradicting test; all non-matching tests are compiled-not-run in the focused gate and owned by FULL, which ran them.

## 4. Tree binding and pin completeness

- **GREEN 77/77** and **FULL 77/77** bind byte-for-byte to the current working tree (unfiltered walk, `.git` skipped) — the frozen candidate is exactly the receipts' input set.
- Pin completeness: all **68** current files under `cmd/` and `internal/` are pinned in FULL; none pinned-but-gone; FULL and drain FULL each report all 6 packages `ok`.
- RED binds **73/76** to the current tree; the three evolved files are `cmd/arclet/main.go`, `cmd/arclet/editor_ingress.go`, `cmd/arclet/editor_revoke_test.go` — exactly the delta owners.

## 5. Pin-map deltas (same normalized maps, computed as sets)

| Transition | Changed | Only A | Only B |
|---|---|---|---|
| drain FULL → RED | **none** | `docs/spikes/2026-11-21-doctor/populated-v4.sql` (full-only pin) | `cmd/arclet/editor_revoke_test.go` (new fixture) |
| RED → GREEN | `main.go`, `editor_ingress.go`, `editor_revoke_test.go` | — | `run-editor-revoke-green.sh` (self-pin) |
| GREEN → FULL | **none** | green runner self-pin | `populated-v4.sql` (late smoke-only pin, skipped by focused) |
| drain FULL → FULL | `cmd/arclet/main.go`, `cmd/arclet/editor_ingress.go` | — | `cmd/arclet/editor_revoke_test.go` |

- All 75 common pins hash-identical between drain FULL and RED → **RED provably ran on unchanged production bytes** (its `main.go`/`editor_ingress.go` pins equal the independently reviewed claim-drain bytes).
- drain FULL → FULL changed **exactly the two declared production inputs** plus the new test file; no other file, fixture, runner or dependency moved. The brief's "only `cmd/arclet/{main,editor_ingress}.go` production pins change" holds mechanically (`engine.go`, `run.go`, `acp.go` and all test/fixture files byte-identical).
- Rebind of drain base `Hcxt1r` to the current tree: **74/76**; the two misses are exactly the declared production delta.

## 6. Reversal proofs (all in-memory; frozen tree never edited)

- `editor_revoke_test.go`: candidate bytes − `TestEditorRevokeStaged` (lines 14-53) − the `"testing/synctest"` import = **exact RED pin** `83fd036947072f2ce251cf20a3d4f7d6aedbd623f302e1cc3c6d108a3d11c0a6`. The briefed recovery holds; RED's HTTP fixture is the candidate's HTTP fixture verbatim, and the staged-map test is new in this slice.
- `main.go`: candidate bytes − the single revoke route block ([main.go:582-597](../../../cmd/arclet/main.go)) = **exact RED pin** `f204878d6cf977fe9a56c9e453f235d046e73e6978c93868e2da27f8e6988e7b`. The `main.go` delta is exactly one route registration — no other byte changed.
- `editor_ingress.go`: **not reconstructed** after two modeled variants (extract `discardLocked` back into `discard`, drop `revoke`; incl. EOF-seam correction). No sibling worktree retains the preimage (`git worktree list`; only this worktree holds the file). Bound instead by the fallback chain: (a) RED pin `7b4163fa994f…` is hash-identical to drain FULL's pin and to the adopted claim-slice reviewed bytes; (b) every line citation the [claim review](editor-claim-review.md) makes against those bytes (`:88`, `:96`, `:100-106`, `:108-116`, `:130-138`, `:139-144`, `:147-156`, `:158-169`) lands on identical content at identical lines in the candidate (verified programmatically); (c) RED's behavioral shape (controls passing, revoke 404s) confirms staging/bind/confirm/marker machinery present and unchanged; (d) the candidate's own lines 171-197 (`revoke`, `discard`, `discardLocked`) are reviewed directly in §8 and bind GREEN/FULL exactly. Residual: the exact RED bytes of the 11-line `discard` region are unreconstructed — disclosed as F1.

## 7. Receipt outcomes (runtime evidence — read only from each phase's own receipt)

- **RED `eYAjvl`, exit=1, behavioral.** `TestEditorRevokeHTTP` failed exactly at its status oracles: 9 subtests + parent, all `HTTP 404, want …` printed through the `t.Helper()` `call` helper from callers RED:81 (`t.Run` loop) and RED:88 (parent 204 call) — line semantics verified against the byte-proven RED preimage. Route absent at RED. No fixture/setup fatal: the pre-loop ack-marker assertion passed (202 with `"editorAccepted":true`), the pick-wait passed, and the three prior controls passed in full — `TestEditorAdmissionHTTP` 9/9 subtests, `TestEditorHolderHTTP` 10/10, `TestEditorFirstAttemptHTTP` 3/3. Census: 3 top PASS / 1 top FAIL, 22 sub PASS / 9 sub FAIL, 0 skip.
- **GREEN `owx1wZ`, exit=0.** 5/5 tests, 31/31 subtests, 0 skip; `gofmt -l` over the three delta files clean (runner bytes pinned + exit 0).
- **FULL `xpG63Y`, exit=0.** 139 top-level PASS, 306 subtest PASS, 4 SKIP, 27 `PASS:` smoke lines, `go1.26.11 darwin/arm64`, `No vulnerabilities found.`, 6/6 packages `ok`. Test-name set == drain FULL's set + `TestEditorRevokeStaged` + `TestEditorRevokeHTTP`, nothing removed. Delta vs drain FULL: +2 top-level, +9 subtests — exactly the 9 HTTP revoke subtests (`TestEditorRevokeStaged` has none); arithmetic exact, counted with indentation-aware patterns.
- **Drain FULL `Hcxt1r`, exit=0.** 137 top PASS / 297 sub PASS / 4 SKIP / 27 smokes — recount matches the checkpoint; this is the base the slice claims.

## 8. Source trace on composed bytes (static evidence) — G6 v2 §3, `b3-live-admission-boundary-v2.md:46` plus §3 shared rules (`:49`)

| # | §3 requirement | Disposition | Evidence |
|---|---|---|---|
| 1 | Exact pair + token + expiry, checked under lock | **PROVEN** (static + runtime) | `revoke` ([editor_ingress.go:171-181](../../../cmd/arclet/editor_ingress.go)): map lookup, `time.Now().Before(deadline)` (equality expired) and `subtle.ConstantTimeCompare` of stored digests all inside `a.mu`; token stored only as sha256 digest at staging (`:94`). Runtime: `missing`/`wrong`/`other_root`/`other_session` 404, `expired` revoke refused (staged test lines 45-51). |
| 2 | Empty body, no query, header cardinality → 400 before any state | **PROVEN** | [main.go:586-590](../../../cmd/arclet/main.go): `io.ReadFull` into 1 byte must return `io.EOF`; `RawQuery != ""` **or** `ForceQuery` rejected; `readEditorToken` ([editor_ingress.go:74-83](../../../cmd/arclet/editor_ingress.go)) rejects ≠1 value (repeated header → 400), ≠32 bytes, non-lowercase-hex. All checks precede `editors.revoke`; runtime subtests `repeated`/`invalid_header`/`invalid_id`/`body`/`query` → 400. |
| 3 | Revoke under the existing map lock, no SQL | **PROVEN** (static) | The handler performs no database I/O; `editor_ingress.go` imports contain no SQL/pgx; discard happens while `a.mu` is held (`discardLocked`). Runtime FULL: no engine/DB assertion involved in the 204 path. |
| 4 | Wake unconfirmed waiter; ordinary text fallback | **PROVEN** (static + runtime) | `discardLocked` closes `ready` only when `!entry.confirmed` ([editor_ingress.go:191-197](../../../cmd/arclet/editor_ingress.go)); the parked first attempt's post-wake recheck (`:139-144`, identity + `committed && confirmed` + deadline) returns the zero time → claim proceeds on the ordinary path. Runtime: after revoke the model opens and the original root answers normally with exactly one answer entry ([editor_revoke_test.go:125-150](../../../cmd/arclet/editor_revoke_test.go)) — PASS in GREEN+FULL; root not cancelled. |
| 5 | Provisional revoke beats a later positive COMMIT | **PROVEN** (static + runtime) | `revoke` does not require `committed` — a staged-uncommitted entry is revoked; afterwards `committed()` ([editor_ingress.go:108-116](../../../cmd/arclet/editor_ingress.go)) fails on map identity (`entries[key]` now nil), so the original handler's grant (`staged != nil && inserted && … && committed(...)`, [main.go:539](../../../cmd/arclet/main.go)) cannot emit `editorAccepted`. Runtime: staged test lines 27-29 (`revoke → committed(old)==false → second revoke false`) and the duplicate-admission cannot re-arm (HTTP lines 139-141). |
| 6 | Old-entry discard / stale replacement safety | **PROVEN** (static + runtime) | `stage` refuses an occupied key (`:88`); `bind`/`committed`/`confirm`/`discard` all identity-check `entries[key] == entry`; the deadline timer discards identity-checked so a stale timer cannot delete a replacement (`:183-189`). Runtime: replacement staged after revoke, `committed(old)` refused, `discard(key, old)` cannot remove the replacement, `committed(replacement)` succeeds (staged test lines 30-38). |
| 7 | Holder confirm vs revoke — relay lock decides once; 204 exactly once | **PROVEN** (static + runtime) | Both paths take `a.mu`; revoke-first deletes the entry so later `confirm` fails on identity; confirm-first latches `confirmed` (single `close`), a later revoke discards without closing again and returns 204; a third revoke finds nil → uniform 404. Runtime: confirm-then-revoke staged test (lines 39-44), revoke twice over HTTP (line 130 → 204, line 138 → 404). |
| 8 | No durable Cancel change; no double close | **PROVEN** (static + reversal) | The cancel route ([main.go:561-572](../../../cmd/arclet/main.go)) is byte-identical to the reviewed base — the §6 `main.go` reversal proves the slice's entire `main.go` delta is the revoke route block. Double close impossible: both `close(entry.ready)` sites are guarded (`confirmed` latch at `:164-167`; `!confirmed` at `:194-196`) plus map-identity guards on every discard path (timer, handler, revoke). |
| 9 | Routing / cursor neutrality | **PROVEN** (static + runtime) | Route registered `POST /session/{session}/{request}/editor/revoke` — a stray GET is a method mismatch handled by the mux, the handler body never runs, nothing wakes. GET `/live` passes `nil` editors ([main.go:576-578](../../../cmd/arclet/main.go)) and stays read-only (200 before and after revoke, with or without token — HTTP lines 107, 143); POST `/live` after revoke 404s (holder lookup fails) — line 142. |
| 10 | Uniform refusal, no-store, bodyless 204 | **PROVEN** (runtime) | `Cache-Control: no-store` set before any branch and asserted on every revoke response (lines 89-91); 404s assert the exact canonical `404 page not found\n` body (lines 92-94); the 204 asserts an empty body (lines 130-131). |
| 11 | Safe duplicate admission | **PROVEN** (static + runtime) | Grant requires the insert-winner bit (`inserted`, main.go:539) — an exact duplicate recovers the root ID but never fresh custody; after revoke the duplicate POST carries no `"editorAccepted"` (HTTP lines 139-141) and the staged entry ages out by its staging-time deadline (`:88`, `:96`). |

§3 boundaries honored: no ACP revoke sender (`acp.go` byte-identical to the reviewed base — not in the delta), no editor declaration, no spawn/dispatch, no capability advertisement, no engine consumer, no schema/migration change (`internal/engine/` byte-identical to drain FULL).

## 9. Findings

**Composition defects: none.**

- **F1 (Minor, evidence limitation):** the RED preimage of `cmd/arclet/editor_ingress.go` was not byte-reconstructed (two variants; no donor retains it). Bound by the §6 fallback chain — pin identity with the reviewed claim/drain bytes, programmatic agreement of every prior review's line citations, RED behavioral shape, and direct review of the composed bytes, which rebind 77/77. Same class as the holder review's F1; it does not weaken the shipping verdict, which rests on GREEN/FULL bytes.
- **F2 (observation, inherited, no action for this slice):** older FULL receipts (ACP custody `mfvIRa`, gateway-drain `hvT3Sa`, holder/claim/ingress FULLs) pin `main.go`/`editor_ingress.go` at their historical bytes; they bind their own pinned inputs, not the current tree. The revoke delta touches neither `internal/engine/` nor `acp.go`, so their behavioral conclusions are not invalidated; rebind at the next slice boundary if those lanes gain downstream checks.
- **Inherited residuals (unchanged by this slice):** `drive()` remains a single-worker 250 ms scan (documented ponytail ceiling); the silently-dead-ACP-after-positive-ack corner stays bounded by the 30 s admission deadline. Both documented in the claim review; no new surface added here.

**Unrun gates (listed separately — never cleared by this review):** real editor / hosted T3 workflow acceptance and the T3 bridge live behavior; §3's remaining endpoints as a set (`/editor/result/{call}`, ACP-side EOF revoke — the gateway route now exists but has **no ACP caller** in this slice); declaration/spawn/dispatch slices and their reserved-name regressions; O1–O8 design oracles; packaged shutdown signals (the gateway-shutdown fixture binds pre-revoke bytes per F2); deployment, release, publication. The 4 SKIPs in FULL are the pre-existing helper-process skips (`TestHelperProcess`, `TestTurnHelperProcess`, `TestTurnKill9`, `TestKill9` family), unchanged from drain FULL.

## 10. Handback

GO for the exact composed source named in the header. Exact SHAs: HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471`; FULL receipt `53d380a30762fbbee3912fd43ea5c55139cc68c0293bbd14acb7c9b0ab5d29fc`; FULL normalized manifest `e70f4d61b76f09e3b74ee44f6b1ca471bb1136ffea9a554ffd3967ebdfa74006`; GREEN normalized manifest `85a0ffb75824e2e7b60de6f681726c3915d470f7b4348e6f0478ce3e3ea16456`; RED normalized manifest `ccb65d3c671e5e194d788fba199a04a5b16f124dcec276afefd279b113c1af16`. Ownership gate per checkpoint §135: rebind the exact handback and receipts before editing dependent source; no ACP revoke sender, declaration, spawn or dispatch may be added on this verdict.

## 11. Freeze after

Re-verified post-write: HEAD unchanged at `15e22fc4d9609915c95c70a3de32c794dc99c471`; `git status --porcelain -uall` set-difference against the §2 freeze is exactly this report **plus six owner-staged next-slice artifacts created mid-review (17:39–17:49, after the 17:35 FULL receipt) and not reviewed here**: `editor_revoke_before_insert_test.go.in`, `editor_revoke_during_commit_test.go.in`, `run-editor-revoke-before-insert.sh`, `run-editor-revoke-during-commit.sh`, `editor-revoke-before-insert.log`, `editor-revoke-during-commit.log` (their digests at observation: `cde7a380…`, `270c09b2…`, `b7b6c84a…`, `c6788089…`, `14c93a41…`, `6651fbdf…`). None of the six is pinned by GREEN/FULL, no production or pinned path changed — GREEN and FULL re-bind 77/77 to the tree and all four receipt digests re-hashed unchanged. This report's own SHA-256 is reported at handback.

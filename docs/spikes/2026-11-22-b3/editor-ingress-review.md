# Independent implementation review — B3 C2 gateway ingress (`arclet-b3-editor-ingress-review-20261122-v1`)

**Verdict: GO** — scoped to the exact pinned source below: the existing private turn POST handler in [cmd/arclet/main.go](../../../cmd/arclet/main.go) stages at most one in-memory candidate per exact `(session, request)` pair in the new [editor_ingress.go](../../../cmd/arclet/editor_ingress.go) before any database work, validates the editor header pre-admission, and returns `editorAccepted:true` only to the original POST whose `SubmitTurnOnce` insert is positively acknowledged — no dispatch, no holder confirmation, no new authority to invoke, no durable token or token output, ordinary HTTP responses unchanged. The RED candidate ran on [main.go](../../../cmd/arclet/main.go) byte-identical to the args-full pin (proven by exact in-memory reversal), and the GREEN candidate differs from that baseline by exactly three ingress hunks in that one file plus the two new files. This is a source-and-receipt review of synthetic fixture evidence only. It grants no live authority, no holder confirmation, no spawn/start recheck, no relay/transport, real-editor, runtime, release or publication clearance. Unrun checks are §8.

**Reviewer:** independent review sub-agent (GLM Flash, reserved request `arclet-b3-editor-ingress-review-20261122-v1`). Static source reading, Git, hashes and receipt parsing only. No builds, tests, gate reruns, SSH/network or live Hermes/Terminus/T3 probes, no `~/.hermes` access, no secrets, no delegation, PR actions or publication. The only file written is this one; all reconstruction ran in memory.

## 1. Inputs and pin verification (verified before review)

Basis: `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471` plus the frozen unstaged payload (the working tree is the review subject). All three ingress receipts open with `checkout 15e22fc4d9609915c95c70a3de32c794dc99c471 (with uncommitted changes)`. Governing context read: [AGENTS.md](../../../AGENTS.md), [delivery checkpoint](../../plans/delivery-checkpoint.md) (B3 C2 gateway ingress paragraph), [G6 v2](../../plans/b3-live-admission-boundary-v2.md) §2 (exact-admission gate, rows 1–2), §3 (private socket contract: one token header, default contract unchanged), §5 (256-entry cap, 30 s editor deadline starting at handler entry before any DB work, ACK addition exactly `,"editorAccepted":true`), [G6 v3](../../plans/b3-live-admission-boundary-v3.md) row C2 (insert-versus-reuse on the `SubmitTurn` return path; the POST handler promotes only after positively acknowledged COMMIT; holder confirmation still precedes authority), the candidate [main.go](../../../cmd/arclet/main.go), [editor_ingress.go](../../../cmd/arclet/editor_ingress.go), the [fixture](../../../cmd/arclet/editor_ingress_test.go) and the [focused runner](run-editor-ingress.sh).

| Input | Expected SHA-256 | Verified |
|---|---|---|
| [editor-ingress-red.log](editor-ingress-red.log) (workspace `Ot8eLa`) | `fa5d5913da2744496dcf5ea3fbeb221344d0723d5e170ebc75c1eff3940d2752` | yes |
| [editor-ingress-green.log](editor-ingress-green.log) (workspace `010epp`) | `984f41853728091778a4fa5987579ce218a2e374e8d79abbc3323aba83e6c31d` | yes |
| [editor-ingress-full.log](editor-ingress-full.log) (workspace `B0Kww8`) | `908868749350dff814798cd0989036cf549af5d012be4deee4bd87794355c38f` | yes |
| [editor-args-full.log](editor-args-full.log) (prior-slice baseline receipt, `MegK9T`) | `7a8b941abcfc0296c0b78160bb9c80ab9c97952a29e7bd89135cd9666ebc973c` | yes |

Pin parse: RED 71, GREEN 72, FULL 72, args-full 70 — each a clean `hash␣␣path` map, zero duplicate keys. Local binding: **GREEN and FULL verify 72/72 against the current tree**, including [main.go](../../../cmd/arclet/main.go) at `e1e27c7f89b7a693bf5301909eaead001874526994ccad8e6181e539d2b16c00` (the shipping bytes), [editor_ingress.go](../../../cmd/arclet/editor_ingress.go) at `28bd3773a19cde5c833e7f05d5f2a96591e1bd080a353fd52a0ed859313641b5`, the [fixture](../../../cmd/arclet/editor_ingress_test.go) at `766537a169bf7ecfd424920af94ac183d3a4edb26e8c7dfcc1a483fc6f37af5d` (byte-identical across RED, GREEN and FULL) and the [runner](run-editor-ingress.sh) at `1f0085ba80f0b4ea36d446f5e365508238f3c27bf1529a1287b42b0fb315f82e`. The RED and args-full `main.go` pins (`92cf758e…`, the pre-candidate preimage) intentionally differ from the working tree; they are bound in §4.

## 2. Manifest normalization (staged wrapper remapped by digest)

Each focused receipt pins the staged remote wrapper once, at its absolute workspace path (`/Users/rpw/work/arclet-gate.{Ot8eLa,010epp,B0Kww8}/gate.sh`), digest `2314942ba07b4e62d56c7196f714a0127ace1100ea41f5bf8298da46813514cc` — byte-equal to [run-fixture.sh](../2026-11-19-local-preview/run-fixture.sh), verified by hashing the local file. The remap keyed on those exact absolute paths only (the args-full wrapper `/Users/rpw/work/arclet-gate.MegK9T/gate.sh` likewise), so no repo-relative pin is touched. Rebuilding each manifest as path-sorted `<hex>␣␣<repo-relative-path>\n` (LF, trailing newline) matched every briefed encoding on the first computation:

| Receipt | Pins | Rebuilt manifest SHA-256 | Expected | Result |
|---|---|---|---|---|
| RED `Ot8eLa` | 71 | `184884e6c59371114f894f4b216157f764e105462b8c71a69abb57fb0e420b54` | briefed | **exact match** |
| GREEN `010epp` | 72 | `bc125d14920e110c6a2d4c19f7a174929fa4bc14d15d4dd8f7e7a28a03b5e844` | briefed | **exact match** |
| FULL `B0Kww8` | 72 | `9bc0811b7062d734644b619983af80ce44bd8d9ea27525acf13f5e705365c3ac` | briefed | **exact match** |
| args-full `MegK9T` | 70 | `731c471b01bbd15798b6975ad2810ce862492ffe37ff6c7d7fc4ea1dff1db043` | recorded | **exact match** |

## 3. Pin-map deltas (path by path, normalized)

- **args-full → RED:** adds exactly [editor_ingress_test.go](../../../cmd/arclet/editor_ingress_test.go) and [run-editor-ingress.sh](run-editor-ingress.sh), drops the composed-gate smoke-only pin `docs/spikes/2026-11-21-doctor/populated-v4.sql`; **zero changed shared pins — `main.go` is byte-identical between the args-full full gate and the ingress RED** (`92cf758e…` in both). The RED candidate introduced only the fixture and runner.
- **RED → GREEN:** changes exactly `main.go` (`92cf758e…` → `e1e27c7f…`) and adds exactly [editor_ingress.go](../../../cmd/arclet/editor_ingress.go); all other 69 shared pins byte-identical. Only the production ingress change separates the focused phases, as briefed.
- **GREEN → FULL:** adds `docs/spikes/2026-11-21-doctor/populated-v4.sql` (the known composed-gate SQL fixture), drops the focused-only staged runner input, zero changed shared pins — the expected focused-vs-composed accounting. The repo-relative `scripts/gate.sh` pin is unaffected by the wrapper remap in every receipt.

## 4. RED preimage — exact in-memory reversal

Claim verified: the RED gate's `main.go` equals the args-full pin, and the GREEN candidate's entire delta is three ingress hunks. All preimage bytes were derived mechanically (regions located by unique inner substrings and sliced from the candidate's own bytes; the two replaced lines taken verbatim from `git show 15e22fc4:cmd/arclet/main.go`); nothing was retyped and the frozen tree was never edited.

Reversal of the candidate bytes `e1e27c7f…`: (H1) delete `var editors editorAdmissions` (main.go:486) and the `deadline := time.Now().Add(editorAdmissionWindow)` line (:488); (H2) delete the token-validation and staging block (:502–519) and restore HEAD's combined `if _, err := e.SubmitTurn(...); err != nil {` for the `SubmitTurnOnce` + bare-`if` pair (:524–525); (H3) delete the `grant := …` line (:533) and restore HEAD's `_ = json.NewEncoder(w).Encode(turn{…})` for the response-struct block and `accepted` line (:536–540). SHA-256 of the reconstructed file:

```
92cf758e337a2fc609510aebfa61c9cdbff8e5e1395f42c2e417ff307a82903f
```

— exactly the args-full pin and exactly the RED manifest's `main.go` pin, on the first assembly. This proves at once: the RED candidate's `main.go` was the unchanged reviewed baseline (the RED failure is behavioral, not setup), the candidate's `main.go` delta is confined to the three ingress hunks with no other change anywhere in the file, and the diff hunks vs HEAD touching `serve()` beyond these three belong to earlier slices already bound by the args-full receipt.

## 5. Candidate source findings

| Requirement | Evidence | Result |
|---|---|---|
| Original handler only | All three hunks sit inside the existing `POST /session/{session}` closure ([main.go:487](../../../cmd/arclet/main.go#L487)); no new route, no other handler touched (§4 reversal is exact) | pass |
| Exact pair | `editorAdmissionKey{session, request}` ([editor_ingress.go:15](../../../cmd/arclet/editor_ingress.go#L15)), keyed at [main.go:507](../../../cmd/arclet/main.go#L507) from the path-validated session ID and the payload's validated request ID | pass |
| One candidate | `stage` refuses an existing key without replacing it ([:43](../../../cmd/arclet/editor_ingress.go#L43)); promotion (`committed`, [:58](../../../cmd/arclet/editor_ingress.go#L58)) requires the exact entry pointer, is one-time (`entry.root != 0` refused) and refuses non-positive roots — a second handler for the same pair gets `staged == nil` and can never promote | pass |
| Bounded map / deadline | Cap 256 (`editorAdmissionLimit`, [:13](../../../cmd/arclet/editor_ingress.go#L13), enforced at :43); 30 s window (`editorAdmissionWindow`, :12) computed at handler entry before decode/DB work ([main.go:488](../../../cmd/arclet/main.go#L488)); `time.AfterFunc` expiry (:51) plus a wall-clock recheck in `committed` (:58, equality expired); stage also refuses a past deadline (:43) | pass |
| Race-safe ownership | All map access under one `sync.Mutex` (:25, :41, :56, :66); `discard` is identity-checked (:68) so a stale timer from an earlier entry cannot delete a later re-staged entry; no lock is held across HTTP or DB I/O — stage/committed/discard are short critical sections between I/O steps | pass |
| Positive DB commit requirement | Grant requires `inserted` from `SubmitTurnOnce` ([main.go:524](../../../cmd/arclet/main.go#L524), [:533](../../../cmd/arclet/main.go#L533)) — the receipt-returning API whose acknowledged-COMMIT semantics were the admission slice's reviewed scope ([conversation.go:155](../../../internal/engine/conversation.go#L155)); duplicates (`inserted == false`), conflicts (409 return at :526–531), errors, and client-lost ACKs (`r.Context().Err()` check) all grant nothing; no follow-up query exists that could promote | pass |
| Failure cleanup | Deferred `discard(key, staged)` whenever staged and not accepted ([main.go:513–517](../../../cmd/arclet/main.go#L513), :540): covers session-creation failure, conflict, submit error, failed promotion and failed/lost 202 write; the pair may stage fresh again later. On success the entry is kept until the absolute deadline — intended, it holds the root ID for the future holder-confirmation slice and still expires ≤30 s | pass |
| Ordinary HTTP compatibility | Header-absent requests take `readEditorToken → ("", true)` (:31–32) and never touch the map; the ack shape is unchanged with `editorAccepted` `omitempty` (:538) so ordinary 202 bytes are identical; existing validation text/status reused (400 `invalid turn`, 409 `request conflict`); pinned by the fixture controls plain, plain_duplicate (tokened duplicate of a plain winner), conflict and memory_command ([editor_ingress_test.go:51–59](../../../cmd/arclet/editor_ingress_test.go#L51)) | pass |
| Header validation, pre-admission | Exactly one header value of 32 lowercase-hex bytes required (:34); anything else → 400 before `CreateSession`/`SubmitTurn` — no durable effect; duplicate headers under any casing collapse to one canonical key (`h.Values`), caught by `len(values) != 1` | pass |
| No dispatch / holder confirmation / new authority | [editor_ingress.go](../../../cmd/arclet/editor_ingress.go) declares no tool, spawns nothing, creates no intent, performs no invocation, adds no route; `editorAccepted` is a response marker only; v3 C2's holder confirmation and spawn/start rechecks remain owned by the future live-authority slice | pass |
| No durable token or token output | The token exists only as a SHA-256 digest in memory (:49); it is never passed to the engine (submit arguments are session, request, prompt, skill), never logged (no logging in the delta), never echoed (bool only); the fixture asserts the stored input is exactly `"hello"` and exactly 3 durable submissions for the session ([:91–98](../../../cmd/arclet/editor_ingress_test.go#L91)) | pass |

Design conformance: G6 v2 §2.1 (stage before admission, duplicates never replace/open, capacity refusal does not block ordinary admission — `staged == nil` proceeds), §2.2 (publish only the insert winner on positively acknowledged COMMIT in the same handler; duplicate/conflict/rollback/unknown-commit/expiry grant nothing), §3 (exactly one `Arclet-Editor-Token` header, default contract unchanged, ACK addition exactly `,"editorAccepted":true` when granted), §5 (256 entries, 30 s from handler entry before DB work, delete at absolute expiry), v3 C2 (insert-versus-reuse read from the `SubmitTurnOnce` return path, not an engine-global hook; promotion only after positive COMMIT; holder confirmation still precedes authority — nothing here can invoke).

## 6. Assertion failures, counts and scope (from the receipts; not rerun)

- **RED `Ot8eLa`** (exit 1): setup-clean — the socket server started and `plain`/`plain_duplicate` passed before any failure. Real assertion failures at the contract lines: [editor_ingress_test.go:87](../../../cmd/arclet/editor_ingress_test.go#L87) in `tokened_winner` (no marker — baseline handler), :73 in `repeated_header` and `malformed_header` (got 202, want 400 — both invalid headers admitted). The parent-level :97 failure (durable admissions) is the consequence of those two admitted requests inflating the submission count beyond 3, not an independent oracle. Scope: 1 test, 9 subtests — 3 failed subtests + 1 derived parent assertion; the other 6 subtests passed (old behavior already correct for plain/duplicate/conflict/command controls). Durable count increased, as the checkpoint records.
- **GREEN `010epp`** (exit 0): the same fixture passes 1 test / 9 subtests, no skips — every RED assertion now holds: both invalid headers are 400 pre-admission, the winner carries `editorAccepted:true`, duplicates of plain and tokened winners carry none.
- **FULL `B0Kww8`** (exit 0): 132 test passes, 267 subtest passes, 4 expected skips (three fixture entrypoints and opt-in S2 memory), 27 smoke checks, `No vulnerabilities found.` Versus the args-full full gate (131/258/4/27): exactly +1 test and +9 subtests — the new fixture — nothing else moved.

## 7. Source findings versus unrun checks

Every §5 row is a static source finding; §6 counts are read from the frozen receipts. I executed nothing: the concurrent interleavings (two simultaneous tokened POSTs on one pair), the timer-vs-promotion expiry race, and the lost-HTTP-ACK path are verified **by reading** (mutex serialization, identity-checked discard, deadline recheck, deferred cleanup) and **by the receipts' behavior**, not by my own runs. The engine-side lost-COMMIT proof remains the admission slice's separate socket fixture, as briefed; this slice adds no engine evidence.

## 8. Unrun gates (explicitly open)

1. Runtime race/expiry/lost-ACK behavior on the real socket route beyond what the fixture asserts.
2. Engine lost-COMMIT acknowledgment — covered by the admission slice's own receipt, deliberately separate.
3. Holder confirmation, exact live-origin binding, declaration/spawn/start rechecks and outbound invocation counting — future C2 slices; no authority exists here to gate.
4. gofmt/compile/vet — not run by this review; the receipts record the runner's `gofmt -l` fixture check and the compiling GREEN/FULL gates.
5. Native platform, real editor/hosted workflows, SR-03, release — all outside this review and its receipts.

**GO for the exact pinned source**: `main.go` `e1e27c7f89b7a693bf5301909eaead001874526994ccad8e6181e539d2b16c00`, `editor_ingress.go` `28bd3773a19cde5c833e7f05d5f2a96591e1bd080a353fd52a0ed859313641b5`, `editor_ingress_test.go` `766537a169bf7ecfd424920af94ac183d3a4edb26e8c7dfcc1a483fc6f37af5d`, bound to receipts `Ot8eLa` / `010epp` / `B0Kww8` above. Any byte elsewhere moves the review out of scope.

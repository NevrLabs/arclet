# B3 ACP custody — independent source and receipt review

**Request:** `arclet-b3-acp-editor-review-20261122-v1` · **Reviewer:** GLM Flash (independent, different family from builder) · **Date:** 2026-11-22 · **Mode:** static trace only. No builds, test reruns, exploits, live Hermes/Terminus/T3 probes, `~/.hermes` reads, secrets, network, delegation, git mutations, PR actions, deployment, or publication were performed. Sole write: this file.

## Verdict

**GO — exact-source, scoped to the wired B3 ACP custody slice only.** The frozen working-tree bytes below implement G6 v2 §2.1–3's offer, request pairing, and holder poll as specified, fail closed on every malformed/ambiguous input case traced, and are byte-bound to the three receipts. Capability advertisement, gateway revoke, engine consumer, and editor dispatch remain unwired — confirmed absent in source and **not approved** by this review.

## Exact source under review (frozen, unstaged)

`/home/rpw/work/arclet-integration2`, `integration/w2` at `15e22fc4d9609915c95c70a3de32c794dc99c471` plus unstaged changes; verified `git status` shows the frozen unstaged state and no `acp-editor-review.md` prior to this write.

| File | SHA-256 | Status |
|---|---|---|
| `cmd/arclet/acp.go` | `fb52fa1789381c37ccd8ac9097c434901f699c9bf8ca6aa6e898dad9af2292d4` | matches GREEN and FULL pins; RED pin `16ace0203e3b…` (delta member) |
| `cmd/arclet/main.go` | `718cf3ffbf451d5e733bdae1fe739431e0e55ed0315dfd5972bc1283617f38c9` | matches GREEN and FULL pins; RED pin `94fcaa8c597b…` (delta member) |
| `cmd/arclet/acp_editor_test.go` | `8f2da0363bbe8851fa19650a4f672dec7fdcb69c3acc92d9bd72d0a5d00d4edb` | matches RED, GREEN, FULL pins (unchanged across the slice) |
| `docs/spikes/2026-11-22-b3/run-acp-editor.sh` | `0bba2c12cf186931aad68f521c744d20b73fb26a49ca1adb263e9efe241e8318` | matches RED and GREEN pins; absent from FULL pin set (focused-only input) |

Read with them for interface grounding only (holder-lane-owned, byte-frozen across this delta — pins identical in all four receipts; already covered by `editor-holder-review.md`): `cmd/arclet/editor_ingress.go`, plus design docs AGENTS.md, the B3 ACP custody paragraph (`docs/plans/delivery-checkpoint.md:93`), G6 v2 §§1–5, G6 v3 C2.

## Receipt binding — all verified mechanically

Log SHA-256 and parsed pin maps (regex `^[0-9a-f]{64}  <path>$`, count 73/73/73; holder 72):

| Receipt | Workspace | Log SHA-256 | Pins | Normalized manifest | Result |
|---|---|---|---|---|---|
| RED `acp-editor-red.log` | `a2SZ51` | `e049c6bfbadaf946d4a72e893a32ed2ebafd98894237a6459bbd4024649131a3` | 73 | `29b713caebd9d57b3a3d7b58868478c224a6fe8cd931e4580cef3db78c2b59f2` | exact match |
| GREEN `acp-editor-green.log` | `UcfD4G` | `08684dfdc747d41ecbaaa3475dfe10dbf161dff3382347fb7a56e9b404e97f1a` | 73 | `5e69d8d983a55b860dd1ad022b42f5961c0a991ed4c2c960f548aa719de619a2` | exact match |
| FULL `acp-editor-full.log` | `mfvIRa` | `149e25ec5cabe7e9450487d3a40b96aaf8936ff672af503635cd50e875cea31d` | 73 | `254632584bd781f9271dfa71797fa54398dba09733131a99bce123c59255dad0` | exact match |
| holder-full `editor-holder-full.log` | `CG7b7a` | `327ab7163a38ca708772a66cfb7882a75f486b07d8948406d29f55c8221d48e1` | 72 | `5043992d80d77cb4a883012f50cf79bd9550279773d547af755d622ff9688bcc` | exact match |

Normalization: repo-relative paths sorted by path, `hash␠␠path LF`, with the absolute staged runner `/Users/rpw/work/arclet-gate.<workspace>/gate.sh` remapped by digest to `docs/spikes/2026-11-19-local-preview/run-fixture.sh` — the staged `gate.sh` pin digest equals `2314942ba07b4e62d56c7196f714a0127ace1100ea41f5bf8298da46813514cc` (run-fixture.sh, hashed directly) in all four receipts. The repo-relative `scripts/gate.sh` pin is a distinct shared input, unchanged across lanes.

**Delta accounting, path by path:**

- RED→GREEN: exactly `cmd/arclet/acp.go` and `cmd/arclet/main.go` (pins above), plus the staged-runner workspace token `a2SZ51`→`UcfD4G` at the same digest. No other pin differs.
- GREEN→FULL: staged-runner token `UcfD4G`→`mfvIRa` (full-gate workspace), focused runner pin absent from the composed set, and smoke-SQL input `docs/spikes/2026-11-21-doctor/populated-v4.sql` (`f7238b322b4a…`) added. Production inputs unchanged GREEN→FULL.
- RED vs holder-full: 70 shared paths, **zero** hash differences — RED's production preimages match the holder-full pins exactly. RED-only: its staged runner token, the new fixture, the new runner. Holder-only: its runner token and `populated-v4.sql`.

**Exact-inverse disclosure (chain instead of byte reconstruction):** RED's `acp.go`/`main.go` preimage bytes were not reconstructed by in-memory reversal; they are bound by pin only. Chain: (1) RED pins for all 70 production paths are hash-identical to holder-full's, whose delta (`main.go` + `editor_ingress.go`) was separately reviewed; (2) the RED→GREEN pin delta confines every production byte change to the two named files; (3) the GREEN log's own staged-input self-hash prints `fb52fa17…`/`718cf3ff…`, equal to the current worktree, which also matches GREEN/FULL pins. One first-assembly reconstruction was judged not practical within this review's no-variant budget; disclosed per brief.

**Outcome counts, read from each receipt only:**

- RED: `exit=1`; `TestACPEditorCustody` fails with exactly the six eligible subtests (`exact`, `loaded`, `not_accepted`, `lost_ack`, `stop_before_ack`, `stop_during_poll`); failure lines are the contract assertions (`acp_editor_test.go:107` pairing token, `:145` ordinary GET instead of editor poll, `:159` events mismatch, `:175` text continuation) — no setup fatal precedes them; ineligible cases (`foreign`, `duplicate`, `offerless`) and all 13 existing selector tests passed: 13 top + 26 subtest passes, 0 skips.
- GREEN: `exit=0`; 14 tests, 32 subtests, 0 skips. Selector audit: `-run '^Test(ACP|Editor(Admission|Holder)HTTP)'` matches exactly 14 package tests including the new custody test and both holder-lane ingress tests.
- FULL: `exit=0`; 134 top / 286 subtests / 4 skips / 27 smoke PASS lines, `TestACPEditorCustody` passing, no vulnerabilities reported.
- Delta vs holder-full (133/277/4/27): exactly **+1 test / +9 subtests**; skips and smokes unchanged.

## Contract conformance (static trace, all verified)

- **Offer exactness and compatibility** — `editorOffer` (`acp.go:280-303`): exactly one `{"type":"acp","name":"t3-code","serverId":"t3-code"}` entry with exactly three fields; foreign names/IDs, duplicate offers, non-array or malformed `mcpServers`, extra fields, and JSON duplicate-key variants all fail closed; other transports are skipped without retaining config. Non-offered sessions keep the pre-existing text-only path (`loading=false`).
- **Open-response successful-write gating** — `session/new` and `session/load` set `loading` for offered loads; `acpStreams.Write` clears it only after a full, error-free response write (`acp.go:213-231`); short write or error stops the connection first. `reserveTurn` refuses prompts while loading (`acp.go:744-746`), so a token can never precede the write acknowledgment; an unresolved load's captured request blocks any later token (`state.request != ""`, `:741-743`).
- **Connection/session/request scope** — one pilot per connection; the token is minted in `editorPollContext` (`acp.go:585-599`) only for the exact `state.request == request` reservation of an offered, non-stopped, live session, and lives only in prompt-local variables and the gateway's in-memory map. Gateway joins `(session, request)` with SHA-256 token match under one lock (`editor_ingress.go:67-76`).
- **Per-turn token and deadline** — fresh 128-bit `crypto/rand` per prompt, 32 lowercase hex; generation failure grants no token. `editorAdmissionWindow` = 30 s from token mint, which precedes the admission POST (ACP-side cutoff starts no later than the gateway's, whose `deadline` is captured as the first handler statement, `main.go:488`, before any decode/DB work). Polls share the remaining window — no per-step timeouts.
- **Exact validated admission ACK before polling** — `prompt()` requires `admitErr == nil && accepted.Request == request && accepted.State == "accepted"` on an exact-202 exchange, then `string(accepted.EditorAccepted) != "true"` drops the token (`acp.go:549-561`). Gateway grants `editorAccepted` only when the handler's own entry is staged, `SubmitTurnOnce` reports the insert winner, the request context is still live, and `committed()` re-verifies entry identity/deadline/root under the lock (`main.go:524-540`); duplicates and conflicts never get the marker, and a failed response encode discards the entry.
- **No repost, redirect, or secret output** — `CheckRedirect → http.ErrUseLastResponse` (`acp.go:71-72`); the token travels only in `Arclet-Editor-Token` (exactly one, 32 hex, cardinality-checked before durable work, `editor_ingress.go:31-40`), never in URLs, bodies, ACP frames, or logs (test asserts the pair never appears in output); lost ACK retains the recovery ID with "do not resend" and never resubmits.
- **Same cursor and terminal/non-token fallback** — POST and GET share one `liveCursor`; `endpoint` carries `attempt` + rune-count `offset`; the token is dropped permanently on any failed/terminal/foreign holder poll and the loop first rechecks Stop, then falls back to ordinary `pollLive` GET on the same ID (`acp.go:654-712`). GET `/live` remains non-consuming even with stray headers; unauthorized POST returns uniform 404 before any snapshot query.
- **Stop order and in-flight cancellation** — `markStop` captures the exact target at stream ingress; `startStop` waits for `posted` (admission POST returned) before `cancelTurn`, never tokenizes cancel, and disables the poll via `stopEditor` first; `stream` checks `stopResult` before the editor branch each iteration; `reserveTurn` honors a `stopAt` recorded for a not-yet-reserved prompt (`acp.go:755-757`), suppressing the editor path entirely. Fixture proves both Stop-before-ACK (`admit,cancel`) and Stop-during-poll (`admit,poll,cancel`) with client-cancelled poll release.
- **EOF and scope limits** — EOF/shutdown ends the local wait without durable Cancel and without any revoke call (route absent by design); gateway-side entries age out at their staged deadline (256-entry cap). ACP frames stay ≤128 KiB in both directions; admission body cap 131,072 bytes with unknown-field and trailing-JSON rejection; holder POST requires empty body, exact query key set, and matched cursor.

## Findings

None blocking. Minor, non-contract observations:

1. **Minor — duplicate `editorAccepted` response key.** ACP decodes the field into `json.RawMessage`, so a body with a duplicated key evaluates by last occurrence and could satisfy the exact-ACK check against a hostile or broken gateway. The production gateway emits the field exactly once (single struct encode), and a falsely kept token alone conveys nothing — the gateway re-matches the token per poll. Acceptable for this slice; if the relay later treats the ACK as stronger evidence, hash-canonicalize or reject duplicate keys at the client seam.
2. **Minor — coverage note on unresolved loads.** "An unresolved load cannot be upgraded" holds structurally (`reserveTurn` refuses; captured request blocks tokens), but the custody fixture's `loaded` case uses an empty history page, so no fixture case directly pairs a pending-turn load with the token path. Existing `TestACPLoadUnresolvedBlocksPrompt` plus the gate cover refusal. Recommend folding the pair into the O3 oracle rather than mutating this frozen receipt.
3. **Informational — dangling editor timer on non-terminal failures.** On lost-ACK/unconfirmed-result paths the session keeps `state.stopEditor` armed until the 30 s window elapses naturally. Self-expiring, no leak, no authority; noted for hygiene only.

## Evidence limits

- **Compiled-not-run in the focused receipts:** the selector omits `TestLiveCursorDoesNotReplayRetriedAttempt` (`acp_test.go`, same area) and all non-ACP package tests (backup, doctor, hardening, main, review, skill, tui, version). The composed FULL receipt covers them on byte-identical production pins (`acp.go`/`main.go` unchanged GREEN→FULL), exit 0.
- **Unrun gates, not cleared here:** G1 (SDK/wire over pipes), G2 endpoint reachability, G3 tradeoffs, O1–O8 beyond the six synthetic custody cases, F1–F4 on the packaged candidate, real editor/hosted workflow acceptance, and any engine-consumer or dispatch work. G6 v3 C4's O3 run on the B3 composition and the C5/ADR-0002 Stop-ordering fixtures remain separate obligations.
- **Deliberately unwired, explicitly not approved:** initialize capability advertisement (`acp.go:259-266` advertises load+list only), `/editor/revoke` and `/editor/result` routes (absent from the mux), engine consumer (`internal/**` pins unchanged across the delta), editor dispatch (no MCP frames in `acp.go`).
- **4 FULL skips** are pre-existing (identical count in holder-full); not introduced or masked by this slice.

## Final pin freeze

Review verdict binds to, and only to, these bytes: worktree `15e22fc4d9609915c95c70a3de32c794dc99c471` + unstaged files hashed above (`acp.go` `fb52fa17…`, `main.go` `718cf3ff…`, `acp_editor_test.go` `8f2da036…`, runner `0bba2c12…`); receipts RED `a2SZ51`/`e049c6bf…`/manifest `29b713ca…`, GREEN `UcfD4G`/`08684dfd…`/`5e69d8d9…`, FULL `mfvIRa`/`149e25ec…`/`25463258…`, holder-full `CG7b7a`/`327ab716…`/`5043992d…`; runner remap digest `2314942ba07b4e62d56c7196f714a0127ace1100ea41f5bf8298da46813514cc` = `docs/spikes/2026-11-19-local-preview/run-fixture.sh`; smoke-SQL input `populated-v4.sql` `f7238b32…`. Any byte change to these inputs voids this verdict and requires a fresh review.

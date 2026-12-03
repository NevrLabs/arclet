# Secret and PII redaction at egress (W2-C · SR-10)

**Design only, not run.** Basis: Arclet `fb279df` (`origin/main` at assignment, tag `v0.14.0`), read from a clean worktree at that commit; every `path:line` below is from those bytes. Supersedes `redaction-layer-design.md` (basis `c2d9f21`) as the build basis and carries its review's amendments M1 and m1–m4 (`docs/plans/redaction-layer-design-review.md:100–106`). **Not verified:** the brief's "gap G11" label — no feature map containing `G11` exists at `fb279df` or on `e07f90a`; the in-repo anchor is backlog row SR-10 (`docs/plans/backlog.md:72`).

**Landed during this run:** `feat/session-workspace` merged as PR #37, so `origin/main` moved from `fb279df` to `e07f90a`. Anchors below stay on `fb279df` as briefed. Checked against `e07f90a`: all 103 cited ranges exist there verbatim — 24 of the 34 cited files at the same lines, the other ten shifted only (`tools.go` +33, `workspace_undo.go` +31, `engine.go` +7…+14, `run.go` 0…+9, `conversation.go` 0…+3, `acp.go` −1…+19, `main.go` −8…0, `run_tests.go` +8, `shell.go` +5, `workspace_write_recovery_test.go` −1). Re-derive every range from `e07f90a` or later before the fixture freeze; that branch also edits `submitTx`.

## 1. Problem, with evidence
A credential that enters Arclet today is stored and echoed unchanged. The only content detector is the write-tool card filter (`internal/engine/workspace_undo.go:611–618`); the only secret-path guard refuses the install key file (`internal/tools/tools.go:178–180`); the search design states "no automatic secret redaction" (`docs/plans/session-search-design.md:29`); the security review's "never reaches a result or transcript" control covers Arclet's own provider token only (`docs/plans/security-review-2c1bd3e.md:32`). "Covered by" names the slice (§7) that closes the row; "inherits" needs no edit because the stored bytes are already protected.

| # | Egress | Raw path on `fb279df` | Covered by |
|---|---|---|---|
| 1 | Model request | prompt, checkpoint messages and history assembled at `internal/engine/conversation.go:1145–1161` and `internal/engine/conversation.go:1303–1336`; opened at `internal/engine/run.go:1628`; body marshalled at `internal/openai/client.go:199–218` | 2, 3, 4 |
| 2 | Tool result → `task.result`, parent `signal_value` → model | returns at `internal/engine/run.go:819` (direct, unbounded) and `internal/engine/run.go:828` (every `read_file`, `search`, `web_fetch`, MCP and recall result from `tool.Run`, `internal/engine/run.go:790`), `internal/engine/shell.go:149`, `internal/engine/run_tests.go:243`, `internal/engine/run.go:1070` (editor); tool errors become results verbatim (`internal/engine/run.go:813–817`); all reach `finishAttempt` (`internal/engine/engine.go:1225`) then `finishDone` (`internal/engine/engine.go:1136–1141`) | 2 |
| 3 | Transcript rows | prompt and inbox entry `internal/engine/engine.go:379–386`; answer, outbox and delivery receipt `internal/engine/run.go:1810–1828`; live text `internal/engine/run.go:1693`; aborted entry `internal/engine/engine.go:801–809`; summary `internal/engine/run.go:1576–1579` | 3, 2, 4; live and answer text: 5 |
| 4 | History replay into the model | `historyPairs` (`internal/engine/conversation.go:788–820`, native rows and imported archive) → `messages()` (`internal/engine/conversation.go:726–732`) at `internal/engine/conversation.go:1327–1334`; compaction quote (`internal/engine/conversation.go:938–960`, sent from `internal/engine/run.go:1516`); wake reply (`internal/engine/conversation.go:1190–1201`) | 4 |
| 5 | ACP client | replay `cmd/arclet/acp.go:868–927`; live `cmd/arclet/acp.go:1427–1444`; summary `cmd/arclet/acp.go:813–817`; card diffs `cmd/arclet/toolcards.go:113–117` | inherits |
| 6 | Gateway JSON → CLI, TUI, ACP | `cmd/arclet/main.go:1504–1536`, `cmd/arclet/main.go:1574–1683`, `cmd/arclet/main.go:1779–1885`, after SQL clips at `cmd/arclet/main.go:1469`, `cmd/arclet/main.go:1499–1501`, `cmd/arclet/main.go:1627`; `show` (`cmd/arclet/main.go:317–326`); `cmd/arclet/tui.go:496–502` | inherits |
| 7 | `session_search` | headline and match text computed in SQL (`internal/engine/search.go:38–70`); owner CLI (`cmd/arclet/search.go:80–92`); model recall tool (`internal/tools/session_recall.go:35–52`) | recall via row 2; CLI keeps pre-layer rows raw |
| 8 | Memory | `/remember` note (`internal/engine/conversation.go:70–92`) becomes a prompt prefix (`internal/engine/conversation.go:1118–1124`); standing-memory write (`internal/engine/memory.go:155–161`); block sent in every request (`internal/engine/conversation.go:1133–1135`) | 3, 4 |
| 9 | Child-session report | parent prompt built from the child reply (`internal/engine/session_children.go:61–86`) | 3 |
| 10 | Messaging outbox | committed at `internal/engine/run.go:1813–1828`; body re-read and byte-compared (`internal/engine/run.go:463`, `internal/engine/run.go:479`) | inherits |
| 11 | Logs, trace, CLI errors | labels and counts (`internal/engine/engine.go:155–159`); IDs only (`internal/engine/run.go:1291`, `internal/engine/run.go:1592`); error text (`internal/engine/session_children.go:98`, `cmd/arclet/tool_sources.go:334`, `cmd/arclet/main.go:64–66`, `cmd/arclet/acp.go:152`) | these sites print IDs and error text only; inherits |
| 12 | At rest, backups | `pg_dump` (`cmd/arclet/backup.go:328`); rows written before cutover | residual (§8.4) |

## 2. Decision
**Mask once at ingress — before the first persistence and before the first model request — so every egress inherits protected bytes.** One package, two write seams and one read projection:

- **Seam A — `internal/redact`** owns detection, replacement, limits and counts: `Protect(text)` on one decoded string unit, `ProtectValue(v)` on a decoded tool result (string values only; never keys, IDs, op keys or serialized JSON). Classes: `secret` (exact bytes of stored secrets) and `credential` (shapes).
- **Seam B — tool results.** At the head of `finishAttempt`, where an outcome is already rewritten (`internal/engine/engine.go:1225–1229`), for `kind='tool'` tasks with a `Done` outcome, before the settlement transaction opens. One funnel covers all five return sites in row 2 and any future tool. Every other `task.result` writer stores fixed engine strings (`internal/engine/engine.go:437`, `internal/engine/engine.go:451`, `internal/engine/engine.go:1102–1103`, `internal/engine/run.go:886`, `internal/engine/run.go:1026`) or the compaction summary (row 3).
- **Seam C — admission.** In `submitTx`, fresh-insert branch only, after `payload_hash` is taken over the original request (`internal/engine/engine.go:310`), so dedupe and conflict detection are byte-unchanged: the turn prompt and text parts via the `media` rebuild (`internal/engine/engine.go:353–377`), the `memory` JSON-string input, and the child-report `reply` before its envelope is built (`internal/engine/session_children.go:61–76`).
- **Seam D — stored history.** Project a copy right after each `historyPairs` call (`internal/engine/conversation.go:1264`, `internal/engine/run.go:1388`), for both summaries (`internal/engine/conversation.go:1310`, `internal/engine/run.go:1516`) and for the wake reply (`internal/engine/conversation.go:1191`). Budget, selection and wire bytes use the projected copy; only `coverageOf` (`internal/engine/conversation.go:761–773`) and the `ReadCompactedHistory` check (`internal/engine/conversation.go:898–899`) hash the stored copy, so A6 coverage receipts still verify. This also covers pre-layer rows and imported Hermes history, and lets a later detector upgrade act retroactively.
- **Reuse.** `toolCardCredential` moves into `internal/redact`; `toolCardSafeText` and `toolCardSafePath` (`internal/engine/workspace_undo.go:615–638`) call it. Cards keep their suppress-both-sides rule (`internal/engine/workspace_undo.go:605`): one detector, two policies.

The brief's axes:
- **Mask or refuse.** Mask conversation text and keep the rest of the unit. Refuse — withhold the whole unit with a fixed `redaction_unavailable` — only when masking is not safe. Never rewrite effect bytes. Never mask an operator approval review (`cmd/arclet/acp.go:1754–1767`): the operator must approve exact bytes.
- **Pipeline position.** Mask before persistence: no raw transcript, no second copy to protect. Raw bytes remain only where they must execute or verify — intent args, write content, undo pre-images, approval operations, `payload_hash`, pending readbacks.
- **What the model sees.** `[REDACTED:secret]` or `[REDACTED:credential]` in place of the match; everything else in the unit is intact. Deterministic, no keyed tag (prior review m1).
- **Effect guard.** The model cannot reproduce masked bytes. A model tool call whose arguments contain the marker is refused before intent (`internal/engine/run.go:675`, fixed reply `redaction_placeholder`), so a whole-file rewrite can never replace a real secret with a marker. An `edit_file` anchored on a masked line fails closed as `old_string` not found. Cost: editing text that literally contains `[REDACTED:` is refused.
- **False positives.** Exact values of 8 bytes or more always match. Shape classes are the existing list (`internal/engine/workspace_undo.go:613`) plus Google `AIza…`, Stripe `s[kr]_live_`, GitLab `glpat-`, JWT `eyJ….eyJ….…` and Slack/Discord webhook URLs, tightened where it over-matches prose and code: `bearer` and bare assignment values need at least 16 chars of `[A-Za-z0-9_+/=.-]` with a digit and a letter, or a quoted literal of 8 chars or more. `null`, `""`, `$VAR`, `process.env.X` and calls never match. An unterminated private-key block masks to the end of the unit. Example keys in documentation are masked too.
- **Performance bound.** One unit is at most 64 KiB of decoded UTF-8. Per turn: 16 KiB prompt, 32 results × 64 KiB (`internal/engine/conversation.go:36–38`), plus at most the context budget of history per model request. Structural limits gate; latency is measured (`tr("redact-us")`), not gated (prior review m2). Exact matching is a plain loop over the inventory — `ponytail:` switch to one multi-pattern pass only if the trace shows it.
- **Exact-value inventory.** A bounded reader beside `readRecord` (`internal/secrets/store.go:304–310`): at most 128 rows of at most 4 KiB (`internal/secrets/store.go:27–30`), unsealed in-process with the install key the gateway already reads (`cmd/arclet/main.go:888–893`). The snapshot refreshes at seam entry when older than 2 s (one indexed SELECT). Plaintext is never logged or returned, but it sits in the gateway heap between refreshes — the SR-06 trusted-tier caveat (`docs/plans/security-review-2c1bd3e.md:18`).
- **Operator override.** `ARCLET_REDACT_OFF=secret,credential`: startup only, strict parse, an unknown class refuses startup, and `arclet status` (`cmd/arclet/doctor.go:256–329`) prints `redaction off (…)`. No per-turn, per-session or model-reachable bypass.
- **Provider residual — decided.** Masking happens before the model request: it is built only from admitted prompts, funnel-protected results and projected history, so the provider receives placeholders. Still exposed to the provider: fragments cut by tool-side clips (`internal/sandbox/shell.go:80–98`, `internal/sandbox/run_tests.go:332–352`, `internal/tools/fetch.go:166`, `internal/tools/mcp_stdio.go:828`, `internal/engine/search.go:68–70`), deliberately split or encoded secrets, operator-authored input, replies checkpointed in turns that were in flight at cutover, and model-originated text until slice 5.

Out of scope: operator approval reviews, editor MCP frames relayed to the client without storage (`cmd/arclet/acp.go:2027–2082`), operator-authored skills, schedules and memory adoption (`internal/engine/schedule.go:239`, `internal/engine/skill.go:81`), `pg_dump` archives.

## 3. Alternatives rejected
- Mask at each read/egress (gateway history and live, ACP, CLI, TUI, search, outbox): ten-plus call sites, raw secrets stay at rest, and SQL `left()` clips before any hook could run.
- Refuse every result that contains a secret: drops the useful output around it. Refusal stays only for unsafe masking.
- Per-site protection of the direct path and the shared bound helper (earlier design): shell, `run_tests` and the editor receipt each need remembering; the funnel is structural.
- Schema marker plus legacy-only projection: a migration, and no retroactive detector upgrades; projecting every pair costs at most the context budget per request.
- HMAC-keyed placeholders: no consumer in these slices (prior review m1).
- Streaming protection now: needs carry state across deltas; after slices 2–4 no ingress secret can reach model output.
- Email, phone, NIK and NPWP in slice 1: author emails dominate repository metadata; a measured false-positive baseline comes first (prior review M1).
- Refusing the whole turn when the layer is unavailable: withholds clean sibling results; unit-level withhold is enough.

## 4. Changes
- **Schema:** none. No migration; the `context_event.disposition` CHECK is untouched (`internal/engine/migrations/0007_context_event.sql:8–9`).
- **State (in memory):** `Engine.Redact *redact.Protector`, bound by `serveGateway` after tool registration and before the listener (`cmd/arclet/main.go:871–874`). Nil is an explicit embedder and test opt-out, impossible on the shipping gateway.
- **Protocol:** model-visible fixed strings `{"error":"redaction_unavailable"}` and `{"error":"redaction_placeholder"}`; admission refusal reason `redaction_unavailable`, mapped to HTTP 503 in `inputRefusalStatus` (`cmd/arclet/main.go:606–616`) and to ACP `-32602` through `inputRPCRefusal` (`cmd/arclet/acp.go:1156–1168`); placeholders appear in prompts, results, history and ACP text; `arclet status` gains a `redaction` row; environment variable `ARCLET_REDACT_OFF`.
- **Audit:** `tr("redact", n)` plus one `log.Printf` per unit with a hit — surface, outcome and class counts, never values, offsets or lengths. A withheld result is itself durable evidence.
- **Files:** new `internal/redact/`; edit `internal/secrets/store.go`, `internal/engine/engine.go`, `internal/engine/run.go`, `internal/engine/conversation.go`, `internal/engine/session_children.go`, `internal/engine/memory.go`, `internal/engine/workspace_undo.go`, `cmd/arclet/main.go`, `cmd/arclet/acp.go`, `cmd/arclet/doctor.go`.

## 5. Fail-closed rules
1. `serveGateway` returns before any socket exists when the protector or its first inventory cannot be built.
2. An unreadable, unauthentic or oversized inventory (more than 128 rows), or a snapshot older than 2 s whose refresh failed, makes every seam withhold `redaction_unavailable`. Never raw.
3. Withhold the unit when it exceeds 64 KiB, is not valid UTF-8, contains NUL, nests deeper than 32 JSON levels, or when a masked value would equal a sibling string.
4. A stored secret shorter than 8 bytes cannot be exact-matched: `arclet status` and `doctor` report it; it is never silently ignored.
5. An unterminated private-key block masks to the end of the unit.
6. A marker that reaches an effect argument is refused (`redaction_placeholder`); a standing-memory write refuses the same way (`internal/engine/memory.go:155–161`), because approved text must equal stored text.
7. A projection failure in slice 4 refuses the turn (`redaction_unavailable`); it never falls back to stored bytes and never reads as compaction.
8. No raw fallback and no runtime bypass. An exposed credential still needs rotation.

## 6. RED-first tests
Each row must fail on `fb279df` at the named assertion, never at compile or setup; where a test needs the new constructor, the fixture brief stages that binding. Controls stay green before and after.

| # | Test (package) | Behavioural failure on `fb279df` |
|---|---|---|
| R1 | `TestToolResultSecretNeverStored` (`internal/engine`): `read_file` over a file holding a non-shape stored secret and a `ghp_…` value, scripted `toolModel` as in `internal/engine/workspace_write_recovery_test.go:225–232` | `FAIL: secret persisted in task.result` — raw bytes in `task.result` and in the parent `signal_value` |
| R2 | `TestProviderRequestHasPlaceholders` (`internal/engine`): capture the follow-up request after R1's child settles | `FAIL: secret reached model request` |
| R3 | `TestPromptSecretMaskedAtAdmission` (`internal/engine`): `SubmitTurn` with the secret in the prompt | `FAIL: secret persisted in task.input` — inbox entry and model request are raw too |
| R4 | `TestMemoryNoteAndChildReportMasked` (`internal/engine`): a `/remember` note and a child report carrying the secret | `FAIL: secret persisted in memory input`; `FAIL: secret reached parent prompt` |
| R5 | `TestRedactionUnavailableWithholds` (`internal/engine`): corrupt the sealed row, then repeat R1 | `FAIL: raw result served while redaction unavailable` |
| R6 | `TestPlaceholderInToolArgsRefused` (`internal/engine`): the scripted model calls `write_file` with the marker in `content` | `FAIL: marker reached write intent` |
| R7 | `TestLegacyHistoryProjectedIntoModelRequest` (`internal/engine`): a stored native row and an imported archive row hold the secret; submit a new turn | `FAIL: legacy secret reached model request` |
| R8 | `TestCompactionSummaryMasked` (`internal/engine`): the scripted provider returns a summary containing an `sk-…` value | `FAIL: secret persisted in summary` |
| R9 | `TestGatewayBindsRedaction` (`cmd/arclet`): start `serve` (`cmd/arclet/main.go:796`), then POST a prompt containing the secret | `FAIL: gateway served a prompt without redaction` |
| R10 | `TestRedactionStatusAndOverride` (`cmd/arclet`): `ARCLET_REDACT_OFF=credential`, then `arclet status` | `FAIL: status lacks redaction row` |
| C1 | Controls, green on `fb279df`: `TestToolCardDiff` (`internal/engine/workspace_write_recovery_test.go:205–254`); `intent.args` byte-identical to the model's arguments; `token = load(x)` and `"password": null` not masked; approval review text unchanged | — |

Detector tables live in `internal/redact/redact_test.go` (new package, so no `fb279df` RED).

## 7. Slice plan
| Slice | Scope | Files | RED |
|---|---|---|---|
| 1 | Detectors (moved list, additions, tightenings), `Protect`, counts, inventory reader | new `internal/redact/`, `internal/secrets/store.go`, `internal/engine/workspace_undo.go` (import swap only) | unit tables; C1 stays green |
| 2 | Seam B, gateway binding, effect guard, status row, audit | `internal/engine/engine.go`, `internal/engine/run.go`, `cmd/arclet/main.go`, `cmd/arclet/doctor.go` | R1, R2, R5, R6, R9, R10 |
| 3 | Seam C and the refusal mapping | `internal/engine/engine.go`, `internal/engine/session_children.go`, `cmd/arclet/main.go`, `cmd/arclet/acp.go` | R3, R4 |
| 4 | Seam D and the standing-memory refusal | `internal/engine/conversation.go`, `internal/engine/run.go`, `internal/engine/memory.go` | R7, R8 |
| 5 | Model output: line-framed live text with private-key carry, answer text, tool-call arguments refused | `internal/engine/run.go`, `internal/engine/conversation.go` | new REDs |
| 6 | PII classes — `+62` phone, email, then NIK, NPWP, card — per the rules in `docs/plans/redaction-layer-design.md:35–36`, behind a measured false-positive gate and per-class `ARCLET_REDACT_OFF` | `internal/redact/`, `cmd/arclet/` | new REDs |

Slices 2–4 each leave the tree shippable. Slices 5 and 6 wait on §8.6 and §8.7.

## 8. Open questions for the owner
1. **G11 mapping.** The label is not in the repo. Confirm it is backlog SR-10.
2. **Inventory failure.** Refuse startup and withhold (chosen), or keep serving keyless local models with redaction marked unavailable?
3. **Placeholders.** Plain class markers (prior review m1), or the keyed stable tags named in the SR-10 row?
4. **Pre-cutover rows.** ACP replay, CLI, TUI, `arclet search` and dumps stay raw for rows written before cutover. Commission a reviewed rewrite or retention tool, or accept with rotation?
5. **Short stored secrets.** Report them (chosen), or refuse to store a secret under 8 bytes?
6. **Model-output streaming (slice 5).** Line-framed protection adds up to one line of latency. Accept, or drop slice 5 as provider-origin risk only?
7. **PII timing (slice 6).** Are `+62` phone and NIK/NPWP required before the Terminus cutover, or is the credential class enough for v1?
8. **Operator extras.** Is an owner-only file of additional exact values needed for keys that appear in old transcripts but are not in the store?

## 9. Owner decisions v1.1 (2026-12-04): binding over §8

1. **G11 = SR-10.** G11 is the label in the owner's feature map (outside the repo); same item.
2. **Inventory failure:** refuse startup and withhold, as chosen. No keyless-local exception.
3. **Placeholders:** plain class markers `[REDACTED:secret]` / `[REDACTED:credential]`. No keyed tags.
4. **Pre-cutover rows:** accepted with rotation. Seam D already protects everything sent to the model; no rewrite or retention tool. Document the residual in the release notes (operators rotate any credential known to sit in old transcripts).
5. **Short stored secrets:** report, as chosen.
6. **Slice 5 (model-output streaming): deferred.** After slices 2–4 no ingress secret reaches the model, so model output is a provider-origin risk only. Reopen if a measured leak appears.
7. **Slice 6 (PII): deferred past the Terminus cutover.** The credential class is v1.
8. **Operator extras file: no.** Old keys belong in the secret store, or get rotated.

Build scope = slices 1–4. Re-derive every range from current `origin/main` (≥ `e07f90a`, which edits `submitTx`) before the fixture freeze.

## 10. Owner decision v1.2 (2026-12-04): scope cut to the model egress. Binding over §§2–7 and §9

The GPT review (`docs/spikes/2026-12-04-redaction/design-review.md`, HOLD, simplicity C) found 3 blockers and 5 majors. Every one of them sits in the ingress-masking seams B/C/D: payload-hash identity, A6 coverage hashes, the budget gate measured before masking, child-report envelopes, legacy notes and standing memory read outside `historyPairs`, `text_file` parts, MCP declarations, and fresh ACP titles. Each fix adds a seam, so the design is cut instead of patched.

- **Threat model v1.** The party to protect against is the **model provider** (third-party egress). ACP/T3, CLI, TUI, logs, the database and backups are the same OS user on the same host: the trusted tier (SR-06). They are out of scope for v1. Stored rows stay raw, as before.
- **One masking seam: the model request.** Every provider call goes through `Model.Open(ctx, input)` at exactly two sites (`internal/engine/run.go:1431` compaction summary, `run.go:1637` `streamModel`, on `e07f90a`). Wrap the opener once, so both sites get it. The wrapper decodes the request, masks every model-visible string, re-encodes, and only then opens. Model-visible strings are message text and `text`/`text_file` parts (notes, standing memory, history, tool results, child reports and summaries are all inside messages by then), and tool declaration `description` fields. It never renames keys or enum values, and never touches image bytes. This closes B2 (all model-bound inputs), B3 (nothing raw is measured "before" protection, because protection happens at the wire), M1 (admission bytes and `payload_hash` untouched), M2 (A6 hashes stored bytes as today), and the M3 model rows. `task.result`, `submitTx`, `historyPairs`, compaction receipts and ACP titles do not change.
- **Budget.** Masking can lengthen a request (marker longer than a match). If the masked request no longer fits, `Open` returns the existing `ErrContextBudget`, which both sites already handle (`run.go:1432`, `run.go:1639`). There is no new disposition and no migration.
- **One effect guard (B1).** It checks decoded tool arguments for an exact marker (`[REDACTED:secret]` / `[REDACTED:credential]`, not a prefix) in two places: (a) when the model's tool calls are turned into child tasks, and (b) at the top of `Lease.run` for `kind='tool'`, before the memory/workspace/special dispatch (`internal/engine/engine.go:1153–1159`). On a hit the result is the fixed `{"error":"redaction_placeholder"}`, with no approval, intent or effect. Already-intended work keeps its existing recovery path.
- **Detector and inventory.** One shared detector moves to `internal/redact`. The card filter keeps its broader suppression floor. Apply the review's M5 tightenings: known prefixes and lengths, sensitive-key context for generic assignments, exclusions before the generic rule, overlapping-span union and non-recursive replacement. Exact values of ≥ 8 bytes come from a bounded inventory snapshot taken per `Open` call (one query; reject before decrypting if over 128 rows or 512 KiB). The guarantee is "values present at that snapshot". If the inventory or detector is unavailable, `Open` fails with `redaction_unavailable` and nothing goes raw. The protector is bound before the gateway listens. `ponytail:` plain `strings.Index` per needle; use a multi-pattern matcher only if a trace shows it matters.
- **Cut (review m1):** `ARCLET_REDACT_OFF`, the sibling-string rule, the 2 s refresh cache, per-hit log lines (aggregate counts per request instead), and Seams B/C/D.
- **Usability (M4).** Document "edit a clean anchor; don't reconstruct a masked line". The model cannot read a masked secret back, so `.env` value edits and rotating a masked key go to the operator's editor. There is no unmask tool.
- **Residual, stated plainly:** secrets split or encoded by tools, partial matches at tool clips, secrets typed by the operator (they are masked too, if they match), and owner-local raw storage and display.
- **Deferred with a named owner:** local-surface redaction (ACP/CLI/TUI/logs/DB) as a later design if a multi-user or remote client tier appears; real messaging egress (G14) gets its own check when a real route lands.

## 11. Owner amendments v1.3 (closure review `docs/spikes/2026-12-04-redaction/closure-review.md`, HOLD → applied): binding over §10

This is the final paper round. Precision items are acceptance gates (G1–G9), not more prose. §§1–9 are **historical** except where §10/§11 cite them. The backlog SR-10 row is updated in the build PR.

- **A1 Seam position (N1).** Project the request **before** `modelContext`, at both callers: the turn path (`conversation.go:1367`) and the summary path (`run.go:1530`), on `e07f90a`. The structured-input proof, route and source-kind flags are then computed over the projected bytes by the existing code. There is no rehash of arbitrary JSON, and image parts are byte-identical, so the route is unchanged. The `messages` handed to `modelContext` are the projected messages. Legacy `kind='model'` (`run.go:1626`) projects `t.input` the same way before `streamModel`. Named-route and registry openers need no separate wrap, because projection happens before the opener is chosen.
- **A2 One projection rule (B2/B3).** Walk the decoded request:
  - Every string value under `messages` (all roles; `content` strings; `text` and `text_file` parts; `tool_calls[].function.arguments`) is masked.
  - Every string anywhere under `tools[]` whose key is `description` or `title` is masked.
  - Any string that is itself a JSON object or array (≤ 64 KiB) is decoded, projected by the same rule, and re-encoded. This one rule covers skills, standing memory, child-report and compaction envelopes, tool-result JSON and replayed arguments.
  - Object **keys** and every other structural string (names, IDs, enum/const, `type`, `required`, image URLs) are scanned, never rewritten. A match there **refuses the send** (`redaction_unavailable`). Nothing is sent unchanged and no declaration is dropped.
  - Pending args, offers, approval bytes and stored rows are never touched.
- **A3 Failure outcome.** Turn path: `Done({"error":"redaction_unavailable"})` with no new context disposition. Summary path: the typed reason `redaction_unavailable` carried under the existing `context_compaction_failed` (no successful receipt). Legacy model task: the same fixed error. Nothing is ever resent raw.
- **A4 Marker guard (B1).** The check is: either complete marker literal appears anywhere inside any decoded argument string, nested fields and keys included. It runs in two places: (a) the pending-call loop (`conversation.go:1376`) returns one fixed, call-ID-paired `{"error":"redaction_placeholder"}` result and spawns nothing; (b) the top of `Lease.run` for every `kind='tool'` (trusted direct tasks included). When (b) hits: with no intent, it gives the fixed refusal and creates no approval, intent or effect. With an existing intent (only possible from a coincidental literal), it settles as interrupted with **no** start, rename, memory apply, launch or peer call. A previously applied effect is left as is and is not re-run.
- **A5 Bounds and inventory (M5).** Projection refuses before any work if the encoded request exceeds 8 MiB, JSON nesting exceeds 32, or nested-decode total exceeds 8 MiB. The inventory is one query under a 2 s `statement_timeout`: count ≤ 128 and `sum(octet_length)` ≤ 512 KiB are checked in SQL **before** any decrypt, then a decrypt of ≤ 128 values. It runs once per projection, outside any open admission transaction. Values < 8 bytes are reported as a count only (`arclet doctor`). Deleted or rotated values absent from the snapshot are not exact-matched (documented). The card suppression floor is unchanged.
- **A6 Guarantee wording (N3, M4).** The v1 guarantee is: *the content of Arclet's model-inference requests does not carry stored secret values or credential-shaped strings.* Operators trust every destination they configure: PostgreSQL (local or remote TLS), backups, logs, ACP/CLI clients and messaging transports. Residuals: tool-side clips, split or encoded secrets, opaque images, assistant echoes of markers in local records, and a marker-free whole-file rewrite that drops a hidden line. Usability: edit around a unique clean anchor; literal-marker edits and key rotation are done by the operator. Real messaging egress stays gated on a G14 decision before any route is activated.
- **Acceptance gates (N2), all at a recording `httptest` provider (the real HTTP boundary), through production wiring (default opener and a named route):**
  - G1: a turn with a stored secret and a `ghp_` value in a `read_file` result, both in history and resumed; captured body has markers and a neutral canary survives.
  - G2: a compaction summary request is captured with markers.
  - G3: a structured image + caption + `text_file` request is accepted, the image is byte-identical, and the caption is masked.
  - G4: an MCP declaration with secret prose in `description` is masked; one with a secret-shaped property **name** refuses with zero sends.
  - G5: replayed `tool_calls.arguments` and a child-report envelope are masked.
  - G6: a corrupt inventory, an oversize request or over-deep nesting refuses with zero sends; a summary refusal gives no successful compaction receipt.
  - G7: a marker in `write_file` content, `edit_file` new_string, shell command, MCP args or memory text is refused with no approval, intent or effect, and the file is unchanged. A clean-anchor edit next to a masked line succeeds with the hidden bytes preserved.
  - G8: an existing-intent marker hit settles interrupted with no effect.
  - G9: legacy `kind='model'` input is masked.

## 12. Owner amendments v1.4 (final review `docs/spikes/2026-12-04-redaction/final-review.md`, HOLD → applied): binding over §11

**Blocker fix by simplification (E1 replaced).** §11 A2's "decode strings that are JSON and recurse" is **removed**. Arclet's own renderers put JSON after a fixed label (skill `skill.go:144`, standing memory `memory.go:77`, child reports `session_children.go:61`, text files `conversation.go:156`), so a whole-string test misses them. The replacement does not need to know any renderer:
- **Message content is plain text, everywhere.** Every string under `messages` (all roles, `content`, `text`/`text_file` parts, `tool_calls[].function.arguments`) is scanned and masked as text. JSON embedded in it is text too: masking a key *inside* that text only changes what the model reads, not request structure. There is no nested decode, so there is no carrier-size or node limit to bypass.
- **Exact values match in every serialized form Arclet produces.** For each inventory value v, the needles are v plus its JSON-string-escaped forms, applied 1, 2 and 3 times (escape(v), escape(escape(v)), …; Go `json.Marshal` escaping, including `\u003c`-style HTML escapes, quotes stripped). All needles go into one `strings.NewReplacer` (stdlib, single pass), sorted longest-first, replacing with the marker. Markers contain no JSON-special bytes, so the surrounding JSON stays valid. Shape rules accept an optional `\\` before quotes in the key/assignment arms, so `\"password\":\"…\"` matches; test arms in G1/G5.
- **`tools[]` stays structural.** Mask `description`/`title` strings; scan every other string, key and name and **refuse** on a match (no rename, no drop).
- Guarantee wording (E1 tail adopted): it covers inspectable request content, values present in the snapshot, and supported credential patterns.

**E2 adopted:** resolve the opener from the original durable route pin; raw preflight, admission identity and coverage are unchanged. Pass **one identical projected request** to both `modelContext` and `streamModel`/`readSummary` (the second `request` argument at `e07f90a:conversation.go:1367` and `run.go:1530` is the one actually sent). The legacy task passes projected input in place of `t.input`. Endpoint, model and auth headers are transport data, outside the content guarantee.

**E3 replaced (no recursion left to bound):** the protector and inventory are validated before listen. The projected request is capped at 8 MiB encoded (also applied to legacy tasks); one Replacer pass plus one RE2 (linear-time) regex pass per string; refuse `redaction_unavailable` over the cap. The inventory checks count ≤ 128 and `sum(octet_length(sealed)) + sum(octet_length(name))` ≤ 1 MiB in SQL before materializing or decrypting. The adapter budget still applies to budgeted calls.

**E4 adopted:** guard the pending-call dispatch loop (`e07f90a:conversation.go:1205`) with the call-ID-paired `addReply` before any branch, and guard all tool tasks at the top of `Lease.run`. On an existing-intent hit, allow only fenced readback and cleanup of prior work (workspace post-image verification, shell/run_tests job cleanup or `cleanup_unverified`). Keep verified prior outcomes and truthful interrupted/conflict/unconfirmed states. Never stage, rename, apply, launch or call a peer again.

**E5/E6/E7 adopted as merge conditions** on top of G1–G9:
- **Marker refusal cases:** escaped and nested marker args; trusted direct and approval-woken tasks; a clean control; a `run_tests` refusal at the common guard before suite validation.
- **G8 is split three ways:**
  - an unchanged pre-image leads to zero new effects;
  - an installed post-image is verified with zero replacements;
  - prior-job recovery cleans up (or reports `cleanup_unverified`) with zero reruns.
- **Captures through default and named text routes:** each route uses its own credential delegate; original canaries must be absent and neutral canaries present.
- **G3 split:**
  - Positive only on the attachment-capable default route: masked caption and text file, unchanged image.
  - Negative on a named structured route: zero POSTs.
- **Legacy and refusal arms:**
  - G9 runs on the legacy path only.
  - Add escaped-renderer and key arms.
  - Refusals with zero POSTs: corrupt inventory, oversize request, and projected-size/budget expansion. Each must produce the exact failed summary wake and no successful receipt.
- **The build PR must:**
  - update the SR-10 row;
  - limit its writes to request projection/wiring, the marker guard, tests and docs;
  - read back the unchanged stored request/coverage identities, pending args/offers and approval bytes;
  - make the controls reach the intended boundary, not fail at setup or auth.

## 13. Owner amendments v1.5 (§12 confirmation `docs/spikes/2026-12-04-redaction/confirm-review.md`, HOLD → applied). Binding over §12. Paper rounds end here

The remaining findings are precise and each has an exact fix, so I apply them here. From now on the implementation's RED/GREEN gates and an independent implementation review are the proof. There is no further design round.

- **F1 Message field boundary.** Mask only three things: `messages[].content` text, the text payloads of `text` and `text_file` parts, and replayed `tool_calls[].function.arguments` (rule below). Every other message key or structural string is scanned but never rewritten; a match refuses `redaction_unavailable`. That covers role, part type, call type, names, IDs and image URLs.
- **F2 Replay arguments: decode, project, re-marshal.** This replaces the review's "refuse non-canonical escapes". The arguments are already-validated JSON. Decode them, project each **string value** with the matcher, and scan keys and non-string scalars (numbers, booleans) without rewriting them; a match refuses. Then re-encode with `json.Marshal`. Non-canonical spellings (`\/`, `\u00XX`) are thereby normalized before matching, and a marker can only land inside a JSON string. Revalidate the result with the adapter's existing syntax check and 16 KiB limit before the proof and the send. If it fails, refuse `redaction_unavailable`; never send raw. Only the outgoing copy changes: stored args, pending calls and approval bytes are untouched.
- **F3 Matcher semantics.** No `strings.Replacer`. On the original text:
  1. Collect every exact-needle occurrence, including overlapping starts (`strings.Index` stepping by one byte from each hit).
  2. Collect every shape-regex span.
  3. Union the intersecting spans and emit one marker per merged span.
  4. **Output check:** if any exact needle occurs in the projected text, refuse `redaction_unavailable`. This includes needles created by a marker, e.g. a stored value `REDACTED`. Never re-replace.
  
  Shape rules accept 0, 1, 3 or 7 backslashes before a quote in key/assignment arms (escape depths 0–3).
- **F4 Coverage claim.** Exact matching covers raw text and up to three canonical Go JSON-escape passes in inspectable text, plus decoded replay arguments. Residuals:
  - non-JSON tool encodings, such as `web_fetch`'s quoted diagnostics and URL serialization;
  - clip fragments cut before projection;
  - opaque images.
- **F5 Bounds.** Keep the 8 MiB encoded-input limit and the depth limit of 32. Add three work and allocation limits, all enforced during projection: at most 256 MiB of cumulative matcher work (counting byte comparisons, regex input and the output check), at most 1 M spans, and an 8 MiB projected-output cap checked before allocation. The SQL pre-decrypt cap charges every selected column, including name and `provider_origin`. The 2 s deadline is retained.
- **F6 Merge matrix (adds to G1–G9).**
  - Turn POSTs: fresh, resumed and imported-history.
  - Summary POSTs on both opener forms, where the form is eligible.
  - Paired call IDs and neutral canaries in tool-result and replay captures.
  - A clean allowlisted `run_tests` control.
  - Shape-key tests at escape depths 0–3.
  - An overlap test (`ABCDEFGH` + `EFGHIJKLM` leaves no tail), and a marker-collision test (stored `REDACTED` refuses).
  - Zero-POST refusals for a replay-argument hit in a key or number, for an invalid argument, and for argument growth over 16 KiB.

**Build split (two PRs, one builder each, sequential):**
- **R1:** `internal/redact` (matcher, inventory snapshot, bounds) and the projection wiring at the three callers (A1/E2), with gates G1–G6, G9 and F6.
- **R2:** the marker guard (A4/E4), with gates G7 and G8.


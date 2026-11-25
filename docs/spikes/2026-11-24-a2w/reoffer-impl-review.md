# A2W-F1 Implementation Review — Re-offer pending workspace-write approval after ACP `session/load`

> STATUS: INCOMPLETE — NO VERDICT

- Reviewer: independent implementation-review sub-agent (report-only; this file is the only artifact written).
- Candidate: worktree `/home/rpw/work/arclet-integration2`, branch `integration/w2` (dirty tree = adopted baseline + candidate). Reviewing exact bytes of `cmd/arclet/acp.go` @ `173e4277…` and `internal/engine/engine.go` @ `a5e7f75e…`.
- Inputs bound by sha256 in STEP 0 below; all matched at review start.
- Method: read design + design review + fixture + runner + RED/GREEN logs, then grade the current file bytes against the 7 graded dimensions. No builds, no gates, no network. Line numbers cite current files.

## STEP 0 — Bind (all match)

| Artifact | Expected sha256 (first 16) | On-disk result |
|---|---|---|
| docs/plans/approval-reoffer-design.md | 9e01f286bfb06325 | match |
| docs/plans/approval-reoffer-design-review.md | b6ef438cefce950c | match (GO; A1/A2 fixture amendments; M2 option-ID discipline) |
| docs/spikes/2026-11-24-a2w/reoffer_test.go.in | 612559cfba727cdc | match (1,431 lines; owner gofmt-only repair at :683 — formatting-only, and the gofmt gate passed inside GREEN) |
| docs/spikes/2026-11-24-a2w/run-reoffer.sh | 185391945cbb14ca | match |
| docs/spikes/2026-11-24-a2w/reoffer-red.log | a146f7181bfe9201 | match |
| docs/spikes/2026-11-24-a2w/reoffer-green-1.log | e062c691a9093754 | match |
| cmd/arclet/acp.go | 173e42778ad323c5 (current) | match |
| internal/engine/engine.go | a5e7f75e0eb86911 (current) | match |

Branch `integration/w2` confirmed. The pre-images are gone (owner-verified sole drift vs the adopted
sweep `docs/spikes/d4-mcp-stdio/mcp-full-retry2.log` = exactly these two files); this review reasons
from the design, the adopted sweep's pin list, and the current bytes.

## Gate receipts (cited, not waited on)

- **Composed regression: COMPLETE.** `composed-write-f1.log` sha256
  `09d577a35db1583a8adc8a8a17d831d4f2340050c411593be8e6f4cb0571ba2e` ends `exit=0`; S1–S6 all PASS
  (S5: "pending survives restart; history-only load (re-offer/Allow deferred)" — the composed smoke's
  re-offer/Allow scope is deliberately deferred to this fixture).
- **Full sweep: NOT RUN.** `reoffer-full.log` absent at review time. Owner gate; listed separately in
  the verdict, never waited on. D4 MCP regression evidence rides on it.
- **RED census verified:** 1 FAIL — `reoffer_test.go:722: S5 post-load write Approval offers with
  Allow once = 0, want 1` (the fixture's :722 assertion, byte-copied to `cmd/arclet/reoffer_test.go`
  by the runner's `cmp`), plus parent FAIL, 19 SKIP ("GREEN only"), 0 PASS. Absence is an explicit
  count, not a timeout/EOF.
- **GREEN census verified:** 21 PASS (parent + S5 + all 19 orders), 0 FAIL, 0 SKIP, 42.4s.
- **GREEN ran on the reviewed bytes:** the GREEN log prints 90 sha256 pins including
  `cmd/arclet/acp.go` at `173e4277…` and `internal/engine/engine.go` at `a5e7f75e…` — exactly the
  candidate hashes bound above, plus the runner and fixture at their bind values.

## Grade 1 — Authority (PASS)

Only the same session on the same install/UID can see or answer; nothing is fabricated.

- **Disclosure gated in the engine:** `PendingApproval` computes the committed descriptor, then hides
  a foreign install as absent before any review can be disclosed — `internal/engine/engine.go:1560-1566`
  (`if _, authorized := e.approvalInstall(cp); !authorized { return nil, nil }`). A second home
  sharing the DB sees 404 indistinguishable from missing (fixture O4 `invisible` parity holds).
- **Settlement gated in the engine, under the existing locks, before receipts:** `Signal` takes the
  lease row (engine.go:1386), the exact root via the submission join (engine.go:1392-1397), and the
  task row (engine.go:1409-1410), then refuses a foreign install with `NotFound` at
  engine.go:1444-1452 — before the receipt pre-check at engine.go:1467-1481. `approvalInstall`
  (engine.go:1520-1535) requires the committed plan's scope/authority to equal the current
  registration and `plan.Post.UID == uint32(os.Geteuid())` — the design's exact predicate.
- **Same session:** the tuple comes from the load's server-side history read
  (cmd/arclet/acp.go:631-642), and every gateway exchange rides the dedicated connection opened by
  `POST /approval/open` on the exact-turn endpoints (acp.go:1323-1353). No peer-supplied ID alone
  confers anything.
- **No fabricated `admitted`/`created`:** the recovered watcher arms only after the load response is
  fully written, only for a history-only session with an unresolved request
  (acp.go:387-391 `!state.created && state.request != ""`), and `watchApproval` re-checks
  `state.created == recovered` (acp.go:1275). `recoveredApproval` is a separate honest flag
  (acp.go:1230); the `admitted` derivation for live prompts is untouched (acp.go:857). Non-workspace
  reviews grant nothing (acp.go:1218-1220).
- **No editor authority minted; no prompt readmitted:** the recovered loop runs `streamTurn` with
  `editor=nil, token=""` (acp.go:1233) and emits only `session/update` frames; a replacement prompt is
  refused with the original recovery ID (reserveTurn, acp.go:2008-2010; S5 control re-verified in the
  f1 composed log and the GREEN run).

## Grade 2 — Re-offer exactly once per pending wait per pipe (PASS)

- **Once, no replacement:** an offer is scheduled only when the view's `approvalAnswer` differs from
  `w.last`, and `w.last` is set only when the offer is actually registered (acp.go:1372-1378). With
  the pinned view, any later divergence closes the watch instead of re-offering (acp.go:1360-1364);
  after an answer or dismissal the slot stays empty (`w.retire()` at acp.go:1386, `p == nil` guard at
  1380-1383). A failed scheduling attempt retries only while nothing was ever sent — the design's
  "defer the initial send" case.
- **Original identity, no disk recompute:** `toolCallId = approval:<task>:<wait>` (acp.go:1460), the
  offer context deadline is the committed `v.Deadline` (acp.go:1458), and the title/diff are built
  from the committed projection fields (`review.ResultBytes`, `review.Diff` — acp.go:1477-1484). No
  filesystem reads anywhere in the offer path; the GET route projects committed fields only.
- **Fresh wire and option IDs:** options are `allow:`/`reject:` + `newID()` per offer
  (acp.go:1459); the workspace wire ID is a fresh `"arclet-permission:" + newID()` (acp.go:1466-1468)
  — the design-review M2-permitted arclet-side correlation key — mapped from the SDK-local ID at the
  stream boundary (beginPermissionWrite, acp.go:1539-1551; rewrite in the Write hook at
  acp.go:337-348) and mapped back only after strict matching (acp.go:1588-1592). The inert A3 branch
  keeps the SDK encoding unchanged (`p.id = p.sdkID`, acp.go:1547-1549).
- **Independent stale refusal, consume-once:** a reply must match the outstanding wire ID (acp.go:1575)
  before the option switch (acp.go:1578-1587); either failure drops the frame before any mutation, so
  stale-ID+fresh-option and fresh-ID+stale-option are refused independently (O7 GREEN PASS).
  `p.id = ""` consumes the correlation at acp.go:1593, so a replayed identical reply cannot match
  again — the duplicate valid selection POSTs exactly once (O7: `posts == 1`).
- **Replies never reach the MCP matcher:** the read loop tries the permission matcher first and drops
  any unmatched string-prefixed ID before the MCP matcher is consulted (acp.go:241-248); generic
  `$/cancel_request` remains suppressed except the scoped withdrawal (acp.go:325-327,
  permissionWithdrawal at acp.go:1553-1559). Client-initiated permission RPCs are refused
  MethodNotFound by the handler whitelist (acp.go:398-403; O7 asserts -32601).

## Grade 3 — Races (PASS)

- **First durable commit wins:** the one-signal PK with `ON CONFLICT DO NOTHING` and
  `RowsAffected != 1 → Closed` (engine.go:1494-1502) under the lease→root→task lock order; the loser
  POST maps `Closed`/`Rejected` → 409 and an identical repeat → `Duplicate` → 200, never a second win
  (O3 POST-race arms driven at the real lease lock, both winner orders GREEN).
- **Loser withdrawal, scoped, never joining blocked stdout:** `retire()` revokes reply authority
  synchronously by cancelling the offer context (acp.go:1283-1288 — every acceptor re-checks
  `permissionCurrentLocked`, which requires `editorTimeLive(p.ctx)`, acp.go:1536); the wire
  withdrawal is then sent asynchronously by the sender goroutine under strict conditions — sent,
  wire ID ≠ SDK ID, offer context expired, connection alive (acp.go:1510-1518) — so retirement
  itself does no stdout I/O and the poll loop keeps advancing while stdout is blocked (A2 arm
  `O3_B_wins_blocked_stdout` GREEN: live reads advance, zero loser POSTs, peer later observes the
  scoped envelope and dismisses the card — the A1 observation). An already-consumed offer never
  withdraws (`p.id` cleared at acp.go:1593 ⇒ withdrawal condition false).
- **Expiry:** the offer context carries the original committed deadline (acp.go:1458); a fresh load
  cannot offer past it (`clock_timestamp() < t.wake_at`, engine.go:1551); `Signal` samples the clock
  post-lock in a separate statement (engine.go:1433-1444) and refuses even before the picker runs;
  the picker still yields `approval_expired` on the tool result. O5 GREEN covers display-withdrawal,
  late-reply drop, direct POST 409, zero effects.
- **Stop wins:** `session/cancel` is captured at ingress (acp.go:256-264), `startStop` cancels the
  approval watcher and POSTs cancel for the exact already-durable request (acp.go:1057-1068), and
  engine `Cancel` clears the approval checkpoint keys and wait state under the lease-first order
  (engine.go:361-388). Late replies are dropped; direct POST is `Closed`/409; no model restart
  (O6 GREEN).
- **EOF alone is not Stop:** EOF cancels the connection context, never `markStop`; the recovered
  loop simply dies with no decision and the pending row untouched (controls in S5 and O2-dismiss).
- **Restart-after-commit gives no re-offer, no second decision:** `PendingApproval` requires
  `wait_result IS NULL AND signal_value IS NULL` (engine.go:1550), which a committed wake falsifies
  — the committed-ACK-loss restart loads history-only (O9 `commit_ACK_loss_restart` GREEN), while a
  true rollback leaves both NULL and re-offers once with fresh credentials (O9 `rollback_restart`
  GREEN). On the old pipe an unconfirmed decision reports the thought notice and keeps watching the
  original turn (acp.go:1190-1197); the reservation is cleared only on confirmed terminal readback
  (acp.go:1233-1236 retains on error; acp.go:1244-1248 clears on success). No auto-POST: the failed
  ACK arm shows exactly one POST (O9 `posts == 1`).

## Grade 4 — Policy unchanged (PASS)

- **Default-OFF writes:** with no workspace-write registration, `approvalInstall` finds
  `tool.write == nil` → unauthorized → `PendingApproval` returns nil (engine.go:1562-1564) and
  `Signal` returns `NotFound` (engine.go:1448-1451): no review disclosure, no Allow, no apply
  (O10 `default_OFF_restart` GREEN: GET 404, POST refused, pending row unchanged).
- **Allow requires complete review AND literal `ARCLET_ACP_WRITE_REVIEW=1`:** enforced at the offer
  (acp.go:1469-1472 — Allow option stripped otherwise) and again at settlement
  (engine.go:1456-1461 via `writeReviewAllows`). O10 unattested and incomplete arms GREEN: Reject
  only; a direct incomplete Allow POST is refused.
- **M2 workspace-only completeness:** the completeness gate applies only when
  `workspaceVariant` says workspace (engine.go:1525 drives the `workspace` flag used at
  engine.go:1457-1458); inert A3 decisions are untouched.
- **A3 inert encoding byte-identical in behavior:** the inert offer branch marshals the typed SDK
  request (acp.go:1485-1490), uses the SDK wire ID unchanged (acp.go:1547-1549 — no rewrite, no
  scoped withdrawal), and a recovered load never offers inert waits (acp.go:1218-1220 exits before
  any offer). O10 `inert_prompt_not_load` GREEN: prompt-time inert offer with Allow once,
  delivered; concurrent and later history loads stay silent (subtest `O10_inert_prompt_not_load`).

## Grade 5 — Regression scan on non-reoffer paths (PASS)

- **A3 approvals:** live prompt-time offers share the offer/answer machinery but the inert branch is
  behaviorally byte-identical (Grade 4); `permissionCurrentLocked` widened to
  `created || recoveredApproval` (acp.go:1533-1536) cannot unlock anything for inert sessions
  because `recoveredApproval` is never set for them. The composed f1 rerun passes S1–S4 unchanged.
- **A1 tool loop / editor:** the editor claim/relay machinery (`editorCurrent`, `mcpStep`,
  `relayEditor`, `postEditorResult`) is untouched; the recovered path never enters it
  (editor=nil/token=""), and `mcpStep` still requires an editor token, which a recovered session
  never holds.
- **A6 budget / admission:** `submit`/`submitTx`, context policy and reservation arithmetic are
  untouched; the only admission-adjacent edit is that `reserveTurn`'s refusal for a recovered
  session now carries the original recovery ID (already-shipped behavior, re-asserted by S5).
- **A10 images:** `promptParts` and structured replay are untouched.
- **D4 MCP:** `acpMCPSend`/`matchMCPReply` are untouched. The only shared surface is the read-loop
  reply routing (acp.go:241-248): permission replies match first and unmatched string-prefixed IDs
  are dropped *before* the MCP matcher — strictly tighter than the adopted baseline, where stale
  numeric permission replies fell through to `matchMCPReply` (which could not match them anyway).
  Genuine numeric MCP replies still route. MCP regression evidence is asserted by the full sweep,
  not run here (see Unrun gates).
- **Prompt/cancel/load history-only with no pending write:** loads that end with no unresolved
  request never arm recovery (acp.go:387-391 requires `state.request != ""`); terminal-history and
  inert loads stay frame-silent (GREEN `historyOnly` arms). The load transition itself
  (`loading` set at acp.go:564, cleared only by the written response at acp.go:387-388) is
  unchanged.

## Grade 6 — Concurrency safety (PASS)

- **Lock discipline:** the only nested order is replyMu → mu (reserveTurn acp.go:2000-2003; Write
  hook acp.go:364-367 then 381-393) — consistent, no cycle; `mu` is never held over I/O (the offer
  sender goroutine and all `exchange` calls run outside locks; `matchPermissionReply` holds `mu`
  for pure field checks only).
- **Goroutine lifetimes:** the offer sender ends after a buffered `p.done <- option` (size 1 — never
  blocks on abandon); even parked in a blocked-stdout `SendNotification` it holds no lock, reply
  authority is already revoked via the cancelled offer context, and connection death cancels the
  pilot context to release it. The Stop goroutine is bounded by its 10 s timeout and tracked in
  `a.cleanup` (joined by `closeConnection`). `recoverApproval` is not in `cleanup`, but it is
  bounded by the connection context: its watcher, polls and updates all fail fast once
  `a.ctx` is cancelled, and its dedicated gateway connection is closed by `defer w.close()` — no
  leak, no use-after-close (writes on the cancelled SDK connection return errors).
- **No unbounded growth:** sessions capped at 128 (acp.go:518-519, 560-563); every channel is
  size 1–2; the watch reuses one dedicated connection created once (acp.go:1327-1341) and closes it
  on retire/close (acp.go:1290-1297).
- **Stopped-task re-checks:** every acceptor path re-validates under `mu` at consumption time
  (`permissionCurrentLocked`), so Stop/EOF/expiry between display and answer cannot settle.

## Grade 7 — Simplicity (PASS)

- Blast radius is exactly the two design-named files; no schema, endpoint, dependency or broker.
  The mechanism is one recovered scope (load hook → `recoverApproval` → `watchApproval`) plus one
  engine predicate at two sites — proportionate to the design.
- The wire-ID prefix + rewrite machinery (acp.go:1466-1468, 1539-1551, 1553-1559, 1588-1594,
  337-348) is the design's own line-22 requirement (the pinned SDK restarts its numeric IDs per
  pipe, so per-pipe numeric IDs alone could collide across pipes), in the design-review M2-permitted
  form (arclet-side correlation key; option-ID content checks remain the second half of the
  discipline). Not over-built.
- No dead code found: `p.conn` serves liveness checks (acp.go:1536), `w.last` reconstructs the
  frozen answer (acp.go:1390), `pinned` drives both no-follow and the recovered error policy.
- The owner's fixture repair at reoffer_test.go.in:683 is formatting-only (inside the runner's
  `SIGTERM` stop closure) and the bound fixture hash is what GREEN consumed via the runner's `cmp`.

## Findings

**Blockers: none. Majors: none.**

- **Minor M1 (housekeeping, cmd/arclet/acp.go:384-386 and acp.go:1210-1216):** the terminal-write
  cleanup clears `stopEditor`/`editorToken` but not `stopApproval`, and `recoverApproval`'s early
  returns leave `state.stopApproval` set on a closed watcher. The dangling value is an idempotent
  cancel of an already-cancelled context and is overwritten by the next watch or rendered moot when
  the request clears — no behavior or safety impact. Tidy it whenever these lines are next touched.
- **Minor M2 (observation, internal/engine/engine.go:1532-1534):** `approvalInstall` treats
  registration presence (`tool.write != nil`) as the "enabled" proxy for the workspace-write
  variant. Correct today because registration happens only at process start with the env checked
  (main.go:414-442, outside this drift), and apply-side rechecks still guard consumption — but if
  registration ever becomes runtime-toggleable, this predicate must gain an independent enabled
  recheck. No action for adoption.

## Unrun named gates (owner-owned, separate from this verdict)

- Composed regression: **complete and passing** on the candidate tree —
  `composed-write-f1.log` sha256 `09d577a35db1583a8adc8a8a17d831d4f2340050c411593be8e6f4cb0571ba2e`,
  S1–S6 PASS, `exit=0`.
- Full sweep: **not run at review time** (`reoffer-full.log` absent). This review never waited on
  it; adoption of the candidate bytes is graded on the bound RED/GREEN plus the composed receipt
  above.

## Verdict

**GO** for adoption of the exact candidate bytes: `cmd/arclet/acp.go` @
`173e42778ad323c53943b27e70e6cfe6ba9f8636019436f24ecb2fb3643df4c7` and `internal/engine/engine.go`
@ `a5e7f75e0eb86911749cc20b0188b57d253e2bf4a5b8416d85cec64e25e01f72` on `integration/w2`.

Authority is enforced at the gateway at both disclosure and settlement before receipts
(Grade 1); the re-offer is once per pending wait per pipe with original identity, fresh wire/option
IDs, consume-once matching and independent stale refusal (Grade 2); every named race window rests
on existing durable machinery, with scoped peer-visible withdrawal that never joins blocked stdout
(Grade 3); policy and the inert A3 encoding are unchanged (Grade 4); the non-reoffer paths show no
semantic regression in the drifted bytes (Grade 5); locking, goroutine lifetimes and growth are
bounded (Grade 6); and the implementation adds nothing beyond the design's mechanism (Grade 7).
The RED/GREEN censuses match the claims exactly, and the GREEN log's printed pins prove it ran on
these bytes. Carry M1/M2 as notes; the full sweep remains an owner gate.

> STATUS: COMPLETE

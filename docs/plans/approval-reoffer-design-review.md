# Design review — approval-reoffer (A2W-F1)

Independent report-only design review of `docs/plans/approval-reoffer-design.md`
(re-offer a pending workspace-write approval after ACP `session/load`).

## Basis (pinned bytes)

| Role | Path | SHA-256 (verified at bind) |
|---|---|---|
| Review subject (design) | `docs/plans/approval-reoffer-design.md` | `9e01f286bfb063250b3ca50118173e02e7c3890cba661e9869d6ecdca6703a20` |
| Current ACP layer | `cmd/arclet/acp.go` | `d9943ed49190db16732dafb9920bb012d4ec24c87dcebaefaf77d33cce663b1e` |
| Prior design (write tools) | `docs/plans/write-tools-design.md` | `011a88bba3f7701ed7fdf9fe2890816ff9b8882eaa2bf78ac59cd5c2266b9516` |
| Prior design review | `docs/plans/write-tools-design-review.md` | `80b81c2862ff3cafd8c000bc75ff8b6e6e416e7ee016eaeb94622a4a0ebd3a17` |
| Composed receipt | `docs/spikes/2026-11-24-a2w/composed-write.log` | `e0905902448543d3e0efe8886848d83f4e6f8742be793d95cf044cf46b8da86a` |
| Composed smoke | `docs/spikes/2026-11-24-a2w/composed_write_smoke.py` | `6a4758696671b7d2ea609fb1a8e3df8991404dd1a17463c2c05b7cd9b31ffa89` |

Checkout: `/home/rpw/work/arclet-integration2`, branch `integration/w2`, dirty tree
(adopted baseline + in-flight D4 MCP candidate in `main.go`, `run.go`,
`conversation.go`, `internal/tools/mcp_stdio.go` — cited at current lines; may move).

Report-only. No builds, tests, gates, network, or secrets. One output file: this one.

> STATUS: COMPLETE

## Citation audit (mechanical)

Every bracketed `path:line` citation in the reviewed design was parsed by regex
over the pinned bytes and each anchor resolved against the current working tree:
**115 citation instances across 16 unique files. Result: 114 verified, 1 loose
anchor (corrected below); no stale anchor, no corrected line drift.**

Verified against current lines, per file (anchors → what they actually contain):

- `cmd/arclet/acp.go` (34): `newSession` sets `created` at 494 (not `admitted`);
  `prompt` derives `admitted` from the gateway reply at 828; `loadSession` sets
  `loading` at 535, refuses an open/loading session at 527–530, remembers the
  first unresolved request at 603–611 without a watcher, and only the successful
  load-response write clears `loading` (343–365); the Read loop drops stale
  methodless replies (240–242) and captures `session/cancel` at ingress
  (249–257); the Write hook serializes frames, caps them, swallows generic
  `$/cancel_request` (318–320), gates permission frames on the one outstanding
  offer (325–328) and consumes the load transition (355–365); the watcher
  requires `created` at 1186 and `permissionCurrentLocked` requires it again at
  1411; `matchPermissionReply` strictly matches the outstanding wire ID and the
  two one-shot option IDs (1426–1455); `handle` refuses client-initiated
  permission RPCs (369–374); `reserveTurn` blocks a replacement prompt on an
  unresolved request (1868–1873). All 34 anchors land on the described machinery.
- `internal/engine/engine.go` (20): `Signal` locks the session row (1385), the
  scoped admitted root (1391–1396), the exact task (1409), samples the DB clock
  in a separate statement (1432–1444), validates the committed descriptor plus
  bind and the write-variant completeness (1445–1452), returns
  `Duplicate`/`Closed`/`Rejected`/`Delivered` with the one-signal PK rule
  (1458–1506) and an atomic ready wake + `pg_notify` (1494–1501);
  `PendingApproval` (1509–1533) selects the unexpired sleeping descriptor with
  `wait_result IS NULL AND signal_value IS NULL` (the exact predicate that makes
  "no re-offer after committed-but-unacked" derivable); `Cancel` clears the
  approval checkpoint keys under the lease-first lock order (340–392).
- `cmd/arclet/main.go` (13): private 0700 euid-owned `ARCLET_HOME` (284–309);
  unix gateway client (209–219); `newID` (250–253); default-OFF write opt-in
  (414–442); approval routes (764–771); kernel peer-UID check and bind-once
  session connection (805–878, with the euid equality at 843); GET projects only
  committed display fields, no filesystem reads (936–974); POST maps
  `Closed`/`Rejected` → 409 and `Delivered`/`Duplicate` → 200 (990–1002); live
  poll cadence const (1266–1268); turn/live/history routes (713–742).
- `internal/engine/workspace_write.go` (15): plan scope carries install identity
  (69–77), overwrite requires pre-image ownership by euid (468–488, euid check
  at 476), creation stamps euid/egid (585–597); `checkedWriteReview` (356–377);
  apply fences: committed descriptor equality (736–739), `approval_expired` /
  `approval_denied` dispositions (741–747), completeness + enabled recheck
  (749–760), `workspace_stale` before intent (785–807), replay already-applied
  path (805–807, 878–881), fence insert/verify (825–859), `Renameat` + the
  `renamed` event (904–909).
- `internal/engine/run.go` (3): `committedApproval` uses only the committed
  descriptor (73–94); `publishApproval` materializes it in the sleep commit with
  TTL cap and bind (97–157); `Tool.authority` digests Scope (489–499).
- `internal/tools/tools.go` (2): workspace scope = host + root dev/ino + home
  dev/ino (65–85; the different-home negative in Order 4 is real).
- `internal/engine/migrations/0001_baseline.sql` (3): task checkpoint/wait
  columns (23–41), immutable intent (65–76), signal PK `(task_id, wait_id,
  name, bind)` (78–86, PK at 85).
- Docs: `approval-waits-design.md` 19–22 (trusted-tier carve-out "explicitly
  reauthorized by the local operator"), 42 (ACP re-offer precedent: "A fresh
  authorized stream can reoffer a still-pending descriptor with a fresh RPC
  ID"), 42–44 (G1 wire-qualification requirement); `write-tools-design.md` 17
  (variant discriminator), 44–46 (default OFF), 55 (fail closed), 76 (Order 10
  replay-after-restart: "no reoffer, same grant, one rename");
  `write-tools-design-review.md` 59 ×3 (Minor M2 variant discriminator);
  `security-review-2c1bd3e.md` 21 (SR-09 scoping before receipt lookup); ADR
  0001 337–341 (P10 attach contract — cited as the contrast, not the mechanism);
  `delivery-checkpoint.md` 515 (A2W-F1 recorded there).
- Spike receipt and smoke: log 102–105 (S3/S4 PASS), 109–116 (S5 PASS line at
  111), 85–86 (smoke/runner pins — see the one loose anchor below); smoke
  91–124 (frame drain/`receive`), 203–227 (`snapshot`/`disk`/`admission`
  observers), 229–280 (`model_calls`, `check_offer` asserting the committed
  tuple/review/diff/options), 297–301 (S5 keeps silent until SIGTERM),
  317–354 (S5 restart/load/blocked-reprompt/unchanged-rows controls),
  337–354; `a2w_write_test.go.in` 68–69 (the existing `renamed` observer the
  RED extends — it exists).

**The one loose anchor:** line 15 cites [composed-write.log:85–86] for
"Historical S5 passes". Those lines are the receipt's smoke/runner SHA-256 pins,
not S5 evidence; the claim is carried in the same sentence by
[composed-write.log:109–116] (PASS line at 111). Metadata finding M1 names the
corrected anchor; the claim itself is verified.

## Grade 1 — Authority (PASS)

The design authorizes exactly one thing: the pending workspace-write approval on
the unresolved request found by an explicit, successful `session/load` on the
operator-trusted local stdio bridge. Verified discipline on current bytes:

- **Same session:** the tuple comes from the load's server-side history read
  (first unresolved request remembered at acp.go:603–611), never from a
  peer-supplied ID alone; the gateway route re-checks the bound session per
  request (`peer.session != path session → 404`, main.go:915).
- **Same install/UID at the gateway, both layers, not ACP-only:** today
  `PendingApproval` (engine.go:1509–1533) has no install predicate and `Signal`
  (engine.go:1377–1506) checks session lineage but not install identity. The
  design adds the scope/owner-UID predicate at **both** sites — hiding a
  foreign-install wait as absent before disclosing review, and refusing under
  the existing locks before receipt lookup. That placement is correct and
  required: the ACP layer of a foreign install is exactly the adversary, so a
  read-only or ACP-only check would leave the answer path unguarded. The
  predicate's inputs exist on current bytes: plan scope carries host + root
  dev/ino + home dev/ino (tools.go:70,85; workspace_write.go:69–77), the plan
  records the writing gateway's euid (creation stamps euid at 585; overwrite
  requires pre-image ownership by euid at 476), and the plan is digest-bound
  into the descriptor via `publishApproval`/`committedApproval` (run.go:97–157,
  73–94). A second home sharing the DB yields a different scope → hidden as
  absent, and its answer is refused under lock. Inert `approval/v1` is
  explicitly untouched (variant-scoped discriminator, matching review Minor M2
  at write-tools-design-review.md:59).
- **No fabricated `admitted`/`created`:** the design forbids flipping `created`
  or minting `admitted` (design line 21) and instead arms a separate
  recovered-approval scope — honest, because the current watcher preconditions
  (`state.created` at acp.go:1186, 1411) would otherwise be lied about.
- **Breadth:** "not P10 attach, generic history authority or authority for
  inert A3 waits" — consistent with ADR 0001:337–341 (P10 attach is a different
  contract with an attempt fence) and with A3's trusted-tier carve-out
  (approval-waits-design.md:19). The design's reading — the trusted launch plus
  an explicit successful load is the operator's reauthorization — is disclosed
  in the design text itself ("A3's explicit local reauthorization via load plus
  fresh scoped gateway checks"), and A3's "never on the strength of
  `session/load` … **alone**" is satisfied because the gateway install
  predicate and committed-history-derived tuple are additional independent
  checks. Same-UID tabs are declared non-principals, matching the A3/SR-01
  trusted-tier threat model. Disclosed and coherent; no finding.

## Grade 2 — Re-offer exactly once (PASS)

- **Once per pending wait per connection:** one wire re-offer per eligible
  pending approval per ACP connection; the existing one-outstanding-permission-
  sender-per-pipe rule (acp.go:1385–1399, ponytail comment; singleton guard at
  1378/1419) and the `w.last` offer-answer guard (1264–1270) already enforce
  the shape; the design's "busy sender may defer the initial send; once
  scheduled, never a replacement on this pipe" extends the same rule to the
  recovered scope without a second sender.
- **Original identity, no disk recompute:** `toolCallId=approval:<task>:<wait>`,
  original expiry and the bounded summary/diff come from the committed
  projection (main.go:936–974 projects only committed display fields; no
  filesystem reads anywhere in the offer path). This honors the prior design's
  "never recompute a new approved pre-image from disk"
  (write-tools-design.md:22).
- **Fresh wire/option IDs:** options are arclet-minted `allow:`/`reject:` +
  `newID()` per offer (acp.go:1348; `newID` = 128-bit random, main.go:250–253),
  so cross-pipe staleness is refused by content; the wire RPC ID is
  strictly matched per pipe (acp.go:1428–1441) and consumed once (1453 clears
  `p.id`, so a replayed reply cannot match again). See Minor M2 and the
  Simplicity section on the "reserved permission-ID prefix" phrasing.
- **Independent refusal of stale pairs:** on current bytes a reply with a stale
  wire ID fails `p.id != frame["id"]` (1440) and a stale option fails the
  `p.allow`/`p.deny` switch (1443–1451); either failure drops the frame (it is
  never routed to the MCP matcher — acp.go:240 consumes it only on a strict
  match). "Even paired with a fresh counterpart" holds because both checks run
  before any state change. Order 7 exercises each half separately. ✓

## Grade 3 — Races (PASS)

- **Two pipes, first durable commit wins:** the signal PK
  `(task_id, wait_id, name, bind)` (0001_baseline.sql:85) with
  `ON CONFLICT DO NOTHING` + `RowsAffected != 1 → Closed`
  (engine.go:1485–1493) makes the first valid commit the only win, under the
  lease-lock → root → task lock order the design keeps. The loser's POST maps
  `Closed`/`Rejected` → 409 and an identical repeat → `Duplicate`
  (main.go:990–1002; engine.go:1458–1472) — exactly the design's "opposite
  decision … or current-wait `Duplicate`, neither a second win".
- **Loser withdrawal:** retirement clears reply authority first
  (`retire()` cancels the offer context at acp.go:1194–1198 before any wire
  action) and then withdraws by the specific wire ID. Today the Write hook
  suppresses **all** `$/cancel_request` (acp.go:318–320); the design's scoped
  outbound cancel for the permission request only is an additive, bounded
  un-suppression. The G1 hedge is honest and matches its definition at
  approval-waits-design.md:44: qualification against the pinned SDK envelope
  and the attested client's dismissal via the composed peer is required before
  release, and "a locally ignored reply alone does not prove UI withdrawal".
  No runtime qualification is claimed anywhere in the design (line 32 states
  none). ✓
- **Expiry:** post-lock DB clock (`clock_timestamp() < wake_at` sampled in a
  separate statement, engine.go:1432–1444) closes the wait to responses even
  before `pick` runs; the picker later yields `approval_expired`
  (workspace_write.go:741–743). Design line 28 and Order 5 state exactly this
  split, including "no offer on a fresh load" after the deadline
  (`PendingApproval` requires `clock_timestamp() < t.wake_at`,
  engine.go:1523).
- **Stop:** explicit `session/cancel` uses the existing exact-request Stop
  (captured at ingress, acp.go:249–257; `startStop` cancels the approval
  watcher at 1037–1039 and POSTs `cancel` for the exact request at
  1040–1061), and engine `Cancel` clears the approval checkpoint keys and
  active wake data under the lease-first order (engine.go:340–392, key
  removal at 368). "EOF alone is not Stop" holds: EOF retires the pipe's offer
  only (watcher comment at acp.go:1163–1164, `close()` path) and makes no
  decision.
- **Restart mid-answer:** the design's "no re-offer after committed-but-unacked"
  is derivable from existing committed state — after a committed decision,
  `signal_value` is set and `wait_result='signal'` (engine.go:1494–1499), so
  `PendingApproval`'s `wait_result IS NULL AND signal_value IS NULL`
  (engine.go:1522) returns nothing to offer. A rolled-back commit leaves both
  NULL, so a fresh authorized load re-offers the still-pending wait. The
  committed-but-unacked recovery on the write path itself (already-applied
  replay, one rename total) exists at workspace_write.go:805–807/878–881,
  matching "resume from that one decision". No second grant is possible: the
  grant is spent by the single keyed intent insert (835, immutable by
  trigger, 0001_baseline.sql:73–76). ✓

## Grade 4 — Policy unchanged (PASS)

- **Default OFF:** literal `ARCLET_WORKSPACE_WRITE=1` plus a configured
  workspace (main.go:414–417, 437–442); `enabled()` re-reads the env and is
  rechecked at prepare (workspace_write.go:598), decision (engine.go:1445–1452
  via `writeReviewAllows`), consumption (749–760, 752–755) and recovery
  (901, 912). Restarting OFF cannot grant or apply a recovered write — the
  design asserts this and the recheck sites prove it.
- **Attestation:** Allow still requires complete review **and** literal
  `ARCLET_ACP_WRITE_REVIEW=1` on the bridge's own launch, else Reject-only
  (acp.go:1354–1358 — unchanged bytes; the design keeps them).
- **M2 discriminator:** the completeness tightening remains
  `workspace-write/v1`-only (engine.go:1448–1449 gates on
  `workspaceVariant(operation)`), exactly what write-tools-design-review.md:59
  demanded, so inert A3 decision semantics stay byte-identical.
- **A3 inert encoding untouched:** the design edits nothing in the inert offer
  branch (acp.go:1371–1376) or `committedApproval`'s inert path
  (run.go:89–94); "no changes to A3's inert encoding or reply policy" is
  consistent with the blast radius (engine.go predicate is variant-scoped).

## Grade 5 — Blast radius and D4 ordering (PASS)

- **`acp.go` + `engine.go` only, and `engine.go` is genuinely required:** the
  only gateway paths that disclose approval state (`PendingApproval`) or
  settle it (`Signal`) live in engine.go; adding the predicate there is the
  minimal change that makes "another home sharing the DB cannot see **or**
  answer" true at the authoritative layer. The ACP-side work (load hook,
  recovered scope, wire correlation/retirement) stays inside acp.go's existing
  structures — the recovered watcher can reuse `watchApproval`'s dedicated
  connection (1163–1192), `POST /approval/open` + exact-turn GET/POST
  (main.go:764–771, unchanged routes), and the existing `permissionCurrent*`
  guards widened for the recovered scope (still acp.go-only).
- **No migration/endpoint/dependency:** reuses the existing checkpoint jsonb
  keys, signal PK, intent immutability (0001_baseline.sql:23–41, 65–86),
  existing routes and `newID`; no new schema, no SDK bump, no broker.
- **D4 ordering:** the in-flight D4 candidate owns `main.go`,
  `internal/engine/run.go`, `internal/engine/conversation.go` and
  `internal/tools/mcp_stdio.go`. A2W-F1's product write set (`acp.go`,
  `engine.go`) is disjoint from it, so the lanes may run concurrently under
  the disjoint-allowlist rule. The design **reads** `main.go`/`run.go` at
  current lines (13 + 3 anchors) and its proposed engine predicate compares
  against the write registration whose shape D4 does not alter — no semantic
  conflict found. Residual risk is anchor drift only: if D4 lands first, the
  implementation brief must re-pin those `main.go`/`run.go` anchors before
  building (operational note, not a design defect). Gate serialization on the
  MacBook lock is the owner's existing discipline, not a design concern.
- **Disclosure check:** the design's claim "no D4 edits" holds — no D4-owned
  file appears in its blast radius.

## Grade 6 — RED oracle and acceptance orders (PASS)

- **First RED is well-formed:** "extend composed S5 … First assertion:
  `S5 post-load write Approval offers with Allow once = 0, want 1` on baseline
  (explicit absence count, not a fixture timeout/EOF)". The named assertion is
  an explicit count; the controls the design requires first — independently
  confirming the same unexpired pending row, one model admission, unchanged
  disk, zero signals/intents — are all existing observable helpers in the
  smoke (`snapshot`/`disk`/`admission`/`model_calls`,
  composed_write_smoke.py:203–240) and the S5 controls already pass on current
  bytes (composed-write.log:111; smoke:337–354). On unchanged bytes there is
  genuinely no post-load offer (watcher requires `created`,
  acp.go:1186), so RED fails behaviorally, not structurally.
- **GREEN census is countable, not byte-only:** the design explicitly requires
  the existing `renamed` event observer to count replacements
  (workspace_write.go:904–909; the observer pattern already exists in
  a2w_write_test.go.in:68–69) instead of final bytes/inode — correct, since the
  smoke's current disk check proves change, not a count.
- **Negative coverage demanded by the brief, vs the orders:** foreign session →
  Order 4; foreign install (same UID/DB, different private home) + untrusted
  peer → Order 4 (the scope inputs make this case real, tools.go:72–85);
  expired → Order 5; replayed requestId and stale option independently →
  Order 7; two-pipe loser (both winner orders, force-raced both ways) →
  Order 3 + the RED's loser arm; restart-after-commit (true rollback vs
  committed-unacked, worker held) → Order 9. All seven named negatives are
  covered; each order names its drive and required observation, and Order 1
  adds "no duplicate frame across repeated polls".
- **Feasibility:** every cited fixture seam exists in the pinned smoke and
  template; the extension is additive (drain-count helper + loser arm), so no
  order depends on machinery the design does not name. Two fixture-brief
  amendments are listed in Findings (A1, A2); neither reopens the design.

## Grade 7 — Simplicity (PASS, one proposed cut)

The design is restrained: no new schema, endpoint, dependency or process; it
reuses the committed checkpoint, signal PK, intent, routes, poll cadence,
frame caps, one-sender rule and Stop plumbing that already exist. The problem
is genuinely "a pending approval should become answerable after reconnect" and
the mechanism is one recovered-approval scope plus one engine predicate applied
at two sites — proportionate.

**Proposed smallest safe cut (Minor M2):** drop the "reserved permission-ID
prefix plus `newID()`" wire-RPC-ID mechanism to the discipline the current
bytes already ship — arclet-minted, prefixed **option** IDs
(`allow:`/`reject:`+`newID()`, acp.go:1348) for cross-pipe freshness, strict
per-pipe wire-ID matching with consume-once (acp.go:1428–1453), and
content-based independent refusal of stale pairs. The wire RPC ID itself is
minted by the pinned SDK inside `SendRequest` (acp.go:1388); the Write hook
sees it but cannot choose it without rewriting outgoing frames, so as written
the requirement may be unimplementable without SDK support. Within one pipe
only one permission send is outstanding and consumed IDs cannot rematch, and
across pipes option-ID content already refuses staleness — so the prefix adds
nothing unless G1 demonstrates within-connection SDK ID reuse that content
matching cannot distinguish. If that happens, reintroduce the prefix as an
arclet-side correlation key only. This is a one-sentence clarification in the
design, not a behavior change; the fail-closed discipline is fully specified
either way.

## Findings

**Blockers: none. Majors: none.**

- **Minor M1 (metadata, design line 15):** the anchor
  `[composed-write.log:85–86]` for "Historical S5 passes" lands on the
  receipt's smoke/runner pin lines, not S5 evidence. Corrected anchor:
  `composed-write.log:111` (the PASS line; already carried by the adjacent
  `[composed-write.log:109–116]` citation). Fix the anchor next time the
  design is touched; the claim is verified.
- **Minor M2 (mechanism phrasing, design line 22):** the "reserved
  permission-ID prefix" ambiguity described in Grade 7 — name which identifier
  carries the prefix (today: option IDs only) or condition the wire-ID prefix
  on G1's SDK finding. One sentence; no reopen.
- **Minor M3 (operational):** 16 of the design's anchors sit on `main.go` and
  `run.go`, both D4-in-flight. If D4 is adopted before the A2W-F1
  implementation brief, re-pin those anchors from the adopted tree before
  building. No design-text change required.

**Required fixture-brief amendments (additive; carry verbatim; none reopens
the design):**

- **A1 (Order 3):** make the loser-withdrawal observation peer-visible — the
  composed peer must observe the scoped `$/cancel_request` envelope and its UI
  dismissal of B's offer, not merely local retirement. This operationalizes
  the design's own G1 clause (design line 27; approval-waits-design.md:44);
  Order 3 currently says "withdraw B's offer by its wire ID" without naming
  the peer-side observation.
- **A2 (Order 3, same run or a variant):** hold ACP stdout blocked while the
  losing pipe's offer is retired, and assert retirement completes without
  joining the blocked writer — the design names "never wait on blocked stdout"
  (line 27) but no acceptance order drives it today.

**Unresolved acceptance checks — not run (parent-owned):** the first RED, all
ten acceptance orders, GREEN census and G1 wire qualification are specified,
not executed; this review ran no orders, builds or gates. The design's own
"no runtime qualification in this design" disclaimer is accurate.

## Verdict

**GO-with-amendments**, scoped to the reviewed bytes:
`docs/plans/approval-reoffer-design.md` sha256
`9e01f286bfb063250b3ca50118173e02e7c3890cba661e9869d6ecdca6703a20`, adopted
working tree on branch `integration/w2`. The design is implementable as
specified: authority is correctly placed at the gateway in both disclosure and
settlement (Grade 1), re-offer identity and once-per-connection semantics rest
on shipped machinery (Grade 2), every race window named has an existing
durable mechanism behind it (Grade 3), policy and the inert A3 encoding are
genuinely untouched (Grade 4), the blast radius is minimal and disjoint from
the D4 candidate (Grade 5), the RED oracle is an explicit behavioral count on
adopted bytes with all seven required negatives covered (Grade 6), and the
only over-build candidate is the prefixed wire-ID mechanism, resolved by the
M2 clarification (Grade 7). Carry A1 and A2 into the fixture brief verbatim;
carry M1–M3 into implementer notes. No blocker or major blocks TDD
preparation.

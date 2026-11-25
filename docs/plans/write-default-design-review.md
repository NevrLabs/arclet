STATUS: COMPLETE

# Design review — "Workspace writes on by default"

Reviewed bytes: [docs/plans/write-default-design.md](/home/rpw/work/arclet-integration2/docs/plans/write-default-design.md) sha256 `584652f6a160995f740554dca0f248555d8c69dec98ce3ef9a44515406fc98a8` (82 lines) — verified at entry and re-checked immediately before this report's final write.
Basis: checkout /home/rpw/work/arclet-integration2 @ HEAD `2d19b542ee2064ff47a26f58454f718391457e83` + uncommitted docs (adopted dirty tree; cited bytes read on disk). Read-only review — no builds, tests, gates or live probes; the only write is this report. Skills loaded only via the skill tool; no `~/.hermes` reads; no environment inspection. Sources table: 18/19 hashes byte-exact on checkout bytes; backlog.md pin equals HEAD bytes, worktree drifted (m1). Anchor audit: 19 link anchors, 19/19 resolve; every cited claim verified on current bytes.
Verdict: **GO-with-amendments** — safe, fail-closed, correctly scoped; M1 amends the first slice to satisfy the user decision; m1–m3 are corrections that do not reopen the design.

## 1. Default semantics and switches — PASS
- Today: writes require explicit `ARCLET_WORKSPACE_WRITE=1` with a root; other nonempty values and `1`-without-root are refused; no workspace ⇒ no tools at all — [main.go:506](/home/rpw/work/arclet-integration2/cmd/arclet/main.go:506)–510, 529–530 (plus the in-code "M3 deferred" note at 528).
- The flip is exactly the enabled closure and registration condition. Registration pins root/home/socket scope, reuses the read set's validated scope, and refuses double registration — [workspace_write.go:45](/home/rpw/work/arclet-integration2/internal/engine/workspace_write.go:45)–100; the read registry is scope-bound and disjoint-checked — [tools.go:65](/home/rpw/work/arclet-integration2/internal/tools/tools.go:65)–96.
- Fail-closed holds: invalid value ⇒ startup error; `0` keeps workspace reads; unpinnable writable root ⇒ startup failure; no cwd/ACP/model-argument root inference exists in the registration path.

## 2. Reversible/irreversible table — PASS (complete)
Shipped write-capable surfaces, each with a table row: write_file/edit_file ([workspace_write.go:95](/home/rpw/work/arclet-integration2/internal/engine/workspace_write.go:95)–100), memory ([engine.go:1110](/home/rpw/work/arclet-integration2/internal/engine/engine.go:1110)–1111, gated by `ARCLET_MEMORY_WRITE` validation+bind at [main.go:794](/home/rpw/work/arclet-integration2/cmd/arclet/main.go:794)–801), MCP stdio safe-only catalog ([mcp_stdio.go:433](/home/rpw/work/arclet-integration2/internal/tools/mcp_stdio.go:433)–448), ACP editor one-shot probe ([run.go:792](/home/rpw/work/arclet-integration2/internal/engine/run.go:792)–795, fixed relay [acp.go:1945](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go:1945)–1966). No delete/rename/mkdir/chmod/shell model tool exists (registry and dispatch enumerated) — the "no tool" rows are structurally true today, and the operator undo unlink is explicitly not a model capability.

## 3. Durable undo, crash ordering, offline operator undo — PASS
- Keying by the existing op_key and intent immutability are real: [0001_baseline.sql:65](/home/rpw/work/arclet-integration2/internal/engine/migrations/0001_baseline.sql:65)–76; the lease → admitted waiting root → running child fence exists — [workspace_write.go:635](/home/rpw/work/arclet-integration2/internal/engine/workspace_write.go:635)–680.
- The ordering (undo+intent one acknowledged COMMIT before stage/rename; ambiguous COMMIT reconciles rather than falling back; post-image settles, pre-image applies only under the fence, third state refuses; unresolved targets freeze later auto-writes) is consistent with the pinned machinery; offline `workspace undo` reuses the home lock ([main.go:756](/home/rpw/work/arclet-integration2/cmd/arclet/main.go:756)–765) plus the workspace lock, staged replacement, restore intent before effect, and one operation at a time. Retention bounds are real and checked under lock: 1 MiB cap = `writeLimit` at [workspace_write.go:29](/home/rpw/work/arclet-integration2/internal/engine/workspace_write.go:29); 64 MiB/1024 records/30d are new policy constants.
- Today's plan pre-image is digest+metadata only — [workspace_write.go:150](/home/rpw/work/arclet-integration2/internal/engine/workspace_write.go:150)–207 — so "a hash or review diff alone is not a backup" is correct, and the byte journal is genuinely new work, not a re-label.

## 4. Upgrade + minimum single-version guard — PASS
Exact catalog fingerprint and schema-version readiness exist and refuse incompatible DBs — [migrate.go:139](/home/rpw/work/arclet-integration2/internal/engine/migrate.go:139)–162; one-writer-per-DB via the existing locks plus offline cutover matches the migration-lock discipline. M3 is correctly demoted to a follow-up: the registry itself is P4 ([0001-arclet-core.md:164](/home/rpw/work/arclet-integration2/docs/adr/0001-arclet-core.md:164)) and the prior review's mixed-version rationale ([write-tools-design-review.md:61](/home/rpw/work/arclet-integration2/docs/plans/write-tools-design-review.md:61)) is accurately represented. "Neither the env flag nor a JSON version is a mixed-version guard" is sound; the named minimum guard (one supported writer version + locks + startup readiness) covers the single-version flip.

## 5. RED oracle and acceptance coverage — PASS
- RED is reachable on today's bytes: the composed fixture already runs a real gateway + ACP + scripted provider with only `ARCLET_WORKSPACE` set among write switches and expects `OFF = {'error': 'tool not offered'}` ([composed_write_smoke.py:28](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-24-a2w/composed_write_smoke.py:28), env shape 284–287); the refusal string matches the shipped admission guard verbatim — [workspace_write.go:558](/home/rpw/work/arclet-integration2/internal/engine/workspace_write.go:558). The oracle is unmaskable both ways: baseline needs the correlated refusal AND zero committed creates; GREEN needs advertisement + one committed create joined to its call + disk bytes, so a regression to default-off fails loudly.
- Orders 1–5 cover every table row: default create + memory irreversible control (1); switches/upgrade (2); edit/overwrite undo, journal-unavailable fallback, denied/expired review (3); hold/abort, lost ACK, kill-before-rename, kill-before-settlement, Stop-before-start, interrupted restore, third-image refusal (4); ACP/TUI doors, stale/foreign/expired grants, path escape, MCP/editor bypass (5).

## 6. Simplicity and user intent — AMEND (M1)
The first slice auto-approves only NEW-file creation; edit_file on an existing file and overwrite keep the approval wait until the existing-file journal lands (§Scope). Measured against the decision — "useful out of the box; only irreversibles request approval" — ordinary edits are precisely the reversible operations that must stop prompting: an out-of-box agent that prompts on its most common action under-delivers the decision the design itself claims to implement.
Smallest safe cut: pull the existing-file pre-image journal INTO the first slice. It reuses the same undo table, op-key, commit-before-rename ordering and the §4 restore path (both branches — restore-bytes and unlink-creation — are already specified); the only new work is capturing pre-image bytes at plan time (≤ the existing 1 MiB cap), and the already-specified fallback ("full/unavailable journal never auto-applies") caps any failure at today's approval behavior. Deferring the TUI slice is fine — the ACP door ships.
Over-built: nothing material. Retention budgets, one-op-at-a-time undo (the design's own `ponytail:` note rules out an undo stack) and the operator-only command are each the minimum for the stated guarantee.

## Findings
**Blockers:** none.
**Majors:**
- M1 (intent-fit, amend §Scope): first slice keeps approval for edit/overwrite; include the existing-file pre-image journal in slice 1 per §6. Table rows 14–15 and §4 already specify the mechanism — this is sequencing, not new design.
**Minors:**
- m1 (stale pin): sources hash for [backlog.md:12](/home/rpw/work/arclet-integration2/docs/plans/backlog.md:12) is `b44fff…` = HEAD bytes; worktree is now `7e10e1…` — a concurrent C-lane edit (rows C1/C2/C7, mtime 22:24:50 > design 22:22:21) outside the cited region; the cited A2/M3 claim is CONFIRMED on current bytes. Re-pin at adoption.
- m2 (RED wording): order 1's "committed default workspace creates = 0, want 1" names a counter the fixture does not print today (it observes tasks/disk/admission); name the exact new SQL count so RED/GREEN cannot pass on the existing assertions alone.
- m3 (clarify): "Undo observes `ARCLET_WORKSPACE_WRITE=0`; an operator must explicitly re-enable writes to use it" reads ambiguously — state that undo is itself a gated workspace write, and say whether offline undo may run while model writes stay off (safe either way; one clause).

## Per-claim verification (19 anchors resolve; 18/19 hashes byte-exact; verdicts on current bytes)
| Sources row (claim) | Result |
|---|---|
| main.go:506 — policy 506–535; memory 617–635, 794–803; home lock 756–765; approval 1026–1032, 1111–1140 | CONFIRMED |
| acp.go:1527 — full review/wire offer 1527–1626; `ARCLET_ACP_WRITE_REVIEW` gate 1578; reconnect 1290; fixed relay 1945–1966 | CONFIRMED |
| tui.go:281 — pending-turn poll 370–397; zero permission/approval hits in the file | CONFIRMED |
| tools.go:65 — root/home/socket scope identity; read registry | CONFIRMED |
| workspace_write.go:552 — registration 45–100; digest-only pre-image plan 150–207; fence/apply 635–920; 1 MiB at 29 | CONFIRMED |
| engine.go:1108 — tool dispatch incl. memory and workspace-write resume/prepare; settlement nearby | CONFIRMED |
| memory.go:124 — bounded prepare/wait 484–505; operator remove 678–700 | CONFIRMED |
| mcp_stdio.go:433 — safe-only onboarding; readOnlyHint enforced; unsafe skipped | CONFIRMED |
| run.go:792 — live one-shot editor authority; tool authority hash 515 | CONFIRMED |
| migrate.go:144 — catalog fingerprint + schema-version readiness | CONFIRMED |
| 0001_baseline.sql:65 — immutable intents; adjacent signal receipts | CONFIRMED |
| backlog.md:12 — A2 writes-behind-approval, deferred M3 | CONFIRMED (hash stale per m1) |
| usable-arclet-map.md:13 — row 3 writes-behind-approval done; row 4 ACP door | CONFIRMED |
| approval-waits-design.md:24 — approval contract; proposed TUI at 41 | CONFIRMED |
| approval-reoffer-design.md:19 — load authorizes only the exact pending wait | CONFIRMED |
| write-tools-design.md:13 — qualified local FS, no out-of-band writers; no shell (11) | CONFIRMED |
| write-tools-design-review.md:61 — M3 mixed-version rationale | CONFIRMED |
| 0001-arclet-core.md:164 — compatibility registry (P4) | CONFIRMED |
| composed_write_smoke.py:291 — real ingress fixture; OFF control at 28 | CONFIRMED |

## Not run (owned by the parent)
All acceptance orders and the RED are proposed, not executed — this review ran no fixtures, gates or live probes. The design's open qualification items (local filesystem/external-writer assumptions, real ACP review rendering) remain the parent's.

## Churn note
Entry status: M backlog.md, M delivery-checkpoint.md, ?? model-selector-design.md, ?? write-default-design.md, ?? eternus-golive.md, ?? eternus-install.log. During this review a sibling added ?? model-selector-design-review.md; backlog/delivery-checkpoint mtimes post-date the reviewed design (sibling C-lane activity). Nothing outside this report was written or modified.
REPORT docs/plans/write-default-design-review.md sha256 95152a8a56fd7dcbfd5e0a474f4613ec9fc456e18943aa292c1d2df08eb69d57 VERDICT GO-with-amendments

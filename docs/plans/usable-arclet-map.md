# Usable Arclet — completion map (2026-11-24)

**Destination:** one operator can run Arclet daily, instead of Terminus/Hermes, for T3/ACP coding chat with real tools, durable history, scheduling and messaging. It runs on PostgreSQL 18 on the operator's own host, and a real model answers.

**Rule for "done":** a row is done only when observed evidence exists. That means a receipt from a full gate, a real-model run or real-client acceptance. A green sibling lane or a plan does not count. Status comes from [backlog.md](backlog.md) and [delivery-checkpoint.md](delivery-checkpoint.md) as of HEAD `15e22fc4` plus the adopted uncommitted baseline.

## Tier 1 — must exist for a working Arclet

| # | Capability | Backlog | Status | Evidence / next action | Gate owner |
|---|---|---|---|---|---|
| 1 | Durable turns, restart, retry, dedupe | foundation, A5, A7 | **done** | Full sweeps (`a8-subagent-full.log`: 27/27 smoke drills) | — |
| 2 | Model tool loop + read-only workspace tools | A1, A2-read, F4 | **done** | T1–T8 composed gate + review | — |
| 3 | Write/edit workspace tools behind approval | A2-write | **done** | Review GO (`a2w-write-impl-review.md` `abf98e38…`). Focused 59/0/0, sweep 468/4/0 on the final bytes. Default OFF; enable with the operator opt-in. Composed ACP acceptance passed (`composed-write.log`): allow, reject, no-attestation, default OFF, edit, restart-safe. A2W-F1 closed 2026-11-25: a pending approval is re-offered after reconnect (`reoffer-green-1.log` 20/0/0, sweep `reoffer-full.log` 468/4/0, review GO `reoffer-impl-review.md`). | — |
| 4 | Approval waits (engine + ACP `request_permission`) | A3 | **done** (ACP door) | Front-door review GO + sweep; the CLI/TUI prompt doors are not yet measured | — |
| 5 | Streaming, Stop, reopen (`session/load`) | A4, A5, B1 | **done** | ACP fixtures + T3 browser receipt (`2026-11-21-t3/browser-paragraph.log`) | — |
| 6 | Context management (compaction + budget) | A6 | **done** | Two GO reviews + sweeps | — |
| 7 | Subagents / child tasks | A8 | **done** | GO + `a8-subagent-full.log` | — |
| 8 | Image/file input | A10 | **done** | Conformance GO (`a10-image-impl-review-conformance-v6.md` `40297fa4…`) + sweep 468/4/0 on the same bytes. M-A2 closed (`a10-image-green-retry2.log`, 49/0/0); fixture follow-up M-A1 remains; the real-SDK/target qualification has not been run. | — |
| 9 | Editor tools over ACP (B3 relay) | B3 | **done (fixture)** | Relay lane closed. The real T3 editor journey needs a packaged pilot (row 17). | user-gated |
| 10 | Scheduler | B7 | **done** | W1 review + smoke drill | — |
| 11 | Messaging queue + dispatch (fake transport) | B6 | **done (fake)** | The real Discord route is row 18. | user-gated |
| 12 | Hermes history import | D1 | **done** | W1 review | — |
| 13 | Doctor/status, backups, version | C4, C6, C7-part | **done** | Restore drills pass. Retention (`--keep N`) + systemd/launchd scheduling adopted 2026-11-25 (review GO `a37dac0c`). Deferred: `systemd-analyze --user verify` on a Linux host. | autonomous (later) |
| 14 | Real model end-to-end on the current tree | first-use | **done** (text) | `local-model-w2.log` `c69f0af4…`: local Qwen through the CLI, TUI and ACP; the note and history survived a restart. Rerun with a write tool after row 3 lands. | — |

## Tier 2 — needed to replace Terminus, not to run Arclet

| # | Capability | Backlog | Status | Next |
|---|---|---|---|---|
| 15 | Cross-session memory + skill catalog | D3 | **done** 2026-11-25 | memory-impl-review.md GO `d6a1e2bb`; skill-catalog-impl-review.md GO; sweep d3s-b4-full `4819554f`. External: real T3 picker qualification |
| 16 | MCP client (Arclet consumes MCP servers) | D4 | **done** | Opt-in single stdio server; safe allowlisted tools; replay by catalog fingerprint; 75/0/0 + sweep 468/4/0 |
| 17 | Packaged T3/Electron pilot (B2/B3 O1–O8) | B2 | **user-gated** | Waiting on the chief-of-staff authorization |
| 18 | Hosted model route (9router) + real Discord route | C2, B6-real | **user-gated** | Needs an operator-provisioned router key via `arclet secrets set` (never in chat) |
| 19 | Per-session model selection / reasoning options | A9, F3 | **user-gated** | Waiting on the modelgw attestation (SR-07 adopted 2026-11-25) |
| 20 | TUI polish (picker, Markdown, multiline) | B4 | **done** 2026-11-25 | tui-polish-impl-review.md GO `b790787c`; sweep d3s-b4-full `4819554f` |
| 21 | Definitions import (skills/MEMORY as inert) | D2 | **done** 2026-11-25 | definitions-import-impl-review.md GO `c7be5c38`; sweep d2-full `d4c8594a` |
| 22 | Session search (FTS) | F6 | **done** 2026-11-25 | session-search-impl-review.md GO `c351f064`; sweep f6-full `4a66aa9a`. Owner CLI; opt-in model recall tool (F6b) adopted 2026-11-25, review GO `21d32a4c`, sweep `2c44e1b2` |
| 23 | Native amd64 Linux + continuous-load recovery | C1, SR-03, E4, E5 | partial | SR-03 **done** 2026-11-25 (fair-drive-impl-review.md GO; reconcile 136 ms under load, -race clean). E5 **done** (2×200 continuous SIGKILLs, 0 dup/lost, max reconcile 736 ms; e5-review.md ACCEPT). Remaining: C1 native amd64 Linux host |
| 24 | Release artifacts, signing, install | C7 | **done (macOS)** | Adopted 2026-11-25: reproducible builds + SHA256SUMS + SSHSIG signing + verified installer (GREEN `3c59d0b9`, review GO `8d1dcabb`). Linux install unverified (needs a Linux host, like C1). Publication remains user-gated. |

## Out of scope for "usable" (deliberately deferred)

Web UI (B5), shell/code execution (needs the S6 sandbox, C9), self-update (C8), managed PG bundle (C5), web fetch (F5), titles (F1), prompt cache (F2), and every Hermes platform adapter except one messaging channel (see the [parity map](hermes-parity-map.md)).

## Critical path

Tier 1 rows 1–14 are done on observed evidence, and D4 (row 16) is done as well. Remaining:
- **Autonomous:** backup scheduling and retention (row 13), D3 memory (row 15), the TUI (row 20). Real-model write approval (row 14b) is optional and needs a tool-capable local model.
- **User-gated:** packaged pilot (row 17), router key / Discord (row 18), A9 (row 19).

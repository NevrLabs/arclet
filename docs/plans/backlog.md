# Arclet backlog to a robust, usable Terminus replacement

**Baseline:** `spike/s1-engine` (draft [PR #2](https://github.com/NevrLabs/arclet/pull/2)) = wave 1 integrated (`integration/w2`): every merged lane had an independent cross-model review, its findings fixed with RED/GREEN receipts, and a combined MacBook gate (see `docs/spikes/2026-11-20-integration/`). Scope is still a trusted-local preview. Lane IDs map to [swarm-brief.md](swarm-brief.md).

Status key: **open** · **W1**/**W2** (in flight in that wave) · **done (W1)** merged after review · **blocked:** reason.

## A. Core runtime and engine

| ID | Item | Acceptance | Lane |
|---|---|---|---|
| A1 | Model tool-call loop: provider wire for `tool_calls`, multi-step turn (model → tools → model), intent/replay per ADR P2 | Fixture: one read tool round trip, interrupted unsafe tool surfaces `interrupted`, safe tool reruns with same op key, no duplicate effect | W1 tools |
| A2 | Built-in tools: bounded `read_file`, `list_dir`, `search` under an operator-set root; `write_file`/`shell` only behind approval | Path escape, symlink, size and timeout refusals tested | done for read + write/edit (2026-11-24): `write_file`/`edit_file` approval-gated through A3 `approval/v1` with full typed bind (path, content/edit digests, pre-image), intent-before-effect, byte-based crash reconciliation, openat confinement, atomic stage+fsync+rename+dirsync, overlap exclusion, fail-closed lock, default OFF operator opt-in (M3 compat-registry gate deferred); focused 59/0/0, sweep 468/4/0 + 27 drills, independent GO (`a2w-write-impl-review.md`); `shell` stays out until C9 sandbox; composed tools/ACP order closed 2026-11-25 (`composed-write.log`); approval re-offer after `session/load` closed 2026-11-25 (A2W-F1: `reoffer-green-1.log` 20/0/0, sweep 468/4/0, GO `reoffer-impl-review.md`); named later: platform confinement, ACP wire orders 7/9/11 |
| A3 | Approval waits: engine `Sleep`/`Signal` + bind hash wired to CLI/TUI/ACP `session/request_permission` | Stale/foreign approval rejected; approval survives gateway restart | done through ACP (2026-11-23): engine-side durable waits (SR-09 closed: `(session_id, task_id)` scoping, server-derived sender, R1 lease-lock mode, R3 reserved-name refusal) + ACP front door (R2 authorized open `POST /session/{session}/approval/open` on the trusted Unix socket, kernel peer-UID sender, composed foreign-session rejection end-to-end); chain in [delivery-checkpoint.md](delivery-checkpoint.md); CLI/TUI prompt doors named unmeasured |
| A4 | Live streaming to clients (deltas from `live` table) | TUI and ACP show text as it arrives; replay after reconnect has no duplicate text | done (W1): reviewed, fixes `57b94e1` |
| A5 | Durable Stop/cancel of the exact admission | ACP `session/cancel` → `cancelled`; CLI/TUI cancel; a cancelled turn never commits a reply; cancel of finished turn is a no-op | done (W1) |
| A6 | Context management beyond 16 pairs / 64 KiB: token-aware budget, compaction/summary task, configurable window | Long session keeps answering; compaction is itself a durable task; no silent truncation | done (2026-11-23): slice one — durable compaction through Spawn/Lease.Commit/reconcile (exactly-once, restart survival), `context_event` migration 0007, at-most-one-outstanding; slice two — deterministic estimator (262,144 ceiling disclosed), budget enforced in fenced settlement + adapter pre-send recheck (A6 §2), serve window option (strict parse/snapshot/out-of-range refusal), B1 two-views compacted replay; independent GO reviews for both slices; chain in [delivery-checkpoint.md](delivery-checkpoint.md); open runtime order: legacy-string-input recovery (next fixture opening) |
| A7 | Versioned schema migrations + `schema_version`, refusal to serve an incompatible DB (ADR P4) | Upgrade from `d94011d` schema on a populated fixture DB; downgrade refused | done (2026-11-23, verified by the smoke drills in `messaging-dispatch-full.log`): migrations 0001–0006 + catalog fingerprint, populated `d94011d` upgrade preserves rows, ahead/drift/gap/checksum refusal by plan/apply/serve |
| A8 | Child tasks / subagents via `engine.Spawn`; parent waits, bounded fan-out | Kill -9 mid-child: parent settles once | done (2026-11-23): correlated tagged wake + settle-once recovery (kill -9 mid-child, derived from the adopted reconcile machinery), bounded fan-out with structural derivation + defense-in-depth spawn check + typed refusals, R2 at-the-limit pick behavior, child result no-silent-truncation, Cancel propagation per ADR 0002; chain in [delivery-checkpoint.md](delivery-checkpoint.md); unmeasured: editor+A8 simultaneous-children Cancel composition, A8-child drain |
| A9 | Single in-process provider pattern; multi-provider aggregation via the provider plugin SDK and/or Stellarc model gateway (user directive 2026-11-22); per-session model selection; reasoning/temperature options | Switch model mid-session through the selected route; route-level failover must not duplicate admission; no in-process provider mesh | HOLD: design v2 ready ([provider-normalization-v2.md](provider-normalization-v2.md)); needs the operator modelgw attestation + SR-07 before implementation |
| A10 | Image/file input for capable models | ACP image block admitted only when the model advertises it | done (2026-11-24): operator `InputProfile` is the sole admission authority (gateway hint display-only), typed atomic refusals, bound-before-allocate + DecodeConfig-first, estimator `4×ceil(n/3)` within the A6 ceiling, B1 two-views + compaction coverage digest, single `Client.Open` wire seam fail-closed; focused GREEN 46/0/0, full sweep 468/4/0 (`a10-image-full.log`), independent conformance GO (`a10-image-impl-review-conformance-v6.md`); open fixture follow-ups M-A1 (compacted-view replay with parts) + M-A2 (F3 at-limit arms); unrun: M3 pinned-SDK `promptCapabilities` peer qualification, real-target qualification |
| A11 | S2 follow-up: explain 60 MiB streaming RSS vs 7–8 MiB heap; Linux rerun | Measured, documented | open |

## B. Front doors

| ID | Item | Acceptance | Lane |
|---|---|---|---|
| B1 | ACP: `session/load` + full history replay, `session/list` if client uses it | Reopen in T3 shows prior turns once, in order | ACP fixture green; isolated T3 CLI kept the transcript once and continued after restart |
| B2 | **T3 Code acceptance**: real T3 client launches `arclet acp` as an `acpRegistry` provider in an isolated T3 instance | New/open/reopen/stream/Stop/continue observed in the client; isolated config, live T3 untouched | [CLI and web fixture green](../spikes/2026-11-21-t3/README.md); packaged Electron and hosted route unverified |
| B3 | Editor MCP over ACP (`mcpCapabilities.acp`, `mcp/connect`/`message`) bound to session | Tool authority bound to the session/connection, no takeover by name | open (after A1) |
| B4 | TUI: session picker, Markdown-safe rendering, streaming, multiline input | PTY fixture | **adopted 2026-11-25**: reply-tail viewport, Ctrl-O picker, multiline + bracketed paste, provisional status, stale-watch/lost-ACK fencing; all sinks via `display()`. Review GO `b790787c`, PTY GREEN `a881e3b9` 8/0/0, sweep `4819554f` 468/4/0. Residuals m1 (split-paste trailing Enter), m4 (LF-for-Enter ttys) |
| B5 | Web UI per ADR P8 + S5 security gate | S5 pass conditions | open |
| B6 | Messaging: one channel (Discord DM/thread or email) with sender auth, dedupe, thread routing, delivery outcome | Fake-platform fixture, then operator-approved real route | done through the fake transport (2026-11-23): routed-answer receipts at the fenced finish, four-state machine, submission-PK dedupe, serve-level bounded dispatch via the three-operation transport seam, `msg-` prefix enforcement; chain in [delivery-checkpoint.md](delivery-checkpoint.md) (RED/GREEN/receipts, two GO reviews, full-suite sweep `messaging-dispatch-full.log`); real Discord route = operator-gated |
| B7 | Scheduler: one-shot + recurring prompts, missed-occurrence policy, pause/resume, delivery outcome | Restart before/after claim; no fire while disabled; DST | done (W1): reviewed, fixes `fd4fe78` |

## C. Platform, packaging, operations

| ID | Item | Acceptance | Lane |
|---|---|---|---|
| C1 | **Linux runtime**: real gateway + PG18 on Linux amd64 (the actual cutover host class) | Full turn, restart, recovery on Linux | partial (W1): Linux arm64 container gate + systemd lifecycle; native amd64 open |
| C2 | Authorized hosted route (operator's 9router) via P9 secret, key never printed | Real turn through the router; secret absent from logs/DB plaintext | blocked: needs the operator to authorize a router key |
| C3 | Service supervision: systemd user unit (Linux), launchd plist (macOS), clean drain on stop | Start on boot, restart on crash, drain on stop | done (W1) for systemd; launchd lint-only |
| C4 | `arclet doctor` / `status` / health endpoint; structured logs | Reports DB, socket, provider, key, pending work | open |
| C5 | Managed PG bundle with pgvector + pg_trgm (S3 full) | S3 pass conditions | open |
| C6 | Backups: scheduled `pg_dump`, separate key backup, restore drill command | Restore drill on a scratch cluster | Partial: [manual backup and scratch restore](../backup.md) integrated locally; disposable PG18.7 Unix-socket drill and exact-source review passed. [Loopback `verify-full` drill](/home/rpw/work/arclet-c6-i5-red/docs/spikes/2026-11-21-backup/verified-tls-utf8.log) passed with the matching CA and refused an unrelated CA. The [identity-mismatch control](/home/rpw/work/arclet-c6-i5-red/docs/spikes/2026-11-21-backup/tls-identity-cli.log) passed with `verify-ca` and refused both commands with `verify-full`. **Retention + scheduling adopted 2026-11-25:** `arclet backup --keep N` (verify-before-prune, dir flock, rename-unlist) + [systemd](../../deploy/systemd/arclet-backup.service)/[launchd](../../deploy/launchd/dev.arclet.backup.plist) examples; review GO `a37dac0c`, C6 GREEN `642aec95` 25/0/0, sweep `62a7859c`. `systemd-analyze --user verify` deferred (no Linux gate host). Remote-service acceptance and managed durability remain open. |
| C7 | Release: reproducible builds, checksums, signing, install script, `arclet version` | Verified install from artifacts on Linux and macOS | **done (macOS) 2026-11-25**: `scripts/release.sh` `03fabc1f` (reproducible CGO-off trimpath ×3 targets, SHA256SUMS, SSHSIG `arclet-release`), `scripts/install.sh` `e6bfbe95` (verify-before-extract, atomic upgrade + `arclet.prev`, owned-file uninstall), `docs/install.md` `f3cc07b1`. GREEN `c7-green-owner-retry2` `3c59d0b9` 17/1/0; review GO `8d1dcabb`. Open: Linux install receipt (O6 skip); minors m1 stage litter on SIGKILL, m2 late key diagnostic. No publication. |
| C8 | Self-update keeper (S4) | S4 pass conditions | open (late) |
| C9 | Tool sandbox (S6) before any managed/untrusted use | S6 pass conditions | open (late) |
| C10 | CI on GitHub (fork-safe runners) mirroring the MacBook gate | Green on PR head | W2: `.github/workflows/ci.yml` runs the shared `scripts/gate.sh` on ubuntu-latest amd64; in review |

## D. Continuity and parity with Hermes/Terminus

| ID | Item | Acceptance | Lane |
|---|---|---|---|
| D1 | `arclet import hermes` dry-run/apply from an operator snapshot (sessions, messages, lineage, titles) | Rerun-idempotent; source untouched; imported sessions historical | done (W1): reviewed, fixes `384824e` |
| D2 | Import definitions only: skills, MEMORY/USER/SOUL, provider/MCP/cron declarations as disabled | Nothing executes or connects on apply | **adopted 2026-11-25**: `arclet import definitions` (operator snapshot → inactive PG candidates, migration 0010; provider/MCP/cron as disabled metadata; no secret values) + offline `arclet memory activate ID`; skills install manually. Review GO `c7be5c38`, GREEN `2bf2a930` 13/0/0, sweep `d4c8594a` 468/4/0; n-2 skill-dir cap (64) adopted 2026-11-25, review GO `f3ba1956`, sweep `ef630b72` 473/4/0 |
| D3 | Cross-session memory (MEMORY/USER equivalent), skill catalog + selection | Model-visible memory tool with bounds; selected skill reaches session | **memory slice 1 adopted 2026-11-25** (default-OFF approval-gated tool, 0008, `arclet memory adopt`; review GO `d6a1e2bb`, sweep `62a7859c` 468/4/0); **skill catalog + per-session selection adopted 2026-11-25** (CLI `arclet skill` + ACP `arclet_skill` config option, PG-pinned skill bytes per root, ARCLET_SKILL fallback, migration 0009; review GO `skill-catalog-impl-review.md`, GREEN `a2439d85` 15/0/0, sweep `4819554f` 468/4/0). Real T3 picker qualification pending (external) |
| D4 | MCP client (Arclet consumes MCP servers as tools) | One stdio MCP server's read tool usable; lifecycle bounded | **done 2026-11-25**: opt-in `ARCLET_MCP_STDIO`, one server, allowlisted safe tools only. GREEN `mcp-green-v3-1.log` 75/0/0; sweep `mcp-full-retry2.log` 468/4/0; delta review GO (`mcp-impl-delta-review.md`) |
| D5 | Hermes parity inventory: every Hermes capability mapped to keep/defer/drop | Operator-reviewable table | done (W1): [hermes-parity-map.md](hermes-parity-map.md) |
| D6 | Cutover runbook: route-by-route switch and rollback | Rehearsed on isolated destinations | open (late) |

## E. Assurance

| ID | Item | Acceptance | Lane |
|---|---|---|---|
| E1 | Test-gap matrix vs ADR S1–S7 and this backlog | Each pass condition → test/receipt or explicit gap | done (W1): [test-gap-matrix.md](test-gap-matrix.md) |
| E2 | Security review of `d94011d` (socket auth, secrets, input bounds, ACP, provider) | Findings with path:line, severity | done (W1): review + hardening lane, fixes `5b3869a` |
| E3 | Independent review of every lane before merge (different model family from builder) | GO per lane | ongoing |
| E4 | Race-detector run of the full suite on the MacBook | `go test -race` green or findings filed | **done 2026-11-25**: all 6 packages ok under `-race`, 0 DATA RACE reports ([race-full.log](../spikes/2026-11-25-e4/race-full.log) `0b226cd9`; tree = adopted baseline + B4 + D3s candidate). Re-run after large concurrency changes |
| E5 | Crash/kill-9 soak: random kills during turns, tools, streaming over N iterations | No duplicate admission, no lost committed reply | **done 2026-11-25** (darwin/arm64): continuous mode, seeds 66+7 × 200 SIGKILLs on fair drive, 241 admissions each, 0 dup/lost, max reconcile 736 ms < 8 s. Review ACCEPT-with-notes `03ac85fe`. Re-pin soak.py migrations before reruns past 0010 |
| SR-06 | Hardened-tier provider secret lifetime and dump protection (E2 review `2c1bd3e`) | Document trusted-tier limitation; before hardened custody, minimize plaintext copies and disable Linux core dumps | open (P9 hardened layout) |
| SR-07 | Bind stored secrets to a provider origin (E2 review `2c1bd3e`) | Refuse resolution for a different scheme, host or port; authenticate the origin with the stored secret | **done 2026-11-25**: origin (scheme+host+port) bound into v2 AAD, compared before decrypt at startup/every Open/doctor; 0012 legacy rows fail closed until `arclet secrets rebind`; v12 fp `5776848b`. GREEN `9b18cd86` 52/0/0; sweep `5d19bb62` 473/4/0; review GO `173381b1`. |
| SR-09 | Scope `Signal` to the authenticated session and derive sender server-side (E2 review `2c1bd3e`) | Foreign-session signals rejected with no state change; preserve attempt and bind checks | open (precondition on A3) |
| SR-03 | Bound work per session per scan; add notified workers (E2 review `2c1bd3e`) | A slow or continuously busy session cannot starve other ready sessions | **adopted 2026-11-25**: 2 bounded task workers + slot-independent recovery pass (polling); crash-arm reconcile 136 ms after expiry under load. Review GO `ddcec70c`, GREEN `0b26e0d3` (-race clean), sweep `eb89f004` 468/4/0 |

## F. New rows from the Hermes parity map (D5)

| ID | Item | Acceptance | Lane |
|---|---|---|---|
| F3 | Per-session reasoning/thinking options sent to the provider | ACP/T3 thought level reaches the request; unsupported providers refuse explicitly | open (with A9) |
| F4 | Turn guards: tool-step cap and oversized-response bound in the A1 loop | Runaway tool loop ends with a visible, durable error | W1 tools (step cap) |
| F5 | Web search/extract tool, bounded fetch | One fetch tool behind the A1 loop with size/time/host limits | open (after A1) |
| F6 | Search over native and imported history (pg_trgm / FTS) | Recall a fact from an imported session | **adopted 2026-11-25**: owner-only `arclet search` over native + D1 history, PG18 built-in FTS (migration 0011, no extension, no C5 dependency). Review GO `c351f064`, GREEN `bd5edeeb` 9/0/0, sweep `4a66aa9a` 468/4/0. Hold: rehearse 0011 index build on a large restored DB before rollout; model-facing recall tool deferred |
| F6b | Opt-in model `session_search` recall tool over F6 | Model recalls an earlier conversation; off by default | **adopted 2026-11-25**: `ARCLET_SESSION_SEARCH=1` only; strict args pre-Spawn + in child; per-call scope/home binding; F6 read-only snapshot (750 ms stmt, 2 s outer); 16 KiB whole-result cap; hits labelled `untrusted_history`, data only. GREEN `16fc72db` 19/19; sweep `2c44e1b2` 473/4/0; review GO `21d32a4c` (GLM Flash via 9router route). Privacy: enabling lets the provider see retained history. |
| F1 | Automatic session titles (auxiliary model call) | Title stored once per session, never blocks a turn | open |
| F2 | Prompt cache boundary control | Only with measured cost evidence | open (low) |

## Integration rules

- One integrator (the parent thread) merges reviewed lane branches into an `integration/wN` branch, runs the combined gate, then fast-forwards `spike/s1-engine`, resolves shared-file conflicts, reruns the full MacBook gate, and requests the lane review.
- Shared files (`cmd/arclet/main.go`, `internal/engine/engine.go`, `internal/engine/schema.sql`, `go.mod`): keep edits minimal and additive. Until A7 lands, new DDL goes in a block appended to `schema.sql` headed `-- lane: <name>`; no edits to existing tables without saying so in the handback.
- Receipts: `scripts/macbook-gate.py` (shared MacBook lock). Never claim a gate you did not run.

# Arclet backlog to a robust, usable Terminus replacement

**Baseline:** `spike/s1-engine` (draft [PR #2](https://github.com/NevrLabs/arclet/pull/2)) = wave 1 integrated (`integration/w2`): every merged lane had an independent cross-model review, its findings fixed with RED/GREEN receipts, and a combined MacBook gate (see `docs/spikes/2026-11-20-integration/`). Scope is still a trusted-local preview. Lane IDs map to [swarm-brief.md](swarm-brief.md).

Status key: **open** · **W1**/**W2** (in flight in that wave) · **done (W1)** merged after review · **blocked:** reason.

## A. Core runtime and engine

| ID | Item | Acceptance | Lane |
|---|---|---|---|
| A1 | Model tool-call loop: provider wire for `tool_calls`, multi-step turn (model → tools → model), intent/replay per ADR P2 | Fixture: one read tool round trip, interrupted unsafe tool surfaces `interrupted`, safe tool reruns with same op key, no duplicate effect | W1 tools |
| A2 | Built-in tools: bounded `read_file`, `list_dir`, `search` under an operator-set root; `write_file`/`shell` only behind approval | Path escape, symlink, size and timeout refusals tested | W1 tools (read-only); approvals = A3 |
| A3 | Approval waits: engine `Sleep`/`Signal` + bind hash wired to CLI/TUI/ACP `session/request_permission` | Stale/foreign approval rejected; approval survives gateway restart | open (after A1; SR-09 is a precondition to exposing approval delivery) |
| A4 | Live streaming to clients (deltas from `live` table) | TUI and ACP show text as it arrives; replay after reconnect has no duplicate text | done (W1): reviewed, fixes `57b94e1` |
| A5 | Durable Stop/cancel of the exact admission | ACP `session/cancel` → `cancelled`; CLI/TUI cancel; a cancelled turn never commits a reply; cancel of finished turn is a no-op | done (W1) |
| A6 | Context management beyond 16 pairs / 64 KiB: token-aware budget, compaction/summary task, configurable window | Long session keeps answering; compaction is itself a durable task; no silent truncation | open |
| A7 | Versioned schema migrations + `schema_version`, refusal to serve an incompatible DB (ADR P4) | Upgrade from `d94011d` schema on a populated fixture DB; downgrade refused | open (after wave-1 merge) |
| A8 | Child tasks / subagents via `engine.Spawn`; parent waits, bounded fan-out | Kill -9 mid-child: parent settles once | open |
| A9 | Multiple providers + per-session model selection + fallback; reasoning/temperature options | Switch model mid-session; fallback on 5xx without duplicate admission | open |
| A10 | Image/file input for capable models | ACP image block admitted only when the model advertises it | open |
| A11 | S2 follow-up: explain 60 MiB streaming RSS vs 7–8 MiB heap; Linux rerun | Measured, documented | open |

## B. Front doors

| ID | Item | Acceptance | Lane |
|---|---|---|---|
| B1 | ACP: `session/load` + full history replay, `session/list` if client uses it | Reopen in T3 shows prior turns once, in order | open (after A4) |
| B2 | **T3 Code acceptance**: real T3 client launches `arclet acp` as an `acpRegistry` provider in an isolated T3 instance | New/open/reopen/stream/Stop/continue observed in the client; isolated config, live T3 untouched | open (after A4/A5, C1) |
| B3 | Editor MCP over ACP (`mcpCapabilities.acp`, `mcp/connect`/`message`) bound to session | Tool authority bound to the session/connection, no takeover by name | open (after A1) |
| B4 | TUI: session picker, Markdown-safe rendering, streaming, multiline input | PTY fixture | open |
| B5 | Web UI per ADR P8 + S5 security gate | S5 pass conditions | open |
| B6 | Messaging: one channel (Discord DM/thread or email) with sender auth, dedupe, thread routing, delivery outcome | Fake-platform fixture, then operator-approved real route | open |
| B7 | Scheduler: one-shot + recurring prompts, missed-occurrence policy, pause/resume, delivery outcome | Restart before/after claim; no fire while disabled; DST | done (W1): reviewed, fixes `fd4fe78` |

## C. Platform, packaging, operations

| ID | Item | Acceptance | Lane |
|---|---|---|---|
| C1 | **Linux runtime**: real gateway + PG18 on Linux amd64 (the actual cutover host class) | Full turn, restart, recovery on Linux | partial (W1): Linux arm64 container gate + systemd lifecycle; native amd64 open |
| C2 | Authorized hosted route (operator's 9router) via P9 secret, key never printed | Real turn through the router; secret absent from logs/DB plaintext | blocked: needs the operator to authorize a router key |
| C3 | Service supervision: systemd user unit (Linux), launchd plist (macOS), clean drain on stop | Start on boot, restart on crash, drain on stop | done (W1) for systemd; launchd lint-only |
| C4 | `arclet doctor` / `status` / health endpoint; structured logs | Reports DB, socket, provider, key, pending work | open |
| C5 | Managed PG bundle with pgvector + pg_trgm (S3 full) | S3 pass conditions | open |
| C6 | Backups: scheduled `pg_dump`, separate key backup, restore drill command | Restore drill on a scratch cluster | open |
| C7 | Release: reproducible builds, checksums, signing, install script, `arclet version` | Verified install from artifacts on Linux and macOS | partial (W2): `arclet version` shipped (BuildInfo, no new deps); builds/checksums/signing/install still open |
| C8 | Self-update keeper (S4) | S4 pass conditions | open (late) |
| C9 | Tool sandbox (S6) before any managed/untrusted use | S6 pass conditions | open (late) |
| C10 | CI on GitHub (fork-safe runners) mirroring the MacBook gate | Green on PR head | W2: `.github/workflows/ci.yml` runs the shared `scripts/gate.sh` on ubuntu-latest amd64; in review |

## D. Continuity and parity with Hermes/Terminus

| ID | Item | Acceptance | Lane |
|---|---|---|---|
| D1 | `arclet import hermes` dry-run/apply from an operator snapshot (sessions, messages, lineage, titles) | Rerun-idempotent; source untouched; imported sessions historical | done (W1): reviewed, fixes `384824e` |
| D2 | Import definitions only: skills, MEMORY/USER/SOUL, provider/MCP/cron declarations as disabled | Nothing executes or connects on apply | open (after D1) |
| D3 | Cross-session memory (MEMORY/USER equivalent), skill catalog + selection | Model-visible memory tool with bounds; selected skill reaches session | open |
| D4 | MCP client (Arclet consumes MCP servers as tools) | One stdio MCP server's read tool usable; lifecycle bounded | open (after A1) |
| D5 | Hermes parity inventory: every Hermes capability mapped to keep/defer/drop | Operator-reviewable table | done (W1): [hermes-parity-map.md](hermes-parity-map.md) |
| D6 | Cutover runbook: route-by-route switch and rollback | Rehearsed on isolated destinations | open (late) |

## E. Assurance

| ID | Item | Acceptance | Lane |
|---|---|---|---|
| E1 | Test-gap matrix vs ADR S1–S7 and this backlog | Each pass condition → test/receipt or explicit gap | done (W1): [test-gap-matrix.md](test-gap-matrix.md) |
| E2 | Security review of `d94011d` (socket auth, secrets, input bounds, ACP, provider) | Findings with path:line, severity | done (W1): review + hardening lane, fixes `5b3869a` |
| E3 | Independent review of every lane before merge (different model family from builder) | GO per lane | ongoing |
| E4 | Race-detector run of the full suite on the MacBook | `go test -race` green or findings filed | open |
| E5 | Crash/kill-9 soak: random kills during turns, tools, streaming over N iterations | No duplicate admission, no lost committed reply | open |
| SR-06 | Hardened-tier provider secret lifetime and dump protection (E2 review `2c1bd3e`) | Document trusted-tier limitation; before hardened custody, minimize plaintext copies and disable Linux core dumps | open (P9 hardened layout) |
| SR-07 | Bind stored secrets to a provider origin (E2 review `2c1bd3e`) | Refuse resolution for a different scheme, host or port; authenticate the origin with the stored secret | open (P9 resolution scope) |
| SR-09 | Scope `Signal` to the authenticated session and derive sender server-side (E2 review `2c1bd3e`) | Foreign-session signals rejected with no state change; preserve attempt and bind checks | open (precondition on A3) |
| SR-03 | Bound work per session per scan; add notified workers (E2 review `2c1bd3e`) | A slow or continuously busy session cannot starve other ready sessions | open |

## F. New rows from the Hermes parity map (D5)

| ID | Item | Acceptance | Lane |
|---|---|---|---|
| F3 | Per-session reasoning/thinking options sent to the provider | ACP/T3 thought level reaches the request; unsupported providers refuse explicitly | open (with A9) |
| F4 | Turn guards: tool-step cap and oversized-response bound in the A1 loop | Runaway tool loop ends with a visible, durable error | W1 tools (step cap) |
| F5 | Web search/extract tool, bounded fetch | One fetch tool behind the A1 loop with size/time/host limits | open (after A1) |
| F6 | Search over native and imported history (pg_trgm / FTS) | Recall a fact from an imported session | open (after C5) |
| F1 | Automatic session titles (auxiliary model call) | Title stored once per session, never blocks a turn | open |
| F2 | Prompt cache boundary control | Only with measured cost evidence | open (low) |

## Integration rules

- One integrator (the parent thread) merges reviewed lane branches into an `integration/wN` branch, runs the combined gate, then fast-forwards `spike/s1-engine`, resolves shared-file conflicts, reruns the full MacBook gate, and requests the lane review.
- Shared files (`cmd/arclet/main.go`, `internal/engine/engine.go`, `internal/engine/schema.sql`, `go.mod`): keep edits minimal and additive. Until A7 lands, new DDL goes in a block appended to `schema.sql` headed `-- lane: <name>`; no edits to existing tables without saying so in the handback.
- Receipts: `scripts/macbook-gate.py` (shared MacBook lock). Never claim a gate you did not run.

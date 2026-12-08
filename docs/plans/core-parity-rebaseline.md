# Core parity re-baseline: replacing Hermes/Terminus as the daily agent (D5 v2)

**Status:** v1 draft by Terminus (Anthropic family), 2026-12-07. **Needs a cross-family review before any build on a new row.** Docs and slicing only. Nothing here switches anything over; [switchover-runbook.md](switchover-runbook.md) stays a runbook.

**Owner target (verbatim intent):** full Hermes core feature parity: replace Hermes/Terminus as the daily agent behind T3/ACP, messaging, cron and tools.

**Supersedes** the *proposal* and *Terminus uses it?* columns of [hermes-parity-map.md](hermes-parity-map.md) (D5, 2026-11-20). That map stays as the source-path inventory; its `unknown` column was never evidence of non-use and its `drop` / `later` calls were made against a narrow inventory. Arclet status below is against `origin/main` v0.21.0 (`597d641`), not the 2026-11-20 `integration/w1` snapshot.

## 1. The rule

**Core = what an operator needs to replace Hermes for daily work.** Every row the old map marked drop, later or unknown is decided **IN** or **OUT** here. Default is **IN** unless a reason is cited. A row is **OUT** only for one of:

| Code | Reason |
|---|---|
| O1 | The owner named it out (25 non-first platform adapters, desktop app, image/video/voice generation, MoA, onboarding, API-server platform, kanban). |
| O2 | Another system owns it today and Arclet should not duplicate it (T3 owns editor-side delegation and scheduling UI). |
| O3 | Hermes-internal machinery with no operator-visible behavior (plugin ABI, hook ABI, credential pools). The *behavior* an operator sees is IN under another row. |

**IN does not mean on.** Terminal, code execution and browser are sensitive: designed fail closed, **OFF by default**, enabled only by an operator opt-in literal, each with its own sandbox design and independent review before a line of code (section 4).

## 2. Re-baselined rows

Status key: **have** = shipped on v0.21.0; **partial**; **none**. Slice IDs refer to section 3.

### 2.1 Agent loop and context

| Capability | Old call | Decision | Arclet today | Slice |
|---|---|---|---|---|
| Tool-calling turn loop | keep | IN | have (A1, F4 step cap) | — |
| Streaming, Stop | keep | IN | have (A4, A5) | — |
| Multi-provider adapters | later | IN, narrowed: one OpenAI-compatible route per catalog entry; Responses wire is text-only | partial: named catalog, `openai-chat` + text-only Responses | S12 (Responses tools) |
| Provider failover / cooldown | later | IN | none (A9 slice 2 open) | S3 |
| Credential pools | later | OUT (O3): an operator has one key per route | n/a | — |
| Auxiliary calls: titles | later | IN | partial: titles derived from the first line, no model call (`cmd/arclet/acp_session_info.go:41`) | S9 |
| Auxiliary calls: side questions, aux registry | drop | OUT (O3) | n/a | — |
| Context compaction | later | IN | have (A6) | — |
| **Idle compaction** | not listed | IN | none: compaction is size-triggered only | S10 |
| **Prompt caching** | later (low) | IN, measured: provider-side cache hit rate first, client boundary control only on evidence | none | S11 |
| Reasoning effort / `thought_level` | later | IN | partial: reviewed design, C1 meter in build, C2 select next | S1, S2 |
| Turn guards | later | IN | partial: tool-step cap have; response byte bound partial | S3 |
| Model capability catalog | later | IN | have (`ARCLET_MODELS`, `ARCLET_MODEL_INPUT_PROFILE`) | — |
| Mixture-of-agents | drop | OUT (O1) | n/a | — |
| Onboarding | drop | OUT (O1) | n/a | — |

### 2.2 Tools

| Capability | Old call | Decision | Arclet today | Slice |
|---|---|---|---|---|
| File read / list / search | keep | IN | have | — |
| File write / edit / patch | keep | IN | have (journaled, undoable) | — |
| **Terminal** (foreground) | later | IN, fail closed, OFF | have: `shell` tool, `ARCLET_SHELL=1`, bwrap + cgroup, no network | — |
| **Process management** (background, poll, kill, logs) | later | IN, fail closed, OFF | none: shell is foreground only | S14 (design), S15 (build) |
| **Code execution** (Python with tool calls) | drop | IN, fail closed, OFF | none | S16 (design), S17 (build) |
| **Browser automation** | drop for v1 | IN, fail closed, OFF | none | S18 (design), S19 (build) |
| Web fetch | later | IN | have (`web_fetch`, https only, `ARCLET_WEB_FETCH`) | — |
| **Web search** | later | IN | none (fetch only) | S7 |
| **Vision** (analyze an image) | later | IN | partial: image *input* have (A10); no analyze-by-URL/file tool | S8 |
| Image / video generation | drop | OUT (O1) | n/a | — |
| TTS / STT / voice | drop | OUT (O1) | n/a | — |
| Memory: two stores (notes + user profile) | keep | IN | partial: one standing-memory tool, default-OFF (`ARCLET_MEMORY_WRITE`); two-store split not modelled | S5 |
| **External memory provider** (Honcho) | drop | IN, narrowed: a read/write seam to one operator-named provider; Terminus runs `memory.provider: honcho` today | none | S6 |
| Skills: view | keep | IN | have (selection by operator) | S4 |
| **Skills: manage / write** (create, patch, delete) | later | IN | none: model has no skill tools (`internal/engine/skill.go` is operator-only) | S4 |
| Skills hub / install from registry | later | OUT (O3) for v1: install manually, as today | n/a | — |
| Delegation (subagents) | later | IN | have (A8, `session_start/send/read`); T3 keeps editor-side delegation (O2) | — |
| **Todo / plan** | drop | IN | have: ACP `plan` projection (G13) | — |
| **Clarify** (ask the user) | drop | IN | none | S13 |
| **MCP client**: stdio | keep | IN | have (D4) | — |
| **MCP client**: HTTP | not listed | IN | have (PR #24/#26) | — |
| **MCP approval elicitation** | not listed | IN | none | S13 |
| MCP OAuth | not listed | OUT (O3) for v1: bearer-secret HTTP servers only | n/a | — |
| **Connectors** (`manage_connections`) | drop | IN, narrowed: list/connect state for the operator's declared servers, no catalog | none | S20 |
| Cron manage (model-visible) | keep | IN | have, default OFF (`ARCLET_SCHEDULE_TOOLS`) | — |
| Messaging send | later | IN | partial: fake transport | S21, S22 |
| Session search | later | IN | have (F6, F6b) | — |
| Kanban | drop | OUT (O1) | n/a | — |
| Computer use (desktop control) | drop | IN, fail closed, OFF; scoped into the browser design (S18) as a second backend, built only after S19 and an owner read | none | S18 |
| Discord/Feishu/X read tools, desktop UI, catalog | drop | OUT (O1) | n/a | — |

### 2.3 Front doors

| Capability | Old call | Decision | Arclet today | Slice |
|---|---|---|---|---|
| CLI chat, TUI | keep | IN | have | — |
| ACP stdio server, load/list/Stop, editor MCP | keep | IN | have | — |
| ACP gateway-hosted mode + relay | later | IN | none | S23 |
| Web UI | later | IN | have, off (`ARCLET_WEB_UI`) | — |
| API-server platform | drop | OUT (O1) | n/a | — |
| Desktop app | drop | OUT (O1) | n/a | — |
| **First messaging channel** | Discord | **Microsoft Teams** (decision D1 below) | none | S21 |
| **Second channel: email alerts** | email, later | IN | none | S22 |
| Other 25 platform adapters | drop | OUT (O1) | n/a | — |

### 2.4 Persistence and memory

| Capability | Old call | Decision | Arclet today | Slice |
|---|---|---|---|---|
| Session store, listing, search, import | keep | IN | have | — |
| SOUL / personality | later | IN | partial: imported as an inert candidate; no live system-prompt source (`acp.go:711` refuses overrides) | S5 |
| Profiles (multiple isolated homes) | later | OUT (O2): other profiles stay on Hermes by design | n/a | — |
| Secrets vault | keep | IN | have | — |
| Session checkpoints / undo | drop | IN | have: `workspace undo` | — |
| Session export | drop | IN, small | none | S24 |

### 2.5 Ops

| Capability | Old call | Decision | Arclet today | Slice |
|---|---|---|---|---|
| Cron scheduler, delivery outcome | keep | IN | have (B7); delivery needs a channel | S21 |
| Approvals, modes, attribution | keep | IN | have (v0.16 to v0.21) | — |
| Path / URL / input guards | keep | IN | have | — |
| Plugins ABI, hooks ABI | drop | OUT (O3) | n/a | — |
| Config system | later | IN, small | partial: env + `models.json`; no config file | S25 |
| Install / self-update | drop | IN | partial: signed releases, installer; no keeper (C8) | S26 |
| Service supervision | keep | IN | have (systemd units) | — |
| Observability, doctor, status | later | IN | have (doctor/status); metrics export none | S27 |
| Backups, restore drill | later | IN | have (C6) | — |

**Counts:** 15 rows OUT, each with a cited reason (O1 owner list, O2 another system owns it, O3 internal machinery); every other old drop/later/unknown row is IN.

## 3. Ordered backlog

Each slice is one builder session (about 400 changed lines, one PR). Tiers say what blocks switchover. **Design slices (D) are docs only and need a cross-family review before the build slice that follows.** Builder default Devin SWE-2.1, one Devin lane at a time; reviews on another family.

### Tier 0: already approved, building or next

| Slice | Item | Notes |
|---|---|---|
| S1 | F3/C1 ACP context meter | Running on Devin. Design GO-with-amendments, re-pinned to v0.21.0. |
| S2 | F3/C2 reasoning select (`thought_level`) | After S1 (both touch `acp.go`). |
| S3 | A9 failover and turn guards | One route fails over to the next without duplicating admission; response byte bound. Needs a short design first. |

### Tier 1: blocks switchover (daily coding and the alert path)

| Slice | Item | Needs |
|---|---|---|
| S4 | Skill view/manage/write tools (model-visible, default OFF for write, approval-gated like memory write) | design + review |
| S5 | Two-store memory (notes + user profile) and live SOUL source | design + review (touches the memory bind) |
| S6 | External memory provider seam (Honcho): read recall plus write behind the same approval as standing memory | design + review; owner names the provider (D3) |
| S7 | Web search tool, one backend (DuckDuckGo, as Terminus runs `ddgs`) | reuse `web_fetch` SSRF bounds |
| S8 | Vision analyze tool | after S2 capability gate |
| S9 | Model-generated session titles (replace first-line titles) | small; never blocks a turn |
| S13 | Clarify tool + MCP approval elicitation | one ACP request shape; fail closed if the client lacks it |
| S21 | Teams channel: inbound DM + reply + delivery outcome | design + review; owner provisions the Azure bot (D1) |
| S22 | Email alert channel (SMTP send first, IMAP receive later) | after S21 reuses the transport seam |

### Tier 2: needed for full parity, not for first switch

| Slice | Item |
|---|---|
| S10 | Idle compaction (compaction on a timer when a session goes quiet) |
| S11 | Prompt-cache measurement, then boundary control only on evidence |
| S12 | Responses wire with tools |
| S20 | Connectors state (`manage_connections` equivalent) |
| S23 | ACP gateway-hosted mode + relay |
| S24 | Session export (Markdown) |
| S25 | Config file |
| S26 | C8 self-update keeper |
| S27 | Metrics export |

### Tier 3: sandbox-sensitive, designed fail closed and OFF by default

Order: terminal process management, then code execution, then browser. Each is **design slice, cross-family review, then build slice**; none enables itself, none is on in any default posture, and none starts building until its design is reviewed GO.

| Slice | Item | Design requirements (binding on the design) |
|---|---|---|
| S14 | Design: background processes | Reuses the shell sandbox (bwrap, cgroup leaf, no network). Operator literal opt-in separate from `ARCLET_SHELL`. Bounded count, CPU, memory, PIDs, wall time. Kill-and-verify-empty on Stop and on gateway restart (no orphan survives). Output ring buffer, redacted, labelled untrusted. Approval per start, session rules can pre-approve. |
| S15 | Build: background processes | After S14 review GO. |
| S16 | Design: code execution | Python only, in the same sandbox, no network, no host paths outside the workspace, tool-call RPC to a fixed allowlist of Arclet's own tools (each still approval-gated), no persistent kernel in v1. Separate opt-in literal. Result bounded and redacted. |
| S17 | Build: code execution | After S16 review GO. |
| S18 | Design: browser | Separate network namespace with an operator allowlist of origins, no host profile or cookies, ephemeral profile, no file download outside the workspace, no `evaluate` by default, screenshot and DOM text only. Credentials never reach the page. Every navigation to a new origin asks. Likely a helper process behind the same fenced-intent pattern as `run_tests`. Separate opt-in literal. Also scopes computer use (desktop control) as a second backend, never enabled with the browser. Highest risk; last. |
| S19 | Build: browser | After S18 review GO and an owner decision (D4). |

Cross-cutting for S14 to S19: doctor prints `OFF` (not `FAIL`) when disabled; `arclet doctor` proves the sandbox primitives before it reports `OK`; the redaction layer (SR-10) covers every output; no tool in this tier is reachable from an imported definition or a model-supplied argument alone.

## 4. Decisions

### D1. First messaging channel: **Microsoft Teams** (recorded; owner confirmation needed only for the Azure side)

The owner does not use Discord; alerts are Teams and email. [messaging-design.md](messaging-design.md) chose Discord DMs for B6 and rejected email. This re-baseline reverses the first-channel choice to **Teams**, with **email as the second channel**, for these reasons:

- **Owner-stated infrastructure.** Teams is the alert channel the owner actually watches; a Discord route would need a new bot, token and account for no operator value.
- **Hermes already ships it.** `plugins/platforms/teams/adapter.py` (859 lines) is a Bot Framework adapter: Azure AD client ID, secret and tenant, a webhook for inbound, proactive send, an allowed-users list, Adaptive Card approval prompts. Its shape is a known reference, not a guess.
- **Email stays second, not first.** The B6 design's objection to email stands (sender-auth metadata, `Message-ID` identity, forwarded `References`, bounce visibility): email is a good one-way **alert** transport but a poor first **conversation** channel.
- **Cost of the reversal.** The B6 core (dispatch, four-state delivery machine, submission-PK dedupe, `msg-` prefix, three-operation transport seam) is channel-agnostic and stays. Only the transport and its design section change. The design must replace the Discord DM section with Bot Framework specifics: inbound requires a **publicly reachable HTTPS webhook** with JWT validation of the Bot Framework token (Azure AD app registration), which Arclet's owner-only Unix socket cannot provide today. That ingress is the new, security-sensitive part and is why S21 needs a design slice and review first.
- **Fail closed:** one configured bot, one pre-approved tenant and allowed-user list, outbound to a stored conversation reference only, no guild-style fan-out, off unless the operator sets the literal.

Recommendation to the owner: approve Teams-first, email-second. No code starts before the S21 design is reviewed.

### Rows needing an owner decision (report these only)

| # | Decision | Recommendation |
|---|---|---|
| D1 | Teams first, email second (above). Also: provision an Azure AD bot app registration and a public HTTPS endpoint for the webhook, or run Teams outbound-only (alerts) first. | Outbound-only alerts first (needs only a client secret and a stored conversation, no public ingress), inbound conversation after the ingress design is reviewed. |
| D2 | Hermes `memory.provider: honcho` is configured on Terminus today. Carry a Honcho seam (S6) or migrate to Arclet's own memory and drop Honcho. | Carry a narrow seam; do not migrate data. Revisit when Arclet's two-store memory (S5) is live. |
| D3 | Web search backend: DuckDuckGo (as `web.search_backend: ddgs` today) needs no key; a keyed backend is better quality. | DuckDuckGo first, no key, behind the existing web egress opt-in. |
| D4 | Browser automation: IN as a fail-closed, OFF-by-default design. The owner may prefer to leave it permanently on Hermes. | Design it (S18) so the decision is informed; do not build (S19) until the owner reads the design. |

## 5. Not done here

- No code, no flag, no live change, no cutover.
- Hermes behavior beyond source and the Terminus `config.yaml` posture was not probed; "Terminus uses it" for tools not in the owner's list remains inferred from toolset definitions.
- The Teams design, the three sandbox designs and S3 do not exist yet; their slice descriptions are requirements, not designs.
- Review pending: cross-family (GPT or GLM) before any slice marked "design + review" starts building.

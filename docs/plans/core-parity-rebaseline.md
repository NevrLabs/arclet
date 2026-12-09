# Core parity re-baseline: replacing Hermes/Terminus as the daily agent (D5 v2)

**Status:** v2 (2026-12-09), after a cross-family review (DeepSeek, GO-WITH-FIXES, R1 to R14, all applied). Author: Terminus (Anthropic family). A second-family delta re-check (GLM, GO-WITH-FIXES, N1 to N6) is applied in this revision; no further round is owed before a design slice starts. Docs and slicing only. Nothing here switches anything over; [switchover-runbook.md](switchover-runbook.md) stays a runbook.

**Owner target (verbatim intent):** full Hermes core feature parity: replace Hermes/Terminus as the daily agent behind T3/ACP, messaging, cron and tools.

**Supersedes** the *proposal* and *Terminus uses it?* columns of [hermes-parity-map.md](hermes-parity-map.md) (D5, 2026-11-20). That map stays as the source-path inventory; its `unknown` column was never evidence of non-use and its `drop` / `later` calls were made against a narrow inventory. Arclet status below is against `origin/main` at v0.22.0 (`9ce8bb6`: the v0.21.0 tag `597d641`, the docs-only runbook, and S1/C1, the context meter, migration 0021), not the 2026-11-20 `integration/w1` snapshot.

## 1. The rule

**Core = what an operator needs to replace Hermes for daily work.** Every row the old map marked drop, later or unknown is decided **IN** or **OUT** here. Default is **IN** unless a reason is cited. A row is **OUT** only for one of:

| Code | Reason |
|---|---|
| O1 | The owner named it out (25 non-first platform adapters, desktop app, image/video/voice generation, MoA, onboarding, API-server platform, kanban). |
| O2 | Another system owns it today and Arclet should not duplicate it (T3 owns editor-side delegation and scheduling UI). |
| O3 | Hermes-internal machinery with no operator-visible behavior (plugin ABI, hook ABI, credential pools). The *behavior* an operator sees is IN under another row. |
| O4 | A scope boundary already written in the cutover inventory: replace the Terminus *agent*, not other Hermes profiles or the host ([terminus-parity-inventory.md:3](terminus-parity-inventory.md)). |
| O5 | **Deferred past the first switch, not dropped.** A trust surface (remote registry, OAuth) or a user-facing extra that is not needed to switch; revisit after the switch. Each O5 row is an owner decision (D6). |

**IN does not mean on.** Terminal, code execution and browser are sensitive: designed fail closed, **OFF by default**, enabled only by an operator opt-in literal, each with its own sandbox design and independent review before a line of code (section 4).

## 2. Re-baselined rows

Status key: **have** = shipped through v0.22.0; **partial**; **none**. Slice IDs refer to section 3.

### 2.1 Agent loop and context

| Capability | Old call | Decision | Arclet today | Slice |
|---|---|---|---|---|
| Tool-calling turn loop | keep | IN | have (A1, F4 step cap) | — |
| Streaming, Stop | keep | IN | have (A4, A5) | — |
| Multi-provider adapters | later | IN, narrowed: one OpenAI-compatible route per catalog entry; Responses wire is text-only | partial: named catalog, `openai-chat` + text-only Responses | S12 (Responses tools) |
| Provider failover / cooldown | later | IN | none (A9 slice 2 is startup config, selectors and Stellarc qualification, not failover) | S3 |
| Credential pools | later | OUT (O3): an operator has one key per route | n/a | — |
| Auxiliary calls: titles | later | IN | partial: titles derived from the first line, no model call (`cmd/arclet/acp_session_info.go:41`) | S9 |
| Auxiliary calls: side questions | drop | OUT (O5): a user-facing surface, deferred; revisit after the switch | n/a | — |
| Auxiliary calls: aux model registry | drop | OUT (O3) | n/a | — |
| Context compaction | later | IN | have (A6) | — |
| **Idle compaction** | not listed | IN | none: compaction is size-triggered only | S10 |
| **Prompt caching** | later (low) | IN, measured: provider-side cache hit rate first, client boundary control only on evidence | none | S11 |
| Reasoning effort / `thought_level` | later | IN | partial: reviewed design; C1 meter shipped (v0.22.0), C2 select next | S1, S2 |
| Turn guards | later | IN | partial: tool-step cap have; response byte bound partial | S3 |
| Model capability catalog | later | IN | have (`ARCLET_MODELS`, `ARCLET_MODEL_INPUT_PROFILE`) | — |
| Mixture-of-agents | drop | OUT (O1) | n/a | — |
| Onboarding | drop | OUT (O1) | n/a | — |

### 2.2 Tools

| Capability | Old call | Decision | Arclet today | Slice |
|---|---|---|---|---|
| File read / list / search | keep | IN | have | — |
| File write / edit | keep | IN | have: `write_file`, `edit_file` (journaled, undoable) | — |
| **File `patch`** (multi-hunk / V4A, the daily edit path in Hermes: `toolsets.py:14`) | keep | IN | none: no `patch` tool in `internal/` or `cmd/` | S28 |
| **Terminal** (foreground) | later | IN, fail closed, OFF | have: `shell` tool, `ARCLET_SHELL=1`, bwrap + cgroup, no network | — |
| **Process management** (background, poll, kill, logs) | later | IN, fail closed, OFF | none: shell is foreground only | S14 (design), S15 (build) |
| **Code execution** (Python with tool calls) | drop | IN, fail closed, OFF | none | S16 (design), S17 (build) |
| **Browser automation** | drop for v1 | IN, fail closed, OFF | none | S18 (design), S19 (build) |
| Web fetch | later | IN | have (`web_fetch`, https only, `ARCLET_WEB_FETCH`) | — |
| **Web search** | later | IN | none (fetch only) | S7 |
| **Vision** (analyze an image) | later | IN | partial: image *input* have (A10); no analyze-by-URL/file tool | S8 |
| Image / video generation | drop | OUT (O1) | n/a | — |
| TTS / STT / voice | drop | OUT (O1) | n/a | — |
| Memory: two stores (notes + user profile) | keep | IN | partial: one standing-memory tool, default-OFF (`ARCLET_MEMORY_WRITE`); two-store split not modelled | S5a |
| **External memory provider** (Honcho) | drop | IN, narrowed: a read/write seam to one operator-named provider; Terminus runs `memory.provider: honcho` today | none | S6 |
| Skills: view | keep | IN | partial: operator selects a skill per session; the model has no skill view tool | S4 |
| **Skills: manage / write** (create, patch, delete) | later | IN | none: model has no skill tools (`internal/engine/skill.go` is operator-only) | S4 |
| Skills hub / install from registry | later | OUT (O5): remote-registry install is a supply-chain surface; operator installs manually, as today | n/a | — |
| Delegation (subagents) | later | IN | have (A8, `session_start/send/read`); T3 keeps editor-side delegation (O2) | — |
| **Todo / plan** | drop | IN | have: ACP `plan` projection (shipped v0.19.0, PR #43) | — |
| **Clarify** (ask the user) | drop | IN | none | S13a |
| **MCP client**: stdio | keep | IN | have (D4) | — |
| **MCP client**: HTTP | not listed | IN | have (PR #24/#26) | — |
| **MCP approval elicitation** | not listed | IN | none | S13b |
| MCP OAuth | not listed | OUT (O5): bearer-secret HTTP servers only until the switch | n/a | — |
| **Connectors** (`manage_connections`: Hermes' connector gateway, `tools/connectors/`: hosted Gmail/Notion-class accounts plus install/enable/authorize of catalog MCP servers) | drop | IN, owner decision D5 (not the same as MCP sources, which Arclet already has) | none | S20 (design first) |
| Cron manage (model-visible) | keep | IN | have, default OFF (`ARCLET_SCHEDULE_TOOLS`) | — |
| Messaging send | later | IN | partial: fake transport | S21-D, S21a, S22 |
| Session search | later | IN | have (F6, F6b) | — |
| Kanban | drop | OUT (O1) | n/a | — |
| Computer use (desktop control) | drop | IN, fail closed, OFF; scoped into the browser design (S18) as a second backend, built only after S19 and an owner read | none | S18 |
| Discord/Feishu/X read tools, desktop UI, desktop catalog | drop | OUT (O1: desktop app; platform tools of non-first adapters) | n/a | — |

### 2.3 Front doors

| Capability | Old call | Decision | Arclet today | Slice |
|---|---|---|---|---|
| CLI chat, TUI | keep | IN | have | — |
| ACP stdio server, load/list/Stop, editor MCP | keep | IN | have | — |
| ACP gateway-hosted mode + relay | later | IN | none | S23a, S23b |
| Web UI | later | IN | have, off (`ARCLET_WEB_UI`) | — |
| API-server platform | drop | OUT (O1) | n/a | — |
| Desktop app | drop | OUT (O1) | n/a | — |
| **First messaging channel** | Discord | **Microsoft Teams** (decision D1 below) | none | S21-D, S21a, S21b |
| **Second channel: email alerts** | email, later | IN | none | S22 |
| Other 25 platform adapters (Hermes ships 27: Teams and email are IN, so Discord is now one of the 25) | drop | OUT (O1) | n/a | — |

### 2.4 Persistence and memory

| Capability | Old call | Decision | Arclet today | Slice |
|---|---|---|---|---|
| Session store, listing, search, import | keep | IN | have | — |
| SOUL / personality | later | IN | partial: imported as an inert candidate; no live system-prompt source (`acp.go:712` refuses overrides) | S5b |
| Profiles (multiple isolated homes) | later | OUT (O4): other profiles stay on Hermes ([terminus-parity-inventory.md:3](terminus-parity-inventory.md)) | n/a | — |
| Secrets vault | keep | IN | have | — |
| Session checkpoints / undo | drop | IN | partial: `workspace undo` reverts one journaled write; Hermes checkpoints snapshot the workspace per turn | S29 |
| Session export | drop | IN, small | none | S24 |

### 2.5 Ops

| Capability | Old call | Decision | Arclet today | Slice |
|---|---|---|---|---|
| Cron scheduler, delivery outcome | keep | IN | have (B7); delivery needs a channel | S21-D, S21a |
| Approvals, modes, attribution | keep | IN | have (v0.16 to v0.21) | — |
| Path / URL / input guards | keep | IN | have | — |
| Plugins ABI, hooks ABI | drop | OUT (O3) | n/a | — |
| Config system | later | IN, small | partial: env + `models.json`; no config file | S25 |
| Install / self-update | drop | IN | partial: signed releases, installer; no keeper (C8) | S26 |
| Service supervision | keep | IN | have (systemd units) | — |
| Observability, doctor, status | later | IN | have (doctor/status); metrics export none | S27 |
| Backups, restore drill | later | IN | have (C6) | — |

**Counts:** 16 rows OUT, each with a cited reason (O1 owner list, O3 internal machinery, O4 inventory scope boundary, O5 deferred past the first switch); O2 is defined but no OUT row relies on it (it only explains why delegation stays IN with T3 keeping the editor side). Every other old drop/later/unknown row is IN.

## 3. Ordered backlog

Each slice is one builder session (about 400 changed lines, one PR); the sizes are judgement, not measured. Tiers say what blocks switchover. **Design slices (D) are docs only and need a cross-family review before the build slice that follows.** Builder default Devin SWE-2.1, one Devin lane at a time; reviews on another family. Old rows are absorbed, not duplicated: F1 to S9, F2 to S11, F3 to S1 + S2, F4 to S3, F5 to S7, D3 memory/skill next steps to S4 + S5a/S5b (marked in `backlog.md` section G).

### Tier 0: already approved, building or next

| Slice | Item | Notes |
|---|---|---|
| S1 | F3/C1 ACP context meter | **Shipped in v0.22.0** (PR #52, migration 0021; builder Devin, cross-family review GO-WITH-FIXES then delta re-check GO). The migration slot is 0021, not the design's stale 0015 (re-pin addendum in `context-reasoning-design.md`). |
| S2 | F3/C2 reasoning select (`thought_level`) | After S1 merges (both touch `acp.go`); migration slot is the next free after 0021. |
| S3 | A9 failover and turn guards | One route fails over to the next without duplicating admission; response byte bound. Short design first. |

### Tier 1: blocks switchover (daily coding and the alert path)

| Slice | Item | Needs |
|---|---|---|
| S28 | File `patch` tool (multi-hunk, V4A-style) on the existing journaled write path | design note + review (shares the pre-image/undo journal with `edit_file`) |
| S4 | Skill view/manage/write tools (model-visible; write default OFF, approval-gated like memory write) | design + review |
| S5a | Two-store memory (notes + user profile) | design + review (touches the memory bind) |
| S5b | Live SOUL / system-prompt source (`acp.go:712` refuses overrides today) | design + review |
| S6 | External memory provider seam (Honcho): recall plus write behind the same approval as standing memory | design + review; owner decision D2; after S5a |
| S7 | Web search tool, one backend (DuckDuckGo, as Terminus runs `ddgs`) | reuse `web_fetch` SSRF bounds; owner decision D3 |
| S8 | Vision analyze tool | none: the capability source is `ARCLET_MODEL_INPUT_PROFILE` (A10), not S2 |
| S13a | Clarify tool (model to client question; fail closed if the client lacks it) | design + review |
| S13b | MCP approval elicitation (MCP server to client request, a different shape and failure mode) | design + review |
| S21-D | Messaging delivery-lineage design (see D1): lift the B6 prohibitions explicitly, allow a delivery with no inbound message | design + review, first |
| S21a | Teams **outbound-only alert** transport (stored conversation reference, no public ingress) | after S21-D review GO |
| S21b | Teams inbound conversation (public HTTPS webhook, Bot Framework JWT validation, async ack, allowlist) | own ingress design + review; owner decision D1 |
| S22 | Email alert channel (SMTP send; IMAP receive later) | after S21a reuses the transport seam |
| S9 | Model-generated session titles | small; never blocks a turn (not a switch blocker; listed here for the daily surface) |

### Tier 2: needed for full parity, not for first switch

| Slice | Item |
|---|---|
| S20 | Connectors: design first, owner decision D5 |
| S10 | Idle compaction (compaction on a timer when a session goes quiet) |
| S11 | Prompt-cache measurement, then boundary control only on evidence |
| S12 | Responses wire with tools |
| S23a | ACP gateway-hosted mode |
| S23b | ACP stdio relay |
| S24 | Session export (Markdown) |
| S25 | Config file |
| S26 | C8 self-update keeper |
| S27 | Metrics export |
| S29 | Turn-boundary workspace checkpoints (beyond per-write undo) |

### Tier 3: sandbox-sensitive, designed fail closed and OFF by default

Order: terminal process management, then code execution, then browser. Each is **design slice, cross-family review, then build slice**; none enables itself, none is on in any default posture, and none starts building until its design is reviewed GO.

| Slice | Item | Design requirements (binding on the design) |
|---|---|---|
| S14 | Design: background processes | Reuses the shell sandbox (bwrap, cgroup leaf, no network). Operator literal opt-in separate from `ARCLET_SHELL`. Per-job **and aggregate** caps (count, CPU, memory, PIDs, wall time). `poll`/`kill`/`logs` take an **opaque handle scoped to the session and install**, checked for ownership; never a host PID from a model argument. Kill-and-verify-empty on **Stop, timeout, lease loss or drain, and a gateway stop or crash** (the `run_tests` precedent, `test-runner-sandbox-design.md:40`); state whether a job survives a turn Stop (Hermes jobs do; Arclet's durable Stop does not obviously allow it) and therefore whether `logs` across turns is supported. Output ring buffer, redacted, labelled untrusted. Approval per start, session rules can pre-approve. |
| S15 | Build: background processes | After S14 review GO. |
| S16 | Design: code execution | Python only, same sandbox, no network, no host paths outside the workspace, no persistent kernel in v1. The tool-call RPC is an **authenticated per-task handle** (not a bare local socket the program can forge frames on) to an allowlist derived as "tools that add no egress and no execution"; `web_fetch`, `shell`, `run_tests`, browser and code execution itself are excluded. Each RPC call keeps **its existing authority** (the managed-tool default is approved, `internal/engine/tool_policy.go:120-124`): the host re-derives and bounds arguments and binds the call to the calling session, never to the sandbox. Separate opt-in literal. Result bounded and redacted. |
| S17 | Build: code execution | After S16 review GO. |
| S18 | Design: browser | Separate network namespace; operator allowlist of origins enforced on **every request type** through a filtering proxy or per-request egress decision (XHR, fetch, images, fonts; WebSocket denied by default), **redirects re-checked at every hop**, popups and new windows blocked, `file:`, `data:` and `blob:` blocked, DNS exfiltration addressed. Ephemeral profile stored **outside** the model-writable workspace. No host profile or cookies, downloads denied or workspace-scoped, no `evaluate` by default, screenshot and DOM text only. Credentials never reach the page. A navigation to a new origin asks. Likely a helper process behind the same fenced-intent pattern as `run_tests`. Separate opt-in literal. Computer use (desktop control) is scoped here as a second backend with the same per-request egress and profile requirements, never enabled with the browser. Highest risk; last. |
| S19 | Build: browser | After S18 review GO and an owner decision (D4). |

Cross-cutting for S14 to S19: doctor prints `OFF` (not `FAIL`) when disabled; `arclet doctor` proves the sandbox primitives before it reports `OK`; the redaction layer (SR-10) covers every output; no tool in this tier is reachable from an imported definition or a model-supplied argument alone.

## 4. Decisions

### D1. First messaging channel: **Microsoft Teams** (recorded; owner confirmation needed for the Azure side and the ingress)

The owner does not use Discord; alerts are Teams and email. [messaging-design.md](messaging-design.md) chose Discord DMs for B6 and rejected email. This re-baseline reverses the first-channel choice to **Teams**, with **email as the second channel**:

- **Owner-stated infrastructure.** Teams is the alert channel the owner actually watches; a Discord route would need a new bot, token and account for no operator value.
- **Hermes already ships it.** `plugins/platforms/teams/adapter.py` (859 lines) is a Bot Framework adapter: Azure AD client ID, secret and tenant, an aiohttp webhook for inbound, proactive send, a default-deny allowed-users list, Adaptive Card approval prompts. A known reference, not a guess.
- **Email stays second, not first.** The B6 design's objection to email stands (sender-auth metadata, `Message-ID` identity, forwarded `References`, bounce visibility): email is a good one-way **alert** transport but a poor first **conversation** channel.
- **The B6 core is NOT simply channel-agnostic.** Two facts the first draft of this doc got wrong (review R4):
  1. `delivery_receipt` is a child of `messaging_ingress (bot_id, channel_id, message_id, root_task_id)` and `messaging_ingress` requires an `author_id` bound to `messaging_route.human_id` (`internal/engine/migrations/0006_messaging.sql:43-44`). A cron alert or an outbound-only Teams alert has **no inbound message and no author**, so it cannot record a receipt without fabricating an ingress row, which `messaging-design.md:65,70` forbids.
  2. `messaging-design.md:116` forbids a public listener, proactive/scheduled sends and email; section 1 rejects email; section 3 binds a route to one dedicated text-in/text-out session. Teams inbound (public webhook), Teams alerts (proactive) and email each lift one of those guards.
  So **S21-D (delivery-lineage design) comes first**: a nullable ingress link plus an explicit delivery origin (`inbound | schedule:<id> | operator`) with its own dedupe key, and an explicit list of which B6 prohibitions are lifted. The dispatch loop, four-state delivery machine, `msg-` prefix and three-operation transport seam are what is reusable.
- **Operational costs to answer in the design** (design prompts; vendor specifics not verified against Microsoft docs): a conversation reference must be bootstrapped before any inbound exists and stored durably (Hermes keeps it in an in-process cache keyed by `chat_id`, `adapter.py:373,612`, which a restart loses; do not copy that); tenant policy (sideloading, admin consent, single- vs multi-tenant); proactive-send 429 with `Retry-After` must map to retry-without-creating, not `refused`; the inbound webhook must ack quickly and process asynchronously; whether Arclet approval prompts are pushed to Teams (a new surface) or stay on ACP; and who terminates TLS for the public endpoint and logs rejected tokens.
- **Fail closed:** one configured bot, one pre-approved tenant and allowed-user list, outbound to a stored conversation reference only first, no fan-out, off unless the operator sets the literal.

Recommendation to the owner: approve Teams-first, email-second, with **outbound-only alerts first** (S21a: a client secret and one stored conversation, no public ingress) and inbound conversation (S21b) only after its ingress design is reviewed. The merged [switchover runbook](switchover-runbook.md) named Discord as the candidate route; a pointer to this decision was added to its route table in this change (review R14), and it stays a runbook.

### Rows needing an owner decision (report these only)

| # | Decision | Recommendation |
|---|---|---|
| D1 | Teams first, email second (above). Provision an Azure AD bot registration; decide outbound-only first or also a public HTTPS endpoint for inbound. | Approve; outbound-only alerts first, inbound after the ingress design review. |
| D2 | Hermes `memory.provider: honcho` is configured on Terminus today. Carry a Honcho seam (S6) or migrate to Arclet's own memory and drop Honcho. | Carry a narrow seam; do not migrate data. Revisit when two-store memory (S5a) is live. |
| D3 | Web search backend: DuckDuckGo (as `web.search_backend: ddgs` today) needs no key; a keyed backend is better quality. | DuckDuckGo first, no key, behind the existing web egress opt-in. |
| D4 | Browser automation: IN as a fail-closed, OFF-by-default design. The owner may prefer to leave it on Hermes. | Design it (S18) so the decision is informed; do not build (S19) until the owner reads the design. |
| D5 | **Connectors.** Hermes `manage_connections` is a connector gateway: it authorizes hosted Gmail/Notion-class accounts that run through `connectors__*` tools, and it also installs/enables/authorizes catalog MCP servers (`tools/connectors/tool.py:54-61`). Arclet already has MCP sources (`tools add`), so the open question is the hosted-account half. Build a connector-gateway design (S20), or declare it OUT. | Treat as OUT unless the owner uses hosted connectors daily from Terminus; MCP sources already cover the same apps where a server exists. |
| D6 | The O5 deferrals: skills-hub install, MCP OAuth, side questions. Deferred past the first switch, not dropped. | Accept the deferral; revisit each after the switch. |

## 5. Not done here

- No code, no flag, no live change, no cutover.
- Hermes behavior beyond source and the Terminus `config.yaml` posture was not probed; "Terminus uses it" for tools not in the owner's list remains inferred from toolset definitions.
- The Teams/lineage design, the three sandbox designs, S3 and the `patch` design do not exist yet; their slice descriptions are requirements, not designs.
- Review: cross-family DeepSeek GO-WITH-FIXES (R1 to R14) then GLM delta re-check GO-WITH-FIXES (N1 to N6), both applied. The reports live outside the repo at `/home/rpw/work/arclet-parity-review.md` and `/home/rpw/work/arclet-parity-recheck.md` (also `/home/rpw/work/arclet-ctxmeter-review.md`, `arclet-ctxmeter-recheck.md` for S1).

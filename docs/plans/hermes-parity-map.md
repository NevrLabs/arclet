# Hermes parity map (D5)

> **Superseded in part (2026-12-07):** the *proposal* and *Terminus uses it?* columns below are stale. The owner target is full Hermes core parity; see [core-parity-rebaseline.md](core-parity-rebaseline.md) for the IN/OUT decisions and the ordered backlog. This file remains the source-path inventory.

Capability-by-capability comparison of Hermes (source at `/home/rpw/work/hermes-upstream`, read-only)
against Arclet `origin/integration/w1` and the Terminus cutover inventory
([terminus-parity-inventory.md](terminus-parity-inventory.md)). Companion docs: [backlog.md](backlog.md), [swarm-brief.md](swarm-brief.md).

Method: static source inspection only — no Hermes run, no `~/.hermes` access, no runtime probes.
"Terminus uses it?" is taken from the inventory; anything the inventory does not mention is `unknown`.
Arclet status is against `origin/integration/w1` (fetched 2026-11-20). Backlog IDs reference
[backlog.md](backlog.md); rows with no existing backlog row propose new `F*` rows (section 6).

## 1. Agent loop & context

| capability | Hermes source path | Terminus uses it? | Arclet status | proposal | backlog ID |
|---|---|---|---|---|---|
| Tool-calling turn loop (model → tools → model) | `agent/conversation_loop.py`, `agent/turn_facade.py`, `agent/tool_executor.py`, `agent/turn_tool_round.py`, `agent/chat_completion_helpers_tool_calls.py` | yes (inventory: "prove one model tool round trip") | partial — P2 intent/replay `runTool` in `internal/engine/run.go`; provider still rejects `tool_calls` (`internal/openai/client.go:271`); loop is wave-1 work | keep-v1 — core agent behavior; A1 is already W1 | A1 |
| Text SSE streaming to clients | `agent/stream_delivery.py`, `agent/stream_single_writer.py`, `agent/chat_completion_stream_monitor.py` | yes (T3 pilot gates stream) | partial — SSE read in `internal/openai/client.go`; live delta fan-out in flight | keep-v1 | A4 |
| Durable stop/cancel of an admission | `agent/interrupt_control.py`, `agent/interrupt_scope.py`, `agent/estop.py` | yes (Stop gates) | partial — cancel tests landed in w1 (`internal/engine/cancel_test.go`) | keep-v1 | A5 |
| Multi-provider chat adapters (Anthropic/Gemini/Bedrock/Vertex/Azure/Codex/Ollama) | `agent/provider_registry.py`, `agent/anthropic_adapter.py`, `agent/gemini_native_adapter.py`, `agent/bedrock_adapter.py`, `agent/vertex_adapter.py`, `agent/azure_identity_adapter.py`, `agent/codex_responses_adapter.py` | yes (model picker; one authorized route) | none — single OpenAI-compatible text adapter (`internal/openai/client.go`) | later — one adapter behind the operator's router covers v1 | A9 |
| Provider fallback, credential pools, rate-limit backoff | `agent/fallback_cooldown.py`, `agent/agent_init_fallback.py`, `agent/credential_pool.py`, `agent/auxiliary_rate_limit_backoff.py` | unknown | none | later — fallback on 5xx after multi-provider exists | A9 |
| Auxiliary/secondary model calls (titles, summaries, side questions) | `agent/auxiliary_client.py`, `agent/auxiliary_client_registry.py`, `agent/side_question.py`, `agent/title_generator.py` | unknown | none | later — title generation is cheap value, rest drop | F1 |
| Context compression / compaction | `agent/context_compressor.py` (+`_prune/_summary/_window/_tail`), `agent/conversation_compression.py`, `agent/micro_compaction.py`, `agent/native_compaction.py`, `trajectory_compressor.py` | yes (inventory: import lineage "fork vs compaction/reset") | none | later — token budget + one durable summary task first; Hermes has ~10 modules for this, Arclet needs one | A6 |
| Prompt caching (cache boundary/scope control) | `agent/prompt_caching.py`, `agent/prompt_cache_boundary.py`, `agent/prompt_cache_scope.py` | unknown | none | later — provider-side caching mostly works without client support; revisit on cost evidence | F2 |
| Reasoning effort / thinking options | `agent/reasoning_effort.py`, `agent/reasoning_params.py`, `agent/anthropic_thinking_policy.py`, `agent/anthropic_thinking_replay.py`, `agent/reasoning_summaries.py` | yes (T3 `thought_level` category in ACP contracts) | none | later — needed for T3 model-picker parity; one request param first | F3 |
| Turn guards (iteration budget, overflow, repetition, empty response) | `agent/iteration_budget.py`, `agent/turn_overflow.py`, `agent/repetition_guard.py`, `agent/empty_response_guard.py`, `agent/bounded_response.py` | unknown | none | later — hard iteration cap only; rest drop | F4 |
| Model capability metadata catalog | `agent/model_metadata.py`, `agent/models_dev.py`, `agent/model_metadata_cache.py` | unknown | none | later — needed to gate image input (A10); static map suffices | A10 |
| Mixture-of-agents loop | `agent/moa_loop.py`, `agent/moa_alternation.py`, `agent/moa_trace.py` | unknown | none | drop — no inventory evidence, heavy orchestration | — |
| Onboarding flows | `agent/onboarding_flow.py`, `agent/onboarding_session.py`, `hermes_cli/onboarding_run.py` | unknown | none | drop — Arclet targets a single operator; docs replace onboarding | — |

## 2. Tools by toolset

Toolsets are declared in `toolsets.py` (`TOOLSETS`); implementations live under `tools/`.

| capability | Hermes source path | Terminus uses it? | Arclet status | proposal | backlog ID |
|---|---|---|---|---|---|
| file ops (read/write/edit/search) | `tools/file_tools.py`, `tools/file_operations.py`, `tools/file_tools_write_guards.py` | yes (bounded read workflow) | none | keep-v1 — bounded read/list/search (A2); write/shell behind approval | A2 |
| terminal + process management | `tools/terminal_tool.py`, `tools/process_registry.py`, `tools/terminal_tool_sudo.py` | yes (approval-gated shell in scope) | none | later — approval-gated shell after A2/A3; sandbox (S6) late | A2/C9 |
| browser automation (CDP sessions) | `tools/browser_tool.py`, `tools/browser_session.py`, `tools/browser_supervisor.py`, `tools/browser_cdp_tool.py` | unknown | none | drop for v1 — large surface; revisit only if a named workflow needs it | — |
| web search/extract | `tools/web_tools.py`, `tools/web_tools_extract.py`, `tools/web_result_cache.py` | unknown | none | later — likely needed for research workflows | F5 |
| vision (image analysis) | `tools/vision_tools.py`, `tools/vision_tools_image_prep.py` | unknown | none | later — pair with image input A10 | A10 |
| image/video generation | `tools/image_generation_tool.py`, `tools/video_generation_tool.py` | unknown | none | drop — no inventory evidence | — |
| TTS / transcription (voice) | `tools/tts_tool.py`, `tools/transcription_tools.py`, `tools/voice_mode.py`, `tools/wake_word.py` | unknown | none | drop | — |
| memory (persistent notes + user profile) | `tools/memory_tool.py`, `agent/memory_manager.py` | yes (MEMORY/USER import, D3) | none — only per-session note (`internal/engine/conversation.go` `runMemory`) | keep-v1 — cross-session memory is D3 | D3 |
| skills (catalog + selection) | `tools/skills_tool.py`, `tools/skills_hub*.py`, `agent/skill_*.py` | yes (skill catalog + selection, D3) | partial — one explicitly selected `SKILL.md` frozen per turn (`cmd/arclet/skill.go`); no catalog/hub/install | keep-v1 — selection done; catalog later | D3 |
| delegation (subagents) | `tools/delegate_tool.py`, `tools/async_delegation.py`, `agent/subagent_lifecycle.py` | unknown | none | later — engine.Spawn (A8); T3 keeps its own delegation | A8 |
| code execution (Python + tool calls) | `tools/code_execution_tool.py`, `tools/code_kernel.py` | unknown | none | drop — requires sandbox (S6, late) | C9 |
| cronjob manage (in-chat scheduling) | `tools/cronjob_tools.py` | yes (cron/scheduler workflows) | partial — durable one-shot+cron prompts (`internal/engine/schedule.go`, B7 W1); no in-chat job management | keep-v1 — B7 in flight; in-chat manage later | B7 |
| messaging send | `tools/send_message_tool.py`, `tools/send_message_targets.py`, `tools/bot_mode_dm.py` | yes (messaging identity/threading contracts) | none | later — B6 one channel after core | B6 |
| MCP client (consume MCP servers) | `tools/mcp_tool.py` + `tools/mcp_tool_*.py`, `tools/mcp_oauth.py` | yes (editor MCP via ACP, D4) | none | keep-v1 — one stdio server per D4 | D4 |
| session search | `tools/session_search_tool.py` | yes (P9: imported history searchable) | none | later — after D1 import | D1 |
| todo planning | `tools/todo_tool.py` | unknown | none | drop | — |
| clarify (ask user) | `tools/clarify_tool.py`, `tools/clarify_gateway.py` | unknown | none | drop for v1 | — |
| kanban boards | `tools/kanban_tools.py` | unknown | none | drop — orchestration layer, not agent core | — |
| computer use | `tools/computer_use_tool.py`, `tools/computer_use/` | unknown | none | drop | — |
| discord/feishu/x read tools, connections, desktop UI, catalog | `tools/discord_tool.py`, `tools/feishu_doc_tool.py`, `tools/x_search_tool.py`, `tools/desktop_ui.py` | unknown | none | drop | — |

## 3. Front doors

| capability | Hermes source path | Terminus uses it? | Arclet status | proposal | backlog ID |
|---|---|---|---|---|---|
| CLI chat loop (owner-socket interactive) | `cli.py`, `hermes_cli/main.py`, `hermes_cli/cli_stream_mixin.py`, `hermes_cli/cli_session_mixin.py` | yes (talk/leave/reopen workflow) | partial — owner Unix-socket CLI (`cmd/arclet/main.go`) | keep-v1 — baseline already proven | — |
| TUI | `ui-tui/` (Ink/React), `tui_gateway/` | yes | partial — basic TUI (`cmd/arclet/tui.go`); picker/markdown/streaming/multiline missing | keep-v1 | B4 |
| ACP stdio server | `acp_adapter/server.py`, `acp_adapter/session.py`, `acp_adapter/permissions.py`, `acp_adapter/edit_approval.py` | yes (T3 Code; fork contracts pinned) | partial — stdio text pilot (`cmd/arclet/acp.go`); load/permission/edit-approval missing | keep-v1 | B1/B2 |
| ACP gateway-hosted mode + stdio relay | `acp_adapter/gateway_server.py`, `acp_adapter/relay.py`, `gateway/session_acp_lifecycle.py` | yes (hosted connections) | none | later — only after stdio B2 is proven | B2 |
| Editor MCP over ACP | `acp_adapter/mcp_tunnel.py` (fork), `gateway/session_local_mcp.py` | yes (tool authority bound to session) | none | keep-v1 after A1 | B3 |
| Web UI + web server | `web/` (React/Vite), `hermes_cli/web_server*.py`, `gateway/webapp_listener.py` | unknown (inventory defers web attach) | none | later | B5 |
| API server platform | `gateway/platforms/api_server*.py`, `gateway/run_api.py` | unknown | none | drop for v1 | — |
| Desktop app | `hermes_cli/main_desktop.py`, `hermes_cli/desktop_*.py` | unknown | none | drop | — |
| Platform adapter: discord | `plugins/platforms/discord/`, `gateway/platforms/base.py` | candidate (operator alert channel) | none | later — B6 first channel | B6 |
| Platform adapter: email | `plugins/platforms/email/` | candidate (operator alert channel) | none | later — B6 | B6 |
| Platform adapter: a2a | `plugins/platforms/a2a/` | unknown | none | drop | — |
| Platform adapter: bluebubbles | `plugins/platforms/bluebubbles/` | unknown | none | drop | — |
| Platform adapter: buzz | `plugins/platforms/buzz/` | unknown | none | drop | — |
| Platform adapter: dingtalk | `plugins/platforms/dingtalk/` | unknown | none | drop | — |
| Platform adapter: feishu | `plugins/platforms/feishu/` | unknown | none | drop | — |
| Platform adapter: google_chat | `plugins/platforms/google_chat/` | unknown | none | drop | — |
| Platform adapter: irc | `plugins/platforms/irc/` | unknown | none | drop | — |
| Platform adapter: line | `plugins/platforms/line/` | unknown | none | drop | — |
| Platform adapter: matrix | `plugins/platforms/matrix/` | unknown | none | drop | — |
| Platform adapter: mattermost | `plugins/platforms/mattermost/` | unknown | none | drop | — |
| Platform adapter: ntfy | `plugins/platforms/ntfy/` | unknown | none | drop | — |
| Platform adapter: photon | `plugins/platforms/photon/` | unknown | none | drop | — |
| Platform adapter: qqbot | `plugins/platforms/qqbot/` | unknown | none | drop | — |
| Platform adapter: raft | `plugins/platforms/raft/` | unknown | none | drop | — |
| Platform adapter: signal | `plugins/platforms/signal/` | unknown | none | drop | — |
| Platform adapter: simplex | `plugins/platforms/simplex/` | unknown | none | drop | — |
| Platform adapter: slack | `plugins/platforms/slack/` | unknown | none | drop | — |
| Platform adapter: sms | `plugins/platforms/sms/` | unknown | none | drop | — |
| Platform adapter: teams | `plugins/platforms/teams/` | unknown | none | drop | — |
| Platform adapter: telegram | `plugins/platforms/telegram/` | unknown | none | drop | — |
| Platform adapter: wecom | `plugins/platforms/wecom/` | unknown | none | drop | — |
| Platform adapter: weixin | `plugins/platforms/weixin/` | unknown | none | drop | — |
| Platform adapter: whatsapp | `plugins/platforms/whatsapp/`, `whatsapp_cloud/` | unknown | none | drop | — |

## 4. Persistence & memory

| capability | Hermes source path | Terminus uses it? | Arclet status | proposal | backlog ID |
|---|---|---|---|---|---|
| Session store (profile-scoped SQLite/WAL) | `hermes_state.py`, `hermes_state_sessions.py`, `hermes_state_schema.py`, `hermes_state_messages.py` | yes (history import D1) | partial — PostgreSQL admission/turn store (`internal/engine/schema.sql`); importer in flight (`internal/importer/hermes.go`) | keep-v1 | D1 |
| Session search (FTS + recall tool) | `hermes_state_fts.py`, `hermes_state_search.py`, `tools/session_search_tool.py` | yes (P9: imported history searchable) | none | later — FTS over imported sessions after D1 | F6 |
| Session listing/discovery | `hermes_state_session_list.py`, `gateway/session_listing.py`, `gateway/session_discovery.py` | yes (reopen workflow) | partial — cursor-based session ID listing (`cmd/arclet/main.go`) | keep-v1 | — |
| Memory files (MEMORY/USER) | `agent/memory_manager.py`, `tools/memory_tool.py`, `hermes_cli/memory_setup.py` | yes (D2/D3 import) | partial — per-session note only (`internal/engine/conversation.go`); no cross-session files | keep-v1 | D3 |
| SOUL / personality | `hermes_cli/default_soul.py`, `hermes_cli/personality.py` | yes (D2 import) | none | later — static system prompt first | D2 |
| Honcho / external memory providers | `agent/memory_provider.py`, `agent/agent_init_memory_provider.py`, `plugins/memory/` (byterover, retaindb) | unknown (inventory: operator must identify worth carrying) | none | drop — revisit only if operator names a provider | — |
| Skills store (bundled + optional + hub) | `skills/`, `optional-skills/`, `agent/skill_bundles.py`, `tools/skill_lock.py`, `tools/skills_hub*.py` | yes (skill catalog + selection) | partial — one operator-selected `SKILL.md` per turn (`cmd/arclet/skill.go`); no store/hub | keep-v1 — selection first; catalog later | D3 |
| Profiles (multiple isolated agent homes) | `hermes_cli/profiles.py`, `hermes_cli/profiles_config.py`, `hermes_cli/profile_provision.py` | yes (other profiles stay on Hermes) | none — single-owner design | later — out of v1 scope by design | — |
| Secrets vault (keychain, credential files) | `agent/vault_store.py`, `agent/vault_keychain.py`, `tools/credential_files.py`, `hermes_cli/secrets_cli.py` | yes (C2: P9 secret, never printed) | partial — named encrypted provider secret (`internal/secrets/store.go`) | keep-v1 — store exists; add MCP/cron secret classes with those features | C2 |
| Session checkpoints/undo | `tools/checkpoint_manager.py`, `tools/checkpoint_refs.py` | unknown | none | drop | — |
| Session export (md/html) | `hermes_cli/session_export.py`, `hermes_cli/session_export_html.py` | unknown | none | drop | — |
| History import from Hermes | — (consumer side) | yes (D1 W1) | partial — snapshot reader + apply (`internal/importer/hermes.go`, `apply.go`, `cmd/arclet/import.go`) | keep-v1 | D1/D2 |

## 5. Ops

| capability | Hermes source path | Terminus uses it? | Arclet status | proposal | backlog ID |
|---|---|---|---|---|---|
| Cron scheduler (jobs/occurrences/missed policy) | `cron/scheduler.py`, `cron/jobs.py`, `cron/occurrences.py`, `cron/missed_runs.py`, `cron/scheduler_liveness.py` | yes (cron workflows; restart/missed contracts pinned) | partial — one-shot + 5-field cron fired once per occurrence via gateway claim (`internal/engine/schedule.go`); no pause/resume, no missed-occurrence policy yet | keep-v1 | B7 |
| Cron delivery (one-way targets, queued delivery) | `cron/scheduler_delivery.py`, `cron/delivery_queue.py`, `cron/delivery_outcome.py` | yes (delivery outcome contracts) | none — prompts fire into a session only | later — with B6 | B7 |
| Approvals (permission waits, floors, smart approval) | `tools/approval.py`, `tools/approval_gateway_wait.py`, `tools/approval_floors.py`, `tools/approval_smart.py` | yes (A3 acceptance) | none | keep-v1 — after A1; bind hash + engine Signal | A3 |
| Path/URL/input security guards | `tools/path_security.py`, `tools/url_safety.py`, `tools/threat_patterns.py`, `tools/file_tools_write_guards.py` | unknown | none | keep-v1 — bounds are non-negotiable per brief | A2 |
| Plugins (loader, isolation, catalog) | `plugins/plugin_loader.py`, `hermes_cli/plugins_*.py`, `plugin-catalog/` | unknown | none | drop for v1 — Arclet grows by compiled tools, not a plugin ABI | — |
| Hooks (request/stream/lifecycle) | `gateway/hooks.py`, `agent/api_request_hooks.py`, `agent/plugin_stream_hooks.py`, `hermes_cli/hooks.py` | unknown | none | drop for v1 | — |
| Config system (layered, env, migrations) | `hermes_cli/config.py` + `config_*.py`, `gateway/config.py`, `gateway/config_loader.py` | yes (D2: provider/MCP/cron declarations import) | partial — minimal flags + secrets store; no config file | later — one TOML/JSON config when >3 settings | D2 |
| Install / self-update machinery | `setup-hermes.sh`, `hermes_cli/update_*.py`, `hermes_cli/install_state.py` | unknown (inventory defers self-update) | none | drop — C7 release artifacts + C8 later instead | C7/C8 |
| Service supervision (systemd/launchd integration) | `gateway/systemd_notify.py`, `hermes_cli/gateway_launchd.py`, `hermes_cli/service_manager.py` | yes (C3 acceptance) | partial — unit + plist shipped (`deploy/systemd/arclet.service`, `deploy/launchd/`) | keep-v1 | C3 |
| Observability (OTLP metrics/events) | `agent/monitoring/` (`otlp_exporter.py`, `emitter.py`), `hermes_cli/observability/` | unknown | none | later — structured logs first (C4) | C4 |
| Doctor / status / health | `hermes_cli/doctor*.py`, `gateway/status.py`, `gateway/readiness.py` | unknown | none | later | C4 |
| Backups (snapshot + restore drill) | `hermes_cli/backup.py`, `hermes_cli/backup_restore.py`, `hermes_cli/backup_sqlite.py` | yes (P9 snapshot source) | none | later — pg_dump + restore drill per C6 | C6 |

## 6. Summary — new backlog proposals

Headline: Arclet's keep-v1 set is already covered by existing backlog rows (A1–A5, B1–B4/B7, C2–C6, D1–D4); this map adds six new rows and confirms large drop surfaces (26 platform adapters minus Discord/email, browser, voice/media, plugins/hooks, MoA, desktop/API fronts).

New rows, priority order:

| backlog ID | capability | Hermes source path | Terminus uses it? | Arclet status | proposal | priority |
|---|---|---|---|---|---|---|
| F3 | Reasoning/thinking request options per session | `agent/reasoning_effort.py`, `agent/reasoning_params.py`, `agent/anthropic_thinking_policy.py` | yes (T3 `thought_level`) | none | later — one request param + session setting; unblocks B2 model-picker acceptance | high |
| F4 | Turn guards: iteration cap + oversized-response bound | `agent/iteration_budget.py`, `agent/turn_overflow.py`, `agent/bounded_response.py` | unknown | none | later — hard cap + byte bound inside the A1 loop; skip repetition/empty-response heuristics | high |
| F5 | Web search/extract tool | `tools/web_tools.py`, `tools/web_tools_extract.py` | unknown | none | later — first builtin beyond file ops once A1 lands; bounded fetch only | medium |
| F6 | Session search over imported history | `hermes_state_fts.py`, `hermes_state_search.py` | yes (P9: history searchable) | none | later — pg_trgm/FTS after D1 apply; acceptance = recall a fact from an imported session | medium |
| F1 | Auxiliary model calls (title generation first) | `agent/auxiliary_client.py`, `agent/title_generator.py` | unknown | none | later — titles only; drop side-questions/aux registry | low |
| F2 | Prompt cache boundary control | `agent/prompt_caching.py`, `agent/prompt_cache_boundary.py` | unknown | none | later — only on measured cost evidence; provider-side caching may suffice | low |

Explicit drops (no backlog row proposed): MoA, onboarding, browser automation, computer use, TTS/STT/voice, image/video generation, todo/clarify/kanban tools, checkpoints, session export, plugins/hooks ABI, desktop app, API-server platform, web UI (deferred to B5), all messaging adapters except Discord/email (B6), Honcho/external memory providers, profiles, self-update machinery.

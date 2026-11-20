# Hermes parity map (D5)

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

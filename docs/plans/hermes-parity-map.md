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

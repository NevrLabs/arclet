# Provider normalization — one wire, aggregation outside Arclet

**Status:** proposed, 2026-11-22 UTC. Owner: Arclet integration. Independent review is required before any implementation; this note authorizes no code changes. Directive (user, 2026-11-22): "for LLM provider, we should normalize to a single pattern. aggregation of multiple providers will be done by plugins (providers plugins SDK) and/or stellarc modelgw."

**Basis:** `integration/w2` at `15e22fc4d9609915c95c70a3de32c794dc99c471` plus the adopted [FULL `tHzTUh`](../spikes/2026-11-22-b3/editor-spawn-only-full.log) inputs (normalized manifest `1bc07ced28acdc376cbcc7016abc7ac4445ff6d268b128b8a806fd4051ee67e3`). Line citations below are pinned to those bytes.

## Current state (confirmed on the basis bytes)

- The engine sees exactly one provider abstraction: `Model` — `Open(ctx, input) (io.ReadCloser, error)` emitting text, EOF on the complete `[DONE]` event ([run.go:179](../../internal/engine/run.go#L179)).
- The only adapter is the OpenAI-compatible chat-completions client: `Client{Endpoint, APIKey, Model}` ([client.go:24](../../internal/openai/client.go#L24)), one HTTP request per `Open` ([client.go:149](../../internal/openai/client.go#L149)), bounded `tool_calls` validation ([client.go:65](../../internal/openai/client.go#L65)), no environment proxy, no redirects.
- The gateway constructs one client per process ([main.go:356](../../cmd/arclet/main.go#L356)); an optional named secret is resolved per request into the same client shape ([main.go:370](../../cmd/arclet/main.go#L370)); the engine receives exactly one `Model` ([main.go:380](../../cmd/arclet/main.go#L380)). Per-session model selection does not exist yet (backlog A9 open).

## Decision

1. **One in-process provider pattern.** The `Model` seam plus the `internal/openai` chat-completions SSE subset is the only wire Arclet speaks. No second wire format, no per-provider engine branches, no adapter registry inside Arclet.
2. **Aggregation is external.** Multiple providers are reached in exactly two ways, both outside the Arclet process: (a) the **Stellarc model gateway** — Arclet points `Endpoint` at modelgw and model names route there; or (b) a **provider plugin** — an out-of-process adapter that exposes any backend as the same OpenAI-compatible endpoint. The aggregation boundary is the existing `Model` seam plus endpoint/credential configuration. Arclet builds no plugin SDK now; the SDK, when it exists, targets the OpenAI-compatible endpoint contract, not an Arclet-internal interface.
3. **No in-process fallback.** Provider selection, failover and health live in the route (modelgw or plugin operator). Arclet never retries a turn against a second provider. Its only retry is durable recovery of the same admission, which already guarantees no duplicate committed reply; route-level failover must therefore present to Arclet as a single request that yields at most one committed reply.
4. **Per-session selection.** Operator-configured routes (`name`, endpoint, named secret reference, default model) and a per-session route/model choice carried in the request's `model` field on the same wire. A selection change applies to new admissions; an in-flight turn finishes on its original route and model — no mid-stream switching, which keeps the durable turn model and the no-duplicate-admission guarantee intact.
5. **Reasoning/thinking options (F3)** travel as request options on the same wire where the endpoint supports them; an unsupported option refuses explicitly at admission, never silently drops.

## Consequences

- Engine and `internal/openai` are untouched by this decision. The later implementation lane concentrates in gateway configuration and admission (route table, per-session selection, option validation) — one bounded lane with its own design review at that time.
- Adding a provider = configuring a route (modelgw) or running a plugin; no Arclet release is required for a new backend.

## Non-goals

Plugin SDK implementation and discovery, provider health checking, cross-provider tool translation, in-process retries, hosted-route secret custody changes (C2 stays a separate authorization), and any provider mesh inside Arclet.

## Acceptance for A9 (revised)

| Order | Observable assertion |
|---|---|
| Selection | A session's new admission uses its selected route/model; a second session with a different selection hits a different endpoint in the same fixture. |
| Mid-session switch | A selection change between admissions never alters an in-flight turn's route or model. |
| Option refusal | A reasoning option the endpoint does not support refuses explicitly at admission with no turn created. |
| Failover visibility | Across an orchestrated route failover, Arclet observes one request and at most one committed reply; no repost, no duplicate admission. |
| Single pattern | No provider-specific branch outside `internal/openai` and the route configuration (grep gate at review). |

## Open questions for review

1. Modelgw wire compatibility (OpenAI-compatible SSE for all backends) is an assumption to verify with the operator before any implementation lane opens.
2. Plugin SDK shape: this note names the boundary but specifies nothing. Recommendation: sufficient until the first real plugin exists; revisit then.
3. Route/secret naming must respect the existing secrets store and its origin-binding constraint (SR-07) — named routes resolve only against their configured origin.

## Changelog

| Revision | Change |
|---|---|
| v1 (2026-11-22) | Initial proposal from the user's normalization directive. |

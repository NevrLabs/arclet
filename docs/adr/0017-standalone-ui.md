# ADR 0017: A small standalone Arclet UI

**Status: design GO; browser implementation authorized.** The operator's “good, continue” released the mockup gate after the visual review; actual browser UI still requires its own visual and runtime acceptance. The [independent review](t3-thread://v2/6799043e-270b-42b7-b647-a0d093fbe319/thread:delegated-task:command%3Amcp%3A3bfc3c25-64b1-42b4-a0fc-28802ed917eb%3Adelegate-task%3Aarclet-standalone-ui-design-v1) covered `5bc90cd8f64245e4331187fe8d26a1e8e951f8090d287d93fd5ab3cb0fccfb79`; the required amendments are incorporated below. Basis: `6e9b9979de9b2fad928a99d19fd9585c8f673610`. Extends ADR 0001 P8 without weakening S5. The OpenTUI proposal was withdrawn; `arclet tui` stays on Bubble Tea.

## Decision

Arclet is headless-first. Stellarc owns the full UI, including workspace, team, and integration workflows. Standalone Arclet offers two views: **Chats** (new, reopen, send, stream, Stop) and **Settings** (gateway/version health and per-chat model selection or inheritance). Do not add an approval inbox, tool console, workspace editor, credential editor, or arbitrary config-file editor. Admin and provider configuration stays with existing Go CLI/runtime owners. A chat that needs an unavailable approval UI says so; it never auto-approves.

```text
Browser ───────────────────────────┐
Windows/macOS/Linux desktop shell ─┴─ authenticated HTTP ─> Go HTML/HTMX ─> private Unix API ─> Arclet
Bubble Tea / ACP ──────────────────────────────────────────────────────────> private Unix API ─> Arclet
```

Use one Go `net/http` implementation with `html/template`, embedded CSS/HTMX, and no JS build step. Preserve S5 authentication, Host/Origin and CSRF checks, output escaping, and proxy rules; start with plain-text transcript rendering. Keep credentials and persistence in the gateway. Never proxy arbitrary routes or accept a browser-supplied socket path or backend URL.

**Private API allowlist:** `GET /sessions`, `GET /session/{session}`, `GET /session/{session}/{request}`, `GET /session/{session}/history/page`, `POST /session/{session}`, `GET /session/{session}/{request}/live`, `POST /session/{session}/{request}/cancel`, `GET /model/input-capabilities`, `GET /models`, `GET|PUT /models/session/{session}`, and `GET /status`. No private skills, memory, editor (including POST live, revoke and result), approval (open and answer), or schedule calls. Everything outside the allowlist is out of scope.

**Turn identity:** the Go web handler mints the new-chat session ID with `newID()` when it renders the new-chat page, and mints each turn request ID with `newID()` in a one-use, login-bound offer (`POST /chat/{session}/offer`) immediately before the send; the browser never chooses or regenerates either ID ([chat composer](../spikes/standalone-ui/chat-composer.md)). Accept only valid IDs (`[A-Za-z0-9_-]{1,64}`), and never mint or accept reserved `sched-` or `msg-` request prefixes on the browser submit path. Submit through `POST /session/{session}`. On a missing or ambiguous acknowledgment, retain the session and request IDs and offer exact history lookup or Stop for that pair, never an automatic resend. The initial slice has no resend button; any later explicit resend must re-use the original request ID and identical payload so gateway deduplication applies.

**Model settings:** use `modelGateway` (`cmd/arclet/model.go`) for catalog/selection and inheritance. A successful `GET /model/input-capabilities` with `Arclet-Model-Picker: 1` enables the selector; absence hides it in legacy mode. Failed capability reads or an unavailable catalog disable selection without guessing a default or falling back. Gateway health remains available independently. Label any build version as the web process's version unless the gateway provides its own release version; `/status.runtime` is a process ID, not version evidence.

Desktop is a separate packaging stage on all three OSes, not three UIs. Evaluate Wails as a window around the same authenticated web UI, with no privileged JS bindings, no second settings store, and no backend embedded or automatically installed. Launch only the operator-configured trusted UI URL; constrain top-level and popup navigation; do not bypass origin or TLS validation. Remote access uses the existing authenticated HTTPS model in P8. A Windows desktop client talks to a supported Arclet host over HTTPS; the current release script has no Windows gateway target, and a working client would not qualify one. A native shell is accepted only if the real platform WebView preserves login, cookie, SSE, Stop, and settings behavior without special trust or a duplicate app backend. Do not change headless release dependencies or add a Wails dependency before that feasibility gate.

## Delivery gates

1. **Mockup first.** Approve the two-view interaction before production UI code. Fixture values are illustrative only.
2. **Browser first.** On a disposable gateway with a synthetic provider, authenticate, submit one text turn, see provisional output before release, and reopen the exact committed reply. Stop a second request by ID. Drop the gateway acknowledgment and the browser-facing acknowledgment in separate cases: retain the original pair, offer exact recovery, and assert no second submit, provider call, or committed turn. Select a catalog model on an existing chat, read it back after reload, and restore inheritance; confirm legacy mode hides/disables the selector. Run applicable S5 checks before opening the local browser slice, and all S5 controls before remote exposure. Verify no gateway state changes on refused writes; no raw model/tool HTML is rendered.
3. **Desktop packaging.** Repeat the browser journey and navigation/auth refusal tests on actual Windows, macOS, and Linux WebViews. Qualify platform install and signing separately. Browser compatibility is not native desktop acceptance. No rollout or cutover is part of these gates.

## Amendment (2026-12-04)

This slice ships authenticated loopback Chats (new, reopen, send, and exact-turn recovery by manual Refresh) and Settings. **Streaming and Stop are not shipped**: the browser calls neither `/live` nor `/cancel`. The provisional-output and Stop checks in gate 2 carry forward to that later slice. The rest of the browser gate still applies; server and script CI checks do not substitute for real-browser acceptance.

A new-chat ID is minted for the signed-in browser before its first offer. Offers accept only a login-bound, unexpired new-chat ID or a chat the gateway confirms already exists (`HEAD /session/{session}/history/page`). The resulting offer binds the session and server-minted request ID. A definitive refusal keeps the draft and restores the pre-send address. An uncertain result retains the exact-turn link for manual recovery and does not resend.

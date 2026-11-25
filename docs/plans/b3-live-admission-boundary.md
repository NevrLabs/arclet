# B3 G6: live admission boundary — the editor-tool handoff between the ACP process and the gateway (design proposal)

- **Status:** design only. No implementation, no build, no live run, no probe was performed for this doc.
- **Scope:** closes **G6** of [b3-editor-tool-pilot.md](b3-editor-tool-pilot.md) (`b3-editor-tool-pilot.md:93`, `:123`): one live admission of one allowlisted read-only editor tool crossing the process boundary between `arclet acp` (which owns the stdio ACP connection to the editor) and `arclet serve` (which owns durable execution and tool intent). Everything else in the pilot (transport choice, `orchestrator_capabilities` as the tool, §3.1 authority rules, F1–F4) is inherited, not re-opened.
- **Backlog:** [B3](backlog.md#L29) — "Tool authority bound to the session/connection, no takeover by name".
- **Non-goals:** no generic MCP proxy, no extra service or dependency, no new Postgres schema or migration, no persistent editor authority, no T3-side change, no approvals flow (A3), no `httpServers`, no second allowlisted tool.

## Sources and pins

| Repo | Commit / state | How read |
|---|---|---|
| `arclet-integration2` | `15e22fc` (integration/w2 tip) | working tree, unchanged by this doc except this file |
| `arclet-tools-fix` (tool dispatch baseline) | `53eba16ee030d7b66c95dc6e563ea01c6102c5aa` ("tools: merged-base gate receipt") | **read-only `git show <pin>:<path>`**; the in-flight `lane/tools` working-tree edits were ignored |
| ADR | `docs/adr/0001-arclet-core.md` (accepted r8) | working tree; P1–P3 govern this design |

Citations: `path:line` unqualified = `arclet-integration2` working tree; `pin:<path>:<line>` = bytes at the tools-fix pin. The pilot plan file was verified: SHA-256 `2bf22a74…29f4f` matches the task pin.

## 1. The boundary as it exists (confirmed from source)

Two processes, one Postgres, one private Unix socket:

- **`arclet serve`** (gateway): builds the `engine.Engine` with its `Tools` registry (`pin:cmd/arclet/main.go:393-399` — tools registered only under `ARCLET_WORKSPACE`), serves HTTP on `ARCLET_HOME/gateway.sock` with umask 0077 and socket mode 0600 (`cmd/arclet/main.go:446-454`, `socketPath` 0700-dir check at `cmd/arclet/main.go:268-294`), and runs the serial drive loop (`cmd/arclet/main.go:538-580`). The engine admits turns exactly once per `(session_id, request_id)` with payload-hash conflict (`internal/engine/engine.go:221-269`), commits a tool **intent** in its own transaction before running and commits the result after (`internal/engine/run.go:40-87`; identical at `pin:internal/engine/run.go:43`) — **no DB transaction is held across a tool wait** (ADR P2). Stop is durable via `engine.Cancel`, serialized on the task row (`internal/engine/engine.go:275-304`), and noticed by a running attempt through a ≤100 ms poll (`internal/engine/engine.go:308-347`).
- **`arclet acp`** (front door): a gateway HTTP **client** only (`cmd/arclet/main.go:82-89` → `gatewayClient()` at `cmd/arclet/main.go:196-204`); it holds the live `acp.Connection` to the editor (`cmd/arclet/acp.go:72`), reserves prompts (`cmd/arclet/acp.go:656-683`), POSTs admission (`cmd/arclet/acp.go:493-505`), streams the turn by bounded polling of `GET /session/{s}/{r}/live` (`cmd/arclet/acp.go:585-636` → `cmd/arclet/main.go:750-803`), and implements Stop by POSTing the exact reserved request to the cancel route (`cmd/arclet/acp.go:535-573` → `cmd/arclet/main.go:501-512`). EOF/shutdown ends the client wait, **not** the durable work (`cmd/arclet/acp.go:98-99`, `:63-96`). Today it drops offered MCP descriptors on the floor (`cmd/arclet/acp.go:274-296`, `:298-310`).
- The session id is **shared**: the ACP session id is used verbatim as the gateway session id (`cmd/arclet/acp.go:503`), both `validID` (`cmd/arclet/main.go:240-242`).
- Tool dispatch shape at the pin (baseline B3 builds on): the turn loop offers only tools with a `Schema` (`pin:internal/engine/conversation.go:121,123`), declines model calls for unoffered tools with a canned tool message **before** any child task or intent exists (`pin:internal/engine/conversation.go:230-233`), spawns one child `tool` task per pending call (`pin:internal/engine/conversation.go:236`), and bounds steps/calls/results/context at 8/4/64 KiB/256 KiB (`pin:internal/engine/conversation.go:21-24`). `Run` executes inside the gateway process.

The gap: the editor round trip (`mcp/connect`/`mcp/message` over the live ACP connection, pilot §1.3) can only be sent by `arclet acp`, but the intent, the replay rules, and the model loop live in `arclet serve`.

## 2. Authority model (what "authorized" means here)

Per pilot §3.1 (`b3-editor-tool-pilot.md:88-91`) and D5's trust framing (ADR `docs/adr/0001-arclet-core.md:45`: trusted tiers guard against **accidents and bugs**, not a hostile same-user agent — the socket is mode 0600 in a 0700 dir, so all callers below are already the operator's own processes):

1. **Offer** — this ACP connection's `session/new`/`session/load` carried `{type:"acp", name:"t3-code", serverId:"t3-code"}`. Recorded in the `acp` process only.
2. **Dial** — `mcp/connect {serverId:"t3-code"}` succeeded **on that same live connection** for the session's current turn, returning a `connectionId` held only in `acp` process memory.
3. **Bind** — `acp` published the dial to the gateway (in-memory, token-paired, turn-scoped). Nothing durable.
4. **Offer gate (decl)** — the model is declared the editor tool only while a live binding exists for that session.
5. **Run gate (relay)** — even a model-emitted call for a declared-then-revoked tool is refused at the relay unless a live binding pairs with the committed intent.

**No authority from a session ID alone**: possession of a session id lets a client admit a text turn (existing behavior) but nothing else. Every editor-specific gateway operation requires the 128-bit bind token issued at dial time; every relayed result requires the pending `callID` that only the gateway issued. A plain turn admission never produces editor wire traffic by itself.

## 3. Design: the editor relay

One small in-memory structure in the gateway process (proposed new file `cmd/arclet/editor.go`, package `main`, stdlib only) plus one hook field on `engine.Engine`. No migrations, no durable relay state.

### 3.1 Binding lifecycle (turn-scoped)

| Step | Actor | Wire | Notes |
|---|---|---|---|
| bind-before-admit | `acp`, at prompt time after `reserveTurn`, **before** the admission POST | none (local dial) | send `mcp/connect` on `a.conn`; on failure proceed **without** binding — the turn stays text-only-capable, tool simply not offered |
| bind | `acp` → gateway | `POST /session/{s}/editor/bind` body `{token}` | token = `newID()` (`cmd/arclet/main.go:234-238`); idempotent per `(session, token)`; a different token while one binding exists → 409; one binding per session |
| renew-free lifetime | — | — | binding expires at **unbind** (turn terminal) or **TTL 120 s** (unmeasured default, crash-litter bound only); no keepalive traffic |
| unbind | `acp`, on turn terminal / Stop / EOF | `POST /session/{s}/editor/unbind` body `{token}` | plus best-effort `mcp/disconnect` (pilot §3.1.3); EOF may prevent the POST — the TTL reclaims it |
| revoke-on-abuse | gateway | none | any relay op with a mismatched token is refused **and** leaves the binding intact |

Why dial+bind precedes admission: it makes the decl gate deterministic for the whole turn (F2's stub model *must* see the tool at the first model step), and it makes the binding-then-intent ordering provable without a race. If admission then fails, `acp` unbinds — an orphan binding without a turn can only time out, never execute (nothing delivers a call to it).

TTL ceiling, stated plainly: a turn longer than 120 s loses the tool mid-turn at the next model step (canned "tool not offered" reply — the pinned loop already produces exactly this, `pin:internal/engine/conversation.go:230-233`). Deterministic and self-healing; no renewal protocol is worth its traffic.

### 3.2 Call relay (intent → pending → delivery → result)

The allowlisted tool is registered like any other (`pin:internal/engine/tools` shape: `engine.Tool{Version:1, Replay:"unsafe-by-default", Schema:…}`); its `Run` closure is the relay client:

1. `runTool` commits the **intent** exactly as today (`internal/engine/run.go:40-87`; opKey = `session:taskid` at `internal/engine/run.go:49`). No change.
2. `Run` = `relay.Call(ctx, opKey, args)`: creates **one pending record** `{callID = opKey, args, delivered = false}` under the session's live binding. This creation is the editor call's **one exact admission**: it happens once because the intent exists once, `runTool` never re-creates it on the interrupted-replay path (replay `unsafe` returns `interrupted` before `Run`, `internal/engine/run.go:67-74`), and the drive loop runs one session serially (`cmd/arclet/main.go:538-580`), so one pending per session is the structural maximum.
3. **Delivery** rides the poll the `acp` process already runs while streaming the turn: `GET /session/{s}/{r}/live` (`cmd/arclet/main.go:803`) gains one optional in-memory field `editorCall {callID, tool, args}` appended after the existing MVCC snapshot read (`cmd/arclet/main.go:803-842`). First poll that sees it consumes it (atomically sets `delivered`); later polls see nothing — **no redelivery, ever**.
4. `acp` executes, in order, all on the same `a.conn`: validate `tool == "orchestrator_capabilities"` (anything else → immediate error result, no wire call — the allowlist is enforced by name at the only place names cross), `mcp/connect` if not dialed this turn, MCP `initialize` → `notifications/initialized` → `tools/list` (verification of G2/G3, not authorization), then one `tools/call`. Each MCP message gets an 8 s context bound; overall the pending deadline covers it.
5. **Result** returns: `POST /session/{s}/editor/result/{callID}` body `{token, value|error}`, clamped to 64 KiB (`pin:internal/engine/conversation.go:23`). Idempotent per `callID`: first accepted POST wins, duplicates report the recorded outcome, unknown/gone `callID` → 409.
6. `Run` returns the result to `runTool`, which commits it in its own transaction exactly as today.

**No DB transaction is held while waiting**: `Run` waits on a per-`callID` channel; the intent is already committed; the result commits after (existing `runTool` structure). Stop cuts the wait via the existing admission-cancel poller (`internal/engine/engine.go:308-347`).

### 3.3 Preserving original IDs through uncertain admission

Every id keeps its origin; nothing is re-derived across processes:

| Uncertainty | Original id | Rule |
|---|---|---|
| turn admission unknown (`cmd/arclet/acp.go:505-512`) | `(ACP sessionId, requestId)` | already preserved verbatim; "do not resend" — unchanged |
| bind POST response lost | `token` | retry the **same** token; endpoint idempotent per `(session, token)` |
| result POST response lost | `callID` (= the intent's opKey) | retry the **same** callID; endpoint idempotent per `callID` |
| delivery response lost | — | delivery is consumed once server-side; the poll loop naturally rediscovers nothing |
| `connectionId` | issued by T3's bridge | never leaves `acp` memory; never persisted (pilot §3.1 review note) |

The only new identifier the design mints is the bind token, and it is minted once per dial and reused verbatim through retries.

### 3.4 Bounds (all in-memory, all cited as unmeasured defaults)

- One pending per session (serial drive loop); one binding per session; binding table capped at 256 entries — a bind beyond the cap is refused 503-style (the session cap on the ACP side is already 128, `cmd/arclet/acp.go:24`).
- Time: pending deadline 30 s (matches the existing load bound, `cmd/arclet/acp.go:335`); per-MCP-message 8 s; binding TTL 120 s; every HTTP hop completes far inside the checked-in 10 s client timeout (§4).
- Bytes: pending/args ≤ 16 KiB (prompt-scale); result ≤ 64 KiB; bind/unbind bodies ≤ 4 KiB; live response grows by ≤ 4 KiB; all POST bodies under the existing 128 KiB `MaxBytesReader` pattern (`cmd/arclet/main.go:460`). Nothing relayed is ever written to Postgres, logs, or the transcript.

## 4. Streaming vs a dedicated upgraded connection on the existing socket — verdict

Checked-in constants, shared by every front door: client `Timeout: 10s` (`cmd/arclet/main.go:201`), server `ReadHeaderTimeout: 5s, ReadTimeout: 10s, WriteTimeout: 10s, IdleTimeout: 30s` (`cmd/arclet/main.go:520`).

- **Streaming (SSE / chunked / held long-poll) is not viable without changing them.** Go's `WriteTimeout` starts when the request headers are read: any response still writing 10 s later is killed mid-flight, and the client kills the same request at 10 s from its side. A hold bounded "just under" both would race two timeouts for no capability gain over immediate polling — the codebase already rejected held responses on this path (`waitLivePoll` polling, `cmd/arclet/main.go:779`; the admission poller, `internal/engine/engine.go:313`). Changing the constants would alter the failure modes of chat/TUI/load too. **Rejected.**
- **A hijacked/upgraded dedicated connection** (e.g. `http.Hijacker`) would escape `net/http` timeouts and is permitted by the socket's 0600 privacy — but it adds a second wire protocol, its own framing, reconnect and pairing lifecycle on the one socket, all to move one small request/response per tool call. **Rejected as not minimal.**
- **Chosen:** ride-along on the existing bounded live poll + immediate POSTs. Worst-case relay latency is one poll cadence (the loop polls continuously while the turn streams, `cmd/arclet/acp.go:585-636`), every request completes in milliseconds, and no checked-in timeout changes. **A minimal path exists, so none is needed beyond it.**

## 5. The four distinguished outcomes

| Case | Trigger | Durable effect | Editor-call settlement | Replay? |
|---|---|---|---|---|
| **Explicit Stop** | editor sends cancel → `markStop`/`startStop` (`cmd/arclet/acp.go:535-573`) → cancel route | `engine.Cancel` marks the task terminal durably (`internal/engine/engine.go:275-304`); runAdmission poller aborts the wait (`:308-347`); pending dropped; `acp` unbinds + `mcp/disconnect` | no result commit; ACP `StopReason=cancelled` | no — task terminal; takeover reruns nothing |
| **Editor loss without durable cancellation** | EOF / `acp` process death / dial or `tools/list` failure, **before** delivery (pending still `delivered=false`) | none — the turn keeps running (`cmd/arclet/acp.go:98-99`); binding expires by TTL | `Run` unblocks at the deadline with a plain **error result** `{"error":"editor unavailable"}` — truthful, because the call provably never reached the editor; model answers text-only | no |
| **Pre-intent decline** | no live binding when the model calls the tool (no offer, expired TTL, unbound session, or hallucinated call) | none | pinned canned reply `{"error":"tool not offered"}` **before** any child task, intent, pending, or wire call (`pin:internal/engine/conversation.go:230-233`) — via the session-aware decl gate (§6, seam E1) | nothing to replay |
| **Post-intent interrupted result** | loss/timeout **after** delivery (outcome unknown), or gateway restart mid-wait, or deadline while executing | attempt reconciled as interrupted on lease reacquisition (ADR P2/P3) | `runTool`'s replay gate: stored intent + `Replay: "unsafe"` → **`interrupted`** result to the model (`internal/engine/run.go:67-74`); binding is gone after restart, so no redial is even possible | no redial, ever — a later prompt needs a fresh offer + fresh dial on a live connection |

The delivered/not-delivered boolean on the pending record is what makes the middle two rows honest: "provably never executed" yields an error the model can act on; "maybe executed" yields `interrupted`.

## 6. Exact seams

| # | Seam | File (basis) | Change |
|---|---|---|---|
| E1 | decl gate per session | `pin:internal/engine/conversation.go:121,123` + call site `:247` (`toolDecls()` in `runTurn`) | `offered(name)` → session-aware; consult one new optional `Engine.EditorOffered func(session, name string) bool` field (nil = today's behavior). Smallest possible engine diff; **coordinate with the T5 tools checkout** — the same files exist there in a different merge state |
| E2 | tool registration | gateway serve path, `pin:cmd/arclet/main.go:393-399` pattern | register exactly one `orchestrator_capabilities` tool whose `Run` calls the relay; `Replay` left unsafe (the default) deliberately — read-only ≠ replay-safe here, because rerun authority (a live binding) cannot survive recovery |
| E3 | relay type | new `cmd/arclet/editor.go` (package `main`) | bindings, pending table, per-call channels, injected `now func() time.Time` for deterministic TTL tests; stdlib only |
| E4 | relay routes | gateway mux, `cmd/arclet/main.go:457-519` | `POST /session/{s}/editor/bind`, `POST /session/{s}/editor/unbind`, `POST /session/{s}/editor/result/{call}`; all `validID`-checked, bounded bodies |
| E5 | delivery ride-along | `cmd/arclet/main.go:803` (`readLive`) + `:790` (`liveTurn`) | one optional in-memory field appended after the existing DB read; no SQL change |
| E6 | acp executor + lifecycle | `cmd/arclet/acp.go`: offer recording at `:274-296`/`:298-384` (pilot §3.1.2: decode only `type:"acp"` entries), dial+bind at `:493-505`, delivery handling in `stream` `:585-636`, unbind+disconnect on Stop/terminal `:535-573`, EOF cleanup `:63-96` | the mcp/connect+message executor per pilot §1.3 shapes, using `acp.SendRequest` (pilot G1) |

Ownership note for the parent: E1/E2's engine half lands wherever the tools baseline merges (T5's lane owns that checkout); E3–E6 are integration-repo files (C4's lane). No migration and no CLI surface are touched, so C4's migration ownership is unaffected.

## 7. Oracle and the one test per risky boundary

**Oracle O1 — binding before the worker can run (unit, in-process, no editor):** with no binding for a session, `EditorOffered` is false, the decl gate excludes the tool, and a model-emitted call yields the canned decline with **no intent row and no pending record**; after `bind`, one intent → **exactly one** pending; after `unbind` or injected-clock TTL expiry, the next call is declined again and the relay refuses in-flight `Run` at its gate. Determinism: the injected clock makes TTL expiry a function call, not a sleep.

| # | Risky boundary | Test (deterministic, unit unless noted) |
|---|---|---|
| T1 | decl gate | O1: no bind → tool absent from `toolDecls` and `offered=false`; decline leaves zero engine/relay state |
| T2 | one exact admission | bind + intent → exactly one pending, delivered exactly once (second poll sees nothing); duplicate result POST reports the recorded outcome |
| T3 | token pairing (cross-session misuse) | result/delivery with wrong token → refused, pending intact; session B's token against A's callID → 403/409; B's live poll never contains A's pending |
| T4 | Stop racing the wait | `engine.Cancel` during `relay.Call` → no result commit, pending dropped, late result POST → 409 (extends `internal/engine/cancel_test.go` harness) |
| T5 | unknown-outcome settlement | injected clock past the deadline after delivery → `interrupted` result; deadline **before** delivery → plain error result (the §5 distinction) |
| T6 | gateway recovery | fresh relay + stored intent (unsafe replay) → `interrupted`, no pending created, late bind cannot authorize the old intent (extends the existing `runTool` replay tests) |
| T7 | binding lifetime | unbind on turn terminal/Stop; TTL reclaim after simulated `acp` death; bind-after-bind with a different token → 409 |
| T8 | allowlist at the wire seam | a pending whose tool name ≠ `orchestrator_capabilities` (forced via unit) → error result with **zero** ACP frames sent (in-process `acp` executor test with a pipe harness, extending `cmd/arclet/acp_test.go:18,42`) |
| T9 | fixture-level | folds into pilot **F2/F4**: `mcp/connect`+`tools/call` transcript once-in-order; `session/load` after restart shows text-only replay, no `mcp/*` frames, fresh-offer requirement for a new call (pilot `b3-editor-tool-pilot.md:106-108`) |

## 8. Rejected alternatives

| Option | Why not |
|---|---|
| Durable pending-call queue in Postgres | invites exactly the replay this boundary must forbid (a recovered gateway would "helpfully" redeliver); the in-memory table + intent row already give crash-correct semantics via the replay rules |
| Session-ID-only authorization on relay ops | violates the task constraint directly; token pairing costs one field |
| Gateway → acp push (gateway needs a client to acp) | inverts the checked-in topology (`acp` is a client, `cmd/arclet/main.go:82-89`); would need acp-side servers and auth — a new service in all but name |
| Letting `acp` execute the tool opportunistically by scraping intents from `/live` | couples the front door to engine internals and makes delivery ordering implicit; explicit pending records keep one exact admission auditable |
| Streaming/held responses or a hijacked dedicated connection | §4 — killed by checked-in timeouts, or a second protocol for one call |
| Durable binding (binding row in DB) | persistent editor authority — explicitly forbidden by the task and the pilot's review note (`b3-editor-tool-pilot.md:93`) |

## 9. Confirmed vs gaps

**Confirmed (bytes cited above):** process split and socket properties; admission exactly-once and payload conflict; intent-before-run with no held transaction; Stop durability and the running-attempt cancel poller; the pinned tool loop's offer gate, canned decline, child-task spawn, and bounds; serial per-session execution; live-poll ride-along surface (`readLive` is in-memory-appendable after its DB read); `acp` EOF semantics ("ends the client wait, not durable work"); checked-in HTTP timeouts on both ends.

**Gaps for the parent / builders to close during implementation:**

- **GA1** — `acp.SendRequest[T]` wire dialect for `mcp/connect|message` (pilot G1, `b3-editor-tool-pilot.md:118`): unchanged by this design, still must be proven in the pipe fixture first.
- **GA2** — the engine half of E1 sits in files shared with the in-flight T5 tools lane; the merge order must route E1–E2 through that lane, not around it.
- **GA3** — TTL 120 s, deadline 30 s, and the 8 s per-MCP-message bound are unmeasured defaults (ADR house style); F2 measures the round trip, and the constants should be re-derived from that measurement before packaging.
- **GA4** — an editor call issued from a non-ACP front door (TUI/chat) in a bound session while the owning `acp` process is not streaming will sit undelivered until the deadline. Smallest-path ceiling, bounded and truthful (error result); a binding-scoped background poll is the upgrade path only if that case ever occurs in practice.

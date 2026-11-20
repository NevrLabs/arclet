# ACP text pilot

The first [Terminus cutover milestone](terminus-parity-inventory.md) starts with an isolated editor text turn. [ADR 0001 P8](../adr/0001-arclet-core.md#p8-front-doors) selects `coder/acp-go-sdk`; this pilot pins v0.20.0. `arclet acp` is a stdio client of the owner-only gateway socket. It does not start a gateway or open PostgreSQL itself.

## Admission and recovery

ACP v1 supports `initialize`, `session/new`, `session/prompt`, and the `session/cancel` notification. Only requests with a string or numeric ID can initialize, open a session, or admit a prompt. Frames must fit in 128 KiB including the newline; prompts must be text and fit in 16 KiB. Unsupported content cannot admit work. No tool or file access; client-supplied commands, system prompts and directory access are not honored. Only one active or unresolved turn is allowed per ACP session.

The adapter registers the generated request ID before the POST and never resubmits with another ID. On orderly disconnect or a broken stdout pipe, it prints `arclet history SESSION REQUEST` on stderr for unresolved turns; stdout stays ACP-only. Recovery IDs are cleared only after the full terminal `end_turn` or `cancelled` response is written. A successful write is not an editor acknowledgment. Disconnect and Ctrl-C/Esc in the TUI end the client wait, not the durable turn. ACP `session/load` and a persistent client journal are not implemented.

## Provisional text

`GET /session/{session}/{request}/live?attempt=1&offset=0` polls committed stream checkpoints for the exact request. Omit both cursor fields on the first poll. The response includes the request, task state and latest attempt number (`0` before the first attempt). For a running attempt, text is the next at most 4,096 Unicode code points; advance `offset` by the code points consumed. An attempt mismatch returns the new attempt number without a delta. A terminal response returns the canonical reply within the existing 65,536-character preview limit, irrespective of cursor; cancelled replies have no text. Unknown requests return 404.

ACP sends `agent_message_chunk` updates in order and delivers only the unseen suffix of a matching committed reply before `end_turn`. If the gateway retries after some text was shown, ACP emits a retry notice and suppresses the new attempt's provisional text. If the committed reply does not start with the original preview, ACP labels the replacement and sends the canonical reply; ACP v1 has no retraction operation. The TUI replaces its provisional view instead. Brief gateway outages keep the cursor; if the client itself exits, exact history is the recovery path, not resubmission. A cancelled ACP turn can leave already displayed provisional text in the editor; it never adds a committed reply to history.

## Stop

`POST /session/{session}/{request}/cancel` returns that admission's terminal state. Cancellation and final reply commit compete on the same PostgreSQL task row: cancellation wins with no reply, or returns the unchanged completed result when commit wins. A missing pair does not create or cancel work. With available storage, the worker observes the durable transition and cancels the provider context within the existing cancellation deadline. This does not undo external effects.

Use ACP `session/cancel` for the connection's active prompt, `arclet cancel SESSION REQUEST` for an exact ID, or Ctrl-X while the TUI is waiting. Stop received before the ACP admission acknowledgment is applied to that same ID after the POST returns. An unconfirmed Stop is not reported as `cancelled`; use the exact history lookup or repeat the exact cancel command. A Stop that arrives after a prompt frame was read but before that prompt is reserved (including while the previous reply is still being written) applies to that newest prompt. A `session/cancel` sent after an "admission unknown" or "result unconfirmed" error still durably cancels that exact ID, but no ACP response reports it and the session stays blocked; use the exact history lookup. A request-form `session/cancel` (with an `id`) gets a method-not-found error.

Clients poll `/live` every 250 ms and the engine samples cancellation on its own short interval; ADR P2 calls for in-process push plus NOTIFY, deferred until many clients watch at once. Arclet requires a UTF-8 PostgreSQL database: `/live` offsets count code points, and the gateway refuses other encodings at startup. A cancelled turn is stored as a `done` task whose result is `{"cancelled": true}`; binaries older than this change show it as an empty completed reply, so the record shape is versioned with the schema migrations (backlog A7).

See the [stream fixture receipts](../spikes/2026-11-20-stream/README.md) for disposable PostgreSQL 18 and loopback stub verification. Real T3 client acceptance, Linux runtime and ACP history replay remain separate gates; no live Terminus changes.

# ADR 0014: Keep replayed tool cards on the ACP session

**Status:** accepted after independent design review on `6ce11561933123e6c5b8a05176c31f2b328b36c4`.

## Context

During history replay, [`replayToolCards`](../../cmd/arclet/toolcards.go) emits the saved tool-card state. Only the unresolved request selected for recovery is eligible to hand that state to the live poller. The [ACP adapter](../../cmd/arclet/acp.go) already reserves that exact request on its connection-local session and starts approval recovery only after writing the load response. Yet the card handoff uses a process-wide map keyed by pilot and turn, with a connection-cancellation callback to remove each unconsumed entry.

## Proposal

Keep a single pending card handoff on the existing `acpSession`, guarded by `acpPilot.mu`. Store the card map only while the session is loading and its reserved request matches. At stream entry, consume the map once only for the exact session and request. Preserve the lookup and consume semantics for all current stream callers; do not add a new path to recover other unresolved turns. Confirm that the pending map cannot outlive its request or be reused by another request. Keep notification emission outside the lock.

The production write set is [`acp.go`](../../cmd/arclet/acp.go) and [`toolcards.go`](../../cmd/arclet/toolcards.go). Check `state.request == ref.Request` under `mu` at both store and consume. Refuse to store after connection cancellation so a late replay cannot repopulate the field after close cleanup. Inspect the exact clear sites in `acpStreams.Write`, `recoverApproval`, and `closeConnection`, and verify that neither `markStop` nor `startStop` clears it. Use existing ACP load/Stop tests and the full gate as regression coverage; the handoff fixture itself does not drive those clear sites or the final Stop poll. `loadSession` selects the first unresolved request before replaying the page; a failed partial replay can leave the session loading, but only a successfully written load response starts recovery. `recoverApproval` can decline to stream and leave the request reserved. Keep that reservation and its unconsumed card state until retirement or connection close. When the stream takes the map, it owns it exclusively, including the final poll after a captured Stop. Clear pending cards on both exact-request retirement paths (prompt response write and recovered approval completion) and on connection close under `mu`; a fresh prompt already requires an empty reservation. Do not clear at Stop capture, which does not retire the request. A load failure that removes the session needs no separate card cleanup.

Delete the global map, its composite key and its per-entry cancellation callback. Do not change how cards are fetched, replayed, advanced, or identified on the wire. Do not change load completion, approval, Stop, editor relay, or durable state.

## Alternatives

- Retain the global map: behavior works, but lifecycle and synchronization sit outside the module that owns the reservation.
- Move the same keyed map onto the pilot: removes global state but retains a second index over session and request. Use the existing reservation instead, provided request retirement and partial replay semantics are preserved.
- Pass the map through load-result metadata: couples a private presentation detail to response writing and risks exposing it on the wire.

## Verification

Run [`TestACPReplayedCardHandoff`](../../cmd/arclet/toolcards_handoff_test.go) on the unchanged tree and the candidate. It exercises replay and polling through the production adapter methods with synthetic gateway snapshots and a real SDK notification encoder: two pilots can use the same session, request and card IDs; only the exact match receives the replay state; and a second consumption starts from an empty map. A disposable control that drops the loaded card state must emit a duplicate start for the exact match. A second control that stores unconditionally must fail for settled history, a different reserved request, and replay after loading clears. Keep the existing ACP load/Stop tests and shared gate. This fixture does not establish load-response scheduling or live approval authorization.

## Frozen fixture replay

The [cards](../spikes/2026-11-25-cards/run-tool-cards.sh) manifest binds the source census, and the [cards Stop](../spikes/2026-11-26-cards-stop/run-cards-stop.sh) runner pins both production files. The [model picker](../spikes/2026-11-25-a9s2/run-model-picker.sh), [write default](../spikes/2026-11-25-wd/run-write-default.sh), and [context meter](../spikes/2026-11-26-c1-meter/run-context-meter.sh) runners also pin `acp.go`. The cards Stop and context-meter `acp.go` pins already differ from `6ce1156`; they predate both this slice and the AG-06 session-listing change. Tree-wide manifests, including [E5 soak](../spikes/2026-11-25-e5/run-soak.sh) and full gates, also cover these sources. The standalone [C9 run-tests runner](../spikes/2026-11-25-c9/run-run-tests.sh) pins the compiled binary separately, not these Go files in its seven-file manifest; requalifying a binary built from this slice requires a new binary pin. Keep historical runs on their original inputs. Rebind only for a new replay, following [ADR 0006](0006-exact-go-toolchain.md#frozen-fixture-replay) for toolchain selection.

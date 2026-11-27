# Tool-cards Stop coverage review (cards-stop fixture) — 2026-11-26

> STATUS: COMPLETE

Cross-family review (GLM Flash) of the owner GREEN coverage fixture closing the open Major of [acp-tool-cards-impl-review.md](acp-tool-cards-impl-review.md) §7 — design order 4 ([acp-tool-cards-design.md:45](acp-tool-cards-design.md:45)): Stop after a visible card had no runtime evidence. Report-only; no builds, gate runs or network were used.

## Bind

All pins verified on `integration/w2` @ c2d9f21b: smoke `4b95369a…`, runner `1b1e949d…`, receipt `cards-stop-green-owner-3.log` `9cd67dfe…` (4/4 PASS). `run-cards-stop.sh --manifest` reproduces `pins=119 normalized-manifest=4cc85004…` on the current tree. Owner-3 is the receipt of record: its template pin equals the current smoke bytes, its `gate.sh` pin equals the current runner bytes, and all six locally-readable receipt pins re-hash with zero drift.

## Receipt census and lineage (mechanical, from the logs' own `PASS:/FAIL:` grammar)

- owner-1 (author bytes `3e0ba709…`): 1 PASS / 2 FAIL — both Stop arms died in the custody decode (`invalid JSON`) before any assertion ran; reload not reached.
- owner-2 (`39e5c2c6…`, fix 1 applied): 2 PASS / 1 FAIL — settled passed immediately; active failed `child attempts: got 0, want 1`.
- owner-3 (`4b95369a…`, fix 2 applied): **4 PASS / 0 FAIL / 0 SKIP** + 1 EVIDENCE line. Every product/doc pin is byte-identical across all three receipts — the two repairs touched fixture bytes only.

## Arm grades (Blocker/Major/Minor at file:line)

No arm passes vacuously: verdicts come from independent SQL (`snapshot()`/`CUSTODY` on a separate psql connection) or exact file bytes, never the product's own reply alone; each arm's assertions fail if the cited behavior regresses.

- **composed-control** — control, not a Stop arm: re-runs the adopted composed oracle (shared module pinned `0ed8f6f2…`) against the same binary, so the Stop arms cannot be satisfied by setup alone. PASS.
- **stop-active-card** — [cards_stop_smoke.py:240](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:240). The `session/cancel` reply must carry `stopReason:"cancelled"` plus the `_meta` turn identity ([214-215](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:214)) — the m3 stopResult path [acp.go:1323-1337](../../cmd/arclet/acp.go:1323) with the receipt↔snapshot match at [acp.go:1331](../../cmd/arclet/acp.go:1331); a non-terminal card errors the reply via the terminal gate [toolcards.go:128-134](../../cmd/arclet/toolcards.go:128); `verify_card` demands exactly one terminal `failed` card for the same start ID ([222-225](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:222), [296](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:296)). Durable effect is asserted independently — no intent, no undo, no stored answer/approval, bytes and timestamps unchanged ([286-303](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:286)); without the lock the edit would commit and the unsettled-state assertions at [251-253](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:251) would fail, so the barrier is load-bearing. No pipe-closure verdict: zero frames after the reply, zero permission requests through EOF.
- **stop-after-settled-card** — [cards_stop_smoke.py:268](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:268), against a root genuinely live (the provider's final response is held open with no SSE end, [117-121](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:117)). The completed card must keep its settled write through Stop: intent+undo rows with exact before/after digests survive unchanged ([177-183](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:177), [290-291](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:290)), child/attempt equality proves Stop rewrote nothing ([282-283](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:282)), no card re-emission ([284](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:284)), bytes still AFTER.
- **reload-after-stop** — [cards_stop_smoke.py:306](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:306). Reconnect re-projects the same failed card ID, replays the original prompt before the card, makes zero provider requests, and leaves snapshot/bytes/timestamps identical — the cancelled record is durable across reconnect.

## Lock barrier soundness

Sound. The holder is a distinct backend (`application_name=cards_stop_holder`) taking `LOCK TABLE arclet_core.intent IN ACCESS EXCLUSIVE` only after the first provider open ([62-85](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:62)), so admission/context assembly is not the waiter. The waiter is proven, not assumed: `blocked_edit` matches the gateway's backend on wait event, a not-granted AccessShareLock on `arclet_core.intent`, query text equal to the exact edit SELECT ([26](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:26) = [workspace_undo.go:130](../../internal/engine/workspace_undo.go:130)), and the holder PID in `pg_blocking_pids` ([88-95](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:88)). Release is checked, not hoped: `holder_pid == holder` after the durable Stop proof ([264-266](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:264)), rollback in `finally` with exit-0 and zero-stderr checks ([77-85](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:77)).

## Owner test-only fixes — neither loosened an assertion

1. **`to_jsonb` wrap** ([30-37](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:30)): encoding-only repair of the independent read (psql prints `jsonb[]` literals, not JSON). The same rows and fields are asserted ([153-164](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:153)); owner-1 failed at decode before any assertion ran and owner-2 passed the settled arm unchanged — behavior-neutral, if anything stricter (the read now decodes at all).
2. **Blocked-SELECT wait before custody** ([247-249](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:247)): adds a precondition, removes nothing. The race is real: the card is projected when the child row exists, while pick commits the attempt row later ([engine.go:1089-1096](../../internal/engine/engine.go:1089)). The same wait is reused as the pre-Stop barrier requiring exactly one waiter ([258-259](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:258)); custody still demands exactly one running attempt.

## Findings

- **Minor** — [cards_stop_smoke.py:354](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:354): reload coverage exists only for the cancelled-in-flight case; there is no reload arm after a settled-written Stop. Not gating: completed-card reload projection is already covered by the adopted load-replay arm, and settled journal retention is proven directly.
- **Minor** — [cards_stop_smoke.py:257](../spikes/2026-11-26-cards-stop/cards_stop_smoke.py:257): the 0.55 s unchanged-update sample is a heuristic delay (disclosed in-file; the exact blocked SELECT, not the delay, is the barrier). No action.

## Verdict

**GO.** The impl-review §7 Major (order 4 Stop clause unexercised) is closed: the fixture sends `session/cancel` after a visible card and produces runtime evidence for all three cited sites (stopResult emission, receipt↔snapshot match, emit terminal gate), and exceeds the ask with the settled-card and reload arms. No blockers, no Majors; the two Minors above are coverage polish.
REPORT docs/plans/cards-stop-coverage-review.md sha256 08cc0c6f79d73ff19c5572311873e0e233ece41ef7ae83968920f8c345b6d111 VERDICT GO

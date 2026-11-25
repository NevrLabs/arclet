# B2: T3 Code text and reopen

Run the same T3 nightly as the available Terminus CLI, but in a disposable MacBook data directory with a fresh PostgreSQL 18 cluster and loopback model fixture. No production T3 or Hermes configuration, credentials, or state. This checks T3's real `acpRegistry` consumer via CLI, not desktop rendering, Stop, or a paid model route.

Pass: launch an Arclet thread and see the exact first reply in T3; restart the scratch T3 server, send to the same thread, and see the second reply which the fixture will only return with the original context. The database must contain exactly two admissions in one Arclet session, and the T3 transcript must contain each prompt/reply once, in order.

```sh
python3 scripts/macbook-gate.py --timeout 540 \
  --include docs/spikes/2026-11-21-t3/check-t3.py \
  --out docs/spikes/2026-11-21-t3/fixture-rerun.log -- \
  python3 docs/spikes/2026-11-21-t3/check-t3.py
```

**Partial pass.** The [green receipt](fixture-t3-user-request.log) exited `0` with 50 matching source pins, SHA-256 `69a2bb80e3aaf5a32a1fd907282508fd05ba5be6522865626293c25b9a46a70f`. The real T3 CLI read `one`, then `acp-two` from the same thread after a T3 server restart. Its transcript contained the four expected messages once, in order. PostgreSQL recorded two admissions in one Arclet session and the stub observed two model calls; it required the byte-identical first user message and assistant reply as context for the second. This does not trace which ACP load method T3 chose or prove desktop streaming, Stop, or rendering.

The [first run](fixture.log) stopped at startup (`--port 0` is rejected by this T3 version). The [second](fixture-positive-port.log) timed out downloading the archive. With a verified archive and working T3 server, the [original stub rejected the first turn](fixture-diagnostic.log); [a stricter full-envelope matcher also rejected it](fixture-t3-envelope.log). The green fixture matches T3's user-request block and still verifies the full prior provider message, without changing Arclet or T3 production code. `ARCLET_T3_ARCHIVE` can point to the previously downloaded archive on the MacBook; it is still checksum-verified.

## Browser acceptance

`ARCLET_T3_BROWSER=1` adds a check of the shipped T3 web client using Playwright and Chrome on the MacBook. Use `/usr/bin/python3` on that host, where Playwright is installed. The [browser receipt](browser-paragraph.log) exited `0` with 50 matching source pins. After T3 restarted, the web client reopened the original thread and showed each earlier reply once. The ACP trace observed `session/load`. A provisional paragraph rendered before the loopback provider finished; **Stop generation** sent exactly one ACP cancel, and PostgreSQL recorded cancellation with no committed assistant reply. The same thread continued with four admissions in one Arclet session and no cancelled turn in the model context. T3 can retain the already displayed provisional text beside its “Stopped by user” marker; that is not a committed Arclet reply.

The [unterminated-text control](browser-websocket-trace.log) passed reopen, Stop, and continuation, but failed visible streaming: Arclet checkpointed the text and emitted the ACP update; Chrome saw no WebSocket frame carrying it. T3 defaults to paragraph streaming and buffers incomplete Markdown paragraphs. Adding a blank-line boundary to the synthetic stream made it visible before completion, with no production code or settings changes. Screenshots: [streaming and Stop](t3-browser-streaming.png), [continued after Stop](t3-browser-continued.png). This is browser evidence, not Electron-specific desktop acceptance or raw token streaming.

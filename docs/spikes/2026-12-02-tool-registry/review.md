# Tool registry slice — independent review (1a)

Subject: NevrLabs/arclet `f8061c72fe6baf2b9e74f469e52f931eb420e594` (`feat/tool-registry`), parent `7a31da5` (origin/main)
Worktree: `/home/rpw/work/arclet-tool-registry` (HEAD = f8061c7, clean)
Reviewer: Terminus (review sub-agent). Report only — no edits, commits, gates or sub-agents. Static review of the committed blobs; `go` was not executed (host guard).

Evidence checked: `docs/spikes/2026-12-02-tool-registry/full-gate.log` sha256 `49cf75f1d620457442331653204ac41c9511b7a4020bc88e7ea2520c0d6a5dd2` (matches brief; 0 `FAIL` lines, `exit=0`). `baseline-red.log` shows the three new `cmd/arclet` tests RED on the parent; `focused-3.log` GREEN on the commit.

Line references are to the f8061c7 blobs (`git show f8061c7:<path>`).

## Summary

The slice does what was asked. The safety invariant holds by construction: offers are bound to the catalog digest through `Tool.Scope` (`internal/tools/mcp_stdio.go:488`), dispatch re-resolves against one snapshot per call and refuses on authority mismatch (`internal/engine/conversation.go:1302-1303`, `internal/engine/run.go:639,695-699`), and the withdraw→swap window is closed at the peer: `Withdraw` retires the peer before anything else (`mcp_stdio.go:352-359`) and `call` refuses before any pipe write (`mcp_stdio.go:515-517,575-577`). Process custody is sound — I could not construct a two-live-peers or leak path.

One real gap: the `ErrMCPWithdrawn` path that makes the withdraw→swap window settle as `interrupted` has zero test coverage; deleting it keeps the gate green. Everything else is minor/nit.

## Findings

### Reconcile (`cmd/arclet/tool_sources.go`)

**R1 — Withdraw→swap window is safe in effect, not literally "without invoking Run" — verified, no action.**
Between `active.peer.Withdraw()` (`tool_sources.go:185`) and `SetMCPTools(next)` (`:232`) the old snapshot is still published. A child spawned in that window carries the OLD authority, passes `allowed` at `run.go:639` because `tool` was resolved from the old snapshot, commits an intent (`run.go:677`) and enters `tool.Run` (`run.go:713`). But `MCPStdio.call` refuses before any byte reaches the peer: `admission()` returns `context.Cause(s.stop)` = `ErrMCPWithdrawn` (`mcp_stdio.go:515-517`), and if the peer was retired between `begin()` and the write, `p.write` maps it to `ErrMCPUnavailable` → `ErrMCPWithdrawn` (`mcp_stdio.go:575-577`, `:877-880`). `runTool` settles `Done(interruptedResult)` (`run.go:726-728`); a later replay refuses under the new/absent authority and yields the same `interrupted`. Window length ≈ Close (≥500 ms graceful + ≤1 s reap) + discovery (≤2 s) per stale source, serially, under `r.mu`. Acceptable for a thin gateway.

**R2 — Process custody: one live peer per source, no leak path found — verified.**
- `s.peer` is now assigned under `admission` (`mcp_stdio.go:386-387`); `Withdraw` takes `admission` (`:353`), so it can never retire the previous peer while `discover`/`ready` is publishing a replacement, and it always retires the *current* peer.
- Stale source: `Withdraw` → `Close` waits for the call slot and `<-cleaned` (`:363-373`). If `cleanupErr != nil` the entry stays with `tools:nil` (`tool_sources.go:191-196`), the start loop skips it (`:200-202`), its old tools are already absent from `next` (`:181-184`), so nothing is offered and nothing new is started until a later refresh reaps it.
- Start failure with unconfirmed cleanup hands custody back (`mcp_stdio.go:333-336`) and reconcile keeps it (`tool_sources.go:222-225`). Clean failure returns `nil,nil,err` → nothing to keep.
- `CheckMCPTools` rejection closes the new peer and keeps custody only when that close fails (`:211-225`).
- Gateway stop: `stopRegistry()` → `cancelWorker()` → `registry.stopAdmission()` → `<-done` → deferred `registry.close()` (`main.go:1085-1088`, `:851-855`). `registry.close()` joins every `Close()` error, so the test cleanup's `stepMust(t, <-done)` (`tool_sources_test.go:175`) does prove all peers reaped.

**R3 — `SetMCPTools` failure leaves registry ahead of snapshot — nit.**
`tool_sources.go:232-234` returns after `r.running` already holds the new peers and the old ones are withdrawn/closed; the engine would keep the old snapshot until the next refresh. Unreachable today: `CheckMCPTools(next)` at `:211` validated the identical map against the immutable `e.Tools` (`run.go:530-554`), and `SetMCPTools` only repeats that check. If a future check becomes stateful (per-session policy is listed as follow-up), either publish before mutating `running` or make this path roll the new peers back.

**R4 — Blocking under `r.mu` — nit.** `reconcile` holds the lock across the DB read, each stale peer's close (slot wait ≤ ~5 s if a sent call is mid-read + 500 ms graceful + ≤1 s reap) and sequential discovery (≤2 s per new source). `stopAdmission()`/`close()` wait on the same lock, bounded by the 2-minute request deadline; after `stopRegistry()` later discoveries fail fast via `s.gateway.Err()` (`mcp_stdio.go:342,380`). The ponytail comment at `:151` already names the ceiling.

### `internal/tools/mcp_stdio.go`

**M1 — Withdraw vs in-flight sent read — verified.** `Withdraw` retires first (`:352-359`), so a sent read sees `<-p.failed` → `errMCPIO` → `ErrMCPPeerLost` (`:567-572`) → `interruptSelf` (`run.go:724-725`), never a resend. First `CancelCause` wins, so a later `StopAdmission`/`close` cannot relabel a withdrawal as drain.

**M2 — Withdrawn-then-drained source reports `ErrMCPWithdrawn`, not `ErrMCPDrain` — nit.** Unsent call → `Done(interrupted)` instead of `drain()` (`run.go:722-728`). Same end state as a replay would produce under the changed definition; fine.

**M3 — `ErrMCPWithdrawn` path has zero coverage — major.**
No test calls `Withdraw()`; `ErrMCPWithdrawn` appears only in production code (`run.go:605,726`; `mcp_stdio.go:355,575-576`). `TestToolSourceRefreshLiveSession` swaps *before* the model replies ("change-live" → authority mismatch → `tool not offered`, `tool_sources_test.go:245-249`) and withdraws *after* the call was sent ("remove-live" → `ErrMCPPeerLost`, `:256-263`). Neither enters R1's window. Deleting `run.go:726-728` or `mcp_stdio.go:575-577` keeps the gate green and turns the in-window result into a plain `{"error":"mcp_unavailable"}` — not a safety breach (nothing is dispatched), but the spec'd "settles as not-offered/interrupted" outcome for the window is unpinned.
Fix (≈15 lines, fixture already exists in `tool_sources_test.go:23-69`): start the fixture via `tools.StartMCPStdio`, call `Withdraw()`, then `tool.Run(ctx, "{}", "")` → `errors.Is(err, engine.ErrMCPWithdrawn)` and no `call` line in the trace. Optionally a second arm that spawns the child under the old authority before `SetMCPTools` and asserts `{"interrupted": true}`.

### Readers of `e.Tools`

**T1 — all dispatch readers go through the snapshot; the two direct readers are built-in-only — verified.**
`registeredTool` (`run.go:574-579`) is used at `run.go:634`, `conversation.go:1302`, `engine.go:1132,1659`, `workspace_write.go:792,868`; `toolDecls` takes one snapshot per model step (`conversation.go:207-214`). Direct readers: `conversation.go:1441` only tests `tool.write != nil` (MCP tools never set `write`); `workspace_undo.go:537` is explicitly gated `tool.MCPValidate == nil` for workspace tool cards; `CheckMCPTools` counting `e.Tools` directly (`run.go:543`) is correct for built-ins and a superset of what `toolDecls` can offer (`write != nil` counted even when disabled, `runTests` counted even when unqualified). No reader needs MCP visibility.

**T2 — one step can straddle a swap — nit.** `registeredTool` is called once per model tool-call in the dispatch loop (`conversation.go:1302`), so call A may resolve from the old snapshot and call B from the new one. Harmless: each child's authority is bound individually against `Offered` and re-verified in `runTool`.

### Security

**S1 — refresh endpoint is owner-only — verified.** Served only on the Unix socket bound under `umask 0077` (`main.go:858-860`), `ConnContext: approvalConnContext` requires `SO_PEERCRED` euid == gateway euid on HTTP/1 (`main.go:1074,1101-1138`), handler requires the peer binding and `ProtoMajor == 1` (`tool_sources.go:274-277`), empty body, no query string (`:279-283`); mux pattern is `POST /tools/refresh` only (`main.go:869`). Same gate as approval routes. Results/errors carry sentinel strings only (`:226`, `logStartup :263-268`).

**S2 — validation not weaker — verified.** Source name tightened to `^[a-z0-9-]{1,32}$` (`mcp_stdio.go:34`), mirrored by the DB CHECK (`0015_tool_source.sql:2`) and re-validated for every row read from the DB (`parseMCPConfig :180`). `server` removed from the accepted fields (`:185`), so the alias prefix can only come from the row name. Compact config ≤16 KiB, raw ≤32 KiB to absorb JSONB whitespace (`:178-181`) — the raw-only slack is whitespace-only; `mcpPath`, `env_allow`, `ARCLET_`/`PG` bans and the ≥1-safe-tool rule are unchanged. Aliases from different sources stay disjoint because `_` is excluded from source names (`tool_sources.go:209`; `mcpToolName` still allows `_`, but the first `_` after `mcp__` is unambiguous).

**S3 — declaration ceilings relaxed without measurement — minor.** MCP tools 8 → up to ~30 (total 32 incl. the reserved editor slot, `run.go:539-550`) and MCP declaration bytes 4 KiB → 32 KiB (`:550`), both labelled unmeasured. Count matches `maxToolsInput = 32` (`internal/openai/client.go:72`); bytes are only caught later by the per-turn `context_budget_exceeded` refusal (`conversation.go:728-733`) — an operator who loads large tools gets every turn refused at request time rather than a rejected `SetMCPTools`. Measure against the pinned provider or keep 4 KiB until then.

### Tests

**E1 — invariant test is real, not vacuous — verified.** `TestMCPRegistryRejectsStaleChildAuthority` (`mcp_registry_test.go:11-65`) binds the OLD authority into the spawned child first (`:47`), then swaps to a tool with the same `Version` and only `Scope` changed (`:23-25`) — so the digest binding is the thing proven — and asserts 0 invocations, 0 intents, `tool not offered`, and the next step's authority (`:54-62`), for both changed and removed.

**E2 — live refresh in an open session is real — verified.** `TestToolSourceRefreshLiveSession` continues the *same* turn (`add-live`) and requires its next step to carry the new description (`tool_sources_test.go:243`); the extra no-op `refresh` plus the exact trace `start old\nstart new\n` (`:241,:252`) pins unchanged-keeps-running; `rm` during a blocked in-flight call yields exactly one `call new` and `interrupted` (`:258-263`); cleanup requires `serve` to return nil (`:175`), which `registry.close()` makes depend on every peer reaping. `TestToolSourceFailureIsolated` proves a failing source is reported while the healthy one loads (`:266-278`). `TestMCPRegistryDeclarationBoundsAndCollisions` pins 32/33, collisions on builtin/editor/`write_file`, oversize, and failed-swap-leaves-registry-intact.

**E3 — M3 above.**

**E4 — untested but acceptable — nit.** Concurrent refresh serialization (mutex is trivially correct), `serveRefresh` 400/404 arms, custody handback on cleanup failure (hard to fixture).

### Scope creep / dead code

None. `docs/plans/soak.py` and `preview-smoke.py` changes are required for migration 0015 and the new CLI path. `arclet_core.tool_source.updated_at` (`0015:4`) is written, never read — harmless audit column. The D4 spike fixture (`docs/spikes/d4-mcp-stdio/run-fixture.sh`, `mcp_stdio_test.go.in`) still targets `ARCLET_MCP_STDIO` and the old `StartMCPStdio(ctx, raw)` signature — dated evidence, leave as is. No in-gate MCP test existed before this slice, so nothing was lost.

### Startup ordering — nit

`registry.logStartup` runs before `net.Listen` (`main.go:856-859`), so `serve` delays accepting by up to ~3 s per broken source (2 s discovery + ≤1 s reap). `tools add` issued in that window prints "saved; applies at next start" although the startup reconcile may already have read the rows. Harmless; next refresh fixes it.

## Verdict

GO with fixes:
- **M3 (major):** add a test that pins `ErrMCPWithdrawn` — `Withdraw()` on a started fixture peer, then `tool.Run` → `errors.Is(err, ErrMCPWithdrawn)`, trace shows no `call` line; optionally the pre-swap child → `{"interrupted": true}` arm.
- **S3 (minor):** either measure the 32 KiB / ~30-tool MCP declaration ceiling against the pinned provider or keep the previous 4 KiB until measured.

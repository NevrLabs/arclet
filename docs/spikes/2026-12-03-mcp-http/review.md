# Arclet slice 1c review (r2): HTTP MCP sources + list_changed

> STATUS: COMPLETE

- Reviewer: Terminus (opus). It's a different model family from the GPT builder, and it took over after the GLM review (r1) lost its gateway connection after only writing the bind table.
- Checkout: /home/rpw/work/arclet-mcp-http, branch `feat/mcp-http`. The reviewed head is `9e897b1`, and `1856426` + `c00df16` add only the tests below.
- Method: I read the full diff `2e1cccf..9e897b1` and checked the main guards by deleting them on throwaway branches (mutants) and running the tests on CI.

## Findings

### 1. Credential custody: holds
- The token is fetched on each request through `secrets.Resolve(name, endpoint)` ([mcp_http.go:70](../../../internal/tools/mcp_http.go:70)), so a token saved for another site is refused before anything is sent. The `other-origin` test checks this: the server receives 0 requests.
- Redirects are never followed. `CheckRedirect` returns `ErrUseLastResponse`, and any non-200 reply then counts as a protocol error.
  - **Gap (fixed):** only a 307 redirect was tested. A 303 is the dangerous case, because net/http re-sends it as a GET with no body even when `GetBody` is nil. I added a `see-other` test.
- The transport sets no `Proxy`, so `HTTPS_PROXY` from the environment can't redirect traffic.
- Plain http is checked again when connecting: the dialer refuses any address that isn't loopback. This also covers `localhost` resolving somewhere else.
- Config and output:
  - The token is never stored in the tool source config. The catalog fingerprint includes only the token's name.
  - `tools list` prints only the source name and transport.
  - Every error is a fixed, generic string.
- A user name or fragment in the URL is refused by `ParseProviderEndpoint`. The query-string refusal is the builder's addition and had no test; **I added `?key=x` to the refusal test.**

### 2. Exactly-once: holds
- `req.GetBody = nil` ([mcp_http.go:88](../../../internal/tools/mcp_http.go:88)). A POST with a body and no `GetBody` cannot be retried by `http.Transport`, and with redirects blocked net/http has no other way to resend the body.
- The connection state decides what a failure means ([mcp_http.go:101-109](../../../internal/tools/mcp_http.go:101)):
  - A failure before a connection exists means nothing was sent, so the call is refused (`unavailable`).
  - After that, a failure, a timeout or any 5xx reply means the request may have arrived, so the call ends as `interrupted` (peer lost).
  - This is conservative. A dead reused keep-alive connection also ends as `interrupted` when it could have been `unavailable`. That loses availability, never safety.
- If the server reports an expired session (404) during `tools/call`, Arclet reconnects for the next call, marks this call peer-lost, and never re-sends it ([mcp_stdio.go:741](../../../internal/tools/mcp_stdio.go:741)). Only `tools/list` is retried after reconnecting.
- Withdrawing a source cancels a call already on the wire through `cancelCall`, and that call settles as `interrupted`.
- `MCPNoReplay` stores the call's intent as `unsafe` ([run.go:721](../../../internal/engine/run.go:721)), so after a crash the call is never run again, even for a tool marked `safe`.
  - **Gap (fixed):** no test covered this. I added a `TestReplay` case, "HTTP MCP safe tool never reruns".

### 3. Old offers can't run on a new tool list: holds
- Each tool's identity includes a fingerprint over url, token name, revision, policy and catalog. Every call checks it against the source's current fingerprint while holding the call slot ([mcp_stdio.go:700](../../../internal/tools/mcp_stdio.go:700)). The engine's existing identity check (from 1a) is a second layer.
- `Refresh` waits for any running call to finish, re-lists, and publishes the new list before the fingerprint changes.
  - `pending` stops new calls while a requested re-list hasn't run yet.
  - `changed()` is limited to one waiting re-list: the change channel holds one slot, plus the `pending` flag.
- No deadlocks: every path takes the locks in the same order (`r.mu`, then `slot`, then `admission`). `changed()` only takes `admission`.
- An unchanged list does nothing: there is an early return when the fingerprint matches. `StdioListChanged/old` checks that the trace shows no restart.

### 4. Parsing limits: holds
- JSON reply bodies are capped at `LimitReader(mcpFrameLimit+1)`.
- SSE: each line is capped by the scanner buffer (`mcpFrameLimit+8`), and each event's total size is checked before it's added.
- Response headers are capped at `MaxResponseHeaderBytes`.
- A stream that keeps sending notifications is stopped by the call's 4 s limit, or 2 s for initialize and list.
- A reply to the wrong id is ignored. A stream that ends without the matching reply counts as peer lost.

### 5. Regressions: none found
- The stdio fingerprint is unchanged: same fields, same `arclet-mcp-catalog/v1` prefix. Existing stdio sources keep their tool identity.
- `parseStdio` keeps the same field list and checks. A config with both `url` and `command` is refused (only `url`, `secret`, `revision` and `tools` are allowed with `url`).
- The stdio catalog-mismatch check moved from `ready()` to `call()`, before any send, with the same outcome.
- The only engine change is the intent's replay value for HTTP tools. The tool policy and approvals from 1b are untouched.

### 6. Test quality: holds after fixes
Each throwaway branch deletes one guard; the matching focused CI run must fail.

| Guard removed | Killed by | Run | Result |
|---|---|---|---|
| `CheckRedirect` (follow redirects) | `TestToolSourceHTTPRefusals/see-other` (new) | [47043386339](https://github.com/NevrLabs/arclet/actions/runs/47043386339) | FAIL: 1 request reached the redirect target |
| query-string refusal | `TestToolSourceHTTPRefusals/invalid-config` (new `?key=x`) | [47043390095](https://github.com/NevrLabs/arclet/actions/runs/47043390095) | FAIL |
| `MCPNoReplay` → `unsafe` intent | `TestReplay/HTTP_MCP_safe_tool_never_reruns` (new) | [47043394416](https://github.com/NevrLabs/arclet/actions/runs/47043394416) | FAIL: invocations = 2, want 1 |
| per-call fingerprint check `s.digest != digest` | none of the existing HTTP or stdio tests ([47043760545](https://github.com/NevrLabs/arclet/actions/runs/47043760545) passed); added `TestMCPSourceRefreshFencesAdmittedCall` | [47044069555](https://github.com/NevrLabs/arclet/actions/runs/47044069555) | FAIL: stale call reached the peer (1 call) |

- The fingerprint check was the real gap. The engine's offer check normally catches a stale offer first, so the source-level guard, which covers a call admitted just before a refresh, had no test.
- The new tests pass on the real branch: [47043765891](https://github.com/NevrLabs/arclet/actions/runs/47043765891) (`TestReplay` + `TestToolSource*`, 30 passes) and [47044034463](https://github.com/NevrLabs/arclet/actions/runs/47044034463).
- The full suite passed on `1856426` ([47043318636](https://github.com/NevrLabs/arclet/actions/runs/47043318636)).

### Minors (not blocking)
- **M1:** a failed re-list (for example the 2 s list timeout) withdraws the source until the next `arclet tools refresh` or restart ([tool_sources.go:331](../../../cmd/arclet/tool_sources.go:331)). This is the safe choice. An automatic retry can come later.
- **M2:** a server request inside an SSE reply (a JSON-RPC message with both `id` and `method`, such as `ping` or elicitation) is treated as a protocol error after the call may have run. The call settles as an error and is never re-sent. toolgw doesn't send these.
- **M3:** two full-suite runs failed in `TestSelfFence` and in `TestReviewStepRecovery/SIGKILL`. Neither test goes through code this slice changed: the lease and the review step are untouched, and the only engine change is the HTTP replay value. The margins were tight: in the failing runs the held transaction was cut at 507 ms and 535 ms against a 500 ms limit. This looks like CI runner timing. Recorded here so it can be tracked if it happens again.

## Verdict

VERDICT: GO (with the four added tests; Minors M1–M3 stay as they are)

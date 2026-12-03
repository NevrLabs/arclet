# Arclet slice 3a review: plain local tools

> STATUS: COMPLETE

- Reviewer: Terminus (opus), a different model family from the GPT builder.
- Branch `feat/tools-out-3a`, head `87e8332`.
- Method: read the full non-test diff `aac7da0..87e8332`; grepped every caller of `registeredTool`, `toolDecision`, `MCPValidate`/`ValidateArgs` and the removed name checks.

## Holds
- **MCP-ness comes from where a tool was found, not from having a validator.**
  - `registeredTool` returns `fromMCP` from the snapshot lookup ([run.go:595](../../../internal/engine/run.go:595)), and `toolDecls` does the same ([conversation.go:209](../../../internal/engine/conversation.go:209)).
  - Drain, exact-intent replay, MCP error mapping and default-ask ([tool_policy.go:81](../../../internal/engine/tool_policy.go:81)) all use that value.
  - RED [47057679426](https://github.com/NevrLabs/arclet/actions/runs/47057679426) showed the old rule failing: an MCP tool without a validator didn't ask.
- **The name checks are gone.**
  - No `sessionRecallName` or `isSessionChildTool` is left.
  - `TurnOnly` covers recall and the session tools; at baseline, `standalone` ran the tool once.
  - Raw-argument validation happens before JSONB for any tool with `ValidateArgs`; at baseline, `duplicate` created a child.
  - `ReplyLimit` keeps recall's measurement of the encoded reply; at baseline, `TestPlainToolReplyLimit` didn't omit.
- **Error replies are byte-identical.**
  - Recall and the session tools keep `{"error":"invalid arguments"}`.
  - MCP tools keep `mcp_invalid_arguments`.
  - `run_tests` sets `InvalidArgsReply: mcpInvalidArguments` explicitly, so its envelope is unchanged. It's also still dispatched before the generic validity check.
- **Recall is unchanged as seen from outside.** Name, scope/authority hash, schema, description, trust label, 16 KiB cap and the 2 s timeout stay the same. Install binding is now done once at startup by `BindHistorySearch` and rechecked on every call. Compatibility run [47060194610](https://github.com/NevrLabs/arclet/actions/runs/47060194610) passed 18 cases, the same as baseline [47059895369](https://github.com/NevrLabs/arclet/actions/runs/47059895369).
- **The no-replay fence is still in place.** Commit `87e8332` keys it on `MCPNoReplay` alone, which only the HTTP source sets.
- **Behavior changes, both safe:**
  - Replay of a `safe` intent whose stored args no longer validate now ends as `interrupted` instead of running.
  - Tool cards now look tools up through `registeredTool` and exclude MCP tools by provenance. That's equivalent today, because MCP aliases can't collide with the workspace tool names.
- **Gates:** focused [47059237836](https://github.com/NevrLabs/arclet/actions/runs/47059237836) and full [47059233712](https://github.com/NevrLabs/arclet/actions/runs/47059233712) passed on `87e8332`.
- **Size:** engine production code −156 / +90.

## Findings
None blocking.

- **m1:** `TestPlainToolRegistration` doesn't cover a local tool supplying its own `InvalidArgsReply`. `run_tests` and recall exercise it through their existing tests.

## Verdict

VERDICT: GO

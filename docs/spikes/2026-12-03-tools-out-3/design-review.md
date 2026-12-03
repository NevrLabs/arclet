# Slice 3 design review: tools out of the engine

> STATUS: COMPLETE

- Reviewer: Terminus (opus). The GLM review produced nothing in 32 minutes (no tool calls, no outline) and was cancelled, so the owner reviewed directly. GPT wrote the design.
- Design: [tools-out-design.md](../../plans/tools-out-design.md) sha256 `574ba5d9…6123`. 3a has since shipped as `v0.8.0`. Line anchors are against `a15b431`.

## Verdict per question
1. **The "C" verdicts for writes, memory and `run_tests` are justified, not inertia.** Spot-checked:
   - Writes rely on a journaled undo pre-image inserted with the intent. The generic intent can't hold it ([workspace_undo.go:207](../../../internal/engine/workspace_undo.go:207)).
   - Memory relies on a revision-bound review committed with the child's result and wake.
   - `run_tests` relies on a fenced release against Stop plus a verified empty cgroup.
   - Generic 1b/1c gives at-most-once dispatch, not any of these. Keep them local; move only their mechanics.
2. **3c as designed is not worth its cost; take option B.** An out-of-process read server needs:
   - a special bounded MCP profile for integer arguments and typed results;
   - root and inode binding across peer restarts;
   - card projection kept in the gateway;
   - a fixed name mapping;
   - 160–300 added lines.

   That buys no safety: the reads are already `os.Root`-confined and same-UID, and a stdio peer is not an OS boundary, as the design itself says. For a thin core, the useful part of 3c is the **binding**: a shared workspace identity, so writes and `run_tests` stop reading `e.Tools["read_file"].Scope` and `.WorkspaceKey`. Ship that and keep the readers as plain local tools.
3. **Caller identity: "keep caller-bound tools local" is correct.** toolgw binds its MCP session to an already authenticated invocation, and nothing carries the Arclet caller across. A signed `_meta` would be new trust plumbing with no current consumer.
4. **Order:** 3b (model-visible skill discovery) is a **new feature**, not a move. Skip it until someone asks (YAGNI; the design defaults it off anyway). Revised order:
   - **3c′** workspace binding;
   - **3d** sandbox package;
   - **3e** memory domain;
   - **3f** write mechanics.

   Each is independently shippable. 3d–3f are mostly code moves; their structural REDs ("no `Tool.runTests` / `Tool.memory` / `Tool.write`") fail at baseline for the right reason.

## Findings
- **Major (design §3c):** the 3c MCP read server adds surface for no safety gain. Fix: replace it with 3c′ (binding only), and remove `Tool.WorkspaceKey` plus the `e.Tools["read_file"]` lookups at [workspace_write.go:80](../../../internal/engine/workspace_write.go:80) and [run_tests.go:297](../../../internal/engine/run_tests.go:297).
- **Minor (design §3b):** drop 3b from slice 3.
- **Minor:** 3d–3f line estimates (650–1,050 moved) are large for single PRs. If a diff exceeds about 600 lines, split it into "move mechanics" and "remove the field".

## Verdict

VERDICT: GO with fixes (3c → 3c′ binding only; 3b dropped)

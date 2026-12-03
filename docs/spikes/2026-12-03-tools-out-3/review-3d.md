# Arclet slice 3d review: sandbox out of the engine

> STATUS: COMPLETE

- Reviewer: Terminus (opus), a different model family from the GPT builder.
- Branch `feat/tools-out-3d`, head `5064fb2`.
- Method:
  - read the full non-test diff `a9bf9b4..5064fb2` and the rename diff of `run_tests_linux.go`;
  - grepped every `.authority()` call site;
  - diffed the moved strict-JSON helpers against their originals.

## Holds
- **The Linux sandbox code moved without behavior changes.** The `run_tests_linux.go` rename is 90% similar. Every change is a rename (`errRunTestsCleanup`→`ErrCleanup`, `runTestsPlan`→`Plan`, `current`→`Current`, …). Confinement code isn't touched: mounts, namespaces, cgroup limits, kill and unlink.
- **Old intents still recover.** `sandbox.Plan` and `sandbox.Result` keep the same fields and JSON tags. `NewPlan` builds the same plan, with the same `arclet-c9-<home tag>-<16 random bytes>` leaf name.
- **Authority is unchanged.**
  - `runTestsRegistration.authority` hashes the same inputs (`Version, replay, Description, Schema, Scope, Profile`).
  - The scope formula is identical, and `workspace_binding_test` now pins it against `sandbox.Profile`.
  - Every remaining `Tool.authority()` call on `run_tests` either never sees it (it's dispatched first in `runTool`, and `managedToolPolicy` excludes it) or now gets `""`, which refuses.
  - Offers, the turn-time offer check and dispatch go through `e.toolAuthority`, which binds `run_tests` only when it's local (`!mcp`) and registered.
- **The engine still owns every safety step:** the intent before spawn, the fenced start and release against Stop, the busy check, the reply-size budget, recovery from the intent table, and the `blocked` latch.
- **The `strictjson` move is byte-identical:** `Fields`, `String` and `ValidSurrogates` diff empty against the old `InputFields`, `InputString` and `validInputSurrogates`.
- **Live coverage is new.** Before this slice, CI never ran the real sandbox.
  - `TestRunTestsLive` runs bubblewrap and a delegated cgroup on the hosted runner.
  - `exit` checks a template exiting with code 3 and a refused write to `/workspace`.
  - `stop` checks Stop mid-run: the leaf is drained, and replay ends `interrupted` with no relaunch.
  - Both passed on unchanged code ([47070441247](https://github.com/NevrLabs/arclet/actions/runs/47070441247)) and after the move, in the full gate [47072030192](https://github.com/NevrLabs/arclet/actions/runs/47072030192), with no skips.
- **Structural RED:** [47070733830](https://github.com/NevrLabs/arclet/actions/runs/47070733830) failed on `Tool.runTests` and the sandbox markers in the engine. GREEN: [47072034222](https://github.com/NevrLabs/arclet/actions/runs/47072034222).

## Findings
None blocking.

- **m1:** the CI step enables controllers at the runner's root cgroup and moves the gate shell into a sibling leaf. That's fine on a disposable hosted runner, but `scripts/macbook-gate.py` doesn't do the same, so the live test skips there by design.
- **m2:** the live fixture runs `sleep` through `dash`, because Ubuntu 26.04's `/usr/bin/sleep` resolves outside `/usr/bin`. That's a fixture detail; the template allowlist is unchanged.

## Verdict

VERDICT: GO

# ADR 0016: Share the configured PostgreSQL socket directory list

**Status:** accepted (AG-13). Independently reviewed against `a43407d0ad8aa0cec0fa3e149fb9144558c9ec06`.

## Context

[`configureWorkspace`](../../cmd/arclet/workspace_undo.go) and [`runTestsSockets`](../../cmd/arclet/run_tests.go) both inspect the configured primary and fallbacks with `pgconn.NetworkAddress` and collect the Unix socket directories. Serve and offline undo use the workspace path; serve's runner registration also checks the same configured pool addresses. Doctor uses its separate parsed configuration even if the engine refuses the connection ([ADR 0012](0012-doctor-dsn-inspection.md)).

## Decision

Rename the existing adapter-local `runTestsSockets` to `postgresSocketDirs`. It accepts the already-parsed `*pgconn.Config` and returns Unix socket host strings in primary-then-fallback order, including duplicates. No path cleaning, existence checking, connection, policy change or change in empty result. Keep it in `run_tests.go`, its existing location, rather than creating a package or relocating startup code. Reuse it in workspace registration and delete the duplicate walk and now-unused `pgconn` import from `workspace_undo.go`. Switch both runner diagnostic/registration calls to the renamed function.

Keep all three configuration sources and evaluation points unchanged. Keep the nil-config check and unbound-home behavior in doctor. `tools.ReadOnly` still owns workspace paths and file handle custody; the runner still owns its separate protected-path and platform checks. Do not merge those checks or change connection/provisioning authority, workspace input policy, tool registration order or undo semantics.

## Alternatives

- Keep the duplicate: adding a new address case could protect one workspace consumer and miss another.
- Move this into the engine or introduce a common startup/config object: none of these callers needs the engine to supply configuration authority. The existing private helper suffices.

## Verification

Run `TestConfigureWorkspaceProtectsPostgresSockets` before and after the move, with ordinary workspace reads enabled and writes disabled. Use a real pgx pool configuration with synthetic addresses and no dials. Exercise a disjoint workspace (tools installed and cleanup returned), a primary socket below the workspace, and a fallback socket below it (fixed refusal and no tools installed). Qualify the fixture by omitting only workspace fallback enumeration in a disposable baseline; only that case should fail. The Linux doctor fixture from ADR 0012 remains unchanged and must pass on Linux, including its refused-connection fallback case; the MacBook full gate does not run that fixture. No source guard that freezes the helper's spelling or call form.

## Frozen fixtures

[C9 crash](../spikes/2026-11-26-c9-crash/run-c9-crash.sh) pins `cmd/arclet/run_tests.go`; the [write-default runner](../spikes/2026-11-25-wd/run-write-default.sh) carries `workspace_undo.go` in its added files and its [hardening runner](../spikes/2026-11-25-wd/run-write-default-hardening.sh) pins it explicitly. Retain historical runners and receipts. For a replay on a new tree, separately rebind any source pin or full-source manifest and rebuild/re-pin any binary inputs; no historic receipt is edited.

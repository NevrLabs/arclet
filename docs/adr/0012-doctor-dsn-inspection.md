# ADR 0012: Inspect the doctor DSN once

**Status:** accepted after independent design review on production basis `799d8b0e42d4b4cef3a9e93191198de9f9f64b63`.

## Context

[`doctorChecks`](../../cmd/arclet/doctor.go) parses the same `ARCLET_DSN` separately for syntax validation, a masked display label, and the configured PostgreSQL socket paths used by `run_tests` diagnostics. These are three uses of the same inspection. A successful parse is not evidence of a usable connection: the primary host can be local while a fallback fails the engine's transport check, and `run_tests` needs configured socket paths even when PostgreSQL cannot be reached.

## Proposal

Have doctor retain its first successful `pgxpool.ParseConfig` result. Derive the existing primary transport label from the parsed `pgconn.Config` and pass that same configuration to `runTestsDoctorChecks`, regardless of whether the database check succeeds. Remove the other doctor-only parses. Make `dsnKind` classify a `*pgconn.Config` without parsing; the label matrix parses its own fixtures and calls the same classifier. Keep the existing empty and malformed DSN diagnostics and never pass a parser error or DSN text to output.

Leave [`engine.Connect`](../../internal/engine/engine.go) unchanged: it still validates the primary and every fallback, sets runtime parameters and owns pool construction. Keep [`runTestsSockets`](../../cmd/arclet/run_tests.go) responsible for finding the configured Unix socket paths; do not substitute the primary host or the active connection for the full configured list. The backup and restore-drill parser, which restricts invocation configuration for external PostgreSQL tools, remains separate.

## Alternatives

- Keep re-parsing: no new interface, but three inspection sites can drift and the same driver setup work repeats.
- Share one startup configuration or pass doctor's parsed config to the engine: broader than needed; risks conflating read-only diagnostics, required connection policy and backup/restore behavior.

## Verification

Preserve the existing DSN label, missing/malformed input and reachable/unreachable database checks. Characterize the distinction between a recognized primary and a rejected fallback through the actual doctor entry: the DSN label must remain `loopback TCP`, the database check must refuse the remote unverified fallback, and database-dependent checks must remain skipped. Use synthetic input; no network dial or live database is needed for that refusal. Keep existing doctor output-masking checks in the full gate. Before adoption, qualify the characterization in a disposable copy that incorrectly reports a rejected connection as a DSN inspection failure; leave the engine's transport policy intact.

On Linux, [exercise the runner diagnostic](../../cmd/arclet/doctor_dsn_linux_test.go) with both Unix socket directories outside the workspace, the primary inside it, and the fallback inside it. In every case a later remote TCP fallback causes `engine.Connect` to refuse before dialing. Empty fixture templates stop the outside-workspace case after protected-path validation. The inside-workspace cases must produce the protected-path refusal instead. Require the fallback-only control to fail just the fallback case, and the control that discards the parsed configuration on transport failure to fail all three. The fixture reads the cgroup hierarchy but does not run a sandbox or change the cgroup. The Darwin gate does not exercise this Linux diagnostic.

The production edit is confined to `doctor.go`. Keep the [SR-07 frozen runner](../spikes/2026-11-25-sr07/run-secret-origin.sh) on its historical inputs; it includes `doctor.go` in its manifest and binds the pre-image in RED. Rebind separately if replaying that fixture against the current tree.

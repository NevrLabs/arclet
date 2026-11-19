# A4/A5 — live text and exact-admission Stop

MacBook, disposable PostgreSQL 18, loopback stub model. Base `2c1bd3e55714256da1264ac3d00d9392b1ab66ea`. No schema or dependency changes.

- [Engine RED](engine-red.log): exit 1; the exact-admission cancel API was absent after fixture setup. The final test exercises queued cancellation, provider context cancellation from another engine, and both PostgreSQL lock orders for cancel versus reply commit.
- [ACP RED](acp-red.log): exit 1 on unchanged production code; the provider withheld its final data until a provisional chunk arrived, and the ACP prompt timed out. This run did not reach the later Stop assertions.
- [Final GREEN](fixture-final.log): exit 0; format, module verification, vet, CLI build, 43 passing top-level tests and 120 passing subtests, two expected skips (`TestHelperProcess` and `TestS2Memory`). The stdio/PTY smoke verified ordered Unicode deltas before completion, ACP Stop and same-session continuation, CLI cancel after commit, and TUI Ctrl-X after the first displayed chunk. The cursor unit test verifies retry suppression; the smoke also retained the existing disconnect, frame-bound, and broken-pipe assertions. SHA-256 `105d64b40e2b93bfe5c44f6ede02e286c5485f16bad87831068ae1cc916d01c0`.

Reproduce from the repo root with `python3 scripts/macbook-gate.py --out /path/to/new-receipt.log`. To run only the engine regression, add `--runner docs/spikes/2026-11-20-stream/run-focused.sh --include docs/spikes/2026-11-19-local-preview/run-fixture.sh`.

Not exercised: live editor acceptance, Linux runtime, provider outage during Stop, or an open ACP client surviving a forced gateway kill and takeover. Independent lane review and combined-lane verification remain integration gates.

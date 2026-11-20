# A4/A5 — live text and exact-admission Stop

MacBook, disposable PostgreSQL 18, loopback stub model. Base `2c1bd3e55714256da1264ac3d00d9392b1ab66ea`. No schema or dependency changes.

- [Engine RED](engine-red.log): exit 1; the exact-admission cancel API was absent after fixture setup. The final test exercises queued cancellation, provider context cancellation from another engine, and both PostgreSQL lock orders for cancel versus reply commit.
- [ACP RED](acp-red.log): exit 1 on unchanged production code; the provider withheld its final data until a provisional chunk arrived, and the ACP prompt timed out. This run did not reach the later Stop assertions.
- [Final GREEN](fixture-final.log): exit 0; format, module verification, vet, CLI build, 43 passing top-level tests and 120 passing subtests, two expected skips (`TestHelperProcess` and `TestS2Memory`). The stdio/PTY smoke verified ordered Unicode deltas before completion, ACP Stop and same-session continuation, CLI cancel after commit, and TUI Ctrl-X after the first displayed chunk. The cursor unit test verifies retry suppression; the smoke also retained the existing disconnect, frame-bound, and broken-pipe assertions. SHA-256 `105d64b40e2b93bfe5c44f6ede02e286c5485f16bad87831068ae1cc916d01c0`.

Reproduce from the repo root with `python3 scripts/macbook-gate.py --out /path/to/new-receipt.log`. To run only the engine regression, add `--runner docs/spikes/2026-11-20-stream/run-focused.sh --include docs/spikes/2026-11-19-local-preview/run-fixture.sh`.

Not exercised: live editor acceptance, Linux runtime, provider outage during Stop, or an open ACP client surviving a forced gateway kill and takeover. Independent lane review and combined-lane verification remain integration gates.

## Review fixes (stream review v1: GO WITH FIXES)

| Finding | Change | Proof |
|---|---|---|
| F1 medium: Stop read while turn N's `end_turn` was still being written cancelled finished N and lost the Stop for N+1 | `markStop` always records `stopAt = received` when a newer prompt frame was read but not reserved, in addition to stopping the active request | `TestACPStopTargetsNewestPrompt` (RED: `Stop targeted arrival 0, want 2`) |
| F2a medium: Stop before the admission acknowledgment untested | fake-gateway `runACP` test holds the POST, sends `session/cancel`, releases; both for an admitted and an admission-unknown (503) POST | `TestACPStopBeforeAdmissionAcknowledgment`: exactly 1 POST, 1 cancel of that ID, `stopReason: cancelled` |
| F2b medium: divergent committed reply untested | test streams `draft`, commits `final answer` | `TestACPCommittedReplyReplacesDivergentPreview`: draft, replacement label, full committed reply, `end_turn`. Passes on the baseline too: the behavior existed, only the test was missing |
| F3 low: offsets assume UTF-8 | `serve`/`init`/`secrets` refuse a database whose `server_encoding` is not `UTF8` | source; documented in the pilot plan |
| F4 low: request-form `session/cancel` dropped silently | only the notification form is consumed; the request form reaches the SDK and gets an error | `TestACPStopBeforeAdmissionAcknowledgment` (RED: the client waited forever for response 9) |
| F5 low: possible infinite loop on a continuation-byte prefix | `acpTextChunks` never emits an empty chunk | source |
| F6 info | `ponytail:` note on `livePoll`; ADR P2 deviation recorded in the pilot plan | — |
| F8, F9 info | cancelled-record shape tied to backlog A7; post-error cancel behavior documented in the pilot plan | — |

F7 (receipt lacks exit status and commit) is a gate-launcher change; it lands on the integration branch, not in this lane.

| Receipt | Result |
|---|---|
| [review-fixes-red.log](review-fixes-red.log) | `7d262a9` + `acp_stop_test.go`: exit 1. `TestACPStopTargetsNewestPrompt` and both `TestACPStopBeforeAdmissionAcknowledgment` cases fail as above. sha256 `33a8d0859ca42800a35d46e1eb44001278109a5ad71a50467d4f5a2ae40d8130` |
| [review-fixes-green.log](review-fixes-green.log) | fixed tree: exit 0, 46 top-level / 122 subtests PASS, 2 skips, 0 FAIL, all 26 input pins match; all 10 smoke PASS markers. sha256 `9b1152e7ea5f6c0d268e82f32d7802832919bc0a958bfee29f0c9f288f5a545b` |

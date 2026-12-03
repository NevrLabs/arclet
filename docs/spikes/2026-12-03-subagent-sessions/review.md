# Arclet slice 2 review: sub-agents as sessions

> STATUS: COMPLETE

- Reviewer: Terminus (opus), a different model family from the GPT builder. Same-family GLM reviews dropped on gateway disconnects three times in a row, so the owner reviewed directly.
- Branch `feat/subagent-sessions`. Builder head `aa726dd`; review fixes `5b11bd8` (tests) and `4a46274` (fix).
- Method: read the full diff `2ba87ee..aa726dd`; traced every caller of `reportChildTurn`, `submitTx` and `insertSession`; each finding pinned by a test that fails before the fix.

## Holds
- **Depth 1 is enforced by the database.** A trigger refuses a parent that has a parent, and refuses any change to `parent_id`; a CHECK refuses self-parent. The tool also refuses first, with its own error.
- **Exactly-once report.** The report is admitted in the same transaction as the child's terminal write: done (finish), failed (restart limit) and cancelled (`Cancel`). Its request id is `child:<session>:<request>`, so dedupe on `(session, request)` makes it exactly-once across retries and takeover (`TestSubagentSessionReports`, all three outcomes, re-driven by a second runtime).
- **Caller identity can't be forged.**
  - Caller identity comes from the engine's opKey, never from model arguments.
  - A directly submitted `tool` task naming a session tool is refused with "unknown tool".
  - The front door refuses `child:` request ids.
  - Pinned by the new `TestSubagentSessionFrontDoorCannotForge`.
- **Replay safety.** The child and request ids come from a hash of the opKey. A replayed start finds the same child; a colliding pre-existing session without that exact report submission is refused instead of adopted.
- **The child inherits nothing.** The parent's model, skill and `*:denied` rule don't reach the child.
- **Ownership checks.** `session_send` and `session_read` check `parent_id` = caller inside the same statement or transaction.
- **Lock order.** A child's finish takes the child lease, then the parent's admission row. `session_send` takes only the child's admission row, and no path takes the parent admission row and then a child lease, so there's no cycle.
- **The old `subagent` kind is fully removed.** Compaction and editor paths are unchanged apart from deleting the A8 branches.

## Finding (fixed)
- **Major: a parent that can't admit turns wedged its child.** `reportChildTurn` ran `submitTx` for the parent inside the child's finish transaction. If parent admission failed for a non-transient reason, the whole finish rolled back. The child then retried until the restart limit, and the restart-limit path failed the same way, so the child never settled. One way to trigger it: the parent's pinned model leaves the catalog (`Lookup` fails in `freezeSessionModel`).
  - RED: `TestSubagentSessionParentAdmissionFailure` failed with "Unknown model for provider" ([run 47054129430](https://github.com/NevrLabs/arclet/actions/runs/47054129430)).
  - Fix: admit the report under a savepoint. Transient database errors (classes 40, 08, 57) and context cancellation still fail the finish, so it retries. Any other error rolls back only the savepoint and logs it; the child settles, and the parent can still `session_read` it. Marked with a `ponytail:` comment: the report is dropped, not queued.
  - GREEN: [run 47054338538](https://github.com/NevrLabs/arclet/actions/runs/47054338538), all 10 `TestSubagentSession*` tests pass. Full gate: [run 47054339115](https://github.com/NevrLabs/arclet/actions/runs/47054339115) on `4a46274`.

## Minors (not blocking)
- **m1:** a dropped report (parent can't admit) isn't retried. The parent has no signal except the log line; `session_read` still works.
- **m2:** a child has no cap on concurrent children per parent. That's by design: fan-out limits belong to Stellarc.
- **m3:** the builder pushed a temporary `catalog-probe.sh` and deleted it in a later commit. It's in history only, not in the tree.

## Verdict

VERDICT: GO

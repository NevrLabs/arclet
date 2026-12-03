# Arclet slice 3f-1 review: workspace-write domain out of the engine

> STATUS: COMPLETE

- Reviewer: Terminus (opus), a different model family from the GPT builder.
- Branch `feat/tools-out-3f`, head `52eb02c`.
- Method:
  - read the full non-test diff `919d2e8..52eb02c`;
  - mechanically diffed every moved function body against its original, after normalising the renames;
  - compared every JSON tag, constant and error string.

## Holds
- **Pure code moved without behavior change.** In `internal/workspace`, the following match their originals apart from renames:
  - `DecodeWriteArgs`, `Path`, `Output` and `Fingerprints`;
  - `WritePlan.Bind`, `WritePre` (its custom JSON, `"absent"`), `WriteReview.Valid` and `WriteDiff`;
  - `WriteVariant` and `CheckedWriteReview`.

  The renames are: unexported → exported; `InputFields`/`InputString` → `strictjson.Fields`/`String` (byte-identical since 3d); `escapeReview`/`unsafeReviewRune` → `reviewtext` (byte-identical since 3e); and `errWriteSize.Error()` → `WriteSizeCode` (same string, `workspace_input_too_large`).
- **Nothing persisted or displayed changes.**
  - The JSON tags are the same set.
  - These constants keep their values: `workspace-write/v1`, the 1 MiB limit, the review pre-image limit, `.arclet-stage-` and the diff-truncation marker.
  - `workspaceWriteReview` now calls `workspace.ReviewWrite`, which returns `(plan, review)`; the engine still wraps the approval wait around it.
- **The engine keeps every effect:** the syscalls (`openWriteAt`, `parent`, `snapshot`, `stage`), the fence, intent and journal, resume and settle, all of `workspace_undo.go`, `Tool.write` and `workspaceWrites`. Those move in 3f-2.
- **The pins are real stored values.** `TestWorkspaceWritePins` drives one real `edit_file` approval and pins:
  - the offered authority;
  - the exact review envelope, including the diff;
  - the argument fingerprints;
  - a filesystem-normalised review bind (the live bind is separately checked against `Plan.Bind()`);
  - the `workspace_invalid_args` refusal, which spawns no child.

  The same test, with only the old unexported names, passed on the unchanged base `919d2e8` ([47087900185](https://github.com/NevrLabs/arclet/actions/runs/47087900185), throwaway branch, since deleted).
- **Behavior control:** the frozen a2w fixture (CI-only overlay) gives the identical result on base ([47089565947](https://github.com/NevrLabs/arclet/actions/runs/47089565947)) and head ([47089987986](https://github.com/NevrLabs/arclet/actions/runs/47089987986)): 55 PASS lines, plus the same 2 leaf failures (`pre_over_cap`, `A_overlap`). Those two are pre-existing fixture drift: the old 1 MiB pre-image expectation, and a second approval that the current engine refuses earlier.
- **Gates:**
  - RED [47088206638](https://github.com/NevrLabs/arclet/actions/runs/47088206638);
  - GREEN [47089629018](https://github.com/NevrLabs/arclet/actions/runs/47089629018);
  - full gate [47089628426](https://github.com/NevrLabs/arclet/actions/runs/47089628426) on `52eb02c`.

## Findings
None blocking.

- **m1:** like the d3 memory fixture, the archived a2w fixture has drifted on two arms. Refresh or retire both together after slice 3.

## Verdict

VERDICT: GO

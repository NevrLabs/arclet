# Arclet slice 3f-2 review: write mechanics out of the engine

> STATUS: COMPLETE

- Reviewer: Terminus (opus), a different model family from the GPT builder.
- Branch `feat/tools-out-3f2`, head `80f028a`.
- Method:
  - read the full non-test diff `5efab19..80f028a`;
  - mechanically compared every function in `internal/workspace/files.go` with its original;
  - compared each new helper with the closure it was extracted from;
  - diffed every string literal.

## Holds
- **The file-system code moved without behavior change.** In `internal/workspace`, the following match their originals except for `*workspaceWrites` becoming `*Writer` and `callDigest` becoming the identical `digest`:
  - `writeDirID`, `writeMount`, `gitEntry`, `plainWriteMetadata`, `stampOf`, `fileWriteStamp`, `writeIdentity`;
  - `writeStamp` and `writeStage` with their `matches` and `remove`;
  - `parent`, `snapshot`, `stampedSnapshot`, `stage`, `lock`, `sameParent`, `event`, `workspaceImage`.

  The new names are extractions of former closures and match them exactly:
  - `MatchesAutoPre`, `MatchesApplied`, `MatchesUndoPost` and `MatchesRestore`, from `preMatches`, `matchesPost` and `matchesRestore`;
  - `UnlinkWrite`, from the inline `unix.Unlinkat`;
  - `OpenWriteAt`, the same body exported.

  No string literal was added to either package.
- **No file syscalls are left in the engine's write path.** The engine keeps:
  - registration, policy and authority;
  - the fence, intent and journal SQL, resume and settle;
  - the undo transaction, `approvalInstall` and the tool cards.
- **`Tool.write` is gone, and the authority is unchanged.**
  - The engine holds one `e.writes`. `writeRegistration(name, mcp)` returns it only for local `write_file`/`edit_file`.
  - `workspaceWrites.authority` hashes the same inputs as the removed branch of `Tool.authority`: `Version, replay, Description, Schema, Scope, WriteFormat`, and `""` when disabled.
  - `toolAuthority`, `approvalInstall`, the `builtinTool` refusal and the `CheckMCPTools` count use it with the same effect as before.
  - `TestWorkspaceWritePins` changed only its fixture's scope override (`e.writes.scope`). Every literal still passes.
- **New coverage: undo was previously untested in Go.** `TestWorkspaceUndo` drives a real journaled edit end to end:
  - one undo record with the exact pre-image;
  - the edit card with its diff and line;
  - undo restoring the exact bytes and mode;
  - undo refusing, and leaving the file and record alone, after a post-write modification or a newer write.

  The same file passed on the unchanged base `5efab19` ([47092642314](https://github.com/NevrLabs/arclet/actions/runs/47092642314), throwaway branch, since deleted) and at head.
- **Gates:**
  - RED [47092856990](https://github.com/NevrLabs/arclet/actions/runs/47092856990);
  - GREEN [47094214944](https://github.com/NevrLabs/arclet/actions/runs/47094214944);
  - full gate [47094186267](https://github.com/NevrLabs/arclet/actions/runs/47094186267), first attempt.

## Findings
None blocking.

- **m1 (coverage, as disclosed):** still untested in Go:
  - crash or lost-acknowledgement recovery mid-write;
  - undo of a newly created file;
  - diff opt-out and credential suppression on cards.

  The hand-run wd and cards smokes covered them in November. These belong to the fixture-refresh follow-up together with the d3 and a2w drift.

## Verdict

VERDICT: GO. Slice 3 is complete with this PR: `Tool` no longer carries `memory`, `write`, `runTests` or `WorkspaceKey`.

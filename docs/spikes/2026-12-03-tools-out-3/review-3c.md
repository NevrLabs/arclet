# Arclet slice 3c′ review: shared workspace binding

> STATUS: COMPLETE

- Reviewer: Terminus (opus), a different model family from the GPT builder.
- Branch `feat/tools-out-3c`, head `6f16fc5`.
- Method: read the full non-test diff `a15b431..6f16fc5`; checked every caller of `RegisterWorkspaceWrites`, `RegisterRunTests` and `tools.ReadOnly`.

## Holds
- **Writes and `run_tests` no longer depend on the `read_file` registration.** `tools.ReadOnly` returns the `WorkspaceBinding` it pinned (scope, protected-key identity, root identity), and `configureWorkspace` stores it on `e.Workspace` before writes are registered.
  - Writes require `os.SameFile(binding.Root, reopened root)` and a matching scope prefix.
  - `run_tests` requires the same root plus the install-bound scope prefix it required before.
- **Fails closed.** With no binding (`Root` nil), `os.SameFile` returns false, so writes refuse. That can't happen in production: `configureWorkspace` is the only caller, and it always sets the binding first.
- **The protected-key check can't be lost any more.** Writes take `key` from the binding. Before this change it came from `e.Tools["read_file"]`, so a removed or replaced `read_file` left it nil and silently skipped the same-inode refusal.
  - RED [47064821204](https://github.com/NevrLabs/arclet/actions/runs/47064821204) showed this: the same protected inode was accepted (no EPERM), a replaced root was accepted, and the runner lost its scope.
- **No visible change.** Read tool scopes and authority hashes are byte-identical (`TestWorkspaceBindingReadAuthority`). `Tool.WorkspaceKey` is gone.
- **Gates:** GREEN [47065442588](https://github.com/NevrLabs/arclet/actions/runs/47065442588); full gate [47065439257 attempt 2](https://github.com/NevrLabs/arclet/actions/runs/47065439257/attempts/2) on `6f16fc5`.
- **Size:** production code +37 / −30.

## Findings
None blocking.

- **m1 (process, not this slice):** attempt 1 of the full gate failed in `TestSelfFence/renewals_keep_the_lease`. That's the third time across slices 1c and 3c′, always on unchanged lease code. It needs its own ticket: widen the 500 ms margin, or measure it on the CI runner.

## Verdict

VERDICT: GO

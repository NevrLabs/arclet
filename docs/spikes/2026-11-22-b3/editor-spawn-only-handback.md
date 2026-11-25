# B3 spawn-only candidate handback

**Focused GREEN; not adopted.** Existing `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471`. Index empty before and after. Only the eight files in the changed-byte table and this handback differ from the frozen worktree snapshot (bytes and modes checked for every other tracked/nonignored untracked path).

## Candidate

- [Turn loop](../../../internal/engine/conversation.go): only a request that actually declared the editor can install the bounded call-ID set, and only after the exact root's `Next` is acknowledged and advances it. A later acknowledged `Next` clears the set even for reused IDs; uncertain settlement discards it too. Ordinary siblings neither spend nor clear it. `Offered`, reply reservations and model-argument validation are unchanged.
- [Settlement](../../../internal/engine/engine.go): reuse lease SHARE → task NO KEY UPDATE, verify the exact running root at its current phase/latest attempt/runtime/generation and resample the DB lease clock under the root lock. Require uninterrupted arithmetic, batch membership, literal `{}`, live work/lease contexts, no drain, original-deadline gateway custody and an unspent allowance. Spend before the insert without restoration. Retain `RETURNING id` only after acknowledged COMMIT; a definitive denial resumes the paired bounded refusal after the transaction, Stop no-ops, and fence/storage errors propagate.
- [Streaming](../../../internal/engine/run.go) hands validated-batch settlement to the turn callback. `runTool`, replay, intent, child start, editor invocation, relay, pending/handoff, transport and schema are untouched. The task-insert inventory still has the admission and generic settlement SQL writers; only the guarded production child path generates a direct reserved child. The lease-local ID is not start authority.

## Receipt binding and outcome

| Workspace | Receipt SHA-256 | Normalized printed pins / SHA-256 | Normalized transfer pins / SHA-256 |
|---|---|---|---|
| [jqrorK](editor-declaration-full.log) | `5dafaedd237c820ae8aca4626a2b9c0ba3dba9cac70e3d1465a8d16a1e8dcb85` | 83 / `13fd327eaeea58ba3657cee42732336bc0070c07aca463307423f9a745a8720a` | — |
| [4HtBGR](editor-spawn-only-red.log) | `8f4981121c6ae558f1e66081c12aa008aaa035ba0bf08184ca4271abd4acf86b` | 86 / `f18f70d85feb509ebe46e9e9877a24a783f0bb726940c15cc6a4c2d5825b6717` | 85 / `23a1c66e5b9cd427be1e162bdcc77cfdfcdbe2f0422db493ed26049d975bee0f` |
| [DaBi1l](editor-spawn-order-baseline.log) | `2a2c1f56c4c375466954e4442eafb48dac5f34641fb2e1cd76bf64dc79730566` | 86 / `b958fb62c293e95df5f1c8d8025208743fca19aa36bc63a21325c42cd41565f6` | 85 / `279f864f40a4f6848ecad53b085c1c6d760b2ecea9a0f51f47b15e9352d5cb1a` |
| [e2mGEO](editor-spawn-only-green.log) | `24c6946db829c22fe22910f9c0c176b3f498ea2026461647063d95a9ea17444f` | 86 / `8642615cb54f3a9681c77da5ceced68d403916d306af8bc177b8afe51e52dbe8` | 86 / `8642615cb54f3a9681c77da5ceced68d403916d306af8bc177b8afe51e52dbe8` |

Parsed each complete pin map with no duplicate paths. Remapped only that receipt's staged `arclet-gate.<id>/gate.sh` to `docs/spikes/2026-11-19-local-preview/run-fixture.sh`; `scripts/gate.sh` remains distinct. Hash input is path-sorted `SHA256␠␠repo/path` plus LF per pin. Before editing, all 83 baseline pins matched disk, and each historical 86-pin map added only its original runner, template and staged copy (template bytes); both 85-pin historical transfer sets exclude the staged test. Raw hashes and both historical manifests match the owner checkpoint. The governing hashes below bind directly to the checkpoint or (AGENTS/P2/P3) to HEAD; backlog and checkpoint bytes were snapshotted and stayed fixed. Declaration spec `242e0174e1005440398c91ed281e83ce36ddc8b2be6736d337d4f5bbfe50783d` matches the checkpoint-pinned declaration review.

- **Historical REDs reused, not rerun.** `4HtBGR` failed at `editor_spawn_only_test.go:109` (eligible child missing before pick; reused-ID denial passed). `DaBi1l` failed only at `editor_spawn_order_test.go:162` for the three spawn-dependent cases; four denial controls passed. Original templates, runners and receipts are unchanged.
- **GREEN `e2mGEO`, exit 0:** 2 packages, 21 top-level tests and 48 subtests passed, 0 skips. Exact 86-pin local transfer set = independently checked remote transfer set = printed map. No transfer-only pins. Against `jqrorK`: four replaced paths (three engine files and the Unix declaration fixture), two new engine tests, one selector. Removing only the selector yields the expected default FULL input map (85 pins, `1bc07ced28acdc376cbcc7016abc7ac4445ff6d268b128b8a806fd4051ee67e3`); this is an input manifest, not a FULL result.
- **Observed:** declared-batch spawn after an ordinary sibling; one allowance across two reserved calls; later undeclared batch reusing an ID denied; revoke/Cancel on both sides of the decision; same-phase retry and takeover denial. Before the next pick, the acknowledged receipt equaled the independently read child ID, and the lost COMMIT reply case showed a durable child but zero local receipt before takeover, with allowance spent and no second spawn. No reserved intent before pick or after settlement; the reserved registry canary did not run. The Unix fixture now expects one inert extra child only for the confirmed root; plain, revoked and expired/unconfirmed roots still create only the ordinary child. Argument, ordinary-tool, context budget and generic receipt controls passed. No production tooling or live editor was exercised.
- **Limits:** No independent clock-expiry-while-root-locked or failed/no-op `Next` fault injection beyond the named fixtures; those edges were source-checked. Other tests in the two selected packages were compiled but not selected (44 engine, 54 CLI); the engine kill/reopen and helper-process tests and all other packages/full smokes remain owner scope. FULL, independent GLM Flash exact-byte review, checkpoint and integration are owner-owned. No adoption, publication, deploy, or start/relay authority.

### Exact GREEN invocation

Unchanged `scripts/macbook-gate.py` SHA-256 `99caa20175fe3cbd1f7fa25d46c42f86112edf6b3959463a9b573c292e26b7a5`. One launch under the approved MacBook lock; no failed setup receipt or retry. Local process `proc_fd5c3ad66b0a` exited; `/Users/rpw/work/arclet-gate.e2mGEO` is the retained receipt workspace, not a running job. No surviving gate handle.

```sh
GIT_OPTIONAL_LOCKS=0 python3 -u scripts/macbook-gate.py --timeout 300 \
  --out docs/spikes/2026-11-22-b3/editor-spawn-only-green.log \
  --include docs/spikes/2026-11-22-b3/run-editor-spawn-only-green.sh -- /bin/bash \
  docs/spikes/2026-11-22-b3/run-editor-spawn-only-green.sh 8642615cb54f3a9681c77da5ceced68d403916d306af8bc177b8afe51e52dbe8
```

The [selector](run-editor-spawn-only-green.sh) lists both anchored selectors. Observed top-level names, in receipt order:
- `TestEditorModelArguments`
- `TestEditorDeclarationSameLeaseRetry`
- `TestEditorResultFinish`
- `TestReservedEditorTool`
- `TestEditorSpawnOnly`
- `TestEditorSpawnOrder`
- `TestSpawnCommitReceipt`
- `TestCancelSettledEditorResult`
- `TestCancelTurnTool`
- `TestTurnContextBoundary`
- `TestTurnContextMandatoryOverflow`
- `TestTurnContextDropsHistoryForTools`
- `TestTurnContextOversizeChild`
- `TestTurnContextLegacyAndDirectResults`
- `TestTurnToolLoop`
- `TestTurnToolOrderingBeforeLaterTurn`
- `TestTurnToolStepLimit`
- `TestTurnRejectsBadCalls`
- `TestTurnToolAuthorityAcrossRecovery`
- `TestTurnToolLostResult`
- `TestEditorDeclarationHTTP`

## Changed bytes

| File (repo-relative) | SHA-256 |
|---|---|
| [`cmd/arclet/editor_declaration_test.go`](../../../cmd/arclet/editor_declaration_test.go) | `327a9c37685f8cfc02ba8ec8c0d73fc2ba6094451f08dd4cf096a6995a5b0090` |
| [`docs/spikes/2026-11-22-b3/editor-spawn-only-green.log`](editor-spawn-only-green.log) | `24c6946db829c22fe22910f9c0c176b3f498ea2026461647063d95a9ea17444f` |
| [`docs/spikes/2026-11-22-b3/run-editor-spawn-only-green.sh`](run-editor-spawn-only-green.sh) | `38978b2aa6d3a5224f13fe07b7449d843b18f9a495fa6ff383512cb2bef956af` |
| [`internal/engine/conversation.go`](../../../internal/engine/conversation.go) | `4c0a21f005c937f799faff4d3ea51c1d0dce56cb35761fe6c08ac856bd84f3fd` |
| [`internal/engine/editor_spawn_only_test.go`](../../../internal/engine/editor_spawn_only_test.go) | `56fa77a194a8e8c20ea4c56d2902a99f94500703f6b0a087e1c7a882a2f9fe4e` |
| [`internal/engine/editor_spawn_order_test.go`](../../../internal/engine/editor_spawn_order_test.go) | `fdb7762dda6ce303f0ee3731d3d1ee2996d271c410c096c43c3e993c06000574` |
| [`internal/engine/engine.go`](../../../internal/engine/engine.go) | `04258bbd01d48b7977d199bda8d9b355ae3fc4bea6f4f9ac0b8c71b2ac496066` |
| [`internal/engine/run.go`](../../../internal/engine/run.go) | `0f5b7fdf6ef7af509fa9c321db45123c1f0d66b508d33bb367c7a6894e1a176f` |

This handback is the ninth allowlisted change, unshipped and not self-hashed.

### Governing artifact hashes

| File (repo-relative) | SHA-256 |
|---|---|
| [`AGENTS.md`](../../../AGENTS.md) | `28c1583638db7f7c0bc33cd42bfc4fc69b08052ba1cd2760578cc310169b8540` |
| [`docs/adr/0001-arclet-core.md`](../../adr/0001-arclet-core.md) | `e2431c2327f95566113f702e0cf4389ad44f963f17d0e901378e0209227381fc` |
| [`docs/adr/0002-b3-editor-result-stop.md`](../../adr/0002-b3-editor-result-stop.md) | `22e293af2cefe244b22f1f9f5b92dc23e24e69fdac4993b2ff899c870aa145e5` |
| [`docs/plans/backlog.md`](../../plans/backlog.md) | `cb6ddd63607570e181fdcd480939e10437bbf18c7ed8ad9e67f5678aafef7176` |
| [`docs/plans/delivery-checkpoint.md`](../../plans/delivery-checkpoint.md) | `1fe6790503fd1a430c1371b93197ab7ca632df2b4dbb26411744595c55a82155` |
| [`docs/plans/b3-live-admission-boundary-v2.md`](../../plans/b3-live-admission-boundary-v2.md) | `a631211097fad4e355a078493a2d5bcbe0e0d0e68e051868361e28df3207f376` |
| [`docs/plans/b3-live-admission-boundary-v3.md`](../../plans/b3-live-admission-boundary-v3.md) | `a5269af341394ae6fc06f3d96fb87864f6303a27bc5537c02ef579def4fdd239` |
| [`docs/spikes/2026-11-22-b3/editor-spawn-only.md`](editor-spawn-only.md) | `652b41d7338dd78cb80bb51f29ff619fe29f3c31eeb03d59ddeed69cc7cbc278` |
| [`docs/spikes/2026-11-22-b3/editor-spawn-only-v2.md`](editor-spawn-only-v2.md) | `53235018b6376029099d8fa96b963207f0f5bbb66659649e867f24023a6277f5` |
| [`docs/spikes/2026-11-22-b3/editor-spawn-only-review.md`](editor-spawn-only-review.md) | `d7abdeca3ae9747d052b95b9f078c57ea44a7eae0c570c1308ee3ac765734f02` |
| [`docs/spikes/2026-11-22-b3/editor-declaration-review.md`](editor-declaration-review.md) | `c8976305f108676e697e8ee0b41c5f1124c6d165140abeeb3585f14786be8ce9` |
| [`docs/spikes/2026-11-22-b3/editor-spawn-review.md`](editor-spawn-review.md) | `bbb5b4c3e2353b1c7bb8372bbbfb1c860ae48c0eb21aff71bd4f61fed0f5b74f` |

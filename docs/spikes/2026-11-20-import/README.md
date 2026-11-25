# Hermes history import — MacBook verification

The [import plan](../../plans/hermes-import.md) pins the Hermes source. [hermes-schema.sql](hermes-schema.sql) is its `sessions`/`messages` DDL; the existing [preview smoke](../../plans/preview-smoke.py) creates a synthetic SQLite file from it. No live Hermes DB, settings or user transcript was read.

| Receipt | Result |
|---|---|
| [red.log](red.log) | Exit 1 on the unchanged `2c1bd3e` binary: the synthetic fixture was created and reached `import hermes`, which returned the old CLI usage error. `--red` skipped Go vet/tests. |
| [green.log](green.log) | Exit 0 for the initial implementation: Go format, module verification, vet, tests, build and preview smoke passed. The smoke checked dry-run with an invalid PostgreSQL DSN, apply, zero task/submission/attempt/intent rows and provider calls, title/parent metadata, source-ID order, inert tools, skip counts, idempotent rerun, unchanged source SHA-256, and exact provider context on an explicitly submitted continuation. |
| [lookup-red.log](lookup-red.log) | Exit 1: the initial implementation did not recognize the separate `hermes:ID` archive lookup namespace. `--red` skipped Go vet/tests. |
| [lookup-green.log](lookup-green.log) | Final full gate: 41 top-level tests and 116 subtests passed, with two pre-existing skips (`TestHelperProcess`, `TestS2Memory`). Smoke also verified the exact archive lookup and that an unadmitted native request with the same numeric suffix still returns HTTP 404. |

Reproduce the full gate from the checkout root:

```sh
python3 scripts/macbook-gate.py --include docs/spikes/2026-11-20-import/hermes-schema.sql --out docs/spikes/2026-11-20-import/recheck.log
```

Scope: disposable PostgreSQL 18 on Apple Silicon macOS, a synthetic source, and loopback provider. Not a Linux runtime test, a live-store compatibility check, a production migration rehearsal, or an independent lane review.

## Review fixes (import review v1: GO WITH FIXES)

| Finding | Change | Proof |
|---|---|---|
| H1 high: Hermes compaction summaries, `display_kind='hidden'` and `display_metadata.model_only` rows were imported and replayed into model context | `readMessages` reads those columns when present and skips such rows entirely (unreadable metadata counts as model-only); dry-run reports `model-only messages` | `TestScaffoldRowsNeverImported`; smoke fixture adds a summary pair and a model-only row, and the stub provider rejects any context other than `hello`/`remember violet` |
| M1: pre-import databases started, then failed every read | `serve` refuses to start until `arclet_core.hermes_message` exists, naming the schema block | source only; no test drops the table |
| M2: TUI showed archive rows as `You:` + `Arclet: Hermes user: ...` | shared `hermesLine` renders `[hermes:N] Hermes <role>: ...` in CLI and TUI | `TestTUIArchiveRows`; smoke history assertions |
| M3: importer safety claims untested | new `internal/importer/hermes_test.go`: symlink, FIFO, empty, missing, non-empty `-wal`, hot `-journal` refused; clean WAL backup accepted; older store without later columns; session, message and 64 MiB limits | Go tests in GREEN |
| L1 | smoke fixture is a WAL-mode file (header bytes 18–19 = 2) | smoke |
| L2 | archive lines print their `hermes:<id>` | smoke |
| L3 | apply errors carry the SQLSTATE class, never transcript text | source only |
| L5 | `*_text` content parts (e.g. `output_text`) are kept | `TestScaffoldRowsNeverImported` |
| N1 | `modernc.org/sqlite` moved to the direct require block; two messages corrected | gate (`go mod verify`) |

Not done: L4 (TOCTOU between `Lstat` and open; operator-supplied path). Apply-side collision and partial-failure rerun are still covered only by the end-to-end smoke, not a dedicated test.

| Receipt | Result |
|---|---|
| [review-fixes-red.log](review-fixes-red.log) | `5805500` + new tests: exit 1, `vet: hermes_test.go:68: s.ModelOnly undefined` (compile-level only) |
| [review-fixes-red-smoke.log](review-fixes-red-smoke.log) | `5805500` + new smoke, vet/test skipped: exit 1, `scaffold rows must not import: 'dry-run: 2 sessions, 8 messages ...'`, the old importer took both scaffold rows |
| [review-fixes-green.log](review-fixes-green.log) | fixed tree: exit 0, 46 top-level / 116 subtests PASS, 2 skips, all 28 input pins match; full smoke PASS |

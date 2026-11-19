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

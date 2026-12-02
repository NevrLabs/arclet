# arclet

The code is the documentation. Decisions live in the code, its tests and commit messages; there are no ADRs. Explain a non-obvious choice in a comment next to the code it governs. Keep spike evidence (script, raw log, results) together under `docs/spikes/<date>-<topic>/`. Measured numbers only: label anything unmeasured.

Builds and tests run on GitHub Actions (`.github/workflows/ci.yml`), not on Terminus. Every push gets the full gate; `gh workflow run ci.yml --ref BRANCH -f focus='go test -count=1 -run TestX ./cmd/arclet'` runs a focused check in the same disposable PostgreSQL. The run log is the receipt and is bound to the commit SHA. The MacBook runner (`scripts/macbook-gate.py`) is optional, for macOS-only checks. Every design change gets an independent reviewer agent.

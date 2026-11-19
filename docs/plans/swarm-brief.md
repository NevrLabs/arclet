# Swarm brief (shared rules for every Arclet lane)

Read first: `AGENTS.md`, `docs/adr/0001-arclet-core.md` (accepted; governs), `docs/plans/backlog.md` (your lane's rows), `docs/spikes/2026-11-19-local-preview/README.md` (what is proven). Go 1.26, pgx v5, PostgreSQL 18 only. Ponytail: stdlib first, shortest correct diff, no speculative abstractions; never simplify away validation, bounds, crash safety or secret handling.

## Where things run

- **Never run builds/tests on Terminus** (this host blocks them). Heavy work runs on the MacBook through `scripts/macbook-gate.py` from your checkout root. It ships `cmd/ internal/ go.mod go.sum docs/plans/*.py` (+ `--include`), runs under the shared lock and copies back a hashed receipt:
  - full gate: `python3 scripts/macbook-gate.py --out docs/spikes/<dir>/<name>.log`
  - red run (no vet/test): add `--red`; custom runner: `--runner path.sh -- args`
  - local timeout ≠ failure: recover with `--fetch <workspace> --out ...`; never relaunch a duplicate.
  - Invoke it from `execute_code`/Python `subprocess` if the terminal guard rejects the command string.
- The gate runner is `docs/spikes/2026-11-19-local-preview/run-fixture.sh` (gofmt, `go mod verify`, `go vet`, `go test -v`, build, `docs/plans/preview-smoke.py`). Extend `preview-smoke.py` for new end-to-end behavior instead of writing a parallel harness.
- No Go toolchain on Terminus: format via the gate (`gofmt -l` failure prints the diff).

## Discipline

- TDD: write the failing check first, capture a RED receipt against the unchanged code, then GREEN. Keep both receipts under `docs/spikes/<date>-<lane>/` with a short README stating exactly what each receipt proves and what it does not.
- Durable semantics are non-negotiable: one admission per request ID, ambiguous outcomes surface the original ID and are never retried with a new one, replay follows ADR P2, nothing claims cancellation/delivery it cannot prove.
- Secrets: never print, log, commit or put in a command line. Fixture tokens only, unless your lane explicitly authorizes a real route; then pipe the value host→host or file→stdin without displaying it.
- Live systems: do not modify the running T3 server/settings, Hermes gateway/config/state.db, 9router, or any production service. Read-only inspection only where your brief allows it. Use isolated scratch dirs under `$HOME` (not `/tmp`, which is RAM-backed).
- Shared files: `cmd/arclet/main.go`, `internal/engine/engine.go`, `internal/engine/schema.sql`, `go.mod/go.sum` — minimal additive edits; new DDL appended to `schema.sql` under `-- lane: <name>`. Prefer new files.
- Do not touch other lanes' files; do not refactor unrelated code.

## Git and handback

- Work only in your assigned worktree/branch `lane/<name>` (create it from `origin/spike/s1-engine` if not provided). Commit by explicit path. Push the branch and open a **draft** PR with base `spike/s1-engine` in `NevrLabs/arclet`. Never push `spike/s1-engine`, `main`, or another lane's branch; never merge.
- Do not watch PRs, sleep-poll, or start further agents.
- Handback (final message): what changed (paths), RED and GREEN receipt paths with exact results, what is **not** verified, open questions, then the last line exactly: `PR <full URL>, head <SHA>, checks and reviews <state>`.

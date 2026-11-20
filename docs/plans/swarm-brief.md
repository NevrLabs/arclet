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
- Shared files: `cmd/arclet/main.go`, `internal/engine/engine.go`, `internal/engine/schema.sql`, `go.mod/go.sum` — minimal additive edits; new DDL appended to `schema.sql` under `-- lane: <name>`. Prefer new files. Once the migrations lane (A7) lands, new DDL becomes a new numbered migration instead.
- The gate runs Go 1.26.11 (`GOTOOLCHAIN`) and `govulncheck`; it needs network. `scripts/macbook-gate.py` ships `docs/spikes/*/*.sql` fixtures automatically.

## Lessons from wave 1 reviews (do not repeat)

- Batch loops over database rows: one savepoint per row; a transient error leaves only that row for later, a permanent one disables or skips it. Never let one bad row block a queue or roll back its neighbours.
- Time: compute "next" from the database clock (`clock_timestamp()` read in the transaction), never the gateway clock, and assert strict forward progress. DST: a wall-clock candidate counts only if it exists and is strictly later.
- Bounded scans need a fair order (oldest work first), not alphabetical.
- Startup must refuse a schema it cannot serve (missing table, wrong encoding) with an actionable message, not fail per request.
- Any text from the model, history, imports or the network reaches a terminal only through `display()`.
- Imported or external text never becomes a system prompt, tool authority or replayed context unless it is a plain user/assistant message the operator saw.
- Every claimed behaviour needs a test that fails without it; "covered by source review" is a gap, say so.
- Request IDs must satisfy `validID` (`^[A-Za-z0-9_-]{1,64}$`, also a DB CHECK). Reserve a prefix if you mint IDs server-side (schedules use `sched-`).
- Do not touch other lanes' files; do not refactor unrelated code.

## Git and handback

- Work only in your assigned worktree/branch `lane/<name>`. If the provided checkout is not the arclet repo at the stated base, create your own: `git -C /home/rpw/projects/arclet fetch origin && git -C /home/rpw/projects/arclet worktree add -b lane/<name> /home/rpw/work/arclet-lane-<name> origin/spike/s1-engine`. Commit by explicit path. Push the branch and open a **draft** PR with base `spike/s1-engine` in `NevrLabs/arclet`. Never push `spike/s1-engine`, `main`, or another lane's branch; never merge.
- Do not watch PRs, sleep-poll, or start further agents.
- Handback (final message): what changed (paths), RED and GREEN receipt paths with exact results, what is **not** verified, open questions, then the last line exactly: `PR <full URL>, head <SHA>, checks and reviews <state>`.

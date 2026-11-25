# Spike: CI mirroring the MacBook gate + `arclet version` (lane ci, 2026-11-21)

Backlog C10 (CI) and C7 (`arclet version` only). Code:
[`.github/workflows/ci.yml`](../../../.github/workflows/ci.yml),
[`scripts/gate.sh`](../../../scripts/gate.sh),
[`cmd/arclet/version.go`](../../../cmd/arclet/version.go),
[`cmd/arclet/version_test.go`](../../../cmd/arclet/version_test.go), dispatch in
[`cmd/arclet/main.go`](../../../cmd/arclet/main.go).

## What changed

- **`scripts/gate.sh` (new)** — the portable gate: boots a disposable
  PostgreSQL 18 cluster from a given `PGBIN` on a private Unix-socket
  directory, then gofmt, `go mod verify`, pinned govulncheck, `go vet`,
  `go test -v -count=1 -timeout 4m`, build, `arclet version`, and
  `docs/plans/preview-smoke.py`. Usage: `gate.sh WORKSPACE PGBIN`. It is the
  single definition of "the gate": the MacBook runner and CI both execute it,
  so they cannot drift. The only deliberate platform difference is the hash
  tool (`shasum -a 256` on macOS, `sha256sum` elsewhere); the checks and
  environment (GOTOOLCHAIN pin, port 54329, trust auth, smoke capture) are
  identical.
- **`docs/spikes/2026-11-19-local-preview/run-fixture.sh`** — now a 2-line
  MacBook wrapper: pins the macOS PATH and the local PG 18.7 build, then execs
  `scripts/gate.sh`. Nothing it checked was removed; the same lines moved to
  `gate.sh` (plus the new `arclet version` receipt line, this lane's mandate).
- **`scripts/macbook-gate.py` (minimal plumbing, NOT in this lane's listed
  ownership — flagged for the integrator)** — two additive edits required by
  the refactor: (1) ship `scripts/gate.sh` into the MacBook workspace tar (it
  would otherwise be missing there and the runner would fail); (2) `--red`
  now also strips `go vet `/`go test ` lines from `gate.sh`, because those
  lines moved out of the runner. Checkouts at the pre-refactor base are
  unaffected: their unpatched `macbook-gate.py` pairs with their
  self-contained runner.
- **`.github/workflows/ci.yml` (new)** — `ubuntu-latest` (x86_64: first native
  amd64 evidence for C1, not a substitute for C1's full Linux runtime work),
  Go 1.26.11 via `actions/setup-go`, PostgreSQL 18 from the PGDG apt repo so
  the gate boots its own scratch cluster on a Unix socket exactly like the
  MacBook (a `postgres:18` service container would need a different DSN path
  and cannot do `initdb` per run), python3 preinstalled. Actions pinned by
  full commit SHA (checkout v7.0.1, setup-go v7.1.0, upload-artifact v7.0.2),
  `permissions: contents: read`, no secrets, concurrency group
  `ci-${{ github.ref }}` with cancel-in-progress, `timeout-minutes: 20`.
  Triggers: `pull_request` → `spike/s1-engine` + `main`, `push` →
  `spike/s1-engine`. The receipt log is uploaded as the `receipt` artifact
  (also on failure).

## `arclet version`

`arclet version` prints one line: `arclet <module version> rev <vcs.revision>
<clean|dirty>` from `runtime/debug.ReadBuildInfo` (stdlib only, no new
dependencies). A build made outside a git worktree — the gate workspace ships
no `.git` — has no `vcs.*` settings and prints `rev unknown` rather than
inventing a revision; a CI build of a real checkout stamps the head SHA and
dirty flag into the receipt.

## Receipts

Receipts from `scripts/macbook-gate.py` (MacBook, Go 1.26.11, PostgreSQL 18.7
scratch cluster, runner `run-fixture.sh` → shared `scripts/gate.sh`).

| File | Gate | Result | Proves |
|---|---|---|---|
| [`version-red.log`](version-red.log) | full, workspace `arclet-gate.3o3kNY`, exit 1, sha256 `1dd8d973…c6741fa0` | `vet: cmd/arclet/version_test.go:31:12: undefined: runVersion` | Against the unchanged code, the lane's checks cannot even compile: the test exercises a `runVersion` API that does not exist yet. |
| [`version-green.log`](version-green.log) | full, workspace `arclet-gate.1JSqaL`, exit 0, sha256 `e2db0365…602dfc0` | 68 `--- PASS`, 0 FAIL; smoke ends `PASS: terminal → Unix socket → PostgreSQL → SSE fixture…`; receipt contains `arclet (devel) rev unknown clean` | gofmt clean, `go mod verify`, govulncheck, `go vet`, full `go test -v`, build, `arclet version`, and the full preview smoke pass through the NEW shared-script path (runner wrapper + shipped `scripts/gate.sh`) with the implementation in place. |

The RED run used the pre-refactor self-contained runner (captured first, per
TDD); the GREEN run is the first execution of the refactored
runner → `scripts/gate.sh` chain on the MacBook, so it doubles as the
regression proof that the refactor preserved the gate (same checks, same
smoke PASS lines as prior lanes' receipts).

## CI run

- Run: https://github.com/NevrLabs/arclet/actions/runs/44745479834
  (workflow `ci`, job `gate`), head `a800fcd3d918`, conclusion **success**,
  job duration **175 s** (started 2026-11-20T13:34:26Z, completed
  13:37:21Z). Raw log: [`ci-run.log`](ci-run.log).
- Receipt evidence: `go version go1.26.11 linux/amd64`, `all modules
  verified`, `No vulnerabilities found.`, 210 `--- PASS` / 0 `--- FAIL`,
  the full preview smoke (final line `PASS: terminal → Unix socket →
  PostgreSQL → SSE fixture…`), and the VCS-stamped build line
  `arclet v0.0.0-20261120133420-717848478a17+dirty rev 717848478a17640dfe9f3e638b21719b8f74baa8 dirty`
  — the PR merge ref stamps a real revision and dirty flag on native
  linux/amd64, which the unstamped MacBook workspace cannot do.
- First run was green; no iteration was needed. The `receipt` artifact
  (upload step success) carries the same log for every future run, including
  failures (`if: always()`).

## Review follow-up

- CI-01: [MacBook GREEN](ci-review-green.log) pins the transferred wrapper (`gate.sh`) and `scripts/gate.sh` once each. All 41 pins match: 68 top-level passes, 142 subtest passes, two expected skips, 14 smoke passes, clean vulnerability scan, exit 0. SHA-256 `b0e2329ab4b778203530a34dedbf85d94ed757c57225b620cb92137c6933942f`.
- CI-02: the [before-fix focused invocation](ci-review-red.log) incorrectly exited 0 after the full suite and 14 smoke checks. The [fixed focused invocation](ci-review-focused.log) runs only `TestCancelAdmission` (four subtests), no preview smoke, exit 0. The hardening RED replay remains pinned to its historical revision.
- CI-03: the workflow writes its receipt under `$RUNNER_TEMP` and requires `arclet version` to report the actual checkout revision as `clean`. The [MacBook Git fixture](check-version-stamp.sh) reproduced `dirty` with the receipt inside the checkout and `clean` at the same revision with the receipt outside ([log](ci-review-version-stamp.log)). This is not a GitHub Actions run.
- CI-04: the workflow does not persist checkout credentials and requires the sole primary key to match the [published PGDG signing fingerprint](https://www.postgresql.org/download/linux/ubuntu/) before installing it.
- The launcher change stays with the wrapper. The [post-refactor `--red` check](ci-review-red-mode.log) pins the shared script with only vet/test lines removed, runs no Go tests, and retains the build, vulnerability scan and all 14 smoke checks. This verifies the mode's scope, not a product failure.

Local checks of the workflow shell confirmed that a dirty stamp fails, a nonzero gate exit survives `tee`, and a fingerprint mismatch stops before key installation or APT. These checks used stand-ins for the gate and system writes; they do not exercise GitHub Actions or artifact upload.

## What is not verified

- CI green-on-PR-head: verified — run 44745479834, success, 175 s. The
  `main` trigger only fires after integration merges there.
- amd64 evidence covers compile + test + smoke in CI; C1's "full turn,
  restart, recovery on Linux amd64" runtime matrix is still open.
- The review follow-up's clean VCS stamp and failure-path artifact upload
  have not been exercised on GitHub Actions.
- Fork-safe runners: the workflow assumes GitHub-hosted runners; no fork-PR
  path was tested (repo is private, workflow needs no secrets, so fork PRs
  would run with read-only token by default — unverified).

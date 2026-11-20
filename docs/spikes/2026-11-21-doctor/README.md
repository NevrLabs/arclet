# Spike: C4 `arclet doctor` / `arclet status` (lane doctor, 2026-11-21)

Code: [`cmd/arclet/doctor.go`](../../../cmd/arclet/doctor.go),
[`cmd/arclet/doctor_test.go`](../../../cmd/arclet/doctor_test.go), additive
dispatch / `/status` route / shared-check extraction in
[`cmd/arclet/main.go`](../../../cmd/arclet/main.go), `-- lane: doctor` block in
[`internal/engine/schema.sql`](../../../internal/engine/schema.sql). Receipts
from `scripts/macbook-gate.py` (MacBook, Go 1.26.11, PostgreSQL 18.7 scratch
cluster, runner `docs/spikes/2026-11-19-local-preview/run-fixture.sh`).

## Receipts

| File | Gate | Result | Proves |
|---|---|---|---|
| [`doctor-red.log`](doctor-red.log) | full, exit 1, checkout `a9219e8`, sha256 `e7cb2943…d93057` | `vet: cmd/arclet/doctor_test.go:73:35: undefined: check` | Against the unchanged command, the lane's checks cannot even compile: the tests exercise an API (`doctorChecks`, `runDoctor`, `writeStatus`, `runStatus`, `printStatus`) that does not exist yet. It does **not** exercise the test bodies. |
| [`doctor-green-compilefail.log`](doctor-green-compilefail.log) | full, exit 1, checkout `00ba670`, sha256 `797d52e8…107c30` | `doctor.go:139: assignment mismatch: 2 variables but strings.Cut returns 3 values` | An intermediate round kept as honest evidence: the first implementation had an arity bug, caught by the gate's package load, fixed in `8166141`. |
| [`doctor-green.log`](doctor-green.log) | full, exit 0, checkout `9ba9568`, sha256 `732df4ed…ae6fb` | all five packages `ok` (77 top-level PASS, 2 unrelated skips); smoke ends `PASS: doctor OK after init; status prints aligned counts with no prompts or secrets` | gofmt clean, `go mod verify`, `govulncheck` clean, `go vet ./...`, `go test -v -count=1 ./...`, build, and the extended preview smoke pass with the implementation. |

Between RED and GREEN, three further gate rounds failed fast at the compile
stage on test-side issues and their logs are not kept: `testing.T` has no
`Getenv` (`4c50f8c`), `t.TempDir()` subdirectories are created `0777&~umask`
so they fail the private-home check (`7354f9e`), and long `t.TempDir()` paths
overflow the macOS 104-byte `sun_path` limit for the fake gateway socket
(`9ba9568`). The fixes are visible in the branch history.

## What the tests prove

- **Every doctor check** (`TestDoctorHome`, `TestDoctorKey`, `TestDoctorDSN`,
  `TestDoctorDatabase`, `TestDoctorProvider`, `TestDoctorGateway`): missing /
  wrong-mode home and key are refused with an actionable hint (`arclet init`,
  `chmod 0700`); unset or unparseable DSN is refused; the DSN line reports
  only the transport type (unix socket / loopback TCP / remote TCP with
  sslmode) and never echoes the DSN; unreachable database fails and skips the
  dependent checks with `errSkipped`; uninitialized schema fails with an init
  hint and passes after `engine.Schema`; the loopback plaintext-secret rule
  surfaces without the opt-in; a stored credential must decrypt; a missing
  socket reports `arclet serve`.
- **Healthy run** (`TestDoctorHealthyRun`): on a fully working install
  (temp home + key, scratch DB, loopback endpoint + opt-in, stored secret,
  fake gateway) `runDoctor` returns nil with exactly nine OK lines, and the
  output never contains the DSN, the provider token, or the key bytes (hex).
  Breaking the key mode makes it exit nonzero.
- **Status counts** (`TestStatusHandlerCounts`): `/status` returns sessions,
  per-state task counts, oldest ready task age from the DB clock, running
  attempts, enabled schedules and next fire (RFC3339), runtime id, uptime —
  and no prompt or session text.
- **Status output** (`TestStatusPrint`, `TestStatusCommandNeverLeaks`):
  aligned printing is exact, `-1` renders `none`, and fields a gateway might
  add (token, prompt) never reach the printed report.
- **End to end** (extended `preview-smoke.py`): before `arclet init`, doctor
  exits 1 with FAIL lines and the init hint and no DSN leak; after init, with
  the gateway running, doctor exits 0 with no FAIL and no DSN / token / key
  material; `arclet status` prints the aligned counts with no prompt, session,
  or secret material.

## Scope of the evidence and what is not verified

- The UTF8-encoding refusal branch is shared with `serve`'s startup check but
  is not exercised against a non-UTF8 database here (no LATIN1 cluster in the
  gate); the OK path is covered.
- A home directory owned by a different user (uid mismatch) is not tested —
  it needs root; the check is the same `socketPath` validation the gateway
  client has used since S1.
- A gateway answering `/sessions` with a non-200 status is not tested.
- No `-race` run of the new tests (E4 remains open backlog).
- The `-- lane: doctor` block **edits an existing table** (`task.created_at`,
  declared per the integration rules); databases initialized before this lane
  refuse to serve via the new `schemaCheck` probe with the apply hint, but no
  test runs a pre-lane database through `init`-less upgrade.
- The A7 migrations lane replaces the per-table probes (including the new
  `created_at` probe) with a `schema_version` check; `schemaCheck` is kept a
  thin call for exactly that swap.

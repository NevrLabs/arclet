# Wave 1 integration (lanes linux, gaps, sched, stream, import)

Branch `integration/w1` merges the five lane heads onto `spike/s1-engine` @ `2c1bd3e`:
linux `6dfc70d`, gaps `1db6436`, sched `f519d23`, stream `7d262a9`, import `5805500`.

Conflict resolution (all in the merge commits):
- `cmd/arclet/main.go`: usage line union; stream's cancel/live routes and sched's `addScheduleRoutes` both kept; import's `historyRows` replaces the inline history query.
- `internal/engine/schema.sql`: sched and import DDL blocks both appended.
- `cmd/arclet/import.go`: native rows in `historyRows` use stream's `turnPromptSQL`/`turnStateSQL`/`turnTextSQL`, so cancelled turns read as `cancelled` in history (semantic fix, not a textual conflict).

| Receipt | Result |
|---|---|
| [w1-combined-missing-fixture.log](w1-combined-missing-fixture.log) | exit 1: import smoke needs `docs/spikes/2026-11-20-import/hermes-schema.sql`, which the gate launcher does not ship by default. Harness gap, not a code failure. |
| [w1-combined.log](w1-combined.log) | exit 0 with `--include docs/spikes/2026-11-20-import/hermes-schema.sql`: 48 top-level and 127 subtest PASS, 2 skips, 0 FAIL; all 13 smoke PASS markers including Hermes import, ACP streaming + cancel, TUI cancel, schedule fire-once. |

Not verified here: Linux (see lane linux receipts), real T3 client, hosted route. Lane reviews pending before this lands on `spike/s1-engine`.

## Wave 1, round 2 (`integration/w2`)

Rebuilt from the reviewed-and-fixed lane heads: hardening `5b3869a` (already contains `integration/w1`), then `spike/s1-engine` `934342a`, linux `fe79e63`, sched `fd4fe78`, stream `57b94e1`, import `384824e`, security `06fae16`, parity `5e29297`. Gaps `1db6436` came in through `integration/w1`.

Conflicts, all resolved as unions:
- `cmd/arclet/main.go`: the sched and import startup probes both kept.
- `go.mod`: hardening's upgraded `x/crypto`, `x/sync`, `x/sys`, `x/text` kept; import's `modernc.org/sqlite` kept in the direct block; `go.sum` unchanged from hardening, which already carried the sqlite hashes.

| Receipt | Result |
|---|---|
| [w2-combined.log](w2-combined.log) | MacBook, Go 1.26.11, exit 0: 67 top-level / 142 subtests PASS, 2 skips, 0 FAIL, `No vulnerabilities found.`, all 14 smoke PASS markers. Records its checkout commit. sha256 `fcd01b982803ef5565dd592e85d04f6e185e354ab951fba8c3b1c2bae77b00ae` |

Not verified here: Linux (lane linux receipts are for the pre-fix code), real T3 client, hosted route, `-race`.

## Wave 2: migrations and ACP session reopen

Combined the locally verified A7 migration and key-diagnostic changes with B1 session reopen and its three review tests, on `integration/w2` at `15e22fc4d9609915c95c70a3de32c794dc99c471`. This is an uncommitted integration candidate. The shared CLI, pilot notes, and smoke harness merged cleanly against `66b5bd1`; both migration and replay smoke checks ran in the combined gate.

The [first attempt](w2-migrate-acpload-missing-fixtures.log) exited `1` before Go checks because this checkout's launcher omitted both SQL fixtures. Restored automatic transfer of `docs/spikes/*/*.sql` from the lane launcher, then reran:

```sh
python3 scripts/macbook-gate.py --timeout 240 \
  --runner docs/spikes/2026-11-21-migrate/run-fixture-low-fd.sh \
  --out docs/spikes/2026-11-20-integration/w2-migrate-acpload.log
```

The [combined MacBook gate](w2-migrate-acpload.log) exited `0`: 75 top-level tests, 144 subtests, two expected skips, 21 smoke checks, and a clean vulnerability scan. All 46 pins match, including the runner and both SQL fixtures. Receipt SHA-256: `94be9d3fdabbcbdce8476c1b13cff0183fea5037bc27c02a8660ffee62e0ef8c`.

### Shared CI gate integrated locally

Added reviewed CI lane `cd335d0` to the candidate and pinned both the Hermes and legacy migration SQL fixtures in the shared gate. `actionlint` and shell syntax checks passed. The [shared-gate MacBook run](w2-migrate-acpload-ci.log) exited `0`: 76 top-level tests, 144 subtests, two expected skips, 21 smoke checks, and a clean vulnerability scan. All 49 pins match; receipt SHA-256 `d35322ca923fe12af16992416c7bf763bc3d3b3aece65c131f79f5362a5986a2`. The shipped archive has no `.git`, so its version reports `rev unknown`; this does not replace the hosted clean-revision check.

### Native Linux arm64 service recovery

The [systemd smoke](w2-systemd-cleanup.log) ran under a real systemd user manager in the MacBook's Colima Linux arm64 VM, with PostgreSQL 18.7 and Go 1.26.11. All four assertions passed: the user unit served, SIGKILL triggered automatic restart, graceful stop drained and released the lease, and both original request IDs recovered without resubmission. Exit `0`, all 49 source pins match; receipt SHA-256 `1c34ec0ee38aa92f5981a528b0a256e4174a09049c8512d99bcd1677db00ddbb`.

The [first run](w2-systemd.log) passed the same service assertions but exited `1`: automatic Go toolchain extraction left the disposable MacBook module cache read-only despite `-modcacherw`. The runner now makes that job-local cache writable before removing it. The systemd fixture explicitly opts into sending its synthetic secret to a loopback HTTP stub; the shipped unit and Arclet's default refusal did not change.

The [isolated T3 CLI and web gates](../2026-11-21-t3/README.md) passed first turn, same-thread continuation after a scratch T3 server restart, visible paragraph streaming, and durable Stop. The packaged Electron client was not exercised. Doctor, backup, and tools are not part of this candidate. Native Linux amd64 and hosted-provider acceptance remain separate gates.

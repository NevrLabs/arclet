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

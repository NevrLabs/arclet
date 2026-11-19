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

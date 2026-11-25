# C4 + A7: doctor/status on numbered migrations

Baseline: `integration/w2` at `15e22fc4d9609915c95c70a3de32c794dc99c471` plus local A7/B1/CI/T3. C4 donor: `dffd204cdd446f58ca5a52688c57dd9914673ec3`. Compose the independently reviewed C4 implementation with the [A7 runner](../2026-11-21-migrate/README.md), under the preview subset of [ADR 0001 P4](../../adr/0001-arclet-core.md#p4-database-layout-compatibility-and-rollback-window).

Back up the database and stop all Arclet writers. Run `arclet migrate --plan`, then explicitly run `arclet migrate` and restart the gateway. `0005_task_created_at.sql` adds `task.created_at`; its volatile `clock_timestamp()` default rewrites `task` under an exclusive lock. Pre-existing tasks get their creation timestamps during migration, not at original submission. Do not run it as an online upgrade. `arclet init` remains the fresh-install path. `doctor` and `serve` share the read-only A7 schema check; `status` only talks to the Unix gateway. A doctor-era pre-ledger schema with the extra column is not an approved legacy layout and is refused, not silently adopted.

The fixture verifies the issued 0001–0004 bytes against fixed checksums. It seeds a four-row ledger with existing tasks, an attempt and a schedule. Before upgrade, plan, doctor, serve and status must leave the catalog, ledger, fixture rows, sequence and install directory unchanged. After explicit upgrade, versions 1–4 and the existing data must survive, the fifth checksum and new default must match, and the real gateway `/status` and CLI must return counts without fixture prompts, session IDs, DSN, provider token or key bytes. Existing A7 migration smoke continues to check fresh/legacy convergence, drift, rollback and migration locking.

## Verification

The focused and full MacBook gates used the existing shared-lock launcher and disposable PostgreSQL 18.7. The [independent delta review](integration-delta-review.md) cleared the pinned source composition only. The delayed completion notice for `proc_b5ddae317dc9` matched the retained full receipt (exit 0, 53/53 inputs); no gate was repeated. Native Linux amd64 verification is still open: the existing `ubuntu-latest` CI evidence predates this composition, and the local full gate is macOS only. These gates do not establish P4 mixed-version admission, keeper rollback, or live upgrade readiness.

| Receipt | Workspace suffix | Result | SHA-256 |
| --- | --- | --- | --- |
| [RED](integration-red.log) | `4h59TH` | Exit 1 at the populated-v4 plan assertion: the unchanged A7 binary did not list 0005. No later assertions ran. | `a1b3864b40279b5f11d55f154c992330194fc011e891e36e6690aad81a66d3ed` |
| [Catalog](integration-catalog.log) | `Lu7KJ0` | Exit 0. Applied 0001–0005 to a fresh PG18 database in one transaction and ran `catalog.sql`. | `6987a2afec1357bb68b39d443d794df9055bc76bfebf9c847a228f3ed3cd9aee` |
| [GREEN](integration-green.log) | `6sneMU` | Exit 0. Formatting, 20 top-level focused Go tests and 4 subtests, CLI build, and 9 migration smoke groups passed; all 53 file pins match. | `1b16d5d2502286bba3ee31e6a0f7be6f681a60e2729d5b2e6539adc29670828e` |
| [Full gate](integration-full.log) | `r7DaSz` | Exit 0. 86 Go tests and 144 subtests passed, 2 skipped; 24 smoke checks passed and the vulnerability scan reported none. All 53 file pins match. | `4f2e5677328cb934bb0172f41d9c63a3448351c3ea4acb60ce2c1263b48df15e` |

Measured `currentCatalog`: `79fbf9c4cd3dcd1aca90e85eb61ddc3b525c88dc4349e5ec36525afd2dff1193`. The [populated-v4 fixture](populated-v4.sql) matches the checksums for migrations 0001–0004 in the [existing A7/B1/CI receipt](../2026-11-20-integration/w2-migrate-acpload-ci.log). The earlier receipts pin their own inputs; the GREEN smoke also covers pre-ledger doctor-era refusal. All four verification runs completed; no surviving gate job to recover.

Focused rerun from the integration checkout (use a new receipt path):

```sh
python3 scripts/macbook-gate.py --out docs/spikes/2026-11-21-doctor/integration-recheck.log -- /bin/bash -ec '
  go version
  test -z "$(gofmt -l cmd/arclet/{doctor.go,doctor_test.go,main.go} internal/engine/migrate.go)"
  go test -v -count=1 -timeout 2m ./cmd/arclet -run "^Test(Doctor|Status|ACPLoad|ACPStop|Version)"
  go build -o "$PWD/arclet" ./cmd/arclet
  python3 docs/plans/preview-smoke.py "$PWD/arclet" --migrations-only'
```

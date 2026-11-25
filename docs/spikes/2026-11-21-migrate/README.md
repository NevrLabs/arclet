# A7: numbered Arclet schema migrations

Independent GLM Flash source review: **GO** on the candidate at base `66b5bd142c6fe1801d6bd37d586fb27efbd9a2b7` (uncommitted delta manifest SHA-256 `a768e9a96a8fe3ef454f6b71b432a0ce5f4604d7f31f186a121f5ddc5f338203`). [ADR 0001 P4](../../adr/0001-arclet-core.md#p4-database-layout-compatibility-and-rollback-window) governs. This is a preview schema gate, not P4 release manifests, mixed-version admission, or keeper rollback.

- Use `arclet migrate --plan` for a read-only snapshot. After backing up and stopping all Arclet writers, `arclet migrate` applies pending work. `arclet init` uses the same runner for an empty database, retaining the key/setup rollback boundary. `serve` (and the doctor integration hook) only checks readiness, never upgrades.
- Number the frozen `d94011d` baseline, reviewed schedules, reviewed Hermes archive, and reviewed hardening as 1–4. Store one SHA-256 per applied migration in `arclet_core.schema_version`; never edit issued SQL. Take a database-local transaction advisory lock before inspecting or changing the schema, commit all DDL and ledger rows together, and leave invalid old data untouched on refusal.
- A pre-ledger schema is adopted only if its PostgreSQL catalog matches the baseline plus an exact subset of the three reviewed blocks. An absent `arclet_core` is fresh. Earlier experimental lane variants and manual changes are not blessed. Fail closed rather than guessing based on table names. The fingerprint is about structure, not table data, sequence positions, owners, or grants. Current ledgers must also match the expected runtime catalog; pending upgrades verify the final catalog before commit. A plan reports steps, not whether existing row data will pass a new constraint.
- A cancelled turn remains `task.state = 'done'`, `task.result = {"cancelled": true}` (JSONB), and no committed assistant reply for that admission. Native history/live expose `cancelled`. No rewrite or `cancelled` task-state enum value is needed. Pre-A5 binaries can misread that marker; pre-ledger binaries cannot enforce a future ledger, so this does not authorize downgrades to those binaries.

## Local checkpoints

1. Confirmed assigned worktree and clean base; read P4 and swarm brief. No Arclet gate process was visible on the MacBook before starting. The baseline contains no doctor command; preserve the `schemaCheck` hook used by the separate doctor lane rather than modifying its files.
2. Test first: the [RED receipt](red.log) reached the populated baseline and failed on the missing `migrate --plan` command before any Go changes. It also records all eight catalog pins from the frozen [legacy fixture](pre-ledger.sql). [Setup attempt 1](red-1-macbook-fds.log) hit MacBook system file-descriptor exhaustion; [attempt 2](red-2-macbook-db.log) still failed on PostgreSQL template copying. The [fixture runner variant](run-fixture-low-fd.sh) limits file handles and selects synchronous I/O for its disposable cluster only.
3. Implemented the shared readiness hook and migration runner, including a check for missing or changed runtime objects behind a current ledger. The migration ends its local DDL search path before comparing the catalog. The separate doctor branch currently adds `task.created_at` in the retired schema file; the integrator must carry it as a new numbered migration, add it to the `migrations` list, update `currentCatalog` from the fresh catalog, and drop the duplicate `schemaCheck` implementation, keeping doctor’s call to that hook. If the doctor-era schema was installed before integration, do not bless it implicitly; decide whether to add an explicit adoption fixture and pin.
4. MacBook: Go 1.26.11 `darwin/arm64`, disposable PostgreSQL 18.7. Gate used the shared `~/.cache/hermes-verification.lock`. No surviving gate or fixture PostgreSQL was observed at handback. The full gate was attempted but is not green.

## Receipts

Run from this worktree. The lane runner retains all default checks in full mode and only changes disposable fixture resource settings; `--red` omits vet and Go tests. SQL fixtures ship automatically.

```sh
D=docs/spikes/2026-11-21-migrate
python3 scripts/macbook-gate.py --runner "$D/run-fixture-low-fd.sh" --red --out "$D/red-recheck.log"
python3 scripts/macbook-gate.py --runner "$D/run-fixture-low-fd.sh" --out "$D/green-recheck.log"
```

The RED command above is for the baseline with the test inputs, not for the current Go implementation. The original RED predates the extra drift test and runner pinning changes; it proves only the missing plan entry point.

| Receipt (all exit 1) | MacBook workspace suffix | Result |
| --- | --- | --- |
| [RED](red.log) | `8i0cwb` | Reached populated `d94011d`, collected eight catalog pins, then baseline CLI rejected `migrate --plan`. |
| [Earlier candidate](green-2-import-rerun.log) | `FYbukI` | All Go tests and six earlier migration smoke groups passed; existing import rerun failed without a diagnostic in the receipt. |
| [Candidate smoke](smoke-final.log) | `sM57PD` | All six final migration groups passed; later duplicate-gateway smoke failed. |
| [Best full-gate receipt](green-5-existing-smoke.log#L510) | `RA8Ik2` | Formatting, module verification, vulnerability scan, vet, build, 67 top-level Go passes, 142 subtest passes, 2 expected skips, and all six migration smoke groups. The broader smoke stopped at duplicate `serve` with `secret key must be an owned 32-byte regular file with mode 0600`, not the expected gateway-lock refusal. Cause not proven. |
| [Last full attempt](green-6-macbook-fds.log) | `OPeaSS` | PostgreSQL connection failures during Go tests; recovered the existing receipt with `--fetch` after `exit` existed. MacBook had 122,856 of 122,880 system-wide descriptors open at recovery. |

Best full-gate SHA-256: `f6c298d265a7a87d185a507e60d9225b314cf9f2be30da1d0a0de636c5b04e30`. Its 44 checkout file pins match, including all Go/SQL and the final smoke. RED SHA-256: `a8439b802f6cfa873bc96b5ef827c43d341f1f69ef1ed692910b5c6f9fe0c1cd`. Remaining logs retain unsuccessful intermediate runs: PG template or file-descriptor pressure, early fixture-home reuse, and a catalog comparison that initially used the DDL search path.

The six passing A7 groups cover populated upgrade and read-only plan (six rows and next task ID preserved), eight legacy catalogs versus fresh `pg_dump` (except ledger, owners and privileges), pre- and post-adoption drift, rollback on an invalid legacy request ID, ahead/checksum/gap refusal by plan/apply/serve, and two observed PostgreSQL advisory-lock waiters converging on one ledger. No doctor command exists at this base; the merged command, full end-to-end gate, Linux runtime, other PostgreSQL versions, and P4 mixed-version or crash-durability claims are not verified.

## Review follow-up

Source GO does not clear the full gate. Duplicate `serve` returned a key-file diagnostic; the pre-existing key reader reports the same diagnostic when opening the file fails, so descriptor exhaustion is plausible but unconfirmed. The earlier import rerun failure was not reached again. A follow-up MacBook read showed 122,819 of 122,880 system-wide file slots in use; no rerun was started. The next full gate needs to reach and pass both checks. Update active `schema.sql` references when integrating A7; keep historical receipt paths intact.

### Key-open diagnostic (after source review)

The key reader now distinguishes process-wide `EMFILE` and system-wide `ENFILE` from invalid key files, without exposing the path or changing what is accepted. The regression gives the test process a temporary three-descriptor limit for one read of a valid fixture key. It does not exhaust the host or start PostgreSQL.

Run `python3 scripts/macbook-gate.py --runner docs/spikes/2026-11-21-migrate/run-key-diagnostic.sh --out <new-receipt>` from this worktree.

| Receipt | Exit | Result |
| --- | ---: | --- |
| [RED](key-diagnostic-red.log#L77) | 1 | The real per-process open failure returned the misleading key-format error. |
| [GREEN](key-diagnostic-green.log#L76) | 0 | 7 top-level tests and 37 subtests passed, including the new diagnostic and the existing unsafe-path checks. |

All five pins in each receipt match its intended inputs. This confirms the diagnostic bug, not the cause of the historical duplicate-serve failure. System-wide `ENFILE` was not induced.

### Full gate after restoring MacBook headroom

Raised the running MacBook's `kern.maxfiles` from 122,880 to 139,264 without restarting services or changing boot configuration. The [full gate](full-after-host-headroom.log#L512) on workspace `arclet-gate.Gys8vJ` exited `0`: 68 top-level tests, 142 subtests, two expected skips, 20 smoke checks, and no vulnerabilities reported. All 45 pins (including the runner) match; receipt SHA-256 `3fe550b48a2d1ec19394a813233eb207dcb80c5686e04ad417e8bb47b904ccb5`.

Duplicate `serve` reached the expected lock refusal, and the Hermes import reruns were idempotent. Neither historical failure recurred; the exact cause of the old errors was not independently established. This is lane verification, not the merged doctor or Linux gate.

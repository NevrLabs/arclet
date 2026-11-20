# Lane backup receipts (C6) — 2026-11-21

Branch `lane/backup`, base `66b5bd1` (`spike/s1-engine`). Every run used the
default gate runner through the shared MacBook lock; no `--red` and no custom
`--runner`, so each receipt's `gate.sh` pin (`13de994c…`) equals the repo's
`docs/spikes/2026-11-19-local-preview/run-fixture.sh` at this commit.

## Receipts

| Receipt | Exit | Workspace | sha256 | Outcome |
|---|---|---|---|---|
| [backup-red.log](backup-red.log) | 1 | `/Users/rpw/work/arclet-gate.28AmN0` | `40f6295b100d870a2fc6b7dcc82aa74dda5b6057d119d9f42fea8578861655bd` | RED: `vet: cmd/arclet/backup_test.go:40:12: undefined: runBackup` |
| [backup-green-1-tgetenv-compile.log](backup-green-1-tgetenv-compile.log) | 1 | `/Users/rpw/work/arclet-gate.JcffXR` | `a7183aa4864f546b00ba03d2cc62c1233283127d5dae97531b99905a0c5460d3` | First GREEN attempt: `vet: cmd/arclet/backup_test.go:71:32: t.Getenv undefined` |
| [backup-green-2-leaksan-tempdir.log](backup-green-2-leaksan-tempdir.log) | 1 | `/Users/rpw/work/arclet-gate.KGXvJQ` | `c8e29b6b6163317a18461040999f4af08e3c8959589738ceb61a8f984dca9ca5` | Tests compiled; `TestBackupNeverPassesCredentialsOnArgv` and `TestBackupIncludeKey` failed (see below) |
| [backup-green-3-corrupt-manifest-order.log](backup-green-3-corrupt-manifest-order.log) | 1 | `/Users/rpw/work/arclet-gate.BExYq9` | `7500da65566286dd6386b23cc47f0f4c20c26283de25ddaaf09c8305fbaeb958` | All Go tests passed; smoke failed at `backup_drill` line 497: the corrupted-dump case ran before its manifest was written |
| **[backup-green.log](backup-green.log)** | **0** | `/Users/rpw/work/arclet-gate.zuS9ay` | `fed7e97135151d14363394a3b7a0f03227416af0417d11470db277ec1a720dd1` | **GREEN: 71 top-level PASS, 0 FAIL, 2 skips; 142 subtests PASS; full smoke PASS** |

Failed attempts are kept as evidence per the gate rules. What they fixed:

1. `t.Getenv` does not exist (test-side `os.Getenv`).
2. The leak check wrongly scanned the child `PG*` *environment* for the
   password; the environment is the sanctioned channel — only argv must be
   free of it. Also, a raw `testing` temp dir does not satisfy the
   `ARCLET_HOME` private-home check on darwin; the test now creates an
   explicit `0700` install directory (the same pattern as
   `TestSocketPathUsesCleanHome` and the Python smoke).
3. The smoke wrote `corrupt.json` after the first corrupt-dump run; the
   manifest must exist up front (carrying the good sha) to prove checksum
   refusal, then be rewritten with the corrupt sha to prove `pg_restore`
   still fails.

## Gate command lines

From the checkout root, for each receipt above (only `--out` differed):

```
python3 scripts/macbook-gate.py --out docs/spikes/2026-11-21-backup/<receipt>.log
```

Default transfer set only: `cmd/`, `internal/`, `go.mod`, `go.sum`,
`docs/plans/*.py`, `docs/spikes/*/*.sql` — no extra `--include` fixtures were
needed. The green run timed out once on the local (Terminus) side after 300 s;
the job was recovered with `--fetch /Users/rpw/work/arclet-gate.zuS9ay` — no
duplicate was launched.

## Pinned source states

- RED receipt pins `cmd/arclet/backup_test.go` at `7c3fbf17…` and
  `docs/plans/preview-smoke.py` at `e805e937…` (pre-lane smoke). The RED
  commit reproduces the test file byte-exactly.
- GREEN receipt pins `cmd/arclet/backup_test.go` at `3ebff1e6…` and
  `docs/plans/preview-smoke.py` at `0fa284c0…` — the final committed states.
- Non-repo pins expected in every receipt: the workspace `gate.sh` copy
  (`/Users/rpw/work/arclet-gate.*/gate.sh`, identical bytes to the repo
  runner) and workspace-local paths.

## What the tests prove (acceptance → evidence)

| Acceptance condition | Evidence (GREEN receipt) |
|---|---|
| DSN never on a command line; credentials reach `pg_dump` only via `PG*` env | `TestBackupNeverPassesCredentialsOnArgv` — a recording `pg_dump` stand-in proves argv is exactly `-Fc -f <path>` with no DSN/password, and the child environment carries exactly one `PGPASSWORD` from the DSN (a stale base value is replaced) |
| Backup dir 0700 + owned; dump 0600; key not copied by default | Same test (mode assertions) plus the smoke's real-mode checks on the produced `backups/` dir and dump |
| `--include-key` copies the key with a loud warning | `TestBackupIncludeKey` — byte-identical copy, mode 0600, `WARNING` printed |
| Path/permission refusals | `TestBackupRefusals` (0755 dir refused with nothing written, missing/keyword-form DSN refused, unknown flag, missing `--out`) and `TestRestoreDrillRefusesDamagedBackups` (tampered dump, missing manifest, missing dump file, missing `--from`) |
| Manifest checksum gate precedes any database work | `TestRestoreDrillRefusesDamagedBackups` — the tampered-dump and missing-manifest refusals run with no `ARCLET_DSN` set |
| Drill on a corrupted dump fails | Smoke: byte-flipped dump refused at the checksum; the same corrupt bytes with a matching (lying) manifest still fail in `pg_restore --exit-on-error` |
| Backup → drill on real pg_dump/pg_restore/PG18: counts match, schema present, key decrypts a stored secret, scratch dropped, live DB untouched | Smoke `backup_drill`: `PASS: backup and restore drill matched live counts, refused corrupted dumps, and left the live database untouched` — asserts `arclet_drill_%` leftover count 0 and unchanged live session/task counts after the drill |

## Scope of the evidence / what is NOT verified

- All database runs are against a disposable passwordless PostgreSQL 18
  cluster on loopback/unix-socket with a superuser role. A non-loopback TLS
  DSN, a role without `CREATEDB`, and the `PGSSLMODE`/cert paths are untested.
- The cross-user ownership refusal is asserted in code but not testable as a
  non-root unit test; only the mode (0700) refusal is exercised.
- The systemd units and the launchd plist are templates: the plist was not
  `plutil -lint`-checked and no timer was installed on a running host (same
  lint-only scope as the C3 gateway units).
- Retention (`keep N`) is documented shell, not automated.
- Off-host/encrypted upload, WAL archiving/PITR, and schema-version pinning in
  the manifest are out of scope (see `docs/backup.md`, ADR S3 full gate).
- The `DROP DATABASE … WITH (FORCE)` cleanup ran on success and on the
  `pg_restore`-failure path (the lying-manifest case); a hard process kill
  mid-drill leaving a scratch DB was not exercised — the random name makes a
  leftover harmless but it would need a manual drop.

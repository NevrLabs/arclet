# Backups and the restore drill

PostgreSQL holds every conversation; the key file in `ARCLET_HOME/keys`
decrypts every stored provider secret. Back up both, store them separately,
and rehearse the restore. The command pair here is the backup → drill → verified restore path.

## Connection settings for both commands

Set `ARCLET_DSN` to one `postgres://` or `postgresql://` URL:

- Local Unix socket: `postgres://arclet@/arclet?host=/path/to/socket-dir&port=54329&sslmode=disable`.
  Leave the authority host empty. Supply a clean absolute socket directory
  (no `.` or `..` components, trailing slash, or comma) with `host`, and the
  optional port with `port`. `sslmode` may be omitted or `disable`.
- TCP: `postgres://arclet@db.example.net:5432/arclet?sslmode=verify-full&sslrootcert=/path/to/ca.pem`.
  Put one DNS name or IP address (bracket IPv6) and optional port in the authority.
  All TCP, including loopback, requires `verify-full` (chain and hostname) or
  `verify-ca` (chain only), plus an explicit absolute CA file path. Prefer
  `verify-full`. The tools do not fall back to unverified TLS, plaintext, or GSS
  encryption. Both forms default to port 5432.

Use explicit userinfo (`user` or `user:password`) and exactly one nonempty
**database path** using ASCII letters, digits, `_` or `-`. Backup uses that
path. The drill selects `postgres` to create/drop the scratch database, then
uses the same generated scratch name for `pg_restore` and the verification
queries. The database path and role name are each limited to 63 bytes. Query
`dbname` and `database` are never accepted. No other query fields, multiple
targets, repeated fields, or fragments are supported. Use percent encoding
for URL delimiters in values.

The tools do not use inherited `PG*` settings, service files, password files,
or default client certificates. Backup strips `PG*` from its child environment;
restore-drill refuses a nonempty `PG*` setting in its own environment because
its in-process PostgreSQL driver reads those settings. Unset them before
running the drill. Credentials are never put in argv or printed. An explicit
password reaches the PostgreSQL child only via its environment, which may be
visible to other processes with sufficient OS privileges. The child does not
prompt for a password, and Arclet does not relay raw child diagnostics.

## `arclet backup --out DIR [--keep N]`

Dumps the Arclet database with `pg_dump` (custom format). Each complete backup
is a `DIR/arclet-<UTC timestamp>/` directory containing a `.dump` and an adjacent
`.json` of the same base name. Both files are mode `0600`. The manifest records
file name, SHA-256, byte count, creation time, and the build's Git commit when available.

Use an operator-owned `0700` directory on a trusted local filesystem with
stable parent directories. Arclet creates `DIR` if missing and refuses a
symlink at `DIR`. Use one database per directory. Do not edit or replace it or
its contents during a run, or run older Arclet binaries against it concurrently.
Every backup locks `DIR`, even without `--keep`. An overlapping run on the
same `DIR` exits 1 with a busy error before staging or running `pg_dump`.

The command stages both files privately, checks the archive with offline
`pg_restore --list`, and publishes the pair with one rename. An occupied
destination is refused. A killed process may leave a hidden
`.arclet-backup-*` staging directory; it is not a backup. This is an atomic
visibility guarantee, not a power-loss durability guarantee or a restore test.

**No key is copied.** Keep `ARCLET_HOME/keys/secret.key` backed up separately,
offline on a different medium. The old `--include-key` flag is refused. If a
prior version created a colocated key copy, verify that you have a separate
recoverable copy before removing it from backup storage.

`pg_dump` and `pg_restore` are looked up next to `ARCLET_TEST_PSQL` (the
managed bundle layout used by tests) or on `PATH`.

## `arclet restore-drill --from FILE.dump`

Rehearses a real restore **without touching the live database**:

1. copies the dump into a private temporary file and verifies that copy's
   SHA-256 against the adjacent manifest before any database work. Both inputs
   must be regular files, not symlinks; the manifest is limited to 64 KiB.
2. creates a scratch database `arclet_drill_<random>` on the same PostgreSQL
   server (the role needs `CREATEDB`);
3. passes the verified copy to `pg_restore --exit-on-error` on stdin, without
   reopening the original file. A failed restore fails the drill even if
   the checksum matches;
4. checks the restored copy with the same read-only schema readiness check
   as `arclet serve` and reports session and task counts. An older schema may
   be recoverable with a separate, explicit migration, but is not ready for
   this binary. The drill never migrates it;
5. if stored secrets exist, checks that the separately held installation key
   decrypts one and discards the plaintext. An unavailable or mismatched key
   fails the drill. With no stored secrets, decryption is not exercised;
6. drops the scratch database (`WITH (FORCE)`), even on failure. Only after
   confirmed cleanup does it report the restored schema version and verified
   archive SHA-256 as ready.

Keep the dump and manifest in private, operator-owned storage and restore only
archives from trusted sources. The adjacent checksum checks integrity, not
authenticity. The drill needs temporary disk space for one copy of the dump;
it unlinks that copy before filling it and releases it when the drill exits.

A real restore is the same path without the safety net: create an empty
database, `pg_restore -d DB FILE.dump`, place the key copy at
`ARCLET_HOME/keys/secret.key` (mode `0600`, inside a `0700` `keys/`
directory), then `arclet serve`. Rehearse it end to end with the drill before
you need it — an unrehearsed backup is a hope, not a backup.

## Retention (`--keep N`)

`N` must be a positive integer; invalid values are rejected before any backup
work. Without `--keep`, Arclet does not scan or prune old backups. `--keep 7`
is an example, not a default.

After publishing, Arclet reopens and verifies the new pair and scans the old
pairs before deleting anything. Only immediate `arclet-<UTC timestamp>/`
directories with exactly the matching regular `.dump` and `.json` files count.
The manifest must match the archive name, timestamp, byte count and SHA-256.
Symlinks, malformed pairs, foreign entries, legacy flat backups and hidden
staging or prune directories are left alone and do not count.

Arclet keeps the newest N eligible backups (or all of them if fewer exist),
by timestamp in the name, not file modification time. If a clock rollback or
future-dated backups would put the new backup outside that set, nothing is
pruned. Otherwise, each victim is renamed to a hidden `.arclet-prune-*`
sibling before removal. Completed deletions are listed oldest first on stdout.
On error or cancellation after publication, `backup published; retention failed`
means exit 1: the new backup and its receipt remain, and completed deletions
are not undone. Later runs ignore hidden remnants; inspect them before removing
anything manually.

Before selecting or drilling the oldest retained archive, disable scheduling
and wait for active backups to finish. A verified pair is not a tested restore.

## Scheduling

These user-level examples run daily as the same user as Arclet, independently
of the gateway or model. Make PostgreSQL available and check that the configured
`PATH` finds both PostgreSQL clients. The examples assume `~/.local/bin/arclet`.

### Linux (systemd user timer)

1. Create `~/.config/arclet/backup.env` with mode `0600`, containing
   `ARCLET_DSN` as a `NAME=value` line (no `export`). Do not put it in the unit.
   Create the private output parent with
   `mkdir -p -m 0700 "$HOME/.local/share/arclet"`; Arclet creates the `backups`
   directory there if needed and retains 14 verified backups.
2. Copy [arclet-backup.service](../deploy/systemd/arclet-backup.service) and
   [arclet-backup.timer](../deploy/systemd/arclet-backup.timer) to
   `~/.config/systemd/user/`. Adjust `ExecStart` for a different install prefix
   and `PATH` if the PostgreSQL clients are installed elsewhere. Run
   `systemctl --user daemon-reload` and then
   `systemctl --user enable --now arclet-backup.timer`. Enable only the timer.
3. Check `systemctl --user list-timers arclet-backup.timer` and
   `journalctl --user -u arclet-backup.service`. Disable future runs with
   `systemctl --user disable --now arclet-backup.timer`; check that any active
   `arclet-backup.service` run finishes before working with the backups.

The persistent timer can catch up after the user manager starts again. For
startup at boot and continued operation after logout, ask your administrator
about lingering (`loginctl enable-linger USER`).

### macOS (launchd GUI LaunchAgent)

1. Copy [dev.arclet.backup.plist](../deploy/launchd/dev.arclet.backup.plist) to
   `~/Library/LaunchAgents/` and set mode `0600`. Replace the executable,
   backup directory and log paths with absolute paths (launchd does not
   expand `~`). Put logs in an existing private directory outside the backup
   directory. Set the client `PATH` and a passwordless Unix-socket
   `ARCLET_DSN` for your database; never put credentials in the plist.
2. Run `plutil -lint ~/Library/LaunchAgents/dev.arclet.backup.plist` and
   `launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/dev.arclet.backup.plist`.
   Check `launchctl print "gui/$(id -u)/dev.arclet.backup"` and the configured
   stdout and stderr log files for receipts and errors.
3. After any active run finishes, unload with
   `launchctl bootout "gui/$(id -u)/dev.arclet.backup"`. Remove the installed
   plist to prevent loading at the next GUI login.

This is a login agent, not a guarantee that backups run at unattended boot.

## What is not covered

- Off-host or encrypted upload of dumps.
- Point-in-time recovery (WAL archiving) — pg_dump is a snapshot.
- Schema version in the backup manifest (the drill reports the restored version).

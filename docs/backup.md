# Backups and the restore drill

PostgreSQL holds every conversation; the key file in `ARCLET_HOME/keys`
decrypts every stored provider secret. Back up both, store them separately,
and rehearse the restore. The command pair here is the preview equivalent of
ADR 0001's S3 backup gate (backup → drill → verified restore path).

## `arclet backup --out DIR [--include-key]`

Dumps the Arclet database with `pg_dump` (custom format) and writes:

- `DIR/arclet-<UTC timestamp>.dump` — the dump, mode `0600`;
- `DIR/arclet-<UTC timestamp>.json` — the manifest: file name, sha256, byte
  count, creation time, and the arclet commit when the binary was built from
  git (`arclet_commit`). A schema version is added when versioned migrations
  land (backlog A7).

Rules the command enforces:

- `ARCLET_DSN` must be URL form (`postgres://user@host/db`). Credentials reach
  `pg_dump` only through `PG*` environment variables — never a command line,
  never output. Nothing in the DSN is printed, logged, or stored.
- `DIR` must be (or is created as) a directory you own with mode `0700`; a
  group- or world-readable directory is refused, and nothing is written into
  one.
- A dump is built under a private temporary name and published by rename-like
  link only after `pg_dump` succeeded, so a failed run never replaces an
  existing backup.
- The key file is **not** copied by default. `--include-key` copies
  `ARCLET_HOME/keys/secret.key` to `DIR/secret.key` (mode `0600`) after
  printing a loud warning. Store the key copy separately from the dump —
  different medium, different location; a dump plus its key together is every
  stored provider secret. Prefer leaving the key out of routine backups and
  copy it by hand when your separate key backup changes.

`pg_dump` and `pg_restore` are looked up next to `ARCLET_TEST_PSQL` (the
managed bundle layout used by tests) or on `PATH`.

## `arclet restore-drill --from FILE.dump`

Rehearses a real restore **without touching the live database**:

1. verifies the dump's sha256 against the manifest beside it (a corrupted or
   altered dump is refused before any database work);
2. creates a scratch database `arclet_drill_<random>` on the same PostgreSQL
   server (the role needs `CREATEDB`);
3. runs `pg_restore --exit-on-error` into the scratch database — a dump that
   does not restore cleanly fails the drill even if its checksum matches;
4. runs read-only sanity queries: the core schema must be present, and it
   reports session and task counts for comparison against the live database;
5. when the restored database holds stored secrets and the install key is
   readable, decrypts one stored secret with it and discards the plaintext —
   a key that no longer matches fails the drill;
6. drops the scratch database (`WITH (FORCE)`), even on failure.

The drill never writes to the Arclet database itself.

A real restore is the same path without the safety net: create an empty
database, `pg_restore -d DB FILE.dump`, place the key copy at
`ARCLET_HOME/keys/secret.key` (mode `0600`, inside a `0700` `keys/`
directory), then `arclet serve`. Rehearse it end to end with the drill before
you need it — an unrehearsed backup is a hope, not a backup.

## Retention (keep N)

Keep a simple rolling window, e.g. keep the last 7 dumps:

```sh
ls -1t ~/.arclet/backups/arclet-*.dump | tail -n +8 | xargs rm -f --
```

Delete the matching `.json` manifest with each dump. After deleting, run
`arclet restore-drill` on the oldest survivor to prove the window still holds
a restorable backup.

## Scheduling

### Linux (systemd user timer)

1. The unit reuses `~/.config/arclet/gateway.env` (mode `0600`) for
   `ARCLET_DSN`; nothing secret goes on the unit's command line.
2. Copy [arclet-backup.service](../deploy/systemd/arclet-backup.service) and
   [arclet-backup.timer](../deploy/systemd/arclet-backup.timer) to
   `~/.config/systemd/user/`, then `systemctl --user daemon-reload` and
   `systemctl --user enable --now arclet-backup.timer`.
3. Check `systemctl --user list-timers arclet-backup.timer` and the journal.
   Daily at 00:00 with 15 minutes of jitter; `Persistent=true` catches up a
   missed run after suspend or downtime.

### macOS (launchd)

Copy [dev.arclet.backup.plist](../deploy/launchd/dev.arclet.backup.plist) into
`~/Library/LaunchAgents/`, replace the absolute-path placeholders (launchd
does not expand `~`), keep the plist at mode `0600`, then run
`plutil -lint` and `launchctl bootstrap "gui/$(id -u)" ...` as with the
gateway plist. The example runs daily at 03:15. Use a passwordless local DSN;
do not put credentials in the plist.

## What is not covered

- Off-host or encrypted upload of dumps (ADR 0001 S3 full scope).
- Point-in-time recovery (WAL archiving) — pg_dump is a snapshot.
- Schema version pinning in the manifest (lands with A7).

# S3: managed Postgres scratch slice

**Status: scratch slice passed on Apple Silicon macOS.** The [retained run](s3.log) refused duplicate startup, preserved the existing backup after an invalid dump, and restored roles and data into a second cluster. One idle snapshot summed 41,040 KiB across nine processes, counting shared pages more than once. PostgreSQL warned about the scratch password-file setting; both scratch clusters stopped and the runner exited zero. This is a subset of [ADR 0001 P7/S3](../../adr/0001-arclet-core.md), not an S3 verdict. The runner reuses the [S1 runner’s](../2026-11-19-s1-engine/run.sh) theseus-rs PG 18.7.0 Apple Silicon archive and pinned SHA-256, not a signed Arclet bundle.

## Run on the MacBook

From the checkout root on Apple Silicon macOS, as a non-root user with GitHub HTTPS access and `python3` for the shared lock wrapper:

```bash
mkdir -p "$HOME/.cache"
python3 -c 'import fcntl, os, subprocess, sys; lock = open(os.path.expanduser("~/.cache/hermes-verification.lock"), "a"); fcntl.flock(lock, fcntl.LOCK_EX); sys.exit(subprocess.call(["/bin/bash", sys.argv[1]]))' docs/spikes/2026-11-19-s3-postgres/run.sh
```

Keep combined stdout/stderr and the exit status as `s3.log` beside this README when collecting evidence. A pass ends with `S3 scratch slice exit=0` after both clusters stop. The harness takes no cluster paths or DSNs; all data and sockets live in a fresh mode-0700 `/private/tmp/arclet-s3.*` directory. PostgreSQL commands ignore inherited connection settings and use a scratch HOME. Local trust is limited to the private sockets, with TCP disabled. On failure the harness retains scratch and attempts normal shutdown only for servers it can identify through those sockets. If one cannot be identified or stopped, inspect the reported directory; do not delete it until both servers are confirmed stopped.

## What the run checks

- Verify the archive checksum before unpacking. Start with `shared_buffers=32MB`, `max_connections=20`, and default `fsync`; confirm socket-only connections. Record one idle `ps` snapshot before the first client connects: postmaster and direct children in KiB. The sum may count shared pages more than once; it is not unique RAM, peak usage, or a memory-budget verdict.
- Attempt a second `pg_ctl start` on the live scratch data directory. Require PostgreSQL’s `postmaster.pid` lock error, unchanged PID-file contents, and a successful query on the original server. Do not remove PID files or shared memory or signal a PID read from a file.
- Stage globals, a custom-format database dump and a settings/extension manifest. Require `pg_restore --list` before publishing one tar by same-filesystem rename. This exercises atomic visibility, not power-loss durability; listing the archive is not a substitute for restore.
- Intentionally corrupt the next staged dump before `--list`; require that specific rejection and recheck the previous tar’s SHA-256. Restore that published tar into separately initialized scratch PGDATA, replay globals without ignoring SQL errors, and check the login role’s attributes, table owner and exact fixture rows read as that role. Backup failure reports locally on stderr only.

## Unrun gates

- Signed Arclet bundle and extension packaging/load/restore, especially **pgvector** and also `pg_trgm`.
- Postmaster crash with surviving backends, shared-memory refusal and reused PID safety; keeper fail-closed diagnostics and two-keeper lock contention. The MacBook verification lock is not the keeper lock.
- Secret decryption and key exclusion/recovery, encrypted off-host upload/readback, scheduling, retention and operational alert delivery.
- Other OS/architectures, peer/password auth and hardened cross-user ownership/permission tests. Scratch `umask 077` is not a hardened-layout test.
- Major upgrade and rollback: drain connections, verify extension parity and backup, run `pg_upgrade --check` and copy/clone upgrade, and exercise fallback to the unchanged old cluster and the restore path after new writes.

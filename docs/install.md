# Install Arclet

## Verify and install local artifacts

Save `install.sh`, `SHA256SUMS`, `SHA256SUMS.sig` and the archive for your host
in a local directory you control. The archive is named
`arclet-<version>-<os>-<arch>.tar.gz`; targets are `darwin-arm64`, `linux-arm64`
and `linux-amd64`. Do not pipe downloads into a shell. The release label is
used for artifact selection; `arclet version` reports the binary's BuildInfo,
not that label.

Releases are signed with a dedicated Ed25519 key used only for Arclet release
signing. Its public key and fingerprint are:

```text
ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILl9PcyI7ro3RYcJ9nejzvv+AB2TsUgXS3CUc61jZh3k arclet-release
256 SHA256:z67Srtzo3ejt34psA+NMkanIXE8yKHio8f0eXvfgxFI arclet-release (ED25519)
```

Take this key from this document in the source repository, not from a copy
served next to the artifacts. Confirm the fingerprint with
`ssh-keygen -lf /path/to/release.pub` if you saved the key to a file. Put it
in a local `allowed_signers` file as exactly this line:

```text
arclet-release namespaces="arclet-release" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILl9PcyI7ro3RYcJ9nejzvv+AB2TsUgXS3CUc61jZh3k
```

Verify the signature **and the digest of `install.sh` before running it**.
Use OpenSSH with `ssh-keygen -Y` support. For example, in the directory with
only the selected release's artifacts:

```sh
(
    set -eu
    cd "$HOME/Downloads/arclet"
    trusted="$HOME/.config/arclet/allowed_signers"
    ssh-keygen -Y verify -f "$trusted" -I arclet-release -n arclet-release \
        -s SHA256SUMS.sig < SHA256SUMS
    expected=$(LC_ALL=C awk '$2 == "install.sh" {
        if (length($1) != 64 || $1 ~ /[^0-9a-f]/ || $0 != $1 "  install.sh") exit 1
        hash = $1; n++
    } END { if (n != 1) exit 1; print hash }' SHA256SUMS)
    if command -v sha256sum >/dev/null 2>&1; then
        actual=$(sha256sum < install.sh)
    else
        actual=$(shasum -a 256 < install.sh)
    fi
    [ "${actual%% *}" = "$expected" ] || { printf '%s\n' 'install.sh checksum mismatch' >&2; exit 1; }
    sh ./install.sh --version 1.2.3 --prefix "$HOME/.local" \
        --artifacts "$PWD" --allowed-signers "$trusted"
)
```

Replace `1.2.3` with the release you saved. Run as your normal user with a
user-controlled absolute prefix (no symlink components). The installer
verifies the selected archive before extracting it and installs
`bin/arclet` and docs/templates under `share/arclet`. It does not download,
elevate, initialize a database, or start a service.

A verified reinstall of the same artifact and version leaves the prefix
unchanged; different bytes under the same version are refused. To upgrade,
verify the new bundle as above and install it at the same prefix. The live
binary is replaced by rename; `bin/arclet.prev` retains the preceding binary.
For rollback, stop the gateway, check that the older release is compatible
with the current database, and verify and install the earlier bundle at the
same prefix. This keeps the binary, docs and recorded release in sync. The
predecessor file is a binary only, not a database rollback or a complete bundle.

To uninstall, first stop/disable the manually configured services and backup
timers or agents and remove their unit copies. From a verified bundle, run:

```sh
sh ./install.sh --uninstall --prefix "$HOME/.local"
```

This removes only the files owned by the installer, including `arclet.prev`
if present. It leaves unrelated prefix files, `ARCLET_HOME`, config, keys,
backups and PostgreSQL alone.

## Set up PostgreSQL and the gateway separately

For a checkout-based preview instead, build with Go 1.26.12 or later
(`go build -o arclet ./cmd/arclet`). Install as your normal user with
`mkdir -p "$HOME/.local/bin"` and `install -m 0755 arclet "$HOME/.local/bin/arclet"`.

Provision a dedicated, empty PostgreSQL 18 database and an OpenAI-compatible
loopback model endpoint. As the same user, set `ARCLET_DSN` (a passwordless
local DSN is preferred) and run `<prefix>/bin/arclet init` once, replacing
`<prefix>` with the actual absolute path. Leave `ARCLET_HOME` unset to use
`~/.arclet`; if you override it, use the same absolute path for init, service
and clients. Keep that directory mode `0700`.

The following templates supervise the trusted-local gateway directly; they do
not provision PostgreSQL or the model and do not implement a release keeper.

For PostgreSQL over non-loopback TCP, set `sslmode=verify-full` (preferred)
or `sslmode=verify-ca` with a trusted database CA. Unix sockets and loopback
TCP do not require TLS.

If `ARCLET_PROVIDER_SECRET` names a stored credential, use HTTPS. The gateway
refuses to start with that credential on a loopback HTTP endpoint unless the
service environment explicitly sets `ARCLET_ALLOW_PLAINTEXT_SECRET=1`.
Loopback TCP does not authenticate the listening OS user; only opt in on a
trusted host where you accept sending the bearer, prompts, and history in
plaintext. A credential-free loopback endpoint needs no opt-in.

## Optional standalone web UI

With the gateway running, use `ARCLET_WEB_UI=1 arclet web serve` in a separate
terminal under the same user and `ARCLET_HOME`. Open the printed `.localhost`
URL, then run `arclet web login` in another terminal and enter the one-time
code in the browser. `arclet web logout --all` revokes browser sessions.

Ordinary `arclet serve` never starts the web UI. The browser listener binds
only to IPv4 loopback; do not forward or expose its port. The UI does not
answer approvals. Catalog-backed model selection requires `ARCLET_MODELS` on
the gateway; catalog options are model choices, not promises of tool support.

## Editor (ACP) approvals

`arclet acp` speaks the Agent Client Protocol to an editor. A write, memory or
tool-call approval is offered as a permission request whose text block holds
the whole review (diff, argument preview or memory text). The card shows that
review even with `ARCLET_ACP_WRITE_REVIEW` unset, but only Reject is offered;
the Allow option appears only when the review is complete and the bridge was
launched with `ARCLET_ACP_WRITE_REVIEW=1`.

That variable is an attestation, not a setting: it claims the launched client
displays the entire review before the operator chooses. Arclet now repeats the
complete review in the permission title as well as the content block, so the
claim holds for clients that render either one. Some clients render only the
title (T3 Code shows the title alone). Verify your client yourself before
setting it; an incomplete or oversized review never offers Allow.

## Linux (systemd)

1. Create `~/.config/arclet/gateway.env` with mode `0600`. Put `ARCLET_DSN`,
   `ARCLET_ENDPOINT` and `ARCLET_MODEL` there as one `NAME=value` per line
   (no `export` and no shell expansion). Never put provider bearer values in
   the file; `ARCLET_PROVIDER_SECRET`, if needed, names a secret previously
   stored via `arclet secrets set NAME` on stdin.
2. Copy `share/arclet/deploy/systemd/arclet.service` from the install prefix
   (or [arclet.service](../deploy/systemd/arclet.service) from the checkout) to
   `~/.config/systemd/user/arclet.service`. If you did not use `~/.local`, set
   `ExecStart` to the installed binary's absolute path followed by `serve`,
   quoting the path if it contains spaces.
3. To allow workspace writes, set `ARCLET_WORKSPACE_ROOTS` to a colon-separated
   list of existing absolute directories in `gateway.env`. Add each root to
   `~/.config/systemd/user/arclet.service.d/10-workspaces.conf`, for example:

   ```ini
   [Service]
   ReadWritePaths=%h/work/project-a /srv/work/project-b
   ```

   For this example, `gateway.env` would contain
   `ARCLET_WORKSPACE_ROOTS=/home/alice/work/project-a:/srv/work/project-b` for
   user `alice`. List any legacy `ARCLET_WORKSPACE` root too. If `ARCLET_HOME`
   differs from `~/.arclet`, use an empty `ReadWritePaths=` first to reset the
   list, then list the actual Arclet home and all other required paths. Use
   real paths and quote individual paths with spaces. Where systemd enforces
   `ProtectSystem=strict` for user services, workspace writes fail on roots
   omitted from `ReadWritePaths`, even when Arclet policy allows them. Offline
   `arclet workspace undo` runs outside this unit; stop the gateway and use
   the same workspace settings.
4. Make PostgreSQL and the model available separately. Run
   `systemctl --user daemon-reload` and `systemctl --user enable --now arclet.service`.
   Check `systemctl --user status arclet.service` and
   `journalctl --user -u arclet.service`. To stop, use `systemctl --user stop arclet`;
   to disable future starts, use `systemctl --user disable --now arclet.service`.

For start at boot and continued operation after logout, have your system
administrator run `loginctl enable-linger USER` for the service account.

### Optional daily database backup

Copy `arclet-backup.service` and `arclet-backup.timer` from the same
`share/arclet/deploy/systemd/` directory. Follow the [backup setup](backup.md#linux-systemd-user-timer)
for the separate `backup.env`, client `PATH`, and output directory. After
`systemctl --user daemon-reload`, enable only the timer with
`systemctl --user enable --now arclet-backup.timer`. It runs at 03:30 local
with up to 15 minutes of randomized delay and catches up after downtime.
The job retains 14 verified backups under `~/.local/share/arclet/backups`.

### Upgrade

If you use the backup timer, stop it and wait for any active backup to finish.
Run `systemctl --user stop arclet`, verify and install the new bundle at the
same prefix, and refresh the copied units if changed, preserving your local
settings and drop-ins. Keep PostgreSQL running, take a backup before migrating,
and run the new binary's migration with the gateway's settings, for example:

```sh
systemd-run --user --wait --pipe --collect \
  --property="EnvironmentFile=$HOME/.config/arclet/gateway.env" \
  "$HOME/.local/bin/arclet" migrate
```

Use your actual binary path. Only after migration succeeds, run
`systemctl --user daemon-reload` and `systemctl --user start arclet`. Check the
status and journal, then start the backup timer again if it was running.

### Example: private PostgreSQL user service

Arclet does not ship or start a PostgreSQL unit by default. To manage a
private PostgreSQL 18 instance under the same account, first create a mode
`0700` socket directory at `~/.local/share/arclet/pgsock` and initialize a fresh
cluster at `~/.local/share/arclet/pg`. Use matching PostgreSQL 18 binaries and
local peer authentication (`initdb --auth-local=peer --auth-host=scram-sha-256`
with `-D` pointing at that cluster). Example `arclet-pg.service` in the user
unit directory (adjust binary paths if needed):

```ini
[Unit]
Description=Private PostgreSQL for Arclet

[Service]
Type=forking
PIDFile=%h/.local/share/arclet/pg/postmaster.pid
ExecStart=/usr/lib/postgresql/18/bin/pg_ctl -D %h/.local/share/arclet/pg -l %h/.local/share/arclet/pg.log -w -o "-k '%h/.local/share/arclet/pgsock' -c listen_addresses='' -p 54330" start
ExecStop=/usr/lib/postgresql/18/bin/pg_ctl -D %h/.local/share/arclet/pg -m fast -w stop
Restart=on-failure
RestartSec=5s
UMask=0077
```

Reload the user manager, start `arclet-pg.service`, and create the `arclet`
database using that socket directory and port 54330 before running `arclet init`.
For both `gateway.env` and `backup.env` (if used), the DSN for user `alice` is:

```text
ARCLET_DSN=postgres://alice@/arclet?host=/home/alice/.local/share/arclet/pgsock&port=54330&sslmode=disable
```

Use your actual user and absolute socket path. To start and order the private
server with the gateway, add this `arclet.service.d/20-private-pg.conf` drop-in:

```ini
[Unit]
Requires=arclet-pg.service
After=arclet-pg.service

[Service]
ReadWritePaths=%h/.local/share/arclet/pgsock
```

If using the backup timer, add just the `[Unit]` section as a drop-in for
`arclet-backup.service` too. Do not add these dependencies or the socket path
for an independently managed PostgreSQL server.

## macOS (launchd)

1. Copy `share/arclet/deploy/launchd/dev.arclet.gateway.plist` from the install
   prefix (or [dev.arclet.gateway.plist](../deploy/launchd/dev.arclet.gateway.plist)
   from the checkout) into `~/Library/LaunchAgents/`. Replace the executable
   placeholder with your installed binary's absolute path (launchd does not expand `~`). Set
   the three environment values to match your setup; use a passwordless local
   DSN, not credentials in the plist. Replace the log path placeholder with an
   absolute path inside your Arclet home; gateway output goes there. Restrict
   the file to mode `0600`.
2. Run `plutil -lint ~/Library/LaunchAgents/dev.arclet.gateway.plist`, then
   `launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/dev.arclet.gateway.plist`.
   Check it with `launchctl print "gui/$(id -u)/dev.arclet.gateway"`.
3. To unload and drain, use `launchctl bootout "gui/$(id -u)/dev.arclet.gateway"`.
   Remove the plist to prevent it loading at the next GUI login.

Both templates allow 15 seconds for a stop. Arclet closes its listener on
SIGTERM, gives an active turn time to checkpoint and releases the lease;
a drained turn is eligible to resume on the next start. A crash is different:
recovery can wait for the previous lease to expire. After either interruption,
read the original request with `arclet history SESSION REQUEST`, rather than
resubmitting it with a new ID.

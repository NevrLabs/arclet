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

For a checkout-based preview instead, build with Go 1.26.11 or later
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
   quoting the path if it contains spaces. Run `systemctl --user daemon-reload` and
   `systemctl --user enable --now arclet.service`.
3. Check `systemctl --user status arclet.service` and
   `journalctl --user -u arclet.service`. To stop, use
   `systemctl --user stop arclet.service`; to disable future starts, use
   `systemctl --user disable --now arclet.service`.

The service starts with the user manager. For start at boot and continued
operation after logout, have your system administrator enable lingering for
that account (`loginctl enable-linger USER`). Make PostgreSQL and the model
available separately.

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

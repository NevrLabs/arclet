# Install the Arclet preview as a user service

These templates supervise the trusted-local preview gateway directly. They do
not install PostgreSQL or a model, and they are not the release keeper described
in [ADR 0001](adr/0001-arclet-core.md).

Build from the checkout with Go 1.26.11 or later (`go build -o arclet ./cmd/arclet`). Install
as your normal user with `mkdir -p "$HOME/.local/bin"` and
`install -m 0755 arclet "$HOME/.local/bin/arclet"`. Provision a dedicated,
empty PostgreSQL 18 database and an OpenAI-compatible loopback model endpoint.
As the same user, set `ARCLET_DSN` in your shell (a passwordless local DSN is
preferred) and run `~/.local/bin/arclet init` once. Leave `ARCLET_HOME` unset to
use `~/.arclet`; if you override it, use the same absolute path for init,
the service, and clients. Keep that directory mode `0700`.

For PostgreSQL over non-loopback TCP, set `sslmode=verify-full` (preferred)
or `sslmode=verify-ca` with a trusted database CA. Unix sockets and loopback
TCP do not require TLS.

Run `~/.local/bin/arclet doctor` after provisioning and again whenever the
gateway refuses to start: it prints one OK/FAIL line per check (install
directory, secret key, DSN transport type, database, encoding, schema,
provider endpoint and stored credential, gateway socket) with a fix, and
exits 1 when anything fails. It never prints the DSN, key or token values.
While the service runs, `~/.local/bin/arclet status` prints counts only
(sessions, tasks by state, oldest ready task age, running attempts, enabled
schedules and the next fire time, runtime id, uptime) — no prompts or
secrets.

If `ARCLET_PROVIDER_SECRET` names a stored credential, use HTTPS. The gateway
refuses to start with that credential on a loopback HTTP endpoint unless the
service environment explicitly sets `ARCLET_ALLOW_PLAINTEXT_SECRET=1`.
Loopback TCP does not authenticate the listening OS user; only opt in on a
trusted host where you accept sending the bearer, prompts, and history in
plaintext. A credential-free loopback endpoint needs no opt-in.

## Linux (systemd)

1. Create `~/.config/arclet/gateway.env` with mode `0600`. Put `ARCLET_DSN`,
   `ARCLET_ENDPOINT` and `ARCLET_MODEL` there as one `NAME=value` per line
   (no `export` and no shell expansion). Never put provider bearer values in
   the file; `ARCLET_PROVIDER_SECRET`, if needed, names a secret previously
   stored via `arclet secrets set NAME` on stdin.
2. Copy [arclet.service](../deploy/systemd/arclet.service) to
   `~/.config/systemd/user/arclet.service`, then run
   `systemctl --user daemon-reload` and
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

1. Copy [dev.arclet.gateway.plist](../deploy/launchd/dev.arclet.gateway.plist)
   into `~/Library/LaunchAgents/`. Replace the executable placeholder with the
   absolute path to your installed binary (launchd does not expand `~`). Set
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

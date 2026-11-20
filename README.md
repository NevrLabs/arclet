# arclet

Arclet is a Go agent runtime with PostgreSQL-backed sessions. The local preview runs one OpenAI-compatible text model through a terminal client. Accepted turns survive a gateway restart; interrupted model calls may be retried, not resumed mid-stream.

**Status:** local preview, not a release. A dedicated PostgreSQL 18 database is required. Self-updates, host tools, managed PostgreSQL, web, and ACP are not wired in. See the [verification receipts](docs/spikes/2026-11-19-local-preview/README.md).

## Run the local chat preview

1. Use Go 1.26.11+ on macOS or Linux (earlier 1.26 releases have reachable standard-library advisories; `go.mod` requests go1.26.11). Create a dedicated, empty PostgreSQL 18 database. Supply `ARCLET_DSN` through your local secret manager or service environment; never commit it. Non-loopback PostgreSQL TCP requires `sslmode=verify-full` or `sslmode=verify-ca`. The database role needs schema creation rights for initialization. Do not use a production database or a PostgreSQL superuser.
2. Set `ARCLET_ENDPOINT` to the full chat-completions URL and `ARCLET_MODEL` to the provider's model ID. Use HTTPS except for a trusted loopback server. The gateway sends prompts and selected history to that endpoint.

   ```sh
   go build -o arclet ./cmd/arclet
   ./arclet init
   ```

   For a hosted provider, have your secret manager pipe the key to `./arclet secrets set provider`, then set `ARCLET_PROVIDER_SECRET=provider`. Do not pass the key as an argument or type it into chat. A loopback model can run without a credential name. With a stored credential, loopback HTTP requires the explicit `ARCLET_ALLOW_PLAINTEXT_SECRET=1` opt-in; loopback does not authenticate the listening OS user. Back up `keys/secret.key` from `ARCLET_HOME` separately from the database; restore both to use stored credentials. This preview does not migrate older schemas.

   ```sh
   ./arclet serve
   ```

3. In a second terminal, use `./arclet sessions` to find existing conversations. It prints up to 50 session IDs; pass the last ID to `./arclet sessions ID` for the next page. Run `./arclet tui demo` for interactive chat or `./arclet chat demo` for a scriptable client. Use `./arclet history demo` to read recent turns without calling the model. The client only needs access to the owner's Unix socket, not the database or provider credential. If you choose a custom, absolute `ARCLET_HOME` instead of `~/.arclet`, use the same value in both terminals. Its parent must already exist and be trusted; keep the Arclet directory at mode `0700`.
4. In chat, `/remember TEXT` saves one note (up to 4 KiB) for this session. `/memory` shows it; `/forget` stops sending it to the model but does not erase history or backups. Don’t put credentials in prompts or notes.
5. Stop `serve` with Ctrl-C and start it again with the same configuration. Run `./arclet tui demo` to reopen the session. Do not run `init` again. After an unclean exit, an interrupted attempt may wait for its old lease to expire (up to 30 seconds). If you leave the TUI with a turn unresolved, copy the printed `arclet history SESSION REQUEST` command to check that exact turn, even after it falls out of the 16 most recent entries. Use `./arclet` if running the local build. A missing request is not proof it was rejected. Do not resend an unresolved prompt: an accepted turn can finish after the client disconnects or the gateway restarts.

To use one local skill, put `$ARCLET_HOME/skills/<name>/SKILL.md` in place (default home: `~/.arclet`) and set `ARCLET_SKILL=<name>` before starting `serve`. Use a trusted file with YAML frontmatter and a Markdown body, at most 8 KiB. Arclet sends the file as model instructions; it does not run commands from it. Edits apply to new turns after restart, not previously accepted turns. Skill text is retained with the turn in PostgreSQL and backups; never put secrets in it.

## Check the installation

`./arclet doctor` works offline (the gateway check only probes the socket) and prints one line per check with an actionable fix: `ARCLET_HOME` (exists, mode 0700, owned by you), the secret key (validated through the same reader the gateway uses; never printed), `ARCLET_DSN` (reported by transport type only — unix socket, loopback TCP, or remote TCP with its sslmode; the DSN itself is never shown), database reachability, UTF8 server encoding, schema presence, the provider endpoint/model and the loopback plaintext-secret rule, the stored provider credential (decrypted only to confirm it resolves), and the gateway socket. It exits 1 when any check fails. Run it before `init`, after `init`, and whenever `serve` refuses to start.

`./arclet status` needs a running gateway and prints aligned counts only: runtime id, uptime, session count, tasks by state, the age of the oldest ready task, running attempts, and enabled schedules with their next fire time. It never prints prompts, history text or secrets.

- [ADR 0001: arclet core](docs/adr/0001-arclet-core.md)
- [First-use acceptance gates](docs/plans/first-usable-agent.md)

## Licence

[FSL-1.1-ALv2](LICENSE.md) (Functional Source License, Apache-2.0 future licence): read, modify and self-host freely; no competing commercial offering; each release becomes Apache-2.0 two years after publication.

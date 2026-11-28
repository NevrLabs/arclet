# arclet

Arclet is a Go agent runtime with PostgreSQL-backed sessions and OpenAI-compatible model support. Accepted turns survive a gateway restart; interrupted model calls may be retried, not resumed mid-stream.

Install a [signed release](https://github.com/NevrLabs/arclet/releases) using the [installation and verification guide](docs/install.md), or build the local preview below. Arclet requires a dedicated PostgreSQL 18 database. It does not provision PostgreSQL or update itself.

The gateway serves CLI and TUI clients over a private Unix socket. For an external ACP client, configure `arclet acp` as its stdio command after starting the gateway. Use the same `ARCLET_HOME` for both. This is the adapter entry point, not a claim of packaged desktop acceptance.

## Run the local chat preview

1. Use Go 1.26.11+ on macOS or Linux (earlier 1.26 releases have reachable standard-library advisories; `go.mod` requests go1.26.11). Create a dedicated, empty PostgreSQL 18 database. Supply `ARCLET_DSN` through your local secret manager or service environment; never commit it. Non-loopback PostgreSQL TCP requires `sslmode=verify-full` or `sslmode=verify-ca`. The database role needs schema creation rights for initialization. Do not use a production database or a PostgreSQL superuser.
2. Set `ARCLET_ENDPOINT` to the full chat-completions URL and `ARCLET_MODEL` to the provider's model ID. Use HTTPS except for a trusted loopback server. The gateway sends prompts and selected history to that endpoint.

   ```sh
   go build -o arclet ./cmd/arclet
   ./arclet init
   ```

   For a hosted provider, have your secret manager pipe the key to `./arclet secrets set provider --origin https://api.example.com`, substituting your endpoint's scheme, host and port (no path or query). Set `ARCLET_PROVIDER_SECRET=provider`. Do not pass the key as an argument or type it into chat. `arclet secrets list` shows the stored bindings. Rotate a key with `set` at the same origin; use a new name for a different origin. A loopback model can run without a credential name. A stored key over HTTP requires a literal loopback address and `ARCLET_ALLOW_PLAINTEXT_SECRET=1` both when storing and when serving. Loopback HTTP does not authenticate the listening OS user.

   To upgrade an existing install, stop all Arclet writers and back up the database and `keys/secret.key` from `ARCLET_HOME` separately. Review `arclet migrate --plan`, then run `arclet migrate`. If `arclet secrets list` reports a required key as `unbound`, pipe a fresh key to `arclet secrets rebind NAME --origin URL` before starting the gateway. Do not start an older binary unless it supports the migrated schema.

   ```sh
   ./arclet serve
   ```

3. In a second terminal, use `./arclet sessions` to find existing conversations. It prints up to 50 session IDs; pass the last ID to `./arclet sessions ID` for the next page. Run `./arclet tui demo` for interactive chat or `./arclet chat demo` for a scriptable client. Use `./arclet history demo` to read recent turns without calling the model. The client only needs access to the owner's Unix socket, not the database or provider credential. If you choose a custom, absolute `ARCLET_HOME` instead of `~/.arclet`, use the same value in both terminals. Its parent must already exist and be trusted; keep the Arclet directory at mode `0700`.
4. In chat, `/remember TEXT` saves one note (up to 4 KiB) for this session. `/memory` shows it; `/forget` stops sending it to the model but does not erase history or backups. Don’t put credentials in prompts or notes.
5. Stop `serve` with Ctrl-C and start it again with the same configuration. Run `./arclet tui demo` to reopen the session. Do not run `init` again. After an unclean exit, an interrupted attempt may wait for its old lease to expire (up to 30 seconds). If you leave the TUI with a turn unresolved, copy the printed `arclet history SESSION REQUEST` command to check that exact turn, even after it falls out of the 16 most recent entries. Use `./arclet` if running the local build. A missing request is not proof it was rejected. Do not resend an unresolved prompt: an accepted turn can finish after the client disconnects or the gateway restarts.

Install a trusted document at `$ARCLET_HOME/skills/<name>/SKILL.md` (default home: `~/.arclet`). Use an euid-owned regular file with one link, no group/world write access or symlinks, and fenced frontmatter followed by a nonempty Markdown body (8 KiB total). The catalog lists metadata only: the case-sensitive directory name and an optional unindented `description:` line (160 bytes). Keep the catalog at 60 immediate entries or fewer.

Use `arclet skill list` and `arclet skill show SESSION`, then `arclet skill set SESSION NAME` (or the ACP **Skill** picker). A selection pins a copy for new turns, including scheduled turns. To pick up edits, run `set` again; in ACP, select **Off** then select the skill again. `arclet skill clear SESSION` selects **Off**; `arclet skill inherit SESSION` restores the `ARCLET_SKILL` startup fallback if configured. If an update is unconfirmed, read the choice back before retrying. Already admitted turns are unchanged.

Arclet sends selected skill text to the model as advice; it does not run commands or grant permission from the document. Selected text is retained in PostgreSQL and backups. Never put secrets in skills.

- [ADR 0001: arclet core](docs/adr/0001-arclet-core.md)
- [First-use acceptance gates](docs/plans/first-usable-agent.md)

## Licence

[FSL-1.1-ALv2](LICENSE.md) (Functional Source License, Apache-2.0 future licence): read, modify and self-host freely; no competing commercial offering; each release becomes Apache-2.0 two years after publication.

# D1: import Hermes conversation history

Status: proposed implementation plan; follows ADR 0001 P9. Independent review belongs to the swarm integrator.

```sh
arclet import hermes --from /path/to/hermes-snapshot.db
arclet import hermes --from /path/to/hermes-snapshot.db --apply
arclet history <arclet-session-id>
```

Supply an operator-created, self-contained SQLite backup (SQLite backup API or a clean offline snapshot), not a running database or a copy of just the main file from a running WAL database. Arclet requires an explicit path, rejects nonempty adjacent journals/WALs and opens SQLite with `mode=ro&immutable=1`. A detached file cannot attest that its WAL was included. Review the snapshot for sensitive transcript content before applying it; imported history is ordinary Arclet data, not the encrypted secret store.

## Source and mapping

Source only, pinned at Hermes [`f09295223`](https://github.com/IEatCodeDaily/hermes-agent/tree/f09295223def7593a2738a858eb57d6e205b001c): [`hermes_state_common.py`](https://github.com/IEatCodeDaily/hermes-agent/blob/f09295223def7593a2738a858eb57d6e205b001c/hermes_state_common.py#L451-L562) defines `sessions` and `messages`; [`get_messages`](https://github.com/IEatCodeDaily/hermes-agent/blob/f09295223def7593a2738a858eb57d6e205b001c/hermes_state_messages.py#L1339-L1394) orders by insertion ID (timestamps can regress) and distinguishes active, compacted and rewound rows. The `\x00json:` sentinel [encodes structured content](https://github.com/IEatCodeDaily/hermes-agent/blob/f09295223def7593a2738a858eb57d6e205b001c/hermes_state_messages.py#L138-L167).

| Hermes snapshot | Arclet |
|---|---|
| `sessions.id` | Stable `hermes-` + first 56 hex characters of SHA-256 of the source ID; listed by `arclet sessions` |
| Title, parent ID, start/end and end reason | Historical session metadata; records source and derived parent IDs even if the parent is absent. No replay or cross-session ancestry traversal. |
| `messages.id`, role, timestamp, content | Historical entries, in source-ID order within each session. Includes active and compacted rows; excludes rewound rows. Structured content contributes text parts only, not media payloads or URLs from nontext parts. |
| Tool calls and tool-role results | Labeled plain text only; no tool representation, invocation, result dispatch, or context replay for these rows. |

Dry-run reports aggregate mapping counts, not transcript text or metadata values, and never opens PostgreSQL. Apply uses the explicitly configured `ARCLET_DSN`; it does not read Arclet's provider settings or key, use the gateway, or enqueue or resume work. Each session is committed atomically under its session row lock. The first import of a source ID wins for metadata and message content; later snapshots can add unseen message IDs, but not update or remove prior imports. A destination ID already in use by an unrelated session is refused, not adopted. A failed multi-session apply can be rerun safely. Use only snapshots from the same Hermes store for overlapping source IDs; the filename is not an identity or namespace.

On a new Arclet database, `arclet init` installs the archive tables. On a pre-D1 preview database, back it up and apply only the `-- lane: import` block of `internal/engine/schema.sql` in a transaction before starting the new binary. Do not rerun `arclet init` against a populated database. `arclet serve` refuses to start until the archive table exists. Versioned migrations are backlog A7.

The importer reads only required columns. It caps file size at 1 GiB, source rows at 10,000 sessions / 100,000 messages and decoded transcript at 64 MiB per run. Exceeding a run limit aborts before apply. Individual invalid or oversized rows (IDs up to 256 bytes, metadata values up to 1 KiB, messages up to 16 KiB) are counted and skipped, with rewound rows counted separately. A structurally unsupported snapshot is an error.

## History and continuation

`arclet history` shows recent archive entries before subsequent Arclet turns, with `[hermes:<message-id>] Hermes <role>:` labels, in the CLI and the TUI. Like current history this is a 16-item view; retrieve a specific archived row with `arclet history <arclet-session-id> hermes:<message-id>`. Titles and lineage are stored as metadata, not rendered in the existing ID-only picker.

A new turn in an imported session **does** use prior context: recent complete pairs from active plain-text user/assistant rows in that same session, before any native Arclet turns, through the same 16-pair / 64 KiB context budget (at most 64 eligible archive rows considered). Once any native submission is admitted, later archive additions are history-only, so reimports cannot change the context of an accepted turn on retry. Compacted history, tool rows, system/session metadata and other sessions' text are not included. Hermes scaffolding rows (compaction summaries with `_compressed_summary`, `display_kind='hidden'`, and `display_metadata.model_only`, including unreadable metadata) are not imported at all; they are counted as model-only skips, because summaries carry operator instructions that must never become model context. The snapshot's model, prompts/configuration, credentials, tasks, channels and schedules do not migrate. The first explicit new turn uses the current Arclet provider; nothing from Hermes is resumed.

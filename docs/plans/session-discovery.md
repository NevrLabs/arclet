# Session discovery

**Goal:** Find and reopen a named Arclet conversation without remembering its ID.

`arclet sessions [after]` prints up to 50 IDs, one per line, in database sort order. Pass the last ID as `after` for the next page. An empty page means there are no more IDs. This lists previously created sessions, not only sessions with completed turns. Open a listed ID with `arclet tui ID`.

Reuse the owner-only Unix socket and existing PostgreSQL `session` table. `GET /sessions?after=ID` is read-only: no model call, lease, task, schema migration, or new listener. Filter to CLI-compatible IDs before applying the page limit. This is a live list, not a snapshot across pages; start over to see IDs added before the cursor.

The MacBook fixture will check an empty database, bounded sorted pages, invalid cursors, and discovery and reopening of the same session after restart. Keep the existing restart and lost-acknowledgment checks. This is one step toward replacing Terminus, not a cutover or a migration of live Hermes state.

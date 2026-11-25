# First usable Arclet agent

**Goal:** On one machine, launch Arclet, open the terminal client, talk to one configured real model, use a bounded built-in memory tool, and reopen the same conversation after restarting the gateway. A queued turn must resume without duplicate admission; an interrupted effect must follow the engine's replay rules.

ADR 0001 governs. The first-use path uses a user-supplied PostgreSQL 18 DSN while the managed bundle and update gates proceed independently. A fixture proves wiring and restart behavior, not real provider connectivity; the final acceptance also requires a real turn with an authorized credential. No hosted service, automatic update, or release is implied by a local preview.

| Lane | Deliverable and gate |
|---|---|
| Foundation | Preserve the S1/S2 receipt and close P2's missing inbox write: one transaction for request, task, inbox and outbox; competing clients and a forced rollback prove dedupe and atomicity. |
| Provider | One OpenAI-compatible streaming text adapter for the existing model seam; offline wire fixture for message order, errors and cancellation. Tool-call wire support follows once the durable turn contract is ready. |
| Managed database | S3 scratch-cluster evidence for local startup and backup/restore, keeping extension packaging, off-host backup and major upgrade distinct. S4 remains a separate gate; do not turn on self-updates in the preview. |
| First vertical slice | One gateway process, owner-only Unix socket, terminal client, persisted turns and ordered conversation history. Exercise the binary with a fixture and real PostgreSQL, including retry, restart and retrieving an already-accepted request. |
| First-use acceptance | Finish Bubble Tea client, built-in memory, explicit local `SKILL.md` loading, and P9 secret custody. Verify readback and restart in the terminal against a real provider, independently review the integrated code, and document setup and recovery. |

The terminal preview terminates model calls after two minutes and caps reply text at 64 KiB; oversized replies fail rather than committing a truncated success. Shutdown drains active work for up to five seconds; an unfinished attempt after that deadline follows normal interruption recovery. Keep the owner-only CLI for the preview.

The first memory slice is an explicit, session-local note: `/remember text` replaces a note of at most 4 KiB, `/memory` shows it, and `/forget` stops using it. Put all three commands in the same ordered task queue as normal turns so a reopened worker sees the same note for an interrupted turn. These are operator actions, not model tool calls. Send a note as labeled user context within the existing 64 KiB budget; never send a memory command to the provider. Clearing the note does not erase already recorded tasks, backups, or provider-side copies.

For the first skill path, the operator sets one skill by name at gateway startup from `$ARCLET_HOME/skills/<name>/SKILL.md`. Load only that file, with an 8 KiB limit, and add the text as system context inside the same 64 KiB budget. No auto-discovery, network access, or execution. Freeze the selected bytes on admitted turns so file edits or removal after admission do not change an interrupted turn’s instructions.

Keep `chat` and `history` scriptable. Add `tui [session]` over the same Unix socket: recent transcript, one editable input line, an explicit waiting state, and Ctrl-C to leave without cancelling an admitted turn. Reopen by session name. On normal TUI exit with an unresolved request, print `arclet history SESSION REQUEST` outside the alternate screen; use the existing exact-read endpoint to inspect that request without submitting anything, even after it falls out of recent history. A missing request is not proof of rejection. No persistent client journal, session picker, Markdown renderer, or new gateway endpoints for first use.

For trusted standalone provider credentials, use the P9 file key and a named, install-wide encrypted database row. Provision from private stdin, resolve per model request, and keep the operator-supplied DSN outside the store. Require an explicit credential name for a remote endpoint; allow a local model without one. Back up the key separately; prove restore with and without it. No keeper or managed-mode credential copy in this slice.

Use completion events to advance each lane. One owner integrates shared engine/CLI/schema files. Heavy gates run on the MacBook under the shared lock; keep receipts tied to their exact inputs. Do not repeat completed jobs on delivery failure. Web, ACP, Hermes import, and Stellarc integration are not required to reach this checkpoint.

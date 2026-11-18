# ADR 0001: arclet core — a durable, self-modifying Go agent runtime on Postgres

- **Status:** proposed (2026-11-18), **revision r1** (applies design review round 1, see *Review*)
- **Deciders:** NevrLabs owner
- **Relation:** arclet is the native harness named in Stellarc ADR 0015 (`NevrLabs/stellarc`, `docs/adrs/0015-apps-clients-and-arclet.md`, branch `effect/v4`). It is a separate product; Stellarc is one place it runs.
- **Evidence:** none measured yet. Every number below is an unmeasured default unless it cites a spike.

## Context

Hermes, Codex and Claude Code lose in-flight work when their process stops. Two current examples:

- A Hermes gateway restart (2026-11-18 19:45 WIB) dropped a turn mid-answer; the user had to ask again.
- Stellarc's retry after a node dies (NEVR-415, `apps/stellarc-node/src/runner.ts`, `renderResumeDigest`) starts a **new** harness session seeded with a text summary of the old transcript. Running tools, queued messages, approvals and the half-streamed answer are lost; the model guesses from prose what already happened.

Stellarc's planned durable-agent base, Rivet, is blocked (rivet-dev/rivet#5996, open when checked: actors never become ready on self-hosted 3.1.1).

We want an agent runtime that:

- continues every session from its last checkpoint after any crash or restart;
- can change its own source, rebuild, restart into the new build, resume, and roll back;
- runs many sessions in one light process, not one process per session;
- works on its own (like Hermes) and under Stellarc.

## Operator decisions (fixed; not open to review)

| # | Decision |
|---|---|
| D1 | **Build it ourselves, in Go.** Learn from others, depend on none of them for the core. |
| D2 | **Standalone product.** A user installs `arclet` and uses it like Hermes. A Hermes migration tool ships (`arclet import hermes`). |
| D3 | **Postgres is the only storage.** Standalone too. pgvector and the rest of Postgres are the reason. One Postgres serves every arclet runtime, bot and agent on the install — no Hermes-style profile directories. |
| D4 | **Managed Postgres for standalone:** `arclet init` either takes an existing database URL or installs a pinned Postgres + pgvector + pg_trgm bundle we build. |
| D5 | **Trust tiers.** Standalone and self-hosted Stellarc: the agent is fully trusted and may use `psql` on the shared database. Managed (NevrLabs-hosted) Stellarc: tools are sandboxed with no network route to Postgres. |
| D6 | **Tools run directly on the host by default.** Sandboxing is opt-in, except managed Stellarc (always sandboxed). |
| D7 | **Full self-modification.** The agent may edit arclet's core source, build, restart and resume. `arclet rollback` reverts a bad build and resumes. |
| D8 | **Front doors in v1:** terminal UI, ACP, and a web UI built with HTMX and embedded in the binary (no JavaScript toolchain). |
| D9 | **Everything is pluggable**: storage, tool execution, telemetry, models, memory. |
| D10 | **Memory systems are plugins.** arclet manages the Postgres they use but does not bundle third-party ones (Honcho, mem0) — their licences are their own. A NevrLabs memory system that also stores relationships may follow in its own ADR. |
| D11 | **Repository:** `NevrLabs/arclet`. |

Consequence of D5 + D6 stated once, used throughout: in the trusted tiers the agent runs as the same OS user as arclet, so it can reach anything arclet can (files, the Postgres socket, the keeper). Guarantees below are therefore against **accidents and bugs** in those tiers, not against a hostile agent, unless the operator enables the hardened layout (P6) or the deployment is managed Stellarc.

## Proposals (open to review)

### P1. One gateway process per host

One long-lived `arclet` process per host serves every session. A session is rows in Postgres plus a small object in memory while it is active. Idle and sleeping sessions are evicted from memory and reloaded on their next input, timer or signal. Each active session has exactly one goroutine that owns its commits; across processes, the lease (P3) enforces one owner.

The per-session memory cost that remains is the active transcript (bounded by the model's context window). Tool child processes (shells, compilers) are the largest consumers on a busy host and live outside arclet's heap.

```mermaid
flowchart LR
  subgraph Host
    TUI[TUI] -->|unix socket| GW
    WEB[Web UI, HTMX + SSE] -->|HTTP, authenticated| GW
    ACP[ACP client or Stellarc daemon] -->|stdio or unix socket| GW
    GW[arclet gateway process] -->|tool calls| EX[Execution environment: host, sandbox or remote]
    GW -->|model calls| MP[Model provider or Stellarc Gateway]
    KP[arclet-keeper] -.->|starts, probes, rolls back| GW
    KP -.->|starts managed Postgres| PG
  end
  GW -->|fenced commits, LISTEN/NOTIFY| PG[(Postgres + pgvector)]
  GW2[other arclet runtimes or bots] -->|fenced commits| PG
```

### P2. Durable task engine

The mechanisms below follow pi-durable's design (`earendil-works/pi`, `packages/durable`, MIT, reviewed at commit `ff8721f`), which implements safe/unsafe tool replay, interrupted results, early signals, consumed signal keys, blocked unknown tasks and persisted crash counting. arclet ports the design, not the code, and **differs** where noted.

**Tasks and commits**

- **Everything is a task:** a model call, a tool call, compaction, a subagent, a schedule, a self-update. A task has a kind, a kind version, an owner (session or parent task) and a sequence of phases.
- **A commit is one Postgres transaction** that appends transcript entries, updates typed session documents (agent settings, inbox, live stream state, usage, app state) and creates or advances tasks together, after passing the lease fence (P3). Nothing is shown to any client before its commit. **No transaction is held open across a model or tool wait.**
- **Restart = reopen and continue.** A runtime that acquires a session's lease finds its unfinished tasks and continues each from its last checkpoint. A phase reruns from its top, so work after a wait goes in the next phase.

**Attempts and the crash limit**

- Before running a phase's code, the runtime commits an **attempt marker** (`task_id, attempt, runtime_id, started_at`). On acquiring a session, every attempt still marked running by a different, dead owner is an **interrupted attempt**: it is counted once and closed.
- **What counts as a crash:** process death or lost lease while the attempt was running. A planned drain (P6) or operator stop that interrupts work cleanly is recorded as `drained` and is not counted.
- **Reset:** the count resets only when the task commits a new phase, never on stream progress.
- At `restart_limit` (default 5) the task ends `faulted` without running its code again; its parent receives an error result (a tool call becomes an error tool result; a run fails with reason `restart_limit`), and the submission settles. When a process dies, every task it was running is charged; arclet does not claim to know which task caused the crash.

**Model calls and streaming**

- A streaming model call commits **stream checkpoints** (accumulated text, tool-call deltas) every N tokens or T ms (defaults 200 tokens / 1 s, unmeasured). The loss bound after a crash is one interval. Stream checkpoints update the live document only; they are not phase advances.
- On restart, the partial answer stays in the transcript marked `aborted` and the call is retried under the retry policy as a new attempt.

**Tool calls and replay** — differs from a naive effect-class mapping

- Every tool declares two independent properties:
  - **effect class** (Stellarc's `none | reversible | compensatable | irreversible`, undeclared = `irreversible`) — drives approvals and risk;
  - **replay**: `safe | unsafe`, **default `unsafe`** — whether rerunning after an unknown outcome cannot duplicate an effect. Only idempotent tools (reads, pure computation, writes keyed by the operation key) may declare `safe`.
- Before execution the runtime commits the **intent**: tool name, tool version, resolved arguments, and a stable **operation key** (`session_id:task_id`). The key is passed to the tool so external calls can use it as an idempotency key.
- After an interrupted attempt: `safe` reruns with the same operation key; `unsafe` returns `interrupted: may have partially run` with any output captured so far, and the model decides. This covers the case "the effect succeeded but its result commit was lost".
- On losing a session's lease or draining, the runtime kills the process groups it started for that session's tools. This stops local work; it does not undo external effects already made.

**Admission (exactly once)**

- Every submission carries a non-null `request_id`, unique per `(session_id, request_id)`. Admission is one transaction: insert the submission, its inbox entry and its first task; on conflict, return the **original** submission (`INSERT … ON CONFLICT DO NOTHING RETURNING`, then a lookup).
- Same `request_id` with a different payload is rejected with a conflict error. Dedupe records are kept for the session's lifetime.

**Sleeps and signals**

- A task sleeps until a time, a signal, or either (OR semantics). Every sleep gets a fresh **wait id**; a signal is addressed to `(task_id, wait_id, signal_name)`, so an old approval can never satisfy a later wait.
- An approval signal also carries the hash of the resolved arguments it approves; the gate rejects a mismatch.
- Signal delivery, consumption, timeout and wake are serialized by locking the task row; the first transition wins. Later results are `duplicate` (same value already delivered), `closed` (wait already ended or timed out) or `not_found`. A signal that arrives before the sleep is stored and consumed by the matching wait.
- Senders are authenticated by the front door that accepts them (P8, P10); the engine records the sender.
- Due sleeps are found by an indexed query on wake time, run on start, on NOTIFY and on a slow poll (default 30 s, unmeasured).

**Forks.** A session can fork from any entry and sees its parent's history without copying it.

### P3. Many runtimes on one Postgres

- Each runtime registers itself (`arclet_core.runtime`: id, host, release, heartbeat).
- A session is owned by at most one runtime through a **lease** row `(session_id, runtime_id, generation, expires_at)`. `generation` only increases.
- **All lease decisions use database time** (`now()`), never a runtime's clock.
  - **Acquire / take over:** `SELECT … FOR UPDATE` the lease row; allowed if it is free, released, or `expires_at < now()`; then set the new owner and `generation = generation + 1`.
  - **Renew:** `UPDATE … SET expires_at = now() + ttl WHERE session_id = $s AND runtime_id = $me AND generation = $g AND expires_at > now()`. Zero rows updated = ownership lost.
  - **Release:** set `runtime_id = NULL`, `generation = generation + 1`.
- **Fence on every commit:** the commit transaction first reads the lease row `FOR SHARE` and aborts unless `runtime_id = me AND generation = g AND expires_at > now()`. **Expiry alone revokes authority**, so a runtime cannot commit after its lease expires even before anyone takes over; a takeover waits for in-flight fenced commits and then rejects their successors.
- **Lock order:** the lease row first, then everything else. A transaction touching several sessions locks their leases in ascending `session_id` order.
- **Self-fencing:** a runtime renews at ttl/3 (default ttl 30 s, unmeasured) and stops work on a session — killing its tool process groups — as soon as a renewal fails or ttl/2 passes without a successful renewal.
- **Wake-ups:** after commit, `NOTIFY arclet_session, '<session_id>'` (and per-runtime channels). NOTIFY is only a nudge; rows are the truth, so a runtime that missed a notification catches up by query on start and on the slow poll.
- A **bot** is a runtime (or an agent within one) with its own config, channels and credentials, sharing the database.

### P4. Database layout, compatibility and rollback window

| Schema | Holds | Who writes |
|---|---|---|
| `arclet_core` | runtimes, leases, sessions, entries, documents, tasks, attempts, submissions, signals, schedules, outbox, releases | arclet only |
| `arclet_kb` | shared knowledge, embeddings (pgvector), full-text and trigram indexes | arclet; agents read |
| `agent_<id>` | that agent's own tables, memory, vectors | that agent's Postgres role |
| `mem_<plugin>` | a memory plugin's data (one schema per installed plugin) | that plugin's role |

**Roles.** Separate credentials for migration (owner), the runtime (DML on `arclet_core`), each agent and each memory plugin. Agent roles: `LOGIN NOINHERIT`, no `SUPERUSER`/`CREATEDB`/`CREATEROLE`, `USAGE, CREATE` on their own schema only, read on `arclet_kb`, `statement_timeout`, `temp_file_limit` and a connection limit. In the trusted tiers these roles keep agents from tripping over each other; the agent can still reach arclet's own role through the host (D5). Under managed Stellarc they are part of the wall (P5).

**Rollback window.** arclet guarantees rollback to the **previous accepted release** only. The oldest release that may still run is the **rollback floor**, stored in `arclet_core.releases`.

**Compatibility contract** (covers every persisted record: tasks, documents, entries, submissions, signals, settings, outbox):

1. Every record carries a kind and a kind version.
2. **Readers:** a runtime that meets a kind or version it does not know marks the whole session `blocked_incompatible` (no rewrites, no new submissions accepted — callers get a clear error) and reports it. The session resumes untouched when a build that understands it runs again. `arclet session abandon <id>` is the operator's way out.
3. **Writers:** a release may **write** a new kind or version only when the rollback floor can read it. New persisted shapes therefore take two releases: release N adds the reader, release N+1 may write (expand/contract).
4. **Schema:** migrations are additive. A migration must not reject any write the floor release can issue (new constraints are added `NOT VALID` or satisfied by old writers).
5. **Cleanup** (drop/rename/validate) runs only after the floor has advanced past every release that used the old shape **and** no registered runtime or lease belongs to such a release.

The gate test for this contract is **old binary → new binary writes → old binary resumes** (S4).

### P5. Plugs

Each plug is a Go interface with a conformance test that every implementation must pass. A plug exists only where at least two implementations are planned:

| Plug | Implementations |
|---|---|
| `Store` | Postgres; in-memory (tests only) |
| `ExecEnv` (bash, files, processes) | host (default); sandbox (bubblewrap on Linux, `sandbox-exec` on macOS); remote (Stellarc / Castellan lease) |
| `Telemetry` | none; OpenTelemetry (Maple under Stellarc) |
| `ModelProvider` | Anthropic, OpenAI-compatible, Gemini, …; Stellarc Gateway |
| `Memory` | built-in (`MEMORY.md` / `USER.md` + pgvector recall, Hermes-compatible); external plugins over HTTP/MCP (Honcho, mem0, a future NevrLabs system) |
| `Channel` | Discord, Telegram, Slack, … (after v1) |

Front doors (TUI, ACP, web) are not a plug: they are clients of one internal API (`Submit`, `Watch`, `Signal`, `Abort`, `Fork`), so all three behave the same.

For memory plugins, arclet **manages their database**: creates `mem_<plugin>` and its role, injects the connection string, includes it in backups. The plugin itself runs as its own process or package under its own licence.

**Managed-tier sandbox (`ExecEnv` = sandbox, mandatory under managed Stellarc):**

- Identity (org, agent, session) comes from the authenticated execution context bound when the session was created — never from tool arguments.
- The `sql` and memory tools run in the gateway and connect with that agent's restricted role (P4), never with runtime or migration credentials.
- The sandbox gets: a private mount namespace without `~/.arclet` (sockets, keys, releases, backups, keeper state), without the Postgres socket directory and without the gateway control socket; an environment reduced to an allowlist; network egress per policy with no route to Postgres.
- If the sandbox cannot be created, the tool call fails. There is no fallback to the host.

### P6. Self-modification and rollback

**Actors.** The `arclet.self_update` task (in the gateway) proposes; **`arclet-keeper`** decides and records. The keeper is a small separate binary, never rebuilt by self-update, updated only by an operator install. It owns its own state file (`~/.arclet/keeper/state.json`): candidate and previous release ids, deadlines, failure counters and the quarantine list. Candidate builds never write keeper state. One keeper per host (exclusive `flock` on its state directory).

**Update protocol v1** (frozen in the first release; later releases may only add optional fields):

1. **edit** — the agent changes the source checkout (`~/.arclet/src`, a git clone) on a branch.
2. **build** — `go build` and `go test`. Then the **gate tests**, taken from the **previous accepted release's tree**, never from the candidate's, run against a scratch copy of the current schema (open and migrate; resume a recorded checkpoint of every core task kind; the compatibility test of P4; a minimal answer through the engine API). Changing the gate tests themselves requires human approval.
3. **request** — the task asks the keeper to update (`update_id`, predecessor, candidate sha). The keeper serializes updates host-wide: one at a time; a second request is refused as `busy`. The keeper writes the update record before touching any file.
4. **stage** — the keeper copies the binary to `~/.arclet/releases/<sha>/` (content-addressed; repeating it is harmless) and records it.
5. **swap** — the keeper asks the running gateway to **drain** with a deadline (default 60 s, unmeasured): stop admitting; commit a final stream checkpoint for running model calls (they become `drained` attempts and retry in the successor); wait for running tools until the deadline, then kill their process groups (their attempts become `drained`, replay rules apply); then release leases and exit. Only after the old process has exited does the keeper repoint `~/.arclet/current` (atomic rename) and start the candidate.
6. **probation** — the candidate is accepted only after the keeper **itself** observes, for a probation period (default 10 min, unmeasured): the process alive; its keeper-socket probe answering; its runtime heartbeat row advancing; and a synthetic probe session completing a no-op turn through the engine. A candidate saying it is healthy is not enough.
7. **rollback** — any crash, missed probe or failed probe turn during probation rolls back **once**: drain (if alive), repoint to the previous release, start it, mark the candidate **quarantined** (never retried automatically). If the previous release also fails probation, the keeper stops and alerts; it does not flap. After acceptance, K crashes within window W (defaults 3 / 10 min, unmeasured) of the same release trigger the same single rollback; crashes outside W are ordinary restarts with backoff.
8. **report** — on start, every build asks the keeper for the outcome of the last `update_id`. The `self_update` task resumes and ends as `accepted`, or `failed_rolled_back` with the reason. It never retries a quarantined candidate.

`arclet rollback [sha]` asks the keeper to do steps 5–7 toward `sha` (default: previous release).

**Scope of the guarantee.** This protects against bad builds: crashes, hangs, failed probes, incompatible persisted shapes. In the trusted tiers (D5, D6) a same-user agent can still edit keeper files or the database; arclet does not claim protection against that. The **hardened layout** (opt-in for standalone, required for managed Stellarc) installs the keeper, `releases/`, the gate tests and the keeper state under a separate OS user the agent cannot write to.

**Go toolchain.** Self-modification needs `go`. `arclet init` installs a pinned toolchain under `~/.arclet/toolchain` when none is present.

Q1 and Q3 must be answered before automatic swaps are enabled; until then a swap needs explicit human approval.

### P7. Managed Postgres (standalone)

- A pinned Postgres 18 + pgvector + pg_trgm build per OS/arch, published by NevrLabs with checksums. `arclet init` downloads and verifies it, runs `initdb` under `~/.arclet/pg`, and the keeper starts it with `pg_ctl`.
- Small defaults (unmeasured): `shared_buffers` 32 MB, `max_connections` 20, Unix socket only. arclet's own role uses `peer` authentication; agent and plugin roles use passwords held by arclet.
- **No routine stale-state cleanup.** Postgres's own startup interlocks (`postmaster.pid`, attached-shared-memory check) decide whether it is safe to start. If Postgres refuses to start, the keeper fails closed and reports why; `arclet pg doctor` prints read-only diagnostics. The keeper never deletes `postmaster.pid`, never removes shared memory, and never kills a process by PID read from a file.
- **Backups.** Default RPO 24 h (unmeasured choice), retention 7 daily + 4 weekly. Each backup = `pg_dumpall --globals-only` (roles) + `pg_dump -Fc` of the database + a manifest (Postgres version, extension versions, required settings), written to a temporary name, checked with `pg_restore --list`, then renamed into place; the last good backup is kept if a run fails. Local by default with a warning that it shares the disk; an off-host destination (S3/R2 path) is configurable. `arclet pg restore --verify` restores the latest backup into a scratch cluster; it runs monthly by default.
- **Major upgrade** (`arclet pg upgrade`, never automatic): drain every registered runtime and stop every plugin connection; verify the new bundle has every installed extension; take and verify a fresh backup; `pg_upgrade --check`, then `pg_upgrade` in copy (or clone) mode, never link mode; keep the old cluster and binaries until the operator confirms. Rolling back after the new cluster has taken writes means restoring that backup and losing those writes; the command says so before it starts.

### P8. Front doors

- **TUI:** Bubble Tea, connects over a Unix socket (mode 0600) to the gateway.
- **ACP:** `coder/acp-go-sdk` (Apache-2.0). Stdio for editors; Unix socket for the Stellarc daemon's attach mode (P10).
- **Web UI:** `html/template` + HTMX + its SSE extension, assets embedded with `go:embed`.
  - **Always authenticated, loopback included.** `arclet web` prints a one-time login URL; its token is exchanged for an `HttpOnly`, `SameSite=Strict` session cookie. Tokens never appear in SSE URLs or logs.
  - **Host header allowlist** (`localhost`, `127.0.0.1`, `[::1]`, configured names) against DNS rebinding; **Origin check and CSRF token** on every state-changing request; no state-changing `GET`.
  - Every session operation and watch is authorized for the signed-in user.
  - Binding to a non-loopback address requires TLS (or an explicit `--behind-proxy` flag with a trusted proxy header) and, optionally, OIDC.
  - **Model and tool output is untrusted.** It is rendered through `html/template` escaping; markdown goes through an allowlist sanitizer that strips scripts, event handlers and every `hx-*` / `data-hx-*` attribute; transcript containers carry `hx-disable` so HTMX never processes content inside them.

### P9. Hermes migration

`arclet import hermes [--apply]`, dry run by default, reads `~/.hermes` without changing it, and is safe to rerun.

| Hermes | arclet |
|---|---|
| `skills/*/SKILL.md` | copied unchanged (same format) |
| `memories/MEMORY.md`, `USER.md`, `SOUL.md` | copied into the built-in memory plugin |
| `config.yaml` (models, providers, MCP servers, channels) | translated; anything untranslatable is listed |
| `cron/` | arclet schedules, **imported disabled** |
| `state.db` sessions and messages | imported as finished, searchable sessions (nothing to resume) |
| profiles | arclet agents or bots, keeping each profile's scope |

**One secret policy for every imported field** — `auth.json`, profile `.env` files, MCP `env`, headers and URLs, any config value that is or contains a key, token, password or credential-bearing URL:

- Output, diffs and error messages show the setting's **name and an opaque reference**, never the value.
- **Dry run executes nothing:** no MCP commands, no command-based secret sources, no schedules, no channel connections.
- On `--apply`, values go into arclet's secret store; imported MCP servers, schedules and channels land **disabled** until enabled one by one or with `--activate`.
- **OAuth credentials are not copied.** Refresh tokens rotate, so two products sharing one would overwrite each other; the user signs in again in arclet.

### P10. Running under Stellarc

**Attach contract** (new Stellarc daemon mode beside today's spawn-per-task; a Stellarc change, tracked there):

- **One arclet gateway per org**, matching ADR 0015's one daemon per org, so no process runs two orgs' work.
- The attach socket is owned by arclet's user, mode 0660, group = the daemon's group. The gateway checks the peer's uid (`SO_PEERCRED`) and a per-daemon token issued at pairing.
- arclet stores a durable mapping `(stellarc_task_id, attempt) → arclet session`. On reconnect or a retried attempt, the daemon **loads** the mapped session (`session/load`) rather than creating a new one; `session/new` is used only for a task with no mapping.
- Cancellation is per session (`session/cancel`). A daemon disconnect never stops the gateway or other sessions.
- Each session's workdir, MCP servers and credentials come from its task descriptor and reach only that session's `ExecEnv`.

**Transcript delivery:**

- Every committed entry has a stable id `(session_id, seq)` and an **outbox** row written in the same commit.
- arclet sends entries as ACP items carrying that id; the daemon acknowledges a cursor; on reconnect arclet resends from the last acknowledged cursor.
- Stellarc ingests idempotently on `(arclet_session_id, seq)` across reconnects and attempts. Today Stellarc dedupes on task/attempt/sequence, so this needs a Stellarc change (tracked there).
- **Authority:** Stellarc's log is the canonical user-facing record; arclet's committed state is authoritative for execution and resume. Executable state is never rebuilt from the log's text.

**Other:**

- Models go through the Stellarc Gateway; arclet holds no provider keys.
- Self-hosted Stellarc: arclet may share Stellarc's Postgres (own schemas). Managed Stellarc: sandboxed `ExecEnv` as in P5, hardened keeper layout as in P6.

## Rejected alternatives

| Option | Why not |
|---|---|
| pi-durable as a dependency | Experimental API that changes without notice; TypeScript (memory); the memory loop and self-modification would sit on someone else's core. Kept as the design reference (P2). |
| Temporal, Restate, DBOS | Execution engines, not agent runtimes: we would still write the agent loop. Temporal is a cluster; Restate's server is BUSL; DBOS 3.0 changed its schema so 2.x cannot run 3.0 workflows. |
| Rivet | Execution blocked (rivet#5996, open when checked). |
| Golem | BUSL-1.1; its additional-use grant excludes offering it as a hosted platform for third parties' agents, which managed Stellarc would be. |
| SQLite | No pgvector, no LISTEN/NOTIFY, one writer; conflicts with D3. |
| PGlite (Postgres in WebAssembly) | One session only; LISTEN/NOTIFY cannot reach another session; experimental. |
| Rust | Smallest memory, but slow self-modification (compile time, borrow checker). |
| TypeScript on Bun | Highest memory per process and per session. |
| Bend2 | Two months old at decision time; no Postgres, HTTP or OpenTelemetry ecosystem. |
| Adopting an existing Go runtime | **Harbor** (Apache-2.0): closest, but one maintainer and it documents resume of paused runs only. **trpc-agent-go** (Apache-2.0, reviewed at `e896859`): best learning loop, and its graph executor saves and restores checkpoints (frontier, pending writes); exactly-once admission, tool-effect replay rules and stream recovery are not established for it. **goclaw**: CC BY-NC. **Gormes**: no licence. Learn from them; depend on none. |

## Verification plan

Spikes run on the MacBook, never Terminus. Front-door checks inside spikes are minimal probes through the engine API; the production front-door gates belong to build steps 4–5.

| Spike | Pass conditions |
|---|---|
| **S1 engine** | `kill -9` during: a `safe` tool, an `unsafe` tool, model streaming, an approval wait — each resumes with the correct result (rerun / interrupted / retried with ≤ one interval lost / still waiting). **Effect succeeded, result commit lost** → `unsafe` tool returns interrupted, `safe` tool reruns with the same operation key. Lease: commit after expiry but before takeover is rejected; both lock orders of takeover vs. an in-flight commit; a late commit after takeover is rejected; self-fencing kills the old owner's tool processes. Admission: concurrent submissions with one `request_id` → one submission, both callers get it; same id with a different payload → conflict. Signals: early, duplicate and late signals; timeout racing a signal; an old approval cannot satisfy a new wait. Crash limit: 5 interrupted attempts → `faulted`, parent settled, handler not run again; a planned drain is not counted. NOTIFY wake latency recorded. |
| **S2 memory** | 1,000 idle sessions + 20 active streaming from a fake model: RSS at idle, all-loaded and after eviction, recorded. |
| **S3 managed Postgres** | Bundle with pgvector and pg_trgm starts; idle RSS recorded. `kill -9` of the postmaster with **surviving backends** → keeper refuses to start a second instance and reports. A live instance → second start refused. Two keepers → second refused by the lock. PID reuse after a crash does not cause any kill or cleanup. Backup → `pg_restore --list` → restore into a scratch cluster with roles. |
| **S4 self-update** | Build → swap → probation → accepted, sessions resumed. Broken candidates: crashes at start; reports healthy then hangs; passes probation then crashes K times within W — each rolls back exactly once, candidate quarantined, `self_update` ends `failed_rolled_back`. Crash between stage and swap, and between swap and report → no double swap, correct outcome reported. **Old binary → new binary writes → old binary resumes**; a session with a newer kind is `blocked_incompatible`, not rewritten. Gate tests are taken from the previous release even when the candidate edits its own copy. Drain deadline with a hung tool → tool killed, attempt `drained`, not counted. |
| **S5 web security** | Request with a foreign `Host` → refused. Cross-origin POST without CSRF token → refused. Model output containing `<script>`, `hx-post`, `hx-trigger` → rendered inert. SSE without a session → refused; no token in any URL or log line. |

## Build order

1. This ADR, reviewed.
2. S1 + S2 (engine on Postgres).
3. S3, S4 (with human-approved swaps until Q1/Q3 are answered), S5 alongside step 5.
4. Core + TUI + one model provider + built-in memory + `SKILL.md` skills → usable by one person.
5. Web UI, ACP.
6. `arclet import hermes`.
7. Stellarc attach mode and idempotent transcript ingestion (with the Stellarc daemon changes).
8. Learning loop: memory distillation and skill extraction.

## Open questions

- **Q1. Keeper form:** small separate binary (proposed), or systemd/launchd features where they suffice? Blocks automatic swaps.
- **Q2. Licence of arclet itself** (MIT, Apache-2.0, or source-available)?
- **Q3. Self-update approval default:** human approval for every self-update, or only when the agent changed the gate tests? Blocks automatic swaps.
- **Q4. Managed Postgres bundle hosting:** GitHub Releases on `NevrLabs/arclet`, or R2?
- **Q5. NevrLabs memory system** (relationships and more): separate ADR, after the built-in memory ships.
- **Q6. Hardened layout default for standalone:** opt-in (proposed) or default when `arclet init` runs with `sudo`?

## Review

### Round 1 — REJECT (independent read-only review, gpt; input r0 sha256 `b883a3cc…07cd`, commit `35d32a6`)

Report posted verbatim on PR #1. The reviewer confirmed that the r0 post-takeover fence is correct under READ COMMITTED, and verified the pi-durable, acp-go-sdk, rivet#5996, Golem and Stellarc-runner claims.

| Finding | Severity | Closure in r1 |
|---|---|---|
| R1-01 reversible ≠ replay-safe | BLOCKER | P2 *Tool calls and replay* (separate `replay` property, default `unsafe`; intent + operation key before execution; kill process groups on ownership loss); S1 |
| R1-02 rollback compatibility | BLOCKER | P4 *Rollback window* + *Compatibility contract* (floor, unknown kinds block the session, two-release writer activation, cleanup rule); P6 step 2; S4 old→new→old |
| R1-03 lease lifecycle and swap | MAJOR | P3 (DB time, conditional renew/takeover, expiry revokes, lock order, self-fencing); P2 (no transaction across waits); P6 step 5 (drain deadline, quiesce before release); S1, S4 |
| R1-04 keeper guarantees | MAJOR | P6 *Actors*, steps 2, 6, 7, *Scope of the guarantee*, hardened layout; Q1/Q3 block automatic swaps; build order step 3; Q6 |
| R1-05 self_update protocol | MAJOR | P6 *Update protocol v1* (frozen, serialized, update record first, idempotent stage/swap, keeper-recorded outcome, quarantine, no auto-retry); S4 |
| R1-06 stale-state cleanup | BLOCKER | P7 *No routine stale-state cleanup*; keeper `flock`; S3 |
| R1-07 managed boundary | MAJOR | P4 *Roles*; P5 *Managed-tier sandbox*; P10 hardened layout |
| R1-08 web exposure | MAJOR | P8 *Web UI*; S5 |
| R1-09 attach lifecycle | MAJOR | P10 *Attach contract* |
| R1-10 canonical transcript | MAJOR | P10 *Transcript delivery*; build order step 7 |
| R1-11 admission and signals | MAJOR | P2 *Admission*, *Sleeps and signals*; S1 |
| R1-12 crash limit and streaming | MAJOR | P2 *Attempts and the crash limit*, *Model calls and streaming*; S1 |
| R1-13 backup and major upgrade | MAJOR | P7 *Backups*, *Major upgrade*; S3 |
| R1-14 Hermes credentials | MAJOR | P9 *One secret policy* |
| R1-15 factual overreach | MINOR | P2 intro (pi attribution narrowed, revision pinned); *Rejected alternatives* (trpc and Golem wording, revisions pinned) |

Round 2: delta review of these closures pending.

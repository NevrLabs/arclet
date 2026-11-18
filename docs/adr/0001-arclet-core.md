# ADR 0001: arclet core — a durable, self-modifying Go agent runtime on Postgres

- **Status:** proposed (2026-11-18)
- **Deciders:** NevrLabs owner
- **Relation:** arclet is the native harness named in Stellarc ADR 0015 (`NevrLabs/stellarc`, `docs/adrs/0015-apps-clients-and-arclet.md`, branch `effect/v4`). It is a separate product; Stellarc is one place it runs.
- **Evidence:** none measured yet. Every number below is an estimate unless it cites a spike.

## Context

Hermes, Codex and Claude Code lose in-flight work when their process stops. Two current examples:

- A Hermes gateway restart (2026-11-18 19:45 WIB) dropped a turn mid-answer; the user had to ask again.
- Stellarc's retry after a node dies (NEVR-415, `apps/stellarc-node/src/runner.ts`, `renderResumeDigest`) starts a **new** harness session seeded with a text summary of the old transcript. Running tools, queued messages, approvals and the half-streamed answer are lost; the model guesses from prose what already happened.

Stellarc's planned durable-agent base, Rivet, is blocked (rivet-dev/rivet#5996, open, actors never execute on self-hosted 3.1.1).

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

## Proposals (open to review)

### P1. One gateway process per host

One long-lived `arclet` process per host serves every session. A session is rows in Postgres plus a small object in memory while it is active. Idle and sleeping sessions are evicted from memory and reloaded on their next input, timer or signal. Each active session has exactly one goroutine that owns its commits.

The per-session memory cost that remains is the active transcript (bounded by the model's context window). Tool child processes (shells, compilers) are the largest consumers on a busy host and live outside arclet's heap.

```mermaid
flowchart LR
  subgraph Host
    TUI[TUI] -->|unix socket| GW
    WEB[Web UI, HTMX + SSE] -->|HTTP| GW
    ACP[ACP client or Stellarc daemon] -->|stdio or unix socket| GW
    GW[arclet gateway process] -->|tool calls| EX[Execution environment: host, sandbox or remote]
    GW -->|model calls| MP[Model provider or Stellarc Gateway]
    KP[arclet-keeper] -.->|starts, health-checks, rolls back| GW
  end
  GW -->|commits, LISTEN/NOTIFY| PG[(Postgres + pgvector)]
  GW2[other arclet runtimes or bots] --> PG
```

### P2. Durable task engine

Ported in design (not code) from pi-durable (`earendil-works/pi`, `packages/durable`, MIT), which already proves these rules:

- **Everything is a task.** A model call, a tool call, compaction, a subagent, a schedule, a self-update. A task has a name, a version, an owner (session or parent task) and a sequence of phases.
- **Checkpoint before moving on.** Each phase ends with a commit. A commit is **one Postgres transaction** that appends transcript entries, updates typed session documents (agent settings, inbox, live stream state, usage, app state) and creates or advances tasks together. Nothing is shown to any client before its commit.
- **Restart = reopen and continue.** On start, the runtime finds unfinished tasks of the sessions it leases and continues each from its last checkpoint. A phase reruns from its top, so work after a wait goes in the next phase.
- **Interrupted model call:** the partial answer stays in the transcript marked aborted; the call retries under the retry policy.
- **Interrupted tool call:** reruns only if the tool's effect class says it is safe. Effect classes are Stellarc's (`none | reversible | compensatable | irreversible`, undeclared = irreversible). `none` and `reversible` rerun; the rest return an "interrupted, may have partially run" result to the model, which decides. Durable means checkpointed, not exactly-once: an external payment or deploy still needs its own idempotency key.
- **Exactly-once admission.** A submission carries a `request_id`; a unique constraint returns the original submission on retry.
- **Sleeps and signals.** A task can sleep until a time and/or a named signal (a human approval, a webhook result, a subagent finishing). A sleeping task holds no goroutine. A signal that arrives before the sleep is kept.
- **Crash-loop limit.** A task cut off by N crashes (default 5) ends faulted instead of crashing the runtime forever.
- **Forks.** A session can fork from any point and sees its parent's history without copying it.

### P3. Many runtimes on one Postgres

- Each runtime registers itself (`arclet_core.runtime`: id, host, version, heartbeat).
- A session is owned by at most one runtime through a **lease** row (`session_id, runtime_id, generation, expires_at`). Takeover (after expiry, or by an operator) increments `generation` under `FOR UPDATE`.
- **Fence on every commit:** the commit transaction first reads the session's lease row `FOR SHARE` and aborts if `generation` is not the one it holds. Because a takeover must wait for that shared lock, a stale owner can never write after a takeover commits.
- **Wake-ups:** after commit, `NOTIFY arclet_session, '<session_id>'` (and per-runtime channels). NOTIFY is only a nudge; the durable truth is the rows, so a runtime that missed a notification catches up by query on start and on a slow poll.
- A **bot** is a runtime (or an agent within one) with its own config, channels and credentials, sharing the database.

### P4. Database layout

| Schema | Holds | Who writes |
|---|---|---|
| `arclet_core` | runtimes, leases, sessions, entries, documents, tasks, submissions, signals, schedules, releases | arclet only |
| `arclet_kb` | shared knowledge, embeddings (pgvector), full-text and trigram indexes | arclet; agents read |
| `agent_<id>` | that agent's own tables, memory, vectors | that agent's Postgres role |
| `mem_<plugin>` | a memory plugin's data (one schema per installed plugin) | that plugin's role |

Under D5's trusted tiers the per-agent roles keep agents from tripping over each other; they are tidiness, not a security wall (the agent can read the host's files). Under managed Stellarc the sandbox is the wall: no network route to Postgres, data reached only through arclet's `sql` and memory tools, scoped to the agent's schema.

Migrations are owned by arclet and are **expand-only** (add tables/columns, never drop or rename) except in an explicit cleanup migration that runs only after the release that stopped using the old shape has been stable for a set period. This keeps rollback (P6) safe.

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

For memory plugins, arclet **manages their database**: creates `mem_<plugin>`, a role, injects the connection string, includes it in backups. The plugin itself runs as its own process or package under its own licence.

### P6. Self-modification and rollback

The self-update is itself a durable task (`arclet.self_update`, present from the first release so every later and earlier build can resume it):

1. **edit** — the agent changes the source checkout (`~/.arclet/src`, a git clone) on a branch.
2. **build** — `go build`; then `go test` plus **gate tests** that the new binary must pass against a scratch copy of the current schema: open and migrate the database, resume a recorded checkpoint of every core task kind, answer over TUI, ACP and web.
3. **stage** — copy the binary to `~/.arclet/releases/<git-sha>/`, record it in `arclet_core.releases`.
4. **swap** — repoint `~/.arclet/current` atomically; the running gateway drains (stops admitting, commits the current phase of every task, releases leases) and exits.
5. **verify** — `arclet-keeper` starts the new build. The build marks itself healthy after it has migrated, resumed its sessions and passed a self-probe. The `self_update` task resumes in the new build at this phase and reports to the user.
6. **rollback** — if the new build is not healthy within T seconds, or crashes K times within a window, the keeper repoints `current` to the previous release and starts it. Sessions resume from Postgres. `arclet rollback [sha]` does the same on demand.

Rules that make rollback safe:

- **Expand-only migrations** (P4), so an older binary can still run on a newer schema.
- **Versioned checkpoints.** Each task record stores its task version and the release that wrote it. A binary that meets a task version newer than it knows leaves that task waiting and reports it; it never rewrites it.
- **The keeper is not rebuilt by self-update.** It is a tiny separate binary installed with arclet and updated only by an operator install, so a broken self-built arclet cannot break its own rollback.
- **Go toolchain.** Self-modification needs `go` on the host. `arclet init` installs a pinned toolchain under `~/.arclet/toolchain` when none is present.

Approvals for self-update follow the same gate as other tools; whether a self-update requires a human approval by default is open (Q3).

### P7. Managed Postgres (standalone)

- A pinned Postgres 18 + pgvector + pg_trgm build per OS/arch, published by NevrLabs with checksums. `arclet init` downloads and verifies it, runs `initdb` under `~/.arclet/pg`, and starts it as a child of the keeper.
- Small defaults (estimate, not measured): `shared_buffers` 32 MB, `max_connections` 20, Unix socket only, `peer` authentication for arclet's own role.
- At start the keeper removes stale state from a crashed instance (stale `postmaster.pid`, leftover shared memory) before starting Postgres.
- Backups: `pg_dump` on a schedule into `~/.arclet/backups`, retention configurable. Upgrading Postgres across major versions is an explicit `arclet pg upgrade` command, never automatic.

### P8. Front doors

- **TUI:** Bubble Tea, connects to the gateway over a Unix socket.
- **ACP:** `coder/acp-go-sdk` (Apache-2.0). Stdio for editors; Unix socket for the Stellarc daemon's attach mode (P10).
- **Web UI:** `html/template` + HTMX + its SSE extension, assets embedded with `go:embed`. Binds to `127.0.0.1` by default; binding to any other address requires a login (token or OIDC). Live streaming over server-sent events.

### P9. Hermes migration

`arclet import hermes [--apply]`, dry run by default, reads `~/.hermes` without changing it, and is safe to rerun:

| Hermes | arclet |
|---|---|
| `skills/*/SKILL.md` | copied unchanged (same format) |
| `memories/MEMORY.md`, `USER.md`, `SOUL.md` | copied into the built-in memory plugin |
| `config.yaml` (models, providers, MCP servers, channels) | translated; anything untranslatable is listed |
| `cron/` | arclet schedules |
| `state.db` sessions and messages | imported as finished, searchable sessions (nothing to resume) |
| `auth.json` | credentials are re-referenced or re-entered, never printed or logged |

### P10. Running under Stellarc

- arclet is one more ACP harness for the Stellarc daemon (ADR 0015 §7). The daemon gains an **attach** mode — connect to an already-running arclet over a Unix socket — beside today's spawn-per-task (`apps/stellarc-node/src/runner.ts`), so many Stellarc tasks share one arclet process. This is a Stellarc change, tracked there.
- Models go through the Stellarc Gateway; arclet holds no provider keys.
- Stellarc's event log stays the canonical transcript; arclet's tables are its working state and feed the log through ACP items.
- Self-hosted Stellarc: arclet may share Stellarc's Postgres (own schemas). Managed Stellarc: sandboxed `ExecEnv`, no route from tools to Postgres.

## Rejected alternatives

| Option | Why not |
|---|---|
| pi-durable as a dependency | Experimental API that changes without notice; TypeScript (memory); the memory loop and self-modification would sit on someone else's core. Kept as the design reference (P2). |
| Temporal, Restate, DBOS | Execution engines, not agent runtimes: we would still write the agent loop. Temporal is a cluster; Restate's server is BUSL; DBOS 3.0 broke its schema for 2.x. |
| Rivet | Execution blocked (rivet#5996). |
| Golem | BUSL-1.1 forbids offering it as a hosted agent runtime. |
| SQLite | No pgvector, no LISTEN/NOTIFY, one writer; conflicts with D3. |
| PGlite (Postgres in WebAssembly) | One session only; LISTEN/NOTIFY cannot reach another session; experimental. |
| Rust | Smallest memory, but slow self-modification (compile time, borrow checker). |
| TypeScript on Bun | Highest memory per process and per session. |
| Bend2 | Two months old at decision time; no Postgres, HTTP or OpenTelemetry ecosystem. |
| Adopting an existing Go runtime | Harbor (Apache-2.0) is closest but has one maintainer and resumes only paused runs; trpc-agent-go (Apache-2.0) has the best learning loop but no crash resume; goclaw is CC BY-NC; Gormes has no licence. Learn from them; depend on none. |

## Verification plan (spikes on the MacBook, never Terminus)

| Spike | Pass condition |
|---|---|
| S1 engine | `kill -9` during a tool call, during model streaming and during an approval wait; every session resumes with the correct interrupted result; a second runtime cannot commit after takeover (fence); NOTIFY wake latency measured |
| S2 memory | 1,000 idle sessions + 20 active streaming from a fake model: RSS at idle, all-loaded and after eviction, recorded |
| S3 managed Postgres | bundle with pgvector starts; idle RSS measured; recovery after `kill -9` of Postgres without manual cleanup |
| S4 self-update | build → swap → resume; a deliberately broken build is rolled back automatically and sessions resume; a checkpoint from a newer task version is left waiting by the older build |

## Build order

1. This ADR, reviewed.
2. S1 + S2 (engine on Postgres).
3. S3, S4.
4. Core + TUI + one model provider + built-in memory + `SKILL.md` skills → usable by one person.
5. Web UI, ACP.
6. `arclet import hermes`.
7. Stellarc attach mode (with the Stellarc daemon change).
8. Learning loop: memory distillation and skill extraction.

## Open questions

- **Q1. Keeper form:** small separate binary (proposed), or systemd/launchd features where they suffice?
- **Q2. Licence of arclet itself** (MIT, Apache-2.0, or source-available)?
- **Q3. Self-update approval default:** human approval for every self-update, or only when gate tests needed changes?
- **Q4. Managed Postgres bundle hosting:** GitHub Releases on `NevrLabs/arclet`, or R2?
- **Q5. NevrLabs memory system** (relationships and more): separate ADR, after the built-in memory ships.

## Review

Pending: independent read-only design review.

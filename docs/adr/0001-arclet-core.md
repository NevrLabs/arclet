# ADR 0001: arclet core — a durable, self-modifying Go agent runtime on Postgres

- **Status:** proposed (2026-11-18), **revision r2** (applies design review rounds 1 and 2, see *Review*)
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

Consequence of D5 + D6 stated once, used throughout: in the trusted tiers the agent runs as the same OS user as arclet, so it can reach anything arclet can (files, the Postgres socket, the keeper, the secret key). Guarantees below are therefore against **accidents and bugs** in those tiers, not against a hostile agent, unless the operator enables the hardened layout (P6) or the deployment is managed Stellarc.

## Terms

- **Install:** one `ARCLET_HOME` directory (default `~/.arclet`) with its own keeper, gateway, releases, sockets, secret key and configuration. A host may have several installs. Several installs, on one or many hosts, may share one Postgres.
- **Runtime:** one running gateway process of one install, registered in the database.
- **Release:** one built arclet binary, identified by git sha and a monotonically increasing **release number** assigned by the keeper.

## Proposals (open to review)

### P1. One gateway process per install

One long-lived gateway process per install serves every session of that install. A session is rows in Postgres plus a small object in memory while it is active. Idle and sleeping sessions are evicted from memory and reloaded on their next input, timer or signal. Each active session has exactly one goroutine that owns its commits; across processes, the lease (P3) enforces one owner.

The per-session memory cost that remains is the active transcript (bounded by the model's context window). Tool child processes (shells, compilers) are the largest consumers on a busy host and live outside the gateway's heap.

```mermaid
flowchart LR
  subgraph Install["Install (ARCLET_HOME), one per org under Stellarc"]
    TUI[TUI] -->|unix socket| GW
    WEB[Web UI, HTMX + SSE] -->|HTTP, authenticated| GW
    ACP[ACP client or Stellarc daemon] -->|stdio or unix socket| GW
    GW[gateway process] -->|tool calls| EX[Execution environment: host, sandbox or remote]
    GW -->|model calls| MP[Model provider or Stellarc Gateway]
    KP[arclet-keeper] -.->|starts, probes, kills, rolls back| GW
    KP -.->|starts managed Postgres| PG
  end
  GW -->|fenced commits, LISTEN/NOTIFY| PG[(Postgres + pgvector)]
  GW2[runtimes of other installs] -->|fenced commits| PG
```

### P2. Durable task engine

The mechanisms below follow pi-durable's design (`earendil-works/pi`, `packages/durable`, MIT, reviewed at commit `ff8721f`), which implements safe/unsafe tool replay, interrupted results, early signals, consumed signal keys, blocked unknown tasks and persisted crash counting. arclet ports the design, not the code, and **differs** where noted.

**Tasks and commits**

- **Everything is a task:** a model call, a tool call, compaction, a subagent, a schedule, a self-update. A task has a kind, a kind version, an owner (session or parent task) and a sequence of phases.
- **A commit is one Postgres transaction** that passes the lease fence (P3) and then appends transcript entries (with their outbox rows, P10), updates typed session documents (agent settings, inbox, live stream state, usage, app state) and creates or advances tasks together. Nothing is shown to any client before its commit. **No transaction is held open across a model or tool wait**, and every transaction runs under `lock_timeout` and `transaction_timeout` (P3).
- **Restart = reopen and continue.** A runtime that acquires a session's lease reconciles its attempts (below) and continues every unfinished task from its last checkpoint. A phase reruns from its top, so work after a wait goes in the next phase.

**Attempts and the crash limit**

- Before running a phase's code, the runtime commits an **attempt** row `(task_id, attempt_no, runtime_id, lease_generation, state = running)`.
- **Reconciliation happens inside the lease-acquisition transaction** (P3): every attempt of that session still `running` with `lease_generation` lower than the new generation is closed once — whoever owned it and whether or not that process is still alive (a partitioned old owner, or the same runtime reacquiring after losing its lease, are both covered).
- An attempt closed by reconciliation counts as **interrupted** (one crash). The only exception is an attempt the old owner itself committed as `drained` during a clean, completed drain (P6). A forced kill is never `drained`.
- **Reset:** a task's crash count resets only when the task commits a new phase, never on stream progress.
- At `restart_limit` (default 5) the task ends `faulted` without running its code again; its parent receives an error result (a tool call becomes an error tool result; a run fails with reason `restart_limit`), and the submission settles. When a process dies, every task it was running is charged; arclet does not claim to know which task caused the crash.

**Model calls and streaming**

- A streaming model call commits **stream checkpoints** (accumulated text, tool-call deltas) to its attempt's live document, **targeting** every 200 tokens or 1 s (unmeasured). This is a target, not a hard bound.
- **Backpressure:** if uncommitted stream data exceeds 3 target intervals (storage slow or blocked), the runtime cancels the model call; the attempt ends interrupted and the call retries. Loss after a crash is therefore at most the uncommitted buffer, capped at 3 intervals.
- **Publishing:** after each commit the gateway pushes the live update to in-process watchers (TUI, web, ACP as non-durable streaming items). Other runtimes learn of commits through NOTIFY. Live updates never enter the outbox.
- **Closing a stream:** the final answer, or after recovery the partial answer marked `aborted`, becomes a transcript entry keyed by `(task_id, attempt_no)` with a unique constraint, plus its outbox row, in one transaction. Recovery that runs twice inserts nothing the second time.

**Tool calls and replay** — differs from a naive effect-class mapping

- Every tool declares two independent properties:
  - **effect class** (Stellarc's `none | reversible | compensatable | irreversible`, undeclared = `irreversible`) — drives approvals and risk;
  - **replay**: `safe | unsafe`, **default `unsafe`** — whether rerunning after an unknown outcome cannot duplicate an effect. Only idempotent tools (reads, pure computation, writes keyed by the operation key) may declare `safe`.
- Before execution the runtime commits the **intent**: tool name, tool version, **the replay declaration in force**, resolved arguments, and a stable **operation key** (`session_id:task_id`). The key is passed to the tool so external calls can use it as an idempotency key. Intent rows are immutable.
- After an interrupted attempt the tool reruns, with the same operation key, **only if** the stored replay declaration is `safe`, the current declaration is `safe`, **and** the current tool version equals the stored version (or the tool explicitly declares replay compatibility with it). Otherwise the model receives `interrupted: may have partially run` with any output captured so far, and decides. This covers "the effect succeeded but its result commit was lost".
- Before starting a tool process the runtime records its process identity (P6 *Process ownership*); a lost lease, drain or forced stop kills it. Killing stops local work; it does not undo external effects already made.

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

- Each runtime registers itself (`arclet_core.runtime`: id, install, host, release number, heartbeat).
- A session is owned by at most one runtime through a **lease** row `(session_id, runtime_id, generation, expires_at)`. `generation` only increases.
- **Time:** lease decisions use `clock_timestamp()` evaluated **after** the lease row is locked — never `now()` (which PostgreSQL fixes at transaction start) and never a runtime's clock.
- **Acquire / take over:** `SELECT … FOR UPDATE` the lease row; then, allowed if it is free, released, or `expires_at < clock_timestamp()`; set the new owner, `generation = generation + 1`, `expires_at = clock_timestamp() + ttl`; reconcile attempts (P2); commit.
- **Renew:** `SELECT … FOR UPDATE`; then continue only if `runtime_id = me AND generation = g AND expires_at > clock_timestamp()`; set `expires_at = clock_timestamp() + ttl`. Otherwise ownership is lost.
- **Release:** `UPDATE … SET runtime_id = NULL, generation = generation + 1 WHERE session_id = $s AND runtime_id = $me AND generation = $g`. A delayed release from an old owner matches nothing.
- **Commit fence:** every commit transaction first locks the lease row `FOR SHARE`, then checks `runtime_id = me AND generation = g AND expires_at > clock_timestamp()`; otherwise it aborts.
- **What this guarantees.** *Single writer:* a takeover needs `FOR UPDATE` on the same row, which conflicts with `FOR SHARE`; so no takeover can commit between a commit's fence check and that commit's end, and after a takeover commits, every fence check by the old owner fails on `generation`. This holds regardless of clocks. *Expiry* is checked at the fence point only: a commit validated just before expiry may finish just after it, and that is safe because no takeover can interleave. arclet does not claim that authority remains time-valid through `COMMIT`.
- **Bounds:** every arclet transaction runs with `lock_timeout` (default 2 s) and `transaction_timeout` (default 10 s; PostgreSQL 17+, so an external database must be 17 or newer). A stuck commit therefore cannot block a takeover for longer than `transaction_timeout`.
- **Lock order:** the lease row first, then everything else. A transaction touching several sessions locks their leases in ascending `session_id` order.
- **Self-fencing:** a runtime renews at ttl/3 (default ttl 30 s, unmeasured) and stops work on a session — killing its tool processes (P6) — as soon as a renewal fails or ttl/2 passes without a successful renewal.
- **Wake-ups:** after commit, `NOTIFY arclet_session, '<session_id>'` (and per-runtime channels). NOTIFY is only a nudge; rows are the truth, so a runtime that missed a notification catches up by query on start and on the slow poll.
- A **bot** is a runtime (or an agent within one) with its own config, channels and credentials, sharing the database.

### P4. Database layout, compatibility and rollback window

| Schema | Holds | Who writes |
|---|---|---|
| `arclet_core` | runtimes, leases, sessions, entries, documents, tasks, attempts, intents, submissions, signals, schedules, outbox, secrets (encrypted), releases, install floors | arclet only |
| `arclet_kb` | shared knowledge, embeddings (pgvector), full-text and trigram indexes | arclet; agents read |
| `agent_<id>` | that agent's own tables, memory, vectors | that agent's Postgres role |
| `mem_<plugin>` | a memory plugin's data (one schema per installed plugin) | that plugin's role |

**Roles.** Separate credentials for migration (owner), the runtime (DML on `arclet_core`), each agent and each memory plugin. Agent roles: `LOGIN NOINHERIT`, no `SUPERUSER`/`CREATEDB`/`CREATEROLE`, `USAGE, CREATE` on their own schema only, read on `arclet_kb`, `statement_timeout`, `temp_file_limit` and a connection limit. In the trusted tiers these roles keep agents from tripping over each other; the agent can still reach arclet's own role through the host (D5). Under managed Stellarc they are part of the wall (P5).

**Rollback window.** For each install, the keeper may start only its **current** release and its **rollback target** (the release accepted immediately before the current one). Nothing older is started again. The database stores, per install, the **floor** = the lowest release number that install may run (`arclet_core.install_floor`). A gateway whose release number is below its install's floor refuses to start; `arclet rollback [sha]` refuses a target below the floor. The keeper writes the floor in the same database transaction that records an update as accepted (P6); its own state file mirrors the floor and is reconciled from the database at keeper start.

**Compatibility horizon.** The oldest release that may read the database = the minimum over every install's floor and the release of every live registered runtime. A runtime computes it from the database before writing anything new.

**Compatibility contract** (covers every persisted record: tasks, attempts, intents, documents, entries, submissions, signals, settings, outbox, secrets):

1. Every record carries a kind and a kind version. Each kind version declares `min_reader_release`, the first release that can read it.
2. **Readers:** a runtime that meets a kind or version it does not know marks the whole session `blocked_incompatible` (no rewrites, no new submissions accepted — callers get a clear error) and reports it. The session resumes untouched when a build that understands it runs again. `arclet session abandon <id>` is the operator's way out.
3. **Writers:** a runtime may write a kind version only if `min_reader_release ≤ compatibility horizon`. In practice a new shape ships its reader in release N and is written only once every install's floor and every live runtime is at least N. This holds during probation too, so a candidate on probation never writes what its rollback target cannot read.
4. **Schema:** migrations are additive, and **every** constraint, trigger or default they add must accept every write a release at the horizon can issue. `NOT VALID` is not a substitute: it skips existing rows but still enforces new writes. Constraints that old writers could violate wait until the horizon has passed every such writer.
5. **Cleanup** (drop, rename, tightening constraints, `VALIDATE`) runs only when the compatibility horizon is past every release that used the old shape.

The gate test for this contract is **old binary → new binary migrates and writes → old binary resumes and writes (inserts and updates)** (S4).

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

**Managed-tier sandbox (`ExecEnv` = sandbox, mandatory under managed Stellarc; Linux only):**

- Identity (org, agent, session) comes from the authenticated execution context bound when the session was created — never from tool arguments.
- The `sql` and memory tools run in the gateway and connect with that agent's restricted role (P4), never with runtime or migration credentials.
- **Process boundary:** tools run under a **different UID** from the gateway (a per-install sandbox user, or a mapped UID in a user namespace), in a new **PID namespace** with its own `/proc` (the gateway's processes are invisible), with `no_new_privs`, and a seccomp filter denying `ptrace`, `process_vm_readv`/`process_vm_writev` and similar calls. Different UID plus a separate PID namespace means a tool cannot signal, trace, or read the memory or environment of the gateway.
- **Descriptors:** tools start with only stdin, stdout, stderr and an explicit allowlist; the gateway opens every other descriptor close-on-exec, and the launcher closes every descriptor above 2 that is not on the allowlist before `exec`.
- **Mounts:** a private mount namespace without `ARCLET_HOME` (sockets, keys, releases, backups, keeper state), without the Postgres socket directory and without the gateway control socket.
- **Environment and network:** environment reduced to an allowlist; egress per policy with no route to Postgres.
- **Fail closed:** if any of these cannot be established, the tool call fails. There is no fallback to the host. Managed execution is gated on negative tests (S6).

### P6. Self-modification and rollback

**Actors.** The `arclet.self_update` task (in the gateway) proposes; **`arclet-keeper`** decides and records. The keeper is a small separate binary, never rebuilt by self-update, updated only by an operator install. It owns its state file (`ARCLET_HOME/keeper/state.json`): release numbers, current and rollback-target releases, the update log, deadlines, failure counters and the quarantine list. Candidate builds never write keeper state. One keeper per install (exclusive `flock` on its state directory).

**Process ownership.** The keeper starts each gateway inside a boundary that survives the gateway's death:

- **Linux:** a dedicated cgroup v2 directory per gateway run (a delegated cgroup or a systemd scope). Tools the gateway starts are descendants and stay in it. The keeper stops a run by writing `cgroup.kill` and waiting until the cgroup is empty.
- **macOS:** no cgroups. The gateway records each tool's process group id and start time in its attempt row **before** `exec`; the keeper kills recorded groups only after confirming the start time matches (no PID-reuse kills). This is weaker than Linux; macOS is not a managed-tier platform.

**Update protocol v1** (frozen in the first release; later releases may only add optional fields):

1. **edit** — the agent changes the source checkout (`ARCLET_HOME/src`, a git clone) on a branch.
2. **build** — `go build` and `go test`. Then the **gate tests**, taken from the **current release's tree**, never from the candidate's, run against a scratch copy of the current schema: open and migrate; resume a recorded checkpoint of every core task kind; the compatibility test of P4; a minimal answer through the engine API. Changing the gate tests themselves requires human approval.
3. **request** — the task persists an `update_id` in its checkpoint, then asks the keeper (`update_id`, candidate sha). The keeper serializes updates per install: one at a time; another request gets `busy`. The keeper records the update as `pending` before touching any file. A repeated request with the same `update_id` returns the existing record.
4. **stage** — the keeper copies the binary to `ARCLET_HOME/releases/<sha>/` (content-addressed; repeating it is harmless), assigns the next release number and records `staged`.
5. **swap** — the keeper asks the running gateway to drain, with a deadline (default 60 s, unmeasured). Drain = stop admitting; commit a final stream checkpoint for running model calls; wait for running tools; commit every running attempt as `drained`; release leases; exit. **If the gateway has not exited by the deadline, or does not answer at all, the keeper kills the whole process boundary** (cgroup or recorded groups); attempts not committed as `drained` are then interrupted and follow the replay rules. If the boundary cannot be emptied, the keeper stops, records `aborted` and alerts; it never starts a second gateway beside a live one. Only after the boundary is empty does the keeper repoint `ARCLET_HOME/current` (atomic rename), record `probation`, and start the candidate.
6. **probation** — the candidate first checks that its own sha matches the keeper's `probation` record. It is accepted only after the keeper **itself** observes, for the probation period (default 10 min, unmeasured): the process alive; its keeper-socket probe answering; its runtime heartbeat row advancing; and a synthetic probe session completing a no-op turn through the engine. A candidate saying it is healthy is not enough. On acceptance the keeper, in one database transaction, records `accepted` and advances the install floor to the rollback target's release number (P4).
7. **rollback** — any crash, missed probe or failed probe turn during probation rolls back **once**: stop the candidate as in step 5, repoint to the rollback target, start it, record `rolled_back` with the reason, and quarantine the candidate (never retried automatically). If the rollback target also fails probation, the keeper stops and alerts; it does not flap. After acceptance, K crashes within window W (defaults 3 / 10 min, unmeasured) of the current release trigger the same single rollback; crashes outside W are ordinary restarts with backoff.
8. **report** — the `self_update` task waits on a signal for its own `update_id`. The keeper delivers it (and writes the outcome to the database) when the update reaches a terminal state: `accepted`, `rolled_back` or `aborted`. Whichever build is running, the task resumes, reads the outcome for its own `update_id` (not "the last update") and ends `accepted` or `failed_rolled_back` with the reason. On keeper start, every terminal outcome not yet delivered is delivered again (signals are idempotent). The task never retries a quarantined candidate.

`arclet rollback [sha]` asks the keeper to do steps 5–7 toward `sha` (default: the rollback target); it refuses a target below the install floor.

**Scope of the guarantee.** This protects against bad builds: crashes, hangs, failed probes, incompatible persisted shapes. In the trusted tiers (D5, D6) a same-user agent can still edit keeper files, the database or the secret key; arclet does not claim protection against that. The **hardened layout** (opt-in for standalone, required for managed Stellarc) installs the keeper, `releases/`, the gate tests, the keeper state and the secret key under a separate OS user the agent cannot write to.

**Go toolchain.** Self-modification needs `go`. `arclet init` installs a pinned toolchain under `ARCLET_HOME/toolchain` when none is present.

Q1 and Q3 must be answered before automatic swaps are enabled; until then a swap needs explicit human approval.

### P7. Managed Postgres (standalone)

- A pinned Postgres 18 + pgvector + pg_trgm build per OS/arch, published by NevrLabs with checksums. `arclet init` downloads and verifies it, runs `initdb` under `ARCLET_HOME/pg`, and the keeper starts it with `pg_ctl`.
- Small defaults (unmeasured): `shared_buffers` 32 MB, `max_connections` 20, Unix socket only. arclet's own role uses `peer` authentication; agent and plugin roles use passwords held in the secret store (P9).
- **No routine stale-state cleanup.** Postgres's own startup interlocks (`postmaster.pid`, attached-shared-memory check) decide whether it is safe to start. If Postgres refuses to start, the keeper fails closed and reports why; `arclet pg doctor` prints read-only diagnostics. The keeper never deletes `postmaster.pid`, never removes shared memory, and never kills a process by PID read from a file.
- **Backups.** Default RPO 24 h (unmeasured choice), retention 7 daily + 4 weekly.
  - Content: `pg_dumpall --globals-only` (roles, including password verifiers) + `pg_dump -Fc` of the database + a manifest (Postgres version, extension versions, required settings). Secret values are already encrypted in the database; the secret key is **not** in the backup (P9).
  - Atomic publish: written under a temporary name, checked with `pg_restore --list`, then renamed into place. A failed run leaves the previous good backup untouched and alerts.
  - Access: the backup directory is mode 0700 and its files 0600, owned by arclet's user (the keeper's user in the hardened layout).
  - Off-host: an optional destination (S3/R2 path) whose credentials live in the secret store; uploads are encrypted client-side with a backup key held in the secret store and exportable once to the operator (`arclet backup export-key`). Without an off-host destination, `arclet status` warns that backups share the disk.
  - Restore drill: `arclet pg restore --verify` restores the latest backup into a scratch cluster and checks roles, extensions and that secrets decrypt with the current key; monthly by default.
- **Major upgrade** (`arclet pg upgrade`, never automatic): drain every registered runtime and stop every plugin connection; verify the new bundle has every installed extension; take and verify a fresh backup; `pg_upgrade --check`, then `pg_upgrade` in copy (or clone) mode, never link mode; keep the old cluster and binaries until the operator confirms. If any step fails, the old cluster is started again unchanged. Rolling back after the new cluster has taken writes means restoring that backup and losing those writes; the command says so before it starts.

### P8. Front doors

- **TUI:** Bubble Tea, connects over a Unix socket (mode 0600) to the gateway.
- **ACP:** `coder/acp-go-sdk` (Apache-2.0). Stdio for editors; Unix socket for the Stellarc daemon's attach mode (P10).
- **Web UI:** `html/template` + HTMX + its SSE extension, assets embedded with `go:embed`.
  - **Always authenticated, loopback included.** `arclet web login` prints a one-time **code**, not a URL with a token. The user opens `/login` and submits the code in a form (`POST`). The code is valid for 5 minutes and is consumed atomically on first use; a second use fails. No `GET` request logs anyone in or changes state.
  - **Session cookie:** `HttpOnly`, `SameSite=Strict`, host-only (no `Domain` attribute), `Secure` whenever served over HTTPS; 12 h idle and 7 d absolute expiry; `arclet web logout --all` revokes every session. No credential ever appears in a URL, an SSE URL, a referrer or a log line.
  - **Host header allowlist** (`localhost`, `127.0.0.1`, `[::1]`, configured names) against DNS rebinding; **Origin check and CSRF token** on every state-changing request.
  - Every session operation and watch is authorized for the signed-in user.
  - **Remote access:** binding to a non-loopback address requires TLS. Behind a reverse proxy (`--behind-proxy <addr>`), the gateway listens only on loopback or a Unix socket, so the proxy is the only way in, and trusts `Forwarded`/`X-Forwarded-*` only from that configured address. OIDC is optional.
  - **Model and tool output is untrusted.** It is rendered through `html/template` escaping; markdown goes through an allowlist sanitizer that strips scripts, event handlers and every `hx-*` / `data-hx-*` attribute; transcript containers carry `hx-disable` so HTMX never processes content inside them.

### P9. Secrets and Hermes migration

**Secret store.**

- Secrets (provider keys, channel tokens, agent and plugin role passwords, MCP credentials, backup destination credentials) live in `arclet_core.secrets`, each value encrypted with XChaCha20-Poly1305 under the install's **secret key**.
- The key is a 32-byte file at `ARCLET_HOME/keys/secret.key` (mode 0600) or, when chosen at `arclet init` and available, the OS keychain (macOS Keychain, Linux Secret Service). In the hardened layout the key belongs to the keeper's user and the gateway receives it at start over the keeper socket; it is never written elsewhere.
- Configuration, tools and memory refer to secrets by **name**. The gateway resolves a name only at the moment of a call (model request, channel connection, database role login) and never puts the value into model context, transcript entries, logs or tool output. An `ExecEnv` receives a secret as an environment variable only when the tool's configuration names it explicitly.
- Backups contain ciphertext only; restoring needs the key. `arclet secrets export-key` prints it once for the operator to store off-host.
- In the trusted tiers a same-user agent can read the key file (D5); the store protects against leaks into transcripts, logs and backups, not against that agent. Under Stellarc, provider credentials stay in Stellarc Gateway custody and are not in the store.

**Hermes migration.** `arclet import hermes [--apply]`, dry run by default, reads `~/.hermes` without changing it, and is safe to rerun.

| Hermes | arclet |
|---|---|
| `skills/*/SKILL.md` | copied unchanged (same format) |
| `memories/MEMORY.md`, `USER.md`, `SOUL.md` | copied into the built-in memory plugin |
| `config.yaml` (models, providers, MCP servers, channels) | translated; anything untranslatable is listed |
| `cron/` | arclet schedules, **imported disabled** |
| `state.db` sessions and messages | imported as finished, searchable sessions (nothing to resume) |
| profiles | arclet agents or bots, keeping each profile's scope |

One secret policy for **every** imported field — `auth.json`, profile `.env` files, MCP `env`, headers and URLs, any config value that is or contains a key, token, password or credential-bearing URL:

- Output, diffs and error messages show the setting's **name and an opaque reference**, never the value.
- **Dry run executes nothing:** no MCP commands, no command-based secret sources, no schedules, no channel connections.
- On `--apply`, values go into the secret store; imported MCP servers, schedules and channels land **disabled** until enabled one by one or with `--activate`.
- **OAuth credentials are not copied.** Refresh tokens rotate, so two products sharing one would overwrite each other; the user signs in again in arclet.

### P10. Running under Stellarc

**Placement.** One arclet **install per Stellarc org** on a host (ADR 0015: one daemon per org). A host serving several orgs runs several installs, each with its own keeper, gateway, releases, sockets and secret key. No process runs two orgs' work.

**Attach contract** (new Stellarc daemon mode beside today's spawn-per-task; a Stellarc change, tracked there):

- The attach socket belongs to the install, mode 0660, group = that org's daemon group. The gateway checks the peer's uid (`SO_PEERCRED`) and a pairing token issued to that org's daemon; a token is valid only for its install.
- **Task → session:** arclet keeps `stellarc_task(task_id PRIMARY KEY, session_id, current_attempt)`. The daemon calls `attach(task_id, attempt, descriptor)`:
  - first call for a task: one transaction inserts the row and creates the session (`INSERT … ON CONFLICT DO NOTHING`, then lookup), so concurrent first calls and retries after a lost response return the same session;
  - later calls: allowed only if `attempt ≥ current_attempt`; `current_attempt` is raised to `attempt`, and the existing session is loaded (`session/load`), never recreated.
- **Attempt fence:** every daemon command (`prompt`, `cancel`, approval answers) carries `(task_id, attempt)` and is rejected unless `attempt = current_attempt`. A stale attempt cannot drive or cancel a session a newer attempt owns.
- Cancellation is per session (`session/cancel`). A daemon disconnect never stops the gateway or other sessions.
- Each session's workdir, MCP servers and credentials come from its task descriptor and reach only that session's `ExecEnv`.

**Transcript delivery:**

- Every committed entry has a stable id `(session_id, seq)` and an **outbox** row written in the same commit.
- arclet sends entries as ACP items carrying that id; the daemon acknowledges a cursor; on reconnect arclet resends from the last acknowledged cursor.
- Stellarc ingests idempotently on `(arclet_session_id, seq)` across reconnects and attempts. Today Stellarc dedupes on task/attempt/sequence, so this needs a Stellarc change (tracked there).
- **Authority:** Stellarc's log is the canonical user-facing record; arclet's committed state is authoritative for execution and resume. Executable state is never rebuilt from the log's text.

**Other:**

- Models go through the Stellarc Gateway; arclet holds no provider keys.
- Self-hosted Stellarc: arclet may share Stellarc's Postgres (own schemas). Managed Stellarc: sandboxed `ExecEnv` as in P5, hardened layout as in P6.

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

Spikes run on the MacBook (in a Linux VM for Linux-only cases), never Terminus. Front-door checks inside S1–S4 are minimal probes through the engine API; the production front-door gates belong to build steps 4–5.

| Spike | Pass conditions |
|---|---|
| **S1 engine** | **Recovery:** `kill -9` during a `safe` tool, an `unsafe` tool, model streaming, an approval wait — each resumes correctly (rerun / interrupted / retried / still waiting). **Effect succeeded, result commit lost** → `unsafe` returns interrupted, `safe` reruns with the same operation key. **Replay change:** a tool `unsafe` when it started and `safe` after an update → interrupted, not rerun; same for a changed tool version. **Lease:** a fence check after expiry fails; a commit that waits on the lease lock across the expiry instant is rejected after the wait; takeover vs. in-flight commit in both lock orders; late commit after takeover rejected; a delayed release from an old owner changes nothing; a held transaction is cut by `transaction_timeout`; self-fencing kills the old owner's tools. **Attempts:** a live, partitioned old owner and the same runtime reacquiring a new generation both get their running attempts closed and counted once. **Admission:** concurrent submissions with one `request_id` → one submission, both callers get it; same id with a different payload → conflict. **Signals:** early, duplicate and late signals; timeout racing a signal; an old approval cannot satisfy a new wait. **Crash limit:** 5 interrupted attempts → `faulted`, parent settled, handler not run again; a clean drain is not counted. **Streaming:** storage blocked mid-stream → backpressure cancels within 3 intervals; recovery run twice produces one aborted entry and one outbox row. NOTIFY wake latency recorded. |
| **S2 memory** | 1,000 idle sessions + 20 active streaming from a fake model: RSS at idle, all-loaded and after eviction, recorded. |
| **S3 managed Postgres** | Bundle with pgvector and pg_trgm starts; idle RSS recorded. `kill -9` of the postmaster with **surviving backends** → keeper refuses to start a second instance and reports. A live instance → second start refused. Two keepers → second refused by the lock. PID reuse after a crash causes no kill or cleanup. Backup → `pg_restore --list` → restore into a scratch cluster with roles and decryptable secrets. A failing backup run leaves the last good backup intact and alerts. Off-host upload is encrypted (object unreadable without the backup key). Backup files unreadable by another OS user. `pg upgrade` failing at `--check` and during `pg_upgrade` → old cluster starts unchanged. |
| **S4 self-update** | Build → swap → probation → accepted; the task ends `accepted` only after probation; sessions resumed. Broken candidates: crashes at start; reports healthy then hangs; passes probation then crashes K times within W — each rolls back exactly once, candidate quarantined, task ends `failed_rolled_back`. **Unresponsive gateway** at drain → killed at the deadline; **tool processes surviving a `kill -9` of the gateway** are killed by the keeper before the successor starts. Crash between stage and swap, between swap and probation, and during probation → no double swap; the task reports the outcome of its own `update_id`. **Old binary → new binary migrates and writes → old binary resumes, inserts and updates**; a session with a kind the old binary does not know is `blocked_incompatible`, not rewritten. A candidate on probation does not write shapes its rollback target cannot read. A release below the floor refuses to start; `rollback` below the floor is refused. Gate tests are taken from the current release even when the candidate edits its own copy. |
| **S5 web security** | Request with a foreign `Host` → refused. Cross-origin POST without CSRF token → refused. Login code reused → refused; expired → refused; `GET /login?code=…` does not log in. Spoofed `X-Forwarded-For` from a non-proxy address → ignored. Cookie attributes as specified. Model output containing `<script>`, `hx-post`, `hx-trigger` → rendered inert. SSE without a session → refused. No credential in any URL, SSE URL or log line. |
| **S6 managed sandbox** (Linux) | From inside a tool: cannot see gateway processes in `/proc`; cannot `ptrace`, signal, or read the memory or environment of the gateway; holds no descriptor beyond the allowlist; cannot reach the Postgres socket, the gateway control socket or `ARCLET_HOME`; cannot open a TCP connection to Postgres. If any isolation feature is unavailable, the tool call fails. |

## Build order

1. This ADR, reviewed.
2. S1 + S2 (engine on Postgres).
3. S3, S4 (with human-approved swaps until Q1/Q3 are answered); S5 alongside step 5; S6 before any managed-Stellarc use.
4. Core + TUI + one model provider + built-in memory + `SKILL.md` skills + secret store → usable by one person.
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

| Finding | Severity | Closure (r1; completed in r2 where round 2 found gaps) |
|---|---|---|
| R1-01 reversible ≠ replay-safe | BLOCKER | P2 *Tool calls and replay*; r2: stored + current policy and version (R2-05), process ownership (R2-04); S1 |
| R1-02 rollback compatibility | BLOCKER | P4 *Rollback window*, *Compatibility horizon*, *Compatibility contract*; r2: `NOT VALID` removed (R2-02), floor protocol (R2-03); S4 |
| R1-03 lease lifecycle and swap | MAJOR | P3; r2: `clock_timestamp()` after the lock, conditional release, timeouts, precise guarantee (R2-01); P6 step 5 forced kill (R2-04); S1, S4 |
| R1-04 keeper guarantees | MAJOR | P6 *Actors*, *Process ownership*, steps 2, 5–7, *Scope*; Q1/Q3/Q6 |
| R1-05 self_update protocol | MAJOR | P6 *Update protocol v1*; r2: per-`update_id` outcome signal after probation (R2-08); S4 |
| R1-06 stale-state cleanup | BLOCKER | P7 *No routine stale-state cleanup*; S3 — CLOSED in round 2 |
| R1-07 managed boundary | MAJOR | P4 *Roles*; P5 *Managed-tier sandbox*; r2: process boundary (R2-10); S6 |
| R1-08 web exposure | MAJOR | P8 *Web UI*; r2: login code, cookie, proxy (R2-11); S5 |
| R1-09 attach lifecycle | MAJOR | P10 *Placement*, *Attach contract*; r2 (R2-09) |
| R1-10 canonical transcript | MAJOR | P10 *Transcript delivery* — CLOSED in round 2 |
| R1-11 admission and signals | MAJOR | P2 *Admission*, *Sleeps and signals* — CLOSED in round 2 |
| R1-12 crash limit and streaming | MAJOR | P2 *Attempts*, *Model calls and streaming*; r2 (R2-06, R2-07); S1 |
| R1-13 backup and major upgrade | MAJOR | P7 *Backups*, *Major upgrade*; r2 (R2-12); S3 |
| R1-14 Hermes credentials | MAJOR | P9; r2: secret store defined (R2-12) |
| R1-15 factual overreach | MINOR | P2 intro; *Rejected alternatives* — CLOSED in round 2 |

### Round 2 — REJECT (delta review, gpt; input r1 sha256 `08bdd151…4b72`, commit `052f716`)

Report posted verbatim on PR #1. Closed: R1-06, R1-10, R1-11, R1-15. Partial: the rest, mapped to the R2 findings below.

| Finding | Severity | Closure in r2 |
|---|---|---|
| R2-01 `now()` is stale; expiry claim too strong | BLOCKER | P3 *Time*, *Acquire*, *Renew*, *Release*, *Commit fence*, *What this guarantees*, *Bounds*; S1 lease cases |
| R2-02 `NOT VALID` still enforces new writes | BLOCKER | P4 contract rule 4; S4 old binary inserts and updates |
| R2-03 floor has no protocol | MAJOR | P4 *Rollback window*, *Compatibility horizon*, rule 3; P6 step 6 (floor advanced at acceptance), `rollback` floor check; S4 |
| R2-04 recovery needs a cooperating gateway | MAJOR | P6 *Process ownership*, step 5 (deadline kill, empty boundary before start); P2 tool calls; S4 |
| R2-05 replay policy not persisted | MAJOR | P2 *Tool calls and replay* (stored + current + version); S1 |
| R2-06 attempt recovery misses live losers | MAJOR | P2 *Attempts* (generation-bound, reconciled at acquisition); S1 |
| R2-07 streaming publication gap and loss bound | MAJOR | P2 *Model calls and streaming* (target, backpressure, publishing, idempotent close); S1 |
| R2-08 report before outcome | MAJOR | P6 steps 3, 6, 8 (own `update_id`, terminal outcomes, redelivery, boot identity); S4 |
| R2-09 attach identity; host vs org singleton | MAJOR | *Terms*; P1; diagram; P10 *Placement*, *Attach contract* (task → session, attempt fence) |
| R2-10 managed process boundary | MAJOR | P5 *Managed-tier sandbox* (UID, PID namespace, seccomp, descriptors, fail closed); S6 |
| R2-11 login bootstrap contradiction | MAJOR | P8 *Web UI* (code via POST, cookie policy, proxy-only listener); S5 |
| R2-12 secret store and backup custody | MAJOR | P9 *Secret store*; P7 *Backups* (access, encryption, failure); S3 |

Round 3: delta review of the r2 closures pending.

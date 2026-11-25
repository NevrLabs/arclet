# ADR 0001: arclet core — a durable, self-modifying Go agent runtime on Postgres

- **Status:** **accepted** (2026-11-19) — proposed 2026-11-18; revision r8 approved by design review round 8 (see *Review*). Design-level acceptance only; the spikes S1–S7 still have to prove it.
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
| D12 | **Keeper is a small separate binary** (`arclet-keeper`). It is the only arclet process the OS service manager starts (systemd unit, launchd agent); it supervises the gateway and the managed Postgres. systemd/launchd alone cannot do probation, manifests or rollback. |
| D13 | **Updates are opt-in and human-approved.** Two kinds go through the same keeper swap: a **self-update** (a build the agent made from its own edited source) and a **release upgrade** (an official NevrLabs release). Self-modification is **off** by default per install. When on, the agent may edit, build and run the gate tests, but nothing is swapped until a person approves that exact candidate from the CLI, the web UI or the desktop UI. Release upgrades: arclet may check and notify; installing needs the same approval. v1 has no automatic swaps. Recovery to an already-approved release (rollback incident, `arclet rollback`) needs no new approval. |
| D14 | **Licence: FSL-1.1-ALv2** (Functional Source License 1.1, Apache-2.0 future licence), as Maple uses. Anyone may read, modify and self-host; nobody may offer it as a competing commercial product; each release becomes Apache-2.0 two years after publication. |
| D15 | **Postgres bundle hosting:** assets of each `NevrLabs/arclet` GitHub release, with checksums and a signature. Users who give `arclet init` an existing database URL never download it. |
| D16 | **Hardened layout is the default whenever the installer has root** (`sudo arclet init`, system packages). Without root, `arclet init` sets up the trusted layout, says so, and `sudo arclet harden` converts it later. Managed Stellarc is always hardened. |

Consequence of D5 + D6 stated once, used throughout: in the trusted tiers the agent runs as the same OS user as arclet, so it can reach anything arclet can (files, the Postgres socket, the keeper, the secret key). Guarantees below are therefore against **accidents and bugs** in those tiers, not against a hostile agent, unless the operator enables the hardened layout (P6) or the deployment is managed Stellarc.

## Terms

- **Install:** one `ARCLET_HOME` directory (default `~/.arclet`) with its own keeper, gateway, releases, sockets, secret key and configuration. A host may have several installs. Several installs, on one or many hosts, may share one Postgres.
- **Runtime:** one running gateway process of one install, registered in the database.
- **Release:** one built arclet binary, identified by its **digest** (sha256 of the executable bytes); the git sha it was built from is recorded as provenance only. Each release carries a **capability manifest** (P4): the record kind versions it reads and writes, the schema objects it depends on, and the schema rules its writes satisfy. Release order is never compared across installs; compatibility is decided only by manifests.
- **Kind version:** one persisted record shape, identified by `(kind, version, fingerprint)`, where the fingerprint is a hash of the shape's declared schema. Two self-modified builds that both call something `tool@3` but define it differently have different fingerprints and are different kind versions.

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

- A streaming model call commits **stream checkpoints** (accumulated text, tool-call deltas) to its attempt's live document whenever 4 KiB or 1 s of uncommitted data has accumulated, whichever comes first (defaults, unmeasured).
- **Read-stop thresholds:** when uncommitted stream data reaches **64 KiB** or **5 s** of age, the runtime **stops reading** the model's response stream (the provider connection backs up) until a checkpoint commits. One incoming chunk may overshoot the size threshold; chunks are read at most 64 KiB at a time, so the buffer never exceeds **128 KiB** (the only hard bound). If no checkpoint commits within 10 s of the runtime stopping reading, it cancels the model call; the attempt ends interrupted.
- **No retry storm:** a retry of an interrupted model call waits until a commit to the session has succeeded again, so retries do not pile up buffers while storage is blocked.
- **What can be lost:** the uncommitted buffer, at most 128 KiB. There is no age bound: cancelling the call stops reading but cannot commit the buffer while storage is blocked, so the buffered partial answer stays at risk until a commit succeeds (recovery then closes it as `aborted`). A retry asks the model again; it may produce a different answer, not the lost continuation.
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

- Each runtime registers itself (`arclet_core.runtime`: id, install, host, release digest, heartbeat) through P4 rule 1 admission.
- A session is owned by at most one runtime through a **lease** row `(session_id, runtime_id, generation, expires_at)`. `generation` only increases.
- **Time:** lease decisions use `clock_timestamp()` evaluated **after** the lease row is locked — never `now()` (which PostgreSQL fixes at transaction start) and never a runtime's clock. This takes **two statements**: lock the row, then evaluate the check. A single locking `SELECT … clock_timestamp() … FOR SHARE/UPDATE` does not guarantee a post-lock timestamp: PostgreSQL computes the select list before waiting for the row lock and does not re-evaluate it after a lock-only wait (found by spike S1, `docs/spikes/2026-11-19-s1-engine/`).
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
| `arclet_core` | runtimes, leases, sessions, entries, documents, tasks, attempts, intents, submissions, signals, schedules, outbox, secrets (encrypted), releases and their manifests, installs, compatibility registry | arclet only |
| `arclet_kb` | shared knowledge, embeddings (pgvector), full-text and trigram indexes | arclet; agents read |
| `agent_<id>` | that agent's own tables, memory, vectors | that agent's Postgres role |
| `mem_<plugin>` | a memory plugin's data (one schema per installed plugin) | that plugin's role |

**Roles.** Separate credentials for migration (owner), the runtime (DML on `arclet_core`), each agent and each memory plugin. Agent roles: `LOGIN NOINHERIT`, no `SUPERUSER`/`CREATEDB`/`CREATEROLE`, `USAGE, CREATE` on their own schema only, read on `arclet_kb`, `statement_timeout`, `temp_file_limit` and a connection limit. In the trusted tiers these roles keep agents from tripping over each other; the agent can still reach arclet's own role through the host (D5). Under managed Stellarc they are part of the wall (P5).

**Capability manifests.** Every release carries a manifest of kind versions `(kind, version, fingerprint)`, generated at build time from the code and stored with the release in `arclet_core.releases`. It has four sets:

- `reads` — record kind versions it can read;
- `writes` — record kind versions it writes;
- `depends` — schema objects (tables, columns, indexes, functions) its queries need to be present, whether it reads or writes them;
- `honors` — schema rules (constraints, triggers, defaults) every write it issues satisfies.

**Retained releases** = every live registered runtime's release, plus the `current`, `candidate` and `rollback_target` release of every install (below). These are all the builds that may run against the database without passing admission again.

**Compatibility registry** (database-wide, one row-locked record `arclet_core.compat`, shared by every install on the database):

- `required` — record kind versions that may exist in the database. Only grows, except by cleanup.
- `enforced` — schema rules in force.
- `retired` — kind versions and schema objects removed by cleanup. Only grows.

Every change below runs in one transaction holding `compat` `FOR UPDATE`, so admission, enabling and cleanup are serialized.

1. **Admission.** A gateway registers its runtime only if its manifest has `reads ⊇ required`, `honors ⊇ enforced`, and neither `writes` nor `depends` meets `retired`. Otherwise it refuses to start and reports what is missing. This is the only start gate: an old or divergent build, a new install, or a rejoining install is admitted exactly when it can safely run against the database **as it is now**. Release order and install-local numbering are never compared.
2. **Enabling a record kind version K** (before its first write): add K to `required`, only if every retained release reads K.
3. **Enabling a schema rule R** (a constraint, trigger or default that could reject a write): add R to `enforced`, then apply it, only if every retained release honors R. Being able to read data shaped by R is not enough; a release that reads it may still issue writes that break it. `NOT VALID` is not a substitute: it skips existing rows but still enforces new writes. Migrations otherwise only add objects, and an added object no retained release depends on harms nothing.
4. **Readers (defence in depth).** Rules 1–3 mean an admitted runtime should never meet a record it cannot read. If it does anyway (a manifest bug, an operator override, or a trusted agent writing rows directly with `psql`), it marks the whole session `blocked_incompatible` (no rewrites, no new submissions accepted — callers get a clear error) and reports it. The session resumes untouched when a build that understands it runs again. `arclet session abandon <id>` is the operator's way out.
5. **Cleanup** of a kind version or schema object O (drop, rename, `VALIDATE`): allowed only when no record of O remains and no retained release writes **or depends on** O. Then O moves to `retired`, in the same transaction, so admission refuses any later build that still needs it.

**Installs and the rollback window.** `arclet_core.installs` records, per install, `current`, `candidate` (only during probation) and `rollback_target` releases. The keeper may start only these, and each start still passes rule 1. Transitions (P6), each in one transaction with the update or incident record:

- **swap:** `candidate ← new release`;
- **acceptance:** `rollback_target ← current, current ← candidate, candidate ← none`;
- **failed probation:** `candidate ← none` (`current` was never replaced);
- **rollback incident** after acceptance: `current ← rollback_target, rollback_target ← none`, so a rollback never reaches back two releases.

With no rollback target, or one that rule 1 refuses, the keeper stops and alerts instead of rolling back. The keeper's state file mirrors this row and is reconciled from the database at keeper start.

The gate tests for this contract (S4): **old binary → new binary migrates and writes → old binary resumes and writes (inserts and updates)**; two installs with divergent builds; a new install of an old build after another install enabled a new kind version or ran cleanup; a rule that a retained release can read around but would break with its writes; cleanup of an object a retained release only reads.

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

**Actors.** The `arclet.self_update` task (in the gateway) proposes; **`arclet-keeper`** decides and records. The keeper is a small separate binary, never rebuilt by self-update, updated only by an operator install. It owns its state file (`ARCLET_HOME/keeper/state.json`): the install's current, candidate and rollback-target releases (mirroring `arclet_core.installs`, P4), the update log, deadlines, failure counters and the quarantine list. Candidate builds never write keeper state. One keeper per install (exclusive `flock` on its state directory).

**Process ownership.** The keeper starts each gateway inside a boundary that survives the gateway's death:

- **Linux:** a dedicated cgroup v2 directory per gateway run (a delegated cgroup or a systemd scope). Tools the gateway starts are descendants and stay in it. The keeper stops a run by writing `cgroup.kill` and waiting until the cgroup is empty. Emptiness is **proven**.
- **macOS:** no cgroups, so emptiness cannot be proven, and arclet says so:
  - Each tool runs as the leader of its own new process group, with a random 128-bit **run token** for that gateway run in its environment (`ARCLET_RUN_TOKEN`), which its children inherit. Before `exec`, the gateway commits the group id in the attempt row.
  - To stop a run, the keeper starts a short-lived helper as the gateway's OS user. It lists the processes in the recorded groups and kills only those it **positively identifies**: the process's environment (read with `sysctl(KERN_PROCARGS2)`) carries this run's token. A process in a recorded group without the token (for example a reused group id), or one whose environment cannot be read, is left alone and listed for the operator. Start times are never used to decide identity.
  - **Supported lifecycle restriction:** tool processes and their children stay in the process group they were started in and keep the token in their environment. A child that calls `setsid`/`setpgid` (for example a tool that starts a background daemon) or clears its environment leaves arclet's control; arclet does not track or kill it.
  - Consequence: after a **forced** stop on macOS (drain deadline, unresponsive or crashed gateway), the keeper starts nothing automatically. It puts the update or incident into the `needs_operator` state (P6 steps 5 and 8), lists any surviving or unidentified processes, and waits for the operator. Sessions still resume, but every tool attempt interrupted by that stop is treated as `unsafe` whatever it declared (no rerun). A clean drain on macOS continues the approved swap without operator action.
  - macOS is not a managed-tier platform.

**Update protocol v1** (frozen in the first release; later releases may only add optional fields):

1. **edit** — only when self-modification is on for the install (D13): the agent changes the source checkout (`ARCLET_HOME/src`, a git clone) on a branch. A release upgrade (D13) skips editing and compiling only: the official binary and its manifest, after their checksums and signature are verified, go through the step 2 gate tests like a self-built candidate.
2. **build** — `go build` and `go test`; the build also generates the candidate's capability manifest (P4). Then the **gate tests**, taken from the **current release's tree**, never from the candidate's, run against a scratch copy of the current schema: open and migrate; P4 rule 1 admission of the candidate against the real `compat` registry; resume a recorded checkpoint of every core task kind; the compatibility tests of P4; a minimal answer through the engine API. Changing the gate tests themselves requires human approval.
3. **request** — the task persists an `update_id` in its checkpoint, then asks the keeper (`update_id`, path of the candidate binary and manifest). The keeper serializes updates per install: one at a time; another request gets `busy`. Before anything else, the keeper copies the binary and manifest into its own `ARCLET_HOME/releases/<digest>/` (keeper-owned in the hardened layout), computes the executable digest and the manifest digest, and records the update as `pending` with that **candidate identity** `(digest, manifest digest, git sha)`. The identity never changes afterwards. A repeated request with the same `update_id` returns the existing record.
3a. **approval** (D13) — the keeper records `awaiting_approval` and shows the update (diff summary, gate-test results, manifest changes) in the CLI (`arclet update show|approve|reject <id>`), the web UI and the desktop UI (when one is attached, for example Stellarc's). An approval names the `update_id`, the executable digest and the manifest digest, must match the recorded candidate identity exactly, and is consumed once; anything else is refused. `reject`, or no answer within 7 days (default), ends the update with nothing swapped: `aborted`, or `failed` under step 8's precedence if `current` is not running at that moment. In the trusted tiers the approval is accident prevention: an agent running as the operator's user could run the CLI itself (same limit as P9 *Export*). In the hardened layout the keeper accepts an approval only from a peer whose kernel-verified uid is the keeper's user or root (`sudo arclet update approve`); the web and desktop UIs show the pending update and that command. A web or desktop approval in the hardened layout (for example a passkey checked by the keeper) is deferred until someone needs it.
4. **stage** — before draining anything, the keeper re-hashes the copied binary and manifest in `ARCLET_HOME/releases/<digest>/` and refuses (`aborted`, nothing swapped) if either no longer matches the approved identity. It stores the manifest in `arclet_core.releases` and records `staged`.
5. **swap** — the keeper asks the running gateway to drain, with a deadline (default 60 s, unmeasured). Drain = stop admitting; commit a final stream checkpoint for running model calls; wait for running tools; commit every running attempt as `drained`; release leases; exit. **If the gateway has not exited by the deadline, or does not answer at all, the keeper kills the whole process boundary** (cgroup, or recorded groups on macOS); attempts not committed as `drained` are then interrupted and follow the replay rules. On Linux, if the cgroup cannot be emptied, the keeper starts nothing (that would overlap a live process), records the outcome `failed` and alerts. On macOS a forced stop puts the update into `needs_operator` (see *Process ownership*). The keeper never starts a second gateway beside a live one. Only after the stop is complete does the keeper set `installs.candidate`, repoint `ARCLET_HOME/current` (atomic rename), record `probation`, and start the candidate.
6. **probation** — the candidate first checks that its own executable digest matches the keeper's `probation` record, then passes P4 rule 1 admission. It is accepted only after the keeper **itself** observes, for the probation period (default 10 min, unmeasured): the process alive; its keeper-socket probe answering; its runtime heartbeat row advancing; and a synthetic probe session completing a no-op turn through the engine. A candidate saying it is healthy is not enough. On acceptance the keeper, in one database transaction, records the update `accepted` and applies the P4 transition (`rollback_target ← current, current ← candidate, candidate ← none`).
7. **rollback during probation** — any crash, missed probe or failed probe turn during probation rolls back **once**: stop the candidate as in step 5, repoint to `current` (the release that ran before the swap; acceptance has not happened, so it is still `current`), set `candidate ← none`, quarantine the candidate (never retried automatically), start `current` and run the step 6 checks until its first probe turn completes. Only then is the update recorded `rolled_back`. If that release fails to start or probe, the keeper stops, records `failed` and alerts; it does not flap.
8. **report** — an update moves through keeper states (`pending`, `awaiting_approval`, `staged`, `probation`, and `needs_operator`, which can follow any forced stop on macOS) to exactly one **outcome**, immutable once recorded:
   - `accepted` — the candidate passed probation and is `current`;
   - `rolled_back` — the candidate failed probation and the previous release is running and has answered a probe;
   - `aborted` — the update was rejected, timed out awaiting approval, or was abandoned without the candidate becoming `current`, and `current` is running and has answered a probe;
   - `failed` — the keeper could not bring the install to a running, probed release: either no release came up, or a stop could not be completed safely (for example a cgroup that cannot be emptied, where the old gateway or its tools may still be alive). The keeper starts no successor, leaves any surviving processes untouched, and alerts.

   Precedence: whenever no running, probed release exists at the moment an outcome is recorded, the outcome is `failed`. `failed` does not promise that nothing is running.

   `needs_operator` is not an outcome; the task keeps waiting. Both operator commands mean "I have dealt with the listed processes":
   - `arclet keeper resume` continues from where the update stopped (the swap, or the probation rollback).
   - `arclet keeper abort` abandons it: `candidate ← none`; quarantine the candidate if it ever ran; repoint `ARCLET_HOME/current` to `current`; start `current` once and run the step 6 checks until its first probe turn → `aborted`, or `failed` if it does not come up. The `self_update` task waits on a signal for its own `update_id`; the keeper delivers it, after writing the outcome to the database. Whichever build is running, the task resumes, reads the outcome for its own `update_id` (not "the last update") and ends with that outcome and its reason. On keeper start, every outcome not yet delivered is delivered again (signals are idempotent). The task never retries a quarantined candidate.

**Rollback after acceptance** is a separate **incident**, not a change to an update's outcome. If the accepted current release crashes K times within window W (defaults 3 / 10 min, unmeasured), the keeper:

1. stops it as in step 5 (on macOS a forced stop puts the incident into `needs_operator` first);
2. checks that `rollback_target` exists and passes P4 rule 1; if not, it stops, records the incident `failed` and alerts;
3. in one transaction applies `current ← rollback_target, rollback_target ← none` (P4) and quarantines the failed release;
4. repoints `ARCLET_HOME/current`, starts the release and runs the step 6 checks until its first probe turn completes;
5. records the incident `rolled_back` (failed release, reason, time), or `failed` if the release did not come up, and notifies every session's watchers and the operator.

An incident in `needs_operator`: `arclet keeper resume` continues with steps 2–5; `arclet keeper abort` records the incident `aborted`, starts nothing (in particular not the release that just failed), and leaves the keeper stopped and alerting. Neither changes the outcome of the update that accepted the failed release.

Crashes outside W are ordinary restarts with backoff.

`arclet rollback [digest]` asks the keeper for the same incident procedure toward `digest` (default: `rollback_target`). It refuses any `digest` that is not the install's `rollback_target` or that fails P4 rule 1.

**Scope of the guarantee.** This protects against bad builds: crashes, hangs, failed probes, incompatible persisted shapes. In the trusted tiers (D5, D6) a same-user agent can still edit keeper files, the database or the secret key; arclet does not claim protection against that. The **hardened layout** (default for standalone when installed with root, D16; required for managed Stellarc) installs the keeper, `releases/`, the gate tests, the keeper state and the secret key under a separate OS user the agent cannot write to.

**Go toolchain.** Self-modification needs `go`. `arclet init` installs a pinned toolchain under `ARCLET_HOME/toolchain` when none is present.

Every **activation of a new candidate** needs the approval of step 3a (D13). After approval the keeper carries the swap through on its own; recovery to an already-approved release (probation rollback, rollback incident, `arclet rollback`) needs no new approval. Unattended approval or installation is out of scope for v1.

### P7. Managed Postgres (standalone)

- A pinned Postgres 18 + pgvector + pg_trgm build per OS/arch, published by NevrLabs with checksums and a signature (D15). Base: the prebuilt `theseus-rs/postgresql-binaries` archives (PostgreSQL licence; `pg_trgm` is a bundled contrib module), plus pgvector compiled against the same archive in our CI. Only used when the user does not give an existing database URL. `arclet init` downloads and verifies it, runs `initdb` under `ARCLET_HOME/pg`, and the keeper starts it with `pg_ctl`.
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
  - **Remote access:** binding to a non-loopback address requires TLS. Behind a reverse proxy (`--behind-proxy`), the web UI listens **only on a Unix socket** and on no TCP port. The socket is owned by arclet's user with mode 0660 and group = a **dedicated group whose only member is the proxy's OS user** (`arclet init` creates it), so exactly arclet's user and the proxy's user can connect. Requests are trusted only over that socket.
    - The proxy must terminate HTTPS and **replace** any client-supplied `Forwarded`/`X-Forwarded-*` headers with exactly one `Forwarded` header of its own.
    - The gateway reads only `Forwarded`, requires exactly one `proto=https` and one `host` value, checks the host against the allowlist, and rejects the request (400) if the header is missing, repeated, malformed or contradictory. It sets `Secure` cookies.
    - A configurable shared header token between proxy and gateway is optional defence in depth. OIDC is optional.
  - **Model and tool output is untrusted.** It is rendered through `html/template` escaping; markdown goes through an allowlist sanitizer that strips scripts, event handlers and every `hx-*` / `data-hx-*` attribute; transcript containers carry `hx-disable` so HTMX never processes content inside them.

### P9. Secrets and Hermes migration

**Secret store.**

- Secrets (provider keys, channel tokens, agent and plugin role passwords, MCP credentials, backup destination credentials) live in `arclet_core.secrets`, each value encrypted with XChaCha20-Poly1305 under the install's **secret key**.
- The key is a 32-byte file at `ARCLET_HOME/keys/secret.key` (mode 0600) or, when chosen at `arclet init` and available, the OS keychain (macOS Keychain, Linux Secret Service).
- **Hardened key handoff.** In the hardened layout the key belongs to the keeper's user and is never on the gateway's filesystem. The keeper hands it only to a gateway **it started**, of the same install: at start the keeper passes the gateway a one-time handoff nonce on an inherited pipe; the gateway presents it over the keeper socket; the keeper gets the peer's uid and pid **from the kernel** (Linux `SO_PEERCRED`; macOS `LOCAL_PEERCRED` for the uid and `LOCAL_PEERPID` for the pid), checks them against the process it started in this run, consumes the nonce, and sends the key. If the kernel cannot supply the peer's identity, the handoff fails closed. Any other caller, a replayed nonce or a second request in the same run is refused and logged.
- **Export** (`arclet secrets export-key`, `arclet backup export-key`) is a keeper operation, not a gateway one, and is logged. In the hardened layout it requires the keeper's OS user (via `sudo`) and an interactive confirmation, so an agent running as the gateway's user cannot export the key. In the trusted tiers the agent runs as the operator's user, so the confirmation only prevents accidents; it is not proof that a human asked (and that agent can read the key file anyway, see below).
- **Resolution scope.** A secret has a name and a scope: install-wide, or bound to specific agents. Configuration, tools and memory refer to secrets by **name**. The gateway resolves a name only at the moment of a call (model request, channel connection, database role login), only from the install's own store, and only if the session's agent is in the secret's scope; the session's authenticated execution context decides that, never a tool argument. It never puts the value into model context, transcript entries, logs or tool output. An `ExecEnv` receives a secret as an environment variable only when the tool's configuration names it explicitly and the same scope check passes.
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

- The attach socket belongs to the install, mode 0660, group = that org's daemon group. The gateway gets the peer's uid from the kernel (as in P9) and checks it, plus a pairing token issued to that org's daemon; a token is valid only for its install.
- **Task → session:** arclet keeps `stellarc_task(task_id PRIMARY KEY, session_id, current_attempt)`. The daemon calls `attach(task_id, attempt, descriptor)`:
  - first call for a task: one transaction inserts the row and creates the session (`INSERT … ON CONFLICT DO NOTHING`, then lookup), so concurrent first calls and retries after a lost response return the same session;
  - later calls: allowed only if `attempt ≥ current_attempt`; `current_attempt` is raised to `attempt`, and the existing session is loaded (`session/load`), never recreated.
- **Attempt fence:** every daemon command (`prompt`, `cancel`, approval answers) carries `(task_id, attempt)`. The gateway handles it in one transaction that locks the `stellarc_task` row `FOR SHARE`, checks `attempt = current_attempt`, and applies the command's effect (admission, cancel request, signal) before committing; raising `current_attempt` takes `FOR UPDATE` on the same row. So a command is either applied entirely before a newer attempt is admitted, or rejected. A stale attempt cannot drive or cancel a session a newer attempt owns.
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
| **S1 engine** | **Recovery:** `kill -9` during a `safe` tool, an `unsafe` tool, model streaming, an approval wait — each resumes correctly (rerun / interrupted / retried / still waiting). **Effect succeeded, result commit lost** → `unsafe` returns interrupted, `safe` reruns with the same operation key. **Replay change:** a tool `unsafe` when it started and `safe` after an update → interrupted, not rerun; a tool version change with no declared compatibility → interrupted; a version change that declares compatibility with the stored version, `safe` both times → reruns with the same operation key. **Lease:** a fence check after expiry fails; a commit that waits on the lease lock across the expiry instant is rejected after the wait; takeover vs. in-flight commit in both lock orders; late commit after takeover rejected; a delayed release from an old owner changes nothing; a held transaction is cut by `transaction_timeout`; self-fencing kills the old owner's tools. **Attempts:** a live, partitioned old owner and the same runtime reacquiring a new generation both get their running attempts closed and counted once. **Admission:** concurrent submissions with one `request_id` → one submission, both callers get it; same id with a different payload → conflict. **Signals:** early, duplicate and late signals; timeout racing a signal; an old approval cannot satisfy a new wait. **Crash limit:** 5 interrupted attempts → `faulted`, parent settled, handler not run again; a clean drain is not counted. **Streaming:** storage blocked mid-stream → uncommitted buffer never exceeds 128 KiB, reading stops at 64 KiB or at 5 s of age (threshold), the call is cancelled 10 s after reading stopped (deadline, measured separately from the threshold), and no retry starts until a commit succeeds; recovery run twice produces one aborted entry and one outbox row. NOTIFY wake latency recorded. |
| **S2 memory** | 1,000 idle sessions + 20 active streaming from a fake model: RSS at idle, all-loaded and after eviction, recorded. |
| **S3 managed Postgres** | Bundle with pgvector and pg_trgm starts; idle RSS recorded. `kill -9` of the postmaster with **surviving backends** → keeper refuses to start a second instance and reports. A live instance → second start refused. Two keepers → second refused by the lock. PID reuse after a crash causes no kill or cleanup. Backup → `pg_restore --list` → restore into a scratch cluster with roles and decryptable secrets. A failing backup run leaves the last good backup intact and alerts. Off-host upload is encrypted (object unreadable without the backup key). Backup files unreadable by another OS user. `pg upgrade` failing at `--check` and during `pg_upgrade` → old cluster starts unchanged. |
| **S4 self-update** | **Happy path:** build → swap → probation → accepted; the task ends `accepted` only after probation; sessions resumed. **Failed probation** (Linux, or a clean drain on macOS): candidate crashes at start; reports healthy then hangs → each rolls back once to the previous `current`, which answers a probe before the task ends `rolled_back`; candidate quarantined. The previous release also failing → outcome `failed`, keeper stopped. **After acceptance:** the accepted release crashes K times within W → incident: `current ← rollback_target`, repointed, started and probed, incident `rolled_back`; the finished task's `accepted` outcome unchanged; a second incident with no rollback target → incident `failed`, keeper stops and alerts. **Unresponsive gateway** at drain → killed at the deadline. **Linux:** tool processes surviving a `kill -9` of the gateway are killed by the keeper (`cgroup.kill`) before the successor starts; a cgroup that cannot be emptied → no successor started, surviving processes left alone, outcome `failed`. **macOS:** a tool whose group leader exited while a background child remains → the child is killed; a recorded group id reused by an unrelated process → that process is not killed and is listed; a child that called `setsid` → not killed (documented restriction); a forced stop → `needs_operator`, nothing started, interrupted tool attempts treated as `unsafe`; update in `needs_operator`: `keeper resume` → the task receives `accepted` or `rolled_back`; `keeper abort` → candidate cleared, `current` started and probed, task receives `aborted` (or `failed` if `current` does not come up); incident in `needs_operator`: `keeper resume` → incident `rolled_back`; `keeper abort` → incident `aborted`, nothing started, the earlier `accepted` outcome unchanged; keeper restarted mid-stop → state reconciled, nothing started twice. **Crash points:** between stage and swap, between swap and probation, during probation, and during outcome delivery → no double swap; the task reports the outcome of its own `update_id` exactly once. **Compatibility:** old binary → new binary migrates and writes → old binary resumes, inserts and updates; two installs on one database with divergent self-built releases → a release that cannot read a kind version another enabled is refused at admission; a new install of an old build after another install enabled a kind version or ran cleanup → refused; a candidate on probation cannot enable a kind version its install's `current` cannot read; a constraint that a retained release reads around but would violate with its writes (e.g. `NOT NULL` on a column it still inserts `NULL` into) → refused; cleanup of a column a retained release only reads → refused, and after cleanup a build that depends on the column is refused at admission; `rollback` to anything but `rollback_target`, or to a target that fails admission → refused. Gate tests are taken from the current release even when the candidate edits its own copy. **Approval (D13):** self-modification off → no candidate is built; a candidate is never staged before approval; an approval naming another digest or manifest digest, or replayed → refused; the copied executable changed after approval while git sha and manifest stay the same → staging refuses, nothing drained; reject or the 7-day timeout → `aborted`, nothing swapped, or `failed` if `current` went down during the wait; a **release upgrade** with a bad signature → refused before the gate tests; a signed release failing a gate test → never offered for approval; a signed release passing them → same approval, swap and probation path; hardened layout → approval from the gateway's user refused, from `sudo` accepted; rollback to an approved release needs no new approval. |
| **S5 web security** | Request with a foreign `Host` → refused. Cross-origin POST without CSRF token → refused. Login code reused → refused; expired → refused; `GET /login?code=…` does not log in. Behind a proxy: no TCP listener exists; a local process running as neither arclet's user nor the proxy's user cannot connect to the web socket; a client-supplied `Forwarded` header is replaced by the proxy; a missing, repeated or contradictory `Forwarded` reaching the gateway → 400; a request through the proxy over HTTPS gets a `Secure` cookie. Cookie attributes as specified. Model output containing `<script>`, `hx-post`, `hx-trigger` → rendered inert. SSE without a session → refused. No credential in any URL, SSE URL or log line. |
| **S6 managed sandbox** (Linux) | From inside a tool: cannot see gateway processes in `/proc`; cannot `ptrace`, signal, or read the memory or environment of the gateway; holds no descriptor beyond the allowlist; cannot reach the Postgres socket, the gateway control socket or `ARCLET_HOME`; cannot open a TCP connection to Postgres. If any isolation feature is unavailable, the tool call fails. |
| **S7 secrets and attach** | **Secrets** (on Linux and macOS): in the hardened layout, a process other than the keeper-started gateway asking the keeper for the key → refused; a replayed handoff nonce → refused; a second key request in one run → refused; `export-key` from the gateway's user (hardened layout) → refused; a session whose agent is outside a secret's scope cannot resolve it; another install's secret name never resolves. **Attach:** two simultaneous first `attach` calls for one task → one session; a retry after a lost creation response → the same session; concurrent `attach` with attempts 2 and 3 → `current_attempt` = 3; `prompt`, `cancel` and an approval answer from attempt 2 after attempt 3 is admitted → rejected, with no effect; a pairing token from another install → refused. |

## Build order

1. This ADR, reviewed.
2. S1 + S2 (engine on Postgres).
3. S3, S4 (every new candidate approved; recovery to an approved release unattended, D13); S5 alongside step 5; S6 before any managed-Stellarc use; S7 secrets part with step 4, attach part with step 7.
4. Core + TUI + one model provider + built-in memory + `SKILL.md` skills + secret store → usable by one person.
5. Web UI, ACP.
6. `arclet import hermes`.
7. Stellarc attach mode and idempotent transcript ingestion (with the Stellarc daemon changes), accepted by S7.
8. Learning loop: memory distillation and skill extraction.

## Open questions

- **Q5. NevrLabs memory system** (relationships and more): separate ADR, after the built-in memory ships.
- Q1–Q4 and Q6 were answered by the operator on 2026-11-19 and are recorded as D12–D16.

## Review

### Round 1 — REJECT (independent read-only review, gpt; input r0 sha256 `b883a3cc…07cd`, commit `35d32a6`)

Report posted verbatim on PR #1. The reviewer confirmed that the r0 post-takeover fence is correct under READ COMMITTED, and verified the pi-durable, acp-go-sdk, rivet#5996, Golem and Stellarc-runner claims.

| Finding | Severity | Closure (r1; completed in r2 where round 2 found gaps) |
|---|---|---|
| R1-01 reversible ≠ replay-safe | BLOCKER | P2 *Tool calls and replay*; r2: stored + current policy and version (R2-05), process ownership (R2-04); S1 |
| R1-02 rollback compatibility | BLOCKER | P4 *Rollback window*, *Compatibility horizon*, *Compatibility contract*; r2: `NOT VALID` removed (R2-02), floor protocol (R2-03); S4. r3: floor and horizon replaced by manifests + `compat` registry (R3-01/02) |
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
| R2-03 floor has no protocol | MAJOR | P4 *Rollback window*, *Compatibility horizon*, rule 3; P6 step 6 (floor advanced at acceptance), `rollback` floor check; S4. r3: replaced by the `compat` registry and explicit install transitions (R3-01/02) |
| R2-04 recovery needs a cooperating gateway | MAJOR | P6 *Process ownership*, step 5 (deadline kill, empty boundary before start); P2 tool calls; S4 |
| R2-05 replay policy not persisted | MAJOR | P2 *Tool calls and replay* (stored + current + version); S1 |
| R2-06 attempt recovery misses live losers | MAJOR | P2 *Attempts* (generation-bound, reconciled at acquisition); S1 |
| R2-07 streaming publication gap and loss bound | MAJOR | P2 *Model calls and streaming* (target, backpressure, publishing, idempotent close); S1 |
| R2-08 report before outcome | MAJOR | P6 steps 3, 6, 8 (own `update_id`, terminal outcomes, redelivery, boot identity); S4 |
| R2-09 attach identity; host vs org singleton | MAJOR | *Terms*; P1; diagram; P10 *Placement*, *Attach contract* (task → session, attempt fence) |
| R2-10 managed process boundary | MAJOR | P5 *Managed-tier sandbox* (UID, PID namespace, seccomp, descriptors, fail closed); S6 |
| R2-11 login bootstrap contradiction | MAJOR | P8 *Web UI* (code via POST, cookie policy, proxy-only listener); S5 |
| R2-12 secret store and backup custody | MAJOR | P9 *Secret store*; P7 *Backups* (access, encryption, failure); S3 |

### Round 3 — REJECT (delta review, gpt; input r2 sha256 `920784ae…275f`, commit `6365592`)

Report posted verbatim on PR #1. Closed: R2-01, R2-02, R2-06, R2-10, R1-07, R1-13 (no regression in earlier closures). The remaining partials map to the R3 findings below; r3 closes them.

| Finding | Severity | Closure in r3 |
|---|---|---|
| R3-01 install-local release numbers compared across installs | BLOCKER | *Terms* (release by sha, kind version with fingerprint, capability manifest); P4 *Capability manifests*, *Compatibility registry* rules 1–5 (release numbers removed); P3 runtime registration; P6 steps 2, 4, 6; S4 two installs with divergent builds |
| R3-02 horizon can decrease; target transitions unstated | MAJOR | P4 `compat` registry (`required`/`retired` only grow, serialized under one lock; admission refuses incompatible new or rejoining installs); P4 *Installs and the rollback window* (explicit transitions, no rollback target → stop and alert); P6 steps 5–7, rollback incident; S4 new install after enable/cleanup, second incident |
| R3-03 macOS groups cannot prove emptiness | MAJOR | P6 *Process ownership* macOS (own group per tool, kill by group id + start time, supported lifecycle restriction, forced stop → `needs_operator`, interrupted tools treated `unsafe`); P6 step 5; S4 macOS cases |
| R3-04 accepted vs later rollback; `aborted` mislabelled | MAJOR | P6 step 8 (immutable outcomes `accepted` / `rolled_back` / `aborted`, reported as-is); *Rollback after acceptance* as a separate `rollback_incident`; S4 |
| R3-05 key handoff, export and resolution authorization | MAJOR | P9 *Hardened key handoff*, *Export*, *Resolution scope*; S7 secrets |
| R3-06 loopback is not proxy-only | MAJOR | P8 *Remote access* (Unix socket only, proxy group, HTTPS at the proxy, forwarded scheme/host); S5 proxy cases |
| R3-07 attach has no acceptance coverage | MINOR | P10 *Attempt fence* (serialized with attempt advancement); S7 attach; build order steps 3 and 7 |
| R3-08 "three intervals" not executable | MINOR | P2 *Model calls and streaming* (4 KiB / 1 s checkpoints, 64 KiB / 5 s caps, 128 KiB ceiling, 10 s cancel, no retry while blocked); S1 streaming |
| R3-09 S1 contradicts the version-compatibility exception | MINOR | S1 *Replay change* (undeclared vs declared-compatible version cases) |

Round 4: see below.

### Round 4 — REJECT (delta review, gpt; input r3 sha256 `fb8f68e3…2dbf2d9`, commit `63700b5`)

Report posted verbatim on PR #1. Closed: R3-07, R3-09, R2-05, R2-09, R1-09. Every remaining partial maps to an R4 finding below; r4 closes them.

| Finding | Severity | Closure in r4 |
|---|---|---|
| R4-01 reading a rule ≠ honoring it | MAJOR | P4 manifest `honors`, registry `enforced`, rule 3 (every retained release must honor a new rule); one defined set of *retained releases* used by rules 2, 3, 5; S4 `NOT NULL` case |
| R4-02 cleanup ignores read dependencies | MAJOR | P4 manifest `depends`; rule 5 checks writes **and** depends; rule 1 refuses builds depending on retired objects; S4 read-only dependency and post-cleanup admission |
| R4-03 macOS start-time predicate kills unrelated processes | MAJOR | P6 *Process ownership* macOS (per-run token in the environment, kill only positively identified processes, unidentified ones listed for the operator, start time never used); S4 reused group id and `setsid` cases |
| R4-04 operator-stop and incident lifecycle | MINOR | P6 step 7 (`rolled_back` only after the predecessor answers a probe, else `failed`); step 8 (keeper states vs four immutable outcomes, `needs_operator` resolved by `keeper resume`/`abort`); incident steps 1–5 (check, swap pointers, repoint, start, probe, record); S4 aligned, macOS qualified |
| R4-05 5 s is not an age bound | MINOR | P2 streaming (5 s read-stop threshold, 10 s deadline, retry may differ; age claim removed in r5, R5-03); S1 |
| R4-06 socket permission and `Forwarded` trust | MINOR | P8 *Remote access* (owner + dedicated proxy-only group; proxy replaces forwarding headers; one canonical value or 400); S5 |
| R4-07 Linux-only peer identity | MINOR | P9 handoff (kernel-authenticated uid/pid: `SO_PEERCRED`, `LOCAL_PEERCRED` + `LOCAL_PEERPID`; fail closed); P10 refers to it; S7 on both platforms |
| R4-08 export guarantee exceeds the trusted tier | MINOR | P9 *Export* (enforceable only in the hardened layout; trusted-tier confirmation is accident prevention); S7 scoped |

### Round 5 — APPROVE WITH FIXES (delta review, gpt; input r4 sha256 `a57fb44d…c01bf66`, commit `84f12b2`)

Report posted on PR #1. 20 closed, 9 partial, 0 open; every partial maps to R5-01..03, which r5 closes.

| Finding | Severity | Closure in r5 |
|---|---|---|
| R5-01 `aborted` restart rules contradictory | MINOR | P6 step 5 (unemptied cgroup → `failed`, nothing started); step 8 (`aborted` requires `current` running and probed; precedence: nothing running → `failed`; `keeper abort` clears and quarantines the candidate, repoints, starts and probes `current`); S4 |
| R5-02 incident `needs_operator` lacks command transitions | MINOR | P6 *Rollback after acceptance* (incident `resume` → steps 2–5; `abort` → incident `aborted`, nothing started, accepted update untouched); S4 incident branch |
| R5-03 loss-age bound not established | MINOR | P2 streaming (64 KiB / 5 s are read-stop thresholds; 128 KiB the only hard bound; no age bound, buffer at risk until a commit succeeds); S1 unchanged (threshold and deadline measured separately) |

### Round 6 — APPROVE WITH FIXES (confirmation, gpt; input r5 sha256 `981cd886…eac2e375`, commit `64b6bfa`)

R5-02 and R5-03 closed (and with them R4-05, R3-08, R2-07, R1-12). R5-01 partial through one finding, fixed by the author per the review's minimum fix; no further review round:

| Finding | Severity | Closure in r6 |
|---|---|---|
| R6-01 `failed` claimed no release is running, but an unemptied cgroup may hold the old gateway | MINOR | P6 step 8 (`failed` = no running, probed release, including an unsafe stop; no successor, survivors untouched; precedence kept, not a guarantee); S4 |

### Round 7 — APPROVE WITH FIXES (delta review of D12–D16, gpt; input r7 sha256 `b3cabcd3…f2a35a`, commit `8bb35b0`)

LICENSE.md confirmed identical to the upstream FSL-1.1-ALv2 template apart from the copyright line; D12, D15, D16 consistent; no live Q1–Q4/Q6 references.

| Finding | Severity | Closure in r8 |
|---|---|---|
| R7-01 release upgrades skipped the gate tests | MAJOR | P6 step 1 (official releases skip only edit/compile, then pass step 2 gates); S4 release-upgrade cases |
| R7-02 approval did not bind the executable bytes | MAJOR | *Terms* (release = executable digest; git sha is provenance); P6 step 3 (keeper copies and hashes before approval, immutable candidate identity); step 3a (approval binds digest + manifest digest, single use); step 4 (re-hash before draining); `arclet rollback [digest]`; S4 changed-bytes case |
| R7-03 recovery exemption omitted | MINOR | P6 approval summary (new-candidate activation vs recovery; no unattended approval); macOS wording; build order |
| R7-04 rejection outcome unconditional | MINOR | P6 step 3a (`aborted`, or `failed` under step 8 precedence); S4 |

### Round 8 — APPROVE (confirmation, gpt; input r8 sha256 `5b4720f9…7839cb3`, commit `8bfca20`)

R7-01..R7-04 closed; no new findings; no stale git-sha release identity in active text. ADR accepted.

# Hermes/Terminus to Arclet switchover and rollback runbook

**Paper only.** This document does not authorize a cutover, a flag change, a restart, an import into the live install, or access to secrets. The owner chooses the timing and executes or explicitly rejects every step. It is written against Arclet `v0.21.0` source on `origin/main` and the supervisor-supplied live posture: eternus runs v0.21.0 with `ARCLET_ACP_WRITE_REVIEW` unset/off, `ARCLET_SCHEDULE_TOOLS` unset/off, shell/`run_tests` off, a named model catalog whose provider is `aiproxy`, and user units `arclet-pg`, `arclet`, and `arclet-backup.timer`. That posture was not re-probed for this paper runbook.

Evidence interpretation: the inventory and parity map are static and explicitly say no live Hermes process/config/database/log probes were inspected (`docs/plans/terminus-parity-inventory.md:3`, `docs/plans/hermes-parity-map.md:7-10`). Their old Arclet-status columns are not treated as current truth. Current Arclet behavior below is grounded in `main` source, current design docs, backlog status, and spike receipts; all “rehearsed” labels still mean fixture/disposable evidence only.

The standing rule is unchanged: sensitive capabilities stay off by default and fail closed. `ARCLET_ACP_WRITE_REVIEW` is an operator attestation that the client renders the complete review, not a normal preference (`docs/install.md:120-134`); schedule tools register only for literal `ARCLET_SCHEDULE_TOOLS=1` (`cmd/arclet/main.go:835-867`, `internal/engine/schedule_tools.go:44-47`); shell is absent unless `ARCLET_SHELL=1` and then fails closed without a pinned workspace/sandbox (`cmd/arclet/shell.go:14-22`, `cmd/arclet/shell.go:39-41`, `internal/engine/shell.go:51-68`). Flipping any of these is an owner decision outside the default switch path.

## 1. Preconditions and go/no-go checklist

Do not start unless every row is checked or explicitly deferred by the owner. “Rehearsed” below means rehearsed only on the cited isolated/disposable evidence, never on the live Hermes or live Arclet installation.

| Gate | Required state | Evidence / command |
|---|---|---|
| Owner authorization | A written owner decision names the routes in scope, their order, the change window, and the rollback owner. Without it, stop. | The inventory is a decision aid, not approval (`docs/plans/terminus-parity-inventory.md:3`). |
| Backup custody | A fresh Arclet `pg_dump` pair exists, and `ARCLET_HOME/keys/secret.key` is separately backed up offline. | PostgreSQL holds conversations and the key decrypts provider secrets; both must be backed up separately (`docs/backup.md:3-5`, `docs/backup.md:60-63`). The shipped units use `backup.env` for the backup service, `gateway.env` for the gateway, and a daily persistent timer (`deploy/systemd/arclet-backup.service:6-9`, `deploy/systemd/arclet.service:6-13`, `deploy/systemd/arclet-backup.timer:5-7`). |
| Restore drill | **REHEARSED on scratch/disposable PostgreSQL only.** The full smoke passed “v4 readiness refusal and current-schema snapshot, key controls, corruption and scratch cleanup” and the terminal end-to-end control (`docs/spikes/2026-11-23-b6/messaging-dispatch-full.log:1104-1105`). The live backup/restore path is **NOT rehearsed on the live database**. | Before the real window, run a fresh backup and `arclet restore-drill` per `docs/backup.md:68-100`; expect exit 0 and a `snapshot ready` report only after cleanup. |
| Doctor/status | `arclet doctor` exits 0 and prints no `FAIL` lines; `OFF` lines for shell/`run_tests` are expected in the default posture. Doctor deliberately reports checks without printing DSN/key/token material (`cmd/arclet/doctor.go:3-7`, `cmd/arclet/doctor.go:39-60`). | `arclet status` prints counts only and a `schedules` row (`cmd/arclet/doctor.go:268-280`, `cmd/arclet/doctor.go:341-370`). |
| Linux/provider smoke | **REHEARSED for an older release:** eternus v0.1.0 installed, private PG18, 9router secret bound, real `pong` turn, restart/history replay, and zero plaintext key hits (`docs/spikes/2026-11-25-c7/eternus-golive.md:3-10`). | The exact v0.21.0 live `aiproxy` catalog path is owner-supplied posture, not independently rehearsed here. |
| Hermes/T3 control reversal recorded | The owner writes down the exact client/provider mapping and Hermes job/route disable/re-enable controls before the window. The repo does not ground live Terminus-specific commands; if those controls are unknown for a route, that route is no-go. | Static inventory only; no live config was inspected (`docs/plans/terminus-parity-inventory.md:3`). |
| One owner per external route | Hermes remains available for rollback, but both agents must never consume the same bot inbox, execute the same routine, or send the same pending reply (`docs/plans/terminus-parity-inventory.md:37`). | Owner verifies route ownership before and after each step. |
| T3/ACP gaps accepted | ACP text/reopen/stream/Stop have isolated evidence, but packaged Electron and the hosted route remain unverified (`docs/plans/backlog.md:27-29`; `docs/spikes/2026-11-21-t3/README.md:14,20,22`). | If the real desktop client is required, the answer is no-go until rehearsed there. |
| Stellarc gap accepted | Stellarc gateway qualification is still open (`docs/plans/model-selector-impl-review.md:38-40`; `docs/plans/model-picker-impl-review.md:37-40`). This is the supervisor brief's blocked item B-G9 (not the redaction gate G9). | No Stellarc-backed route is in the default switch. |
| Discord gap accepted | Messaging is proven only through the fake transport; a real route is operator-gated (`docs/plans/backlog.md:32`). The real B6 design needs a bot token, webhooks cannot read DMs, and the token remained a blocker (`docs/plans/delivery-checkpoint.md:2161-2164`, `docs/plans/delivery-checkpoint.md:2587-2588`). Real messaging egress also remains gated on the G14 decision (`docs/plans/redaction-design.md:140`). | If Discord is required, the answer is no-go. |
| Scheduler gaps accepted | One-shot CLI fire/add/list/pause/rm is rehearsed end-to-end; recurring firing is covered by DB tests, but no live recurring fire was awaited and no gateway kill-9 claim test was performed (`docs/spikes/2026-11-20-sched/README.md:43-62`). | Owner must classify T3-owned versus Hermes-owned jobs before moving anything (`docs/plans/terminus-parity-inventory.md:29`). |
| Sensitive capabilities | Default posture verified: no `ARCLET_ACP_WRITE_REVIEW`, no `ARCLET_SCHEDULE_TOOLS`, no shell/`run_tests` opt-in. | Any change is a separate owner decision, never a default step. |
| Web UI | Web is optional and never started by ordinary `arclet serve`; it requires explicit `ARCLET_WEB_UI=1 arclet web serve` (`docs/install.md:108-118`). | Web UI is off and not a cutover route. |

### Route ownership flow

```mermaid
flowchart LR
  subgraph H[Hermes / Terminus: current owner]
    HT3[T3/ACP threads]
    HTUI[CLI/TUI habits]
    HCron[ Hermes cron jobs ]
    HDisc[Discord/messaging: blocked target]
    HMem[MEMORY/USER/SOUL + skills]
    HHist[SQLite history]
  end
  subgraph A[Arclet: candidate owner]
    AT3[arclet acp over owner Unix socket]
    ATUI[arclet chat/tui/history]
    ACron[arclet schedule CLI; model schedule tools OFF]
    ADisc[no real Discord adapter; fake transport evidence only]
    AMem[standing memory + selected skills]
    AHist[PG native history + imported hermes-* history]
  end
  HT3 -. owner-approved new threads only .-> AT3
  HTUI -. operator use .-> ATUI
  HCron -. pause old, then recreate selected jobs .-> ACron
  HDisc -. NO SWITCH .-> ADisc
  HMem -. reviewed inert import, explicit activation .-> AMem
  HHist -. snapshot dry-run/apply .-> AHist
  AT3 -. rollback: new Hermes thread / old thread read-only .-> HT3
  ACron -. pause/remove Arclet job, reconcile fires, re-enable Hermes .-> HCron
```

## 2. Route table

Status meanings: **parity** = enough for the documented Arclet route; **partial** = usable but with named gaps; **missing** = no implementation; **blocked** = implementation or authorization gate prevents a switch. None of these statuses claims full Hermes feature parity.

| Route | Hermes/Terminus today (from inventory) | Arclet today | Status | Switch action | Verification | Rollback |
|---|---|---|---|---|---|---|
| T3/ACP threads | T3 uses Hermes ACP; contracts require stable identity, ordered replay, exact Stop, no duplicate admission (`docs/plans/terminus-parity-inventory.md:20-24`). | `arclet acp` is a stdio client of the owner-only gateway socket and does not start the gateway or open PostgreSQL itself (`docs/plans/acp-text-pilot.md:3`). It supports initialize/new/load/list/prompt/cancel within text bounds (`docs/plans/acp-text-pilot.md:7-19`). | **partial** | Owner points an isolated/new T3 `acpRegistry` provider at the installed `arclet acp`; start new threads. Do not assume an existing Hermes thread can be rebound (`docs/plans/terminus-parity-inventory.md:35`). | In T3: open, prompt, observe streaming, Stop once, reopen and continue. Then run `~/.local/bin/arclet sessions` and `~/.local/bin/arclet history SESSION`; expect the session ID and one `You:` prompt plus one terminal `Arclet:` reply in order, with no duplicate rows (`cmd/arclet/main.go:193-215`). | Restore the previous T3 provider mapping or start a replacement Hermes thread. Keep the Arclet thread read-only; do not resend unresolved prompts. Bounded target: 5 minutes, unmeasured. |
| Editor MCP / tool-review approvals | Hermes binds editor MCP and review authority to the session/connection (`docs/plans/hermes-parity-map.md:65`). | Arclet has MCP-over-ACP relay code: it connects only to the offered `t3-code` server, initializes/lists/calls tools, disconnects, and posts exact results with a per-turn editor token (`cmd/arclet/acp.go:2233-2265`, `cmd/arclet/acp.go:2342-2356`). File/memory write review Allow is offered only for a complete review and a bridge launched with literal `ARCLET_ACP_WRITE_REVIEW=1`; otherwise reject-only (`cmd/arclet/acp.go:1800-1818`, `cmd/arclet/acp.go:1880-1893`). Current live posture is off. | **partial / blocked by posture** | Default: no enablement. If the owner separately attests complete client rendering, rehearse one isolated write review before any production thread may use it. | Fixture evidence passed relay wire and text-only control (`docs/spikes/2026-11-22-b3/editor-relay-adapter-green.log:93-101`) and full-suite exit 0 (`docs/spikes/2026-11-22-b3/acp-editor-full.log:985-997`), but no packaged real-T3 write-review acceptance is cited. Treat production use as **NOT rehearsed**. | Do not launch future ACP bridges with the attestation; close the Arclet thread/process. Pending waits expire or are rejected. Committed workspace/memory effects are preserved and reconciled manually, not automatically reversed. Bounded target: 5 minutes, unmeasured. |
| CLI/TUI | Hermes CLI/TUI cover talk/leave/reopen (`docs/plans/hermes-parity-map.md:61-62`). | `arclet chat`, `tui`, `history`, exact cancel and session listing share the owner Unix socket (`cmd/arclet/main.go:70-177`). | **partial** | Use Arclet for a new terminal session after the doctor gate; keep Hermes terminal sessions unchanged. | Run `~/.local/bin/arclet tui SWITCHTEST`, send one prompt, leave, then `~/.local/bin/arclet history SWITCHTEST`; expect the prompt/reply readable without a second admission. PTY evidence covered picker, streaming, composer, Stop and lost ACK (`docs/spikes/2026-11-25-b4/tui-green-1.log:104-119`). | Resume using Hermes CLI/TUI. Arclet-only turns remain in the Arclet database/backups and do not appear in Hermes. Bounded target: 2 minutes, unmeasured. |
| Scheduler/cron | Hermes cron can run fresh sessions and deliver one-way/continuable results; ownership of T3 versus Hermes jobs must be classified (`docs/plans/terminus-parity-inventory.md:29-30`). | Durable one-shot/five-field cron prompts exist (`docs/plans/schedules.md:22-55`) with CLI add/list/pause/resume/rm (`docs/plans/schedules.md:70-80`). Model-visible schedule tools exist only behind `ARCLET_SCHEDULE_TOOLS=1` and stay off (`cmd/arclet/main.go:835-867`). No external delivery path is implemented. | **partial** | For each owner-approved Hermes job: pause/disable the Hermes job first, recreate the prompt in Arclet with `arclet schedule add`, and leave delivery-only or unclassified jobs on Hermes/T3. | `~/.local/bin/arclet schedule add -session S -name N -at RFC3339 PROMPT…` prints `added schedule ID` (`cmd/arclet/schedule.go:99-128`); `schedule list` shows the row; `arclet status` includes `schedules` (`cmd/arclet/doctor.go:356-368`). After fire, `arclet history S sched-ID-UNIX` shows exactly one occurrence (`docs/plans/schedules.md:72-80`). | `~/.local/bin/arclet schedule pause ID` or `schedule rm ID` (prints `schedule <ID> paused/removed`; `cmd/arclet/schedule.go:78-94`), reconcile already fired occurrences from history, then re-enable the exact Hermes job. Bounded target: 5 minutes plus manual reconciliation, unmeasured. |
| Messaging/Discord | **Superseded as to channel by [core-parity-rebaseline.md](core-parity-rebaseline.md) D1: the first channel is Microsoft Teams (outbound alerts first), email second; Discord stays on Hermes. The route row and Step 7 below describe the earlier Discord candidate and remain NO SWITCH.** Discord was a candidate operator alert/channel route; identity, sender auth, thread routing, dedupe and delivery outcome are required (`docs/plans/terminus-parity-inventory.md:14`, `docs/plans/terminus-parity-inventory.md:28`). | No real Discord adapter exists in `cmd/` or `internal/`; only the fake transport seam and offline receipt machine were proven. The fake cannot prove Discord wire behavior, permissions, visibility, rate limits, or recipient display (`docs/plans/messaging-design.md:39`, `docs/plans/messaging-design.md:91`). | **blocked / missing** | **Do not switch.** Keep Hermes owning every real Discord route. | No live verification exists. Treat absence of a real adapter and the Discord-token blocker as automatic no-go (`docs/plans/delivery-checkpoint.md:2161-2164`). | Not applicable because no Arclet route is activated. If anyone bypassed this runbook, disable Arclet intake before Hermes resume and reconcile possibly sent messages manually; never auto-resend (`docs/plans/terminus-parity-inventory.md:37`). |
| Memory and skills | Hermes has MEMORY/USER, SOUL and skill catalog/selection (`docs/plans/hermes-parity-map.md:102-105`). | Standing memory and per-session skill selection exist. Memory writes are opt-in/approval-gated; operator CLI list/show/rm is separate (`docs/plans/memory-design.md:13`, `docs/plans/memory-design.md:47-50`). One selected local skill can be pinned per session; no model catalog/load tool (`docs/plans/skill-catalog-design.md:17-26`). Definitions import is inert by design (`docs/plans/definitions-import-design.md:3-5`). `arclet memory adopt` is different: an explicit offline restore-only scope transfer that prints old/new scope digests (`cmd/arclet/main.go:720-725`); it is not candidate activation (`docs/plans/definitions-import-design.md:16`). | **partial** | Import reviewed definitions inertly; manually install selected skills; activate only reviewed memory candidates; set skills per session. | `arclet import definitions --from DIR` prints the exact dry-run summary shape (`cmd/arclet/import.go:111-118`); `arclet memory list` prints ID/kind/size rows (`cmd/arclet/main.go:693-695`); `arclet skill show SESSION` prints `skill:NAME`, `off`, or `inherit` (`cmd/arclet/skill.go:413-422`). | `arclet skill clear SESSION` or `skill inherit SESSION`; `arclet memory rm ID` for entries added after switch. Imported inactive candidates can simply remain unused. Hermes files are unchanged; Arclet-only memory is not reverse-exported. Bounded target: 10 minutes, unmeasured. |
| History and search | Hermes owns the live SQLite/WAL store; imports must use an operator-created consistent snapshot, not a copied live main DB (`docs/plans/hermes-import.md:11`). | `arclet import hermes` dry-runs by default and applies immutable historical rows; first import wins, reruns can add unseen IDs, and source credentials/tasks/channels/schedules do not migrate (`docs/plans/hermes-import.md:24-34`). Native/imported history is searchable with owner-only `arclet search`; the model recall tool is opt-in (`docs/plans/backlog.md:83-84`). | **partial** | Dry-run a snapshot, review counts/skips, apply once, rerun once for idempotence, then read selected `hermes-…` history. Do this before route cutover. | Expect `dry-run: …` without PostgreSQL access, then `snapshot: …` and `applied: N new sessions, M new messages` on apply (`cmd/arclet/import.go:41-46`, `cmd/arclet/import.go:60-65`). `arclet history hermes-…` shows `[hermes:N] Hermes role:` rows (`docs/plans/hermes-import.md:30-34`). | Keep Hermes as the authoritative old history. Arclet imported rows are a copy; rollback does not require deleting them. Arclet-native turns after switch are not exported to Hermes. Bounded target: 5 minutes to stop use; data reconciliation is manual. |
| Provider/model route | Hermes supports many providers; Arclet's v1 answer is one OpenAI-compatible wire behind the operator router (`docs/plans/hermes-parity-map.md:19-20`). The first-use acceptance likewise requires one configured real model plus restart/readback proof, not broad provider parity (`docs/plans/first-usable-agent.md:3-6`, `docs/plans/first-usable-agent.md:13-23`). | Named mode uses `ARCLET_MODELS` and is mutually exclusive with legacy endpoint/model/secret variables (`cmd/arclet/model.go:90-100`); the catalog file is owner-controlled and bounded (`cmd/arclet/model.go:102-143`). The live `aiproxy` catalog is posture input, not probed. | **partial** | No provider failover change is part of this runbook. Verify the existing catalog before route use; Stellarc remains out of scope. | `arclet doctor` provider line reports catalog counts/default without secrets (`cmd/arclet/doctor.go:159-178`). One real turn through the chosen session must complete before any route depends on it. | Stop sending Arclet traffic; Hermes keeps its existing provider configuration. Do not alter the shared router as part of rollback. Bounded target: 2 minutes, unmeasured. |
| Web UI | Hermes web use was unknown/deferred in the static map (`docs/plans/hermes-parity-map.md:66`). | Arclet web exists only as an explicit separate opt-in listener; ordinary `arclet serve` never starts it (`docs/install.md:108-118`). | **missing as a cutover route** | None; leave off. | Not applicable. | Not applicable. |
| Shell / run_tests / sensitive tool routes | Hermes has broad terminal/process capabilities (`docs/plans/hermes-parity-map.md:36-37`). | Arclet shell and `run_tests` fail closed unless separately configured; current posture is off. Shell requires explicit `ARCLET_SHELL=1`, workspace, sandbox config, and qualification (`internal/engine/shell.go:51-83`). | **blocked by default policy** | None in the switch. | `arclet doctor` should report these as off, not failing the doctor exit (`cmd/arclet/doctor.go:39-60`, `cmd/arclet/shell.go:34-41`). | Not applicable; never enabled. |

## 3. Switch order

Each step is independent. Stop at the first abort condition; do not “fix forward” into another route. Commands use the documented installed path `~/.local/bin/arclet`; substitute the real session, snapshot and schedule values. `systemd-run` is used only to supply the service environment without printing it, matching the documented upgrade pattern (`docs/install.md:186-202`). These are instructions for a future owner-approved window, not commands run for this document.

### Step 0 — final paper go/no-go and freeze (reversible)

- **Action:** Owner records route order, jobs/threads in scope, deferrals, and the exact old/new owner for each external route. Pause new intake on the route being moved; leave all other routes unchanged.
- **Verify:** Checklist above complete. First confirm the unit and env-file names this runbook assumes; the only repo-grounded eternus receipt used a hand-started gateway with `~/.config/arclet/eternus.env` (`docs/spikes/2026-11-25-c7/eternus-golive.md:10`), while the posture given for v0.21.0 is systemd user units (supervisor-supplied, not re-probed here):
  ```sh
  systemctl --user cat arclet.service arclet-backup.service   # confirm EnvironmentFile= paths and any ARCLET_HOME
  ```
  Substitute the real `EnvironmentFile=` paths for `gateway.env`/`backup.env` in every block below, and export the same `ARCLET_HOME` for plain-shell `arclet` commands, or they talk to the wrong home. Then run:
  ```sh
  systemd-run --user --wait --pipe --collect \
    --property="EnvironmentFile=$HOME/.config/arclet/gateway.env" \
    "$HOME/.local/bin/arclet" doctor
  ~/.local/bin/arclet status
  ```
  Expected: doctor exits 0 with no `FAIL` lines; status prints `runtime`, `sessions`, `tasks`, and `schedules` rows.
- **Abort:** unit/env-file names differ from this runbook and are not substituted, any doctor `FAIL`, missing backup/key copy, unclassified job ownership, required Discord/Stellarc/Electron dependency, or uncertainty about which route is active.
- **Rollback:** unpause/continue Hermes intake. Nothing has changed. Bounded target: 2 minutes, unmeasured.

### Step 1 — fresh backup and restore drill before any irreversible use (REHEARSED only on scratch)

- **Action:** Create a fresh backup, then drill that exact archive:
  ```sh
  systemctl --user is-active arclet-backup.service   # must not be "active"; wait for any timer run to finish
  systemd-run --user --wait --pipe --collect \
    --property="EnvironmentFile=$HOME/.config/arclet/backup.env" \
    --property="Environment=PATH=/usr/lib/postgresql/18/bin:/usr/local/bin:/usr/bin:/bin" \
    "$HOME/.local/bin/arclet" backup --out "$HOME/.local/share/arclet/backups" --keep 14
  backup_dir=$(ls -1d "$HOME"/.local/share/arclet/backups/arclet-* | sort | tail -1)
  dump=$(printf '%s\n' "$backup_dir"/*.dump)
  systemd-run --user --wait --pipe --collect \
    --property="EnvironmentFile=$HOME/.config/arclet/backup.env" \
    --property="Environment=PATH=/usr/lib/postgresql/18/bin:/usr/local/bin:/usr/bin:/bin" \
    "$HOME/.local/bin/arclet" restore-drill --from "$dump"
  ```
- **Verify:** backup exits 0 and publishes one `.dump` plus adjacent `.json`; restore drill exits 0 and reports the restored schema version and verified archive SHA-256 only after scratch cleanup, as documented (`docs/backup.md:68-100`).
- **Abort:** `pg_dump`/`pg_restore` not found or not version-matched to the server (the shipped unit pins the PG18 `PATH` because `pgBin()` is a plain `LookPath`: `deploy/systemd/arclet-backup.service:7`, `cmd/arclet/backup.go:187-199`), no verified pair, missing separate key copy, checksum/schema/key failure, or scratch cleanup failure.
- **Rollback:** none needed; the drill uses a scratch database and does not touch the live database (`docs/backup.md:70-89`). Bounded target: 15 minutes, unmeasured.

### Step 2 — history continuity import (REHEARSED on synthetic/disposable input; live import NOT rehearsed)

- **Action:** From an operator-created quiescent Hermes SQLite snapshot, first dry-run, then apply, then rerun the identical apply:
  ```sh
  systemd-run --user --wait --pipe --collect \
    --property="EnvironmentFile=$HOME/.config/arclet/gateway.env" \
    "$HOME/.local/bin/arclet" import hermes --from /path/to/hermes-snapshot.db
  systemd-run --user --wait --pipe --collect \
    --property="EnvironmentFile=$HOME/.config/arclet/gateway.env" \
    "$HOME/.local/bin/arclet" import hermes --from /path/to/hermes-snapshot.db --apply
  # Repeat the identical --apply once and compare the “applied” counts.
  ```
- **Verify:** dry-run starts `dry-run:` and never opens PostgreSQL; apply starts `snapshot:` and ends `applied: N new sessions, M new messages` (`cmd/arclet/import.go:41-46`, `cmd/arclet/import.go:60-65`). The identical rerun must not duplicate imported messages. Read one selected `hermes-…` session with `arclet history` and confirm ordered `[hermes:N]` rows. Fixture evidence covered apply/rerun/source unchanged/order/inert rows and exact continuation (`docs/spikes/2026-11-20-import/README.md:8-10`).
- **Abort:** snapshot has adjacent journal/WAL content, unexpected skip counts, duplicate/colliding destination IDs, sensitive transcript content not approved for import, or any provider/task/channel/schedule activation. The importer must leave those inactive or absent (`docs/plans/hermes-import.md:24-34`).
- **Rollback:** stop using Arclet history; Hermes source remains authoritative and untouched. The Arclet copy may remain unused. No deletion is required for rollback. Bounded target: 5 minutes, unmeasured.

### Step 3 — definitions, memory, and skills continuity (REHEARSED on synthetic/disposable input; live activation NOT rehearsed)

- **Action:** Prepare a reviewed definitions directory, dry-run it, apply it inertly, and manually install/select only owner-approved skills. Memory activation is not part of this default step:
  ```sh
  ~/.local/bin/arclet import definitions --from /path/to/definitions
  systemd-run --user --wait --pipe --collect \
    --property="EnvironmentFile=$HOME/.config/arclet/gateway.env" \
    "$HOME/.local/bin/arclet" import definitions --from /path/to/definitions --apply
  ~/.local/bin/arclet memory list
  ~/.local/bin/arclet skill list
  ~/.local/bin/arclet skill set SESSION SKILLNAME
  ~/.local/bin/arclet skill show SESSION
  ```
  `memory activate ID` is intentionally omitted here: it requires the standalone gateway stopped and is an owner decision, not a default step (`cmd/arclet/main.go:728-749`). `memory adopt` is also omitted: it is only for an explicit restore/scope transfer, not for importing or activating memory.
- **Verify:** definitions output uses the exact summary shape and `applied: N new, M existing` (`cmd/arclet/import.go:111-118`); applied provider/MCP/cron declarations stay disabled and nothing executes or connects (`docs/plans/definitions-import-design.md:43-44`). `skill show SESSION` prints `skill:SKILLNAME`; memory list shows only expected IDs. Isolated evidence passed inert apply, activation and manual-skill orders (`docs/spikes/2026-11-25-d2/d2-green-1.log:235-244`), standing-memory orders (`docs/spikes/2026-11-25-d3/memory-green-owner2.log:114-133`), and skill selection/recovery orders (`docs/spikes/2026-11-25-d3s/skill-green-owner1.log:115-133`).
- **Abort:** unreviewed Markdown, secret-like material, unexpected active provider/MCP/cron rows, catalog errors, or inability to read back a selection.
- **Rollback:** `arclet skill clear SESSION` (or `skill inherit SESSION`) and `arclet memory rm ID` for post-switch entries. Inactive candidates can remain dormant. Bounded target: 10 minutes, unmeasured.

### Step 4 — ACP/T3 thread route (REHEARSED in isolated CLI/browser fixtures; production desktop route NOT rehearsed)

- **Action:** Configure a disposable or owner-approved T3 provider entry for `~/.local/bin/arclet acp`, open a **new** thread, send a prompt, Stop one prompt, reopen the thread, and continue it. Do not rebind existing Hermes threads.
- **Verify:** in the client, each prompt/reply appears once, Stop produces no committed assistant reply, and continuation uses prior context. On the host, `arclet sessions` shows the session and `arclet history SESSION` shows exactly one entry per admitted prompt (the CLI shows only a recent 16-row window, `docs/plans/acp-text-pilot.md:17`; the check holds on a fresh or short session only). Isolated T3 CLI evidence passed reopen/continue with exactly two admissions (`docs/spikes/2026-11-21-t3/README.md:14`); browser evidence passed reopen, streaming-after-paragraph-boundary, Stop and continuation (`docs/spikes/2026-11-21-t3/README.md:20-22`). ACP fixture evidence covered replay order, unresolved recovery and no duplicate admission (`docs/spikes/2026-11-21-acpload/README.md:21-27`).
- **Editor/review check inside the same isolated thread:** if the client offers editor MCP, one read-only editor relay may be exercised. Do not enable `ARCLET_ACP_WRITE_REVIEW` in the default switch; with it off, a write/memory review must present no usable Allow path. Production write-review behavior remains not rehearsed.
- **Abort:** duplicate transcript items, a second admission after reconnect, Stop affecting another turn, missing recovery ID, editor authority crossing sessions/connections, an unexpected Allow path, or any need for packaged Electron/hosted behavior not yet proven.
- **Rollback:** restore the prior T3 provider entry or create a replacement Hermes thread. Do not delete or resend Arclet work. Bounded target: 5 minutes, unmeasured.

### Step 5 — terminal CLI/TUI route (REHEARSED in PTY/local fixtures; operator habit switch NOT rehearsed)

- **Action:** Start using `arclet chat`/`arclet tui` for new terminal work. For the isolated rehearsal, leave the client while one harmless test prompt is unresolved, then inspect that exact request instead of resubmitting it. Leave old Hermes terminal sessions available read-only.
- **Verify:** the unresolved test prompt is retrievable by exact `arclet history SESSION REQUEST`, then finishes at most once; do not resubmit unresolved work. Linux/runtime history replay was rehearsed for v0.1.0 (`docs/spikes/2026-11-25-c7/eternus-golive.md:6-10`), and TUI PTY evidence covers picker/streaming/Stop/lost-ack (`docs/spikes/2026-11-25-b4/tui-green-1.log:104-119`).
- **Abort:** lost exact request, duplicate admission, unreadable history, or provider/doctor failure.
- **Rollback:** use Hermes CLI/TUI. Arclet-only native history remains only in Arclet/backup. Bounded target: 2 minutes, unmeasured.

### Step 6 — scheduler route, one owner-approved job at a time (partially REHEARSED; live recurring cutover NOT rehearsed)

- **Action:** For one isolated non-production schedule:
  1. record the Hermes/T3 owner, prompt, timing, destination and delivery expectations;
  2. disable the Hermes job or confirm T3 owns it and leave it there;
  3. add a replacement Arclet one-shot first:
     ```sh
     at=$(date -u -d '+3 minutes' +%Y-%m-%dT%H:%M:%SZ)
     ~/.local/bin/arclet schedule add -session schedtest -name smoke \
       -at "$at" test prompt for isolated schedule
     ~/.local/bin/arclet schedule list -session schedtest
     ~/.local/bin/arclet status
     ```
  4. only after the one-shot is understood, consider a recurring job with `-cron` and `-tz`.
- **Verify:** add prints `added schedule <ID>`; list shows the row and state; status shows `schedules N enabled`. After the computed time has passed, exact history `arclet history schedtest sched-ID-UNIX` exists exactly once. Evidence: exactly-once, DST, catch-up/pause/delete and end-to-end one-shot lifecycle (`docs/spikes/2026-11-20-sched/README.md:27-46`).
- **Abort:** job ownership uncertain, required external delivery outcome, live recurrence required before rehearsal, a due occurrence with unknown outcome, or any duplicate fire.
- **Rollback:** `arclet schedule rm ID` (never leave it merely paused: a paused row is resumable and fires one coalesced catch-up on resume, `docs/plans/schedules.md:50-55`, `docs/plans/definitions-import-design.md:20`). Then check `arclet status` for `tasks ready|running`; an occurrence already admitted still executes after `rm`, so cancel any un-executed one with `arclet cancel SESSION sched-ID-UNIX` (`cmd/arclet/main.go:71`, `:182-183`). Inspect already fired occurrences, reconcile effects manually, and only then re-enable the original Hermes/T3 job. Never let both fire the same logical job (`docs/plans/terminus-parity-inventory.md:37`). Bounded target: 5 minutes plus reconciliation, unmeasured.

### Step 7 — Discord/messaging route (NO SWITCH)

- **Action:** none. Keep Hermes as owner.
- **Verify:** owner records that Discord is deferred because the real route needs a bot token and G14 remains open.
- **Abort:** any request to switch Discord makes the route no-go.
- **Rollback:** not applicable. Bounded target: immediate.

### Step 8 — post-switch review after each approved route

- **Action:** Run doctor/status and route-specific readback again; write down what was switched, what stayed on Hermes, and every unresolved/unknown outcome.
- **Verify:** no duplicate owners, no unresolved ready tasks without an exact recovery plan, no unexpected enabled schedules, and no sensitive capability enabled.
- **Abort:** any unknown outcome or missing receipt.
- **Rollback:** use the per-route rollback in section 4. Bounded target: 10 minutes, unmeasured.

## 4. Rollback plan and data handling

Rollback is route reversal, not time travel. Effects already committed by either agent remain committed.

1. **Stop Arclet intake for the route first.** For schedules use `arclet schedule rm ID` (`pause` is only a temporary hold: never `resume` it, and `rm` before any retry), then `arclet status` and `arclet cancel SESSION REQUEST` for any admitted-but-unexecuted occurrence; for T3/terminal routes stop creating/using Arclet sessions. Do not restart or reconfigure services unless the owner explicitly chooses that as a separate action.
2. **Settle or identify unresolved work.** Use `arclet status`, `arclet history SESSION`, and `arclet history SESSION REQUEST`; a missing request is not proof of rejection, and an accepted turn may finish after disconnect/restart (`README.md:25-27`). Never resubmit an unresolved prompt.
3. **Restore Hermes ownership.** Re-enable the exact Hermes route/job only after Arclet cannot intake or fire for it. For T3, use a new Hermes thread or the original Hermes thread; do not attempt to transplant Arclet-native thread state.
4. **Preserve the Arclet-only delta.** Native Arclet turns, standing-memory changes, schedule occurrence history, and imported metadata live in PostgreSQL; conversations and secret-decryption capability require both the database backup and separately held key (`docs/backup.md:3-5`). Take a post-rollback backup before any destructive cleanup. There is no reverse exporter from Arclet native history/memory back into Hermes; manual transcription is the only migration path.
5. **Imported Hermes data.** The Hermes source snapshot/store remains the old authoritative copy. Arclet imported rows are historical copies and may remain dormant. Imported definitions are inert unless explicitly activated (`docs/plans/definitions-import-design.md:15-16`, `:26`).
6. **Messaging effects.** Real messaging is not switched. If a future real route exists, a confirmed send cannot be recalled; uncertain sends must be reconciled before any manual resend (`docs/plans/messaging-design.md:79-87`).
7. **Database restore as last resort.** A real restore is explicit: create an empty database, `pg_restore`, place the key, then serve; it must have been rehearsed first (`docs/backup.md:96-100`). Do not restore over the live database as a routine rollback step. If the restored database is intentionally attached to a different install/home, expect the standing-memory scope guard to refuse until the owner explicitly runs offline `arclet memory adopt`; evidence specifies the exact refusal/remedy and successful `memory scope adopted` output (`docs/plans/delivery-checkpoint.md:1070-1071`). Adoption transfers later reads; it does not activate imported memory candidates.

## 5. Open decisions for the owner

- Timing/change window and which routes, if any, move first.
- Whether new T3 threads are acceptable, or whether existing-thread continuity is a hard requirement (currently not proven).
- Whether packaged Electron/desktop and any hosted T3 route must be rehearsed before go.
- Discord: whether to create a test bot/token, whether G14 is approved, exact account/DM/recipient, and whether Discord remains on Hermes indefinitely.
- Scheduling: which jobs are T3-owned versus Hermes-owned; which need external delivery rather than a prompt in a session; whether model-visible schedule tools stay off permanently.
- Shell/`run_tests`/write-review enablement: all owner-only decisions outside the default switch.
- Whether memory activation is desired at all; imported candidates otherwise stay inactive.
- Whether the live `aiproxy` catalog is the long-term provider route or Stellarc qualification should be completed first.
- What evidence retention the owner wants for each real switch step.

## 6. Not yet rehearsed / unknown

- The actual route-by-route live switch and rollback on eternus: **not rehearsed**.
- Restore using the current live v0.21.0 backup/key pair onto a replacement live database, including any owner-approved `memory adopt` scope transfer: **not rehearsed**; only scratch/disposable drills are evidenced.
- Real T3 packaged Electron/desktop acceptance and hosted route: **not rehearsed** (`docs/plans/backlog.md:28`; `docs/spikes/2026-11-21-t3/README.md:22`).
- Rebinding an existing T3/Hermes thread to Arclet: **unknown/not rehearsed** (`docs/plans/terminus-parity-inventory.md:35`).
- Exact live T3 `acpRegistry` provider configuration shape and exact Hermes route/job disable/re-enable commands on eternus: **not grounded in the repo**; the owner must supply them before any window.
- Stellarc gateway qualification (the brief's B-G9 blocker): **not rehearsed/open** (`docs/plans/model-selector-impl-review.md:38-40`).
- Real Discord wire behavior, bot-token route, recipient visibility, rate limits and G14 messaging egress: **not rehearsed/blocked** (`docs/plans/messaging-design.md:39`, `docs/plans/delivery-checkpoint.md:2587-2588`).
- Live recurring schedule fire end-to-end and gateway kill-9 during schedule claim: **not rehearsed** (`docs/spikes/2026-11-20-sched/README.md:48-62`).
- Production cutover of even one real Hermes cron job with rollback: **not rehearsed**.
- Live import of the owner's real Hermes snapshot and real definitions: **not rehearsed**; evidence used synthetic/disposable inputs (`docs/spikes/2026-11-20-import/README.md:18`; `docs/spikes/2026-11-25-d2/d2-green-1.log:235-244`).
- Reverse export of Arclet-native sessions, memory or schedules into Hermes: **not implemented/unknown**.
- Large-restored-database rehearsal of the 0011 search index build: **not rehearsed** (`docs/plans/backlog.md:83`).
- Enabling shell, `run_tests`, model schedule tools, or `ARCLET_ACP_WRITE_REVIEW` in the live posture: **not rehearsed as part of cutover and not a default step**.
- Web UI cutover: **not applicable/not rehearsed** because web is off and not a route.

## Evidence join map

| Route / gate | Evidence files cited |
|---|---|
| Inventory, ownership, rollback principles | `docs/plans/terminus-parity-inventory.md`; `docs/plans/hermes-parity-map.md` |
| Backlog status and open gaps | `docs/plans/backlog.md`; `docs/plans/delivery-checkpoint.md`; `docs/plans/model-selector-impl-review.md`; `docs/plans/model-picker-impl-review.md`; `docs/plans/redaction-design.md` |
| ACP/T3 | `docs/plans/acp-text-pilot.md`; `docs/spikes/2026-11-21-acpload/README.md`; `docs/spikes/2026-11-20-stream/README.md`; `docs/spikes/2026-11-21-t3/README.md` |
| Editor MCP/review | `cmd/arclet/acp.go`; `docs/plans/write-tools-design.md`; `docs/spikes/2026-11-22-b3/editor-relay-adapter-green.log`; `docs/spikes/2026-11-22-b3/acp-editor-full.log` |
| CLI/TUI | `docs/plans/first-usable-agent.md`; `cmd/arclet/main.go`; `docs/spikes/2026-11-19-local-preview/README.md`; `docs/spikes/2026-11-25-b4/tui-green-1.log`; `docs/spikes/2026-11-25-c7/eternus-golive.md` |
| Scheduler | `docs/plans/schedules.md`; `cmd/arclet/schedule.go`; `internal/engine/schedule_tools.go`; `docs/spikes/2026-11-20-sched/README.md` |
| Messaging/Discord | `docs/plans/messaging-design.md`; `docs/plans/delivery-checkpoint.md`; `docs/plans/backlog.md`; `docs/plans/redaction-design.md` |
| History/import/search | `docs/plans/hermes-import.md`; `cmd/arclet/import.go`; `docs/spikes/2026-11-20-import/README.md`; `docs/spikes/2026-11-23-b6/messaging-dispatch-full.log`; `docs/spikes/2026-11-25-f6/f6-green-2.log`; `docs/spikes/2026-11-25-f6b/f6b-green-owner.log` |
| Memory/skills/definitions | `docs/plans/memory-design.md`; `docs/plans/skill-catalog-design.md`; `docs/plans/definitions-import-design.md`; `cmd/arclet/skill.go`; `docs/spikes/2026-11-25-d2/d2-green-1.log`; `docs/spikes/2026-11-25-d3/memory-green-owner2.log`; `docs/spikes/2026-11-25-d3s/skill-green-owner1.log` |
| Backup/restore/operations | `docs/backup.md`; `docs/install.md`; `deploy/systemd/arclet.service`; `deploy/systemd/arclet-backup.service`; `deploy/systemd/arclet-backup.timer`; `cmd/arclet/doctor.go`; `docs/spikes/2026-11-25-c6/backup-keep-green-final.log` |
| Sensitive capabilities/model catalog | `docs/install.md`; `cmd/arclet/main.go`; `cmd/arclet/shell.go`; `internal/engine/shell.go`; `cmd/arclet/model.go` |

## Glossary

- **Route:** one externally visible way work enters or leaves the agent (T3/ACP, terminal, scheduler, messaging, provider), plus continuity data needed by that work.
- **Owner:** the single agent/runtime allowed to intake, execute, or send for a route at a time.
- **REHEARSED:** a cited log/PR (often an older build than v0.21.0: most spike receipts are checkout `15e22fc`, 2026-11-20; the newest restore-drill receipt is `docs/spikes/2026-12-02-tool-registry/full-gate.log:1169-1171`) records the behavior on an isolated, disposable, synthetic, loopback, or explicitly identified Linux/hosted fixture. It does not imply live-cutover rehearsal.
- **NOT rehearsed:** no cited evidence covers that exact step; treat it as unknown rather than inferring success.
- **Rollback:** restore exclusive ownership to Hermes/T3 and preserve/reconcile data; it does not erase committed effects.
- **Inert import:** stored history/definitions that cannot connect, execute, arm schedules, or become model authority without a separate explicit operator action.

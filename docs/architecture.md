# Arclet architecture map

Source baseline: `e0fd3b1fa0bb5c0b79f33eaee1612561e7d5b1e2` (same tree as `v0.3.0`). This maps shipping code, not live settings or the full design in [ADR 0001](adr/0001-arclet-core.md). See [governance progress and task pool](plans/architecture-governance.md) for deltas. Managed PostgreSQL, web, keeper and hosted Stellarc are not part of this source baseline. The external vault design is a separate, uncommitted lane; don't fold it into a cleanup.

## Adopted governance changes

The diagram and census below describe the release baseline. On the governance branch at `f9806760edbd7ced70a0b8686362e65d1f1e195d`:

- [Session discovery](adr/0004-session-discovery-ownership.md), [recent and exact history](adr/0005-recent-history-ownership.md), [paged history](adr/0007-paged-history-ownership.md), and [live turn snapshots](adr/0008-live-turn-snapshot-ownership.md) moved their PostgreSQL reads into the engine. HTTP still owns validation, status, encoding, and editor handoff. The [handler guard](../cmd/arclet/main_test.go) checks direct pool/pgx access and `engine.Connect` in those handlers; it is not a transitive dependency check.
- [Exact session existence](adr/0015-session-existence-ownership.md) is one engine lookup shared by approval open and paged history. The HTTP adapter still owns peer checks and connection binding; row presence grants no authority. The direct-access guard also covers `openApproval`.
- [CLI, TUI and ACP share session-page fetching](adr/0010-session-page-client.md), while retaining distinct duplicate and continuation rules. Doctor remains a separate reachability probe.
- [Schema readiness](adr/0011-schema-readiness-ownership.md) and search share the current-ledger rule. Each keeps its own read transaction; search checks readiness inside the same snapshot as its results.
- [Skill names](adr/0009-skill-name-ownership.md) share one engine validator across catalog, selection, replay and import. Schedule names and issued migrations are unchanged.
- [Doctor DSN inspection](adr/0012-doctor-dsn-inspection.md) parses the configured database address once for its transport label and socket diagnostics. The engine still owns connection policy and pool construction.
- [Configured PostgreSQL socket enumeration](adr/0016-postgres-socket-inventory.md) is shared by workspace setup, doctor, and `run_tests`. Each retains its own configuration source and protection decisions.
- [ACP replayed tool cards](adr/0014-acp-card-handoff-ownership.md) are kept on the connection-local request reservation and handed to the exact live stream once. Card presentation still does not authorize execution.
- [Runtime status](adr/0013-status-projection-ownership.md) now reads its counts and next enabled schedule through `Engine.ReadStatus` in one statement. HTTP and CLI keep their output contracts, and the direct-access guard now includes `writeStatus`.
- [The exact Go toolchain pin](adr/0006-exact-go-toolchain.md) now comes from `go.mod` for CI, the gate and release builds. Frozen fixtures keep their historical pins; those that scrape the old export must be rebound before a current-tree run.

## Runtime and package dependencies

```mermaid
flowchart LR
  Client["CLI / TUI / ACP adapter"] -->|"owner Unix HTTP socket"| Gateway["arclet serve"]
  Editor["External ACP client"] -->|"ACP stdio"| Client
  Gateway --> Engine["Durable engine"]
  Engine -->|"leases, attempts, fenced commits"| PG[("PostgreSQL 18")]
  Gateway -->|"read projections, startup, admin commands"| PG
  Engine -. invokes model seam .-> Model["OpenAI-compatible HTTP/SSE adapter"]
  Engine -. invokes tool seam .-> Tools["Workspace readers / MCP stdio adapter"]
  Model --> Provider["Configured model endpoint"]
  Tools --> FS["Workspace filesystem"]
  Tools --> MCP["Optional MCP process"]
  Gateway --> Secrets["Credential store"]
  Secrets --> PG
  Secrets --> Key["Private install key file"]
  Import["Explicit import command"] -->|"read only"| Hermes["Operator-supplied Hermes snapshot"]
  Import --> PG
```

Solid arrows above are runtime calls or I/O, not Go imports. Production Go imports within the repo (tests excluded; both platform source sets inventoried):

| Package | Direct in-repo imports | Owns / primary interface | Production files |
| --- | --- | --- | ---: |
| `cmd/arclet` | engine, importer, openai, secrets, tools | Composition, Unix HTTP routes, CLI/TUI/ACP and operator commands. [Dispatch and gateway](../cmd/arclet/main.go), [ACP](../cmd/arclet/acp.go), [TUI](../cmd/arclet/tui.go). | 17 |
| `internal/engine` | none | `Engine`/`Lease`, durable admission, execution, settlement and projections; `Model`/`Tool` callable seams. [Engine](../internal/engine/engine.go), [conversation](../internal/engine/conversation.go), [execution](../internal/engine/run.go). | 15 |
| `internal/importer` | engine | Bounded read-only SQLite/definition ingestion, explicit apply of projected archive data. [Read](../internal/importer/hermes.go), [apply](../internal/importer/apply.go), [definitions](../internal/importer/definitions.go). | 3 |
| `internal/openai` | engine, secrets | OpenAI Chat Completions request/SSE translation; named model catalog runtime adapter. [Client](../internal/openai/client.go), [registry](../internal/openai/registry.go). | 2 |
| `internal/secrets` | none | Provider endpoint policy, install key custody, authenticated storage and origin-bound resolution. [Store](../internal/secrets/store.go). | 1 |
| `internal/tools` | engine, secrets | Capability-scoped workspace reads and optional MCP stdio client. [Workspace](../internal/tools/tools.go), [MCP](../internal/tools/mcp_stdio.go). | 2 |

The release baseline has no production Go import cycles. This does not imply low coupling: `cmd/arclet` reads the runtime database directly in several handlers, and most production Go files are in two packages with broad shared visibility. Within `engine`, conversation policy, leases, and tool settlement share transactions deliberately; an import edge is not a reason to split a transaction.

## State ownership and interfaces

| State / contract | Authority | Readers, derived state, and constraints |
| --- | --- | --- |
| Session, stable request ID, accepted turn, work and retries | [Engine admission/fence](../internal/engine/engine.go), [baseline schema](../internal/engine/migrations/0001_baseline.sql) | `session`, `submission`, `task`, `lease`, `attempt`; client transport IDs are not request IDs. Replay uses the original stable ID; provider retries are not stream resume. |
| Effect intent, signal, approval and editor custody | [Runtime](../internal/engine/engine.go), [tool execution](../internal/engine/run.go), [ADR 0002](adr/0002-b3-editor-result-stop.md) | `intent`, `signal` and checkpoint state; [editor ingress](../cmd/arclet/editor_ingress.go) owns gateway-local bindings and receipts, not effect or settlement authority. |
| Submit/Cancel ordering in one gateway | [`pendingSubmissions`](../cmd/arclet/pending_submissions.go) | Tracks validated submit handler lifetimes by session/request. Cancel waits for that group; the map is neither durable admission nor editor custody. |
| ACP replay-to-live tool cards | [ACP pilot](../cmd/arclet/acp.go) and [tool-card handoff](../cmd/arclet/toolcards.go) | The release implementation uses a process-wide map keyed by pilot and turn. It carries already-emitted card state to the live poller, which consumes it once. Card presentation does not authorize tool execution. |
| Transcript and live observation | [Conversation](../internal/engine/conversation.go), [schema](../internal/engine/migrations/0001_baseline.sql) | `entry` + `outbox` are durable publication; `live` is a provisional projection. [History and live HTTP](../cmd/arclet/main.go), [archive projection](../cmd/arclet/import.go), ACP/TUI cursors and card state are readers/projections, not alternate transcripts. |
| History compaction, note, standing memory and search | [Conversation](../internal/engine/conversation.go), [memory](../internal/engine/memory.go), [search](../internal/engine/search.go) | `context_event` records context decisions; note turns and install-scoped `standing_memory` are distinct. Search indexes task/archive data; contextual recall and operator search have different authority. |
| Scheduled work and messaging | [Schedules](../internal/engine/schedule.go), [dispatch](../internal/engine/run.go) | `schedule` owns due/disable semantics; `messaging_route`, `messaging_ingress`, `delivery_receipt` own messaging state. A delivery receipt is not a turn response. Transport wiring is distinct from these persisted shapes. |
| Archived messages and imported definitions | [Hermes importer](../internal/importer/hermes.go), [definition candidates](../internal/engine/definitions.go) | `hermes_session`/`hermes_message` are inert archive data until used as bounded context; `definition_candidate` is not active authority. Writable native history must not be conflated with either. |
| Model selection and skill selection | [Session model](../internal/engine/session_model.go), [skill](../internal/engine/skill.go) | `session_model` and `session_skill` represent operator choices. Admitted work freezes model/skill selection in its input according to their distinct rules. [Startup catalog](../cmd/arclet/model.go) and [skill files](../cmd/arclet/skill.go) are inputs, not replacements for pinned work. |
| Workspace effects and undo | [Workspace write](../internal/engine/workspace_write.go), [undo](../internal/engine/workspace_undo.go) | Filesystem is effect state; `workspace_undo`, `intent`, task and attempt rows are custody/reconciliation state. Editor relay and local writes have different authorities. |
| Local test process and cleanup | [Runner registration and recovery](../internal/engine/run_tests.go), [Linux runner](../internal/engine/run_tests_linux.go) | Gateway configuration enables named test commands; the engine owns admission and durable intent, and the Linux runner owns process launch and cleanup. A stopped turn does not prove cleanup. [Doctor](../cmd/arclet/run_tests.go) checks configuration and host support, not intent or settlement. |
| Operator status and readiness | [`/status` and doctor](../cmd/arclet/doctor.go), [schema inspection](../internal/engine/migrate.go) | The release `/status` handler derives counts directly from PostgreSQL. `doctor` checks install health without upgrading; neither report authorizes a transition or proves a model turn. |
| Credentials and endpoint binding | [Secrets store](../internal/secrets/store.go) | Encrypted `secrets` rows, install key at `keys/secret.key`, and configured authorized origin. Named and legacy startup are both real; same-reference rotation differs from replacement of a reference. |
| Schema, backup and release | [Migrator and catalog](../internal/engine/migrate.go), [backup guide](backup.md), [install guide](install.md) | Issued migrations and ledger/catalog checks are the schema authority; never rewrite issued DDL for cleanup. Restore targets a scratch DB in the drill. Signed release manifest is artifact authority, not runtime state. |

## Configuration and implementation census

| Area | Sources / current implementations | Why some paths must stay distinct |
| --- | --- | --- |
| Startup/config | [`main.go`](../cmd/arclet/main.go): `ARCLET_HOME`, `ARCLET_ENDPOINT`, `ARCLET_MODEL`, `ARCLET_MODELS`, `ARCLET_PROVIDER_SECRET`, `ARCLET_ALLOW_PLAINTEXT_SECRET`, `ARCLET_MODEL_INPUT_PROFILE`, `ARCLET_CONTEXT_TOKENS`, `ARCLET_MCP_STDIO`, `ARCLET_MEMORY_WRITE`, `ARCLET_SESSION_SEARCH`, `ARCLET_SKILL`, `ARCLET_ACP_DIFFS`. `ARCLET_DSN` enters admin/doctor/import/backup paths. [`model.go`](../cmd/arclet/model.go) reads `ARCLET_MODELS`; [`run_tests.go`](../cmd/arclet/run_tests.go) and [`workspace_undo.go`](../cmd/arclet/workspace_undo.go) read `ARCLET_WORKSPACE`; they also read `ARCLET_RUN_TESTS` and `ARCLET_WORKSPACE_WRITE` respectively. ACP has its own `ARCLET_ACP_WRITE_REVIEW`. | Startup snapshots versus deliberate runtime switches; gateway, doctor and restore can need different privileges, diagnostics and prerequisites. Don't blanket-cache environment reads. `ARCLET_TEST_PSQL` is a harness override, not operator policy. |
| UI/contracts | Bubble Tea TUI, text CLI and ACP Go SDK over stdio; Unix HTTP/JSON in gateway; provider and MCP wire details in adapters. | Distinct visual/wire contracts; keep terminal display sanitation and ACP framing at their respective edges. There is no in-repo web UI/design system. |
| Data access/cache | pgx/PostgreSQL; modernc SQLite is import-only. Connection-local maps, live cursors and pinned in-memory catalogs are bounded working state, not a second durable database. | Full-history, exact lookup, compacted history and live are different projections. Moving one must not silently normalize ordering, bounds, revision checks or failure semantics of the others. |
| Errors/retry/observability | Engine owns recovery/attempt policy; gateway maps errors to HTTP; ACP maps HTTP/results to ACP; CLI/TUI render output. [`doctor.go`](../cmd/arclet/doctor.go) exposes doctor and status, and [`gate.sh`](../scripts/gate.sh) produces build/test receipts. | Provider stream failure, durable interruption, cancellation, and uncertain acknowledgment are distinct. Status/readiness are not a telemetry platform or proof of a hosted turn. |
| Permission/auth | Private owner socket/home, runtime approval and attempt fences, origin-bound credentials, install workspace policy, [Linux test isolation](../internal/engine/run_tests_linux.go), [optional MCP](../internal/tools/mcp_stdio.go). | Client presentation cannot authorize a durable effect. Approval, replay safety, path confinement and process isolation are separate checks. |
| Toolchain | [`go.mod`](../go.mod) pins module dependencies and suggests a toolchain. [CI](../.github/workflows/ci.yml), [gate](../scripts/gate.sh), and [release](../scripts/release.sh) each also pin the selected toolchain. [MacBook launcher](../scripts/macbook-gate.py) moves sources and receipts; both normal gates use the same command chain. | Release is offline/reproducible and signed; the verification gate may fetch dependencies, runs disposable PostgreSQL, unit/integration tests and Python smokes. [systemd](../deploy/systemd/arclet.service) and [launchd](../deploy/launchd/dev.arclet.gateway.plist) are packaging adapters, not competing runtimes. |

## Target direction

Keep one binary and PostgreSQL authority. Composition depends on domain and adapters; durable transitions stay in the engine, behind typed commands/queries that preserve their transaction boundaries. Client transports translate and present, rather than issuing domain SQL or reproducing rules. Extract a new package only once a cohesive module has a smaller interface and a proven dependency direction; consolidate true duplicate semantics before moving directories. Use each round's existing contract tests and a narrow boundary check before making it a gate; don't freeze the whole current graph or hide legacy client contracts.

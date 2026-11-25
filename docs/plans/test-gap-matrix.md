# Test-gap matrix (backlog E1)

Lane: gaps (W1). Baseline: `spike/s1-engine` @ `2c1bd3e`. Research only — no code, no builds, no receipts rerun by this lane. Sources: ADR 0001 (accepted r8) S1–S7 pass conditions and P-section invariants; `docs/plans/*.md` acceptance rows; backlog A1–E5. Every cited test and receipt was read at this baseline; nothing is claimed beyond it.

**Proof strength** (mutually exclusive): **unit** (in-process Go test, fakes) · **DB integration** (Go test against a real disposable PostgreSQL, incl. process `SIGKILL` crash tests) · **e2e fixture** (built binary + real PostgreSQL via `docs/plans/preview-smoke.py` / `tui-smoke.py`) · **real model** (pinned loopback Qwen receipts) · **none**.

**Platform**: every executed receipt is **macOS arm64** (MacBook; S1/S3/fixture runners). Linux was only cross-compiled (`GOOS=linux` build + SHA-256 in `docs/spikes/2026-11-19-local-preview/README.md`), never exercised at runtime.

**Standing scope limits** (apply to all S1 rows below, from `docs/spikes/2026-11-19-s1-engine/README.md`): scratch clusters run `fsync=off`, single host, local Unix socket, fake model — so nothing below proves database/host crash durability, multi-host leases, or real-provider behavior.

Receipt shorthand: `s1` = `docs/spikes/2026-11-19-s1-engine/s1.log`; `s3` = `docs/spikes/2026-11-19-s3-postgres/s3.log`; `R9` = `docs/spikes/2026-11-19-local-preview/fixture-r9.log`; `latest` = `docs/spikes/2026-11-19-local-preview/fixture-acp-terminal-write-green.log` (41 top-level tests / 116 subtests, the most recent full fixture gate); `lm` = local-model receipts in the same directory.

## 1. ADR S1 — engine

| # | Pass condition (ADR *Verification plan* S1) | Test(s) / receipt | Strength | Platform | Gap |
|---|---|---|---|---|---|
| S1.1 | `kill -9` during a `safe` tool → rerun, same operation key | `internal/engine/engine_test.go:TestKill9` ("safe tool killed mid-run…"); `s1` | DB integration (real SIGKILL of a child engine process) | macOS | none in scenario; fsync/Linux limits per *Standing scope limits* |
| S1.2 | `kill -9` during an `unsafe` tool → `interrupted` | `TestKill9` ("unsafe tool…"); `s1` | DB integration | macOS | none in scenario |
| S1.3 | Effect succeeded, result commit lost → `unsafe` interrupted / `safe` reruns with same key | `TestKill9` ("succeeded, result commit lost" ×2); `TestReplay`; `s1` | DB integration | macOS | none in scenario |
| S1.4 | `kill -9` during model streaming → retried; committed partial kept as `aborted` | `TestKill9` ("model stream retried…"); `s1` | DB integration | macOS | none in scenario |
| S1.5 | `kill -9` during approval wait → still waiting, then signal completes | `TestKill9` ("approval wait…"); `s1` | DB integration | macOS | client-facing approval path missing (see §8 P8/A3) |
| S1.6 | Replay change: unsafe→safe, safe→unsafe, version change w/o compatibility, declared compatibility, tool removed | `internal/engine/engine_test.go:TestReplay` (7 cases); `s1` | DB integration | macOS | none in scenario |
| S1.7 | Fence after expiry fails | `TestLeaseFence` ("fence after expiry…"); `s1` | DB integration | macOS | none in scenario |
| S1.8 | Commit/renewal queued before expiry, granted after → rejected; acquire queued before expiry succeeds | `TestLeaseFence` ("commit queued…", "renewal queued…", "acquire queued…"); `s1` | DB integration (waits verified in `pg_stat_activity`) | macOS | none in scenario |
| S1.9 | Takeover vs in-flight commit, both lock orders | `TestLeaseLockOrders`; `s1` | DB integration | macOS | none in scenario |
| S1.10 | Late commit after takeover rejected; delayed release from old owner changes nothing | `TestLeaseLockOrders`; `TestLeaseFence` ("stale generation…"); `s1` | DB integration | macOS | none in scenario |
| S1.11 | Held transaction cut by `transaction_timeout` | `TestLeaseFence` ("transaction_timeout…"); `s1` | DB integration | macOS | tested at 500 ms with `fastLimits`, not the 10 s default |
| S1.12 | Self-fencing kills the old owner's tools; any failed renewal fences; ttl/2 watchdog | `TestSelfFence` (3 subtests); `s1` | DB integration | macOS | none in scenario |
| S1.13 | Live partitioned old owner and same-runtime reacquire: attempts closed once | `TestAttemptsReconcile`; `s1` | DB integration | macOS | "partitioned" is simulated by lease expiry, not a real network partition |
| S1.14 | Admission: concurrent one `request_id` → one submission; different payload → conflict; empty id rejected | `TestAdmission` (incl. inbox entry + outbox assertions); `TestAdmissionRollsBackIfOutboxFails`; `s1` | DB integration | macOS | none in scenario |
| S1.15 | Signals: early, duplicate, late; old approval cannot satisfy a new wait; approval bound to argument hash; `Bound("")` refused | `TestSignals` (8 subtests); `s1` | DB integration | macOS | none in scenario |
| S1.16 | Timeout racing a signal, both lock orders | `TestTimeoutRacesSignal`; `s1` | DB integration | macOS | none in scenario |
| S1.17 | 5 interrupted attempts → `faulted`, parent settled, handler not rerun | `TestCrashLimit`; `s1` | DB integration | macOS | none in scenario |
| S1.18 | Clean drain not counted; drain mid-stream flushes tail, keeps crash count | `TestDrain` (2 subtests); `s1` | DB integration | macOS | none in scenario |
| S1.19 | Streaming: read-stop at 64 KiB / 5 s; ≤128 KiB ceiling; cancel 10 s after stop; no retry before a commit; progress resets deadline; queued commit beats timer; cancel never hangs | `TestStreamThresholds` (3 subtests), `TestStreamCancelDeadline`, `TestStreamProgressResetsDeadline`, `TestStreamQueuedCommitBeatsDeadline`, `TestStreamCancelDoesNotHangOnCheckpoint`; `s1` | DB integration | macOS | none in scenario; 4 KiB / 1 s checkpoint cadence itself not asserted (only thresholds) |
| S1.20 | Recovery run twice → one `aborted` entry + one outbox row | `TestRecoveryRunsTwice`; `s1` | DB integration | macOS | none in scenario |
| S1.21 | NOTIFY wake latency recorded | `TestNotifyLatency` (p50 65 µs, p99 122 µs, max 195 µs, 200 trials); `s1` | DB integration | macOS | per-runtime NOTIFY channels unmeasured |
| S1.22 | Due sleeps found on start, on NOTIFY, and slow poll | `TestTimeoutRacesSignal` (pick waits on `wake_at`), `ReadySessions` query in `TestConversationSurvivesReopen` | DB integration | macOS | a pure timed sleep firing after a gateway restart (due-wake from scratch) is untested |

S2 (memory): measured in `internal/engine/s2_test.go:TestS2Memory` + `s1` (1,000 sessions / 20 streaming; RSS table). Gaps: 60 MiB streaming RSS vs 7–8 MiB heap unexplained (backlog A11); scaling beyond 1,000 sessions unmeasured; no Linux rerun; "loaded" excludes transcripts, so P1's per-session cost is not the measured quantity.

## 2. ADR S3 — managed Postgres (scratch subset passed; most gates unrun)

| # | Pass condition | Test(s) / receipt | Strength | Platform | Gap |
|---|---|---|---|---|---|
| S3.1 | Bundle with pgvector + pg_trgm starts; idle RSS recorded | `s3` (stock PG 18.7 archive with pinned sha256; idle `ps` snapshot 41,040 KiB) | e2e fixture | macOS | **not the NevrLabs bundle**: pgvector and pg_trgm never built, loaded, or restored (README *Unrun gates*) |
| S3.2 | Live instance → second start refused (postmaster interlock, PID file untouched) | `s3` (second `pg_ctl start` → `postmaster.pid` lock error, PID file unchanged, original serving) | e2e fixture | macOS | none in scenario |
| S3.3 | `kill -9` postmaster with surviving backends → keeper refuses second instance | none | none | — | entirely unrun |
| S3.4 | Two keepers → second refused by lock; PID-reuse causes no kill/cleanup | none (MacBook verification lock is not a keeper lock) | none | — | unrun; no keeper exists |
| S3.5 | Backup → `pg_restore --list` → restore into scratch cluster with roles and decryptable secrets | `s3` (roles + exact rows restored as login role); `latest` restored phase (restore refuses without key, refuses secret resolution with wrong key, resumes queued work with right key); fixture `fixture-r5.log`/`fixture-r6.log` | e2e fixture | macOS | "decryptable secrets" proven; scheduled cadence/retention and `arclet pg restore --verify` command unimplemented |
| S3.6 | Failing backup run leaves last good backup intact | `s3` (corrupt dump rejected by `pg_restore --list`; previous tar sha256 rechecked) | e2e fixture | macOS | "and alerts" — no alerting channel exists; stderr only |
| S3.7 | Off-host upload encrypted (object unreadable without backup key) | none | none | — | unrun |
| S3.8 | Backup files unreadable by another OS user | none (scratch `umask 077` explicitly not a hardened-layout test) | none | — | unrun |
| S3.9 | `pg upgrade` failing at `--check` / during `pg_upgrade` → old cluster starts unchanged | none | none | — | unrun |

## 3. ADR S4 — self-update / keeper: nothing exists

No keeper binary, no capability manifests, no compatibility registry, no `arclet_core.runtime`/`installs` tables (`internal/engine/schema.sql` header states this). All S4 pass conditions are **none**, macOS/Linux alike:

| # | Group (ADR S4 row) | Gap |
|---|---|---|
| S4.1 | Happy path: build → swap → probation → accepted; task ends `accepted` only after probation | none |
| S4.2 | Failed probation: crash at start / reports healthy then hangs → rollback once, probe, quarantine; predecessor also failing → `failed`, keeper stopped | none |
| S4.3 | After acceptance: K crashes within W → incident `rolled_back`; second incident without target → `failed` | none |
| S4.4 | Unresponsive gateway at drain → killed at deadline | none (gateway drain itself proven for SIGTERM: `latest` stalled phase) |
| S4.5 | Linux: surviving tools killed via `cgroup.kill`; unemptied cgroup → no successor, `failed` | none |
| S4.6 | macOS: group leader exited / reused group id / `setsid` child / forced stop → `needs_operator`; `keeper resume`/`abort` for updates and incidents | none |
| S4.7 | Crash points (stage→swap, swap→probation, probation, outcome delivery) → no double swap, outcome exactly once | none |
| S4.8 | Compatibility contract: old↔new binary resume; divergent installs; enable kind/rule; rule a release reads around but breaks (`NOT NULL`); cleanup of a read-only dependency; admission refusals; gate tests from the current release | none — no `schema_version`, no admission gate (backlog A7) |
| S4.9 | D13 approval: self-mod off → no candidate; staged only after approval; approval binds digest + manifest digest; replay/changed-bytes refused; reject/7-day timeout; release-upgrade signature + gate tests; hardened `sudo`-only approval; rollback needs no approval | none |

## 4. ADR S5 — web security: no web UI exists

All conditions **none**: foreign-`Host` refusal; cross-origin POST without CSRF refused; login code single-use/expired/`GET` non-login; cookie attributes (`HttpOnly`, `SameSite=Strict`, host-only, `Secure`, 12 h/7 d) and `logout --all`; proxy-only listener (no TCP) with dedicated group socket 0660; `Forwarded` replaced/canonicalized or 400; `Secure` cookie over proxy HTTPS; `<script>`/`hx-*` rendered inert with `hx-disable`; SSE without session refused; no credential in any URL/SSE URL/log line. (Backlog B5, open.)

## 5. ADR S6 — managed sandbox: nothing exists

All conditions **none** (Linux-only gate): no `/proc` visibility of the gateway; no `ptrace`/signal/memory/env access; descriptor allowlist; private mounts without `ARCLET_HOME`/Postgres socket; no egress route to Postgres; fail-closed when any feature is unavailable. (Backlog C9, open late.)

## 6. ADR S7 — secrets (hardened) and Stellarc attach: nothing exists

| # | Group | Test(s) | Gap |
|---|---|---|---|
| S7.1 | Hardened key handoff: foreign caller refused; nonce replay refused; second request in one run refused; `export-key` from gateway user refused | none | no hardened layout, no keeper handoff (P9) |
| S7.2 | Resolution scope: agent outside a secret's scope cannot resolve; another install's name never resolves | none | scope binding not implemented — `arclet_core.secrets` is install-wide `name` only (`internal/engine/schema.sql`) |
| S7.3 | Attach: concurrent first `attach` → one session; retry after lost response → same session; concurrent attempts 2/3; stale-attempt commands rejected with no effect; foreign pairing token refused | none | no `stellarc_task`, no attach mode (P10) |

## 7. ADR P-section invariants not already covered above

| Invariant (source) | Test(s) / receipt | Strength | Platform | Gap |
|---|---|---|---|---|
| P1 one gateway per install; duplicate refused | `latest` + `R9` ("gateway lock") | e2e fixture | macOS | multi-host installs sharing one DB never exercised |
| P1 idle sessions evicted from memory, reloaded on next input | `TestS2Memory` measures held leases; no eviction implemented | none | — | eviction policy unimplemented; P1's per-session resident cost unmeasured |
| P2 commit = one transaction (fence + entries + outbox + documents) | `TestAdmissionRollsBackIfOutboxFails`, `TestRecoveryRunsTwice`, fence tests | DB integration | macOS | typed session documents (agent settings, inbox doc, usage, app state) not implemented |
| P2 no transaction held open across a model/tool wait | indirect only: background checkpoint workers (`TestStreamCancelDoesNotHangOnCheckpoint`, `TestDrain`) | DB integration | macOS | no test asserts zero open transactions while a tool/model wait is in flight |
| P2 crash count resets only on a new phase commit | `TestDrain` proves no reset on stream progress/drain; reset-on-phase implemented at `internal/engine/engine.go:640` | none | — | no test asserts crash_count returns to 0 after a successful phase following crashes |
| P2 checkpoint cadence (4 KiB / 1 s defaults) | thresholds only (`TestStreamThresholds`); `TestKill9` waits ≥ 8 KiB | DB integration | macOS | cadence values not asserted |
| P2 publishing: live update pushed to watchers after each commit | none (TUI polls; ACP final-only) | none | — | watcher/pubsub layer absent (backlog A4) |
| P2 forks: fork from any entry, parent history without copying | none | none | — | unimplemented |
| P3 runtime registration (`arclet_core.runtime`) | none (table absent from schema) | none | — | unimplemented; heartbeat/admission-by-manifest consequently untestable |
| P3 bots as runtimes with own config/channels | none | none | — | future scope (P10/B6) |
| P5 plugs: interface + conformance test per implementation | none — `ModelProvider` is a single concrete seam (`internal/openai`), `Store`/`ExecEnv` not abstracted | none | — | conformance-suite requirement (every implementation must pass) unprovable today |
| P8 TUI owner-only Unix socket mode 0600 | `latest` (mode asserted), `cmd/arclet/main_test.go:TestSocketPathUsesCleanHome` | e2e fixture + unit | macOS | none in scenario |
| P8 TUI renders untrusted output safely | `cmd/arclet/tui_test.go:TestTUIRecentHistory` (control chars/C1 stripped, viewport bounded) | unit | macOS | no Markdown renderer (deferred by plan); multiline input untested (`tui-smoke.py` requires single printable line) |
| P9 secret never in transcripts/logs/tool output; errors don't leak values | `internal/openai/client_test.go:TestStreamFailures`+`TestOpenFailures` (provider text/URL/key leak checks); `latest` (dump + sealed column plaintext scan; FIFO refused); Provider fixture asserts exact message list (note labeled, command never sent) | unit + e2e fixture | macOS | gateway log lines never scanned for secrets; scope/`ExecEnv`-env rules unimplemented |
| P9 OS keychain alternative; `arclet secrets export-key` | none | none | — | file key only (`internal/secrets`) |
| P10 outbox row per committed entry, stable id, cursor resend | outbox: `TestAdmission`/`TestRecoveryRunsTwice`; cursor resend: none | DB integration / none | macOS | ACP items carry no ids; no reconnect cursor (B1) |

## 8. Plan acceptance rows

### `docs/plans/first-usable-agent.md`

| Acceptance | Test(s) / receipt | Strength | Platform | Gap |
|---|---|---|---|---|
| Foundation: admission closes P2 inbox write (one tx: request, task, inbox, outbox) | `TestAdmission`, `TestAdmissionRollsBackIfOutboxFails` | DB integration | macOS | none |
| Provider: OpenAI-compatible streaming text adapter, offline wire fixture | `internal/openai/client_test.go` (5 tests: wire order/headers/BOM/keepalive; 13 stream-failure cases; 8 open-failure cases incl. redirect/userinfo/external-endpoint refusal; 64 KiB completion cap; cancel+close stop) | unit | macOS | tool-call wire support deliberately rejected (`TestStreamFailures` "tool delta" → error); A1 pending |
| Managed DB: S3 scratch startup + backup/restore | `s3` + `latest` restored phase | e2e fixture | macOS | subset of S3 (see §2) |
| Vertical slice: gateway, owner-only socket, terminal client, persisted turns, ordered history, retry, restart, already-accepted request | `latest`/`R9` full smoke; `internal/engine/conversation_test.go:TestConversationSurvivesReopen` | e2e fixture + DB integration | macOS | none |
| First-use: Bubble Tea client over PTY | `docs/plans/tui-smoke.py:run_tui` (Ready/prompt/reply/Ctrl-C teardown/exit 0; `Pending` state; `Submitting...` before ack) + `latest` | e2e fixture | macOS | multiline input not exercisable by the harness |
| Memory commands in the same ordered task queue; note as labeled context; never sent to provider | `latest` (`/remember`→202, duplicate payload→409, `/memory`, `/forget`, history counts, Provider asserts exact message list) | e2e fixture | macOS | `/remember` oversize (>4 KiB) rejection untested (`internal/engine/conversation.go:59` bound) |
| Skill: one `SKILL.md`, 8 KiB limit, frozen on admitted turns | `cmd/arclet/skill_test.go` (4 tests: format/limits; path escape; linked skills dir; FIFO non-blocking); `TestAdmittedTurnKeepsSkillOnRetry`; fixture `fixture-r3.log` (interrupted turn keeps original skill after restart with skill disabled) | unit + DB integration + e2e fixture | macOS | none |
| Secret custody: P9 file key, private stdin, restore with/without key | `internal/secrets/store_test.go` (6 tests incl. seal AAD/nonce, 10 invalid-record cases, concurrent InitKey, dir-sync retry, 8 unsafe-path kinds); `latest` (`private pipe` refusal, restore without key refused, wrong key refuses resolution, archive/sealed plaintext scan) | unit + e2e fixture | macOS | none |
| 2-minute model-call termination (terminal preview) | none | none | — | no timeout test at any layer |
| 64 KiB reply cap: oversized fails, never truncates | `TestCompletionTextBound` (unit, error asserted) | unit | macOS | no e2e oversized-reply case through the binary |
| Shutdown drains active work ≤ 5 s; unfinished attempt follows interruption recovery | `latest` stalled phase (SIGTERM mid-stream → `drained:0`, restart → `done`) | e2e fixture | macOS | none |
| Real model turn with authorized credential | `lm` receipts (`local-model-r8.log`, `local-model-acp-reviewed.log`: pinned Qwen loopback, memory recall, skill, restart recovery) | real model | macOS | remote/hosted route never used (C2) |

### `docs/plans/session-discovery.md`

| Acceptance | Test(s) / receipt | Strength | Platform | Gap |
|---|---|---|---|---|
| Empty DB → empty list; bounded sorted pages; invalid cursors rejected (400 / CLI error); discovery + reopening after restart; listing read-only (no model call, no lease/task, rows unchanged) | `R9`, `fixture-r9-readonly.log`, `latest` first phase (`preview-smoke.py:smoke`) | e2e fixture | macOS | none |

### `docs/plans/acp-text-pilot.md`

| Acceptance | Test(s) / receipt | Strength | Platform | Gap |
|---|---|---|---|---|
| Handshake, session creation, committed reply with correct session ID, second turn sees first, unsupported prompt refused without admission | `latest` (`acp_smoke`, `acp_boundaries`); `fixture-acp-green.log`; RED: `fixture-acp-red.log` | e2e fixture | macOS | none |
| Request-only admission: notifications ignored; unknown session → error, no submission | `acp_boundaries`; RED `fixture-acp-boundary-red.log` | e2e fixture | macOS | none |
| 128 KiB frame cap including newline; one byte more rejected with stderr diagnostic | `acp_boundaries` (exact-bound + off-by-one) | e2e fixture | macOS | none |
| Quit before acknowledgment → original ID on stderr, one submission, exact-lookup recovery; blocked second prompt names the pending ID | `acp_quit_before_ack`; `fixture-pre-ack-r8.log`; RED `fixture-pre-ack-r7.log` | e2e fixture | macOS | forced termination by editor and editor stderr delivery explicitly out of pilot scope |
| Broken stdout pipe → exit without duplicating admission, stderr recovery hint | `cmd/arclet/acp_test.go:TestACPRecoveryWhenTerminalWriteFails` + smoke broken-stdout case; RED `fixture-acp-terminal-write-red.log`, `fixture-acp-sigpipe-red.log` | unit + e2e fixture | macOS | "successful pipe write ≠ editor acknowledgment" remains a documented limit |
| No `loadSession` advertised; no streaming claimed from final-only update | `acp_client` asserts `loadSession` absent and exactly one final update per turn | e2e fixture | macOS | actual `session/load` replay is backlog B1 — none |

### `docs/plans/terminus-parity-inventory.md` (cutover checklist — decision aid)

| Checklist row | Current proof | Gap |
|---|---|---|
| Talk/leave/reopen/recover | macOS loopback receipts only | Linux real turn + authorized route (C1/C2): **none** |
| Work from T3 Code | ACP text pilot against fixture | real T3 `acpRegistry` client (B2): **none** |
| Tools + working context | engine replay proven; openai client rejects tool wire; note+skill proven | model tool round trip + bounded built-ins (A1/A2): **none** |
| Expected destination | no messaging adapter | B6: **none** |
| Due job without open chat | engine sleep/signal primitives proven | operator scheduler (B7): **none** |
| History + safe switch-back | P9 importer specified | `arclet import hermes` (D1/D2): **none** |

## 9. Backlog rows A1–E5 → current coverage

Open backlog rows are gaps by definition; listed for traceability. **Partial** rows and their proof: A1 (engine intent/replay per P2: `TestReplay`/`TestKill9`; model tool wire: none) · A2 (bounds patterns exist only for skills/secrets: `skill_test.go`, `store_test.go`; no built-in tools) · A3 (engine `Sleep`/`Signal` + bind hash: `TestSignals`, `TestKill9` approval; CLI/TUI/ACP `session/request_permission`: none) · A8 (`Spawn` + parent settlement: `TestCrashLimit`; kill-9-mid-child parent-settles-once specifically: not tested) · A10 (image prompt refused: `acp_smoke`; admitted-when-advertised: none) · A11 (measured, unexplained, macOS only: `s1`) · B4 (PTY basics + control-char stripping; picker/Markdown/multiline: none) · B7 (engine primitives; scheduler: none) · C5 (S3 subset) · C6 (backup/restore drill core) · D3 (session note + one static skill; cross-session memory/catalog: none) · D5 (inventory document exists; not a test). All remaining rows (A4–A7, A9, B1–B3, B5, B6, C1–C4, C7–C10, D1, D2, D4, D6, E4, E5): **none**. E2 = lane W1 security (separate). E3 = per-lane reviews documented in `docs/spikes/2026-11-19-local-preview/README.md` (R7 verdict, R8 delta, ACP rechecks).

## 10. Top 15 gaps, ranked by risk to a durable, usable system

1. **Linux runtime proof (C1 — the cutover host class).** Every receipt is macOS; the deployment target is Linux amd64. A scheduling or path assumption that differs on Linux invalidates all of the above. *Proposed test:* run `docs/spikes/2026-11-19-s1-engine/run.sh` and `run-fixture.sh` in the MacBook Linux VM; same green criteria, plus one real `kill -9` mid-turn recovery on Linux; receipt under `docs/spikes/<date>-linux/`.
2. **Committed-data durability under real fsync / host crash.** All crash evidence uses `fsync=off` scratch clusters and process kills; a power loss or postmaster crash is unproven. *Proposed test:* S1-kill suite variant against a cluster with default `fsync=on`: SIGKILL the postmaster (and, in a VM, the host) mid-commit; assert the last committed reply survives, the uncommitted buffer is lost within the documented bound, and no admission duplicates.
3. **Schema compatibility and versioned migrations (A7, P4 rule 1, S4.8 subset).** No `schema_version`, no refusal to serve an incompatible DB — the first schema change after ships can strand every existing install with no rollback. *Proposed test:* `arclet init` + `schema_version` row; a binary older than the DB refuses in `serve` before creating any socket (exit ≠ 0, no `gateway.sock`); additive-DDL fixture where the new binary writes, the old binary resumes per the compat contract or refuses loudly.
4. **Durable Stop/cancel of the exact admission (A5).** A stalled provider leaves a permanently pending turn; users have no cancel. *Proposed test:* engine cancel task type: cancel an admission blocked on a held stream gate → task ends `cancelled`, no reply entry committed, crash count unaffected; second cancel of the finished turn is a no-op; e2e via ACP `session/cancel` in the smoke.
5. **Live streaming to clients + reopen replay (A4, B1, P2 publishing).** Clients see nothing until commit; ACP advertises no `loadSession`, so an editor reopen shows empty history — unusable for real sessions. *Proposed test:* PTY/ACP fixture asserting ≥3 incremental `agent_message_chunk` updates arrive before `end_turn` for a slow 8 KiB stream; then `session/load` replays the same committed items once, in order, with no duplicates after a reconnect.
6. **Model tool-call loop and built-in tools (A1, A2).** The provider adapter rejects tool deltas; there is no read/list/search tool, so arclet cannot act as an agent. *Proposed test:* fixture provider emits one `tool_calls` delta → engine loop commits intent with op key, executes a bounded `read_file` fixture tool, feeds the result back, commits the final answer; plus `skill_test.go`-style refusal tests for path escape, symlink, oversize, and timeout.
7. **Approval flow to real clients (A3).** Engine signals are proven; no client can receive or answer a permission request. *Proposed test:* e2e fixture where a tool task emits a permission request with its bind hash; a stale/foreign hash answer is rejected; gateway restart mid-wait, then a correct approval completes the turn.
8. **Race-detector runs and kill soak (E4, E5).** No `-race` receipt exists; kill tests are single-shot per scenario. *Proposed test:* add `go test -race ./...` to the MacBook gate; a loop that runs the `TestKill9` scenarios N=50 iterations with randomized kill points across tool/stream/approval phases, asserting no duplicate admission and no lost committed reply per iteration.
9. **Crash-count reset on phase advance (P2) and no-tx-across-waits assertion (P2).** Small but load-bearing invariants currently proven only indirectly. *Proposed test:* two-engine unit/DB tests: crash twice, complete a phase, assert `crash_count=0` and attempt sequence; during a gated tool wait, query `pg_stat_activity`/`pg_locks` to assert no transaction of this session holds the lease row.
10. **Real hosted route + secret scope binding (C2, P9 resolution scope).** Only fixture tokens; the operator's authorized 9router route and per-agent scope are unproven. *Proposed test:* operator-approved route e2e on Linux asserting a real committed turn with the key absent from logs and DB plaintext (extend the `latest` plaintext scan to gateway stderr/stdout); scope test: second agent blocked from resolving a first agent's secret name.
11. **Service supervision (C3).** No systemd/launchd units: a crashed gateway stays down. *Proposed test:* install the systemd user unit on Linux, `kill -9` the gateway, assert supervisor restarts it and a queued turn completes; `systemctl stop` drains within the deadline (extend S4.4 evidence).
12. **S3 remainder: keeper fail-closed locks, real bundle, backup perms/off-host (C5, C6, S3.3/3.4/3.7/3.8).** *Proposed test:* bundle build loading pgvector + pg_trgm and restoring a dump using them; second-keeper `flock` refusal; backup dir read attempt as a second OS user fails; client-side-encrypted upload round trip where the object is unreadable without the key.
13. **Web UI S5 gate (B5).** v1 front door per D8 with an entirely unproven security surface; ship-blocking for any exposure beyond loopback. *Proposed test:* implement the S5 checklist as a `preview-web-smoke.py` in the same style: foreign Host 400, CSRF-less POST 403, replayed login code refused, `GET /login` no-op, proxy-only socket, canonical `Forwarded` or 400, XSS inert rendering.
14. **Context management beyond the 64 KiB budget (A6).** Long sessions hit the budget with no compaction; risk of silent truncation or refusal with no recovery. *Proposed test:* fixture session exceeding the budget with compaction implemented as a durable task: assert the session keeps answering, the compaction task survives restart (checkpoint/replay), and no history is dropped without a committed summary entry.
15. **Hermes import dry-run/apply (D1, first half of D2).** Cutover dependency, currently vaporware. *Proposed test:* fixture operator snapshot on a disposable copy: `arclet import hermes` dry-run leaves source bytes hash-identical; apply twice is idempotent (same row counts/ids); imported sessions read via `arclet history` as finished, non-resumable.

---

*Method note:* rows cite only tests present at `2c1bd3e` and receipts listed in the three spike READMEs. RED receipts referenced above: `fixture-acp-red.log`, `fixture-acp-boundary-red.log`, `fixture-acp-terminal-write-red.log`, `fixture-acp-sigpipe-red.log`, `fixture-pre-ack-r7.log`, `fixture-request-lookup-red.log`, `fixture-tui-admission-red.log`, `fixture-session-discovery-red.log`, `fixture-vet-red.log`. This document itself is unverified by any test — it is an audit of tests.

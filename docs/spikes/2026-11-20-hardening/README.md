# Wave 1 hardening — backlog E2

Base: `integration/w1` at `b1bdaf1d368e3c5369fad0d6e70cd5627ff7350c`. Findings: `origin/lane/security:docs/plans/security-review-2c1bd3e.md`. Verification used only the shared MacBook gate, an isolated PostgreSQL 18.7 instance, and a synthetic loopback provider.

| Receipt | Workspace / exit / SHA-256 | Result |
|---|---|---|
| [RED](red.log) | `WbSVb2` / 1 / `62528cdae57982655a0aeb15b2fc4ffbf082fed8274956b58329cef6d3e7f062` | Seven new Go test groups failed on unchanged product code; the custom runner continued and the CLI smoke failed on plaintext-secret startup. Source checks record the missing exact query, socket creation mask, and scan. |
| [Module update](modules.log) | `sUxUkR` / 0 / `c0654c2f0ca1e722a02169813a2e4fd918521b462aec8b440bd93bda27fa71d7` | MacBook `go get` / `go mod tidy`; the copied manifests matched the final hashes on lines 16–17. The new modules require Go 1.26. |
| [First GREEN attempt](green-1-toolchain.log#L911) | `aUGY47` / 1 / `b4f2522a7d4b2b90da5b7b416631cbae148af191494f69f43dd51e9212df2c56` | The scan stopped the gate: 31 reachable standard-library advisories under Go 1.26.0. |
| [GREEN](green.log) | `T53IOu` / 0 / `7bf36a909926e1e9575af9813eed225da925d122f898dcf017d2694b3090f9b1` | Go 1.26.11: format, module verification, vulnerability scan, vet, 55 top-level tests and 140 subtests passed, two top-level skips (`TestHelperProcess`, `TestS2Memory`); CLI build and full combined smoke passed. |

| Review ID | Change and check | RED → GREEN |
|---|---|---|
| SR-01 | [Gateway startup](../../../cmd/arclet/main.go#L346) refuses a named secret on HTTP unless the opt-in is `1`. [Preview smoke](../../plans/preview-smoke.py#L482) checks empty and `true` both refuse before a socket or provider call, then runs authenticated turns with `1`. | [Startup did not refuse](red.log#L479) → [exact opt-in smoke](green.log#L455) |
| SR-02 | [`Connect`](../../../internal/engine/engine.go#L58) checks the effective pgx TLS policy for the primary and all fallbacks. `TestConnectTransport` covers URL/keyword DSNs with no connection: Unix, loopback, unverified remote, both verified modes and mixed hosts. | [Five unverified configurations accepted](red.log#L268) → [13 cases passed](green.log#L257) |
| SR-04 | [`historyRows`](../../../cmd/arclet/import.go#L78) uses an exact native `(session_id, request_id)` lookup without the list `OR`, preserves archived lookup, the list union, and `turnStateSQL`. [DDL](../../../internal/engine/schema.sql#L149) adds the task index; `TestTaskHistoryIndex` and `TestReadySessionsBound` check it and the 256-row cap. The smoke also recovers an [old native turn](../../plans/preview-smoke.py#L718) beyond the list cap and verifies archive and cancellation behavior. | [Old SQL](red.log#L4), [300 returned and index absent](red.log#L285) → [bound/index](green.log#L273), [full smoke](green.log#L460) |
| SR-05 | [`show`](../../../cmd/arclet/main.go#L235) sanitizes state/request, and chat does not wait on invalid IDs. The [submission CHECK](../../../internal/engine/schema.sql#L151) accepts ASCII letters/digits, `_`, `:`, `-`, 1–80 bytes. `TestShowSanitizesStateAndRequest`, `TestChatSkipsInvalidHistoryRequest`, and `TestSubmissionRequestIDConstraint` check all three layers. | [CLI failures](red.log#L50), [CHECK violations absent](red.log#L291) → [CLI](green.log#L46), [CHECK](green.log#L277), [schedule smoke](green.log#L468) |
| SR-08 | [`Connect`](../../../internal/engine/engine.go#L71) pins `search_path`; [schema initialization](../../../internal/engine/schema.sql#L153) restores the pinned path after DDL. No PostgreSQL runtime tables needed qualification: unqualified names in queries are CTEs, target-table references or catalog/SQLite objects. `TestConnectPinsSearchPath` checks the server's value despite a DSN override; the full smoke runs init, schedule, import and stream paths. | [`public` in the session](red.log#L283) → [`pg_catalog` test](green.log#L271), [combined smoke](green.log#L460) |
| SR-10 | [Manifest](../../../go.mod) pins `x/text v0.44.0` and `x/crypto v0.59.0`; [runner](../2026-11-19-local-preview/run-fixture.sh#L4) runs `govulncheck v1.10.0` on Go 1.26.11. | [Old pins and no scan](red.log#L7) → [upgrades](modules.log#L11), [`No vulnerabilities found.`](green.log#L41) |
| SR-11 | [`serve`](../../../cmd/arclet/main.go#L424) uses umask `0077` around bind and restores it immediately; `chmod 0600` still sets the final mode. | [Bind then chmod, no restrictive mask](red.log#L5) → [0600 after startup](green.log#L456); the pre-chmod interval is source-verified only. |
| SR-03, SR-06, SR-07, SR-09 | [Backlog E](../../plans/backlog.md#L70); SR-09 is a [precondition on A3](../../plans/backlog.md#L13). | Deferred; no implementation or runtime tests. |

**ID compatibility.** CLI chat, TUI, and ACP produce 32-digit hex IDs; direct gateway POST validates 1–64 letters/digits/underscore/dash. Engine submission has one SQL writer, `submitTx`; the scheduler calls it with `sched-<id>-<unix>`, including negative timestamps, and existing internal callers and fixtures use compatible IDs. The importer writes `hermes_message`, not `submission`; `hermes:<n>` is a synthetic lookup ID and matches the new grammar anyway. The appended DDL applies to new databases. Existing preview databases are not migrated here (A7).

**Limits.** DSN cases check the parsed policy, not a remote TLS handshake. `localhost` assumes trusted host resolution. pgx treats `sslrootcert=system` as `verify-full` and `require` with a CA file as `verify-ca`; the guard uses that effective verification rather than reparsing pgx's DSN input. No Linux runtime, hosted provider, production system, scheduler fairness, query-plan benchmark, or socket creation race was tested. SR-04's retention follow-up remains with A6/A7.

## Replay

Run from the checkout root. Replay RED at `9e17811` and GREEN at the lane head. To replay the module upgrade, use the module runner from this lane with the pre-upgrade `go.mod` and `go.sum` from `9e17811` in a disposable checkout. `gate.sh` in a receipt is the transferred runner (custom in RED and module update; otherwise byte-for-byte `run-fixture.sh`). Pick fresh output paths when replaying.

```sh
D=docs/spikes/2026-11-20-hardening
I=docs/spikes/2026-11-20-import/hermes-schema.sql
F=docs/spikes/2026-11-19-local-preview/run-fixture.sh
python3 scripts/macbook-gate.py --runner "$D/run-red.sh" --include "$I" --include "$F" --out "$D/red.log" --timeout 185
python3 scripts/macbook-gate.py --runner "$D/update-modules.sh" --out "$D/modules.log" --timeout 160
python3 scripts/macbook-gate.py --include "$I" --out "$D/green.log" --timeout 235
```

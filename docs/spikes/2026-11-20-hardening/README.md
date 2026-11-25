# Wave 1 hardening — backlog E2

Base: `integration/w1` at `b1bdaf1d368e3c5369fad0d6e70cd5627ff7350c`. Findings: `origin/lane/security:docs/plans/security-review-2c1bd3e.md`. Verification used only the shared MacBook gate, an isolated PostgreSQL 18.7 instance, and a synthetic loopback provider.

| Receipt | Workspace / exit / SHA-256 | Result |
|---|---|---|
| [RED](red.log) | `WbSVb2` / 1 / `62528cdae57982655a0aeb15b2fc4ffbf082fed8274956b58329cef6d3e7f062` | Seven new Go test groups failed on unchanged product code; the custom runner continued and the CLI smoke failed on plaintext-secret startup. Source checks record the missing exact query, socket creation mask, and scan. |
| [Module update](modules.log) | `sUxUkR` / 0 / `c0654c2f0ca1e722a02169813a2e4fd918521b462aec8b440bd93bda27fa71d7` | MacBook `go get` / `go mod tidy`; the copied manifests matched the final hashes on lines 16–17. The `go` line moved to 1.26 because Go 1.25 is out of support since 1.27 shipped (2026-08-19); older module versions meeting SR-10 would still build on 1.25. |
| [First GREEN attempt](green-1-toolchain.log#L911) | `aUGY47` / 1 / `b4f2522a7d4b2b90da5b7b416631cbae148af191494f69f43dd51e9212df2c56` | The scan stopped the gate: 31 reachable standard-library advisories under Go 1.26.0. |
| [GREEN](green.log) | `T53IOu` / 0 / `7bf36a909926e1e9575af9813eed225da925d122f898dcf017d2694b3090f9b1` | Go 1.26.11: format, module verification, vulnerability scan, vet, 55 top-level tests and 140 subtests passed, two top-level skips (`TestHelperProcess`, `TestS2Memory`); CLI build and full combined smoke passed. |

| Review ID | Change and check | RED → GREEN |
|---|---|---|
| SR-01 | [Gateway startup](../../../cmd/arclet/main.go#L348) refuses a named secret on HTTP unless the opt-in is `1`. [Preview smoke](../../plans/preview-smoke.py#L482) checks empty and `true` both refuse before a socket or provider call, then runs authenticated turns with `1`. | [Startup did not refuse](red.log#L479) → [exact opt-in smoke](green.log#L455) |
| SR-02 | [`Connect`](../../../internal/engine/engine.go#L58) checks the effective pgx TLS policy for the primary and all fallbacks. `TestConnectTransport` covers URL/keyword DSNs with no connection: Unix, loopback, unverified remote, both verified modes and mixed hosts. | [Five unverified configurations accepted](red.log#L268) → [13 cases passed](green.log#L257) |
| SR-04 | [`historyRows`](../../../cmd/arclet/import.go#L78) uses an exact native `(session_id, request_id)` lookup without the list `OR`, preserves archived lookup, the list union, and `turnStateSQL`. [DDL](../../../internal/engine/schema.sql#L149) adds the task index; `TestTaskHistoryIndex` and `TestReadySessionsBound` check it and the 256-row cap. The smoke also recovers an [old native turn](../../plans/preview-smoke.py#L718) beyond the list cap and verifies archive and cancellation behavior. | [Old SQL](red.log#L4), [300 returned and index absent](red.log#L285) → [bound/index](green.log#L273), [full smoke](green.log#L460) |
| SR-05 | [`show`](../../../cmd/arclet/main.go#L235) sanitizes state/request, and chat does not wait on invalid IDs. The [submission CHECK](../../../internal/engine/schema.sql#L151) accepts ASCII letters/digits, `_`, `-`, 1–64 bytes, exactly what `validID` accepts (`hermes:<n>` is an archive lookup, never a submission). `TestShowSanitizesStateAndRequest`, `TestChatSkipsInvalidHistoryRequest`, and `TestSubmissionRequestIDConstraint` check all three layers. | [CLI failures](red.log#L50), [CHECK violations absent](red.log#L291) → [CLI](green.log#L46), [CHECK](green.log#L277), [schedule smoke](green.log#L468) |
| SR-08 | [`Connect`](../../../internal/engine/engine.go#L73) pins `search_path`; [schema initialization](../../../internal/engine/schema.sql#L153) restores the pinned path after DDL. No PostgreSQL runtime tables needed qualification: unqualified names in queries are CTEs, target-table references or catalog/SQLite objects. `TestConnectPinsSearchPath` checks the server's value despite a DSN override; the full smoke runs init, schedule, import and stream paths. | [`public` in the session](red.log#L283) → [`pg_catalog` test](green.log#L271), [combined smoke](green.log#L460) |
| SR-10 | [Manifest](../../../go.mod) pins `x/text v0.44.0` and `x/crypto v0.59.0`; [runner](../2026-11-19-local-preview/run-fixture.sh#L4) runs `govulncheck v1.10.0` on Go 1.26.11. | [Old pins and no scan](red.log#L7) → [upgrades](modules.log#L11), [`No vulnerabilities found.`](green.log#L41) |
| SR-11 | [`serve`](../../../cmd/arclet/main.go#L424) uses umask `0077` around bind and restores it immediately; `chmod 0600` still sets the final mode. | [Bind then chmod, no restrictive mask](red.log#L5) → [0600 after startup](green.log#L456); the pre-chmod interval is source-verified only. |
| SR-03, SR-06, SR-07, SR-09 | [Backlog E](../../plans/backlog.md#L70); SR-09 is a [precondition on A3](../../plans/backlog.md#L13). | Deferred; no implementation or runtime tests. |

**ID compatibility.** CLI chat, TUI, and ACP produce 32-digit hex IDs; direct gateway POST validates 1–64 letters/digits/underscore/dash. Engine submission has one SQL writer, `submitTx`; the scheduler calls it with `sched-<id>-<unix>`, including negative timestamps, and existing internal callers and fixtures use compatible IDs. The importer writes `hermes_message`, not `submission`; `hermes:<n>` is a synthetic lookup ID and matches the new grammar anyway. The appended DDL applies to new databases. Existing preview databases are not migrated here (A7).

**Limits.** DSN cases check the parsed policy, not a remote TLS handshake. `localhost` assumes trusted host resolution. pgx treats `sslrootcert=system` as `verify-full` and `require` with a CA file as `verify-ca`; the guard uses that effective verification rather than reparsing pgx's DSN input. No Linux runtime, hosted provider, production system, scheduler fairness, query-plan benchmark, or socket creation race was tested. SR-04's retention follow-up remains with A6/A7.

## Replay

Use disposable checkouts: replay RED at `9e17811` and GREEN at `9f3710b`, not on a newer branch. RED rewrites a command in that revision's self-contained `run-fixture.sh`; it does not work with the later shared-gate wrapper. To replay the module upgrade, use the module runner from this lane with the pre-upgrade `go.mod` and `go.sum` from `9e17811`. `gate.sh` in these historical receipts is the transferred runner (custom in RED and module update; otherwise byte-for-byte `run-fixture.sh`). Pick fresh output paths when replaying.

```sh
D=docs/spikes/2026-11-20-hardening
I=docs/spikes/2026-11-20-import/hermes-schema.sql
F=docs/spikes/2026-11-19-local-preview/run-fixture.sh
python3 scripts/macbook-gate.py --runner "$D/run-red.sh" --include "$I" --include "$F" --out "$D/red.log" --timeout 185
python3 scripts/macbook-gate.py --runner "$D/update-modules.sh" --out "$D/modules.log" --timeout 160
python3 scripts/macbook-gate.py --include "$I" --out "$D/green.log" --timeout 235
```

## Review fixes (hardening review v1: GO WITH FIXES)

| Finding | Change | Proof |
|---|---|---|
| H-1: `ReadySessions LIMIT 256` ordered by name could starve later sessions | batch ordered by the session's oldest waiting task (`GROUP BY session_id ORDER BY min(id)`) | `TestReadySessionsBound` now creates sessions in reverse name order; RED: `oldest ready work first = s-100, want s-399` |
| H-2: CHECK allowed `:` and 80 bytes, wider than any producer | `^[A-Za-z0-9_-]{1,64}$`, identical to `validID` | `TestSubmissionRequestIDConstraint`; RED: `hermes:42` and a 65-byte ID were accepted |
| H-3: clean scan only holds for Go 1.26.11 | `toolchain go1.26.11` in `go.mod`; README and install guide say 1.26.11+ | gate (`go mod verify`, scan) |
| H-4: SR-02 refusal hidden behind a generic error | exported `engine.ErrInsecureTransport` (fixed text, no DSN) passed through by `serve`/`init`/`secrets` and `import` | source |
| H-5 | anchors corrected; Go 1.25 reason stated | — |

| Receipt | Result |
|---|---|
| [review-fixes-red.log](review-fixes-red.log) | `9f3710b` code with the new `hardening_test.go`, only the two changed tests: exit 1, failures as above. sha256 `986b61adcbc08903defe2f9bdd04bead1aa3e1f2a2ab292ca0949bbf8a40eb44` |
| [review-fixes-green.log](review-fixes-green.log) | fixed tree, full gate: exit 0, 55 top-level / 140 subtests PASS, 2 skips, 0 FAIL, `No vulnerabilities found.`, all 35 input pins match, full smoke PASS. sha256 `0c9e6c78ef328eaa075d18c5fc0492c6e52dad6c8f1964a01c93968e4e9e41c9` |

# Lane tools: model tool-call loop + read-only tools (backlog A1, A2 read-only)

Base `spike/s1-engine` @ `2c1bd3e`. All runs on the MacBook through `scripts/macbook-gate.py` (shared lock, disposable PostgreSQL 18.7). Each receipt lists the SHA-256 of every shipped input.

| Receipt | Inputs | Result |
|---|---|---|
| [unit-red.log](unit-red.log) | Unchanged `2c1bd3e` production code + this lane's final test files (`tools_test.go`, `client_test.go`, `turn_tools_test.go`; hashes match GREEN). Runner: [run-unit-red.sh](run-unit-red.sh) (no vet) | **FAIL** as intended: `internal/tools` and `internal/engine` do not build (no `ReadOnly`, no `MaxToolSteps`); `internal/openai` fails `TestToolWire`, `TestToolCallsAfterFailure` and 13 new `TestStreamFailures` tool cases (the old adapter rejects every tool delta). |
| [fixture-tools-smoke-red.log](fixture-tools-smoke-red.log) | Unchanged `2c1bd3e` Go code + this lane's final `preview-smoke.py` (hash `0784e46c…` = GREEN). `--red` (no vet/test) | **FAIL** at the new tool round trip: `Arclet: error: openai: HTTP 400` (the stub rejects a request without `tools`). All earlier smoke phases pass. |
| [fixture-tools-green.log](fixture-tools-green.log) | Lane head. Full gate: gofmt, `go mod verify`, `go vet`, `go test -v -count=1 ./...`, build, `preview-smoke.py` | **PASS**: 55 top-level tests + 136 subtests, 3 skips (`TestHelperProcess`, `TestTurnHelperProcess` — helper children only; `TestS2Memory` opt-in), 0 failures. Smoke prints `PASS: model tool round trip: two read_file intents, escape refused, final answer in history`. |

## What GREEN proves

- **Adapter** (`internal/openai`): sends `tools`; replays assistant `tool_calls` and `tool` results; accumulates streamed `tool_calls` deltas by index (split arguments, id/name fixed once). Refuses: missing/gapped index, changed id/name, missing id/name, non-`function` type, non-JSON arguments, >4 calls per step, >16 KiB arguments per call, `tool_calls` finish without calls, legacy `function_call`, and tool calls from a stream without `[DONE]` (no calls are reported unless the stream completed). Errors do not echo provider/prompt content.
- **Turn loop** (`internal/engine`): model → calls → one child `tool` task per call (intent committed by the existing `runTool`, op key `session:child_id`) → results → model again, each step a committed phase of the turn task. Tools without a schema are not offered and a call to one returns `{"error":"tool not offered"}` without running. Bounds: 8 tool steps per turn (`TestTurnToolStepLimit`: 9 model requests, then an error result), 64 KiB per tool result, 256 KiB tool context. A turn's child runs before any later turn (`TestTurnToolOrderingBeforeLaterTurn`).
- **Replay inside a turn**: result commit lost (`TestTurnToolLostResult`) and real `kill -9` of the gateway process mid-tool (`TestTurnKill9`): a `safe` tool reruns once with the same operation key; an `unsafe` tool is not rerun and the model's next step receives `{"interrupted":true,…}`. In both, the recovering gateway makes exactly one more model request and the turn commits exactly one `answer` entry.
- **Read-only tools** (`internal/tools`, all `Replay: "safe"`, version 1): `read_file` (1 MiB file cap, 16 KiB/2000-line window, binary refused), `list_dir` (200 entries), `search` (substring or RE2, 100 matches, 200-byte lines, 5 s timeout, skips `.git`, symlinks and binary). Confinement via `os.Root` + `filepath.IsLocal`: refused `..`, absolute paths, symlink to a file or directory outside, symlink to `/dev/null`; FIFO opened non-blocking and refused as not regular; errors never contain outside content or host paths. A workspace that contains `ARCLET_HOME` (and so the key) is refused at startup.
- **End to end**: built binary with `ARCLET_WORKSPACE` set; the stub model streams two `read_file` calls (one split across frames, one `../outside.txt`); its second request carries both results in order (file content; escape refused, without the outside text); `arclet history` shows `You: read-notes / Arclet: amber`; PostgreSQL holds two `read_file:safe` intents.

## Not verified

- A real model (Qwen/hosted) choosing tools; only the fixture stub.
- `kill -9` while the *model* step of a tool turn streams (covered for plain model calls by `TestKill9`; the turn reuses the same `streamModel`).
- Linux runtime (macOS only). `O_NONBLOCK`/`os.Root` behavior on Linux is expected to match but was not run.
- Clients: TUI/ACP show a tool turn as pending until its final answer; intermediate assistant text of a tool step is written to `live` like any stream (relevant to the stream lane's deltas).
- Tool traffic of earlier turns is not replayed into later turns' context (only the final answers).

## Merged onto wave-1 base (`66b5bd1`)

Only conflict: `preview-smoke.py` (stream Stop section and tool round trip both kept). [merged-66b5bd1.log](merged-66b5bd1.log): full MacBook gate exit 0, 81 top-level / 162 subtests PASS, 3 skips, 0 FAIL, 15 smoke PASS, no vulnerabilities. sha256 `6d75008fce46a1b5bf369f042ead7794e9c6ddf996c9051c0fd8bae4ea8a6802`

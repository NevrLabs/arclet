# ACP session reopen verification (B1)

Both runs used the default MacBook gate, Go 1.26.11 on darwin/arm64, disposable PostgreSQL 18.7, and a loopback provider stub. The gate ships the synthetic Hermes SQL fixture automatically. Its `gate.sh` pin is the shipped copy of [`run-fixture.sh`](../2026-11-19-local-preview/run-fixture.sh).

| Receipt | Workspace | Exit | SHA-256 |
|---|---|---:|---|
| [RED](red.log) | `arclet-gate.QC5e6u` | 1 | `61cfd700b6e2ed275bb6bd8b4eb023d45e5f6e9680e196bfb799f7dcb0444136` |
| [GREEN](green.log) | `arclet-gate.Ne8zsM` | 0 | `f4a4380e936a2991865d2326db06fc73a5bbf160a1e9fbdef353560b4dd7a97b` |

```sh
# RED: checkout 4f91452342f17a1ceec88e45c7e53c4e2c836c84 (test-only)
python3 scripts/macbook-gate.py --out docs/spikes/2026-11-21-acpload/red.log
# GREEN: implementation present (receipt pins the working-tree inputs)
python3 scripts/macbook-gate.py --out docs/spikes/2026-11-21-acpload/green.log
```

RED: the three load tests got JSON-RPC `-32601` instead of replay, not-found, and the original recovery ID respectively. The fourth test found neither discovery capability. The fixture runner stopped at the Go suite, before build or smoke.

GREEN: format, dependency verification, vulnerability scan, vet, Go suite (71 top-level passes, 142 subtest passes, two skips: `TestHelperProcess` and `TestS2Memory`), build, and socket smoke passed. The RED tests originally expected an empty load result; GREEN asserts the success metadata used to unlock prompting only after the response write.

- `TestACPLoadReplayAndContinue`: ordered archive and native chunks before the response, repeat load refused without re-emitting history, then exactly one new prompt admitted.
- `TestACPLoadUnknownDoesNotOpenSession`: missing session returns `-32002`, cannot be prompted, and differs from a known empty session.
- `TestACPLoadUnresolvedBlocksPrompt`: reports `pending-id` in load metadata and later prompt refusal, without provisional or cancelled reply text or another admission.
- `TestACPLoadAndListRequireRequestID`: advertised methods ignore missing and null IDs at ingress without gateway reads.
- `acp_load_smoke`: `PASS: ACP listed sessions and replayed all 18 CLI turns plus imported history once in order`. Real stdio and owner socket, no provider calls or new session IDs from load/list. The existing Stop, frame limit, and broken-stdout checks also passed.

Not verified: real T3 editor rendering, Linux runtime, stalled replay at the 128-session cap, or concurrent external writes during replay. Replay is not a database-wide snapshot or an editor delivery acknowledgment.

## Independent review follow-up

GLM Flash reviewed `ced44623991a33e009a1555b5546c66e06ebf78a`: **GO WITH FIXES**, three missing tests and no production changes required. The new tests cover a page-two failure (partial replay requires reconnect; no repeat replay or prompt admission), an oversized page (internal error before replay), and Stop during and after load (no cancel scheduled for a recovered turn).

All three passed in [the MacBook run](review-macbook-fd-limit.log) at the reviewed revision plus the two test edits. All 38 source and fixture pins matched. The full gate exited `1`: PostgreSQL reported `Too many open files in system`, database tests failed, and build/smoke did not run. A follow-up read showed 122,716 of 122,880 system-wide file slots in use, so the gate was not retried. That attempt was neither a product RED nor a full GREEN.

After increasing MacBook file-descriptor headroom, the [full rerun](review-green.log) in `arclet-gate.MPIyBY` exited `0`: 74 top-level tests, 144 subtests, two expected skips, and 15 smoke checks. All 39 pins (including the runner) match; receipt SHA-256 `e735029e378d6e3e51681f39e2923a724634afd55ad66ee3f7458a1d84a7003f`. Real T3 editor acceptance is still pending.

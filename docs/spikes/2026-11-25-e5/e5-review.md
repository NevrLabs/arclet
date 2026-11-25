# E5 crash/kill-9 soak re-run — independent exact-byte evidence review

- Role: review sub-agent; test-only lane, no product change. Checkout `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471` (matches the baseline claimed at [README.md:7](README.md:7)). Read-only except this file; no gates run.
- Method: every pinned input re-hashed before review; receipt censuses and pin maps parsed mechanically (not from prose); the pre-correction harness bytes were recovered, hash-verified and traceback-anchor-verified before diffing.

> STATUS: COMPLETE

## Binding audit

All pins equal the brief's values — verified by `sha256sum` before any other step:

| Input | sha256 (prefix) | Status |
| --- | --- | --- |
| [soak.py](../../plans/soak.py) | `8bc9b3f9…bbc7be` | OK |
| [run-soak.sh](run-soak.sh) | `3cf3eb6b…44574c3` | OK |
| [README.md](README.md) | `68d1a8df…57e401a` | OK |
| [e5-red.log](e5-red.log) | `2a2c2570…96ebcebc` | OK |
| [e5-continuous-200.log](e5-continuous-200.log) | `3f1827dc…21e65d2` | OK |
| [e5-continuous-200-retry1.log](e5-continuous-200-retry1.log) | `2fc73e4f…36e0cb6d27` | OK |
| [e5-continuous-seed7.log](e5-continuous-seed7.log) | `c3686d5f…66268c2fb` | OK |
| [fair-drive-design.md](../../plans/fair-drive-design.md) | `9c79646d…` | OK |
| lane history soak.py (`/home/rpw/work/arclet-lane-soak/docs/plans/soak.py`) | `483ed39e…` | OK |
| lane history failure log (`…/2026-11-21-soak/soak-continuous-failure.log`) | `e4401097…` | OK |
| product `cmd/arclet/main.go` / `internal/engine/engine.go` / `internal/engine/conversation.go` | `83462d9e…` / `a38c7bf6…` / `2248cc58…` | OK (on disk at bind time; see N1) |

Concurrency note (N1): during the review window the concurrent F6 lane moved `cmd/arclet/main.go` (`83462d9e…`→`3e51d47d…`), `internal/engine/migrate.go` (`8d84a5bf…`→`4af37c01…`) and `docs/plans/preview-smoke.py` (`55b3f6ec…`→`8a60a32d…`) past the receipt pins. At bind time all three expected product pins matched the working tree. The receipts remain internally consistent evidence of their pinned bytes; this is the product drift the brief declares expected, and it is not a finding against the soak.

## Criterion 1 — Port fidelity: PASS

`--continuous` is default-on ([soak.py:466](../../plans/soak.py:466)); the between-burst drain runs only under `--no-continuous` ([soak.py:410](../../plans/soak.py:410)–[411](../../plans/soak.py:411)). Continuous mode is per-iteration: post → random 0.02–0.45 s sleep → snapshot → SIGKILL → restart → snapshot → same-ID re-post ([soak.py:394](../../plans/soak.py:394)–[409](../../plans/soak.py:409)), with no settle wait and only the 90 s final drain after the loop ([soak.py:414](../../plans/soak.py:414)–[415](../../plans/soak.py:415)). That is exactly the flow of the original harness (`d2f34c7a…`, the checkout recorded at [soak-continuous-failure.log:1](/home/rpw/work/arclet-lane-soak/docs/spikes/2026-11-21-soak/soak-continuous-failure.log:1) whose header/census/failure lines 44/246/260 match this era): identical per-iteration sequence, no between-burst drain, one final drain. The lane's later bounded-burst pass drains unconditionally every 25 kills ([483ed39e soak.py:284](/home/rpw/work/arclet-lane-soak/docs/plans/soak.py:284)–[285](/home/rpw/work/arclet-lane-soak/docs/plans/soak.py:285)) and has no mode flag at all ([483ed39e soak.py:324](/home/rpw/work/arclet-lane-soak/docs/plans/soak.py:324)–[329](/home/rpw/work/arclet-lane-soak/docs/plans/soak.py:329)); the port preserves that behavior behind `--no-continuous` (the same `if not continuous and i % 25 == 0` gating exists verbatim in the pre-correction harness at `c4c60a33:390`). All four receipts printed `continuous=True` ([e5-red.log:100](e5-red.log:100), [e5-continuous-200.log:100](e5-continuous-200.log:100), [e5-continuous-200-retry1.log:100](e5-continuous-200-retry1.log:100), [e5-continuous-seed7.log:100](e5-continuous-seed7.log:100)) — the PASS receipts ran the original no-burst-settle mode.

## Criterion 2 — Oracle strength: PASS (strengthened, not weakened)

- Stable `(session, request, task)` identity: one submission carrying the exact request ID and `turn` kind per root ([soak.py:320](../../plans/soak.py:320)–[321](../../plans/soak.py:321)); task ID stable across restarts ([soak.py:322](../../plans/soak.py:322)); unexpected/duplicate root rejected ([soak.py:317](../../plans/soak.py:317)).
- No duplicate admission: re-admission rejected ([soak.py:322](../../plans/soak.py:322)); child dedupe on a `(kind, key)` tuple ([soak.py:308](../../plans/soak.py:308)–[309](../../plans/soak.py:309)); every previously-seen child must still be present ([soak.py:341](../../plans/soak.py:341)).
- No lost committed reply: a not-yet-done turn must have no answers and no prior commit ([soak.py:335](../../plans/soak.py:335)); the committed reply tuple must be identical in every later snapshot ([soak.py:333](../../plans/soak.py:333)); final drain must settle all pending work ([soak.py:348](../../plans/soak.py:348)–[349](../../plans/soak.py:349)).
- Stable answer/outbox IDs across restarts: exactly one answer with matching text and session and exactly one outbox row ([soak.py:329](../../plans/soak.py:329)–[331](../../plans/soak.py:331)); the full `(entry id, text, session, [outbox ids])` tuple is pinned by the committed-replay check ([soak.py:333](../../plans/soak.py:333)).
- Expired-lease bound: `RECONCILE_BOUND = 8` citing the design ([soak.py:23](../../plans/soak.py:23)); asserted per interrupted attempt as `0 ≤ latency < 8` **and** a strictly newer lease generation ([soak.py:268](../../plans/soak.py:268)); no running row may sit ≥ 8 s past expiry ([soak.py:271](../../plans/soak.py:271)–[274](../../plans/soak.py:274)); the dead owner's attempt and lease are captured after SIGKILL and before the replacement starts ([soak.py:230](../../plans/soak.py:230)–[236](../../plans/soak.py:236)); the post-restart snapshot precedes same-ID replay ([soak.py:408](../../plans/soak.py:408)).
- Negative control: deletes only the warm-up task's answer entry and outbox rows, leaving the `done` result ([soak.py:478](../../plans/soak.py:478)–[483](../../plans/soak.py:483)). The red receipt failed at exactly that oracle with the result intact and `answers: []` — `done turn lacks exactly one matching committed reply` (old line 309 = current [soak.py:329](../../plans/soak.py:329)), after the warm-up had already passed natural recovery ([e5-red.log:103](e5-red.log:103)) — and exited 1 as designed ([e5-red.log:116](e5-red.log:116)). Right oracle, right reason.
- Relative to the original oracle (`expired_seconds < 8` on running rows; [soak-continuous-failure.log:259](/home/rpw/work/arclet-lane-soak/docs/spikes/2026-11-21-soak/soak-continuous-failure.log:259)–[260](/home/rpw/work/arclet-lane-soak/docs/spikes/2026-11-21-soak/soak-continuous-failure.log:260)), this harness adds the per-attempt expiry-to-durable-observation measurement plus the fence-generation requirement — strictly stronger.

## Criterion 3 — The retry fix: PASS, byte-verified

The initial seed-66 failure is a harness classification issue, per the receipt text itself: in the final drain ([soak.py:415](../../plans/soak.py:415) equivalent, traceback `c4c60a33:395`), the pre-correction combined child assert (`unexpected/duplicate tool child`, `c4c60a33:281`) fired on task 462 — `kind: 'context_compact'`, parent 164, session `direct-2`, prompt `soak-direct-72`, state `ready`, `submissions: 0`, `requests: []`, `has_lease: false` ([e5-continuous-200.log:348](e5-continuous-200.log:348)–[349](e5-continuous-200.log:349), [354](e5-continuous-200.log:354)). It is not a duplicate admission (zero submissions), not a lost reply (no reply oracle fired; all 200 kill/restart cycles had already passed their snapshots — 200 `iteration=` lines), and not a lease-bound breach (census max 661.073 ms; the row has no lease). All 201 kills were done; the failure is purely the harness demanding that every child row be a tool child.

The pre-correction bytes (`c4c60a333740…`) are not in any git object, but survive as the staged copies in both MacBook gate workspaces (`/Users/rpw/work/arclet-gate.AtPxOz` and `.yNJp1U`); both hash `c4c60a33…`, and all six traceback line anchors (152, 281, 309, 395, 462, 474) match the exact source text the tracebacks display. The unified diff `c4c60a33 → 8bc9b3f9` contains exactly six hunks, all compaction-related:

1. +2 constants (`COMPACT_INSTRUCTION`, `SUMMARY`);
2. +5 in the provider fixture: serve the compaction summary request (asserting no tools, normal `stop` finish);
3. +2 in the census SQL: a `publications` subquery;
4. the child-branch split: lineage conjuncts retained under a dedicated assert; `context_compact` children keyed `(kind, task)` with a **new** done-oracle (`result == SUMMARY` ∧ `publications == 1`); tool children keep `kind == 'tool'` ∧ `tool == TOOL` ∧ `tool_prompt(prompt)` ([soak.py:294](../../plans/soak.py:294)–[307](../../plans/soak.py:307)); dedupe generalized from prompt-keyed to tuple-keyed (strictly stronger keying);
5. final census lists split by kind (the old `parent_id is not None` lumped compaction children into the tool count);
6. PASS line: `children` → `tool_children` plus new `compaction_children`/`publications` fields.

No other check changed: there is no hunk outside these regions, so `check_leases`, `RECONCILE_BOUND`, the warm-up, the kill loop, the argparse/mode wiring (`--continuous` default-on already in `c4c60a33:390/444`), and every identity/reply/lease oracle are byte-identical between the failed run and the retry. One oracle got stricter (tool result: substring-in-JSON → exact `[TOOL_RESULT]` equality, [soak.py:307](../../plans/soak.py:307)). The seed loop is byte-identical, so the workload, recovery bound and admission/reply assertions are unchanged — [README.md:18](README.md:18) is byte-proven, not just claimed. That the child is legitimate is evidenced by the same-seed runs: 98 compaction children each, all done with exactly one publication ([e5-continuous-200-retry1.log:430](e5-continuous-200-retry1.log:430)–[431](e5-continuous-200-retry1.log:431), [e5-continuous-seed7.log:431](e5-continuous-seed7.log:431)–[432](e5-continuous-seed7.log:432)).

## Criterion 4 — Census: PASS (reproduced from receipt text)

| Receipt | argv line | kills/restarts | admissions | done/cancel/fault | snapshots | reconciled | max ms | exit |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| [e5-red.log](e5-red.log) | :100 / :104 | 1 / 1 | 1 | — | 342 | 1 | 87.254 | 1 (expected) |
| [e5-continuous-200.log](e5-continuous-200.log) | :100 / :336 | 201 / 201 | 241 | — | 1,100 | 32 | 661.073 | 1 |
| [e5-continuous-200-retry1.log](e5-continuous-200-retry1.log) | :100 / :430–431 | 201 / 201 | 241 | 231 / 10 / 0 | 1,483 | 28 | 735.662 | 0 |
| [e5-continuous-seed7.log](e5-continuous-seed7.log) | :100 / :431–432 | 201 / 201 | 241 | 231 / 10 / 0 | 1,449 | 29 | 489.265 | 0 |

Identity arithmetic closes in both passes: direct 211 (= 200 randomized + warm-up + 10 cancels) + cli 10 + schedule 20 = 241; `interruptions` equals `reconciled` (28/28 and 29/29); tool children 50, compaction children 98, publications 98. kills=201 includes the warm-up kill, as disclosed at [README.md:7](README.md:7). All 89 reconciled observations across the four receipts are < 8000 ms, and each receipt's per-line latency maximum equals its census `max_reconcile_ms`. All values match the [README.md:9](README.md:9)–[14](README.md:14) table exactly.

## Criterion 5 — Pins: PASS

Product pins are identical in all four receipts ([e5-red.log:23](e5-red.log:23)/[:37](e5-red.log:37)/[:51](e5-red.log:51) and the same lines in the other three): `main.go 83462d9e…`, `conversation.go 2248cc58…`, `engine.go a38c7bf6…` — the expected bytes. `run-soak.sh` pins `3cf3eb6b…` (the BIND bytes) in all four receipts, and each gate-staged `gate.sh` row equals it ([e5-red.log:89](e5-red.log:89)–[90](e5-red.log:90)). `soak.py`: receipts 1–2 pin the pre-correction `c4c60a33…`, receipts 3–4 pin `8bc9b3f9…` (the BIND bytes) ([e5-continuous-200-retry1.log:93](e5-continuous-200-retry1.log:93)). Cross-receipt pin maps over all 94 printed paths (excluding the per-run binary row): red ≡ continuous-200; continuous-200 vs retry1 differs **only** in `docs/plans/soak.py`; retry1 ≡ seed7. The product bytes are therefore identical across the failed run, the retry, and the second seed — the retry's pass is attributable to the harness correction alone. [README.md:16](README.md:16)'s claims (231/10/0, 50 tool children, 98 publications, 13 and 8 tool interruptions) match the PASS lines.

## Criterion 6 — Measurement honesty: PASS

Latency is measured as the snapshot's `clock_timestamp` ([soak.py:127](../../plans/soak.py:127)) minus the dead lease's `expires_at` ([soak.py:263](../../plans/soak.py:263)), first-observation-only via the reconciled set ([soak.py:259](../../plans/soak.py:259)–[260](../../plans/soak.py:260)), i.e. expiry → first snapshot showing durable reconcile under a newer fence — an upper bound that includes observer lag, stated exactly that way at [README.md:7](README.md:7) and [README.md:43](README.md:43). The README carries the design bound's preconditions verbatim from [fair-drive-design.md:22](../../plans/fair-drive-design.md:22) ("DB expiry + <8 s", running replacement, healthy PostgreSQL/pool, no sustained conflicting lock, backlog within scan capacity). The harness edits no lease or TTL — its only direct write to `arclet_core` is the negative-control DELETE ([soak.py:479](../../plans/soak.py:479)–[481](../../plans/soak.py:481)) — and the seed fixes only session selection and delay draws. The 90 s final drain is a separate budget while the per-attempt bound is enforced inside every snapshot, including drain polls ([soak.py:158](../../plans/soak.py:158)–[165](../../plans/soak.py:165), [285](../../plans/soak.py:285)); "counts successful oracle snapshots" matches the implementation ([soak.py:350](../../plans/soak.py:350)). The 'Not verified' list ([README.md:45](README.md:45)) is accurate for the harness's reach; the single-gateway scope is implicit rather than listed (cosmetic).

## Findings

- **Minor M1 — unexercised compaction-child states are unasserted.** The new compaction branch asserts only `done` children ([soak.py:296](../../plans/soak.py:296)–[300](../../plans/soak.py:300)); a `faulted` or still-running compaction child gets neither the restart-limit shape check the tool branch applies ([soak.py:311](../../plans/soak.py:311)–[315](../../plans/soak.py:315)) nor a `pending` entry, so the final settle assert ([soak.py:349](../../plans/soak.py:349)) cannot catch one directly — detection is indirect (root stall, or the print-only publications census at [soak.py:433](../../plans/soak.py:433)). Unexercised in these runs (98/98 done, publications 98 each pass). Add faulted/pending handling for compaction children when this harness is next re-pinned.
- **Note N1 — receipt-era vs current tree.** See the binding-audit note: the F6 lane's in-flight edits have moved three receipt-pinned files on the shared checkout. Scope consequence: the soak pins migrations `0001–0010` ([soak.py:193](../../plans/soak.py:193)–[194](../../plans/soak.py:194)); once F6's `0011` lands, this harness must be re-pinned before any future soak run.
- **Note N2 — c4c60a33 provenance.** The pre-correction harness bytes were recovered from the staged gate-workspace copies on the MacBook (both byte-identical; hash- and traceback-anchor-verified), not from the repository; the originals remain at `/Users/rpw/work/arclet-gate.{AtPxOz,yNJp1U}/docs/plans/soak.py`.

## Verdict

ACCEPT-with-notes. All six criteria verified — port fidelity, oracle strength, byte-level confinement of the retry fix, census reproduction, pin equality, and measurement honesty. M1 is a coverage nit in a state these runs never reached; N1/N2 are disclosures, not defects.
REPORT docs/spikes/2026-11-25-e5/e5-review.md sha256 03ac85fe1ab391d678929974b1ee871701a2464a6fb4eeeda4996320f1d9de54 VERDICT ACCEPT-with-notes

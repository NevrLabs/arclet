# Coverage review — C9 crash/coverage fixture vs the adopted slice-1 review findings

> STATUS: COMPLETE

Cross-family review (GLM Flash) of the GPT-authored coverage fixture [c9_crash_smoke.py](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py) / [run-c9-crash.sh](../spikes/2026-11-26-c9-crash/run-c9-crash.sh) against the open findings of the adopted [slice-1 review](test-runner-sandbox-impl-review.md). Report-only: no builds, gate runs or network.

## Bind

Branch `integration/w2`. Pinned hashes verified before any other step: fixture `9fea774f…`, runner `7cb74348…`, [owner receipt](../spikes/2026-11-26-c9-crash/c9-crash-owner.log) `1f875c0a…`, [prior review](test-runner-sandbox-impl-review.md) `1694e329…`; owner receipt and `c9-crash-author-2.log` are byte-identical (`cmp`), corroborating deterministic arms. `run-c9-crash.sh --manifest` exits 0 at `pins=11 normalized-manifest=f7999e53…`; its exit-0 pin check proves all nine runner-bound inputs byte-exact, including the design `c7689d6c…` and [run_tests_linux.go](../../internal/engine/run_tests_linux.go) `a552c7a1…`. The receipt echoes the same manifest digest at its line 1, so it covers today's tree with no drift, and binds the adopted binary: `mode=green prebuilt-binary-sha256=755c0955…` = the runner pin ([run-c9-crash.sh:12](../spikes/2026-11-26-c9-crash/run-c9-crash.sh:12)).

## Receipt census (mechanical, the receipt's own grammar)

`^(PASS|FAIL|SKIP): ` outcomes: 5 PASS (CONTROL, crash-after-intent, m1-storage-bound, signal-vs-exit, busy), 0 FAIL, 0 SKIP; 6 EVIDENCE lines; 1 CONTROL line. Matches the 5/5 claim.

## Arm grades — would each assertion fail on regression? (vacuous-pass / setup-only / independence)

- **CONTROL** — sound plumbing control: the donor control turn ([run_tests_smoke.py:633](../spikes/2026-11-25-c9/run_tests_smoke.py:633)) through the real serve/ACP/provider/DB path on the adopted binary.
- **crash-after-intent — closes m3.** Kill barrier grounded independently of the product: live marked grandchild via pidfd plus an in-namespace marker ([fixture:281-286](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:281)), committed intent naming the observed leaf dev/inode read by SQL ([fixture:264-267](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:264), [observe](../spikes/2026-11-25-c9/run_tests_smoke.py:348)), inotify kernel leaf-creation log ([fixture:214-236](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:214)). Every recovery regression trips an assertion: relaunch → second leaf event ([fixture:314](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:314)); no kill/unlink → populated leaf at /status or a leaf left behind ([fixture:299](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:299), [:315](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:315)); double settle or rerun → exact-one-`interrupted` ([fixture:303-304](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:303)); missing reoffer → offer assertion on request 3 ([fixture:310](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:310)). Exactly one `interrupted`, no relaunch, reoffer — all asserted, nothing satisfied by setup alone.
- **m1-storage-bound — closes M1 (re-grade).** Both halves of the adopted disposition are in the reviewed bytes: `--remount-ro / --remount-ro /dev` ([run_tests_linux.go:414](../../internal/engine/run_tests_linux.go:414)) and the guest mountinfo whitelist now rejecting a writable `/` or `/dev` ([run_tests_linux.go:652-654](../../internal/engine/run_tests_linux.go:652)). The arm proves behavior on the adopted binary: writes to `/`, `/dev`, `/dev/shm` fail; `/tmp` write plus readback OK with statvfs size exactly 268435456 (256 MiB); devices usable ([fixture:342-349](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:342)). A writable or resized root fails the arm.
- **signal-vs-exit — §1 output contract.** Normal exit 137 vs self-SIGKILL: `signal` 9, no invented exit code, `truncated` false, asserted on durable results paired to provider replies ([fixture:352-361](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:352)); each run asserts one leaf then cleanup ([fixture:338](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:338)). Guards the known Bubblewrap-137 ambiguity. Cosmetic only: no EVIDENCE print in this arm.
- **busy — design §1 single-flight, first behavioral coverage** ([design:8](test-runner-sandbox-design.md:8)). Two sessions; B's first model request independently observes A waiting, child running, leaf populated ([fixture:385-391](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:385)); B settles done before A's release with committed child `{"error":"busy"}` ([run_tests.go:376](../../internal/engine/run_tests.go:376)) matching the wire tool reply ([fixture:426-438](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:426)); the `second` marker never appears; exactly one leaf ever, by inotify ([fixture:437](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:437), [:450](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:450)); A's grandchild alive until release ([fixture:439](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:439)). Queueing → B's while-held timeout ([fixture:403-419](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:403)); a concurrent launch → leaf #2 plus the marker.

## Owner disposition (first busy arm) — CONFIRMED

One batch in one session cannot overlap two `run_tests` calls: [conversation.go:1263](../../internal/engine/conversation.go:1263) drains `st.Pending` serially, and [fair-drive-design.md:13](fair-drive-design.md:13) / [:38](fair-drive-design.md:38) bound a session to one pick/settlement at a time. The first author receipt documents the premise failure verbatim — `FAIL: busy: PRODUCT: second call was not refused busy while first held; second start marker=True, job leaves before/after release=1/2` ([c9-crash-author.log](../spikes/2026-11-26-c9-crash/c9-crash-author.log), `29f6b1b5…`) — and the two-session busy arm is the corrected premise, passing.

## Findings

Blockers: none. Majors: none. Minors: none. (Note, not a finding: [fixture:346](../spikes/2026-11-26-c9-crash/c9_crash_smoke.py:346) tolerates `EACCES` beside `EROFS` — diagnostic breadth only; no regression the arm targets can pass.)

## Effect on the adopted review's findings

- **m3 (crash recovery implemented but unexercised) — CLOSED** by crash-after-intent on the adopted binary.
- **M1 (storage bound, Major) — CLOSED** per the owner's read-only disposition, verified in bytes and in behavior.
- **Busy rule — now exercised**; the prior review covered it statically only ([prior review:54](test-runner-sandbox-impl-review.md:54)).
- **m2 (Stop reply never surfaces `cleanup_unverified`) — REMAINS OPEN**: this fixture has no Stop arm ([prior review:60](test-runner-sandbox-impl-review.md:60)).
- Doctor-mislabel minor ([prior review:71](test-runner-sandbox-impl-review.md:71)) — untouched here, still open.

## Verdict

**GO** — the fixture closes m3, closes M1 per the owner's disposition, and gives the §1 busy rule its first behavioral evidence, on a byte-bound receipt over the adopted binary; m2 remains open for a future Stop-coverage fixture.
REPORT docs/plans/c9-coverage-review.md sha256 d5caa7a169efb1e2bba4848e1f888a865a2087422ae87382aa7834c54b85435f VERDICT GO

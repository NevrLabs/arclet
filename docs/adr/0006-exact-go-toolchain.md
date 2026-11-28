# ADR 0006: One exact Go toolchain pin

**Status:** accepted after independent [design review](t3-thread://v2/6799043e-270b-42b7-b647-a0d093fbe319/thread:delegated-task:command%3Amcp%3Ab33137d4-e065-4aa7-8536-5256f3ebd810%3Adelegate-task%3Aarclet-architecture-toolchain-design-review-v1).

## Decision

[`go.mod`](../../go.mod)'s `toolchain` directive is the only exact version pin for current builds. The `go` directive still specifies the language minimum. The [shared gate](../../scripts/gate.sh) and [offline release builder](../../scripts/release.sh) require one exact stable toolchain directive and export it as `GOTOOLCHAIN`; no `auto` fallback. [CI](../../.github/workflows/ci.yml) provisions from the same manifest with the existing pinned action. This does not change the selected toolchain, CI triggers, release signing, or offline build policy.

Both shell callers already receive `go.mod` in their disposable projections. Keep the small POSIX extraction inline rather than add a shared file to the projection inventories. Frozen fixture expectations and historical receipts keep their original versions; operator docs describing a minimum aren't exact version enforcement.

## Alternatives and verification

A check against duplicate literals would retain four places to update. Automatic selection would let newer installed compilers run or require separately rejecting them. Exact-name selection continues to fail rather than silently use another version.

Verify missing, malformed and duplicate declarations are refused, the full MacBook gate reports the same Go version, and the existing C7 disposable release gate produces reproducible signed artifacts. Lint the workflow locally; hosted execution is separate evidence.

## Frozen fixture replay

Run historical fixtures on their original pinned projections. Before rebinding a fixture to this tree, read the version from `go.mod` (or inherit the exact value when invoked through the shared gate), then regenerate and verify its manifest. Do not reintroduce a literal into `gate.sh` to satisfy a fixture's text scraper.

Seven tracked runners still scrape the old export and cannot be run unchanged against the new gate: [composed write](../spikes/2026-11-24-a2w/run-composed-write.sh), [model picker](../spikes/2026-11-25-a9s2/run-model-picker.sh), [tool cards](../spikes/2026-11-25-cards/run-tool-cards.sh), [write default](../spikes/2026-11-25-wd/run-write-default.sh), [write-default hardening](../spikes/2026-11-25-wd/run-write-default-hardening.sh), [cards Stop](../spikes/2026-11-26-cards-stop/run-cards-stop.sh), and [context meter](../spikes/2026-11-26-c1-meter/run-context-meter.sh). Rebind each before its next current-tree run; dependent pin manifests must move with it. Keep old receipts and their inputs immutable.

At the next toolchain bump, qualify the [release soak](../spikes/2026-11-25-e5/run-soak.sh) separately: its runner currently selects an exact compiler itself. The [C7 fixture](../spikes/2026-11-25-c7/release_test.sh) also carries a historical literal, but the release builder overrides it from `go.mod`.

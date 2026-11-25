# Implementation review — Arclet C6 remainder: `arclet backup --keep N` + systemd/launchd scheduling

> STATUS: COMPLETE

Independent, exact-byte implementation review of the C6 remainder slice on
`/home/rpw/work/arclet-integration2` (branch `integration/w2`). READ-ONLY except
this file. No builds, tests, gates, network, or repairs were performed; the
owner-run evidence below was verified, not re-executed. Scope breach: none.
No secrets read or printed. `~/.hermes` not deliberately read.

## 0. Bind

Every bound byte was re-hashed from the working tree before reading anything.
All twelve match; the review proceeds against exactly these bytes.

| File | Expected sha256 | Result |
| --- | --- | --- |
| `cmd/arclet/backup.go` | `b784ddce9e8f…14e3ff7` | ✓ match |
| `docs/backup.md` | `531b1e9ba043…2d84e65` | ✓ match |
| `deploy/systemd/arclet-backup.service` | `036d07098001…67b2ca85` | ✓ match |
| `deploy/systemd/arclet-backup.timer` | `9692435279ce…70e08482` | ✓ match |
| `deploy/launchd/dev.arclet.backup.plist` | `9e381abeeafa…82300b93` | ✓ match |
| `cmd/arclet/main.go` | `2b7fec2343d6…1f71aa5df` | ✓ match (only C6 claim: `backup [--keep N]` usage text, main.go:64) |
| `docs/plans/backup-retention-design.md` (SPEC) | `c3d17e9b2cd3…5df` | ✓ match |
| `docs/plans/backup-retention-design-review.md` | `973c7196a4a5…4bcc` | ✓ match |
| `docs/spikes/2026-11-25-c6/backup_keep_test.go.in` (fixture) | `66e4ac954a08…d80cad0` | ✓ match |
| `docs/spikes/2026-11-25-c6/run-backup-keep.sh` (runner) | `745057be6e23…52bcde6` | ✓ match |
| `docs/spikes/2026-11-25-c6/backup-keep-green-final.log` | prefix `642aec95850b` | ✓ match (`642aec95850bfebf…`) |
| `docs/spikes/2026-11-25-d3/d3c6-full-retry2.log` | `62a7859c7ad7…35f89` | ✓ match |

Pre-image: `cmd/arclet/backup.go` does not exist in HEAD (all C6 files are
untracked in this checkout), so `git diff` cannot show the C6 delta here. The
claimed pre-image hash `35c80b939151ff28…` was located and verified at
`/home/rpw/work/arclet-c6-i5-red/cmd/arclet/backup.go` — the RED-lane
checkout. The RED fixture run (backup-keep-red.log) independently pinned the
same pre-image bytes via the runner's red-mode bind, so the pre-image claim is
corroborated from two directions.

## 1. Evidence audit

**backup-keep-green-final.log** — recomputed from the log, not taken on
trust: 25 `--- PASS:` / **0 FAIL / 0 SKIP**; final `ok
github.com/NevrLabs/arclet/cmd/arclet 6.003s`, `exit=0`. All nine acceptance
orders present and passing: order1-retain-newest-two, order2-optional-and-validated
(+ `0`, `-1`, `1.5`, `nope`, `--help` subtests), order3-exclusions,
order4-no-symlinks (output + candidate/member arms), order5-publish-before-prune
(dump-fail / invalid / collision / published-pair-rechecked), order6-future-dated,
order7-prune-errors (scan-error / permission-partial-prune /
unexpected-entry-after-scan), order8-directory-flock, order9-scheduler-argv
(systemd + launchd).

**Pins.** The log records `C6-F1 transfer pins=99 normalized-manifest=c74fd0d7…`.
99 = base 96 + 3 green examples, matching the runner's `base = 96` with the
disclosed owner bump comment (`+internal/engine/memory.go
+migrations/0008_memory.sql (D3 GREEN memory-green-owner2.log)`) — the 94→96
bump is disclosed inline in the bound runner and both D3 files exist in the
tree. The per-file rows printed in the log are the wrapper transfer manifest
plus the runner's `shasum -a 256` of the runner and the copied fixture.
Verified row-by-row:

- `cmd/arclet/backup.go` = `b784ddce…` — equal to the bound bytes ✓ (in both the green and d3 logs)
- `cmd/arclet/main.go` = `2b7fec23…` — equal ✓
- `docs/spikes/2026-11-25-c6/run-backup-keep.sh` = `745057be…` — equal ✓
- `cmd/arclet/backup_keep_test.go` (dst) = `66e4ac95…` — equal to the bound fixture `.go.in`; the runner `cmp -s`-verifies the copy ✓
- All other 89 printed cmd/internal/misc rows re-hashed against the current tree: **0 drift**; the single extra row (`docs/spikes/2026-11-21-doctor/populated-v4.sql`) post-dates the run, which fully explains why today's recomputed normalized-manifest digest (`663c633c…`) differs from the logged `c74fd0d7…`. Every C6-relevant byte is pinned identical between run time and this review.
- `docs/backup.md`, the design doc, the design review, and the three deploy examples are not individually printed as rows: the runner enforces the two design binds in its `bind` dict at run time (and the backup.go/backup.md *pre-image* binds in red mode), and I re-hashed all five from the tree against this review's bind — all match. The chain is complete.

**Host.** All three logs (green-final, red, d3c6) ran under the MacBook gate
wrapper (`/Users/rpw/work/arclet-gate.*`). Consequences in §9 (mn1). The
iteration trail in the spike dir (owner1: 12 FAIL → v2-2: 3 FAIL → v2-3 /
final: 0 FAIL) is honest and all on the same host.

**RED oracle** (backup-keep-red.log, pre-image bytes, same runner): 0 PASS /
2 FAIL (`TestBackupKeep` + `order1-retain-newest-two` count oracle) / 8 SKIP
(GREEN-only orders). Exactly the designed RED failure — the count oracle fails
on the baseline while the control publication succeeds.

**d3c6-full-retry2.log** — recomputed: **468 `--- PASS:` / 4 SKIP / 0 FAIL**,
ending `exit=0`, with a real PostgreSQL (`server started`) and the full
gateway/ACP/TUI/import/schedule/doctor stack. The 4 skips are standard
helper-process skips (`TestReviewStepGatewayProcess`, `TestHelperProcess`,
`TestS2Memory`, `TestTurnHelperProcess`). The full suite ran with
`backup.go` at the bound bytes present; the keep fixture itself is excluded
there (the runner's trap removes the copied dst) and carries its own green
log — no gap. **Claims verified: 468/4/0.**

## 2. Data safety — PASS

- **Verify-before-prune** (design L8/L11): with `--keep`, the just-published
  pair is re-opened and re-verified by the same manifest rules before any
  scan decision (backup.go:388), and every scan candidate is fully verified
  (hash of bytes vs manifest) before it can become eligible (backup.go:413–419).
  A dump/list/publish failure can never reach pruning (backup.go:330–339 return
  early; order5 arms prove no pruning and no receipt on pre-publication
  failure).
- **Strict pair eligibility** (design L9): candidate must be an immediate real
  directory (`entry.IsDir()` on lstat-typed DirEntry, backup.go:403), name
  exactly `arclet-` + `20060102T150405Z` with round-trip re-format (backup.go:402,
  406–408), and contain **exactly two regular files** with the exact
  `<name>.dump`/`<name>.json` names (backup.go:472–491; dir opened
  `O_DIRECTORY|O_NOFOLLOW` at backup.go:210). Hidden staging/prune dirs,
  foreign dirs/files, legacy flat pairs, `.extra` names, invalid-date names
  (e.g. `20100230`), third files and nested entries are all excluded — each
  class seeded and asserted in fixture order3, which passed.
- **Malformed pairs are data-safe**: an invalid pair is never eligible and
  therefore never a victim (backup.go:441–470 checks manifest ≤64 KiB, JSON
  shape, file/created/bytes/sha256 fields, then hash+size of bytes; strict
  64-char lowercase hex — uppercase digest refused, order3 edit 10). Order3
  asserts every excluded entry survives byte-identical.
- **name == time ordering** (design L11): fixed-width zero-padded UTC layout
  makes lexicographic order chronological (backup.go:421–423); order1 seeds
  reversed mtimes with the oldest name newest (fixture:193–207) and GREEN
  passed. Same-second collisions are refused pre-prune (backup.go:362–366).
- **min(N, eligible)** (design L11): `n := len(eligible) - keep; if n > 0`
  prunes the oldest n (backup.go:421–423); with fewer eligible than N nothing
  is pruned. Order2's `--keep 7` arm asserts 3 seeded + 1 new all survive.
- **Future-dated skip** (design L11/L15): if the new pair would fall inside
  the victims (clock rollback / future-dated backups), the run aborts *before
  any deletion* with `no backups pruned … check clock and future-dated backups`
  (backup.go:424–426); order6 passed (published receipt printed, exit 1, all
  three future-dated pairs intact).
- **Symlink refusal** (design L9/L10): symlinked `--out` fails at
  `openBackupDir` (`O_NOFOLLOW`, backup.go:210/218) → `invalid` error before
  any dump (order4 output arm: exit 1, no trace, target untouched); symlinked
  candidates are skipped without dereference (lstat type, backup.go:403) and
  symlinked members fail `entry.Type().IsRegular()` (backup.go:486) — both
  survive intact (order4 candidate-and-member arm, outside target unchanged).

## 3. Failure semantics — PASS

- **Exit 1**: every error path funnels through run() → stderr + `os.Exit(1)`
  (main.go:57–59). The fixture observes the real exit code via re-exec of the
  CLI entry point (fixture:29–38), not a translation.
- **No rollback**: the publication receipt is printed before retention starts
  (backup.go:373–374); a retention failure wraps as
  `backup published; retention failed: …` (backup.go:377) with the failing
  step/path, publication and earlier deletions stand, exit 1 (order5
  published-pair-rechecked, order6, order7 all passed).
- **Itemized victims** (design review mi4): each completed deletion prints
  `pruned: <path>` to stdout oldest-first (backup.go:427–432); order1 asserts
  oldest-first itemization (fixture:405–408) and order7 asserts the completed
  victim is itemized separately from the failing one (fixture:702–704).
- **Cancellation**: `ctx.Err()` barriers before publish (backup.go:367), per
  candidate (backup.go:410), per prune (backup.go:494), before the physical
  removal (backup.go:512) and after (backup.go:434) — a cancel between victims
  is a partial prune with exit 1 and correct itemization (order7).
- **Scan errors stop the scan fail-closed**: a filesystem error on any
  candidate aborts the whole retention (backup.go:414–416, comment at :440);
  order7's chmod-000 arm passed with the failing pair named on stderr.

## 4. Concurrency — PASS

- **Mechanism**: nonblocking exclusive `flock` on a no-follow, fstat-validated
  directory fd — mode exactly `0700`, euid-owned (backup.go:213–239) — taken
  before staging (lock at backup.go:300, `MkdirTemp` at :315) and held through
  publication and pruning via `defer lockedDir.Close()` (backup.go:304, retention
  at :376). This reuses the in-repo pattern proven on Linux at
  internal/engine/workspace_write.go:770–780. No lockfile, so no stale lock by
  construction.
- **Busy exit documented** (design review mi3): the loser exits 1 with
  `backup directory busy: <path>` (backup.go:234–235) *before* `pg_dump`
  (backup.go:305) — no wasted dump, no staging; order8 proves the loser left
  zero trace (`dump\n` only from the winner, directory mtime/entries
  unchanged, fixture:804–813). docs/backup.md:52–53 documents that every
  backup locks DIR *even without `--keep`* and that an overlapping run exits
  1 before staging — mi3 landed.
- **Lock held through prune**: retention runs inside the same runBackup frame
  before the deferred close, so scan, renames and removals are serialized
  against other Arclet processes; order8's re-acquire arm passed.

## 5. Prune mechanics — the `syscall.Rename` unlisting (scrutinized)

- **Mechanism**: each victim is unlisted by
  `syscall.Rename(victim, hidden)` (backup.go:503) onto a freshly
  `os.MkdirTemp`-reserved, guaranteed-empty sibling (backup.go:497), then
  removed only inside the hidden dir (backup.go:515–520).
- **Kernel semantics**: POSIX rename(2) — and renameat with the same
  semantics — atomically replaces a destination that is an **empty
  directory**, and fails `ENOTEMPTY` otherwise. This holds on both Linux and
  Darwin; Go's `os.Rename` refuses an existing directory destination (the
  backup.go:501 comment; owner-verified receipts per the brief), so the raw
  `syscall.Rename` is the correct bypass to reach the POSIX behavior. Caveat:
  the pinned toolchain's `os.Rename` source was not readable on this host
  (no local GOROOT found; compute-gated), so that refusal is accepted from
  the owner's receipts, not independently re-verified — see mn2. Either way
  the mechanism is sound: `syscall.Rename` reaches plain rename(2) on both
  platforms, and the empty-destination requirement is what makes the
  operation safe.
- **Atomicity**: the victim leaves the visible namespace in one atomic step;
  concurrent eligibility scans (all serialized by the directory lock) can
  never observe a half-removed victim, and a crash leaves the pair intact
  inside a hidden dir, not a torn pair in place.
- **Reserved-dir race**: the reserved dir is 0700, euid-owned, inside a DIR
  the code already proved is a real 0700 euid-owned directory
  (backup.go:227); outside writers are outside the documented trust model
  (docs/backup.md:48–51). If a reserved dir were non-empty anyway, the rename
  fails `ENOTEMPTY`, the error path joins the `LinkError` with
  `os.Remove(hidden)` (backup.go:504) — victim untouched, reserved dir
  removed when possible. `MkdirTemp` never reuses an existing name, so a
  leftover remnant cannot be silently adopted as a target.
- **Post-rename re-check refuses an injected child** (design review mi1):
  after the rename, the hidden dir is re-validated to contain *exactly* the
  two expected regular files (backup.go:506–511 via backupPairEntries); any
  injected third entry (or a replaced one) fails with
  `expected only the original dump and manifest`, leaving the remnant in
  place. The negative order7 `unexpected-entry-after-scan` arm injects a child
  synchronously between the first victim's itemization and the second rename —
  no timing race — and passed: one hidden remnant, contents byte-identical,
  victim absent from the visible namespace, later run leaves it alone.
- **No recursive removal**: removal is exactly two named `os.Remove` calls
  plus `os.Remove(hidden)` (backup.go:515–520) — rmdir semantics, which fail
  on a non-empty dir, so nothing reachable by injection is ever recursively
  deleted. Data safety holds even under the injection the trust model
  forbids.
- **Remnant handling on failure**: rename failure → joined errors, no victim
  movement; recheck failure → hidden remnant preserved (order7 asserts
  `c6Unchanged` on it and at most one remnant); later runs ignore hidden dirs
  (they cannot match eligibility, backup.go:402–408; docs/backup.md:123–124
  tells operators to inspect before removing).
- **Linux vs Darwin**: plain rename(2) empty-dir replacement is POSIX and
  implemented identically on both; the bound green run exercised the entire
  prune path (orders 1, 3, 5, 6, 7) **on Darwin**, and the in-repo flock
  precedent covers Linux. A Linux-host execution receipt of the fixture is
  still outstanding — mn1.

## 6. Scheduler examples — PASS

- **No shell interpolation anywhere**: systemd `ExecStart` is a direct argv
  vector (deploy/systemd/arclet-backup.service:6: `%h/.local/bin/arclet
  backup --out %h/.arclet/backups --keep 7` — six tokens, absolute `%h`
  paths, no `=/bin/sh -c`); launchd uses `ProgramArguments` only
  (deploy/launchd/dev.arclet.backup.plist — six string entries matching the
  same argv). order9 asserts the exact argv structurally and it passed.
- **No secrets in unit text**: the systemd unit carries `ARCLET_DSN` only via
  `EnvironmentFile=%h/.config/arclet/backup.env` (0600, docs/backup.md:138–139);
  the runner's validator greps every unit value for `postgres://`, `ARCLET_DSN=`,
  `PGPASSWORD`, `SECRET`, `TOKEN` and fails on any hit. The launchd plist
  carries a passwordless Unix-socket DSN inline (no credential), with `&`
  correctly XML-escaped as `&amp;`; the validator enforces the socket-DSN
  shape (no userinfo password, `sslmode=disable`, absolute socket dir).
- **Correct argv**: both examples agree token-for-token
  (`backup --out DIR --keep 7`); order9 substituted only the executable and
  DIR and ran the shipping dispatcher end-to-end (published, verified,
  `--keep 7` retained 7 + 1 correctly).
- **Sane hardening**: systemd `Type=oneshot` with no `Restart=`; timer daily
  04:15 local with `Persistent=true`, `WantedBy=timers.target`, enable
  timer only (docs/backup.md:144); lingering deferred to install guidance.
  launchd: no `KeepAlive`, no `RunAtLoad`, no `Program`/`StartInterval`;
  `StartCalendarInterval` 4:15; stdout/stderr logs validated absolute and
  *outside* the backup DIR (a log inside DIR would pollute eligibility);
  plist mode 0600 and bootstrap/bootout/unload documented
  (docs/backup.md:156–168); honest "login agent, not an unattended-boot
  guarantee" disclaimer (docs/backup.md:170). Log-catch-up and journal checks
  documented (docs/backup.md:145–152).

## 7. Docs accuracy — PASS

docs/backup.md as bound states exactly what the code does: `--out DIR
[--keep N]` heading (:41); N positive-integer refusal before any backup work
(:105–106 — enforced at flag parse, backup.go:277–284, before DSN
validation per order2's "DSN validation preceded --keep validation" negative
assert); `--keep 7` is an example, not a default (:106–107, mi6 landed);
reopening/verification before deletion (:109–112); eligibility rules
(:110–114); newest-N by name-timestamp not mtime, future-dated safety skip
(:116–119); rename-to-hidden before removal (:119–120); itemized deletions
oldest first on stdout (:120); `backup published; retention failed` exit 1
with receipt retained and deletions not undone (:121–123); hidden remnants
ignored, inspect before removing (:123–124); busy exit for every run on the
DIR with or without `--keep` (:52–53, mi3 landed). The runner green mode
additionally asserts eight operator-facing doc claims by normalized regex —
all passed in the bound log. No discrepancy found between docs, deploy
examples, and code.

## 8. Design-review disposition (M1, mi1–mi6)

| Item | Required action | Landed? | Evidence |
| --- | --- | --- | --- |
| **M1** (Major) | extend run-linux.sh/check-systemd.py lists **or** order 9 as recorded receipts | **Resolved via a third path** — see below | runner green block; green log order9 PASS + recorded deferral line |
| mi1 | post-rename re-validation or negative injection order | ✓ both | backup.go:506–511; fixture order7 unexpected-entry-after-scan PASSED |
| mi2 | `[--keep N]` in runBackup usage and top-level usage | ✓ | backup.go:272; main.go:64 |
| mi3 | busy-exit documented for concurrent runs incl. without --keep | ✓ | docs/backup.md:52–53; order8 PASSED |
| mi4 | deleted victims itemized on stdout | ✓ | backup.go:431; order1/order7 asserts PASSED |
| mi5 | one-time macOS flock-on-directory assertion | ✓ (superseded) | the entire bound suite, incl. order7 rename prune and order8 cross-process flock, executed and passed **on Darwin** |
| mi6 | docs state syntax, N≥1, 7-as-example | ✓ | docs/backup.md:103–107; runner doc-regex asserts PASSED |

**M1 disposition, precisely:** run-linux.sh and check-systemd.py were **not**
extended — their working-tree diffs are unrelated D3/toolchain edits
(`ARCLET_ALLOW_PLAINTEXT_SECRET` env in check-systemd.py; toolchain cache
cleanup in run-linux.sh); the gateway-unit lists at run-linux.sh:40–45 and
check-systemd.py:101–103 are untouched. Instead, order 9's checks moved into
the C6 fixture runner itself (a new file, so design L22 "no gate edits" is
honored): `plutil -lint` on the plist, a purpose-built static validator that
parses both unit files and the plist and asserts sections/keys/argv/secrets/
trigger/log-placement, eight doc-claim regexes, and an explicit recorded
line: "order9: plist lint, static unit/argv and docs checks passed;
systemd-analyze --user verify deferred (no Linux gate host)" — all present
and passing in the bound green log. This is materially **stronger than the
design review's option (b) manual receipts** for structure/argv/secrets, and
**weaker in exactly one respect**: no `systemd-analyze --user verify` receipt
exists anywhere. **Does it block? No.** The examples are documentation-grade
static artifacts, their structural correctness is machine-checked, the runner
explicitly disclaims any native-timer-firing claim, and docs put operator
verification (`daemon-reload`, `list-timers`, journal) in the loop. It is
carried as a non-blocking follow-up in mn1.

## 9. Findings

**Blockers: none. Majors: none.**

- **mn1 (Minor, non-blocking — evidence hygiene)**: every bound execution of
  the keep fixture (and the d3 full gate) ran on Darwin; no Linux-host
  execution receipt of the fixture exists, and no `systemd-analyze --user
  verify` receipt of the two units exists. Linux correctness currently rests
  on POSIX rename(2)/flock semantics plus the Linux-proven in-repo flock
  precedent (internal/engine/workspace_write.go:770–780). Amendment: at the
  next Linux gate host pass, run the keep fixture (or at minimum
  `systemd-analyze --user verify` on both units) once and record the receipt.
- **mn2 (Minor, cosmetic)**: the backup.go:501 comment's justification —
  "os.Rename refuses it" — could not be independently re-verified against the
  pinned toolchain source on this host (no readable GOROOT; compute-gated).
  The claim is consistent with the owner's receipts and with Go's documented
  cross-platform rename behavior, and the code's correctness does not depend
  on it: `syscall.Rename` reaches POSIX rename(2) semantics on both
  platforms, which is what the safety argument uses. No change required;
  optional comment softening.

## 10. Verdict

**VERDICT: GO.**

All review criteria pass against the bound bytes: data safety (verify-before-prune,
strict pair eligibility, name==time, min(N, eligible), future-dated skip,
symlink refusal — §2), failure semantics (exit 1, no rollback, itemized
victims — §3), concurrency (nonblocking dir flock held through prune, busy
exit documented — §4), prune mechanics including the reserved-empty-dir
rename unlisting with post-rename re-check and no recursive removal (§5),
scheduler examples (no secrets, correct argv, no shell interpolation, sane
hardening — §6), docs accuracy (§7). Evidence claims verified exactly:
green 25/0/0 with orders 1–9; d3 full gate 468/4/0 exit 0; printed pins equal
bound bytes with zero drift on C6-relevant files; RED oracle fails exactly
the count order on the verified pre-image. The base 94→96 bump is disclosed
and corroborated. All six design-review minors (mi1–mi6) verifiably landed;
M1 resolved via runner-resident static validation with a recorded
deferral — no blocking gap. Two non-blocking minors (mn1 Linux/systemd-analyze
receipt, mn2 comment caveat) are recorded for follow-up.

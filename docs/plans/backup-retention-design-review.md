# Design review — Arclet C6 remainder: backup retention (`--keep N`) + scheduling

> STATUS: COMPLETE

Independent, report-only design review of the C6 remainder slice. No code, builds, tests, gates, or network were exercised; no scope beyond this report was written. The checkout (`/home/rpw/work/arclet-integration2`, branch `integration/w2`, dirty tree = adopted baseline) is the only evidence source. Another agent's `docs/spikes/2026-11-25-d3/*` work is out of scope and was not read.

## 0. Bind

STEP 0 pin verification (sha256, checked before reading anything):

| File | Expected sha256 | Result |
| --- | --- | --- |
| `docs/plans/backup-retention-design.md` | `c3d17e9b2cd3f92de801e1aaed95eba2b9b258325f4fe8ac857fc94b8a3ff5df` | ✓ match |
| `cmd/arclet/backup.go` | `35c80b939151ff28ced8edfe253f30d03bcbf923d673c3a75b34eb26874601a7` | ✓ match |
| `docs/backup.md` | `aeb70d39dc07584e08be636b6a7c3c22908a02f18da92ac2cb15b0de0e16a507` | ✓ match |

All three binds matched on first check. Review proceeds against exactly these bytes.

## 1. Citation audit

50 bracketed citations across 15 distinct evidence files (design lines 3–36). All 15 files were read in this review; every citation was followed to its range.

| Claim area | Citations | Result |
| --- | --- | --- |
| Basis / scope (design L3) | backlog.md:44; adr/0001:277–282 | ✓ backlog C6 row matches "manual backup + drill done, scheduling/retention open"; ADR P7 confirms 7 daily + 4 weekly tiers are correctly *excluded* from this slice's claims |
| Flag/validation plan (L7, L28, L29) | backup.go:241–263, 241–248, 241–271 | ✓ ranges bracket the real parse block. Baseline has no `--keep`; `flags.Parse` rejects it (backup.go:246–248 → usage). Accurate as planned-extension sites given the doc's "planned, not run" framing |
| Publish pipeline (L8, L11, L12, L13, L28, L30, L32, L33, L35) | backup.go:272–335 region refs | ✓ all ranges match actual code: staging MkdirTemp 274–278, `pg_restore --list` 295–299, hash+manifest 300–318, collision Lstat 319–326 (incl. the `ponytail:` comment at 320–321), ctx barrier 327–329, rename 330–332, receipt 333–334 |
| Symlink/no-follow (L9, L10, L31) | backup.go:205–213, 463–478 | ✓ `ensurePrivateDir` uses Lstat + exact-mode check (symlink fails); `openRestoreFile` uses O_NOFOLLOW|O_NONBLOCK + regular-file check; bounded 64 KiB manifest read at 425–432 |
| Exit-code semantics (L13, L34) | cmd/arclet/main.go:55–60 | ✓ error → stderr + `os.Exit(1)`; exactly supports "nonzero visible to the native scheduler" |
| Lock precedent (L14, L35) | internal/engine/workspace_write.go:770–780 | ✓ real flock-on-directory-fd pattern (O_DIRECTORY fd, `unix.Flock` LOCK_EX|LOCK_NB, fail closed) that the design reuses |
| B7 rejection (L19) | cmd/arclet/schedule.go:99–125; internal/engine/schedule.go:390–409; spikes/2026-11-20-sched/README.md:43–46 | ✓ `scheduleAdd` joins prompt words and POSTs to the gateway; `fireSchedule` admits via `submitTx` into `arclet_core.submission`. No OS-exec path exists — "wrong tool, no in-process cron" is confirmed |
| Deploy precedents (L19–21, L36) | deploy/systemd/arclet.service:4–9; deploy/launchd/dev.arclet.gateway.plist:5–27; docs/install.md:27–61 | ✓ gateway unit supervises `arclet serve` via EnvironmentFile (`%h/.config/arclet/gateway.env`), no inline DSN; gateway plist is serve-only with passwordless local DSN; install.md documents 0600 env file, plutil -lint, bootstrap/bootout, lingering — all as the design claims |
| Gate precedent (L36) | run-linux.sh:39–44; check-systemd.py:103 | ✓ both verification tools are established practice — but see finding M1: both scripts hardcode the *gateway* units only |
| Fixture harness (L9, L26, L32) | backup_publication_test.go:33–83, 43–56, 106–129, 132–155 | ✓ fake pg_dump/pg_restore with invalid/collision modes, disk-state assertions (entry counts, modes, manifest fields) — exactly the harness the acceptance orders reuse |

**Verified: 50 / stale: 0.** One precision note: design L7/L28 cite backup.go parse ranges for a flag that does not exist yet; the doc's own "planned" framing covers this and the RED order explicitly describes the baseline's parse-time rejection, so these are extension-site references, not stale claims.

## 2. Data safety

**PASS.** Each required property is present and correctly specified:

- **Prune only after publish AND verify** (design L8, L11): with `--keep`, the just-published pair is re-opened and re-verified by the same eligibility/manifest rules before any deletion; a dump/list/publish failure never reaches pruning. The scan-validate-then-select order means deletion decisions are made only from validated state. The design honestly scopes this as archive-listing + stored-bytes verification, not restore or power-loss durability.
- **Eligibility** (L9): immediate real directory, name exactly `arclet-` + `20060102T150405Z` round-trip, containing only `<name>.dump` + `<name>.json`, both regular files. Symlink `--out` refused (real, via Lstat mode check at backup.go:205–213); symlink candidates/members disqualified without dereference or unlink; hidden staging, legacy flat files, foreign entries all excluded — each covered by acceptance order 3.
- **TOCTOU path**: candidate/member checks ride Lstat + O_NOFOLLOW regular-file opens (existing code, backup.go:463–478); the victim leaves the visible namespace by a single `rename` onto a freshly reserved empty `.arclet-prune-*` sibling, and only then is removed in hidden space. The main residual window — an extra entry injected into a validated victim between scan and rename — is covered only by the design's explicit no-outside-writers assumption (L15). See finding mi1: a cheap post-rename content re-check would close this without new machinery.
- **Unexpected entries refused**: a candidate containing anything beyond the two files is ineligible and can never be selected (order 3 asserts byte-identical survival). The brief's stricter post-rename variant is recommendation mi1, not a defect: with DIR 0700 operator-owned and no outside writers, nothing can enter a validated victim mid-run.
- **Ordering by name == by time** (L11): the fixed-width zero-padded UTC layout makes lexicographic order chronological; "never by mtime" is explicit and order 1's GREEN asserts survivors "regardless of reversed mtimes". Same-second collisions are refused (backup.go:319–326), keeping names unique so the total order holds.
- **N≥1 validation** (L7): integer ≥1, rejected at parse before any filesystem or PostgreSQL work; order 2 covers `0`, `-1`, noninteger with a no-mutation assertion.
- **Fewer than N exist** (L11): `min(N, eligible)` — everything eligible is kept, nothing is pruned; the new pair is always in the kept set unless the clock-rollback/future-dated safety skip fires, in which case nothing is pruned at all (order 6: publication succeeds, exit 1, all 3 pairs intact). Both failure modes preserve data.

## 3. Failure semantics

**PASS.** Design L13 specifies exactly what the brief requires, and the baseline mechanics support it:

- Verification/prune failure or cancellation after publication prints the receipt (already on stdout, backup.go:333–334), reports `backup published; retention failed` with the failed step/path on stderr, and exits 1 (main.go:55–60). No rollback of publication or earlier deletions.
- **Scheduler-correct**: nonzero exit makes retention failure alertable without claiming the dump itself failed — the receipt still shows a published backup.
- **Operator-correct**: the stderr message distinguishes "your new backup exists" from "retention did not finish", with the failing path for triage.
- **Partial prune**: order 7 asserts the new pair and *unattempted* victims remain intact and the failing path is reported; earlier deletions persist and a hidden `.arclet-prune-*` remnant from an interrupted removal is left alone by later runs (L12, order 7). Recommendation mi4: also print deleted victim names to stdout so operators can reconcile what a partial run removed.

## 4. Concurrency

**PASS.** Design L14 specifies the right mechanism and the right failure modes:

- **Mechanism**: nonblocking exclusive `flock` on a no-follow, fstat-validated output-directory fd, taken before staging and held through publication, pruning and cleanup. This reuses the pattern already proven in-repo at workspace_write.go:770–780 (directory fd + LOCK_EX|LOCK_NB, fail closed) — no new mechanism invented.
- **Stale lock after crash**: correctly a non-problem by construction — `flock` ownership dies with the process, so there is no lockfile that can become stale and nothing to recover. The design's explicit "No lockfile or stale-lock recovery" is the *correct* choice, not an omission.
- **Lock loser**: exits busy *before* `pg_dump` (no wasted dump, no staging) and any other lock error fails closed. Order 8 exercises exactly this: a `--keep` run held in `pg_dump`, a simultaneous no-`--keep` run exiting busy before staging/dumping, then release, one publication, expected survivors, re-acquire with a later timestamp.
- **In-progress staging interaction**: the lock is taken before `MkdirTemp`, so two live runs can never both stage; a crashed run's hidden `.arclet-backup-*` staging is invisible to eligibility (order 3: hidden staging never consumes a slot) and never swept (L12). Documentation of the remnant already exists in docs/backup.md:51–53.
- Caveat mi5: order 8's fixture runs on Linux, where flock-on-directory-fd is proven by the workspace code. macOS flock-on-directory is very likely fine but has no in-repo evidence; fold a one-time check into the MacBook order 9 step.

## 5. Scheduling

**PASS, with one wiring amendment (M1).**

- **B7 correctly rejected** (L19): confirmed against the cited code — `schedule add` stores a prompt; `fireSchedule` admits it through `submitTx` into history (internal/engine/schedule.go:390–409). There is no OS-exec path and no in-process cron; scheduling a backup through B7 would be the wrong tool at every layer. Native timers/schedulers are the right answer for a process-level concern.
- **Unit design**: `Type=oneshot` with no `Restart=` sidesteps the systemd oneshot/Restart restriction entirely; timer at daily local 04:15 with `Persistent=true` and `WantedBy=timers.target`; operator enables only the timer; lingering is referenced via the existing install.md:43–45 instructions. macOS side: separate `ProgramArguments` entries with absolute paths (launchd does not expand `~` — install.md:51–52 says so), `StartCalendarInterval` local 04:15, no `KeepAlive`/`RunAtLoad`, bootstrap/bootout documented, and honest framing as a login agent rather than an unattended-boot guarantee. Log paths outside the backup DIR — important, and correctly specified: a log inside DIR would pollute the eligibility scan.
- **Secrets in unit text**: Linux keeps `ARCLET_DSN` in a private `backup.env` (`0600`) via `EnvironmentFile` — never inline; this mirrors the gateway unit's existing `EnvironmentFile=%h/.config/arclet/gateway.env` pattern. macOS uses a *passwordless* Unix-socket DSN inline, which contains no credential — same precedent as the gateway plist (install.md:53–54: "use a passwordless local DSN, not credentials in the plist"). No secrets in unit text on either platform.
- **Verifiable on the verification hosts**: both required tools are established in-repo practice — `plutil -lint` (run-linux.sh:44, install.md:57) and `systemd-analyze --user verify` (check-systemd.py:103), with a sensible record-unavailable-as-skipped protocol. **However**: run-linux.sh:40–45 hashes and lints an *exact* file list (`arclet.service`, `dev.arclet.gateway.plist`), and check-systemd.py:101–103 verifies only `arclet.service`. The three new files would not be covered by either script unmodified, which conflicts with the design's "no gate edits" claim at L22. See M1 — this is the one required scheduling amendment: either extend the spike runner (and scope "no gate edits" to the product check, i.e. scripts/check suite) or state that order 9 runs as recorded manual receipts on the verification hosts.

## 6. Blast radius and dependencies

**PASS with amendments.** The claimed surface — `cmd/arclet/backup.go`, `docs/backup.md`, three new example files, no shared main/engine, no D3, no schema — is right-sized:

- Dispatch (main.go:97–105) routes `backup` args straight into `runBackup`; a flag addition inside `runBackup` genuinely needs no main.go change *except* the top-level usage string at main.go:64, which advertises `backup --out DIR` (mi2 — one line, must be either admitted into the blast radius or explicitly waived).
- **No new dependency, verified**: locking needs only `syscall.Flock` (stdlib; backup.go already imports `syscall` for `O_NOFOLLOW` at line 465), hashing/JSON/bounded reads are all already in the file, and the eligibility scan needs nothing beyond `os`/`path/filepath`. The only `flock` precedent in-repo uses `golang.org/x/sys/unix` via internal/engine — the design correctly avoids dragging that import into cmd/arclet.
- Dropping `--drill-oldest` (L22) is the right cut: the drill already exists standalone (`restore-drill --from`), and folding selection into it would add policy to a tool that is better composed from the shell.
- Scheduling ships as checked-in examples + docs, not generators or auto-install — smallest possible maintenance surface, and the examples are exactly the kind of static artifact the verification hosts already know how to lint/verify (modulo M1's wiring).

## 7. RED oracle

**PASS.** Order 1 makes the count oracle explicit and non-substitutable: seed 3 valid older pairs, publish without the new flag on the baseline's accepted `--out` path, then assert **4 eligible backups on disk, want 2** — a disk-state assertion that must fail on the baseline. The design explicitly closes the classic RED trap: the baseline's parse-time rejection of `--keep 2` "alone is not the count oracle". GREEN is exact: `--keep 2` leaves precisely the newest two (the new pair plus the newest seeded), regardless of reversed mtimes — which simultaneously proves name-order over mtime.

The negative matrix is complete against the design's own claims: order 2 (flag refusal classes, pre-mutation), order 3 (every exclusion class byte-identical, none consuming a slot), order 4 (symlink `--out` pre-dump; symlink members and out-of-tree targets left intact), order 5 (list barrier and collision → no pruning, no receipt; post-rename verification error → published but nothing removed), order 6 (future-dated safety skip, exit 1, all pairs intact), order 7 (deletion error: unattempted victims intact, failing path reported, remnant isolation), order 8 (lock busy before staging, release, one publication, re-acquire). Every negative the design asserts has an order; every order asserts disk state, not stdout alone.

## 8. Simplicity

**PASS — smallest safe cut.**

- Retention lives inside the existing `backup` command: no new subcommand, no daemon, no state file. It reuses existing primitives (`hashFile`, Lstat-mode checks, O_NOFOLLOW opens, the publication fixture harness) instead of adding parallel machinery.
- One mechanism per problem: rename-onto-reserved-hidden-dir for atomic unlisting; `flock` for serialization; fixed-width-name sort for ordering; `min(N, eligible)` for the window; one flag. No configuration surface beyond `--keep`, and `7` is a documented example rather than a hidden default.
- Deferred complexity is named with ceilings in the design's own notes (one writer per DIR; full hash scan per retention run; trusted-parent, no-outside-writers assumption), each with a stated upgrade path.
- `--drill-oldest` correctly dropped: the standalone drill already composes (`restore-drill --from $(oldest)`), and baking selection policy into it would add coupling for no safety gain.
- Scheduling ships as three static examples plus docs — no generators, no auto-install, the smallest maintainable artifact the verification hosts already know how to check (modulo M1's wiring).

## 9. Findings

Severity at file:line (design = `docs/plans/backup-retention-design.md`):

- **Blocker: none.**
- **M1 (Major)** — design:22 vs docs/spikes/2026-11-20-linux/run-linux.sh:40–45 and docs/spikes/2026-11-20-linux/check-systemd.py:101–103: "no gate edits" is inconsistent with order 9 as wired today. Both scripts pin the *gateway* units by exact name; the three new files (`deploy/systemd/arclet-backup.service`, `arclet-backup.timer`, `deploy/launchd/dev.arclet.backup.plist`) would not be hashed, plutil-linted, or systemd-analyze-verified by the unmodified scripts. Required amendment: either (a) extend the two hardcoded lists in the spike runner and reword L22 to scope "no edits" to the product check suite, or (b) state explicitly that order 9 executes as recorded manual receipts on the verification hosts.
- **mi1 (Minor)** — design:12 with design:15: the scan→rename window relies solely on the no-outside-writers assumption. Cheap hardening: after the rename into `.arclet-prune-*`, re-verify the hidden directory contains exactly the expected two entries and refuse (leaving the remnant) otherwise; optionally add a negative order for an entry injected mid-run.
- **mi2 (Minor)** — design:22 + cmd/arclet/main.go:64: the top-level usage string advertises only `backup --out DIR`. Either admit the one-line usage-text update into the blast radius or explicitly waive it; `runBackup`'s own usage error (cmd/arclet/backup.go:242) is in-scope and must change.
- **mi3 (Minor)** — design:14 + docs/backup.md:48–53: locking *every* backup changes baseline behavior — two concurrent same-DIR runs without `--keep` could previously both succeed (distinct seconds); now the loser exits busy before `pg_dump`. Correct for retention consistency, but docs/backup.md must say so (order 8 already tests it).
- **mi4 (Minor)** — design:13: partial prune reports the failed step/path on stderr but does not itemize deleted victims. Print deleted names to stdout so an operator can reconcile a partial run.
- **mi5 (Minor)** — design:35 (order 8) + design:36 (order 9): order 8's fixture exercises `flock` on Linux only. Add a one-time macOS flock-on-directory assertion to the MacBook step of order 9; Darwin behavior has no in-repo evidence.
- **mi6 (Minor)** — docs/backup.md:97–103: as bound, the retention section names the flag only in its heading and reads as operator guidance. The planned docs edit must explicitly state the `--keep N` syntax on the `arclet backup` command line, the N≥1 refusal, and that 7 is an example, not a default (design:7 already promises this; keep it as an acceptance item so it cannot slip).

## 10. Verdict

**VERDICT: GO-with-amendments.**

All seven grading criteria pass: data safety (§2), failure semantics (§3), concurrency (§4), scheduling (§5), blast radius/dependencies (§6), RED oracle (§7), simplicity (§8). The design is internally coherent, honestly scoped (no remote durability, no P7 weekly tiers, "syntax/argv evidence only"), and every one of the 50 citations resolves against the bound baseline — 50 verified, 0 stale. The data-safety core — verify-before-prune, strict pair eligibility, name==time ordering with the future-dated safety skip, `min(N, eligible)`, rename-based unlisting, no rollback on retention failure — has no holes under the design's stated trust model. No blocker; one Major that is evidence wiring, not correctness.

**Required fixture-brief amendments (must land with, or before, implementation):**

1. **M1** — reconcile design:22 with order 9: either extend the spike runner's hardcoded unit/plist lists (run-linux.sh:40–45, check-systemd.py:101–103) and scope "no edits" to the product check suite, or declare order 9 as recorded manual receipts on the verification hosts.
2. **mi2** — usage text: `[--keep N]` must appear in `runBackup`'s usage error (cmd/arclet/backup.go:242) and either in the top-level usage (cmd/arclet/main.go:64 — admit it into the blast radius) or be explicitly waived.
3. **mi3 + mi6** — docs/backup.md: document the `--keep N` syntax and N≥1 refusal, the new busy-exit behavior for concurrent same-DIR runs (including without `--keep`), and that 7 is an example, not a default.
4. **mi1** — post-rename two-entry re-validation before removal, or an explicit negative order covering a mid-run injected entry.

Recommended, not required: **mi4** (deleted victim names on stdout), **mi5** (one-time macOS flock-on-directory assertion inside order 9).

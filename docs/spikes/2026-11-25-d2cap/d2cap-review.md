# D2 skill-directory name cap (d2cap) — independent exact-byte implementation review

STATUS: COMPLETE
VERDICT: GO — scoped to the pinned bytes below on the adopted dirty `integration/w2` tree. Blockers: none. Majors: none. Minors requiring code change: none. Advisories: 3 (a-1 owner-pending full sweep, a-2 test-arm coverage notes, a-3 citation drift in the D2 impl-review doc). Disclosed limit: a skill directory with more than 64 entries now refuses the whole snapshot (§3).

Boundary: skills loaded only via the skill tool (`arclet-engineering` including `references/design-review-protocol.md`, `swarm-lane-worker`); no path under `~/.hermes` was read, listed, or opened (one automatic harness spill file for a skill-tool result was left unopened; the needed reference was re-pulled through the skill tool); no environment variables inspected for keys; no credential value encountered, stored, or repeated; review read-only except this file; only read-only git operations (`branch --show-current`, `status --porcelain`); no builds, tests, gates, or probes run by this review — all run evidence comes from the pinned receipts. The concurrent `secret-origin-design.md` / `session-recall-tool-design.md` lanes were not read and are out of scope. Synthetic identifiers inside the reviewed test source are repo test data, not credentials.

## Reviewed bytes (sha256, verified at review start and re-verified immediately before this write)

| File | sha256 |
|---|---|
| [internal/importer/definitions.go](/home/rpw/work/arclet-integration2/internal/importer/definitions.go) (post-cap) | `03254574ed7c75a254d7b1d851549ccbefa75d090da582829fa139171ad4ec6c` |
| [internal/importer/definitions_cap_test.go](/home/rpw/work/arclet-integration2/internal/importer/definitions_cap_test.go) (new) | `30336848b6a2818046b1ce893cc6069b1c20fb81d1515a5f745b70abf811279f` |
| [docs/spikes/2026-11-25-d2cap/run-d2cap.sh](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-25-d2cap/run-d2cap.sh) | `4324a139289084480d516ecf897951121f5ddbaaf3b4ed825466838a2dd54412` |
| [d2cap-red.log](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-25-d2cap/d2cap-red.log) | `c169d6d0db0d185264db031a6de3559c2caf71ec032cc713df65d259522e1fd6` |
| [d2cap-green.log](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-25-d2cap/d2cap-green.log) | `70ca0093f4ab0a1367ac9a4f23800673708ebd794d61996f380ac2dfdac0078a` |

Basis: checkout `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471` — the same checkout string both receipts self-report ("with uncommitted changes"); the pinned files are uncommitted candidates on the shared dirty tree, per the brief. The pre-image `fa179074…b81` is established at digest level by the RED receipt plus the D2 review's n-2 citation, not by literal bytes — see §5.

## 1 Criterion 1 — cap placement and `definitionNames` semantics: CONFIRMED

- [definitions.go:268](/home/rpw/work/arclet-integration2/internal/importer/definitions.go:268) calls `definitionNames(skill, 64)`, under the intent comment at [:267](/home/rpw/work/arclet-integration2/internal/importer/definitions.go:267) ("Match the snapshot root's 64-name limit; sidecars count only toward the cap").
- [`definitionNames` :158-167](/home/rpw/work/arclet-integration2/internal/importer/definitions.go:158): `dir.Readdirnames(max + 1)` at [:159](/home/rpw/work/arclet-integration2/internal/importer/definitions.go:159) — the enumeration itself is bounded at 65 names. Only `io.EOF` is tolerated ([:160-162](/home/rpw/work/arclet-integration2/internal/importer/definitions.go:160)); any other error maps to `definitionIO`. `len(names) > max` returns `definitionLimit` ([:163-165](/home/rpw/work/arclet-integration2/internal/importer/definitions.go:163)), so the limit fires exactly when a 65th entry exists. It counts every real directory entry: Go's `Readdirnames` excludes only `.` and `..`, so dot-files count toward the cap — the correct semantics for a bound, though no test arm uses a dot-file name (a-2).
- Consistency: root [:40](/home/rpw/work/arclet-integration2/internal/importer/definitions.go:40) `definitionNames(root, 64)`; skills listing [:218](/home/rpw/work/arclet-integration2/internal/importer/definitions.go:218) `definitionNames(dir, 60)`; skill dir now 64. All three use the same refuse-not-truncate, cap+1 mechanism; 60 bounds the number of skills, 64 bounds entries of the snapshot root and of one skill directory. The [design](/home/rpw/work/arclet-integration2/docs/plans/definitions-import-design.md:24) states "Max 64 immediate root entries and 60 immediate skill entries …; count at most cap+1"; the per-skill-dir cap extends that stated mechanism to the one directory the design left unstated — exactly the bound asymmetry the D2 review's n-2 flagged — reusing the root's 64 rather than inventing a new constant.

## 2 Criterion 2 — alias / found / Skipped unchanged; sidecars never opened: CONFIRMED

- Current shape: case-alias loop [:272-282](/home/rpw/work/arclet-integration2/internal/importer/definitions.go:272) (non-exact-case leaf or a second equal-fold name → `definitionPath`); `!found` → `Skipped++` + nil ([:283-286](/home/rpw/work/arclet-integration2/internal/importer/definitions.go:283)); `found` → `addText(…, "SKILL.md", …)` at [:287](/home/rpw/work/arclet-integration2/internal/importer/definitions.go:287).
- Sidecars are never opened: the enumeration is name-only (`Readdirnames`, no open), and the only content read in `readSkill` is the fixed leaf via [`definitionRead` :169-194](/home/rpw/work/arclet-integration2/internal/importer/definitions.go:169) (Fstatat pre-check, openat, cap+1 read) — reached only with the literal `"SKILL.md"`.
- Unchanged vs the pre-image is proven behaviorally by the RED receipt: on the `fa179074` bytes, the new test's `case_alias` arm (`skill.md` → `definitionPath`) and `at_cap` arm (64 entries → nil, exactly 1 candidate) PASS, while only the two over-cap arms differ (`got <nil>` vs `want limit`). The only behavioral delta the receipts show between pre and post bytes is the cap itself.

## 3 Criterion 3 — >64-entry skill directories are refused: acceptable, disclosed limit

- On overflow, `definitionLimit` propagates `readSkill` → `readSkills` ([:248-250](/home/rpw/work/arclet-integration2/internal/importer/definitions.go:248)) → `ReadDefinitions` returns the zero snapshot plus the error ([:82-84](/home/rpw/work/arclet-integration2/internal/importer/definitions.go:82)): the whole snapshot is refused with a fixed sentinel, nothing partially retained — fail-closed, matching the design's stated policy "unsafe/malformed recognized input or overflow refuses the whole snapshot, never truncates" ([design :24](/home/rpw/work/arclet-integration2/docs/plans/definitions-import-design.md:24)).
- Under the operator-curated model ([design :7-8](/home/rpw/work/arclet-integration2/docs/plans/definitions-import-design.md:7): operator selects/reviews text; a hand-curated interchange, not an export), a skill directory carrying >64 entries is operator non-curation rather than a valid artifact being rejected — sidecars are never copied or imported anyway ([design :15](/home/rpw/work/arclet-integration2/docs/plans/definitions-import-design.md:15)), so >64 of them carry nothing the importer would use. **Disclosed limit:** a genuine skill shipping more than 63 sidecar files alongside `SKILL.md` cannot be imported without pruning; the refusal is indistinguishable from the root/skills overflow (bare `limit` sentinel). This is the remediation the D2 review's n-2 itself requested ("cap it"), trading an unbounded read-only enumeration for a hard cap aligned to the root's 64.

## 4 Criterion 4 — test validity: CONFIRMED

- RED fails for the right reason: the FAIL diagnostics at [d2cap-red.log:107](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-25-d2cap/d2cap-red.log:107) and [:109](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-25-d2cap/d2cap-red.log:109) read `readSkill with 65 names: got <nil>, want limit` / `with 66 names: got <nil>, want limit` at `definitions_cap_test.go:44` — the cap is missing on the pre bytes, not a setup failure: the same run's `at_cap` control PASSes (fixture valid) and `case_alias` PASSes (alias machinery independent of the cap). Exit 1 ([:120](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-25-d2cap/d2cap-red.log:120)).
- Oracle exactness: the comparison is error-sentinel identity (`err != tc.want`, [test :43](/home/rpw/work/arclet-integration2/internal/importer/definitions_cap_test.go:43)) — no other error can satisfy an arm, and a GREEN regression (cap removed) fails loudly; the RED run itself is that proof.
- Controls meaningful: `at_cap` pins the boundary at exactly 64 (63 sidecars + leaf admitted; exactly 1 candidate produced, [test :46-48](/home/rpw/work/arclet-integration2/internal/importer/definitions_cap_test.go:46)); `case_alias` proves the path-refusal still fires and is not masked by the cap. The two over-cap arms place the 65th name both as leaf+64 sidecars and as leaf+65 sidecars ("over cap in sidecars alone").
- Census: RED 2 FAIL + 2 PASS; GREEN 4/4 PASS ([d2cap-green.log:110-114](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-25-d2cap/d2cap-green.log:110)), `ok … 1.617s`, exit 0. The pinned runner ([run-d2cap.sh:5-6](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-25-d2cap/run-d2cap.sh:5)) carries `-race -count=1 -v` and `go vet`; GREEN's exit 0 certifies vet clean on the capped bytes (the script propagates the test status and aborts on vet failure via `set -e`).
- No tempdir leak: `t.TempDir()` ([test :24](/home/rpw/work/arclet-integration2/internal/importer/definitions_cap_test.go:24)) auto-cleans; the only opened handle is defer-Closed ([:41](/home/rpw/work/arclet-integration2/internal/importer/definitions_cap_test.go:41)); all writes are inside the temp root ([:29-36](/home/rpw/work/arclet-integration2/internal/importer/definitions_cap_test.go:29)); no `os.MkdirTemp`, nothing outside it.

## 5 Criterion 5 — RED/GREEN pins: CONFIRMED

- RED receipt: the runner's own `shasum` rows pin `definitions.go` = `fa179074…b81` (pre-image) and the test = `30336848…f` before the run ([d2cap-red.log:103-104](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-25-d2cap/d2cap-red.log:103)); the gate-harness census agrees ([:84-85](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-25-d2cap/d2cap-red.log:84)). GREEN pins `03254574…c6c` + `30336848…f` ([d2cap-green.log:85](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-25-d2cap/d2cap-green.log:85), [:103-104](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-25-d2cap/d2cap-green.log:103)). The test pin is identical in both receipts, as the brief requires.
- Census integrity (programmatic row-by-row comparison): 97/99 rows byte-identical across the two receipts; the only deltas are row 85 `definitions.go` (`fa179074` → `03254574`, the allowlisted change) and row 95 gate.sh temp path (`arclet-gate.aabK8L` → `arclet-gate.QNbQWv`, same digest `2314942b…` — disposable workspace naming). Both receipts self-report the same checkout `15e22fc4…` and ran the same pinned `scripts/gate.sh` (`d55dbb0a…`) staged copy — runner identity across attempts.
- Pre-image reconstruction limit: the literal `fa179074` bytes are not on disk anywhere local (`definitions.go` exists only in this checkout, at the post-cap digest) and were never committed (file untracked). The diff is therefore established at the level the evidence supports: digest-bound pre bytes (RED receipt), the [D2 impl review n-2](/home/rpw/work/arclet-integration2/docs/plans/definitions-import-impl-review.md:92) citation describing the pre mechanism ("enumerates each skill directory's entry names in 64-name batches until EOF with no total cap … names only, nothing opened, retained, or counted"), and the RED behavioral census proving the pre bytes lacked exactly the cap while retaining alias/skip semantics. Nothing in the verdict depends on pre-image bytes beyond the digest pins.

## 6 Findings

**Blockers:** none. **Majors:** none. **Minors requiring code change:** none.

**Advisories:**

- **a-1 (owner-pending, evidence scope)** `d2cap-full.log` is absent from the spike directory: the full D2 fixture battery has not yet been re-run against the capped bytes on a bound receipt. This review is scoped to the focused RED/GREEN receipts plus the source bytes; the parent owns the sweep. The five-line delta in one function and the focused receipts make this a disclosure, not a defect.
- **a-2 (test-arm coverage, no change requested)** The new test has no missing-`SKILL.md` arm (the `!found` → `Skipped++` path is unchanged by inspection and was exercised by the D2 fixture battery on the pre bytes per `d2-green-1.log`) and no dot-file-name arm even though dot-files count toward the cap (stdlib-defined; same counting as the root/skills listings the D2 battery already covers).
- **a-3 (citation drift, documentation-only, different doc)** The [D2 impl review](/home/rpw/work/arclet-integration2/docs/plans/definitions-import-impl-review.md:92) citations into the pre-image `readSkill` are mutually inconsistent (n-2 cites `:268-287`; its §3 cites `:276-283` and `:292`) — loose-but-covered attributions per the design-review protocol; the semantic claim is receipt-backed. No repo change required.

## 7 Per-criterion verdict summary

| # | Criterion | Verdict |
|---|---|---|
| 1 | `definitionNames(skill, 64)` at :268; semantics (all entries incl. dot-files, limit > max, bounded max+1 read); consistent with root 64 / skills 60 | CONFIRMED (§1) |
| 2 | Case-alias + found/Skipped unchanged; sidecars never opened | CONFIRMED (§2) |
| 3 | >64-entry skill dir refusal acceptable per operator-curated model | CONFIRMED as disclosed limit (§3) |
| 4 | RED fails for the right reason; controls meaningful; no tempdir leak | CONFIRMED (§4) |
| 5 | RED pins = pre `fa179074` + test `30336848`; GREEN pins = `03254574` + identical test pin | CONFIRMED (§5) |

## 8 Not run / gaps

- **Owner-pending:** the full sweep `d2cap-full.log` (a-1).
- **Not run by this review:** any build, test, vet, gate or probe invocation — all run evidence is from the pinned receipts; no live-install or PG work.

## 9 Churn note

Unrelated working-tree churn across many sibling lanes was observed via `git status --porcelain` and left untouched; none of it intersects the five pinned files, all of which re-verified at their brief pins immediately before this write. The reviewed `definitions.go` and test are untracked candidates on the shared dirty tree, consistent with the brief.
REPORT docs/spikes/2026-11-25-d2cap/d2cap-review.md sha256 f3ba19569c304845b7c7ccfbcd37426fdac9be4d02b5750a5a74aaf5420e011d VERDICT GO

# C7 release design review — independent exact-byte design review

STATUS: COMPLETE

**Verdict: GO-with-amendments**, scoped to the pinned design bytes (`docs/plans/release-design.md`, sha256 `5c62cfbe00f708d3b70c22de367bcdced57a6164cd11167a7874e9bc55bdb26a`, 36 lines). No blockers. Two Majors (M1, M2) are bounded text amendments to this design doc — install reinstall semantics and the release version/tag contract — that must be applied before the fixture brief freezes; the fixture-brief amendments in §12 are additive and none reopen the design's architecture.

## 1. Binding

- Checkout `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471` — matches the design's prose basis "HEAD `15e22fc4d960` plus dirty/untracked files" ([release-design.md:4](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L4)).
- Bound design doc verified twice (before tracing and immediately before this report): sha256 `5c62cfbe00f708d3b70c22de367bcdced57a6164cd11167a7874e9bc55bdb26a`, 36 lines — exact match to the brief's pin.
- Read-only review: the adopted dirty tree on disk is the authority (tracked, modified and untracked files read directly); no git state changes, no builds, no gates, no live probes. Skills loaded only via the skill tool; no path under the agent home was read, listed, or grepped; no environment variables inspected. Concurrent lanes' outputs (`secret-origin-design-review.md`, `session-recall-tool-design-review.md`) are out of scope and untouched.
- The only file written by this review is `docs/plans/release-design-review.md`.

## 2. Citation audit (mechanical)

All 21 checkout anchors in the design were extracted and resolved programmatically (label-parsed ranges, true line numbers, per-file line counts): **28 range instances verified / 0 stale, across 16 unique files**. 2 external links (`go.dev/doc/go1.24`, `man.openbsd.org/ssh-keygen`) are deferred to implementation freeze per the offline-review protocol. Exact-hit spot checks that anchor high-stakes claims:

| Claim | Anchor | Resolved content |
|---|---|---|
| C7 backlog row | [backlog.md:45](/home/rpw/work/arclet-integration2/docs/plans/backlog.md#L45) | C7 release row, `arclet version` shipped, builds/checksums/signing/install open |
| Map row 24 | [usable-arclet-map.md:39](/home/rpw/work/arclet-integration2/docs/plans/usable-arclet-map.md#L39) | row 24 "Release artifacts, signing, install", partial, Late |
| `arclet version` ships | [main.go:77–80](/home/rpw/work/arclet-integration2/cmd/arclet/main.go#L77) | `version` arg dispatch → `runVersion` via `debug.ReadBuildInfo` |
| BuildInfo reader | [version.go:9–31](/home/rpw/work/arclet-integration2/cmd/arclet/version.go#L9) | reads `Main.Version`, `vcs.revision`, `vcs.modified` → prints `arclet %s rev %s %s` |
| Toolchain pin | [gate.sh:17–19](/home/rpw/work/arclet-integration2/scripts/gate.sh#L19) | `shasum`/`sha256sum` fallback (precedent for install.sh) + `GOTOOLCHAIN=go1.26.11` |
| cgo call sites | [workspace_write.go:381,779](/home/rpw/work/arclet-integration2/internal/engine/workspace_write.go#L381) | `unix.Openat` :381, `unix.Flock` :779 — pure-Go `x/sys/unix`, no cgo |
| SQLite scope | [hermes.go:18](/home/rpw/work/arclet-integration2/internal/importer/hermes.go#L18) | `_ "modernc.org/sqlite"` blank import; repo-wide grep finds no other use → import reader only |
| Embedded SQL | [migrate.go:14–17](/home/rpw/work/arclet-integration2/internal/engine/migrate.go#L14) | `//go:embed migrations/0*.sql` + `catalog.sql` (12 files on disk) → "including embedded SQL" in the transfer inventory is grounded |
| Launcher ambient globs | [macbook-gate.py:90–108](/home/rpw/work/arclet-integration2/scripts/macbook-gate.py#L90) | `paths = ['cmd','internal','go.mod','go.sum', …]` at :93 — the ambient globs the design's exact manifest replaces; no launcher edit needed |
| W1 container install host | [run-linux.sh:9–13](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-20-linux/run-linux.sh#L9) | Darwin arm64 + Colima `linux/arm64` container; systemd installed in-container |

Unlinked prose claims verified separately: HEAD prefix ✓; "the three actual CGO-disabled builds" resolves to exactly three historical `CGO_ENABLED=0` build commands ([local-preview README:21](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-19-local-preview/README.md#L21), [run-in-container.sh:55](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-20-linux/run-in-container.sh#L55), [:58](/home/rpw/work/arclet-integration2/docs/spikes/2026-11-20-linux/run-in-container.sh#L58)) ✓; deploy templates exist with executable-path placeholders ([arclet.service:7](/home/rpw/work/arclet-integration2/deploy/systemd/arclet.service#L7) `ExecStart=%h/.local/bin/arclet serve`, [dev.arclet.gateway.plist:9](/home/rpw/work/arclet-integration2/deploy/launchd/dev.arclet.gateway.plist#L9) absolute placeholder) so "adapt unit executable paths to the prefix" is real; `git tag` is **empty** (0 tags) — basis for M2 below.

**docs/install.md pre-existence:** tracked, unmodified, 68 lines. Today it documents build-from-checkout ([install.md:7–14](/home/rpw/work/arclet-integration2/docs/install.md#L7)) and systemd/launchd service setup ([install.md:27–61](/home/rpw/work/arclet-integration2/docs/install.md#L27)). The design changes it (it is in the write allowlist) to add verified-artifact install while keeping the service sections — it cites both ranges at [release-design.md:25](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L25). No existing content is invalidated by C7; the build-from-source path remains true alongside.

## 3. Reproducibility

All brief requirements are present and technically sound:

- Flags: `-trimpath`, `-buildvcs=true`, `-ldflags='-s -w -buildid='`, `CGO_ENABLED=0`, `GOWORK=off`, `-mod=readonly`, `GOTOOLCHAIN=go1.26.11` ([release-design.md:10](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L10)). The toolchain literal matches `toolchain go1.26.11` at [go.mod:5](/home/rpw/work/arclet-integration2/go.mod#L5) and the gate's existing pin. `-s -w` (symbol/DWARF strip) and empty `-buildid` do **not** remove `runtime/debug.BuildInfo` (separate buildinfo section), so `arclet version` and `go version -m` keep reporting `Main.Version`/`vcs.*` — the design's stamping-without-breaking-BuildInfo approach works with the existing [version.go](/home/rpw/work/arclet-integration2/cmd/arclet/version.go#L13) unchanged.
- VCS stamping: `Main.Version` from tags is Go ≥ 1.24 behavior (the design's external link), `vcs.time` derives from the HEAD commit, and `SOURCE_DATE_EPOCH` is set to the bound commit's Unix committer time — consistent and deterministic. Dirty-tree handling is honest: operator builds refuse dirty sources; the fixture preserves the adopted dirty bytes and must report `dirty` via `vcs.modified=true` (version.go prints it), never substituting HEAD ([release-design.md:11](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L11)).
- Archives: fixed member order, ustar headers (avoids pax timestamp extensions), relative regular files, uid/gid 0, modes 0755/0644, mtime=SOURCE_DATE_EPOCH, no ACLs/xattrs/AppleDouble, then `gzip -n` at a fixed level with the pinned host gzip ([release-design.md:16](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L16)). Path-sorted SHA256SUMS covers the three archives plus the separately shipped `install.sh`. See m3 for the "sorted" wording.
- Two-build independence: two disposable workspaces seeded from one bound Git inventory (full HEAD, tag refs, deleted-path list), overlay of pinned bytes/deletions, **separate build caches and output dirs outside both roots** ([release-design.md:30](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L30)). `-buildvcs=true` requires `.git` in the build root; the local Git seed provides it, and the "no `.git` transfer" rule in the transfer inventory ([release-design.md:29](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L29)) governs the gate transfer, not the local seed — no contradiction. Gaps: GOPATH/GOMODCACHE and per-workspace temp dirs are not named, and `GOPROXY` is not forced off after the `go.sum` verify preflight (m2). Shared module cache is content-addressed and `go.sum`-verified so it cannot change output bytes, but the brief asks for genuinely independent cache/temp isolation — name it.
- CGO_ENABLED=0 feasibility: confirmed, not assumed. No first-party `import "C"` anywhere under `cmd/`/`internal/`; the only sqlite driver is pure-Go `modernc.org/sqlite` (no mattn driver in go.mod/go.sum); `x/sys/unix` (v0.50.0, [go.mod:46](/home/rpw/work/arclet-integration2/go.mod#L46)) is pure Go; three precedent CGO-disabled builds exist.

## 4. Signing

- Commands and namespace: `ssh-keygen -Y sign -f <key> -n arclet-release SHA256SUMS` and the matching `ssh-keygen -Y verify -f <allowed-signers> -I arclet-release -n arclet-release -s SHA256SUMS.sig < SHA256SUMS` ([release-design.md:19–20](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L19)) — correct OpenSSH SSHSIG usage, namespace consistent on both sides, principal `-I` matches the trust file.
- Key handling: explicit `release.sh sign` step; refuses absent/empty key path or non-private-key input; no key search; SSH agent disabled; keys never in repo/archives/transfers/receipts; the gate generates and discards its own throwaway Ed25519 key. Trust anchor via an independent channel, never a key beside the downloads. All correct.
- Version floor (m1): the design says "Use OpenSSH 8.2+ already on supported install hosts; fail closed if missing." Grounded correction: `ssh-keygen -Y sign/verify` with namespace-embedded signatures was introduced in **OpenSSH 8.1** (OpenSSH 8.1 release notes: "experimental lightweight signature and verification ability … signatures embed a namespace"); 8.2 hardened it and added FIDO. macOS 11 Big Sur — the minimum Apple Silicon macOS — ships **8.1p1** (macOS component trackers; Monterey ships 8.6p1); Debian-family install hosts ship ≥ 8.2/8.4/9.x; RHEL 9 ships 8.0p1 which correctly fail-closes (no `-Y`). So the capability floor is 8.1, and "8.2+ already on supported install hosts" is inaccurate for macOS 11: a parsed `>= 8.2` check would refuse a Big Sur host whose ssh-keygen works. Recommend a capability probe (`ssh -V` parse ≥ 8.1 or a `-Y` usage probe) with fail-closed, keeping 8.2 as the advisory floor.
- allowed_signers file format is not stated (m4) — one line needed: `<principal> <keytype> <base64-key>`, principal must equal `arclet-release`.

## 5. Install/uninstall

The installer satisfies every brief property except idempotency (M1):

- POSIX `sh`; local files with expected version and user-chosen absolute prefix; host-target selection with rejection of unsupported hosts; download/save first, no `curl | sh`; **signature AND `install.sh` digest verified before the installer executes**; manifest/signature/archive staged in private scratch ([release-design.md:23](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L23)).
- `shasum -a 256` on macOS / `sha256sum` on Linux ([release-design.md:24](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L24)) — portable, with the repo precedent at [gate.sh:17](/home/rpw/work/arclet-integration2/scripts/gate.sh#L17). "Match exactly one signed SHA-256 for the expected basename" prevents duplicate-basename and ambiguous-match attacks.
- Safe extraction: exact member list required, regular-file types only (no traversal, links, or duplicates), validated **before** extraction; the same verified bytes are extracted in scratch, then installed to `<prefix>/bin` and `<prefix>/share/arclet`. Refusal of occupied Arclet destinations and symlinked paths in a user-controlled prefix.
- No elevation, no `init`, no service-manager calls; next steps printed (PG18, `ARCLET_DSN`, `arclet init`, adapt unit executable paths to the prefix, explicitly enable one gateway, optional backup scheduling) — consistent with the real template placeholders (§2).
- Uninstall: stop/disable or unload manually installed units first, remove only the installed binary and known docs/templates (prune empty dirs), retain `ARCLET_HOME`, config, keys, backups and PG18 ([release-design.md:25](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L25)) — matches the brief's retention requirements.
- **M1:** "Refuse occupied Arclet destinations" with no stated reinstall/upgrade semantics contradicts the brief's explicit idempotency requirement. Re-running `install.sh` on an existing prefix fails; upgrading requires the documented uninstall first, which leaves a window where a manually enabled gateway points at a removed binary. The design must define reinstall semantics (e.g. byte-identical same-version reinstall permitted atomically via scratch+rename; differing bytes refused with the uninstall pointer) and the acceptance orders must drive it (A2).

## 6. Scope/non-goals

All four scope constraints are confirmed: no PG bundling — "PostgreSQL 18 is the only Arclet store, installed separately (C5 deferred); SQLite is an import reader only" ([release-design.md:7](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L7)), matching the single sqlite import site ([hermes.go:18](/home/rpw/work/arclet-integration2/internal/importer/hermes.go#L18)); no self-update keeper (C8 explicitly out); no publication; no native amd64 runtime claim — Linux amd64 stays build-only with native runtime at C1 ([release-design.md:35](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L35)), and the acceptance install hosts are macOS arm64 native plus the W1 `linux/arm64` container with no Linux rebuild.

## 7. Allowlist completeness (both directions)

Implementation writes are exactly `scripts/release.sh`, `scripts/install.sh`, `docs/install.md`; fixture writes exactly `docs/spikes/2026-11-25-c7/run-release.sh` (dir absent on the tree — expected pre-implementation, not a finding) ([release-design.md:28](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L28)). Absence proofs:

- `cmd/arclet/version.go` needs **no change**: `arclet version` already reads VCS-stamped BuildInfo and its test exists ([version_test.go](/home/rpw/work/arclet-integration2/cmd/arclet/version_test.go), adopted untracked). The design correctly avoids custom linker variables.
- `scripts/gate.sh` and `scripts/macbook-gate.py` need **no change**: the fixture's exact per-file manifest replaces the launcher's ambient shared globs ([macbook-gate.py:93](/home/rpw/work/arclet-integration2/scripts/macbook-gate.py#L93)) without editing the launcher; "No shared launcher edits" is stated and holds.
- README.md: no write needed — "local preview, not a release" ([README.md:5](/home/rpw/work/arclet-integration2/README.md#L5)) remains true with publication out of scope; build-from-source docs stay valid. Docs lag → owner at adoption, not the allowlist.
- LICENSE.md must ship (FSL-1.1's Apache-2.0 conversion clause makes license text part of any release) — present, tracked, in the transfer inventory ([release-design.md:29](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L29)).
- No CI change (C10 is a separate in-review lane), no `.gitignore` change (staging outside the source tree), no ADR in the allowlist (consistent with sibling slices).
- The explicit transfer inventory enumerates go.mod/go.sum/LICENSE/README/install.md/backup.md/design doc/fixture runner plus all five deploy templates and GREEN's two scripts, with exact tracked+untracked `cmd`/`internal` enumeration including embedded SQL and omitted deleted files — complete against the adopted tree (all 13 named paths verified to exist; migrations covered by the `internal` enumeration).

## 8. Test design

- RED is exact and correct: the brief's sentence appears verbatim ("C7: scripts/release.sh absent; want two independent byte-identical linux/amd64 tarballs and a verified SHA256SUMS."), asserted by absence in the bound source inventory and the staged workspace — not by transfer omission or exit 127 — with build/tool/transfer errors classified as setup failures ([release-design.md:33](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L33)). For an artifact-deliverable slice this is the right unmaskable oracle: deterministic on today's tree, and GREEN cannot pass while the scripts are absent.
- GREEN orders cover: two independent builds per target with `cmp` on binaries, archives and unsigned SHA256SUMS; independent manifest payload check; exact BuildInfo version/revision/dirty state; sign only after comparison; installs from artifacts only on macOS arm64 and the Colima `linux/arm64` container with `arclet version` pinned to BuildInfo and installed bytes matched to the verified archive; native template validation; explicit `arclet init` against separate scratch PG18; uninstall sentinels proving config/DB/unrelated prefix files survive ([release-design.md:34–35](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L34)).
- Order 4 negatives: tampered tarball → checksum refusal; corrupt signature / wrong trust key → signature refusal; both pre-extraction with prefix unchanged; omitted key → nonzero and no `.sig`; successful install → no `serve`/`init`/unit registration/service-manager invocation, checked before order 3's explicit init ([release-design.md:36](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L36)).
- Gap (A1): the design **requires** refusal of traversal members, links and duplicates ([release-design.md:24](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L24)) but **no acceptance order drives it** — the brief explicitly lists "traversal entry refused" as a required negative arm. Add the order.

## 9. Security

Fail-closed posture is consistent: verify-before-extract ordering; exactly-one signed hash match; member type/list validation before any extraction; symlinked-path refusal in the operator prefix; private scratch for manifest/signature/archive; namespace-fixed signing with out-of-band trust anchor; no key search and disabled agent; missing `ssh-keygen` refuses; no service-manager side effects from install; uninstall deletes only known paths and retains data/keys/backups/DB. Nothing imports untrusted text into execution. No credentials or secrets appear in the design or this review.

## 10. Simplicity grade

No over-build found; no cut proposed. Considered and rejected: the three-target build is required by the acceptance orders; ustar/fixed-order/gzip-`-n` are the minimum for byte-exact archives; the explicit manifest runner is the minimum that avoids launcher edits on a shared checkout; CPU-level pins (`GOAMD64=v1`, `GOARM64=v8.0`) are defaults made explicit — one flag each, cheap insurance against ambient environment drift.

## 11. Findings

**Blockers: none.**

**Majors (design amendments before fixture freeze):**

- **M1 — install idempotency/reinstall semantics missing.** [release-design.md:24](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L24) refuses occupied destinations with no reinstall path, while the brief requires an idempotent installer. Amend: define reinstall/upgrade semantics (recommend: byte-identical same-version reinstall allowed atomically; differing bytes refused with the uninstall pointer) and add the matching acceptance order (A2).
- **M2 — release version/tag contract unstated.** [release-design.md:11,15](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L11) puts `Main.Version` in filenames, but the repo has **zero tags** (`git tag` empty), the gate creates none ([release-design.md:30](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L30)), and Go's VCS stamping yields `Main.Version` from a tag on HEAD, else `"(devel)"`. Today's artifacts would be `arclet-(devel)-linux-amd64.tar.gz` and `arclet version` prints `arclet (devel) rev … dirty`; install.sh's "expected version" and the SHA256SUMS basenames inherit `"(devel)"`. Amend: state the operator release contract (annotated tag on the bound commit before `release.sh sign`, or explicit acceptance of `"(devel)"` naming for the dirty fixture builds and what GREEN asserts as the exact version literal).

**Minors:**

- **m1 — OpenSSH floor wording.** [release-design.md:20](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L20): real capability floor is 8.1 (`-Y` SSHSIG introduced there); macOS 11 arm64 ships 8.1p1 so "8.2+ already on supported install hosts" is inaccurate; use a capability probe with fail-closed (§4). RHEL 9 (8.0p1) correctly fail-closes.
- **m2 — two-build isolation not fully named.** [release-design.md:30](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L30): name GOMODCACHE/GOPATH and per-workspace temp dirs, and set `GOPROXY=off` after the `go.sum` verify preflight so operator builds fail closed on missing modules instead of fetching.
- **m3 — member order wording.** [release-design.md:16](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L16): state the fixed member order is **path-sorted**, matching the brief's "sorted tar entries" and the path-sorted SHA256SUMS convention.
- **m4 — allowed_signers format.** [release-design.md:20](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L20): add the one-line file format (`<principal> <keytype> <base64-key>`, principal = `arclet-release`).

## 12. Required fixture-brief amendments (additive; none reopen the design)

1. **A1:** negative order driving the already-required refusals — a crafted archive containing a `../` traversal member, an absolute-path member, a symlink/hardlink entry, or a duplicate member is refused before extraction with the prefix unchanged (couples to [release-design.md:24](/home/rpw/work/arclet-integration2/docs/plans/release-design.md#L24)).
2. **A2:** after M1's amendment, an install-twice order asserting the amended idempotency semantics (second run's outcome pinned: replace-identically or clean refusal).
3. **A3:** order 2 records the two workspaces' distinct cache/output/temp paths in the receipt, making the two-build independence observable rather than procedural.

## 13. Not run (owned by the parent)

Fixture RED/GREEN runs, the builds and `cmp`, signature/verification runs (including the throwaway-key gate), installs and the uninstall drill, native template validation (`systemd-analyze` in-container, `plutil`), the sweep, and any live OpenSSH probing. This review makes no execution claims; fixture design is not execution evidence.

## 14. Churn and boundary

Design bytes were re-hashed immediately before this report's write (match). Concurrent review lanes' files and the owner checkpoint were not read or modified. Boundary compliance: skills loaded only via the skill tool; no reads under the agent home; no environment inspection; no builds or gates; external OpenSSH facts grounded via web search only (OpenSSH 8.1 release notes; macOS component trackers).

## 15. Basis and input hashes (adopted dirty tree, sha256)

| Input | sha256 |
|---|---|
| docs/plans/release-design.md (bound) | `5c62cfbe00f708d3b70c22de367bcdced57a6164cd11167a7874e9bc55bdb26a` |
| docs/plans/backlog.md | `94d79f00ab34a1afa3d71c9516fe60de3d4f0610be15bb8e521eed296c583bdf` |
| docs/plans/usable-arclet-map.md | `86eef9f08db9a6897abb75ac4c357e78c6f33c2035d5352933d547fe4ff48a64` |
| docs/install.md | `76770605c1466bbbccde0e2bd8a2cca2dae00d9d3f57f9498401496051bfdc52` |
| docs/backup.md | `531b1e9ba0437b0c7a76293344c2f58333a9a317cc9aacffadcb6b92b2d84e65` |
| go.mod / go.sum | `7530fdd7…3f` / `c8b1d706…26` |
| cmd/arclet/version.go / version_test.go | `14446a41…c24` / `87a35452…bd2` |
| cmd/arclet/main.go | `3e51d47d…bbb` |
| internal/importer/hermes.go | `0128cccc…e7b` |
| internal/engine/migrate.go | `4af37c01…95a` |
| internal/engine/workspace_write.go | `e10421ff…bfe` |
| scripts/gate.sh / macbook-gate.py | `d55dbb0a…43f` / `99caa201…7a5` |
| deploy/systemd/arclet.service / arclet-backup.service / arclet-backup.timer | `3d28ef37…62d` / `036d0709…a85` / `96924352…482` |
| deploy/launchd/dev.arclet.gateway.plist / dev.arclet.backup.plist | `acd6933b…098` / `9e381abe…b93` |
| docs/spikes/2026-11-20-linux/run-linux.sh / run-in-container.sh / README.md | `3f666b2c…e7e` / `7fe6a957…18b2` / `8ccc200e…79f` |
| LICENSE.md / README.md / AGENTS.md | `fcc4ce57…420` / `448493cf…b41` / `28c15836…540` |

Report hash note: the sha256 in the final REPORT line below covers all bytes of this file up to and including the line immediately preceding that REPORT line; the REPORT line itself is excluded from its own digest.
REPORT docs/plans/release-design-review.md sha256 47d62856feace23898cd6ad44ba04bade2d18134465228a3cbdca893660e234d VERDICT GO-with-amendments

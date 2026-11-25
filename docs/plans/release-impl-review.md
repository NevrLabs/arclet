# C7 release packaging — compact exact-byte implementation review

> STATUS: COMPLETE

## 1. Binding and scope

Checkout `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d960`. Every bind hashed (sha256sum) BEFORE any content was read; all matched, line counts as pinned:

| Input | sha256 | lines |
|---|---|---|
| `scripts/release.sh` | `03fabc1f381dfc4e35b55e48173800e2390fbb8a64f90da6d481d8264e7ab4bd` | 102 |
| `scripts/install.sh` | `e6bfbe95cb7858737a951ca30425f4a354c81ca7130c39a3913b3ce203eeb2ab` | 188 |
| `docs/install.md` | `f3cc07b1fecf32656f9215636448734cf8524142d9b386e7a9d9b1d6aef63d30` | 146 |

Context: `docs/plans/release-design.md` (36 lines). Test evidence is owner-verified per brief and NOT re-derived: `c7-green-owner-retry2.log` (`3c59d0b9…`) passed 17 checks — byte-identical rebuilds for linux/amd64, linux/arm64, darwin/arm64; signing refuses without key; 9 installer refusals before extraction (tampered; bad/missing signature; no SSHSIG; `../`; absolute; symlink; hardlink; duplicate); macOS install; reinstall no-op; atomic upgrade keeping `arclet.prev`; owned-file uninstall; docs assertions; Linux arm64 install SKIPPED. Read set: the files above plus `docs/spikes/2026-11-25-c7/release_test.sh` lines 85–86 and 281–292 only. No Go code audited.

## 2. release.sh — reproducible release (PASS)

- Hygiene: `set -efu`, `LC_ALL=C`, `umask 077` (release.sh:2-4); `TZ=UTC0`, `COPYFILE_DISABLE=1`, unset `GZIP TAR_OPTIONS SSH_AUTH_SOCK SSH_AGENT_PID` (release.sh:41-42).
- Pinned toolchain, ambient Go state cleared: `GOTOOLCHAIN=go1.26.11 GOENV=off GOWORK=off GOFLAGS='' GOEXPERIMENT='' GOTELEMETRY=off` (release.sh:43); `GOPROXY=off CGO_ENABLED=0 GOAMD64=v1 GOARM64=v8.0` (release.sh:44).
- Caller `GOCACHE`/`GOMODCACHE`/`GOPATH`/`TMPDIR` are never assigned or overridden anywhere in the file; offline `go mod verify` preflight (release.sh:57-58).
- Builds: `-mod=readonly -trimpath -buildvcs=false -ldflags='-s -w -buildid='` (release.sh:65-66) — trimpath and empty buildid present; one binary per target from the fixed list (release.sh:48,64).
- ustar fixed metadata: byte-sorted fixed member list (release.sh:72-74), mtimes stamped from `SOURCE_DATE_EPOCH` (release.sh:36-40,80), uid/gid 0 with fixed owner names and `--no-acls --no-xattrs --no-fflags` on Darwin (release.sh:84-85), `--owner=root:0 --group=root:0` on Linux (release.sh:86); tar producer success tracked across the pipe since POSIX sh has no pipefail (release.sh:81-89); `gzip -n -9` (release.sh:88); path-sorted `SHA256SUMS` over the three archives plus the shipped installer (release.sh:50-53,92-98).
- Signing only with an explicit `--sign-key`: missing/empty/nonexistent key refused before any work (release.sh:20-22); namespace `-n arclet-release` (release.sh:97); agent disabled (release.sh:42).
- Cleanup/collision: pre-existing outputs incl. symlinks refused (release.sh:53-55); work is a private mktemp under out, `trap 'rm -rf'` on EXIT plus HUP/INT/TERM (release.sh:59-61); chmod/mv publish only after every target succeeded (release.sh:99-102). SemVer validation (release.sh:23-28); numeric `SOURCE_DATE_EPOCH` required (release.sh:29-31).

## 3. install.sh — verified install (PASS)

- POSIX sh only (shebang install.sh:1; no bashisms on full read), `set -efu` (install.sh:2) — `-f` also disables globbing; `umask 077` (install.sh:4).
- Quoting: every user-controlled path is quoted — `$prefix`-derived `$bin/$share/$active/$prev/$state` (install.sh:47-51), `"$share/$file"` (install.sh:95,98,180,183), `"$artifacts/…"` (install.sh:127-128), `"$allowed"` (install.sh:127), `"$work/…"` throughout. The only unquoted expansions are the fixed whitespace-free inventories `$files`/`$dirs`/`$created` (install.sh:46,67,79-81,95,149), membership-validated at install.sh:79-81; prefix-with-spaces is exercised by the owner evidence.
- Private snapshot first: allowed_signers, `SHA256SUMS`, `.sig`, and archive are copied into the mktemp work dir before any verification (install.sh:114-128). Then: signature probe + trusted verify with namespace/identity `arclet-release` (install.sh:132-136); exact-one strict checksum match on the snapshot (install.sh:137-143); inventory — exact sorted name set compared against `tar -P` listings so `../` and absolute member names stay visible and are rejected (install.sh:145-152), plus a type/count listing rejecting non-regular, symlink and hardlink members (install.sh:153-155); extraction consumes the SAME work bytes (install.sh:163-166) with `--no-same-owner --no-same-permissions`. No TOCTOU: artifacts are never re-read after snapshot.
- Refusals precede any mutation: destination/leaf symlink checks (install.sh:55-65,84-95); same-version-different-bytes refused (install.sh:157-158). Owner evidence: all 9 refusal arms left the prefix unchanged with no extraction.
- No sudo, no network, no service-manager calls; no `ARCLET_HOME` or DB access anywhere in install.sh:1-188; the fixture's forbidden-event check (release_test.sh:290) and per-call deny-extract env (release_test.sh:283) corroborate at evidence level.
- Atomic upgrade: hidden stage dirs in the prefix, then rename-order docs → `arclet.prev` → active binary → identity-last (install.sh:172-186); previous binary preserved as `bin/arclet.prev` (install.sh:175-178); verified reinstall of the identical version is a no-op (install.sh:157-161).
- Uninstall removes only owned files, the predecessor if recorded, and rmdir's only state-recorded created dirs (install.sh:97-104); no-op when nothing is installed (install.sh:88).
- Trap cleanup removes both stages and work on EXIT; HUP/INT/TERM exit 1 (install.sh:115-122).

## 4. docs/install.md (PASS)

- Verify-before-run with a complete worked example — signature verify, exact-one `install.sh` digest match, then execute (install.md:23-46), stated explicitly at install.md:23.
- Exact allowed_signers line with namespace restriction (install.md:19-21); out-of-band key/fingerprint guidance (install.md:12-17).
- PG18, DSN/`arclet init`, systemd and launchd setup are manual operator sections (install.md:75-123,125-146); "does not download, elevate, initialize a database, or start a service" (install.md:52-53) matches the installer's printed pointer (install.sh:187-188).

## 5. Owner test repairs — release_test.sh:85-86, 281-292 (read only; no weakening)

- 85-86: GOROOT is parsed from the last line of merged `go env GOROOT` output (a first-use toolchain download notice precedes it). Parsing plumbing only; no assertion text inside the window changes meaning. No weakening.
- 281-292: the unchanged-snapshot baseline is re-taken immediately before every installer call (release_test.sh:282), the forbidden-event assertion is kept (release_test.sh:290), and the strict before/after comparison is kept with added changed-path diagnostics (release_test.sh:291-292). Strictly stronger isolation (release builds between installs are no longer misattributed). No weakening.

## 6. Linux install — UNVERIFIED (stated per brief)

The Linux arm64 install/uninstall path has never executed (skipped in the owner receipt); Linux amd64 is build-only by design. The installer's Linux branches (host mapping install.sh:40-43, GNU tar listing flags, sha256sum fallback) are correct on reading but rest on reading plus macOS-only receipts.

## 7. Findings

**Blockers: none. Majors: none.**

Minors (all non-blocking):
1. install.sh:172-186 — the hidden `.arclet.*` stage dirs are not recorded in the identity file; traps cover EXIT/HUP/INT/TERM (install.sh:121-122), so a hard kill (SIGKILL/power loss) inside the staging window leaves litter that uninstall never removes. Inert residue; recording the stage dirs in state (or staging under `$work`) closes it. Same class: release.sh:59 can litter under `$out` on SIGKILL.
2. release.sh:20-22,97 — a non-private key file passes the early existence/size check and fails only inside ssh-keygen at sign time; still fail-closed before any publish (release.sh:99-102), but the diagnostic is late.
3. Platform coverage — release.sh Linux host branches (release.sh:36-40,86) and the whole Linux install path have no executing receipt (macOS-only evidence); reading-level correctness only. One Linux-arm64 install receipt closes it.

## 8. Boundary

Skills loaded only via the skill tool; no path under the agent home read; no environment variables inspected; no git state changes; read-only except this file. Only key material in scope is the gate's throwaway test key (test data).

VERDICT: GO — every brief criterion passes with file:line evidence; three Minors, all non-blocking; Linux install stated unverified above.

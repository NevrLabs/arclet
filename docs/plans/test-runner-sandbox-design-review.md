# Design review — C9/S6 confined local test runner (exact-byte)

STATUS: COMPLETE
Review of docs/plans/test-runner-sandbox-design.md @ sha256 f87e02adb9d3f3a2190ead50228b2e8d10d3bcbc2cca94ce785876a6f1e6ca69 (BIND OK, matches brief pin). Checkout integration/w2 @ c2d9f21 (matches stated basis), dirty tree as adopted. Design-only: no build, no gate run, no edits outside this report.

## Bindings and citation audit
- Sources table: 10/10 SHA-256 verified against current bytes (zero drift).
- Scripted citation audit (/tmp/citedump.txt): 25 links, 40 ranges resolved in-bounds, 0 stale, 0 missing. All 25 link targets spot-checked; key confirmations:
  - RED oracle byte-accurate: unoffered call replies exactly `{"error":"tool not offered"}` (run.go:660, conversation.go:1316); MCPValidate-before-JSONB store (conversation.go:1298–1305); encoded-reply budget machinery (run.go:1038–1075); registry name reservation (run.go:522–527).
  - Approval pins: parity-map:40 lane 4 says "exact-command one-time approval for first slice"; write-default-design.md:20 requires one-shot review for ARBITRARY commands only; backlog.md:12 records the 2026-11-25 policy "useful out of the box; only irreversibles prompt".
  - ADR S6 minimum (0001-arclet-core.md:206–214, 382) and process ownership (:220–222) fully covered by §2/§4/§5, incl. fail-closed and proven emptiness; doctor format (doctor.go:30–64) supports per-check lines and dependent skips (errSkipped).
  - Precedent contrasts hold: pi kills the process group only (shell.ts:282–305) and spools full output to a file (bash.ts:355–390) — both explicitly not copied; Hermes has selectable backends (terminal_tool_backends.py:50–66), bounded head/tail capture (terminal_tool.py:1362–1382, terminal_tool_result.py:151–154), pattern+`force` approval (terminal_tool.py:1113–1137, approval.py:1278–1325) — exactly as the design characterizes them.
  - workspace_undo.go:22–56 confirmed: PG unix-socket dirs incl. fallbacks excluded from the workspace view.

## Host facts (eternus, owner-observed) vs primitive choice
- bwrap ABSENT; systemd-run+unshare present; apparmor_restrict_unprivileged_userns=1; no delegated private cgroup parent ⇒ today NOTHING of the S6 profile works without root: correct outcome is fail-closed (no offer), which the design mandates.
- Operator prerequisite: `apt install bubblewrap` (non-setuid) plus Ubuntu's bwrap AppArmor profile shipped for userns-restricting releases — under restrict=1 a profile-permitted invocation is what makes unprivileged userns possible. Doctor's "probe actual capabilities, not a version check" (:46) is exactly the right clearance for AppArmor-mediated bwrap.
- Raw Go namespace syscalls are equally blocked today (util-linux unshare is not AppArmor-profiled) — consistent with the design's "not a fallback" (:21).
- `systemd-run --user --scope` under Delegate=no cannot create sub-cgroups or write cpu/mem/pids attributes (cgroupfs ownership follows delegation) ⇒ no working per-run caps; the design's rejection of a per-run scope wrapper (:24) and its requirement for an operator-provisioned delegated parent are correct. Note: this review session's live probe shows user@1000.service Delegate=yes (owner observed no; template-vs-instance or distro default drift) — irrelevant to the design, which uses neither, but reconcile before quoting host facts.
- RED reachability: on eternus only AFTER operator provisioning (A2); absent it, the design's own hold-path (:52) applies. Excluding macOS/containers (:52) is correct.

## Grades
1. Tool contract — PASS. Exact operator-pinned argv templates, ≤4 one-token extras from a finite list, digest revalidation without fallback (:10), busy refusal, name reservation (:8), distinguished exit/signal/timeout/interrupt/launcher-failure with no invented exit code (:11), 16 KiB tail→8 KiB/200-line sanitized cap, untrusted-output rule (:12). Validation lands on existing hooks (MCPValidate, registry collision).
2. Confinement + fail-closed — PASS with minors. ro workspace, 256 MiB private scratch, no IP sockets, no PG/gateway/ARCLET_HOME socket exposure (incl. fallbacks), pidns + cgroup.kill + populated=0 ≤2 s, cpu/mem/pids/wall caps (:26–30); missing primitive ⇒ no offer, forced calls refused, no launcher release (:48). Gaps: core dumps (m2), seccomp mechanism (m3).
3. Durability — PASS. Intent-before-spawn with unsafe replay matches ADR :104–111 and run.go:614–641; never auto-rerun is run.go:653–656 behavior; interrupted semantics, boot-scoped identities, cleanup_unverified disabling new runs (:41–42) all sound and implementable on existing engine machinery (engine.go:378–430, 1102–1111, 1397–1414; conversation.go:1250–1262).
4. Doctor — PASS with minor. Reuses doctor.go conventions incl. dependent skips; 19 lines over-granular → m4.
5. RED oracle — PASS (conditional). True behavioral RED (missing paired result + exact legacy reply; not timeout/compile/setup), strong controls: ARCLET_HOME canary, listener isolation, cap exercise, bad-control-not-a-pass, crash-after-intent then one interrupted result (:54–56). Reachable on a disposable eternus instance after A2 only.
6. Simplicity — smallest safe first slice = the S6 namespaces/cgroups boundary minus hand-rolled seccomp (deny-list or defer, m3), doctor collapsed to ~9 lines (m4), and the biggest cut: drop per-call approval machinery for prompt-free qualified runs (A1). Fixed caps with no per-template knobs are the right lazy default.
User-intent (approval policy) — MISMATCH: slice 1 as written prompts on every call, deferring exactly the behavior the 2026-11-25 policy grants. See M1/A1.

## Findings
Blockers: none.
Majors:
- M1 (user-intent) test-runner-sandbox-design.md:34–35 — per-call one-shot approval contradicts the governing policy for fully-qualified runs, and the pins the design leans on do not require it: parity-map:40 says "exact-command one-time approval" (naturally once per template), write-default-design.md:20 pins review for ARBITRARY commands (the design admits none), and backlog.md:12 records the newer user policy. A fully-qualified run changes nothing persistent (ro workspace, scratch-only writes, no egress, capped, proven cleanup), so it is not irreversible — prompting is policy debt, not safety.
Minors:
- m1 :16,:24,:52 — operator prerequisites unnamed: `apt install bubblewrap` + Ubuntu's bwrap AppArmor userns profile (invocation must fit the shipped restrict profile; the doctor probe is the arbiter), and the delegated private cgroup v2 parent (gateway outside job leaves) has no provisioning recipe. Without both, RED cannot start on eternus.
- m2 :23,:29 — core_pattern is not namespaced; a deliberately crashing test can spill a core to a host handler (e.g. apport). One setrlimit(RLIMIT_CORE=0) in the launcher closes it; not a budget rlimit, so it does not contradict :23.
- m3 :29,:47,:60 — seccomp + no_new_privs application mechanism unstated: bwrap sets NNP but has no seccomp support, and Go os/exec has no pre-exec prctl hook, so a policy needs an extra re-exec stage the design does not describe, under a no-new-dependencies rule (:60). Either specify a short deny-list (ptrace/process_vm*/socket≠AF_UNIX/bpf/unshare-userns) applied by a pinned helper, or cut seccomp from slice 1.
- m4 :47 — 19 doctor lines over-granular; collapse to ~9 profile lines (net+ipc; privs; cgroup caps+wall) consistent with doctor.go's existing granularity.

## Amendments (mandatory — apply to the design doc, then re-pin its hash)
- A1 (from M1): slice 1 runs prompt-free when ALL hold: operator opt-in, every required doctor line OK, config-digest revalidation passes, resolved argv = pinned template + allowlisted extras exactly. Keep the typed approval/v1 op as the documented degraded/fallback path only; refuse (do not prompt) on any binding/prerequisite failure. Amend §3 and the RED step (:54) accordingly.
- A2 (from m1): name the operator provisioning (bubblewrap install + AppArmor userns profile; delegated v2 parent recipe) as RED preflight prerequisites; hold until provisioned.
- A3 (from m2): set RLIMIT_CORE=0.
- A4 (from m3+m4): seccomp deny-list-with-mechanism or defer; collapse doctor lines.

## Verdict
GO-with-amendments — no blockers; A1–A4 are mandatory amendments to the design doc before fixture freeze (maps to GO in the two-token handback enum).
REPORT docs/plans/test-runner-sandbox-design-review.md sha256 bc586be8ddb2fb990f9bebbb7b009696d2034b44425cda38db05d2fe110cb042 VERDICT GO-with-amendments

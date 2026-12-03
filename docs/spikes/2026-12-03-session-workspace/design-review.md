# Arclet W1-C — review of `docs/plans/session-workspace-design.md`

> STATUS: complete — read-only review of the design at `663c662` against code at `968ff39`.
> Findings: 0 Blocker, 3 Major, 7 Minor. Verdict at the end.

Subject: `/home/rpw/work/arclet-ws-design/docs/plans/session-workspace-design.md`
(design/session-workspace, head `663c662`, sha256 `5d6f50de…3b75c6b` — both confirmed).
Code baseline: `968ff39`. Every `path:line` below is read from `git show 968ff39:<path>`.
Review is read-only: repo untouched, no builds/tests run.

## 0. User intent — restated and graded

Each T3 thread must work in the directory T3 already sends as ACP `cwd`, instead of the
one global `ARCLET_WORKSPACE`, without letting a session ever touch a root it was not
pinned to.

**Does slice 1 deliver that once `ARCLET_WORKSPACE_ROOTS` is set?** Almost. The binding,
policy and replay design do deliver it; two things still block the stated "out of the box":
the offline undo command refuses to run without `ARCLET_WORKSPACE` (R1), and the
per-session writer lifetime is left unstated at the exact point where a caching mistake
would reintroduce the retarget hazard (R2). Both are text changes, not redesigns.

## 1. Correctness — citation spot-check

25 citation groups (≈40 individual references) checked against `968ff39`. 24 hold; 1 range is off.

| Cited | Claim | Result |
| --- | --- | --- |
| `acp.go:673–703` | `session/new` needs an absolute `cwd`, then discards it | VERIFIED — `filepath.IsAbs(req.Cwd)` at :679; `acpSession{created, loading, editorOffered}` at :697 carries no cwd |
| `acp.go:706–781` | `session/load` checks absolute `cwd`, replays history by ID | VERIFIED — :714; slot :738–740; paging :761–781; 404→`-32002` :777–779 |
| `acp.go:899–945` | `session/list` echoes the requested cwd as display only | VERIFIED — comment + `cwd` echo :905–910, :933 |
| `main.go:979–1013` | durable session is created at the first prompt | VERIFIED — `e.CreateSession` :998, then `Submit*WithCandidate` :1010–1012 |
| `main.go:553–564` | one startup `ARCLET_WORKSPACE`, else no tools at all | VERIFIED — `if ws != ""` :557 gates `configureWorkspace` :558 |
| `cmd/arclet/workspace_undo.go:17–57` | policy/env + `configureWorkspace` builds read set and writer | VERIFIED — :17–28, :30–58; `e.Workspace`/`e.Tools` set :46–47 |
| `cmd/arclet/workspace_undo.go:60–105` | offline undo opens the configured default root first | VERIFIED — WRITE=0 veto :64–66, root required :72–78, home lock :84, `configureWorkspace(…, root, true)` :100 |
| `internal/tools/tools.go:43–134` | resolve+open, home/socket disjointness, scope composition | VERIFIED — :45–55, :70, :78–85, :91–96, re-stat :97–100 |
| `internal/engine/workspace_write.go:31–89` | writer registration, `.git` reject, single instance | VERIFIED — :42–48, :61–66, "already registered" :70–75 |
| `internal/workspace/write.go:118–134` | plan carries `scope`, `parent_dev_ino`, `authority` | VERIFIED — :118–130; `Bind` :132–134 |
| `internal/engine/conversation.go:188–226` | "`toolDecls` walks the shared registry" | **DRIFT** — :188–195 is `turnState`; `toolDecls` is :205–234. Cite :205–234 |
| `conversation.go:1235–1252` | saved offer digest is what the child gets | VERIFIED — `matchesToolOffer(st.Offered[name], live)` :1237, `Authority: authority` :1248 |
| `run.go:510–533` | digests already hash `Tool.Scope` | VERIFIED — `Scope` :513, `declarationDigest` :531–533 |
| `run.go:648–768` | turn child offer checked; direct replay only versions | VERIFIED — :662, checkpoint offer :685–686, non-MCP intent read of only `tool_version,replay` :707, replay gate :741–745, non-turn bypass :746–750 |
| `workspace_write.go:264–338` | fence: lease, admitted waiting root, child, offer/approval | VERIFIED — :273–282, :293–304, :305–311, :312–338 |
| `internal/engine/workspace_undo.go:126–176` | journal commits scope+relative path before staging | VERIFIED — `workspaceFence` :130, sync commit :144, intent :165, undo row without absolute root :168–170 |
| `0014_workspace_undo.sql:8–40` | journal has no absolute root locator | VERIFIED — columns :9–39, only `root_scope`/`path` |
| `workspace_undo.go:288–411` | undo checks scope, order, target, post-image | VERIFIED — `u.scope != w.scope` :309, supersession :317–319, overlap :323–328, restore :340–411 |
| `internal/engine/workspace_undo.go:25–54` | overlap guards are scope-keyed | VERIFIED — :33–38 (`plan.scope`+`plan.path`), :47–53 (`root_scope`) |
| `workspace_undo.go:464–505` / `562–589` | card scope/location/diff resolve against one writer | VERIFIED — :488–504; `u.scope != w.scope` :585 |
| `run_tests.go:27–30` / `internal run_tests.go:29–84` | templates bound to startup root+digest+profile | VERIFIED — env :29; `SameFile(binding.Root,…)` :47, scope digest :50, `Scope` :60, authority :80–85 |
| `session_children.go:217–255` / `0017:1–20` | child created+configured+first turn in one tx | VERIFIED — :222–255; trigger precedent :5–20 |
| `migrate.go:20–60`, `97–116`, `139–162` | migration list ends at `session_children`; catalog pin; ahead-of-binary reject | VERIFIED — list :20, catalog :36, reject :107–109, `verifyCurrentCatalog` :139–148 |
| `engine.go:234–255`, `265–322`, `374–399` | session/admission seams | VERIFIED — :234–256; admission lock **only** for `turn`/`memory` :306–312; dedupe :394–400 |
| `files.go:56–127`, `250–269` | writer parent/mount/key checks; per-root-dir flock | VERIFIED — :62–77, :79–118, :121–128; `Lock` :250–261 |

Two facts the doc relies on but does not state, both true and both load-bearing:

- **ACP prompts cannot reach a session that was never created/loaded** — `reserveTurn`
  returns `unknown ACP session` (`acp.go:2241–2244`). So the `session/load` pin check is a
  *complete* gate for ACP ingress, not one of two.
- **The gateway holds the home lock for its lifetime** (`main.go:820–824`), so
  `arclet workspace undo` is always offline relative to a live gateway. That makes the
  design's install-wide lock purely intra-process (see O2).

## 2. Safety

Walked each hazard the brief names. **No blocker found: I could not construct a path where
a pinned session acts on a root it was not pinned to.** What follows is why, plus the one
place the model is weaker than the prose implies.

- **cwd spoofing** — the gateway resolves `cwd` itself, from operator env, under the
  canonicalisation and identity checks already in `tools.ReadOnly` (`tools.go:45–100`).
  The ACP process only *proposes*; it cannot pass a root. The tool argument surface stays
  relative-only via `filepath.IsLocal` (`tools.go:152–155`), so a wrong-root effect cannot
  be dialled in through arguments either. OK.
- **symlink / alias** — `EvalSymlinks` → `OpenRoot` → `Stat(".")` → re-`Stat(dir)` with
  `os.SameFile` (`tools.go:48–100`) is the right pattern and the design requires the same
  discipline per session ("verify the handle matches the canonical pathname"). Accepting a
  symlink alias *to the pinned inode* on load is sound.
- **rebinding on load** — enforcement is the trigger (F3) plus the load-time
  path+dev/ino+scope comparison. Because `prompt` cannot precede `new`/`load`
  (`acp.go:2241`), and `cwd` never enters the prompt body, there is no third ingress.
  A legacy NULL session loading with some other project's cwd and *not* adopting it is
  the correct fail-closed choice.
- **replay under another root** — for turn children this is *already* enforced today:
  the child's durable `input.Authority` is compared with the live
  `declarationDigest` that includes `Scope` (`run.go:662, 685–686, 743`), so a changed
  root yields `interrupted`, not a second effect. The design's `intent.workspace_scope`
  adds a second, independent pin for the *direct* (non-turn) case — see S2 for why that
  case may not exist.
- **undo against the wrong root** — §5 is correct in shape: journal `root_path`, verify
  the opened directory's computed scope == recorded `root_scope`, verify the session's
  binding, refuse on any mismatch, and only then enter the writer. The legacy
  "`ARCLET_WORKSPACE` is a candidate locator" rule is the right narrowing (scope match
  does the work, the path is only a hint).
- **child sessions** — copy in `submitChild`'s existing tx (`session_children.go:222–255`)
  is the only placement with no window; "invalid pin or DB read error fails closed, never
  the default" is the correct direction.
- **nested roots** — the hazard is real and correctly diagnosed: the overlap guard is
  keyed on `(plan.scope, plan.path)` (`workspace_undo.go:33–38`) and the flock is on the
  root directory inode (`files.go:250–261`), so an ancestor root and a descendant root
  share neither key nor lock. §5's install-wide lock + physical `(dev,ino)`+basename
  extension is a sound fix.

The one place the model is thinner than the prose: "recheck **current** policy at use"
cannot mean a live policy change. `ARCLET_WORKSPACE_ROOTS` is process env read once
(`main.go:553`), so revocation is a restart event. At-use checks are identity/mount
re-verification only (F4).

## 3. Simplicity

**Grade: good, with two real over-builds and one under-build.** 73 lines for a change that
touches ~12 files is proportionate; §6's file list matches the code seam-by-seam, and the
doc repeatedly picks the fail-closed branch over the convenient one. The over-builds are
the private file lock (O2) and `intent.workspace_scope` (F9). The under-build is the writer
registry (F2) — the one paragraph an implementer most needs and the doc does not have.

### (a) Install-wide lock + cross-scope overlap checks vs. refusing nested allowlist roots

**Not equivalent as the brief words it.** A session root is the *cwd*, not the allowlist
entry (`§2`: "Pin the canonical `cwd` itself, not the allowlist ancestor"). So two sessions
can pin `r/a` and `r/a/b` while the allowlist holds only `r`; the allowlist is already
"nested" in the harmless sense, and refusing nested *entries* would not prevent the actual
hazard.

It becomes equivalent — and it deletes §5's cross-scope machinery — if you change selection
from containment to **equality**: a `cwd` is eligible only when it *is* an allowlist entry,
and entries must be pairwise non-nested at startup (a cheap O(n²) `SameFile`-ancestry check
over already-resolved anchors). Pinned roots are then pairwise non-nested by construction,
`workspaceWriteOverlap`'s scope key and the per-root-dir flock become sufficient, and the
install-wide lock, the `(parent dev,ino)`+basename SQL extension, the supersession
extension and `TestWorkspaceNestedRootsShareWriteFence` all disappear.

Cost: operators must list every project directory rather than a parent, and a new project
under a parent needs an entry plus a restart. That is a real operational regression, and it
deviates from the brief's "inside an allowed root". So: **recommended as O1, needs
brief-owner sign-off, not a review blocker.** If containment stays, keep §5 as written —
with the lock, the extension is ~2 SQL predicates and one test, which is proportionate.

### (b) New create-only gateway route vs. binding on first prompt admission

**The route is justified; the alternative cannot satisfy the design's own load rule.**
`prompt` carries no `cwd` (`acp.go:948–983`) and the wire bodies are frozen, so
"bind on first prompt" needs a new header or body field — i.e. it is also a protocol
change, on the *untrusted* ingress instead of a new private route. And a session that is
created and loaded but never prompted would have no pin, so `session/load` could not refuse
B's cwd for it, which is one of the ten tests. Keep both routes: `/workspace` creates,
`/workspace/check` verifies, and the split keeps "missing ID → resource-not-found"
(`acp.go:777–779`) distinct from "wrong root → refusal", which §3 correctly requires.

### (c) `intent.workspace_scope` for reads

**Redundant for the only ingress that exists; cut it (F9).** Every read intent in the tree
belongs to a turn child: the only `Spawn(…, "tool", …)` sites are turn children
(`conversation.go:1210`, `:1232`, `:1247`), and `runTool`'s non-turn branch
(`run.go:662, 746–750`) has no in-tree submitter. For turn children the durable
`input.Authority` is already compared against the live `declarationDigest`, which hashes
`Scope` (`run.go:662, 743` + `:531–533`), so "an intent recorded under root A replays under
B" is already impossible — with or without the column. The brief's authority requirement
("the tool Scope digest must include the session root") is met by `Tool.Scope` alone.

The column is one nullable migration item plus a comparison, and it only pays off if a
direct (non-turn) workspace read is added later — at which point it is a migration, not a
constraint on this one. Cutting it also removes the "unscoped legacy read intent is not
replayable" special case, because legacy turn children are covered by the same authority
check. If the owner keeps it for defence-in-depth, then §3 must be amended to name the
entry point it protects (F6) — otherwise it is a column with no writer.

### Findings

**F1 — Major, VERIFIED. Offline undo still requires `ARCLET_WORKSPACE`, so a
ROOTS-only install cannot undo its own writes.** `cmd/arclet/workspace_undo.go:72–78`
returns `workspace undo requires ARCLET_WORKSPACE`; `:100` then calls
`configureWorkspace(e, home, root, true)`, without which
`UndoWorkspaceWrite` refuses at `:290–295` (`w == nil || !w.enabled()`). §2 says
"explicit `1` without either root source is a configuration error", i.e. ROOTS-only is a
valid configuration; §5 says undo opens "only the journal's canonical root". The command's
gate contradicts both, and it is exactly the slice-1 user story (T3 thread writes in its
own repo, operator wants to undo). Amendment R1.

**F2 — Major, VERIFIED. The per-session writer registry and lifetime are never stated;
this is where a plausible implementation reintroduces retargeting.** Today there is exactly
one writer (`e.writes`, `workspace_write.go:33–97`), guarded against a second registration
(`:70–75`), and four call sites compare `w.scope` against the plan/journal
(`workspace_write.go:314`, `:396`; `workspace_undo.go:309`; `:585`). §4 says "derive the
writer … from the same verified binding" and "close handles per declaration lookup or
operation/attempt", which *implies* open-per-use, but never says: where the session→writer
map lives, how long a writer (and its flock fd) lives, who closes it, or that the
single-instance guard goes away. An implementer who instead caches writers per session —
the obvious optimisation — keeps a pinned fd and a `w.mount` from creation time and
reintroduces exactly the stale-handle behaviour §4 forbids elsewhere. Amendment R2.

Related wording: "Keep an immutable built-in declaration catalog" reads as "`Tool` is
immutable", but `Tool.Scope` and the read closures must be per session
(`tools.go:101–117`). Only the *definition* (version/description/schema) is immutable.

**F3 — Major, VERIFIED. "at storage level" is not achievable with a `CHECK` and is not
named.** §3 requires "insert or NULL→binding only at storage level, including no
clear-to-NULL". A `CHECK` cannot see `OLD`; the repo's precedent for exactly this is a
`BEFORE UPDATE` trigger (`0017_session_children.sql:5–20`, `session parent is immutable`).
Name the trigger, or an implementer tries a `CHECK` and ships something that only *looks*
immutable. Amendment R3.

**F4 — Minor, VERIFIED. "current policy" cannot change at runtime.** The roots list is
process env read once (`main.go:553`); revocation only takes effect on restart. §2's
"revoked policy" (load row) and §4's "rerun current policy/disjointness" should say
"as resolved at gateway start" so at-use checks are understood as identity/mount
re-verification, not re-policy. Without this, the test plan's "revoked allowlist" row is
untestable in-process. Amendment R4.

**F5 — Minor, VERIFIED. Citation drift:** `conversation.go:188–226` is `turnState`
(`:188–195`) plus the head of `toolDecls`; `toolDecls` is `:205–234`. Cite `:205–234`.

**F6 — Minor, VERIFIED. "trusted direct workspace read" has no in-tree producer.** §3 makes
it a binding-initialisation path and §4 makes it the reason for `intent.workspace_scope`,
but no in-tree caller submits a non-turn workspace task (see (c)). Separately, only
`turn`/`memory` admissions take `lockSessionAdmission` (`engine.go:306–312`), so if such a
path is ever added it must be added to that branch or the "converge" guarantee in
`TestSessionWorkspaceMigrationAndCLIDefault` becomes unsound. Name the entry point or drop
the branch (R5, and see O3).

**F7 — Minor, VERIFIED. The disabled-status `_meta` is promised without a key.** §2 says
"return a safe workspace-disabled status in ACP `_meta`". `session/new` already writes
`acpLoadMetaKey` into `Result.Meta` (`acp.go:699–702`), so a second key is compatible — but
T3 cannot render what is not specified, and an unspecified key invites "just put the path
in it", which §2's own last clause forbids. Amendment R6.

**F8 — Minor, VERIFIED. The physical-parent overlap key must handle both persisted plan
layouts and the array encoding.** Automatic rows store the bare plan
(`workspace_undo.go:165`), approval rows store `{plan,wait_id,bind}`
(`workspace_write.go:400`), and `parent_dev_ino` is a JSON array
(`write.go:125`). §5 says "(either persisted plan layout)" — good — but the SQL should be
specified as `(args#>>'{plan,parent_dev_ino,0}')` / `'{parent_dev_ino,0}'` (and `,1`),
otherwise `#>>` on the array yields `{dev,ino}` text and the index/parity story is unclear.

**F9 — Minor, VERIFIED. `intent.workspace_scope` is redundant for the reads that exist**
(see (c)). Cut it, or justify it with a named ingress.

**F10 — Minor, VERIFIED. `session_search` remains install-wide and is not mentioned.**
`BindHistorySearch(filepath.Dir(path))` (`main.go:861`) gives every session search over all
transcripts, including other projects'. That is pre-existing and §6 explicitly excludes
"multi-tenant session/history ACLs", so it is not a hole — but a session pinned to project
A can still read project B's *conversation*, and a reviewer of this design will ask. One
sentence in §2 stating the exclusion closes it.

## 4. Test plan

**Grade: strong RED-first set — the ten tests are behavioural, each has a named primary
assertion, and the doc explicitly forbids counting a route miss, a missing column, a
timeout or a fixture error as RED.** That last clause is what makes the plan trustworthy;
most RED-first plans in this shape quietly pass on compile errors. Reusable fixtures are
real: `acp_load_test.go:16–53` (fake gateway + replay assertions) and
`workspace_write_recovery_test.go:32–86` (`intent_ack`/`renamed`/`staged` failpoints via
the `observe` hook). Note that the `observe` hook is threaded through
`RegisterWorkspaceWrites` (`workspace_write_recovery_test.go:26`), so R2's per-session
writers must keep an observe path or that harness stops injecting.

Each test is RED for the right reason *if* the fixtures are pinned:

- Row 1 (`IsolatesTwoProjects`) is only RED for "returns the default marker twice" if
  `ARCLET_WORKSPACE` is a *third* directory that contains `same.txt` with a known default
  marker. If it is unset, baseline behaviour is "no tools registered" (`main.go:557`) and
  the failure is a different bug than the one the test names. Amendment R7.
- Row 2 (`DeniedDoesNotFallBack`) asserts zero dispatches, which today is false because the
  read *is* dispatched and fails inside `stat` (`tools.go:152–165`) — correct RED. But it
  bundles "malformed operator list refuses startup", which is a process-start fixture, not
  a session fixture; split it so a RED is unambiguous (O4).
- Row 5 (`WriteReplayKeepsOriginalRoot`) depends on `w.scope != plan.Scope`
  (`workspace_write.go:396`) being reached *after* the writer is resolved per session —
  i.e. it is a test of R2. Sequence R2 first, or this test will go RED for the wrong reason.

**Missing cases** (each is a real invariant with no test):

1. **Binding immutability at the storage level** — direct `UPDATE session SET
   workspace_binding = <other path>|NULL` must be rejected by the DB, and an unknown
   shape must fail. Without this, WS-2's central invariant is only tested through the app
   that is supposed to be prevented from doing it. (R3)
2. **`.git` component refusal** (§2 names it, no test): `cwd = <root>/.git`,
   `<root>/.GIT`, and a `.git` reached through a symlink must all be denied.
3. **Error-text hygiene** (§2's last clause): no workspace refusal may contain an absolute
   path, `ARCLET_HOME`, or a socket path. One table-driven assertion over the refusal
   strings.
4. **`session/list` still echoes cwd** after binding — cheap regression guard that the
   "display-only" decision did not quietly become an authority.
5. **Sibling roots concurrently** — two different allowlist roots writing at once. Not
   needed for safety (no shared key), but it is the only check that the new install-wide
   lock did not accidentally become per-root.

## 5. Verdict

**Verdict: GO-WITH-AMENDMENTS**

The isolation model is sound — I could not construct a way for a pinned session to act on a
root it was not pinned to, the citations are accurate (24/25), and the doc anticipates the
hard seams (`approvalInstall` has no session parameter today; MCP can grab `read_file` when
`e.Tools` is empty because `CheckMCPTools` only guards write names, `run.go:543`; both are
called out correctly). What blocks a clean GO is that three load-bearing mechanisms are
left to the implementer's imagination: the undo CLI's root source (R1), the per-session
writer's lifetime (R2), and "storage level" immutability (R3). All are text changes.

### Required amendments

1. **R1 — undo takes its root from the journal, not from `ARCLET_WORKSPACE`.** In §5, add:
   "`arclet workspace undo` resolves the operation root from `workspace_undo.root_path`;
   `ARCLET_WORKSPACE` is only the legacy-NULL candidate locator. The command requires
   `ARCLET_WORKSPACE` or `ARCLET_WORKSPACE_ROOTS` to be configured, and writes must not be
   disabled." (Today: `cmd/arclet/workspace_undo.go:72–78` refuses and `:100` registers the
   default root, which `internal/engine/workspace_undo.go:290–295` requires.)
2. **R2 — add a §4 sub-bullet "Registration and lifetime".** State: a session-keyed writer
   registry (`e.writers[session]`); writers opened per operation/attempt from the verified
   binding, with the flock taken on the opened root fd and `mount`/`dev` from that open;
   closed before settlement; the `observe` hook passed per writer (the recovery harness
   depends on it, `workspace_write_recovery_test.go:26`); and that
   `RegisterWorkspaceWrites`' "workspace write tools already registered" guard
   (`workspace_write.go:70–75`) no longer applies once roots are per session. Replace
   "Keep an immutable built-in declaration catalog" with "keep an immutable built-in
   *definition* catalog (version, description, schema); `Scope` and read closures are
   resolved per session".
3. **R3 — name the storage mechanism and its test.** In §3, replace "at storage level" with
   "a `BEFORE UPDATE OF workspace_binding` trigger, mirroring
   `0017_session_children.sql:5–20`, that raises when the value changes from its inserted
   value (including to NULL)", and add `TestSessionWorkspaceBindingIsImmutable` to §6:
   direct `UPDATE` to another path or to NULL is rejected by the database, and an unknown
   `mode`/shape fails the row check.
4. **R4 — make the policy's lifetime explicit.** In §2, "revoked policy" → "a root absent
   from the operator's list as resolved at gateway start"; in §4, "rerun current
   policy/disjointness" → "re-verify identity, mount and disjointness against the
   startup-resolved policy". Add one clause: "the roots list is read once at startup; a
   change takes effect on the next gateway start."
5. **R5 — resolve the direct-read branch.** Either name the entry point that submits a
   non-turn workspace read (none exists in-tree: `Spawn(…, "tool", …)` sites are
   `conversation.go:1210/1232/1247`), and if it is intended to exist, add it to the
   `lockSessionAdmission` branch (`engine.go:306–312`); **or** delete §3's "or trusted
   direct workspace read" clause and drop `intent.workspace_scope` from §3/§4/§6. Do not
   leave a column whose only writer does not exist.
6. **R6 — specify the disabled-status `_meta`.** Name the key and shape, e.g.
   `"arclet.dev/workspace": {"mode":"disabled","reason":"policy"|"missing"}` — no path,
   no home, no socket. Or drop the promise and let chat proceed silently.
7. **R7 — pin the primary-RED fixture.** In §6 row 1, state that `ARCLET_WORKSPACE` is a
   third directory containing `same.txt` with a known default marker, so the baseline
   failure is "default marker twice" and not "no tools registered" (`main.go:557`).

### Optional amendments

1. **O1 — equality-only selection.** Require `cwd` to *equal* an allowlist entry and
   require entries pairwise non-nested (resolved-anchor `SameFile` ancestry at startup).
   This makes §5's cross-scope machinery, the install-wide lock and one test unnecessary.
   Delivers the same user intent, but needs brief-owner sign-off because it tightens
   "inside an allowed root" to "is an allowed root".
2. **O2 — use a process lock, not a private file lock.** The gateway holds the home lock for
   its lifetime (`main.go:820–824`), so no second process can write; an install-wide
   `sync.Mutex` with `TryLock` is behaviourally identical and needs no new file or lock
   ordering. Keep the file lock only if you want the guard to survive a future change to
   the home-lock lifetime.
3. **O3 — if R5 keeps the direct-read path**, add "non-turn workspace admissions take
   `lockSessionAdmission`" to §3, otherwise the converge guarantee in
   `TestSessionWorkspaceMigrationAndCLIDefault` is unproven.
4. **O4 — split the startup-refusal case** out of `TestACPSessionWorkspaceDeniedDoesNotFallBack`
   into its own tiny test, so a RED in the deny test is never a process-start failure.
5. **O5 — specify the overlap key form**: `args#>>'{plan,parent_dev_ino,0}'` (automatic
   rows) / `'{parent_dev_ino,0}'` (approval rows), plus `lower(basename)`, so the array
   text encoding is not left to chance.
6. **O6 — one sentence in §2** that `session_search` stays install-wide (`main.go:861`) and
   history ACLs are out of scope, so the cross-project transcript read is a stated decision
   rather than an oversight.

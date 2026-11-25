# A3 approval-waits design review

**Verdict: GO for TDD preparation** — scoped to the exact pinned bytes below. Four non-blocking Minor findings (R1–R4) to carry into the order/fixture briefs. No HOLD-level finding: the SR-09 closure is complete and testable on named seams, the first RED oracle is exact and reachable on unchanged bytes, and the durable/settlement contract rides mechanisms already proven in this tree.

**Status:** report-only independent design review. I did not author the design under review. No builds, gates, test execution, live probing, network, credentials, or commits were used; the only file this review created is this document.

## Sources

Checkout `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471` (verified this run). The adopted dirty working tree (modified + untracked) is the basis; all citations are working-tree line numbers. Every digest below was recomputed locally with `sha256sum` this run and compared against the brief's pins and against the design's own sources table. Read method for all inputs: hash first, then numbered-range reads over the verified bytes.

| Input | SHA-256 | Bound against |
|---|---|---|
| [approval-waits-design.md](/home/rpw/work/arclet-integration2/docs/plans/approval-waits-design.md) (under review) | `89f21d0c8e42fdfce76e26bfa8b34175a608f0a0f990ca46ee1f4d74cf673ec5` | brief pin — exact match |
| [security-review-2c1bd3e.md](/home/rpw/work/arclet-integration2/docs/plans/security-review-2c1bd3e.md) (SR-09 + A3 scope note) | `7014e9011072484ca24cadf1678d62730d142fe7ef25ca593e95e481ea732168` | brief: recompute |
| [backlog.md](/home/rpw/work/arclet-integration2/docs/plans/backlog.md) (A3 row) | `3e9391c7ea6a362cc4d608c0123ee563a4555074fe97ec651962a9b1ae0e79e5` | brief: recompute |
| [engine.go](/home/rpw/work/arclet-integration2/internal/engine/engine.go) | `dc036d4079fa36dea0f7004af28d92f4ea532730aa9201a415590227f00ea202` | brief pin — exact match |
| [main.go](/home/rpw/work/arclet-integration2/cmd/arclet/main.go) | `026869920455861f683ca9070b8876e22efe19759e429cfce3a171ab32caa605` | brief pin — exact match |
| [run.go](/home/rpw/work/arclet-integration2/internal/engine/run.go) | `55952b9e7e008f7b4077525d83b98c69d764b1f5785d4012491916686878bb8b` | brief pin — exact match |
| [acp.go](/home/rpw/work/arclet-integration2/cmd/arclet/acp.go) | `df131a82c0eb45acd3db68831e882bf4db511114dbf0d3ae21cc6e28f739e09d` | brief: recompute |
| [tui.go](/home/rpw/work/arclet-integration2/cmd/arclet/tui.go) | `2c521eb40a0e7a358092ad97df936c5eb4343c06db9392adcc1609c397a8c96e` | brief: recompute |
| [editor_ingress.go](/home/rpw/work/arclet-integration2/cmd/arclet/editor_ingress.go) | `c80a220e3a5dc78589db0395abbeef5b8665cd944d5bef5bc29f5b43b944c5e3` | brief: recompute |
| [messaging-design.md](/home/rpw/work/arclet-integration2/docs/plans/messaging-design.md) (grammar precedent) | `2157bcbf52ed9201fff7bffcf80838de0a44e63cf21c108666815f76d8640519` | brief pin — exact match |
| [messaging-design-review.md](/home/rpw/work/arclet-integration2/docs/plans/messaging-design-review.md) (verdict-shape precedent) | `72898a7f8592f11af1871624e544e93cd801ef875dd542f70c2903c7fbe23d1a` | brief: recompute |
| [conversation.go](/home/rpw/work/arclet-integration2/internal/engine/conversation.go) | `4c0a21f005c937f799faff4d3ea51c1d0dce56cb35761fe6c08ac856bd84f3fd` | design table — exact match |
| [helpers_test.go](/home/rpw/work/arclet-integration2/internal/engine/helpers_test.go) | `cf3317cb8c3fc57742ba470058e3c0f94b1e81e372e1376c46c288e63bb5b28b` | design table — exact match |
| [cancel_test.go](/home/rpw/work/arclet-integration2/internal/engine/cancel_test.go) | `654b2c0041ea156acc09fbf10d997417b046f2d1382dd66290f2fcebc4a96203` | design table — exact match |
| [engine_test.go](/home/rpw/work/arclet-integration2/internal/engine/engine_test.go) | `3747db4fa243e57948d2dc13516b3c032c60a96af4d4bd0764d60985b6b21258` | design table — exact match |
| [0001_baseline.sql](/home/rpw/work/arclet-integration2/internal/engine/migrations/0001_baseline.sql) | `01de10ea9bb9c6ea4e3518b87d58b0fcdea06d36f6d3472fd535809da7ee5035` | design table — exact match |
| [tools.go](/home/rpw/work/arclet-integration2/internal/tools/tools.go) | `9caf26a144e42d59de8f56601a0d3f37707f886e85f11a2479b1b96b111d17fe` | design table — exact match |
| [ADR 0001](/home/rpw/work/arclet-integration2/docs/adr/0001-arclet-core.md) | `e2431c2327f95566113f702e0cf4389ad44f963f17d0e901378e0209227381fc` | design table — exact match |
| [ADR 0002](/home/rpw/work/arclet-integration2/docs/adr/0002-b3-editor-result-stop.md) | `22e293af2cefe244b22f1f9f5b92dc23e24e69fdac4993b2ff899c870aa145e5` | design table — exact match |
| [b3-editor-tool-pilot.md](/home/rpw/work/arclet-integration2/docs/plans/b3-editor-tool-pilot.md) | `2bf22a7418a0c570d9660df2ae75567c5fd79619db875b8c8698d487c7d29f4f` | design table — exact match |
| [go.mod](/home/rpw/work/arclet-integration2/go.mod) | `7530fdd7e3fe4562a0c8271179e5e3f9c26c980157b588d9aa6f558b7ba59d3f` | design table — exact match |

**Binding result: all 5 brief-supplied pins match; all 19 digests in the design's own sources table recompute exactly; the 6 recompute-only brief inputs are recorded above; no pin mismatch.** The design's own preamble claim that "the supplied engine, main and B6 design pins matched" is verified true.

## Tree delta

Entry `git --no-optional-locks status --porcelain=v1 -uall`: 442 rows — 25 modified tracked files, 1 deletion (`internal/engine/schema.sql`), 416 untracked paths — the adopted baseline carried by prior adopted slices (b3 fixtures, migrations, receipts, the messaging lane). This review added exactly one file, this document, and touched nothing else. Final comparison at handback below.

## Mechanical: seam claims vs actual bytes

Every §1–§6 source claim in the design was checked against the hash-verified bytes. All resolve on the adopted working tree; citations land on the claimed machinery.

| Design claim | Verified at | Verdict |
|---|---|---|
| `Sleep(cp, name, until)` OR semantics, zero time = no timeout; `Bound` stores a string | engine.go:169–198 | CONFIRMED |
| Explicit empty `Bound` becomes `Done` with error result, not `faulted` | engine.go:995–998 (inside the row's second citation 994–1038) | CONFIRMED |
| `finishAttempt` under `Lease.Commit` + task lock: skips non-running, closes attempt, phase=p+1, stores checkpoint/name/deadline/bind, resets crashes, clears wake result | engine.go:1005, 1015, 1036–1038, 1060, 1082–1086 | CONFIRMED |
| Early-signal mismatched-bind deletion, then matching consumption to `ready`/`signal_value`, matching row retained, no approval/expiry check | engine.go:1089–1098 | CONFIRMED |
| `Signal` locks by task ID alone; session read but unused; `sender` verbatim; receipt lookup `(task_id, wait_id, name, bind)` before phase/terminal check; equal value → `Duplicate` (sender not compared), different → `Closed`; bound/unbound or unequal hash → `Rejected`; valid sleeper → `Delivered`+`ready`; future phase → `Stored`; insert+NOTIFY one transaction; returns status and error; no `wake_at` check | engine.go:1157, 1164–1165, 1176–1188, 1191–1206, 1207–1212, 1214 | CONFIRMED |
| SR-09 historical `686–694` → now `1164–1169`; `658–664` → now `1089–1098` | engine.go:1164–1169, 1089–1098 | CONFIRMED (both remaps exact) |
| Repo Go callers of `Engine.Signal` are fixtures, not front doors | grep: only engine_test.go:168, 276, 1480; zero non-test callers | CONFIRMED |
| Signal storage table: PK `(task_id, wait_id, name, bind)`, `sender` column, bind `''` = unbound | 0001_baseline.sql:78–86 | CONFIRMED |
| `pick` takes the task lock, due sleeper → `timeout`, clears `signal_value`, before the next attempt | engine.go:871–874, 894–899, 912 | CONFIRMED |
| Row-lock winner can deliver after the deadline for generic signals (race fixture expects it both ways) | engine_test.go:268–297 (`Delivered` after wake time passed), 298–311 (`Closed`, timeout wins) | CONFIRMED |
| `ReadySessions` finds unleased/expired sessions with runnable work or due sleepers | conversation.go:81–91 | CONFIRMED |
| Gateway scans/acquires/drives on a 250 ms ticker — no NOTIFY consumer exists | main.go:641–685 (drive); grep: `LISTEN`/`WaitForNotification` only in engine_test.go:1356–1369 | CONFIRMED |
| `Acquire` reconciles only older-generation `running` attempts | engine.go:588–590 | CONFIRMED |
| `Cancel` locks lease then exact `(session, request)` root; terminal roots untouched; unfinished root/tool children `done`+cancelled; running attempts closed; projection cleanup editor-specific | engine.go:291–335 (lease 293, root 300–303, terminal 306–308, editor-keyed CTEs 311–330) | CONFIRMED |
| Worker `Lease.Commit`: lease `FOR SHARE`, runtime/generation/expiry in a second statement, then effects | engine.go:643–657 (SHARE at 645), 529–543 (`lockLease`/`leaseCurrent`) | CONFIRMED |
| B3 running-root check also matches the latest running task attempt | engine.go:431–440 (`max(attempt_no)` subquery) | CONFIRMED |
| Test hooks for lock/commit barriers exist (`afterSignalLock`, `afterPickLock`, `afterLock`) | engine.go:115–125 | CONFIRMED |
| Unexported `pick`/`finish` reachable from an in-package fixture; `finish` stores the supplied checkpoint unchanged | engine.go:856, 978, 1084–1086 | CONFIRMED |
| `chat` scans text, polls exact-turn GET until terminal, resumes pending turns at startup; `history` read-only GET; `cancel` separate exact-request POST | main.go:120–200 (startup scan 163–178, line scan 183–190, POST 190–193), 1063–1079 (`waitTurn`) | CONFIRMED |
| `/live` is one MVCC snapshot of admission/step/attempt/text; no approvals projected | main.go:960–1003 | CONFIRMED |
| TUI watches pending with `pollLive`, Ctrl-X while busy, input suppressed during submission; no permission UI | tui.go:101–157, 193–215 | CONFIRMED |
| `arclet acp` stdio bridge; connection-local session slots; one unresolved prompt per slot (`reserveTurn` refuses a second) | main.go:84–90, acp.go:73–93, 1250–1276 | CONFIRMED |
| Streams via `session/update`; `session/cancel` → gateway Cancel captured at ingress | acp.go:229–249, 732–758 | CONFIRMED |
| `session/load` reads history by ID and retains an unresolved request; no authority conferred | acp.go:483–527 (`state.request` capture 502–513) | CONFIRMED |
| Methodless inbound frames accepted only by `matchMCPReply`; no agent-originated `session/request_permission` or permission-reply path exists anywhere | acp.go:232; grep: `request_permission`/`allow_*` zero hits in cmd/ + internal/ | CONFIRMED |
| B3's protected POST `/live` exposes a one-shot `editorCall`; ingress correlates holder token + live slot, takes a bounded result | main.go:599–621, editor_ingress.go:62–78, 332–383, 391–452 (`EditorResultLimit` bound at 426) | CONFIRMED |
| Private home/socket checks are install isolation, not session authentication (no peer-UID check anywhere) | main.go:276–301, 452–492; SR-11 agrees (security-review:23) | CONFIRMED |
| Registry is read-only; reserved editor tool is not an ordinary registration | tools.go:101–117 (read_file/list_dir/search), main.go:380–398 (`tools.ReadOnly`), run.go:324–329 (editor name refused) | CONFIRMED |
| P10 fence: `stellarc_task` row `FOR SHARE` + attempt equality + effect in one transaction; raise takes `FOR UPDATE` | ADR 0001:334–342; security-review:46–52 (P10 not implemented — design correctly treats it as specified-only) | CONFIRMED |
| go.mod:9 pins `coder/acp-go-sdk v0.20.0`; B3 pilot locates `session/request_permission` as client-handled | go.mod:9; b3-editor-tool-pilot.md:19–23 (`CLIENT_METHODS`) | CONFIRMED |
| B6 queue-only oracle precedent (expected RED, not run; engine package; exact first assertion; absence = zero not SQL error) | messaging-design.md:99 | CONFIRMED |
| Governing anchors: SR-09 row, A3 scope note, backlog A3 row, A2/B3 rows | security-review:21, :52; backlog:13, :11–12, :29 | CONFIRMED |

## SR-09 closure adequacy

**Closed, all three required elements, at the named layers.** SR-09 (security-review:21) requires: scope `Signal` by `(session_id, task_id)` from the authenticated connection (P10 attempt fence), derive `sender` server-side, and add a foreign-session rejection test. The design §2:

1. **Scope before any lookup.** "Lock the task by **both** authenticated `session_id` and requested `task_id` in the first task query. A foreign task is `NotFound`, indistinguishable from a missing one, before inspecting phase, hash, deadline, receipts or sender." This is the strictest correct form: scope precedes the receipt lookup, so an existing-receipt probe (`Duplicate`) cannot leak foreign state either — A3-F2 requires exactly that probe and forbids `Duplicate` or receipt data for A against B's live receipt.
2. **Sender derived server-side.** "Derive a bounded audit sender from authenticated principal and adapter identity; never record a wire label, client header, MCP name, display name or tool-provided identity." The front-door contract §4 additionally refuses a client-supplied `sender` field outright.
3. **Foreign-session rejection named as an acceptance order.** §2 closure order: "`TestApprovalForeignSessionRejected` (A3-F2) is required at the engine **and** composed authorization/route boundary," with publication of prompts and decision ingress gated on it passing independent review. A3-F2's content is right: overlapping request IDs across sessions (catches ID-only lookups), engine and composed parity ("same response as nonexistent target"), ACP same-stdio-connection second session and history-only load (the connection-scope negative cases, not just a bad token), plus a correctly scoped positive control so the test cannot pass on blanket refusal.
4. **P10 attempt fence carried** per SR-09's parenthetical: §2 attached tier locks `stellarc_task` first, verifies session + `current_attempt`, applies the signal in the same transaction ("Do not preflight in one transaction and call an independently committing `Signal` in another"), and A3-F3 forces both interleavings with "Require the row-lock order, not only a preflight mismatch." A3-F3 also fail-closes the path while the mapping is unavailable.

Anything less would have been HOLD-level; nothing less is present. The backlog A3 precondition ("SR-09 is a precondition to exposing approval delivery", backlog:13) is carried in §6's sequence guard.

## Contract soundness

**Durable across restart — yes, task-backed, not in-memory.** The wait lives in the task row (`phase`/`wait_signal`/`wake_at`/`wait_bind`, engine.go:1084–1086) plus the signal table; the approval descriptor materializes inside the fenced Sleep transaction's checkpoint (§3.1), and recovery reconstructs the offer from committed SQL under a fresh lease (§3.5) — no editor token, goroutine, or remembered UI state. The kill fixture already proves the generic seam (engine_test.go:1476: sleep survives kill, signal wakes, task resumes); A3-F4 correctly claims it as related evidence only and adds the gateway/adapter restart orders. A3-F4 covers both required restart points (after wait publication; after decision commit but before consumption) and the expired-unanswered restart. Consistent with verified bytes: a decision committed before the deadline leaves the task `ready`, so the post-deadline due scan cannot overwrite it (`pick`'s timeout path only fires for `state='sleeping'`, engine.go:873, 894).

**Fail-closed dispositions — yes.** Stale wait: receipt-lookup-first ordering gives `Duplicate`/`Closed` (engine.go:1176–1188, kept), phase-mismatch gives `Closed` (1191–1193). Foreign: `NotFound` before any inspection (§2). Timeout: post-lock PostgreSQL `clock_timestamp() < wake_at` closes responses even if the lock is won before `pick` runs (§3.3), which is exactly the hard-cutoff form the row-lock race requires; A3-F5 forces the picker-held-out interleaving, timeout-first, and validate-before-deadline, all with DB time and observed barriers. Double-settle: one `Delivered`, one receipt, one wake; repeat same decision `Duplicate`, opposite `Closed`, wrong bind `Rejected` (§3.4, A3-F8) — enforced by the existing signal PK `(task_id, wait_id, name, bind)` (0001_baseline.sql:85) plus the receipt-lookup-before-mutation order, i.e. reuse of a proven mechanism, not a new one. Lost COMMIT ACK: unconfirmed, never denial, never rearm; readback of the exact original wait/receipt for disposition; rollback and dropped-ACK as separate cases (A3-F8).

**Bind-hash semantics — correct and consistent with the finish deletion path.** The engine computes SHA-256 over a versioned, domain-separated encoding of the resolved operation; the bind is an equality check, not a credential; session/task/wait identity stays independently checked even for equal hashes (§3.2). Consistency with the existing early-signal path (engine.go:1089–1098): generic behavior including early mismatched-bind deletion and early matching consumption is explicitly kept for generic waits, while the reserved `approval/v1` name is excluded from early consumption and from `Stored` insertion (§3.3), with A3-F7 proving both the refusal (no stored/consumed consent) and that the generic behavior stays intact. This is a deliberate tightening, not a contradiction: an approval may only settle a committed, published wait, and §6's mixed-version guard covers old writers that could seed an early reserved row. Hashing is disclosed as not being a filesystem fence ("a local resource identity check remains necessary at use").

**Exactly-once settlement — correctly defined and enforced.** "One durable decision and wake per wait, not one UI delivery, not one execution of phase code, and not one external effect" (§3). Insert + transition in one transaction (§3.4) makes crash windows atomic by construction; "Only an acknowledged commit is `Delivered`" preserves the engine's receipt discipline.

**Cancel vs approval — handled at the correct layer.** The winning Cancel's own transaction invalidates unconsumed/not-yet-used approval data (§3.5) — the durable Cancel transaction (engine.go:291–335), not a UI dismissal — and A3-F6 proves cancel-first, approve-first-with-held-continuation (inert after Cancel commits, no reopening on resume or repeat), terminal-first control, the child path as well as the root wait, and preservation of B3's projection cleanup and original inbox/outbox. The approval ingress takes lease → root → child, matching the proven lease-first order; no new cycle is introduced against worker finish or Cancel (approval target = the root or its exact direct child, §2).

## Fixture fidelity

**First slice is B6-pattern, approval-only, engine-package.** A3-F1 mirrors messaging-design.md:99 point for point: staged in `internal/engine/approval_wait_test.go` in a disposable copy; existing PostgreSQL helpers (`newDB`, engine fixture helpers — helpers_test.go:18–50, 74–92); real `CreateSession`/`SubmitTurn` (conversation.go:149–172), `Acquire`, unexported `pick`/`finish` (engine.go:856, 978); no mock finish, HTTP registration, UI loop, tool, model provider, front-door dispatch, or `Signal` call in slice one. Only an inert, uniquely marked draft rides the Sleep checkpoint — the published descriptor, signal and phase/state are never SQL-seeded.

**The RED oracle is exact and reachable on unchanged bytes.** Current `finish` stores the supplied checkpoint verbatim (engine.go:1084–1086), so the first behavioral assertion — one committed approval descriptor for the exact sleeping task — fails with `committed approval descriptors for sleeping task = 0, want 1` through an independent connection, with absence read as zero (catalog/plain-JSON check), not an SQL error. The non-RED modes are enumerated (missing sleep, compile error, SQL failure, fixture timeout, SKIP). GREEN requires exact descriptor lineage/bind/deadline/projection, no dispatch or signal, and a generic-Sleep control at zero descriptors; the rollback order proves phase advance, attempt closure and publication commit together or not at all.

**Acceptance orders cover the required set.** Stale (A3-F3, both wait-id directions plus P10 attempt interleavings), foreign-session (A3-F2), restart-survival (A3-F4, both restart points), timeout (A3-F5, post-lock clock check with picker held out), cancel-vs-approval (A3-F6, both orders + terminal control), wrong bind (A3-F7, missing/malformed/recomputed/changed-operation, plus pre-publication refusal), double-settle (A3-F8, both winners + rollback + dropped ACK), front-door correlation and explicit refusal (A3-F9, CLI/TUI/ACP, no-POST for every non-authorizing input). Barriers-not-sleeps is stated with the hook seam named (engine.go:115–125). Contested-row verification before and after refusal and before releasing held continuations is required, matching the cancel_test.go:68–108 commit-order pattern the design cites.

## Scope guards

All verified against the bytes:

- **No mutating-tool enablement.** Registry is read-only (tools.go:101–117); the reserved editor tool is refused at the ordinary-registry lookup (run.go:324–329); A2 owns later `write_file`/`shell` authority and B3 owns mutating editor authority (backlog:11–13, :29). "No change to editor relay custody, tool offers or dispatch, or B6; no permission inheritance across calls, sessions or tool names."
- **No new dependencies.** go.mod's require block contains only bubbletea, acp-go-sdk v0.20.0, pgx/v5, x/crypto, sqlite; the design adds none and runs on the existing task/signal storage.
- **No live network, no hosted/public listener.** Stated in §6; fixtures use disposable PostgreSQL and recording adapters only.
- **Explicit option refusal.** Only `allow_once`/`reject_once` settle (§3.3); ACP refuses `allow_always`/`reject_always`, unknown/unoffered IDs, malformed/unmatched/duplicate/late replies, and client-initiated permission RPCs; CLI refuses default, piped, and bare-Enter allow; strict bounded JSON decoding with no client-supplied `sender`/options/deadline.
- **Real-approval delivery sequenced after SR-09 closure.** §2 closure order plus §6: engine-only publication first, then scoped Signal/SR-09/F2 and the durable orders, then inert front-door fixtures; real delivery stays off until SR-09 closure and independent review. G1 (ACP wire qualification against the pinned SDK and a disposable peer) and the unavailable P10 attach authority are named fail-closed exposure gates, not fallback pretexts.
- **Report-only handback honored.** The design's closing line claims no code, build, gate, or runtime acceptance — true of the tree delta I measured.

## Findings (severity-ranked; all non-blocking)

**R1 — Minor: the approval ingress's lease-row lock mode is unnamed.** §2 (attached-tier paragraph) orders approval writes "lease row before the exact root, then the target child if present, matching Stop order" but does not name the mode. Cancel takes the lease `FOR NO KEY UPDATE` (engine.go:293); worker Commit takes `FOR SHARE` (engine.go:645). Deadlock-freedom holds for either mode given the consistent lease-first order, but the serialization point between an approval answer and a concurrent winning Cancel differs by mode, and A3-F6 races a real Cancel against a real answer; the security review's lock-order census ("Signal takes the task only", security-review-2c1bd3e.md:29) also goes stale the moment the ingress takes the lease row. **Exact fix:** one clause in §2 after "matching Stop order" — "take the lease row FOR NO KEY UPDATE (Cancel's mode), so an approval answer serializes against a concurrent winning Cancel at the lease row and not only at the root row" — plus one sentence in A3-F6 requiring the interleaving through the real Cancel and real answer paths rather than a synthetic lock stand-in.

**R2 — Minor: the trusted-connection binding is required but not shaped.** §2 requires a verified kernel peer UID (new: no peer-credential check exists today — main.go:276–301/452–492 check only `ARCLET_HOME` ownership; SR-11 defers this check to exactly this kind of work) and "an explicit authorized open binds the connection server-side to one approved session", but nothing names the wire surface that open travels on: no route, verb, or frame exists for it, and A3-F2's composed half and A3-F9 drive "the composed seam" that includes it. **Exact fix:** name the open before the composed orders are authored — e.g. one route on the existing private socket that performs the peer-UID check and binds that connection to one session server-side, refusing any second bind — or scope A3-F2's composed half and A3-F9 behind that named seam so their fixture briefs cannot be written against an unspecified surface.

**R3 — Minor: reserved-name squatting by a generic wait is fail-closed only implicitly.** A generic phase can still return `Sleep(cp, "approval/v1", …)` without materializing a descriptor; settlement then relies on §3.3's "publication" validation being read to cover a reserved name with no committed descriptor. The mixed-version guard in §6 covers old writers, not this new-code case. **Exact fix:** one explicit clause in §3.3 — "a Sleep carrying the reserved name without a committed approval descriptor is a reserved-name violation: signals for it are `Rejected`/`Closed`, never settled by decision validation" — plus one A3-F7 row forcing a generic Sleep under the reserved name (no descriptor) against a valid-looking decision, requiring refusal with zero writes.

**R4 — Minor: A3-F4's post-decision restart case does not pin its observable.** "Recover from SQL after the original deadline with one decision, no reoffer or issuing-phase replay" does not say what the fixture asserts from. After a committed decision the pending descriptor is no longer current (§3.1: reads expose only a committed, current, **unexpired** pending descriptor), so the order must be satisfied from the committed wake value, not by re-reading the offer. **Exact fix:** one sentence in A3-F4 — "the post-decision restart asserts from the committed wake value and exactly one resumed settlement on the original admission; the pending descriptor is gone and must not be re-offered" — so a fixture cannot pass by re-deriving the prompt.

## Disclosures

- The design's Sleep row cites engine.go:169–198 for the empty-`Bound` conversion, whose code lives at 995–998; the row's second citation (994–1038) covers it. Split citation, no correction needed.
- The design's sources table does not include messaging-design-review.md; my brief supplied it as the verdict-shape precedent, bound above.
- `internal/engine/engine_test.go:1476` lands on the "approval wait is still waiting" kill case (the generic seam the design names), inside the kill/restart table.

## Unmeasured / assumed — named, not closed

- **G1** (design §4): the `session/request_permission` envelope, writer/read correlation, SDK cancellation behavior, and peer rendering are unverified against the pinned SDK/client; ACP approval stays off if strict matching cannot be established. Correctly not claimed closed here.
- **P10 attach** mapping/fence does not exist yet (security-review:46–52); the attached tier stays off without it, and the new-attach-fresh-read semantics are contract, not evidence.
- The 5-minute deadline is disclosed as proposed and unmeasured; the one-outstanding-permission-RPC limit and one-pending-offer-per-watched-turn are `ponytail:`-marked ceilings with stated upgrade paths.
- Trusted-tier boundary is stated honestly: same-UID processes with full install access are within the tier, not mutually isolated principals (matches the security review's D5 threat model).

## Unrun acceptance checks — not run

A3-F1 through A3-F9 and the first RED slice are design-level. None has been executed by this review; per the design's own sequencing they require the owner's fixture authoring, pinned receipts, and authorized disposable execution before any PASS/SKIP exists. This review ran no gate.

## Verdict

**GO for TDD preparation**, scoped to design SHA-256 `89f21d0c8e42fdfce76e26bfa8b34175a608f0a0f990ca46ee1f4d74cf673ec5` on the adopted baseline pinned in Sources. The first slice (engine-package publication RED/GREEN) can proceed as specified; findings R1–R4 are fixture-brief amendments to apply when authoring the order fixtures, not defects in the reviewed bytes and not blockers for the RED slice. SR-09 closure is complete in the design and must pass A3-F2 at both boundaries before any real prompt or decision ingress is published.

Handback: [docs/plans/approval-waits-design-review.md](/home/rpw/work/arclet-integration2/docs/plans/approval-waits-design-review.md) — SHA-256 recorded in the handback reply.

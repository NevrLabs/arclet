> STATUS: complete — independent, read-only design review. Nothing in the subject was built or run; no file in the repo was modified.

# Design review — G12 model-visible schedules (`docs/plans/schedule-tool-design.md`)

Subject: `docs/plans/schedule-tool-design.md` on `design/schedule-tool` @ `6813b34`
(91 lines, sha256 `134e6df7…54dbec` — matches the brief). §§1–9 cited `ff49ff9`; §10
(A1–A6) is binding over them. Citations below were checked against **both** `ff49ff9`
(the worktree bytes) and `c82c6e1` (`origin/main`, v0.18.0).

Read for this review: `internal/engine/tool_policy.go`, `approval_mode.go`, `schedule.go`,
`run.go`, `conversation.go`, `engine.go`, `shell.go`, `session_workspace.go`,
`workspace_write.go`, `reviewtext`, `internal/tools/fetch.go`,
`cmd/arclet/{main,acp,schedule,fetch}.go`, `migrations/0002,0019`.

---

## 0. Verdict in one line

The core is right — one evaluator, one scheduler, one approval door, no migration, and
`allow_once` is genuinely one-shot. It is not yet implementable as written: three claims
in the doc are false against the bytes (the "exact rule" posture, "the fired turn waits
behind a human prompt", and "the ACP card can approve this"), one guard is missing
(recursion), and the cap/idempotency interaction has a real boundary bug.

---

## 1. Authority and safety

### 1.1 Can a model create a schedule without a human approving it? — **yes, in two states**

`toolDecision` (`internal/engine/tool_policy.go:95–114`) is the only decision function:

- default for a managed local tool is `approved` (`:100–103`) — hence `AlwaysAsk`;
- exact rule wins immediately (`:106–108`);
- a wildcard records the **longest** prefix match (`:109–111`) and is returned at `:113`.

So with `AlwaysAsk` implemented as "default → `ToolAsk`" (`:100`), an existing
`*`→`approved` or `s*`→`approved` rule still returns `approved` and the create runs
**unprompted in every mode**. §3 (`:31`) states this explicitly; §1 (`:9`) and §2's
review column (`:15`) say "unless an exact session rule". **The document contradicts
itself and the permissive reading is the one the code takes by default.**

**Finding F1 — Major, VERIFIED.** Is that unacceptable? **No — keep wildcards, fix the
wording.** Any wildcard broad enough to match `schedule_create` already matches `shell`:
`managedToolPolicy("shell")` is true, the shell default is `ask` (`:101`), and the same
rule loop then returns `approved` — i.e. a session whose rule approves `s*`/`*` already
runs unsandboxed shell without review, which strictly dominates planting a schedule. The
only narrow prefixes that match the new names (`sc*`, `sch*`) match nothing that existed
before, so no pre-existing rule can be both plausible and minimal. Making `AlwaysAsk`
ignore wildcards would therefore be theatre with a cost: `schedule_create` would be the
single tool a blanket rule cannot approve, which is a worse inconsistency than the one it
fixes. Recommended exact text is amendment **R1**; the exact-only variant is **O1** for
the owner if he disagrees.

`denied` handling is fine either way: a denied rule leaves the tool undeclared
(`conversation.go:220–228`) and a forced call settles `tool not offered`.

### 1.2 Is `allow_once` truly scoped to one call? — **yes, VERIFIED**

- Only two options exist on the wire (`cmd/arclet/acp.go:1790–1795`), the decision
  endpoint accepts only those two (`cmd/arclet/main.go:1331–1334`), and there is no
  `allow_always` anywhere in the tree.
- Approval writes **no** rule; rules change only via `SetSessionToolRule`
  (`tool_policy.go:29–52`) from the CLI and the private route, never a model.
- Settlement demands the exact tuple — task, phase, wait id, wait signal, bind, and a
  committed `signal` receipt (`tool_policy.go:199–235`).

It authorises one attempt of one child. It does not survive as a rule, and it cannot
authorise a future fire: a fired turn is a new task with a new offer.

### 1.3 What a fired turn can actually do unattended — **§3 understates it**

`fireSchedule` submits an ordinary `turn` with `report=false`
(`schedule.go:403–407`). Per the same `toolDecision`, with **no** rules:

| tool class | `accept-edits` | `ask` |
|---|---|---|
| `write_file` / `edit_file` (`workspace.IsWrite`, `write.go:29`) | **approved → applied to the workspace, no review** (`tool_policy.go:101`) | parks → 5 min → `approval_expired` |
| `shell` | parks (`:101`, `name == shellName`) | parks |
| `web_fetch` (opt-in `ARCLET_WEB_FETCH=1`, `cmd/arclet/fetch.go:19–30`) | **approved — unattended HTTPS GET egress** | **approved too** (not a write) |
| MCP `Replay:"safe"` | **approved** | **approved too** |
| MCP `Replay:"unsafe"` | parks | parks |
| `read_file` / `list_dir` / `search` | approved | approved |
| `schedule_create` / `schedule_cancel` | parks (after `AlwaysAsk`) | parks |

**Finding F10 — Minor, VERIFIED (factual gap, but it is the section that justifies A1).**
§3 (`:34`) enumerates admission-time freezing but never lists the effect classes above.
Two consequences the owner should see written down:

1. Yes, a schedule **is** a way to launder unattended *write* authority in
   `accept-edits`: one reviewed 512-byte prompt buys an unattended file write per hour,
   forever, with no human in the loop. That is the accepted cost of A1.
2. **"Run fired turns in `ask` mode" does not fix it.** `ask` only moves *writes* to
   review; `web_fetch` and safe MCP tools are approved in both modes, so egress survives
   untouched, while a legitimate "update the changelog" schedule becomes a guaranteed
   5-minute stall ending in `approval_expired`. **Do not adopt it.** The only lever that
   actually stops unattended effect is "a fired turn refuses a call that would park,
   instead of parking it" — see **O2**, which the owner should decide explicitly rather
   than inherit from A1 by accident.

Recommendation for the doc: keep A1, write the table above into §3 verbatim, and pin row
1 and row 3 with tests (**R6**). That converts an unexamined consequence into a decision.

### 1.4 Recursion (A5) — the guard is missing and A5's premise is wrong

A5 (`:90`) says no guard is needed because "with no client, an `ask` expires to
`approval_expired`". That holds only in the **no-rule** case. Under an exact `approved`
rule (or `*`, per F1) a **fired turn creates unprompted**, and the cap of 10 bounds
*concurrency*, not a *chain*: a one-shot disables itself on fire (`schedule.go:412–415`),
freeing its slot, and the turn it just ran creates the next one. Minimum spacing is 61 s
(`:21`), so the result is an unattended, self-propagating turn every minute, each with the
session's full context and budget — a cost/DoS amplifier that outlives the conversation
(a schedule has no session close, `:48`).

**Finding F3 — Major, VERIFIED.** Recurring *cron* cannot be used for propagation (one
minute value, `:21`), but the `at` path can. Fix in **R3**: refuse `schedule_create` in a
turn whose admitting submission carries the `sched-` prefix. That is one query, closes the
chain completely, and costs nothing legitimate — an unattended turn approving *more*
unattended turns is never the intent.

---

## 2. Does `AlwaysAsk` land in the one evaluator?

**Yes — VERIFIED, and the placement is right, but it is two clauses, not one.**

All four readers call `toolDecision` directly: declaration `conversation.go:220`, intent
fence `run.go:707`, workspace recheck `session_workspace.go:232` (inside `workspacePolicy`),
shell recheck `shell.go:138`. The actual "park here" gate is a single site: `ask` is set at
`run.go:709–710` from `decision == ToolAsk`, and consumed at `:782`
(`ask && t.phase == 0 → toolCallWait`). A clause at `tool_policy.go:100` therefore covers
declaration *and* execution with no second source of truth. `TurnOnly` keeps it off direct
tasks (`run.go:669`), and args are validated before the child exists
(`conversation.go:1249–1256`), which is the correct hook for a pre-review refusal.

Three notes:

- **F13 — Minor, VERIFIED.** `declarationDigest` covers `{Version, replay, Description,
  Schema, Scope}` only (`run.go:530–535`), so `AlwaysAsk` genuinely changes no digest —
  good — but it also means a turn in flight at deploy keeps a *plain* authority while the
  new decision is `ask`: it parks at `run.go:710` for a tool the declaration said was
  free. One sentence in §3 is enough ("a deploy may introduce one review into an in-flight
  turn").
- §8's "one clause in `toolDecision`" is true only for the *default*. The rule loop must
  also learn about the field if O1 is adopted; with R1 it stays one clause.
- **F9 — Minor, VERIFIED.** The three free declaration slots (`run.go:550–563`, 32 total)
  are *spent*, not merely borrowed, and `CheckMCPTools` counts every registered tool
  (`run.go:540–562`) — so turning the flag on can make an **existing MCP source fail
  reconciliation** with `mcp declaration limit exceeded`. §2 should say "consumes the
  last three slots; an MCP catalog that fits today may not fit with the flag on", and §6
  needs the test.

---

## 3. Cancel: CAS, races, scoping

**The mechanism is sound.**

- `DELETE … WHERE id=$1 AND session_id=$caller AND prompt=$2` (`:24`) is a correct CAS.
- Race with a fire is closed by the existing claim: `FireDueSchedules` takes
  `FOR UPDATE SKIP LOCKED` and admits + advances inside that transaction
  (`schedule.go:310–312, 390–433`), so a concurrent delete either waits behind a committed
  claim (occurrence already admitted, runs) or wins and the claim skips the row. `:24`'s
  "an occurrence already admitted still runs" is exactly right.
- Scoping: `Schedules($1)` is always called with the caller's id — never the `''`
  all-sessions form — and the refusal is uniform for "not yours", "no such id" and "wrong
  prompt", so there is no existence oracle. ✓
- **F11 — Minor, VERIFIED.** `schedule_list` projects the whole `Schedule` row including
  `session` and a global `bigserial` id (`schedule.go:159–169`). The id leaks
  installation-wide volume/ordering (harmless but pointless) and 10 CLI-sized prompts blow
  the 16 KiB `ReplyLimit`, which turns the whole result into an omission rather than a
  useful answer. Drop `session` from the projection; note the bound.
- **F8 — Minor, VERIFIED.** `Replay:"safe"` on `schedule_cancel` is a claim with no
  mechanism. A delete that committed and was interrupted replays into 0 rows and returns
  `no such schedule` — a false *failure* for an operation that succeeded. Either declare
  cancel `Replay:"unsafe"` (a resume then reports `interrupted`, honestly) or state the
  semantics in §2. `schedule_create`'s `Replay:"safe"` **is** justified by the derived
  name — see below — but not at the cap (F4).

---

## 4. Limits, and "never truncated"

**F6 — Minor, VERIFIED.** The 512-byte cap does not bound the card.
`reviewtext.Escape` emits `\uXXXX`/`\UXXXXXXXX` for unsafe runes, so 512 bytes can project
to 3072. "Never truncated" is therefore guaranteed by *refusal*, not by the cap — which is
fine, but the refusal literal is shared with every other validation error (`:25`), so a
model that hit the ceiling gets `invalid schedule arguments` and cannot tell "too long"
from "bad cron" and retries blindly. In an unattended fired turn that is a wasted turn per
attempt. Give the preview overflow its own literal (R5) and say in the description that the
prompt must survive escaping at 768 bytes.

**F7 — Minor, VERIFIED.** "The rule shell already applies
(`tool_policy.go:175–178`)" cannot be reused: `planToolCall` takes `toolInput`
(`tool_policy.go:168`), has no access to the `Tool` registration, and its `.Name` test is a
hardcoded `== shellName`. So the completeness check must live in `ValidateArgs` — which is
the right place anyway (it runs before `Spawn`, `conversation.go:1249–1256`, and again at
execution, `run.go:672`), **but it must reproduce `json.Compact` + `Escape(…, 768)`
exactly**, or a raw-vs-compacted mismatch lets a truncated card through. Pin it with a
prompt that escapes past the limit (part of R6).

Everything else checks out: `at` re-validated at execution against the gateway clock with a
60 s floor covers clock skew (`:21`); the one-minute-value cron rule genuinely bounds fire
rate to ≤1/hour while keeping `0 8 * * *` and `30 9 * * 1-5`; the five-year scan rejects a
never-matching cron at add time (`schedule.go:136–150, 224–227`); `at` ≤365 days is a
policy limit, not a mechanism.

**F4 — Major, VERIFIED — cap × idempotency boundary bug.** If §2's order is "count enabled
rows, then `INSERT … ON CONFLICT DO NOTHING RETURNING id, else SELECT id`" (`:22`), then a
**replay of a create that already committed** — the exact case test 4 asserts — refuses
`schedule limit reached` whenever the session sits at 10 enabled rows, including its own.
The model sees a failure for a row that exists. Fix (R4): insert-or-get first; count only
when the INSERT actually returned an id, and roll back the new row if the count exceeds 10.
The whole thing is already inside one transaction under `lockSessionAdmission`
(`engine.go:267–270`), so this is a reordering, not new machinery.

Naming/idempotency itself is the best idea in the document: `t-` + 32 hex of
`callDigest(opKey)` (`run.go:676`), unique on `(session_id, name)`
(`0002_schedules.sql:12`), gives replay-safety with **no new column and no migration**.
Note `opKey` is stable across a resume because it is derived from the tool-child task id,
which is the row that persists.

---

## 5. The RED tests

Each proposed arm fails today for the stated reason. Spot-checked:

| # | fails today because | ok |
|---|---|---|
| 1 | flag is unread → 0 declarations | ✓ |
| 2 | managed tool is approved by default (`tool_policy.go:100–103`) → 0 waits | ✓ |
| 3 | undeclared tool → `tool not offered` (`conversation.go:1266`), never the refusal literal | ✓ |
| 4 | no tool path writes a row | ✓ (but see F4) |
| 5 | no tool path reaches any row, other sessions' included | ✓ |
| 6 | no tool path creates the row the fire needs | ✓ |
| 7 | **wrong reason** — see F2 | ✗ |

**F2 — Major, VERIFIED — the ACP door is attestation-gated and the doc never says so.**
`acp.go:1799–1801`: `if !complete || os.Getenv("ARCLET_ACP_WRITE_REVIEW") != "1" { p.allow, options = "", options[1:] }`.
The generic tool-call branch reports `complete == true` unconditionally
(`acp.go:1754–1757` — the entry the doc cites for exactly this looseness), so the env var is
the **only** condition standing between `schedule_create` and a Reject-only card. Concretely:

- if the T3 bridge is not launched with `ARCLET_ACP_WRITE_REVIEW=1`, the client is offered
  **only "Reject once"**. Inline approval is impossible and the feature cannot be used from
  chat at all; the only fallback is a terminal `POST /session/{s}/{r}/approval` with the
  bind (`main.go:1120,1331–1345`), which is not "remind me" in T3.
- Test 7 as written fails for *this* reason, not the behavioural one, unless it sets the
  variable.

This is a one-line doc fix and a one-line test fix, but it decides the user-intent answer,
so it belongs in §2 and in the prerequisites, not in a footnote.

**Missing arms — F14 / R6 (all cheap):**

1. **Wildcard approve** (`*` and `s*` → `approved`): create runs unprompted, 0 waits — the
   F1 cell, pinned so it is never accidental.
2. **Unattended write**: fired turn in `accept-edits` → `write_file` applies with 0 waits;
   in `ask` → parks then `approval_expired`. Pins A1's real cost.
3. **Unattended egress**: fired turn with `ARCLET_WEB_FETCH=1` fetches with 0 waits, in
   *both* modes (F10).
4. **Recursion refused**: fired turn calls `schedule_create` under an `approved` rule →
   refusal, 0 rows (F3).
5. **Replay at the cap**: 10 enabled, interrupted create replays → same id, no
   `schedule limit reached` (F4).
6. **TextOnly** (`A6`): no declarations, fired turn runs tool-less — and note that the
   *human* turn also has no `schedule_create`, so "remind me" fails at creation, not only
   at fire (F15, Minor, VERIFIED against `c82c6e1` `conversation.go:1303–1310`; the branch
   does not exist on `ff49ff9`, so A6's re-anchor is required, as it says).
7. **ACP negative**: bridge without the attestation → exactly one option, `reject_once`
   (the other half of test 7).
8. **Two identical creates in one turn** → two approvals, two rows, two distinct names
   (proves `allow_once` is per-call).

---

## 6. Simplicity and user intent

**Simplicity: A−.** Three tools is the minimum that lets a model be honest about state
("what's pending", "drop that one"); no second scheduler, no occurrence table, no
migration, no new column, no wire change. Reusing `UNIQUE(session_id,name)` as the
idempotency key instead of inventing an occurrence table or a client-supplied name is the
single best decision here. Nothing is speculative except the `Tool.AlwaysAsk` *field* for
one tool — and that field earns its keep (a second name-set in `tool_policy.go` would be a
duplicate source of truth). Smallest safe cuts, if any are wanted: drop `session` from the
list projection (F11), and consider whether the 512-byte prompt cap earns anything the
escaped-projection check does not (it does bound the DB row and the common case cheaply —
keep it, but say why two limits exist).

**User intent: B−.** "Remind me every morning at 8 to …" is expressible and the model is
told how to say it; `0 8 * * *` + `tz` composes; `next_run_at` comes back so the model can
confirm the first fire. Two things stop it from being an unqualified yes:

1. the approval door is attestation-gated (F2) — possibly a hard no in T3 today;
2. **A4 is passive delivery.** The turn runs and writes its reply, but nothing reaches the
   user: it is visible only on the next `session/load` (`:42`), correctly stated in §4. A
   reminder that only appears if you happen to open the session is a log, not a reminder.
   A4 is the owner's binding call, so this is a scope observation, not a defect — but the
   next slice (labeled chunk + `session/update` push, Q4) is what converts "it happened" into
   "it arrived", and it should be named as the follow-on that makes the feature, not as a
   convenience.

---

## 7. Citation audit (against `c82c6e1` per A6)

Almost every `path:line` in §§1–9 is exact. Two are stale and must move:

| citation | on `c82c6e1` | note |
|---|---|---|
| `cmd/arclet/main.go:829–832` (`ARCLET_SESSION_SEARCH`) | **828–831** | `databaseCommand` shrank by one line in `c82c6e1` |
| `internal/engine/conversation.go:1300` (rules read per model step) | **1305** | the `TextOnly` guard pushed `sessionToolRules` down five lines |

Verified exact on both trees: `tool_policy.go:90–114,95–114,100–103,123,168,174–181,175–178,199–235`;
`run.go:530–535,550–563,669,676,702–711,782,1150`; `conversation.go:220,309–314,1212–1217,1249–1256`;
`schedule.go:52–103,136–150,159–169,173–176,194–247,249–251,284–293,304–368,390–433`;
`engine.go:267–270,341,346–348,1072–1077`; `0002_schedules.sql:2–13`; `acp.go:1754–1757`;

One substantive correction beyond the two line numbers — **F5, Minor, VERIFIED**:
§4 (`:40`) says a human prompt during a fired turn "is admitted and waits behind it". It
does not. `pickForRoot` selects only `state='ready'` or a due `sleeping` task
(`engine.go:1073–1075`), and a parked root is `waiting` (`engine.go:1414`), so a newer
ready turn is picked and **runs while the fired turn is parked**; the parked turn's
`approval_expired` then lands in the transcript *after* the human's output. Not dangerous —
each root has its own task row, and the write path is serialised by
`workspaceWriteLock` — but the sentence is the one that reassures the reader that an
unattended fire cannot collide with live use, and it is wrong. Rewrite it to "interleaves;
admission order is preserved in history, completion order is not".

F12 is bookkeeping; F5 is the one an implementer would otherwise design against.

---

## Verdict: **GO-WITH-AMENDMENTS**

The design is sound in shape and unusually disciplined about reuse (no migration, no second
scheduler, no new approval door, no wire change). It is not implementable as written: R1 is
a self-contradiction the code resolves the permissive way, R2 decides whether the feature
exists in T3 at all, R3 closes a real unattended-amplification path, and R4 is a concrete
boundary bug in the idempotency story it bills as its strongest property. R5–R8 are text
and tests. None of them threatens the architecture; all of them are cheap now and expensive
after the code exists.

### REQUIRED amendments

1. **R1 — resolve the wildcard contradiction (`§1:9`, `§2:15`, `§3:31`).** Replace "unless
   an exact session rule says otherwise" with: *"unless a session rule matching the name
   decides otherwise (exact or wildcard, as for any built-in tool). A wildcard allow that
   matches `schedule_*` (`*`, `s*`) already approves `shell`, so it grants strictly more
   than unattended scheduling; it is not a new ceiling."* Add that sentence to §3's
   wildcard bullet verbatim, and add the test in R6.1. (If the owner prefers the stricter
   rule, adopt O1 instead and strike the wildcard sentence — but do not leave both
   statements standing.)
2. **R2 — name the ACP attestation prerequisite (`§2`, `§6.7`).** Add to §2's review
   bullet: *"In ACP the Allow option is offered only when the review is complete **and** the
   bridge was launched with `ARCLET_ACP_WRITE_REVIEW=1` (`cmd/arclet/acp.go:1799–1801`);
   otherwise the client receives Reject only and a create cannot be approved from chat.
   G12 changes no ACP byte, so this is an operator prerequisite, not a code path."* In
   test 7, set `ARCLET_ACP_WRITE_REVIEW=1` for the allow half and assert the reject-only
   card without it.
3. **R3 — close recursion (`§3`, `§7:68`, `A5`).** Add to §3: *"A turn admitted by
   `FireDueSchedules` (its root submission's `request_id` starts with `sched-`) has
   `schedule_create` refused with `schedule unavailable`, in every mode and under every
   rule. The cap bounds concurrency, not a chain: a one-shot frees its own slot when it
   fires, so without this refusal an `approved` rule permits an unbounded unattended
   sequence at one turn per minute."* Remove "and a recursion guard for fired turns that
   create schedules" from §7's deferred list. Implementation: one row read inside the
   create handler's transaction, keyed by the task id already in `opKey`
   (`run.go:676`) joined to `arclet_core.submission`.
4. **R4 — cap check after insert-or-get (`§2:22`, test 4).** Replace the order with:
   *"in one transaction under the session admission lock: insert-or-get by
   `(session_id, name)`; if the insert created a row, count enabled rows for the session
   and roll back with `schedule limit reached` when the count exceeds 10."* Extend test 4
   with the replay-at-10 case.
5. **R5 — give preview overflow its own literal (`§2:25`).** Add `schedule prompt too long
   to review` to the execution refusals alongside the four, and state in §2 that the
   effective prompt bound is the escaped 768-byte projection, with 512 bytes as the cheap
   pre-check. Without it the model cannot distinguish "shorten" from "fix your cron".
6. **R6 — complete the RED list (`§6`).** Add the eight arms in §5 above; each must fail
   today for the behavioural reason named there.
7. **R7 — the completeness check must be the same projection (`§2:23`, `§8`).** State that
   the check lives in `ValidateArgs` and uses `json.Compact` + `reviewtext.Escape(_, 768)`
   exactly as `planToolCall` does, because `planToolCall` cannot see the `Tool`
   registration (`tool_policy.go:168`) and its hardcoded `== shellName` branch is not
   reusable.
8. **R8 — fix the two stale citations and the queuing sentence (`§2:20`, `§3:34`, `§4:40`).**
   `main.go:828–831`; `conversation.go:1305`; and rewrite "waits behind it" as
   "interleaves — a parked root is `waiting` and is skipped by the picker
   (`engine.go:1073–1075`), so a newer turn runs; admission order survives, completion
   order does not."

### OPTIONAL amendments

1. **O1 — exact-name-only authority.** If the owner wants the stricter posture regardless
   of the shell equivalence: in `toolDecision`'s rule loop (`tool_policy.go:109–111`), skip
   wildcard *approvals* for an always-ask tool (`if wildcard && tool.AlwaysAsk && rule.Decision == ToolApproved { continue }`),
   keeping wildcard `ask`/`denied` effective. Cost: a blanket-rule session gets one
   surprise review for the only tool its rule cannot approve.
2. **O2 — fired turns refuse rather than park.** Refine A1: on a turn admitted by
   `FireDueSchedules`, any call that would park settles immediately with a fixed literal
   instead of a five-minute wait. This is the only mechanism that actually bounds
   unattended effect (F10 shows `ask` mode does not), and it removes the parked-turn stall
   and the out-of-order `approval_expired` entry. Cost: a scheduled job that needs a write
   refuses instead of waiting for nobody. Needs a `turnInput` flag set by `fireSchedule`
   (`schedule.go:405`) and one clause beside `conversation.go:1200`/`run.go:782` — outside
   §8's allowlist, so it is a slice, not a paragraph. Decide it explicitly; do not let A1
   imply it.
3. **O3 — cancel `Replay:"unsafe"`** (F8), or keep `"safe"` and document that a replay
   returns `no such schedule` after success.
4. **O4 — drop `session` from the list projection** and state the 16 KiB reply bound (F11).

**Simplicity: A−. User intent: B−** (blocked at the approval door until R2 is confirmed;
delivery is passive by A4, which the follow-on slice must close to make this a reminder
rather than a log.)

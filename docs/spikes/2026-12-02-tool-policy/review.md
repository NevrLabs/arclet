# Arclet slice 1b — implementation review (owner, r3)

Subject: NevrLabs/arclet `feat/tool-policy`, builder head `7b502de`, reviewed head `405788f` (adds one test). Base `origin/main` `a8da997`.
Reviewer: Terminus (Claude Opus), a different model family from the GPT builder. Two delegated GLM reviews (r1, r2) were lost to gateway disconnects after writing only skeletons (`tool-policy-1b-review-r1-skeleton.md`, `tool-policy-1b-review-r2.md`).

Evidence: RED 46899349305 (2aa9b81, tests only: behavioural failures, not compile errors); builder GREEN 46902178010 + full gate 46902173830 (7b502de); owner focused 46919093476 + full gate 46919086702 (405788f, both green).

## Safety invariants — verified

- **Deny hides and refuses.** `toolDecls` drops `denied` tools from declarations; a stale/forged call is refused at the root (`matchesToolOffer` on `st.Offered`) and again at the child (`runTool` re-reads rules under the lease fence, `run.go` managed block).
- **Ask cannot be dropped.** The offer stores `ask:`+authority; the child requires an ask if the live rule is `ask` OR the offer was `ask:` (`run.go:697`). A later `approved` rule never removes the review.
- **Ask runs only on a bound allow.** No intent is written while asking; the child sleeps on an `approval/v1` wait whose bind covers tool + authority + args SHA-256 + review SHA-256 (`toolCallPlan.bind`). `toolCallApproval` re-derives the plan from the child input under the fence and requires the exact committed descriptor, the `allow_once` signal row and an unchanged checkpoint/input; timeout → `approval_expired`, reject → `approval_denied`, anything else → `approval_operation_changed`.
- **Exactly once.** The intent is committed in the same fenced transaction that accepts the approval; a crash after intent replays to `interrupted` for unsafe tools, and an approved child (`phase != 0`) never reruns even if safe (`run.go` replay branch).
- **Rule edits serialize with admission.** `SetSessionToolRule` takes the lease row `FOR NO KEY UPDATE`; `runTool`'s fence holds it `FOR SHARE`.
- **Signal acceptance.** `approvalInstall` refuses a tool-call wait whose tool is gone or whose authority changed (`NotFound`), so an approval can't be delivered against a different registration.
- **Out-of-scope paths unchanged.** `managedToolPolicy` excludes the editor, memory, sub-agent, compaction, workspace writes and run_tests, so their dedicated authority paths are untouched; `toolDecision` returns `approved` for them.

## Mutation checks (CI, throwaway branches, since deleted)

| Guard removed | Run | Result |
|---|---|---|
| `|| strings.HasPrefix(in.Authority, askOffer)` (offer-time ask carry) | 46918396796 | killed: `offer_ask_then_allow` ran the tool before approval |
| offer-lineage check against the root checkpoint (`run.go:681`) | 46918407116 | **survived** with the builder's tests |
| same, with the new `forged_child_authority` test | 46919174785 | killed: forged invocations = 1, want 0 |

## Findings

**Major M1 — the offer-lineage guard was untested (fixed in `405788f`).** Removing the check that binds a child's authority to the root's persisted `Offered[...]` and `Pending[0]` left every test green. Without it, a child whose stored authority lost its `ask:` prefix runs without approval once the rule flips to `approved`. Added `TestSessionToolPolicyDurableWait/forged_child_authority`; it fails on the mutant and passes on the fix.

**Minor m1 — ACP Allow once still needs `ARCLET_ACP_WRITE_REVIEW=1`.** Same gate as workspace writes (`acp.go:1711`); without it the editor only shows Reject. Consistent with existing policy; no change.

**Minor m2 — rule reads per model step add one query.** `SessionToolRules` per step plus one per managed child. Unmeasured; trivial next to the model call.

**Nit n1 — `ToolCallReview.Valid` reuses the rule-pattern regexp for tool names** (excludes `*` separately). Fine; MCP aliases already fit `[A-Za-z0-9_-]{1,64}`.

**Checked, no issue:** precedence exact > longest prefix > `*` (`TestSessionToolPolicyDeniedAndScoped`); migration 0016 CHECK matches `toolRulePattern`; CLI validates the session ID and pattern before connecting; the args preview is escaped (`escapeReview`), bounded to 768 bytes and marks truncation; unsafe-only MCP sources are now allowed, and a `safe` tool with `readOnlyHint:false` is still refused.

VERDICT: GO (M1 fixed in 405788f)
STATUS COMPLETE

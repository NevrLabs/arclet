# B3 — exact editor child creation, review disposition

**Proposed; GO to prepare TDD only.** Apply only the correction below to the [pinned spawn contract](editor-spawn-only.md), SHA-256 `652b41d7338dd78cb80bb51f29ff619fe29f3c31eeb03d59ddeed69cc7cbc278`. The [independent report](editor-spawn-only-review.md#L58), SHA-256 `d7abdeca3ae9747d052b95b9f078c57ea44a7eae0c570c1308ee3ac765734f02`, leaves implementation and dispatch on hold. Preserve both reviewed files unchanged.

- **Minor — batch identity:** Capture the declared response's bounded call-ID set from `onCalls` and retain it on the claimed lease only after that `Next` actually advances the root and its COMMIT is positively acknowledged. At spawn, require the current `Pending[0]` reserved call to be in that set. Clear origin on every later acknowledged `Next`, even if the provider reuses an ID. Ordinary sibling spawn and settlement do not clear it. A failed, ambiguous or no-op `Next` never installs origin.
- **Info:** A definite in-fence denial on a still-valid root takes the existing paired bounded continuation, not a fenced/uncertain error. Recheck the task-insert writer inventory at implementation review. Lease-local batch, allowance and receipt convey no start authority.

The first unchanged-source fixture checks the missing child before pick with an ordinary sibling ahead, and has a later undeclared batch reuse the preceding ordinary call ID while custody is still live and no allowance has been spent. The pinned proposal still owns the remaining ordering and receipt controls; this is not a new runtime result.

# A10 image input — implementation review, CONFORMANCE half (v5)

> **STATUS: INCOMPLETE — NO VERDICT ISSUED.** This file is written incrementally, one small append per graded section. If this blockquote is still present the review session died mid-turn and this document carries no verdict. The verdict is valid only in the file's final section.

- Scope: report-only conformance review of the A10 image-input implementation against the spec (`docs/plans/image-input-design.md`) and the design review (`docs/plans/image-input-design-review.md`).
- Checkout: `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471`.
- Not done here: no code edits, no builds, no gates, no network.
- Mechanical half (fixture → product seam pin binding) is **not** re-verified here; it is cited from `docs/spikes/2026-11-23-b6/a10-image-impl-review-mechanical.md` §1 (20/20 pins PASS, owner-verified).
- v5: narrower authorized retry after five harness deaths on earlier review sessions.

## 0. Binding (computed in this session)

- Bound 2026-11-23T21:08:16Z (`date -u`), working tree of `/home/rpw/work/arclet-integration2`. `git rev-parse`: branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471` — matches the brief.
- `sha256sum` over the ten brief-named inputs in one batch: **10/10 match, 0 mismatch, 0 missing.**

| Path | Brief pin == tree |
|---|---|
| `internal/engine/engine.go` | `6bb8fc93…f112da1` PASS |
| `internal/engine/run.go` | `e11e8e9e…c87e6b` PASS |
| `internal/engine/conversation.go` | `526c6c02…aa46e9c` PASS |
| `internal/openai/client.go` | `ac7e269f…591a8e` PASS |
| `cmd/arclet/acp.go` | `df6b7d3a…fc9b62` PASS |
| `cmd/arclet/main.go` | `ff8f05a6…9d0ea2` PASS |
| spec `docs/plans/image-input-design.md` | `b73b0fb8…138e69` PASS |
| design review `docs/plans/image-input-design-review.md` | `86ac8f67…0790c` PASS |
| fixture `docs/spikes/2026-11-23-b6/a10_image_test.go.in` | `a0daa80c…1d03f8` PASS |
| GREEN receipt `docs/spikes/2026-11-23-b6/a10-image-green-retry1.log` | `6c49e229…ee72a6` PASS |

- Mechanical half, **cited not re-verified**: `a10-image-impl-review-mechanical.md` §1 (lines 9–62) — "20 pins, 20 match, 0 mismatch, 0 missing"; "Bindings: 20/20 PASS."
- Scope proof input: porcelain at review entry (taken after this file's header write, so it already includes this one report): 1 ` D`, 26 ` M`, 475 `??`; raw bytes saved at scratch `a10-conf-porcelain-before.z`. Re-compared in §7.
- Method note: the spec's line anchors were written against pre-implementation bytes, so its `file:line` citations are shifted on the current tree. Every `file:line` below was re-resolved on the pinned current bytes unless labelled "spec anchor".
- Spec's own Sources table (16 rows, `docs/plans/image-input-design.md:71–88`), recomputed at review entry with scratch script `a10_conf_sources.py`: **9 match / 7 differ**. The seven are the six product files plus `cmd/arclet/acp_load_test.go` (doc `200a4250…`, tree `6f67aaea…` — mechanical half row 13, owner test repair). Direction is the expected one: the spec was hashed before implementation and its table records the pre-A10 basis; the brief's pins govern. Metadata disclosure, not a pin mismatch; no stop.
- Design review read for its three carried findings: M1 (`image-input-design-review.md:136`), M2 (`:138`), M3 (`:140`); its F-order coverage table is at `:115–123`.

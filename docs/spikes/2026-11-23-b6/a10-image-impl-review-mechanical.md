# A10 image-input implementation review — MECHANICAL HALF

Report-only. No code edits, no builds, no gates, no network. Conformance grading is owned by the
sibling review; this file covers bindings, manifest reproduction, delta proof, dependency/migration
identity and the receipt census only.

Checkout `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471` (verified by `git rev-parse`).

## 1. Bindings

`sha256sum` over the working tree, compared to the pins in the brief. 20 pins, 20 match, 0 mismatch,
0 missing.

| # | Group | Path | Expected | Tree | Result |
|---|-------|------|----------|------|--------|
| 1 | Design + inputs | `docs/plans/image-input-design.md` | `b73b0fb8…9138e69` | `b73b0fb8…9138e69` | PASS |
| 2 | Design + inputs | `docs/plans/image-input-design-review.md` | `86ac8f67…c0790c` | `86ac8f67…c0790c` | PASS |
| 3 | Design + inputs | `docs/spikes/2026-11-23-b6/a10_image_test.go.in` | `a0daa80c…b1d03f8` | `a0daa80c…b1d03f8` | PASS |
| 4 | Design + inputs | `docs/spikes/2026-11-23-b6/run-a10-image-red.sh` | `ed329d36…a94b002` | `ed329d36…a94b002` | PASS |
| 5 | Receipts | `docs/spikes/2026-11-23-b6/a10-image-red-retry3.log` | `1ea83e93…9058e5e0` | `1ea83e93…9058e5e0` | PASS |
| 6 | Receipts | `docs/spikes/2026-11-23-b6/a10-image-green-retry1.log` | `6c49e229…97ee72a6` | `6c49e229…97ee72a6` | PASS |
| 7 | Product delta | `internal/engine/engine.go` | `6bb8fc93…9f112da1` | `6bb8fc93…9f112da1` | PASS |
| 8 | Product delta | `internal/engine/run.go` | `e11e8e9e…b1c87e6b` | `e11e8e9e…b1c87e6b` | PASS |
| 9 | Product delta | `internal/engine/conversation.go` | `526c6c02…aa46e9c` | `526c6c02…aa46e9c` | PASS |
| 10 | Product delta | `internal/openai/client.go` | `ac7e269f…ede591a8e` | `ac7e269f…ede591a8e` | PASS |
| 11 | Product delta | `cmd/arclet/acp.go` | `df6b7d3a…2fc9b62` | `df6b7d3a…2fc9b62` | PASS |
| 12 | Product delta | `cmd/arclet/main.go` | `ff8f05a6…009d0ea2` | `ff8f05a6…009d0ea2` | PASS |
| 13 | Owner test repairs | `cmd/arclet/acp_load_test.go` | `6f67aaea…6409ea72` | `6f67aaea…6409ea72` | PASS |
| 14 | Owner test repairs | `cmd/arclet/acp_stop_test.go` | `59a253e1…1ab1d22d9` | `59a253e1…1ab1d22d9` | PASS |
| 15 | Owner test repairs | `cmd/arclet/acp_editor_test.go` | `59fb57db…108bbd3` | `59fb57db…108bbd3` | PASS |
| 16 | Owner test repairs | `cmd/arclet/acp_revoke_test.go` | `16154688…44ef4f5` | `16154688…44ef4f5` | PASS |
| 17 | Owner test repairs | `cmd/arclet/editor_acp_stop_commit_test.go` | `b09db0c1…09f2a8ca` | `b09db0c1…09f2a8ca` | PASS |
| 18 | Neighbors | `internal/engine/tool_context_test.go` | `a30cf041…5f0546c` | `a30cf041…5f0546c` | PASS |
| 19 | Neighbors | `internal/engine/migrations/0007_context_event.sql` | `c068f2ea…588851` | `c068f2ea…588851` | PASS |
| 20 | Neighbors | `internal/engine/migrate.go` | `303c2662…624248ac` | `303c2662…624248ac` | PASS |

Full digests (expected == tree for every row):

```
b73b0fb8a857adf2ca774697a9bde38b7ae19cc5f3f3beea1534a910b9138e69  docs/plans/image-input-design.md
86ac8f675b13273baefb1b1f0ee9351e8b76f85127c994ef532f519883c0790c  docs/plans/image-input-design-review.md
a0daa80c6c8959e977ebf7541d4ab6165963730a1e9ff5e948602774fb1d03f8  docs/spikes/2026-11-23-b6/a10_image_test.go.in
ed329d36613b30081fcfc32b6c119c83bc83ef2720635fbdb1558733da94b002  docs/spikes/2026-11-23-b6/run-a10-image-red.sh
1ea83e93b819deab95665432b35766c51a74d0225eccb5b854fd06049058e5e0  docs/spikes/2026-11-23-b6/a10-image-red-retry3.log
6c49e229fe9ad08a439cad005d2a5feb64d198356d9bdb987a3d06cc97ee72a6  docs/spikes/2026-11-23-b6/a10-image-green-retry1.log
6bb8fc9352299c697bb6ddb0328295ebf2b65b659daac69f064c08d69f112da1  internal/engine/engine.go
e11e8e9e46f1b4b74ef7217b7c7fcb1df0fcd44cc3efbfdad8e81665b1c87e6b  internal/engine/run.go
526c6c02e4ea3bad2cda0c3ebc74327362e65397c3215d16674f7e1c0aa46e9c  internal/engine/conversation.go
ac7e269f788f5e0fbe303c72d001139d24b13b2a7ad63161fc4e59eede591a8e  internal/openai/client.go
df6b7d3a9013eb72a4ae41a2f1cb5e5ffb416f6172aa1984518834f782fc9b62  cmd/arclet/acp.go
ff8f05a6bf7e2762eab12b12bff14eb6571174f55fac46811986b640009d0ea2  cmd/arclet/main.go
6f67aaea2560daf432081674d408013eeaa49e06289c5996ff61c9276409ea72  cmd/arclet/acp_load_test.go
59a253e1c3aaae12958496a2274dc8981b9e2577d6cec4d7794710c1ab1d22d9  cmd/arclet/acp_stop_test.go
59fb57dbf1614540d7dadff2e2bc1959c2db93775f1ae2a4cb138eb3d108bbd3  cmd/arclet/acp_editor_test.go
16154688df2507ce76e8d1b622e83688939767fb2e9539f4f4b70664044ef4f5  cmd/arclet/acp_revoke_test.go
b09db0c16b976a0351bfef3d36f11956c8483981508c68058a0f388209f2a8ca  cmd/arclet/editor_acp_stop_commit_test.go
a30cf0414e0c316df2b99fb164a22fd6b4b265a13a0a5a58d8c106d7a5f0546c  internal/engine/tool_context_test.go
c068f2ea81c78c08d23e2a032911a6792d51f5cf4ec0a79902e2fa3bba588851  internal/engine/migrations/0007_context_event.sql
303c2662d088f86086354a26c7c9861d7c08a02bfaec8c4f0422d013624248ac  internal/engine/migrate.go
```

Bindings: 20/20 PASS.

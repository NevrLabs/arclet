# S21-D: Teams delivery lineage (design for S21a outbound alerts)

**Status:** v1, design only, 2026-12-09. Author lane: Sonnet. Cross-family review (DeepSeek) pending; no build starts before it is GO. **Decision source:** owner D1, [core-parity-rebaseline.md](core-parity-rebaseline.md) section 4 (Teams first, email second, outbound-only alerts first; S21b inbound is out of scope except where section 7 leaves room). **Closes:** rebaseline rows S21-D, S21a (design half), review findings R4, R5, R12. **Supersedes** [messaging-design.md](messaging-design.md) (B6) only where section 2 says so.

## Sources

Arclet `origin/main` at `ffb3e6c4f480a1e0e80233b85a554eb5f970c57e` (v0.22.0 plus the re-baseline doc); every `path:line` below was re-derived from those bytes. Hermes was read **read-only** at `/home/rpw/.hermes/hermes-agent` (HEAD `11721a81504c`), file `plugins/platforms/teams/adapter.py` (859 lines); `config.yaml`, `.env` and credentials were not opened. Microsoft Learn pages read on 2026-12-09, not live-tested: *Send proactive messages* (Teams), *Rate limiting for agents* (Teams), *Bot Connector REST API reference*, *Authenticate requests with the Bot Connector API*. Anything not grounded in those is listed in section 9 as unverified.

## 0. What the review of main found (these change the plan)

1. **Dispatch is dormant in production.** `serveGateway` is called with no transport (`cmd/arclet/main.go:559`), so `drive` never starts the messaging poll (`cmd/arclet/main.go:1400-1401`). Nothing in `cmd/` or `internal/` writes `messaging_route` or `messaging_ingress` (grep: only reads at `internal/engine/engine.go:959`, `internal/engine/run.go:248,1884`). Live installs hold zero receipts.
2. **The only messaging tests are staged, not compiled.** The B6 fixtures and the fake transport (`b6Discord`) live as `docs/spikes/2026-11-23-b6/messaging_dispatch_test.go.in:75-170` and `messaging_test.go.in:28`. No `_test.go` on main exercises `DispatchMessaging`, `delivery_receipt` or `MessagingTransport`. "Reused unchanged" is therefore unguarded in CI today; order 0 (section 8) fixes that first.
3. **B6:64's "reject non-messaging admissions to a dedicated session" is design text only.** `submitTx` has no route check (`internal/engine/engine.go:300-345`; `msg-` is refused only at the HTTP edge, `cmd/arclet/main.go:1004`, `cmd/arclet/web_pages.go:31-33`).
4. **Validators are Discord-shaped.** `validMessageID` requires 1-20 ASCII digits, no leading zero (`internal/engine/run.go:467-477`) and `validReply` applies it to bot, channel, peer and reply-to (`internal/engine/run.go:479-497`). Every Teams ID (`28:...`, `19:...@thread.v2`, AAD GUIDs, activity IDs) would settle `payload_invalid`.
5. **The dispatch fence needs a session.** `DispatchMessaging` leases a session per receipt (`internal/engine/engine.go:957-993`, `internal/engine/run.go:298-312`). An outbound alert has no session, so one must be supplied (section 1).
6. **Teams has no read-back.** The Connector operation list has no single-activity read (create, delete, update, members, conversations, reply, history, send; verified against the reference list only). B6's `sent -> delivered` ladder needs an authenticated read of the created message (`internal/engine/run.go:410-416`). For Teams, `sent` must be terminal (section 4).

## 1. Lineage model

**Decision:** one receipt table and one state machine. A receipt gets a surrogate key, an explicit `origin`, a **nullable** ingress link, and a unique dedupe key. Destination-bound receipts (alerts) lease a per-destination **anchor session** that never admits turns.

**Receipt shape** (migration number is the **next free after C2**, which takes 0022 per [context-reasoning-design.md:77-83](context-reasoning-design.md); expected 0023, derive from `origin/main` at build time, do not pin). Existing columns and CHECKs not named stay exactly as `internal/engine/migrations/0006_messaging.sql:26-49`.

| Column | Change | Reason |
|---|---|---|
| `id bigserial PRIMARY KEY` | new; replaces `root_task_id` as PK (`0006:27`) | an operator test alert has no root task |
| `origin text NOT NULL DEFAULT 'inbound'` | `CHECK (origin ~ '^(inbound\|operator\|schedule:[0-9]+)$')` | existing rows become `inbound` with no rewrite |
| `op_key text` | gains `UNIQUE`; it **is** the dedupe key | already NOT NULL and already built from the ingress identity (`internal/engine/run.go:1881-1882`) |
| `root_task_id`, `answer_entry_id` | become nullable; `CHECK ((root_task_id IS NULL) = (answer_entry_id IS NULL))`; FK to `entry (id, task_id)` kept (`0006:45`) | operator test alerts carry no answer |
| `bot_id`, `channel_id`, `message_id` | become nullable; `CHECK (origin <> 'inbound' OR (bot_id, channel_id, message_id) IS NOT NULL)` | the ingress FK is `MATCH SIMPLE` (`0006:43-44`), so any NULL **skips** it; this CHECK is what keeps "inbound" tied to a real ingress row |
| `destination_id bigint REFERENCES delivery_destination` | new; `CHECK ((origin = 'inbound') = (destination_id IS NULL))` | alerts name their destination, inbound names its route |
| partial uniques | `(root_task_id) WHERE origin='inbound'`, `(answer_entry_id) WHERE origin='inbound'`, `(root_task_id, destination_id) WHERE origin LIKE 'schedule:%'` | keeps B6's one receipt per ingress and per answer (`0006:27-28`) |
| origin shape | `schedule:*` requires root, answer, destination and NULL `message_id`; `operator` requires destination and NULL `message_id` | a fabricated ingress link cannot satisfy any non-inbound shape |

State, attempts, due, deadline, claim, `platform_message_id` and `reason` columns and their CHECKs are untouched (`0006:33-42,46-48`). No new reason code: a disabled destination settles `route_disabled`, an unsafe or un-redactable body settles `payload_invalid`.

**New table** `delivery_destination` (one row per alert target; the inbound `messaging_route` stays as is for S21b): `id bigserial PK`, `name` (`^[A-Za-z0-9_-]{1,64}$`, unique), `channel text CHECK (channel IN ('teams'))` (closed enum, not a plugin registry), `bot_id` (Azure AD app id), `tenant_id` (GUID), `conversation_id`, `service_url`, `peer_id` (AAD object id of the one allowed recipient; `*` and empty refused), `secret_name`, `session_id text NOT NULL UNIQUE REFERENCES session` (the anchor), `enabled boolean NOT NULL DEFAULT false`, `created_at`; `UNIQUE (bot_id, conversation_id)`; partial unique index `ON ((true)) WHERE enabled` (at most one enabled destination: no fan-out). Plus nullable `schedule.destination_id` (FK; `ON DELETE RESTRICT`).

**Dedupe keys** (`op_key`, same JSON-array encoding as today; all inserts `ON CONFLICT (op_key) DO NOTHING`):

| Origin | `op_key` |
|---|---|
| `inbound` | `["messaging", bot, channel, message_id]` (unchanged, `internal/engine/run.go:1882`) |
| `schedule:<id>` | `["schedule", <id>, <occurrence unix seconds>, <destination id>]`; occurrence seconds are the existing `sched-<id>-<unix>` request ID suffix (`internal/engine/schedule.go:155-157`) |
| `operator` test | `["operator", <destination id>, <nonce>]`; nonce is `--key` or 16 random bytes from the CLI |
| `operator` resend | `["resend", <failed receipt id>]`, so a receipt can be resent at most once |

**Anchor session.** `alerts add` creates `alert-<name>` with `insertSession` and **fails if it already existed** (`insertSession` reports whether it inserted, `internal/engine/engine.go:263-269`; `ON CONFLICT DO NOTHING` would otherwise adopt a user's session). Every destination-bound receipt is leased and fenced through that session, exactly as inbound receipts are through the route session (`internal/engine/run.go:307-312`), and it serializes sends per destination. Shared admission refuses any submission into a session listed in `delivery_destination.session_id` or `messaging_route.session_id` unless it is the ingress `msg-` path (new guard in `submitTx`; it also finally enforces B6:64).

**Existing rows and tests.** `ADD COLUMN id bigserial` backfills; `origin` defaults to `inbound`; `op_key` is already unique per ingress identity; no row is rewritten. The inbound queue insert (`internal/engine/run.go:1870-1890`) is unchanged apart from the new defaults. The staged B6 fixtures read receipts by `root_task_id` and seed route plus ingress directly (`messaging_dispatch_test.go.in:257,370-378,408-426`); those columns keep their meaning, so after order 0 adopts them they must pass unchanged on the new schema.

**Alerts and where they come from.** Schedule origin: at answer commit, in the same fenced transaction, if the occurrence's schedule has a `destination_id` whose destination is enabled (join the answer entry, the `sched-<id>-<unix>` submission and `schedule.session_id = $1`), insert one receipt. This extends the statement at `internal/engine/run.go:1870-1890`, which already writes answer, outbox and inbound receipt together. Operator origin: `alerts test` and `alerts resend` insert directly. The model can never attach a destination: `schedule_create` (`internal/engine/schedule_tools.go:21-23,49`) keeps writing `destination_id = NULL`; only the operator CLI sets it.

**Rejected:**

- **Fabricate an ingress row per alert.** Needs an author bound to `messaging_route.human_id` (`0006:16,21-22`); B6:65 and :70 forbid it.
- **A separate `alert_delivery` table with its own dispatcher.** Duplicates the four-state machine, claim fencing and expiry; two fenced machines to keep correct for no gain.
- **A synthetic root task for operator alerts.** Shows up in cancel, status and history surfaces and invites turn-shaped code paths for a non-turn.
- **Making `origin` a lookup table.** Three values, one CHECK.

## 2. B6 prohibitions: lifted and kept

Quotes are from [messaging-design.md](messaging-design.md). **Everything not listed as lifted stays prohibited; any shape this design does not name fails closed.**

| Line | Exact text | Verdict |
|---|---|---|
| :41 | "**Rejected: email.**" | **Stays** for email as a conversation channel. **Lifted only** for outbound email alerts, and only by S22's own design; S21a builds nothing for email. |
| :64 | "Reject non-messaging admissions to a dedicated session at shared admission, including schedules, so their context cannot later be exported." | **Stays**, and gains its first enforcement point (reserved-session guard, section 1). A schedule may not target a route or anchor session. A scheduled **alert** does not break it: the schedule runs in an ordinary session and only its answer egresses. |
| :64 | "The pilot is text-in/text-out: no operator skill snapshot, tool declarations or tool execution for messaging turns" and "No auto-create on first contact, default session, fallback channel, alias lookup, or reuse of imported/general-purpose sessions." | **Stay** for route sessions (S21b). Anchor sessions never run a turn. |
| :65 | "store one PostgreSQL ingress row under unique `(bot account ID, DM channel ID, inbound message ID)`, with verified author ID, canonical client-intent hash, exact route and original task lineage" | **Stays verbatim for inbound.** The lift is narrower: a receipt may exist **without** an ingress row iff `origin <> 'inbound'` (CHECK, section 1). Ingress rows are never fabricated; the `msg-` prefix stays reserved to ingress. |
| :70 | "Only a correctly linked final answer can queue; no outbox cursor that would send old history, ordinary turns or live drafts." | **Amended:** "correctly linked" now means exactly one of: inbound (ingress FK), `schedule:<id>` (committed answer of that occurrence whose schedule is attached to an enabled destination), `operator` (explicit CLI command, fixed template or one prior failed receipt's answer). The cursor, history, drafts and model-chosen-recipient bans stay. |
| :70 | "never send a second DM to report delivery failure" and "mark `failed/payload_invalid` before any send, rather than splitting, truncating or falling back to an unthreaded message" | **Stay.** A failed alert is visible in `arclet alerts list`, `arclet status` and doctor, never as another Teams message. Oversize alerts fail, not truncate (open question 4). |
| :116 | "No new broker, public listener, generic messaging framework, proactive/scheduled sends, email, media, cross-DM binding, T3 change, or raw request/credential diagnostics." | **Lifted:** "proactive/scheduled sends", for one case only: one plain-text message to the one enabled destination, from the sources in the :70 row. **Stays:** broker, **public listener** (S21b only, under its own literal), generic framework (closed `channel` enum), media and cards, cross-DM binding and fan-out (one enabled destination), T3, raw diagnostics. "email" is lifted for S22 only. |
| :118 | "real route explicitly deferred, default off" | **Stays.** S21a authorises no real Teams call (section 8). |
| :39 | Discord DM as the first channel | **Superseded** by owner D1. The Discord-shaped validators become channel profiles (section 3). |

Not lifted and not designed here: Teams inbound, group chats or channels, Adaptive Cards (including approval prompts pushed to Teams), attachments, mentions, model-chosen recipients, a destination per schedule fan-out, any alert source other than section 5's.

## 3. Reused unchanged, and the named exceptions

| Piece | Where | Status |
|---|---|---|
| Dispatch loop | `Engine.DispatchMessaging` (`internal/engine/engine.go:957-993`), `Lease.dispatchMessage` (`internal/engine/run.go:298-433`), poll in `drive` (`cmd/arclet/main.go:1398-1402`) | Reused. Edits (all in S21a-1): candidate query left-joins destination as well as route (`engine.go:958-964`); `lockMessage` branches on origin for the lock chain and body source (`run.go:245-296`; the `msg-` join at `:271` applies to inbound only); `messageBackoff` takes the origin (`run.go:442-447`). |
| Four-state machine | `0006:33` CHECK; transitions `run.go:319-355,390-432`; `writeMessageResult` `run.go:435-440`; spent-claim rule `run.go:320-321` | Reused. Meaning of `sent` for destination origins: terminal (section 4). |
| `msg-` prefix | `cmd/arclet/main.go:1004`; `cmd/arclet/web_pages.go:31-33`; `internal/engine/run.go:271,1886` | Unchanged. Alerts never use it. |
| Three-operation seam | `MessagingTransport`, `MessageObservation`, `MessageReply`, `MessageCreateResult` (`internal/engine/engine.go:931-953`) | **Byte-identical.** The staged fixture aliases (`messaging_dispatch_test.go.in:38-57`) must keep satisfying it, so no field is added. The Teams transport finds its destination by `(bot, channel)` = `(bot_id, conversation_id)`. `ReadBatch` returns a fixed "inbound unsupported" error; `ReadMessage` is never called for destination origins. |
| Fake transport | `b6Discord`, `messaging_dispatch_test.go.in:75-170` | Reused after order 0 promotes it to a compiled test and renames it channel-neutral. It remains the only transport the engine tests use; the Teams client is tested against an `httptest` server, never through the engine. |
| Validators | `validMessageID`, `validReply` (`run.go:467-497`) | **Exception:** become a channel profile chosen by origin. Inbound keeps the digit rules; destination origins use the Teams profile (ID charset below, empty reply-to required, 2000 UTF-16 unit envelope kept, `run.go:486-495`). |
| One transport per gateway | `serveGateway` accepts at most one (`main.go:794-802`) | Unchanged. S22 will need a router keyed by channel; not designed here. |

## 4. S21a scope: Teams outbound-only alert transport

New package `internal/teams` (stdlib `net/http`, `encoding/json`; no Bot Framework SDK, no new module in `go.mod`). It implements `engine.MessagingTransport`.

**Conversation reference, durable and bootstrapped without inbound.** Hermes keeps the reference in a process dict (`adapter.py:373-374`) filled only on inbound (`adapter.py:509-510`, used at `:611-619`); a restart loses it and it cannot exist before the first message. Arclet stores only the fields a send uses (`conversation_id`, `service_url`, `tenant_id`, `bot_id`, `peer_id`) in `delivery_destination`, never a raw envelope (B6:60). Operator install, one of two exclusive flags on `arclet alerts add`:

- `--user-aad-id ID`: the CLI makes **one explicit Create Conversation call** (Bot Connector, personal scope, addressed by the user's AAD object id with the tenant) and stores the returned conversation id. Microsoft's guidance is to create it once and store it, and a bot not installed in the user's personal scope gets 403 `ForbiddenOperationException`. Exact request body is a build-time qualification item (unverified here).
- `--conversation-id ID`: offline path for a known id; `peer_id` is then operator-asserted, not verified.

Personal-chat bot conversation IDs are not shown in the Teams UI, so the first path is the practical one.

**Token flow.** Same client-credentials request as Hermes (`adapter.py:85-92`): `POST https://login.microsoftonline.com/<tenant>/oauth2/v2.0/token`, form `grant_type=client_credentials`, `client_id`, `client_secret`, `scope=https://api.botframework.com/.default`. Arclet is **single-tenant only**: `tenant_id` must be a GUID (reject `common`, `organizations`, `botframework.com`; Hermes only charset-checks, `adapter.py:209`). One fresh token per send, held in memory for that call, no cross-call cache (precedent: `_standalone_send`, `adapter.py:190-245`; alert volume does not justify cache invalidation bugs). The token goes only in the `Authorization` header of the activity POST.

**Origins and TLS.** HTTPS only, system roots, no `InsecureSkipVerify`, **no environment proxy** (Hermes honours one, `adapter.py:219`; Arclet does not, matching `internal/openai/client.go:32-39`), **no redirects** (`CheckRedirect` returns `http.ErrUseLastResponse`; a 3xx on the POST is uncertainty, not no-create). Two origins, both closed:

- Token host `login.microsoftonline.com`, port 443.
- Activity host from an exact-match allowlist constant: `smba.trafficmanager.net`, `smba.infra.gov.teams.microsoft.us` (Hermes' list, `adapter.py:79-81`, whose comment explains why exact match: any Azure customer can register `<name>.trafficmanager.net`). https, default port, no userinfo, query or fragment. Extending the list is a code change. `conversation_id` and `tenant_id` use Hermes' conservative charset `^[A-Za-z0-9:@\-_.]+$` (`adapter.py:82-84,208-209`), with a 256-byte cap, so nothing can path-traverse out of `v3/conversations/<id>/activities`. Teams activity IDs from the response use the same charset and a 128-byte cap.

**Secret custody (existing mechanism only).** The Azure client secret is the only secret. It is sent only to the token host, so it is stored with the existing command bound to that origin: `arclet secrets set <name> --origin https://login.microsoftonline.com` (`cmd/arclet/main.go:363-418`, private stdin required `:398-403`), and resolved per send with `secrets.Resolve(ctx, pool, key, name, <token URL>, false)` (`internal/secrets/store.go:369-379`), which refuses a mismatched origin before decrypting (`store.go:336-338,375`). No store change, no separate "channel purpose": the origin binding already prevents using this secret against any provider endpoint and a provider secret against Teams, and B6:60's separate purpose would force an AAD change in `store.go:392-397`. `allowHTTP` is hard-wired false. The secret appears in the model-request redaction inventory automatically (`internal/secrets/inventory.go:21-85`, `internal/redact/inventory.go:12-22`). The destination row holds only `secret_name`.

**Tenant policy and allowlist, default deny** (the Hermes pattern is `adapter.py:661-675`, which denies unless an allowlist or explicit allow-all is set). Outbound equivalent: no destination row means nothing can send; a row is created `enabled=false`; at most one enabled destination; exactly one recipient per destination, wildcard refused (Hermes accepts `*`, `adapter.py:675`); `enabled` is re-read at claim and again at the I/O fence (`run.go:322-323,367-378`). Azure-side prerequisites (single-tenant registration, tenant sideload or custom-app policy, admin consent, app installed in the owner's personal scope) are owner actions, question 1.

**Send.** `POST <service_url>v3/conversations/<conversation_id>/activities` with `{"type":"message","text":<body>,"textFormat":"plain"}`: plain, no entities, no attachments, so mentions cannot fire (Hermes sends markdown, `adapter.py:232`). Body is `[arclet #<receipt id> <origin>] <text>`; the receipt id gives a human the means to spot a duplicate. The text is the committed answer (or the fixed operator template), **masked** with a fresh inventory snapshot and `Matcher.Text` before the claim is written (`internal/redact/match.go:120-126`, `internal/engine/redaction.go:25-37`); if the snapshot is unavailable the receipt settles `failed/payload_invalid` with no claim and no I/O. This is the G14 check for this route (`docs/plans/redaction-design.md:140`). The call runs inside the dispatch window's 5 s cap (`run.go:382-386`): token request plus POST share one context.

**Status mapping** (the transport never retries a create, `engine.go:946-947`; transport result types `engine.go:940-944`):

| Observed | Result | Resulting receipt |
|---|---|---|
| Token request fails (any status, timeout, reset) **before any activity POST** | `NoCreate`, `RetryAfter` = backoff floor | stays `queued` while budget and window allow, else `retry_exhausted` / `expired_unsent` |
| 200/201 with JSON `id` in charset | create ACK; transport builds `Message` from the request plus `id` (a **correlation attestation**, not content evidence: the transport fills `Bot`, `Channel`, `ChannelType="dm"`, `Peer`, `Author=Bot` and `ReplyTo` from the destination so the engine's `matches` at `internal/engine/run.go:461-465` holds by construction) | `sent`, terminal for destination origins |
| 429 (well-formed) | `NoCreate`, `RetryAfter` = integer `Retry-After` seconds if present and in 1-3600, else 30 s. **Positive is mandatory**: zero means permanent refusal at `run.go:398-401` | retry under the **same** `op_key` only inside the window; beyond it `expired_unsent`, nothing sent (`run.go:426-430`) |
| 400, 401, 403 (including `MessageWritesBlocked`), 404, 405 | `NoCreate`, `RetryAfter` 0 | `failed/refused` |
| 2xx without `id`; 3xx; 5xx including 502/504; 412; timeout, reset or cancel after the request was written | error (uncertainty) | `failed/send_unconfirmed`; **no automatic retry** (Microsoft advises retrying 412/502/504, but those can follow acceptance; B6:76 says a generic server error is not no-create) |

**Acknowledgement states for Teams.** `sent` is terminal and means "accepted by the Bot Connector service"; it is **not** B6's `delivered` ("confirmed present on the platform", `messaging-design.md:78`) and not a read receipt. `delivered` is never written for Teams. The dispatch scan stops rescanning `sent` rows that have a destination (`run.go` candidate rule `engine.go:958-964`: `state='queued' OR (state='sent' AND destination_id IS NULL)`). Operator output says so in words. Rejected: calling the ACK `delivered` plus an `evidence` column (silently weakens an existing state's meaning and adds a column every reader must remember).

**Window and backoff for alerts.** Destination origins insert `deadline = statement_timestamp() + interval '15 minutes'` and back off 30 s then 5 min (inbound keeps 60 s, 1 s, 4 s). The three-send cap (`0006:34`) stays. Retries only follow a proven no-create, so the longer window adds no duplicate risk; a Teams outage of a few minutes no longer kills a nightly alert. Unmeasured, tunable in code.

**Logs and diagnostics.** The transport returns fixed-wording errors and logs only `(event, receipt id, destination id, status class)`. Never logged, printed, journaled, put in doctor output, in receipt rows or in the model context: the client secret, token, `Authorization` header, response body (Hermes logs 300 bytes of it, `adapter.py:226,238`; do not copy), full URLs, conversation id. Returned token strings cannot be zeroed (`Resolve` returns a Go string, `store.go:369`); same trusted-tier limit as the provider path.

## 5. Operator surface

Everything is **OFF by default.** **One explicit enable:** `ARCLET_TEAMS_ALERTS=1` on the gateway; literal `0`/`1`, any other value refuses startup (same rule as `ARCLET_MEMORY_WRITE`, `cmd/arclet/main.go:828-830`, and `ARCLET_WEB_FETCH`, `cmd/arclet/fetch.go:12-16`). Unset or `0`: no transport is built and `drive` skips dispatch. With `=1`, an enabled destination that is invalid (off-allowlist host, secret missing, unbound or bound to another origin, bad tenant) **refuses startup** (precedent: provider secret check `main.go:536-543`). `delivery_destination.enabled` (default false) is the per-destination default-deny, not a second feature switch.

CLI `arclet alerts` talks to PostgreSQL directly like `secrets` and `backup` (`cmd/arclet/main.go:150-152,387-394`); no new gateway route and no new socket surface. Only the gateway ever sends.

| Command | Behavior |
|---|---|
| `alerts add NAME --tenant GUID --app-id ID --secret NAME (--user-aad-id ID \| --conversation-id ID) [--service-url URL]` | validates every field, resolves the secret (no network), optional Create Conversation call, creates the anchor session (fails if taken), inserts the destination **disabled** |
| `alerts list` | destinations (state only, no ids beyond name) and the last N receipts: id, origin, state, reason, age. `sent` rows print "accepted by Teams; no read-back exists" |
| `alerts enable NAME` / `disable NAME` | flips `enabled`; enabling sends nothing by itself |
| `alerts remove NAME` | deletes only a destination with zero receipts and no attached schedule; otherwise refuses and says "disable it" (receipts and dedupe rows are kept, as B6 keeps disabled routes) |
| `alerts test NAME [--key K]` | inserts one `operator` receipt (fixed template text, no free text), then polls the row up to 30 s and prints the terminal state. If no gateway runs with the switch on it stays queued and says so |
| `alerts attach --schedule ID NAME` / `detach --schedule ID` | sets `schedule.destination_id`: **this is the per-schedule consent for that schedule's answers to leave Arclet** |
| `alerts resend ID` | for a `failed` destination receipt only; inserts a new `operator` receipt (`["resend", ID]`, once) over the same answer. Warns that after `send_unconfirmed` Teams may show a duplicate |

**Alert sources in S21a** (nothing else): (1) the committed answer of a scheduled occurrence whose schedule is attached (B7 delivery outcome, rebaseline row 2.5); (2) the same occurrence **faulting** by restart limit (`internal/engine/engine.go:1116-1128`), sent as a fixed template `schedule <id> occurrence <unix> failed: restart_limit` with no model text; (3) `alerts test` and `alerts resend`. Other failures (error results, cancel, doctor degradation) are visible in `schedule list` and status; adding them is a later reviewed slice (question 3). If the destination is disabled at queue time nothing is queued; deleting the schedule before its answer commits yields no alert (fail closed, silent).

**Doctor and status** (pattern: `OFF` via `errRunTestsOff`, `cmd/arclet/doctor.go:39-61`, `cmd/arclet/shell.go:34-41`; secret check pattern `doctor.go:189-197`):

- Switch off: `OFF   teams_alerts ARCLET_TEAMS_ALERTS is not enabled`. If an enabled destination exists in that state: `FAIL`, "destination enabled but the switch is off here".
- Switch on: `teams_alerts/config` (destination count, at most one enabled, host on the allowlist, tenant GUID), `teams_alerts/secret` (resolves with `Resolve` against the token origin; prints the secret **name** only), `teams_alerts/queue` (queued and failed counts, oldest queued age).
- **Doctor makes no Teams call.** The only network proofs are `alerts add --user-aad-id` and `alerts test`, both operator-initiated.
- `arclet status` gains one `alerts` row (`doctor.go:283-296,341-371`).

## 6. Failure and duplicate semantics

| Event | What happens | What the operator sees |
|---|---|---|
| Crash between the POST and the receipt write | The claim was committed **before** I/O (`run.go:345-352`). Recovery finds `queued` with a spent claim and settles `failed/send_unconfirmed` with **no resend** (`run.go:320-321`, candidate rule `engine.go:963`) | `failed send_unconfirmed`; Teams may or may not hold the message |
| Retry after 429 | Only after `NoCreate` was returned for that very call, same `op_key`, inside the 15-minute window, at most three sends | stays `queued` with a later due time; at the end `retry_exhausted` or `expired_unsent` |
| Lost DB ACK after the result write | Re-reading the row settles it; `sent` is terminal, so there is nothing to re-send | the recorded state |
| Same schedule occurrence fires or finishes twice | answer entry is `ON CONFLICT DO NOTHING` (`run.go:1876`); receipt insert is `ON CONFLICT (op_key) DO NOTHING` | one alert |
| Operator `alerts test` repeated with same `--key` | second insert is a no-op | one alert |
| Operator `alerts resend` | explicit, new receipt, once per failed id; allowed after `send_unconfirmed`, which can duplicate in Teams, and `[arclet #id]` in the text makes a duplicate recognisable | a new row with a new id |
| Destination disabled before send | `failed/route_disabled`, zero creates (`run.go:322-325`) | the reason |
| Disabled or off-allowlist at the I/O fence | no I/O (`run.go:367-378`) | the reason |
| Body not maskable or invalid (empty, NUL, invalid UTF-8, over 2000 UTF-16 units) | `failed/payload_invalid`, zero claim, zero I/O | the reason |
| Gateway not running or switch off | rows wait; after 15 minutes the first pass settles them `expired_unsent` without sending, so enabling later cannot flood old alerts (`run.go:326-329`) | `expired_unsent` |

Dedupe key choice: occurrence seconds plus destination for schedules, because that is the one identity both the answer path and a re-fire already share (`schedule.go:155-157`); a random nonce for operator tests, because each command is a deliberate new message. There is no cross-origin dedupe: the same text sent by schedule and by `resend` is two alerts by design.

## 7. S21b leave-room (minimum; S21b is not designed here)

S21a must not preclude, and does not build:

1. **Inbound link.** `origin='inbound'` already requires the full ingress triple (section 1 CHECK); `messaging_ingress.author_id` and `messaging_route.human_id` stay opaque text (`0006:3-22`), so AAD object ids fit. S21b adds a Teams channel profile for ingress validation; S21a only adds the destination profile.
2. **Route versus destination.** S21b binds a `messaging_route` to a conversation (`bot_id` = app id, `channel_id` = conversation id) with its own dedicated session; a destination and a route may name the same conversation but never share a session. Keep `UNIQUE (bot_id, conversation_id)` on destinations only.
3. **Public HTTPS ingress.** No listener in S21a. The alerts switch cannot open one; S21b uses a different literal. `service_url` is a plain column, not frozen, because Microsoft says to prefer the `serviceUrl` of the incoming activity over the global default; S21b may refresh it from a verified activity, still allowlisted.
4. **JWT validation.** S21a does outbound tokens only. `bot_id` (audience) and `tenant_id` are already stored for S21b's validator.
5. **Async ack.** Ingress admission is already a durable transaction (B6:65), so an HTTP ack after COMMIT is possible. `ReadBatch` is "reserved for ingress" (`engine.go:947-948`) and the Teams transport stubs it; S21b decides whether its push model needs a different entry point instead of a pull.
6. **Reserved-session guard** already names both tables.
7. **Keys.** The inbound `op_key` shape and the `msg-` prefix are unchanged, so S21b's Teams ingress keys on `["messaging", app id, conversation id, activity id]` with no migration.

## 8. Acceptance, allowlist, sizing

**Staging and runner.** Tests are staged in a disposable branch and run by CI, never locally. Each order below is "expected, not run". Focused runs use `gh workflow run ci.yml --ref BRANCH -f focus='go test -count=1 -run TestX ./pkg'` inside the gate's disposable PostgreSQL 18 (`.github/workflows/ci.yml:5-7`); the full gate on the exact pushed head is the receipt. A compile error, SQL setup error, SKIP, missing readiness or timeout is **not** RED.

**Split.** One ~400-line builder slice cannot hold the lineage migration, the dispatch generalisation, a Teams HTTP client with its tests, a CLI and doctor. Three slices, in order, each its own PR, builder default per the rebaseline:

| Slice | Content | Starts after |
|---|---|---|
| **S21a-1** lineage | migration; destination table; origin-aware queue insert and dispatch (fake transport only); reserved-session guard; schedule enqueue; adopt B6 fixtures | design review GO **and C2 merged** (both touch `engine.go` and `run.go`; same rule as S2 after S1) |
| **S21a-2** Teams client | `internal/teams`: token, create-conversation, send, status mapping, allowlist, redaction-safe errors; `httptest` fixtures | S21a-1 merged |
| **S21a-3** operator surface | `arclet alerts`, gateway wiring and literal, doctor and status, destination CRUD in the engine | S21a-2 merged |

If S21a-1 exceeds about 450 non-test lines, cut the dispatch generalisation into its own slice; schema plus queue can land first because nothing dispatches destination rows until S21a-3 wires a transport. Sizes are judgement, not measured.

**Orders.**

| # | Order | Evidence required |
|---|---|---|
| 0 | **Adopt B6 fixtures** (S21a-1, characterisation, not RED): promote `docs/spikes/2026-11-23-b6/{messaging_test,messaging_dispatch_test}.go.in` to `internal/engine/messaging_test.go` and `cmd/arclet/messaging_dispatch_test.go` on **unchanged** engine bytes, renaming the fake channel-neutral | They pass on origin/main as they are. A failure here is a finding about main, reported before any lineage work; the run is the baseline for "reused unchanged". Unrun on current main. |
| 1 RED | In the `engine` package with `newDB`/`newEngine`: create schedule S in an ordinary session via the real `AddSchedule`, fire it with `FireDueSchedules`, drive one answer with a one-response fake model. When `to_regclass('arclet_core.delivery_destination')` exists, seed an enabled destination and set `schedule.destination_id` (skipped on baseline, so the real admission and drive still run). Observer counts receipts by exact `(root, answer entry)`; absence of the relation counts as zero | **First behavioural assertion:** `queued delivery receipts for scheduled answer = 0, want 1`. On GREEN: `origin='schedule:<id>'`, expected `op_key`, `destination_id` set, `message_id IS NULL`, deadline about 15 min, **zero** `messaging_ingress` rows, state `queued`; controls: unattached schedule (zero receipts), ordinary turn (zero), inbound turn (one `inbound` receipt, unchanged) |
| 2 | Constraints (SQL, from a second connection) | every origin-shape CHECK refuses: inbound with NULL `message_id`, schedule or operator carrying an ingress triple, schedule without destination, root without answer, a second inbound receipt per root or answer, duplicate `op_key`, two enabled destinations. A fabricated ingress row is not needed by any positive path |
| 3 | Dedupe | re-fire and re-finish of one occurrence: one receipt; `alerts test --key K` twice: one; resend twice: the second refused; changed destination changes the key |
| 4 | Migration | populated predecessor-schema fixture with inbound receipts upgrades: old rows `origin='inbound'`, ids assigned, FKs intact, order 0 still passes; ledger, catalog pin, prior-binary refusal (`internal/engine/migrate.go:107-108`); `soak.py:191` and `preview-smoke.py:844` bumped |
| 5 | Reserved-session guard | submission to an anchor or route session refused with zero rows; `schedule add` or tool targeting one refused; the `msg-` ingress path and ordinary sessions unaffected; anchor creation over an existing session id refused |
| 6 | Dispatch of destination origins through the fake | one create, **zero** `ReadMessage`, final `sent`, no rescan; Teams-shaped ids accepted, empty or oversize body refused before claim; ACK dropped then takeover: `send_unconfirmed`, zero replay; `NoCreate`+`RetryAfter` twice then success: same `op_key`, one remote message; `RetryAfter` past the window: `expired_unsent`, zero creates; destination disabled before claim and at the fence: zero creates; redaction snapshot failure: `payload_invalid`, zero claim; the fake never records a stored secret value |
| 7 | Teams client (S21a-2) | against a TLS `httptest` server: token POST path, form and scope; secret only in that body; bearer only on the activity POST to the allowlisted host; off-allowlist host, http, userinfo, port, query: refused before any credentialed I/O; 307: not followed, one request; `HTTP_PROXY` set: ignored; untrusted certificate: zero payload bytes; every row of the status table including 429 with and without `Retry-After`, token failure with **zero** activity requests; secret bound to another origin: `Resolve` refuses |
| 8 | Leakage | captured logs, doctor output, error strings, receipt rows, journal lines and the model request contain none of: secret, token, `Authorization`, response body, conversation id; checked by scan, never printed |
| 9 | Operator surface (S21a-3) | each `alerts` command, including `add` refusing off-allowlist service URL, wildcard peer, unresolvable secret; doctor `OFF`/`FAIL`/`OK` lines exactly; startup refuses `ARCLET_TEAMS_ALERTS=2` and an invalid enabled destination; no transport and no dispatch with the switch off; doctor makes zero network calls |
| 10 Owner | exact-byte cross-family design review (DeepSeek), then per slice: adopted-byte RED on CI, focused GREEN, implementation review on another family, full gate green on the exact head | no real Teams call, deployment or live schema change is authorised by this design or by those orders |

**Production allowlist** (derive line numbers again on then-current `origin/main` before each RED):

| Slice | Files |
|---|---|
| S21a-1 | new `internal/engine/migrations/<next free>_delivery_lineage.sql`; `internal/engine/migrate.go` (migration name, catalog pin); `internal/engine/run.go` (queue insert, `lockMessage`/`dispatchMessage` origin branch, channel profile, backoff); `internal/engine/engine.go` (candidate query, `submitTx` guard); `internal/engine/schedule.go` (reserved-session refusal in `AddSchedule`); `docs/plans/soak.py`, `docs/plans/preview-smoke.py` (version bump only) |
| S21a-2 | new `internal/teams/` (client and tests); no `go.mod` change |
| S21a-3 | new `cmd/arclet/alerts.go`, new `internal/engine/alerts.go`; `cmd/arclet/main.go` (dispatch case, serve wiring, switch); `cmd/arclet/doctor.go` (checks, status row) |

**Fixture allowlist:** `internal/engine/messaging_test.go`, `internal/engine/delivery_lineage_test.go`, `cmd/arclet/messaging_dispatch_test.go`, `internal/teams/client_test.go`, `cmd/arclet/alerts_test.go`, `cmd/arclet/doctor_test.go`.

**Not authorised by this design:** any real call to Microsoft (token, Connector, Graph, Create Conversation) at any stage; any deployment or restart; any live schema change; any Azure or Teams admin action; setting `ARCLET_TEAMS_ALERTS` on a real install; storing a real client secret; reading or printing any credential; any email; Teams inbound, public listener, cards or approval prompts; new third-party dependencies; changing the three-operation seam, the secret store or the `msg-` prefix rules.

## 9. Open questions for the owner

1. **Azure and Teams prerequisites.** Single-tenant app registration, tenant sideload or custom-app policy, admin consent, and installing the app in your personal scope (without which proactive messages return 403). Needs a tenant admin. *Recommend:* single-tenant, install by custom app policy; nothing in Arclet can be live-tested until this exists.
2. **Egress consent (G14).** Approve that attached schedules' answers, which may contain tool-derived workspace text, leave Arclet to your Teams via the bot, masked by the redaction inventory. *Recommend:* approve, bounded by the per-schedule `alerts attach` and masking; read the first `alerts test` output yourself.
3. **Alert scope.** S21a alerts on a committed schedule answer and a restart-limit fault only. Also alert on error results, cancels, or doctor degradation? *Recommend:* not now; add by a reviewed slice once real use shows which are missed.
4. **Oversize alerts.** Keep B6's fail (`payload_invalid`, no truncation) or truncate with a pointer to `arclet history`? *Recommend:* keep the fail for S21a and tell schedule prompts to produce short summaries; revisit after a week of real alerts.
5. **First live qualification.** Who runs the first real Teams call and when. *Recommend:* you, once, after S21a-3 is green and reviewed: `secrets set`, `alerts add --user-aad-id`, `alerts enable`, `alerts test`, then `attach` one schedule.

**Not grounded (state plainly):** whether Teams returns `Retry-After` on 429 (docs say only 429 plus exponential backoff; 30 s default covers its absence); the exact Create Conversation request body and any path constraint on gov-cloud service URLs; whether `textFormat: plain` renders as intended in Teams; the real single-message size limit (the 2000 UTF-16 unit envelope is B6's conservative fixture value, `internal/engine/run.go:485-495`); whether a Teams 429 can follow partial acceptance (the 7-per-second and 60-per-30-seconds per-conversation limits, from the rate-limit page, are estimates and the bot's own three-send cap and 250 ms pass tick keep it well inside them); GCC and DoD service hosts are not in the allowlist until the owner needs them; Hermes line numbers are from the local read-only checkout, not from `origin/main`.

## Changelog

- **v1** (2026-12-09): initial S21-D design for S21a outbound-only Teams alerts.

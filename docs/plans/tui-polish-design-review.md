# Design review — Arclet B4 TUI polish (tui-polish-design.md)

STATUS: COMPLETE

- Reviewed artifact: `docs/plans/tui-polish-design.md` (32 lines).
- Checkout: `/home/rpw/work/arclet-integration2`, branch `integration/w2`, HEAD `15e22fc4d9609915c95c70a3de32c794dc99c471`, adopted dirty tree (583 dirty/untracked entries) is authority.
- Review mode: read-only design review; the only file this review wrote is this one. No builds, tests, or gates were executed. No delegation.

## 0. Binding and a disclosed erratum

- `cmd/arclet/tui.go` — pin verified byte-exact (`2c521eb4…`).
- `docs/plans/tui-smoke.py` — pin verified byte-exact (`53a97b6f…`).
- `docs/plans/tui-polish-design.md` — the brief's token is malformed: 61 hex chars, a single `4` dropped at position 24. The file's computed digest `e6fd0d23d682c7170ff62d6184f4fee1de51513da40a97021e7fb7d2cb8e44ff` (64 hex) matches the owner checkpoint's recorded v3 handback digest ([delivery-checkpoint.md:1240](delivery-checkpoint.md)), and the file's mtime (07:12:58) predates the review dispatch. The reviewed bytes are the dispatched v3 design; recorded as a transcription erratum in the brief, not drift. This review's receipt hash is reported in the dispatch reply (a file cannot contain its own digest).

**VERDICT: GO WITH AMENDMENTS** — 0 Blockers, 0 Majors, 6 Minors (three fold into the fixture brief as acceptance-arm amendments A1–A3; the rest are disclosures/observations). The design is implementable as written on the pinned tree; the amendments are cheap fixture-arm additions the next brief should carry.

## 1. Citation audit — 88/88 verified, 0 stale

Every `file:line` citation in the design was resolved against the current tree bytes (plus the three upstream bubbletea v1.3.10 refs against the pinned tag at [go.mod:8](../../go.mod)). Count by design line (instances, all verified):

| design line | citations | status |
|---|---|---|
| 4 | backlog.md:30; hermes-parity-map.md:62; usable-arclet-map.md:35 | 3/3 (B4 row, TUI parity row, and polish row resolve exactly) |
| 5 | go.mod:3–13; 0001-arclet-core.md:285–289; main.go:214–223 | 3/3 (P8 "TUI: Bubble Tea, Unix socket (mode 0600)" at the cited range) |
| 8 | main.go:128–150, 225–261, 1192–1214 | 3/3 |
| 9 | main.go:253–261, 804–837, 840–852, 1222–1254; tui.go:85–91, 193–217 | 6/6 |
| 10 | tui.go:92–99, 220–304; import.go:81–115; tui_test.go:14–40 | 4/4 |
| 11 | client.go:218–244; main.go:875–880, 1403–1479, 1496–1516, 1535–1556; tui.go:101–128, 207–266; review_step_test.go:320–352 | 8/8 |
| 12 | tui.go:129–188, 274–284; main.go:747–779; conversation.go:29 (`MaxPromptBytes = 16 << 10` on exactly line 29); bubbletea key.go:160–178, key_sequences.go:83–118, tea.go:654–663 (v1.3.10) | 7/7 |
| 13 | tui.go:16–30, 120–155, 193–217; main.go:853–871, 1581–1589 | 5/5 |
| 16 | main.go:259–270, 1417–1439; import.go:108–115; tui.go:20–28, 229–288 | 5/5 |
| 17 | main.go:263–270; tui.go:220–288; tui-smoke.py:17–18, 27–30 | 4/4 |
| 20 | tui.go:16–30, 85–155; main.go:214–223, 1441–1468; tui_test.go:47–150 | 5/5 |
| 21 | tui-smoke.py:14–30, 60–86; preview-smoke.py:83–94, 1117–1133, 1192–1232; d3c6-full-retry2.log:1114 | 6/6 (the log line is exactly `PASS: TUI displayed a provisional chunk and Ctrl-X cancelled its request`) |
| 24 | main.go:128–150; tui.go:16–22 | 2/2 |
| 25 | main.go:214–223, 287–312; tui-smoke.py:22–26, 31–56, 58–91 | 5/5 (the "reap children" behavior lives in the 58–91 range; the union covers it) |
| 26 | run-memory.sh:5–55; macbook-gate.py:64–69, 82–108, 118–122; gate.sh:31–38 | 5/5 |
| 29 | tui.go:73–91, 220–268; tui-smoke.py:58–85 | 3/3 |
| 30 | main.go:263–270, 1546–1549; tui.go:229–288; tui_test.go:14–40 | 4/4 |
| 31 | main.go:225–244, 747–779, 1192–1214; tui.go:129–188 | 4/4 |
| 32 | main.go:1417–1456, 1535–1556; review_step_test.go:320–352; preview-smoke.py:83–94, 1117–1133, 1192–1232 | 6/6 |

**88 instances verified, 0 stale, 0 unresolved.**

## 2. Scope vs backlog B4 — fully covered, nothing silently deferred

[backlog.md:30](backlog.md): "TUI: session picker, Markdown-safe rendering, streaming, multiline input | PTY fixture | open".

- **Session picker** — design L8–L9: Ctrl-O gated on chat-ready + empty draft, existing `GET /sessions?after=` paging (≤50, validID, duplicate/`after`-repeat rejection), Up/Down/Enter/PgDn/r/Esc, `n` fresh ID with no placeholder POST (first prompt uses the existing create-on-submit POST).
- **Markdown-safe rendering** — design L10 + §15–17: plain-text transcript, no HTML/link interpretation, no reflow, sanitizer contract as the "safe" part. The explicit no-Markdown-engine non-goal (L5) is the correct reading of "Markdown-safe" (safe, not rendered).
- **Streaming** — design L11: JSON `/live` polls at the existing 250 ms cadence, raw code-point cursor (server caps 4,096/page at main.go:1548, 65,536/step at main.go:1513), hidden-tail fix, "Provisional" labeling, retry suppression, watch-generation scoping.
- **Multiline input** — design L12: Ctrl-J inserts LF, Enter sends, bracketed paste as data, CRLF/CR folding, `MaxPromptBytes` projection refusal, blank never sends.
- **PTY fixture acceptance** — design L25–L26 + orders L29–L32: PTY-only driver + runner under `docs/spikes/2026-11-25-b4/`, one RED oracle + three GREEN arms, unchanged full sweep on the owner side.

## 3. Security — today's tui.go ALREADY neutralizes; regression arm required (design has it)

The owner's concern ("grep finds no control-sequence sanitizer in tui.go") is resolved by the cross-file view: the sanitizer lives in main.go and every tui.go sink routes through it. Per the brief's fork: **the guard exists → cite it and require a regression arm**, which is exactly design order 2 (L30). The tail-visibility RED oracle therefore stands.

**Existing guard.** `display` ([main.go:263–270](../../cmd/arclet/main.go)) maps runes: drops everything `unicode.IsControl` (C0 `0x00–0x1F` incl. ESC/BEL/CR, DEL `0x7F`, C1 `U+0080–U+009F` as runes) and all category Cf, keeps LF and TAB, passes ≥ `U+00A0` non-control runes through. Go semantics give the exact byte classes the brief asks about:

- **Bidi/zero-width**: U+202A–202E, U+2066–2069 (LRI/RLI/FSI/PDI), U+200B–200F, U+FEFF are all Cf → stripped. An RLO/LRO re-ordering attack cannot survive.
- **C1 as raw bytes vs runes**: a validly encoded C1 rune is stripped; a standalone raw `0x80–0x9F` byte is invalid UTF-8, which `strings.Map` decodes as RuneError and replaces with U+FFFD — data, never a control. Mid-sequence `0x80–0x9F` bytes are continuations of a printable rune and stay part of it. Lone high bytes can never be emitted.
- **Malformed UTF-8** → U+FFFD per rune; matches design L17 verbatim.

**Every write-to-terminal path traced:**

1. `View()` (tui.go:220–285) — the only in-program renderer input; bubbletea writes `View()` output plus its own library framing (alt-screen, cursor moves — outside the content contract).
   - Header row tui.go:269: `tuiOneLine(m.session)` → `display` (tui.go:288); session also `validID`-gated at CLI entry (main.go:136).
   - "You:" prompt tui.go:249: `tuiOneLine(t.Prompt)` → `display` (also flattens LF).
   - Reply row tui.go:250: `display(reply)` — covers error text (tui.go:232), faulted/cancelled labels, unconfirmed request echo (tui.go:240), pending state echo (tui.go:242), and the live draft (tui.go:237–238).
   - Archived rows tui.go:245–247: `hermesLine` ([import.go:110–115](../../cmd/arclet/import.go)) applies `display(t.Text)`, and its prefix `"[" + t.Request + "]"` is `hermes:<digits>` by SQL construction (archive columns at import.go:92–94: `'hermes:' || source_id` over a bigint) — no unsanitized bytes exist on this path.
   - Status row tui.go:270: `tuiOneLine(m.status)` → `display`; this is the sink for raw `err.Error()` text (tui.go:87, 106, 128) — including JSON decode errors that can echo one input byte, inert after `display`.
   - Composer tui.go:274–283: renders runes that can only enter via tui.go:180, which applies `display` and folds LF/TAB before insertion.
2. Post-quit direct writes tui.go:25,27 (the only `Fprintf` outside bubbletea): static strings + `session` (validID at main.go:136) + `m.pending` — set either from a locally generated `newID` (main.go:253–257) or from history only after the `validID` gate at tui.go:195 (assignment tui.go:198). `validID` (main.go:259–261) restricts to `[A-Za-z0-9_-]{1,64}` — no escape bytes possible.

**Picker list rendering of untrusted session titles** — sessions have no separate titles; the ID is the label and it is triple-gated: server SQL charset filter `id COLLATE "C" !~ '[^A-Za-z0-9_-]'` (main.go:1199–1202), client `validID` re-check (main.go:240–244), and `display` at render. Injection is impossible by construction.

**Bracketed paste containing `ESC[201~`** — see Minor m1: upstream `detectBracketedPaste` (bubbletea v1.3.10 key_sequences.go:83–118) delivers in-between bytes as inert runes (control bytes included, later stripped by tui.go:180 — so embedded Ctrl-X/Ctrl-C cannot fire shortcuts), but it ends the paste at the **first** embedded `\x1b[201~` and the remainder is re-parsed as keystrokes.

**Existing regression evidence already on the tree:** [tui_test.go:25–27](../../cmd/arclet/tui_test.go) asserts the view contains no `\x1b`, `\u009b`, `\r`, `\a`; tui_test.go:30–41 pins the archive-row shape. Design order 2 extends this to committed/archive/provisional-split/error/draft sinks with OSC BEL/ST, UTF-8 C1, malformed-UTF-8 and C1-continuation cases — the right arms, correctly aimed at content bytes and not at bubbletea's own framing (tui-smoke.py:17–18).

## 4. RED oracle — verified sound on today's tree for the right reason

Claim (L29): at 120×30, reopening `b4-tail` with a 40-line committed reply must show the last line `B4-TAIL-END`; today it cannot.

- Today's `View()` spends a `height-3` budget (tui.go:227) filling the newest turn's reply **from its head** (tui.go:252–264, sequential `strings.Cut` on LF). At 120×30: 27 history rows − 1 "You:" row = 26 reply lines rendered; reply line 40 (`B4-TAIL-END`) is unreachable. The final slice (tui.go:284) keeps the last `height` rows of exactly 1+27+3=30 — no additional clipping, and no path can surface the tail.
- Not a fixture artifact: `B4-TAIL-END` is printable ASCII, so the sanitizer cannot hide it; short lines avoid wrap ambiguity at width 120; the assertion runs on raw PTY output; the driver need not wait on the absent marker for teardown (design says so). The failure today is precisely the head-first fill, and GREEN measures exactly the tail-fill behavior B4 must add.
- Fixture conditions the brief should carry (one is an amendment, A4): the driver must program the PTY winsize to 120×30 via `TIOCSWINSZ` — the donor already does exactly that (tui-smoke.py:60, `struct.pack('HHHH', 30, 120, …)`). Without it, `View()` falls back to 80×24 (tui.go:222–224); the RED would still fire (head-first fill at any size) but the GREEN budget would be measured at the wrong size.
- Choice of tail-visibility as the sole RED is consistent with §3: neutralization already holds, so it cannot be the RED; tail-fill is the one B4 behavior that is cleanly observable and fails today.

## 5. Allowlist, endpoints, smoke contract, fixture/runner, MacBook runtime

- **Impl allowlist = `cmd/arclet/tui.go` only** (L24): the `runTUI` signature and CLI defaults are kept (tui.go:16, CLI entry main.go:148–149); no main.go step; D3 disjointness respected (no `skill/memory/acp` files, no engine edits).
- **Picker uses EXISTING gateway endpoints only** — no new APIs:
  - `GET /sessions?after=` — route main.go:840–842, handler `readSessions` main.go:1192–1214 (50/page cap, cursor charset check), client-side pattern `listSessions` main.go:227–251 (≤50 refusal + validID) to reuse inside tui.go via the same client and `exchange`.
  - `GET /session/{id}` — main.go:847–849 → `readTurns` main.go:1222–1254 (open/reload history).
  - `POST /session/{id}` — main.go:747–838 (create-on-first-send; no placeholder POST needed).
  - `POST …/cancel` and `GET …/live` — main.go:853–871 / 875–880 with clients `cancelTurn` main.go:1581–1589 and `pollLive` main.go:1441–1468. All symbols are in package `main`, reachable from tui.go without touching main.go.
- **Both smokes untouched and their contract preserved** (L21, L24): every asserted marker exists today and survives the proposed rendering changes — `Ready (Enter to send)` (tui.go:203; tui-smoke.py:27), `Submitting...` (tui.go:151; tui-smoke.py:71), `Arclet: Pending` prefix (tui.go:242; tui-smoke.py:75), complete reply rows incl. `Cancelled` (tui.go:236) and `recovered` (preview-smoke.py:1217), exit hints naming the exact request (tui.go:25; preview-smoke.py:90), Ctrl-C exit 0 (tui-smoke.py:81–85), pre-ACK hold (preview-smoke.py:83–94), Stop at `partial 🌈` (preview-smoke.py:1117–1133; PASS receipt at d3c6-full-retry2.log:1114), pending/drained restart and restored read-only reopen (preview-smoke.py:1192–1232). Tail-fill keeps every asserted row visible (all sweep replies are short; the latest-turn unit tests tui_test.go:14–41 keep passing).
- **Runner argv contract = donor, and the wrapper mechanics check out**: donor usage `--manifest | <64-hex digest> [red|green]`, default `red`, real-checkout refusal (run-memory.sh:9–17). Launcher path verified end-to-end: macbook-gate.py stages the runner as `gate.sh` (macbook-gate.py:101–105) and forwards argv (macbook-gate.py:117–121); the default runner execs `scripts/gate.sh "$1" <pgbin> "${@:2}"` (run-fixture.sh:8–10); gate.sh shifts workspace+pgbin (gate.sh:16–17), hashes the transfer manifest, then execs the focused args (gate.sh:31–38) — i.e. the owner forwards literally `bash docs/spikes/2026-11-25-b4/run-tui-polish.sh <digest> <mode>` with both fixture files as `--include`, and does **not** use the launcher's `--red` (that strips `go vet`/`go test` lines, gate.sh:11–13). Donor details to copy: hash the staged `gate.sh` in the wrapper's original path slot (run-memory.sh:41), pin both includes separately (run-memory.sh:8). The D3 freeze/rebind caveat (L26) is correct and required: the transfer recipe walks all of `cmd/`+`internal/`, which the D3 lane shares.
- **PTY python driver on the MacBook gate — yes, stdlib-only**: the donor driver imports only `errno, fcntl, os, pty, re, select, struct, subprocess, termios, time` (tui-smoke.py:2–11), programs the winsize with `fcntl.ioctl(…, TIOCSWINSZ, …)` (tui-smoke.py:60), handles Linux EIO vs macOS `b''` EOF (tui-smoke.py:44–47), bounds every read by deadline, and reaps the child (tui-smoke.py:87–91). `/usr/bin/python3` on macOS provides all of these; no third-party deps, no pexpect. The runner builds the real CLI on the gate host with the pinned toolchain and offline module env (donor pattern run-memory.sh:57–66); dependencies are already in the gate's module cache (gate.sh runs `gofmt`/`go mod verify` today). The new driver must stay in the same stdlib envelope (macOS system python 3.9 syntax ceiling).

## 6. Key bindings — no conflicts; two disclosed residuals

- **Ctrl-O** = `keySI` (0x0F) in bubbletea v1.3.10 (key.go:160–178). No ISIG, flow-control, tmux, or SSH default claims 0x0F; the app owns it in raw mode. Distinct from the kept **Ctrl-X** = `keyCAN` (0x18) exact-ID cancel (tui.go:134–141; design L13 retains it, non-automatic on disconnect).
- **Ctrl-J** = `keyLF` (0x0A) vs **KeyEnter** = `keyCR` (0x0D) — distinct KeyTypes (key.go:160–178), so "Ctrl-J inserts LF, Enter sends" is unambiguous in raw mode. Residual m4: a tty that transmits LF for Enter (non-standard) would insert a linefeed instead of sending; standard terminals send CR and raw mode preserves it. Document-only.
- **Esc** keeps leave-chat / back-out-of-picker (today's quit at tui.go:130–131); bubbletea disambiguates lone Esc from sequences. **Bracketed paste** is on by default (tea.go `Run`, `withoutBracketedPaste == 0` → `enableBracketedPaste`), matching "keep Bubble Tea's default bracketed paste" (L12); "dispatch `KeyMsg.Paste` as data before shortcuts" mirrors upstream's own paste-vs-binding guard (Key.String() bracket-wraps pastes). Paste landing in the composer only (Ctrl-O's ready+empty-draft gate) keeps shortcuts and data from colliding in chat mode.
- Residual m1 below is the one real paste edge (embedded terminator).

## 7. Simplicity — nothing over-built; one optional cut

Every mechanism maps to an existing seam: `display`/`validID`/`exchange`/`liveCursor`/`pollLive`, the `listSessions` request shape, the donor PTY driver, the donor runner. No new dependency, gateway API, config knob, goroutine pattern, or speculative abstraction. State kept in the model is bounded (≤16 turns, one raw live step, viewport scratch — all existing ceilings). Smallest safe cut if wanted: the `r` return-to-page-one shortcut (m6) — PgDn-only paging needs no reverse key; keep it only if it stays a one-line case. The four-space tab expansion (L10) vs today's single space (tui.go:247, 250) is cosmetic churn, acceptable either way.

## Findings

**Blockers:** none.

**Majors:** none.

**Minors:**

- **m1 (amendment A1 — bracketed-paste terminator split).** bubbletea v1.3.10 `detectBracketedPaste` (key_sequences.go:83–118) ends a paste at the first embedded `\x1b[201~`; the remainder is re-parsed as keystrokes. A crafted paste `ESC[200~ <text> ESC[201~ \r` therefore inserts `<text>` and then delivers a real Enter — the draft sends without the user pressing Enter (tui.go:144–157 path). Pre-existing today, upstream-inherent, bounded harm (user-initiated paste, trusted local socket, one visible admission, Ctrl-X can stop it). Amendment: add an order-3 case that pastes text containing a literal `\x1b[201~`; require the no-trailing-key case to produce no POST and no shortcut, and disclose the trailing-`\r` residual in the design (do not attempt to re-filter post-split keys — that is not feasible without dropping bracketed paste, which would cost multiline entry).
- **m2 (amendment A2 — status-row sentinel).** Order 2 (L30) feeds sentinels through committed/archive/provisional/error/draft but not the STATUS row (tui.go:87,106,128 raw `err.Error()` rendered via tui.go:270). Add one gateway-error sentinel asserting the status row stays inert. One fixture line; closes the last untested sink class.
- **m3 (amendment A3 — overlay scoping).** Picker letter shortcuts (`r`, `n`) must be composer text in chat mode. The design implies the scoping (L8 gates Ctrl-O; picker keys listed under the picker bullet) but no arm pins it. Add to order 3: with chat up and a draft present, `r`/`n` insert runes, no picker entry, no new-ID, no request.
- **m4 (disclosure — LF-for-Enter ttys).** See §6. One sentence in the design's compatibility notes suffices; no code change.
- **m5 (bookkeeping — brief pin erratum).** The brief's `tui-polish-design.md` token is 61 hex (dropped `4`); the owner checkpoint's digest (delivery-checkpoint.md:1240) matches the computed file hash. No design change; keep the strict deny-list brief wording that produced v3.
- **m6 (observation — optional cut).** `r` shortcut redundancy; see §7.

**Residual assumptions / not proven by this review:**

- No builds, tests, or gates were run (per brief). The RED-oracle claim is verified by code reading (tui.go:227, 252–264, 284); the RED receipt must still demonstrate the failure reaching the intended assertion. A4 (below) bounds the fixture side.
- Sanitizer byte-class claims rest on Go stdlib semantics plus the existing unit test (tui_test.go:25–27), not on a new run.
- MacBook PTY runnability is evidenced by the donor driver's existing use in the preview sweep, not by executing the new driver.
- Order 4's owner-side unchanged sweep remains an owner gate; this review only confirmed the markers it asserts exist and stay visible.

**Fixture-brief amendments to carry (all cheap):** A1 paste-terminator arm (m1), A2 status-row sentinel (m2), A3 overlay-scoping arm (m3), A4 the RED driver asserts the programmed 120×30 winsize (TIOCSWINSZ, donor tui-smoke.py:60 pattern) so GREEN measures the real viewport budget.

Receipt: this report is the review's only output; its SHA-256 is reported in the dispatch reply's final line.

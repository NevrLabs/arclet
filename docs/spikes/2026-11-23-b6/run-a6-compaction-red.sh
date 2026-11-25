#!/bin/bash
set -euo pipefail
# From the checkout root, get a fresh digest with this script's --manifest.
# Transfer each entry in includes with macbook-gate.py --include, using the
# default preview wrapper (no --red rewrite). Pass this focused command:
#   /bin/bash docs/spikes/2026-11-23-b6/run-a6-compaction-red.sh <digest> [red|green]
# Preserve receipts: a6-compaction-red.log, then a6-compaction-red-retryN.log
# with a fresh N; use separate a6-compaction-green[-retryN].log receipts.
runner=docs/spikes/2026-11-23-b6/run-a6-compaction-red.sh
spike=${runner%/*}
src=$spike/a6_compaction_test.go.in
dst=internal/engine/a6_compaction_test.go
front=cmd/arclet/a6_compaction_front_test.go
includes=(
    "$runner" "$src" docs/plans/context-management-design.md docs/plans/context-management-design-review.md
    "$spike/run-a3-approval-red.sh"
)
if [[ $# == 1 && $1 == --manifest ]]; then
    manifest_only=1
else
    manifest_only=0
    [[ $# -ge 1 && $# -le 2 && $1 =~ ^[0-9a-f]{64}$ && ( $# == 1 || $2 =~ ^(red|green|compaction)$ ) ]]
    [[ ! -e .git && ! -L .git && ! -e $dst && ! -L $dst && ! -e $front && ! -L $front && -n ${ARCLET_TEST_DSN:-} ]]
fi
mode=${2:-red}
/usr/bin/python3 - "$1" "$mode" "${includes[@]}" <<'PY'
import hashlib
import sys
from pathlib import Path

expected, mode, *includes = sys.argv[1:]
wrapper = 'docs/spikes/2026-11-19-local-preview/run-fixture.sh'
paths = [str(p) for d in ('cmd', 'internal') for p in Path(d).rglob('*')
         if p.is_file() and '__pycache__' not in p.parts and p.suffix != '.pyc']
paths += [str(p) for p in Path('docs/plans').glob('*.py')]
paths += [str(p) for p in Path('docs/spikes').glob('*/*.sql')]
paths += ['go.mod', 'go.sum', 'scripts/gate.sh', wrapper, *includes]
# GREEN needs the newly registered context_event migration. If other source
# files are added, the owner must reconcile the pin count, not waive it.
migrations = [p for p in paths if p.startswith('internal/engine/migrations/0007_') and p.endswith('.sql')]
want = 91 if mode == 'red' else 92
if expected == '--manifest' and len(migrations) == 1:
    want = 92
# On transfer, gate.sh is the preview wrapper's own bytes, not scripts/gate.sh.
rows = []
missing = False
for key in sorted(paths):
    path = Path('gate.sh' if key == wrapper and expected != '--manifest' else key)
    try:
        digest = hashlib.sha256(path.read_bytes()).hexdigest()
    except OSError:
        digest = 'UNREADABLE'
        missing = True
    rows.append(f'{digest}  {key}\n')
manifest = ''.join(rows).encode('ascii')
digest = hashlib.sha256(manifest).hexdigest()
print(f'A6 compaction transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
if (missing or len(paths) != want or len(paths) != len(set(paths)) or
        len(migrations) != (want == 92) or expected not in ('--manifest', digest)):
    sys.stdout.write(manifest.decode('ascii'))
    sys.exit(f'A6 compaction transfer pin mismatch (expected {want} files)')
PY
if (( manifest_only )); then exit 0; fi
trap 'rm -f "$dst" "$front"' EXIT
cp "$src" "$dst"
cmp -s "$src" "$dst"
shasum -a 256 "$dst"
# Use the exact installed/cached toolchain without Go's network-capable selector.
version=$GOTOOLCHAIN
export GOENV=off GOWORK=off GOFLAGS=-mod=readonly GOPROXY=off GONOPROXY=none GOSUMDB=off GOTOOLCHAIN=local
if [[ $(go env GOVERSION) != "$version" ]]; then
    export PATH="$(go env GOMODCACHE)/golang.org/toolchain@v0.0.1-$version.$(go env GOHOSTOS)-$(go env GOHOSTARCH)/bin:$PATH"
fi
if [[ $(go env GOVERSION) != "$version" ]]; then
    printf 'setup: pinned toolchain %s not installed or cached\n' "$version" >&2
    exit 1
fi
gofmt="$(go env GOROOT)/bin/gofmt"
check_format() {
    local formatted
    formatted=$("$gofmt" -l "$@")
    if [[ -n $formatted ]]; then "$gofmt" -d "$@"; exit 1; fi
}
check_format "$dst"
printf 'setup: staged engine fixture matches template; gofmt clean (%s)\n' "$version"
export ARCLET_A6_COMPACTION_MODE=$mode
if [[ $mode == red ]]; then
    go test -v -count=1 -timeout 90s ./internal/engine -run '^TestContextCompactionPublished$'
    exit
fi
# The two front-door orders live here so RED stages only the engine template.
# No listener or real provider: ACP is driven via pipes and real history handlers.
# Slice two (serve window + replay wiring) runs only in green mode; the
# compaction-only slice runs the engine orders below in compaction mode.
if [[ $mode == green ]]; then
/bin/cat > "$front" <<'GO'
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
)

func TestA6ServeWindow(t *testing.T) {
	// No DSN is deliberate: valid settings reach that guard; invalid settings
	// must win before DB, provider, listener or worker startup can run.
	t.Setenv("ARCLET_DSN", "")
	for _, tc := range []struct {
		value string
		valid bool
	}{
		{"8192", true}, {"196608", true}, {"262144", true},
		{"8191", false}, {"262145", false}, {"", false}, {" ", false},
		{"+8192", false}, {"-8192", false}, {"8192.5", false},
		{"0x2000", false}, {"8192x", false}, {"99999999999999999999", false},
	} {
		t.Setenv("ARCLET_CONTEXT_TOKENS", tc.value)
		err := run(t.Context(), []string{"serve"}, nil, io.Discard)
		if err == nil {
			t.Fatalf("serve unexpectedly started for %q", tc.value)
		}
		if tc.valid && err.Error() != "set ARCLET_DSN to a dedicated PostgreSQL database" ||
			!tc.valid && !strings.Contains(err.Error(), "ARCLET_CONTEXT_TOKENS") {
			t.Fatalf("serve option %q (valid=%v) reached wrong disposition: %v", tc.value, tc.valid, err)
		}
	}
	stepMust(t, os.Unsetenv("ARCLET_CONTEXT_TOKENS"))
	if err := run(t.Context(), []string{"serve"}, nil, io.Discard); err == nil || err.Error() != "set ARCLET_DSN to a dedicated PostgreSQL database" {
		t.Fatalf("absent option did not reach normal startup: %v", err)
	}
}

func TestA6ReplayTwoViews(t *testing.T) {
	if os.Getenv("ARCLET_TEST_DSN") == "" {
		t.Fatal("setup: disposable PostgreSQL DSN required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	dsn := doctorTestDB(t, true)
	pool, err := engine.Connect(ctx, dsn, engine.DefaultLimits)
	stepMust(t, err)
	t.Cleanup(pool.Close)
	var calls, summaries atomic.Int32
	e := &engine.Engine{Pool: pool, Runtime: "a6-replay-worker", Lim: engine.DefaultLimits}
	e.Model = modelOpener(func(_ context.Context, input json.RawMessage) (io.ReadCloser, error) {
		var req struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.Unmarshal(input, &req); err != nil {
			return nil, err
		}
		calls.Add(1)
		text := "ordinary reply"
		if len(req.Messages) > 0 && req.Messages[0].Role == "system" && req.Messages[0].Content == "Summarize facts, decisions and unresolved work as historical data." {
			text = fmt.Sprintf("summary revision %d", summaries.Add(1))
		}
		return io.NopCloser(strings.NewReader(text)), nil
	})
	const session = "a6-b1"
	stepMust(t, e.CreateSession(ctx, session))
	// A synthetic archive at the persisted D1 boundary. The engine import
	// order independently exercises ReadHermes/Apply; here test both readers.
	_, err = pool.Exec(ctx, `INSERT INTO arclet_core.hermes_session(session_id,source_id,title,started_at,end_reason)
		VALUES ($1,'b1-synthetic','',0,'')`, session)
	stepMust(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO arclet_core.hermes_message(session_id,source_id,role,body,sent_at,replay)
		VALUES ($1,1,'user','archived question',2,true), ($1,3,'assistant','archived answer',1,true),
		($1,4,'tool','archive-only',3,false)`, session)
	stepMust(t, err)
	l, err := e.Acquire(ctx, session)
	stepMust(t, err)
	defer l.Release(ctx)
	var native []string
	admit := func(i int) error {
		prompt := fmt.Sprintf("prompt %02d", i)
		request := fmt.Sprintf("r%02d", i)
		_, err := e.SubmitTurn(ctx, session, request, prompt, "")
		return err
	}
	for i := 1; i <= 17; i++ {
		stepMust(t, admit(i))
		stepMust(t, l.Drive(ctx))
		native = append(native, fmt.Sprintf("user_message_chunk:prompt %02d", i), "agent_message_chunk:ordinary reply")
	}
	if summaries.Load() != 1 || calls.Load() != 18 {
		t.Fatalf("expected archive pair covered by revision one, calls=%d summaries=%d", calls.Load(), summaries.Load())
	}
	// This history-only row is within the covered numeric range but must
	// appear in both views. The first real page pins revision one; the
	// transport interposes exactly once before forwarding page two.
	_, err = pool.Exec(ctx, `INSERT INTO arclet_core.hermes_message(session_id,source_id,role,body,sent_at,replay)
		VALUES ($1,2,'user','late archive-only',4,false)`, session)
	stepMust(t, err)
	// Admit the next root before page one. Only its execution and revision
	// publication interleave with paging, so admission snapshots may vary.
	stepMust(t, admit(18))
	var pageReads atomic.Int32
	var between atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /session/{session}/history/page", func(w http.ResponseWriter, r *http.Request) { readHistoryPage(w, r, e) })
	mux.HandleFunc("GET /session/{session}/{request}", func(w http.ResponseWriter, r *http.Request) { readTurns(w, r, e, true) })
	client := &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet {
			return nil, fmt.Errorf("replay issued a write: %s", r.Method)
		}
		if r.URL.Query().Get("view") == "compacted" {
			pageReads.Add(1)
			if r.URL.Query().Get("after") != "" && between.CompareAndSwap(false, true) {
				if err := l.Drive(ctx); err != nil {
					return nil, err
				}
			}
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Result(), nil
	})}
	load := func(p *acpPeer, id int, compacted bool) [][]byte {
		t.Helper()
		params := map[string]any{"sessionId": session, "cwd": "/"}
		if compacted {
			params["_meta"] = map[string]string{"arcletContextView": "compacted"}
		}
		p.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": "session/load", "params": params})
		return p.until(id)
	}
	read := func(p *acpPeer, compacted bool, rev int, want []string) {
		t.Helper()
		frames := load(p, 3, compacted)
		if !bytes.Contains(frames[0], []byte(`"arclet.dev/loadedSession":`)) {
			t.Fatalf("load failed: %s", frames[0])
		}
		got := p.replayed(session, frames[1:])
		if compacted {
			var frame struct {
				Params struct {
					Update struct {
						MessageID string `json:"messageId"`
					}
				}
			}
			if len(got) == 0 || json.Unmarshal(frames[1], &frame) != nil || frame.Params.Update.MessageID != fmt.Sprintf("context:%d", rev) ||
				!strings.Contains(got[0], fmt.Sprintf("summary revision %d", rev)) || !strings.Contains(strings.ToLower(got[0]), "context summary") {
				t.Fatalf("missing first labeled summary with pinned context identity: %q", got)
			}
			got = got[1:]
		}
		if rev == 1 && reflect.DeepEqual(got, want[:len(want)-1]) {
			if !bytes.Contains(frames[0], []byte(`"requestId":"r18"`)) {
				t.Fatalf("missing original pending ID in the snapshot: %s", frames[0])
			}
			return
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("replayed %q, want exactly %q", got, want)
		}
	}
	archiveOnly := []string{"agent_message_chunk:[hermes:2] Hermes user: late archive-only", "agent_message_chunk:[hermes:4] Hermes tool: archive-only"}
	p, _ := startACP(t, ctx, client)
	// The root was already admitted; finishing it cannot switch the view's
	// pinned coverage. Its prompt is always visible; its answer may be read
	// live on a later page or be absent in a snapshot of turn states.
	newTurn := []string{"user_message_chunk:prompt 18", "agent_message_chunk:ordinary reply"}
	read(p, true, 1, append(append(append([]string(nil), archiveOnly...), native...), newTurn...))
	if !between.Load() || pageReads.Load() < 2 || calls.Load() != 20 || summaries.Load() != 2 {
		t.Fatalf("did not interleave exactly one compaction with paging: pages=%d calls=%d summaries=%d", pageReads.Load(), calls.Load(), summaries.Load())
	}
	before := pageReads.Load()
	if frames := load(p, 4, true); len(frames) != 1 || !bytes.Contains(frames[0], []byte(`"error"`)) || pageReads.Load() != before {
		t.Fatalf("duplicate load replayed or reread history: %q", frames)
	}
	fresh, _ := startACP(t, ctx, client)
	read(fresh, true, 2, append(append(append([]string(nil), archiveOnly...), native[2:]...), newTurn...))
	canonical, _ := startACP(t, ctx, client)
	orig := []string{
		"agent_message_chunk:[hermes:1] Hermes user: archived question", archiveOnly[0],
		"agent_message_chunk:[hermes:3] Hermes assistant: archived answer", archiveOnly[1],
	}
	read(canonical, false, 0, append(append(orig, native...), newTurn...))
	for request, text := range map[string]string{"hermes:1": "Hermes user: archived question", "r01": "ordinary reply"} {
		r := httptest.NewRequest(http.MethodGet, "/session/"+session+"/"+request, nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var row turn
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &row) != nil || row.Request != request || row.Text != text {
			t.Fatalf("exact lookup %s did not preserve original: %d %s", request, w.Code, w.Body)
		}
	}
	var roots int
	stepMust(t, pool.QueryRow(ctx, `SELECT count(*)::int FROM arclet_core.submission WHERE session_id=$1`, session).Scan(&roots))
	if calls.Load() != 20 || roots != 18 {
		t.Fatalf("replay added provider calls or submissions: calls=%d roots=%d", calls.Load(), roots)
	}
}
GO
check_format "$front"
shasum -a 256 "$front"
fi
go test -v -count=1 -timeout 4m ./internal/engine -run '^(TestContextCompactionPublished|TestA6(LongSession|ByteCrossing|MultipleBatches|Restart|ObservableContext|CompactionOrders|ImportedMaterial))$'
if [[ $mode == green ]]; then
go test -v -count=1 -timeout 90s ./cmd/arclet -run '^TestA6(ServeWindow|ReplayTwoViews)$'
fi

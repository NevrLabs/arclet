#!/bin/bash
set -euo pipefail
# From the checkout root, get a fresh digest with this script's --manifest.
# Transfer each entry in includes with macbook-gate.py --include, using the
# default preview wrapper (no --red rewrite). Pass this focused command:
#   /bin/bash docs/spikes/2026-11-23-b6/run-a10-image-red.sh <digest> [red|green]
# Keep a10-image-red.log and a10-image-green.log; use fresh -retryN receipts.
# M3/G1 UNRUN prerequisite, not a test: qualify promptCapabilities.image and
# embeddedContext, the raw union and image/resource replay with acp-go-sdk
# v0.20.0 and a disposable peer before enabling either kind. G2 real-route
# qualification is separate; the GREEN HTTP endpoint below is fixture-only.
runner=docs/spikes/2026-11-23-b6/run-a10-image-red.sh
spike=${runner%/*}
src=$spike/a10_image_test.go.in
dst=internal/engine/a10_image_test.go
binding=internal/engine/a10_image_profile_test.go
bridge=cmd/arclet/a10_image_test.go
adapter=internal/openai/a10_image_test.go
includes=(
    "$runner" "$src" docs/plans/image-input-design.md docs/plans/image-input-design-review.md
    "$spike/run-a8-subagent-red.sh"
)
if [[ $# == 1 && $1 == --manifest ]]; then
    manifest_only=1
else
    manifest_only=0
    [[ $# -ge 1 && $# -le 2 && $1 =~ ^[0-9a-f]{64}$ && ( $# == 1 || $2 =~ ^(red|green)$ ) ]]
    [[ ! -e .git && ! -L .git && -n ${ARCLET_TEST_DSN:-} ]]
    for file in "$dst" "$binding" "$bridge" "$adapter"; do
        [[ ! -e $file && ! -L $file ]]
    done
fi
mode=${2:-red}
/usr/bin/python3 - "$1" "${includes[@]}" <<'PY'
import hashlib
import sys
from pathlib import Path

expected, *includes = sys.argv[1:]
wrapper = 'docs/spikes/2026-11-19-local-preview/run-fixture.sh'
paths = [str(p) for d in ('cmd', 'internal') for p in Path(d).rglob('*')
         if p.is_file() and '__pycache__' not in p.parts and p.suffix != '.pyc']
paths += [str(p) for p in Path('docs/plans').glob('*.py')]
paths += [str(p) for p in Path('docs/spikes').glob('*/*.sql')]
paths += ['go.mod', 'go.sum', 'scripts/gate.sh', wrapper, *includes]
# A10 uses existing task input, inbox and context_event storage; no migration.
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
print(f'A10 image transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
if missing or len(paths) != want or len(paths) != len(set(paths)) or expected not in ('--manifest', digest):
    sys.stdout.write(manifest.decode('ascii'))
    sys.exit(f'A10 image transfer pin mismatch (expected {want} files)')
PY
if (( manifest_only )); then exit 0; fi
trap 'rm -f "$dst" "$binding" "$bridge" "$adapter"' EXIT
cp "$src" "$dst"
cmp -s "$src" "$dst"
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
check_stage() {
    local file formatted
    for file in "$@"; do
        shasum -a 256 "$file"
        formatted=$("$gofmt" -l "$file")
        if [[ -n $formatted ]]; then "$gofmt" -d "$file"; return 1; fi
    done
    printf 'setup: staged A10 fixture sources gofmt clean (%s)\n' "$version"
}
export ARCLET_A10_IMAGE_MODE=$mode
if [[ $mode == red ]]; then
    check_stage "$dst"
    go test -v -count=1 -timeout 90s ./internal/engine -run '^TestA10AdmittedImagePersists$'
    exit
fi

# GREEN-only Go binding: the design fixes the profile fields, not Go names.
# This is the proposed config seam; if renamed, re-pin this binding rather than
# mocking admission or modifying the F1 oracle. No new source file is required
# in the product to implement the seam.
/bin/cat > "$binding" <<'GO_ENGINE'
package engine

import "testing"

func init() {
	a10Configure = func(_ *testing.T, e *Engine) {
		e.InputProfile = &InputProfile{
			Version:  1,
			Endpoint: "http://127.0.0.1:1/v1/chat/completions",
			Model:    "a10-fixture",
			Wire:     "chat_parts_v1",
			Image:    true,
			TextFile: true,
		}
	}
}
GO_ENGINE

/bin/cat > "$bridge" <<'GO_BRIDGE'
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/jackc/pgx/v5/pgxpool"
)

const a10PNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"
const a10Reply = "fixture reply"

type a10Block map[string]any

func a10Text(s string) a10Block { return a10Block{"type": "text", "text": s} }
func a10Image(s string) a10Block {
	return a10Block{"type": "image", "mimeType": "image/png", "data": s}
}

func a10File(s string) a10Block {
	return a10Block{"type": "resource", "resource": a10Block{"uri": "file:///ignored.txt", "mimeType": "text/plain", "text": s}}
}

func a10Marshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	stepMust(t, err)
	return b
}

func a10PaddedPNG(t *testing.T, size int) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(a10PNG)
	stepMust(t, err)
	end := len(raw) - 12
	out := append([]byte(nil), raw[:end]...)
	out = binary.BigEndian.AppendUint32(out, uint32(size-len(raw)-12))
	chunk := len(out)
	out = append(out, "arCl"...)
	out = append(out, make([]byte, size-len(raw)-12)...)
	out = binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out[chunk:]))
	out = append(out, raw[end:]...)
	return base64.StdEncoding.EncodeToString(out)
}

func a10Dimensions(t *testing.T, width, height int) a10Block {
	t.Helper()
	var encoded bytes.Buffer
	stepMust(t, png.Encode(&encoded, image.NewGray(image.Rect(0, 0, width, height))))
	return a10Image(base64.StdEncoding.EncodeToString(encoded.Bytes()))
}

type a10Gateway struct {
	ctx      context.Context
	db       *pgxpool.Pool
	client   *http.Client
	mu       sync.Mutex
	calls    [][]byte
	posts    atomic.Int32
	pages    atomic.Int32
	postBody atomic.Pointer[[]byte]
	postCode atomic.Int32
}

// The real serve command owns the admission handler and worker. A private
// Unix socket and a loopback SSE recorder are the only fixture transports.
func a10GatewaySetup(t *testing.T, profile string, status int, window ...int) *a10Gateway {
	t.Helper()
	if os.Getenv("ARCLET_TEST_DSN") == "" {
		t.Fatal("setup: disposable PostgreSQL DSN required")
	}
	dsn := doctorTestDB(t, true)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	db, err := engine.Connect(ctx, dsn, engine.DefaultLimits)
	stepMust(t, err)
	t.Cleanup(db.Close)
	g := &a10Gateway{ctx: ctx, db: db}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		g.mu.Lock()
		g.calls = append(g.calls, body)
		g.mu.Unlock()
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"fixture reply\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(provider.Close)
	// Keep the socket path short even under a long macOS TMPDIR.
	home, err := os.MkdirTemp("/tmp", "a10-")
	stepMust(t, err)
	t.Cleanup(func() { os.RemoveAll(home) })
	endpoint := provider.URL + "/v1/chat/completions"
	t.Setenv("ARCLET_HOME", home)
	t.Setenv("ARCLET_DSN", dsn)
	t.Setenv("ARCLET_ENDPOINT", endpoint)
	t.Setenv("ARCLET_MODEL", "a10-fixture")
	t.Setenv("ARCLET_PROVIDER_SECRET", "")
	t.Setenv("ARCLET_SKILL", "")
	t.Setenv("ARCLET_WORKSPACE", "")
	for _, key := range []string{"ARCLET_CONTEXT_TOKENS", "ARCLET_MODEL_INPUT_PROFILE"} {
		if value, set := os.LookupEnv(key); set {
			t.Setenv(key, value)
			stepMust(t, os.Unsetenv(key))
		}
	}
	if len(window) != 0 {
		t.Setenv("ARCLET_CONTEXT_TOKENS", strconv.Itoa(window[0]))
	}
	if profile != "missing" {
		t.Setenv("ARCLET_MODEL_INPUT_PROFILE", string(a10Marshal(t, a10Block{
			"version": 1, "endpoint": endpoint, "model": "a10-fixture", "wire": "chat_parts_v1",
			"image": profile == "image" || profile == "both", "text_file": profile == "file" || profile == "both",
		})))
	}
	done := make(chan struct{})
	var serveErr error
	go func() {
		defer close(done)
		serveErr = databaseCommand(ctx, "serve", "", nil)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
			if serveErr != nil {
				t.Error(serveErr)
			}
		case <-time.After(7 * time.Second):
			t.Error("fixture gateway did not stop")
		}
	})
	client, err := gatewayClient()
	stepMust(t, err)
	client.Timeout = 5 * time.Second
	t.Cleanup(client.CloseIdleConnections)
	for {
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://arclet/status", nil)
		stepMust(t, err)
		if res, err := client.Do(r); err == nil {
			res.Body.Close()
			if res.StatusCode != http.StatusOK {
				t.Fatalf("gateway readiness status %d", res.StatusCode)
			}
			break
		}
		select {
		case <-done:
			t.Fatalf("gateway exited during setup: %v", serveErr)
		case <-ctx.Done():
			t.Fatal("gateway did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	g.client = &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost && strings.Count(r.URL.Path, "/") == 2 {
			g.posts.Add(1)
			body, err := io.ReadAll(r.Body)
			r.Body.Close()
			if err != nil {
				return nil, err
			}
			g.postBody.Store(&body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			res, err := client.Do(r)
			if err == nil {
				g.postCode.Store(int32(res.StatusCode))
			}
			return res, err
		}
		if strings.HasSuffix(r.URL.Path, "/history/page") {
			g.pages.Add(1)
		}
		return client.Do(r)
	})}
	return g
}

func (g *a10Gateway) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	stepMust(t, g.db.QueryRow(g.ctx, sql, args...).Scan(&n))
	return n
}

func (g *a10Gateway) recorded() [][]byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([][]byte(nil), g.calls...)
}

func a10Frame(id int, session string, blocks []a10Block) a10Block {
	return a10Block{"jsonrpc": "2.0", "id": id, "method": "session/prompt", "params": a10Block{"sessionId": session, "prompt": blocks}}
}

func a10Response(t *testing.T, p *acpPeer, id int, reason string) [][]byte {
	t.Helper()
	frames := p.until(id)
	var out struct {
		Result struct{ StopReason string }
		Error  *struct {
			Data struct{ Reason string }
		}
	}
	stepMust(t, json.Unmarshal(frames[0], &out))
	if reason == "" {
		if out.Error != nil || out.Result.StopReason != "end_turn" {
			t.Fatal("expected successful end_turn response")
		}
	} else if out.Error == nil || out.Error.Data.Reason != reason {
		t.Fatalf("expected correlated ACP refusal %s", reason)
	}
	return frames
}

func (g *a10Gateway) noWork(t *testing.T) {
	t.Helper()
	for _, table := range []string{"submission", "task", "entry", "outbox", "attempt", "intent"} {
		if n := g.count(t, "SELECT count(*)::int FROM arclet_core."+table); n != 0 {
			t.Fatalf("refusal created %d rows in %s", n, table)
		}
	}
	if len(g.recorded()) != 0 {
		t.Fatal("refusal opened provider")
	}
}

func a10WireParts(t *testing.T, body []byte) []json.RawMessage {
	t.Helper()
	var wire struct {
		Model    string
		Stream   bool
		Messages []struct {
			Role    string
			Content json.RawMessage
		}
	}
	stepMust(t, json.Unmarshal(body, &wire))
	if wire.Model != "a10-fixture" || !wire.Stream || len(wire.Messages) == 0 {
		t.Fatal("missing streaming route or messages")
	}
	last := wire.Messages[len(wire.Messages)-1]
	if last.Role != "user" {
		t.Fatal("last message is not user")
	}
	var parts []json.RawMessage
	stepMust(t, json.Unmarshal(last.Content, &parts))
	return parts
}

// F2: same image with and without authority, independently gated files,
// stale gateway hints, correlated typed status, and a text turn after refusal.
func TestA10AdvertisedAdmission(t *testing.T) {
	for _, tc := range []struct {
		name, profile, reason string
		file, stale           bool
	}{
		{"image", "image", "", false, false},
		{"no_advertisement", "missing", "input_unsupported", false, false},
		{"explicit_false", "false", "input_unsupported", false, false},
		{"stale_positive", "missing", "input_unsupported", false, true},
		{"file", "file", "", true, false},
		{"image_does_not_authorize_file", "image", "input_unsupported", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := a10GatewaySetup(t, tc.profile, http.StatusOK)
			client := g.client
			if tc.stale {
				client = &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/model/input-capabilities" {
						return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
							Body: io.NopCloser(strings.NewReader(`{"image":true,"text_file":false}`))}, nil
					}
					return g.client.Do(r)
				})}
			}
			p, session := startACP(t, g.ctx, client)
			const file = "exact file body\n"
			part := a10Image(a10PNG)
			if tc.file {
				part = a10File(file)
			}
			p.write(a10Frame(3, session, []a10Block{a10Text("left"), part, a10Text("right")}))
			a10Response(t, p, 3, tc.reason)
			if tc.reason != "" {
				g.noWork(t)
				if tc.stale && (g.posts.Load() != 1 || g.postCode.Load() != http.StatusUnprocessableEntity) {
					t.Fatal("stale hint did not reach authoritative 422 refusal")
				}
				p.write(a10Frame(4, session, []a10Block{a10Text("plain control")}))
				a10Response(t, p, 4, "")
				calls := g.recorded()
				if len(calls) != 1 || !bytes.Contains(calls[0], []byte(`"content":"plain control"`)) {
					t.Fatal("text turn after refusal did not retain the string wire shape")
				}
				return
			}
			calls := g.recorded()
			if len(calls) != 1 || g.posts.Load() != 1 || g.postCode.Load() != http.StatusAccepted {
				t.Fatal("expected one admission POST and one provider POST")
			}
			parts := a10WireParts(t, calls[0])
			want := []string{`{"type":"text","text":"left"}`, `{"type":"image_url","image_url":{"url":"data:image/png;base64,` + a10PNG + `"}}`, `{"type":"text","text":"right"}`}
			if tc.file {
				want[1] = `{"type":"text","text":"Attached text file (data):\nexact file body\n"}`
			}
			if len(parts) != len(want) {
				t.Fatalf("provider parts = %d, want %d", len(parts), len(want))
			}
			for i, part := range parts {
				var got, expected a10Block
				stepMust(t, json.Unmarshal(part, &got))
				stepMust(t, json.Unmarshal([]byte(want[i]), &expected))
				if !bytes.Equal(a10Marshal(t, got), a10Marshal(t, expected)) {
					t.Fatalf("provider part %d differs from ordered projection", i)
				}
			}
		})
	}
}

// F3/M2: actual frame and private body, not estimates of those envelopes.
// This caption can exceed A6's mandatory budget after escaping; the admission
// oracle here is the 202 + durable root, not the eventual model response.
func TestA10FrameHeadroom(t *testing.T) {
	g := a10GatewaySetup(t, "image", http.StatusOK)
	p, session := startACP(t, g.ctx, g.client)
	image := a10PaddedPNG(t, 16384)
	caption := strings.Repeat("\x01", 16384)
	frame := a10Frame(10003, session, []a10Block{a10Text(caption), a10Image(image)})
	if size := len(a10Marshal(t, frame)) + 1; size != 120352 || 131072-size != 10720 {
		t.Fatalf("setup: legal ACP frame=%d, want 120352/131072 bytes including newline", size)
	}
	p.write(frame)
	p.until(10003) // correlated terminal RPC outcome; framing failure gives EOF
	body := g.postBody.Load()
	if g.posts.Load() != 1 || g.postCode.Load() != http.StatusAccepted || body == nil || len(*body) > 131072 {
		t.Fatal("120352-byte input did not produce one bounded acknowledged admission")
	}
	var post map[string]json.RawMessage
	stepMust(t, json.Unmarshal(*body, &post))
	if len(post) != 3 || string(post["parts_version"]) != "1" || len(post["request"]) == 0 || post["prompt"] != nil {
		t.Fatal("private POST must carry request and versioned parts without a duplicated caption")
	}
	var parts []a10Block
	stepMust(t, json.Unmarshal(post["parts"], &parts))
	if len(parts) != 2 || parts[0]["text"] != caption || parts[1]["data"] != image {
		t.Fatal("bridge stripped or rewrote the maximum legal payload")
	}
	if n := g.count(t, `SELECT count(*)::int FROM arclet_core.submission s JOIN arclet_core.task t ON t.id=s.task_id
		WHERE s.session_id=$1 AND t.input->'parts'->1->>'data'=$2`, session, image); n != 1 {
		t.Fatal("maximum legal payload did not commit exactly once")
	}
}

func TestA10BoundsAndAtomicRefusal(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		blocks       []a10Block
	}{
		{"one_decoded_byte_over", "input_too_large", []a10Block{a10Image(a10PaddedPNG(t, 16385))}},
		// Oversized and invalid: a decoder-first refusal returns input_invalid
		// instead. This pins guard precedence; it is not an allocation profile.
		{"encoded_bound_before_decode", "input_too_large", []a10Block{a10Image(strings.Repeat("!", 21852))}},
		{"aggregate_one_over", "input_too_large", []a10Block{a10Image(a10PaddedPNG(t, 16384)), a10File("x")}},
		{"too_many_attachments", "input_too_large", []a10Block{a10Image(a10PNG), a10Image(a10PNG), a10Image(a10PNG), a10Image(a10PNG), a10Image(a10PNG)}},
		{"axis_over", "input_too_large", []a10Block{a10Dimensions(t, 2049, 1)}},
		{"pixels_over", "input_too_large", []a10Block{a10Dimensions(t, 1024, 1025)}},
		{"invalid_last_block", "input_invalid", []a10Block{a10Image(a10PNG), a10Image("!")}},
		{"wrong_mime", "input_invalid", []a10Block{{"type": "image", "mimeType": "image/jpeg", "data": a10PNG}}},
		{"reference", "input_invalid", []a10Block{{"type": "image", "mimeType": "image/png", "uri": "file:///ignore.png"}}},
		{"capability_smuggling", "input_invalid", []a10Block{{"type": "image", "mimeType": "image/png", "data": a10PNG, "image": true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := a10GatewaySetup(t, "both", http.StatusOK)
			p, session := startACP(t, g.ctx, g.client)
			if len(a10Marshal(t, a10Frame(3, session, tc.blocks)))+1 >= 131072 {
				t.Fatal("setup: admission refusal vector must fit ACP frame")
			}
			p.write(a10Frame(3, session, tc.blocks))
			a10Response(t, p, 3, tc.reason)
			g.noWork(t)
			p.write(a10Frame(4, session, []a10Block{a10Text("after refusal")}))
			a10Response(t, p, 4, "")
		})
	}
	// M-A2 (conformance-v6): each one-past refusal above has its at-limit arm
	// admitted exactly once, so an off-by-one tightening also fails.
	for _, tc := range []struct {
		name   string
		blocks []a10Block
	}{
		{"attachments_at_limit", []a10Block{a10Image(a10PNG), a10Image(a10PNG), a10Image(a10PNG), a10Image(a10PNG)}},
		{"axis_at_limit", []a10Block{a10Dimensions(t, 2048, 1)}},
		{"pixels_at_limit", []a10Block{a10Dimensions(t, 1024, 1024)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := a10GatewaySetup(t, "both", http.StatusOK)
			p, session := startACP(t, g.ctx, g.client)
			p.write(a10Frame(3, session, tc.blocks))
			a10Response(t, p, 3, "")
			if n := g.count(t, `SELECT count(*)::int FROM arclet_core.submission s JOIN arclet_core.task t ON t.id=s.task_id
				WHERE s.session_id=$1 AND (SELECT count(*) FROM jsonb_array_elements(t.input->'parts') e WHERE e->>'type'='image')=$2`, session, len(tc.blocks)); n != 1 {
				t.Fatalf("at-limit admission committed %d times, want 1", n)
			}
		})
	}
	t.Run("oversize_frame_is_not_a_typed_refusal", func(t *testing.T) {
		g := a10GatewaySetup(t, "image", http.StatusOK)
		// Before handshake: the frame bound is enforced before RPC dispatch.
		frame := a10Marshal(t, a10Frame(3, "unused", []a10Block{a10Image(strings.Repeat("A", 131072))}))
		var out bytes.Buffer
		err := runACP(g.ctx, g.client, bytes.NewReader(append(frame, '\n')), &out, io.Discard)
		if err == nil || err.Error() != "ACP frame exceeds 128 KiB" || out.Len() != 0 || g.posts.Load() != 0 {
			t.Fatal("oversized frame must close stdio without an admission POST or typed RPC refusal")
		}
		g.noWork(t)
	})
}

// F4: load a completed attachment turn across the native page boundary with
// a fresh peer. A disabled advertisement cannot suppress canonical replay.
func TestA10CanonicalReplayOnce(t *testing.T) {
	g := a10GatewaySetup(t, "image", http.StatusOK)
	p, session := startACP(t, g.ctx, g.client)
	for i := 3; i < 11; i++ {
		p.write(a10Frame(i, session, []a10Block{a10Text("plain history control")}))
		a10Response(t, p, i, "")
	}
	p.write(a10Frame(11, session, []a10Block{a10Text("left"), a10Image(a10PNG), a10Text("right")}))
	live := a10Response(t, p, 11, "")
	if bytes.Contains(bytes.Join(live, nil), []byte(a10PNG)) {
		t.Fatal("image leaked into live output")
	}
	var request string
	stepMust(t, g.db.QueryRow(g.ctx, `SELECT s.request_id FROM arclet_core.submission s JOIN arclet_core.task t ON s.task_id=t.id
		WHERE s.session_id=$1 AND t.input->>'prompt'=$2 AND t.result->>'text'=$3`, session, "left\nright", a10Reply).Scan(&request))
	// Hold the lease so this acknowledged admission cannot start before Stop.
	const cancelled = "a10-cancelled"
	readOnly := &engine.Engine{Pool: g.db, Lim: engine.DefaultLimits} // no model or input profile
	owner := &engine.Engine{Pool: g.db, Runtime: "a10-hold-cancelled", Lim: engine.DefaultLimits}
	lease, err := owner.Acquire(g.ctx, session)
	for errors.Is(err, engine.ErrLeaseHeld) && g.ctx.Err() == nil {
		time.Sleep(10 * time.Millisecond)
		lease, err = owner.Acquire(g.ctx, session)
	}
	stepMust(t, err)
	defer lease.Release(g.ctx)
	post := a10Marshal(t, a10Block{"request": cancelled, "parts_version": 1, "parts": []a10Block{a10Image(a10PNG)}})
	r, err := http.NewRequestWithContext(g.ctx, http.MethodPost, "http://arclet/session/"+session, bytes.NewReader(post))
	stepMust(t, err)
	r.Header.Set("Content-Type", "application/json")
	res, err := g.client.Do(r)
	stepMust(t, err)
	res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		t.Fatal("cancelled-turn control did not admit")
	}
	stepMust(t, owner.Cancel(g.ctx, session, cancelled))
	if n := g.count(t, `SELECT count(*)::int FROM arclet_core.submission s JOIN arclet_core.task t ON t.id=s.task_id
		WHERE s.session_id=$1 AND s.request_id=$2 AND t.result @> '{"cancelled":true}' AND t.result->>'text' IS NULL`, session, cancelled); n != 1 {
		t.Fatal("cancelled-turn control did not settle on the admitted task")
	}
	posts, calls := g.posts.Load(), len(g.recorded())
	reader := http.NewServeMux()
	reader.HandleFunc("GET /session/{session}/history/page", func(w http.ResponseWriter, r *http.Request) {
		g.pages.Add(1)
		readHistoryPage(w, r, readOnly)
	})
	client := func(failContinuation bool) *http.Client {
		return &http.Client{Transport: tuiRoundTripper(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/model/input-capabilities" {
				return &http.Response{StatusCode: 404, Body: http.NoBody}, nil
			}
			if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/history/page") {
				t.Errorf("canonical load attempted unrelated gateway call: %s %s", r.Method, r.URL.Path)
				return &http.Response{StatusCode: 404, Body: http.NoBody}, nil
			}
			w := httptest.NewRecorder()
			if failContinuation && r.URL.Query().Get("after") != "" {
				w.WriteHeader(http.StatusNotFound)
			} else {
				reader.ServeHTTP(w, r)
			}
			return w.Result(), nil
		})}
	}
	partial, _ := startACP(t, g.ctx, client(true))
	partial.load(3, session)
	if frames := partial.until(3); !bytes.Contains(frames[0], []byte(`reopen on a fresh connection`)) || len(frames) <= 1 {
		t.Fatal("failed continuation did not surface partial replay")
	}
	partial.load(4, session)
	if frames := partial.until(4); len(frames) != 1 || !bytes.Contains(frames[0], []byte(`"error"`)) {
		t.Fatal("retry on the partial connection emitted history or succeeded")
	}
	pages := g.pages.Load()
	replay, _ := startACP(t, g.ctx, client(false))
	replay.load(3, session)
	frames := replay.until(3)
	if !bytes.Contains(frames[0], []byte(`"arclet.dev/loadedSession"`)) || g.pages.Load()-pages != 2 {
		t.Fatal("canonical load did not cross exactly one page boundary")
	}
	var ordered []string
	images := map[string]int{}
	for _, frame := range frames[1:] {
		var msg struct {
			Params struct {
				SessionID string
				Update    struct {
					SessionUpdate string
					MessageID     string
					Content       struct{ Type, Text, MimeType, Data string }
				}
			}
		}
		stepMust(t, json.Unmarshal(frame, &msg))
		u := msg.Params.Update
		if u.Content.Type == "image" {
			images[u.MessageID]++
			if msg.Params.SessionID != session || u.SessionUpdate != "user_message_chunk" ||
				u.Content.MimeType != "image/png" || u.Content.Data != a10PNG {
				t.Fatal("canonical image update has wrong identity, kind, MIME or original bytes")
			}
		}
		switch u.MessageID {
		case "user:" + request:
			ordered = append(ordered, u.Content.Type+":"+u.Content.Text)
		case "agent:" + request:
			ordered = append(ordered, "answer:"+u.Content.Text)
		}
	}
	if len(images) != 2 || images["user:"+request] != 1 || images["user:"+cancelled] != 1 ||
		strings.Join(ordered, "|") != "text:left|image:|text:right|answer:"+a10Reply {
		t.Fatal("replay lost, reordered or duplicated the original image turn")
	}
	replay.load(4, session)
	if frames := replay.until(4); len(frames) != 1 || !bytes.Contains(frames[0], []byte(`"error"`)) {
		t.Fatal("duplicate load must refuse without emitting updates")
	}
	if g.posts.Load() != posts || len(g.recorded()) != calls {
		t.Fatal("canonical replay attempted a POST or provider call")
	}
}

// F6: check the composed engine/adapter path at the independent normalized
// ceiling, with a payload small enough not to hit frame or mandatory caps.
func TestA10EstimatorWireCeiling(t *testing.T) {
	const size = 6001
	const caption = "quoted \"caption\"\t"
	const emptyProjection = `{"messages":[{"role":"user","content":[{"type":"text","text":"quoted \"caption\"\t"},{"type":"image_url","image_url":{"url":"data:image/png;base64,"}}]}]}`
	want := len(emptyProjection) + 4*((size+2)/3) + 256 + 8
	for _, delta := range []int{0, -1} {
		t.Run(fmt.Sprintf("window%+d", delta), func(t *testing.T) {
			g := a10GatewaySetup(t, "image", http.StatusOK, want+delta)
			p, session := startACP(t, g.ctx, g.client)
			p.write(a10Frame(3, session, []a10Block{a10Text(caption), a10Image(a10PaddedPNG(t, size))}))
			if delta != 0 {
				frames := p.until(3)
				if !bytes.Contains(frames[0], []byte(`"error"`)) || g.postCode.Load() != http.StatusAccepted || len(g.recorded()) != 0 ||
					g.count(t, `SELECT count(*)::int FROM arclet_core.context_event WHERE session_id=$1 AND disposition='context_budget_exceeded'`, session) != 1 {
					t.Fatal("one-over must retain the admission and settle with fenced budget refusal without a send")
				}
				return
			}
			a10Response(t, p, 3, "")
			calls := g.recorded()
			if len(calls) != 1 {
				t.Fatal("equality did not send one complete request")
			}
			var got struct{ Messages json.RawMessage }
			stepMust(t, json.Unmarshal(calls[0], &got))
			if n := len(`{"messages":}`) + len(got.Messages) + 256 + 8; n != want {
				t.Fatalf("actual normalized wire estimate = %d, want %d", n, want)
			}
		})
	}
}

// F7: a qualified route that rejects the one real POST must not be retried
// as plain text or redirected. Query its original durable root independently.
func TestA10QualifiedProviderRefusal(t *testing.T) {
	g := a10GatewaySetup(t, "image", http.StatusUnprocessableEntity)
	p, session := startACP(t, g.ctx, g.client)
	p.write(a10Frame(3, session, []a10Block{a10Image(a10PNG)}))
	frames := p.until(3)
	if !bytes.Contains(frames[0], []byte(`"error"`)) || g.posts.Load() != 1 || g.postCode.Load() != http.StatusAccepted {
		t.Fatal("qualified provider rejection did not surface after acknowledged admission")
	}
	calls := g.recorded()
	if len(calls) != 1 || len(a10WireParts(t, calls[0])) != 1 {
		t.Fatal("provider rejection retried, flattened or omitted the image")
	}
	if n := g.count(t, `SELECT count(*)::int FROM arclet_core.submission s JOIN arclet_core.task t ON s.task_id=t.id
		WHERE s.session_id=$1 AND t.result->>'error'='openai: HTTP 422' AND t.result->>'text' IS NULL`, session); n != 1 {
		t.Fatal("provider failure is missing from the original durable task")
	}
}
GO_BRIDGE

/bin/cat > "$adapter" <<'GO_ADAPTER'
package openai

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type a10Transport func(*http.Request) (*http.Response, error)

func (f a10Transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// F7 uses the real adapter and a recording RoundTripper, not an engine opener
// stub. No wire profile means the refusal precedes kind and budget checks.
func TestA10NonPartsWireFailClosed(t *testing.T) {
	old := httpClient
	t.Cleanup(func() { httpClient = old })
	sends := 0
	httpClient = &http.Client{Transport: a10Transport(func(r *http.Request) (*http.Response, error) {
		sends++
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || !strings.Contains(string(body), `"content":"plain control"`) {
			t.Fatal("unexpected provider send")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))}, nil
	})}
	c := Client{Endpoint: "http://127.0.0.1:1/v1/chat/completions", Model: "a10-fixture"}
	const parts = `{"messages":[{"role":"user","content":[{"type":"image","mimeType":"image/png","data":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"}]}]}`
	stream, err := c.Open(context.Background(), []byte(parts))
	if stream != nil {
		stream.Close()
	}
	if stream != nil || err == nil || err.Error() != "input_wire_unsupported" || sends != 0 {
		t.Fatalf("strings-only target: error=%v, sends=%d; want input_wire_unsupported and zero sends", err, sends)
	}
	stream, err = c.Open(context.Background(), []byte(`{"messages":[{"role":"user","content":"plain control"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if _, err := io.ReadAll(stream); err != nil || sends != 1 {
		t.Fatalf("text control: error=%v, sends=%d; want success and one send", err, sends)
	}
}
GO_ADAPTER

check_stage "$dst" "$binding" "$bridge" "$adapter"
go test -v -count=1 -timeout 240s ./internal/engine ./cmd/arclet ./internal/openai -run '^TestA10'

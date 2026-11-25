#!/bin/bash
set -euo pipefail
# Use --manifest from the adopted checkout. Run via macbook-gate.py's
# default preview wrapper, which supplies a disposable workspace and PG18.
runner=docs/spikes/2026-11-25-f6/run-session-search.sh
src=${runner%/*}/session_search_test.go.in
dst=cmd/arclet/session_search_test.go
includes=("$runner" "$src" docs/plans/session-search-design.md docs/plans/session-search-design-review.md)
if [[ $# != 1 || $1 != --manifest ]]; then
    if ! [[ $# -ge 1 && $# -le 2 && $1 =~ ^[0-9a-f]{64}$ && ${2:-red} =~ ^(red|green)$ && ( $# == 1 || -n $2 ) ]]; then
        printf 'usage: %s --manifest | <64-hex digest> [red|green]\n' "$runner" >&2
        exit 2
    fi
    if [[ -e .git || -L .git || -e $dst || -L $dst || -z ${ARCLET_TEST_DSN:-} ]]; then
        printf 'setup: require a disposable workspace, unstaged destination and ARCLET_TEST_DSN\n' >&2
        exit 1
    fi
fi
mode=${2:-red}
/usr/bin/python3 - "$1" "$mode" "${includes[@]}" <<'PY'
import hashlib
import sys
from pathlib import Path

expected, mode, *includes = sys.argv[1:]

def bind(path, want):
    data = Path(path).read_bytes()
    if hashlib.sha256(data).hexdigest() != want:
        sys.exit(f'F6 bound input mismatch: {path}')
    return data

bind(includes[2], '25797bc450137ef19beb6013d6d5a17998d269230916e0e5ff1b08c429e20308')
review = bind(includes[3], '6b21d6296e857ef8adcbe0ddc76d3d29e202a74681d8a51372247409730afef8')
prefix = review.split(b'REPORT docs/plans/session-search-design-review.md sha256 ', 1)[0]
if hashlib.sha256(prefix).hexdigest() != '1a6a86af3464dfccec2e3b205a1db7cd5c17b360279f4d1f3ca3013b78f308b7':
    sys.exit('F6 review trailer mismatch')
wrapper = 'docs/spikes/2026-11-19-local-preview/run-fixture.sh'
paths = [str(p) for d in ('cmd', 'internal') for p in Path(d).rglob('*')
         if p.is_file() and '__pycache__' not in p.parts and p.suffix != '.pyc']
paths += [str(p) for p in Path('docs/plans').glob('*.py') if p.name != 'soak.py']  # owner repair: E5 lane harness, not an F6 input
paths += [str(p) for p in Path('docs/spikes').glob('*/*.sql')]
paths += ['go.mod', 'go.sum', 'scripts/gate.sh', wrapper, *includes]
added = {'cmd/arclet/search.go', 'internal/engine/search.go',
         'internal/engine/migrations/0011_session_search.sql'}
present = added.intersection(paths)
want_added = added if mode == 'green' or (expected == '--manifest' and present) else set()
want = 100 + len(want_added)

missing = False
rows = []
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
print(f'F6 transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
if expected == '--manifest':
    sys.stdout.write(manifest.decode('ascii'))
if missing or present != want_added or len(paths) != want or len(paths) != len(set(paths)) or expected not in ('--manifest', digest):
    if expected != '--manifest':
        sys.stdout.write(manifest.decode('ascii'))
    sys.exit(f'F6 transfer pin mismatch (expected {want} files)')
if not want_added:
    bind('cmd/arclet/main.go', '83462d9e4e1d9aa3daff9c037424f13f637a27a952fd5b91370159d78f125c9e')
    bind('internal/engine/migrate.go', '8d84a5bf6ece5c5732cacf4c1f50043d4860ff8391c5418c58973dfca882d602')
    bind('docs/plans/preview-smoke.py', '55b3f6ec1a024ab577a5a212c895d3a6088cd4004e3a6ac73feab7eccfd644af')
PY
if [[ $1 == --manifest ]]; then exit 0; fi

version=${GOTOOLCHAIN:?setup: missing gate toolchain pin}
export GOENV=off GOWORK=off GOFLAGS=-mod=readonly GOPROXY=off GONOPROXY=none GOSUMDB=off GOTOOLCHAIN=local
export PGPASSFILE=/dev/null
if [[ $(go env GOVERSION) != "$version" ]]; then
    export PATH="$(go env GOMODCACHE)/golang.org/toolchain@v0.0.1-$version.$(go env GOHOSTOS)-$(go env GOHOSTARCH)/bin:$PATH"
fi
if [[ $(go env GOVERSION) != "$version" ]]; then
    printf 'setup: pinned toolchain %s not installed or cached\n' "$version" >&2
    exit 1
fi
(set -o noclobber; : > "$dst")
trap 'rm -f "$dst"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cp "$src" "$dst"
cmp -s "$src" "$dst"
shasum -a 256 "$runner" "$dst"
gofmt="$(go env GOROOT)/bin/gofmt"
formatted=$("$gofmt" -l "$dst")
if [[ -n $formatted ]]; then printf 'setup: staged fixture is not gofmt clean\n' >&2; exit 1; fi
go test -count=1 -v -timeout 420s -run '^TestSessionSearch$' ./cmd/arclet/ -args "$mode"

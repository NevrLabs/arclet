#!/bin/bash
set -euo pipefail
# Ship all four includes with macbook-gate.py and its default PG18 wrapper.
runner=docs/spikes/2026-11-25-b4/run-tui-polish.sh
driver=${runner%/*}/tui-polish-pty.py
includes=("$runner" "$driver" docs/plans/tui-polish-design.md docs/plans/tui-polish-design-review.md)
if [[ $# != 1 || $1 != --manifest ]]; then
    if ! [[ $# -ge 1 && $# -le 2 && $1 =~ ^[0-9a-f]{64}$ && ${2:-red} =~ ^(red|green)$ && ( $# == 1 || -n $2 ) ]]; then
        printf 'usage: %s --manifest | <64-hex digest> [red|green]\n' "$runner" >&2
        exit 2
    fi
    if [[ -e .git || -L .git || -z ${ARCLET_TEST_DSN:-} ]]; then
        printf 'setup: require a disposable PG18 gate workspace\n' >&2
        exit 1
    fi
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
want = 97  # 33 cmd + 51 internal + 2 plans + 3 SQL + 8 explicit, in either mode.
rows = {}
for key in sorted(set(paths)):
    path = Path('gate.sh' if key == wrapper and expected != '--manifest' else key)
    try:
        digest = hashlib.sha256(path.read_bytes()).hexdigest()
    except OSError:
        digest = 'UNREADABLE'
    rows[key] = digest
manifest = ''.join(f'{digest}  {key}\n' for key, digest in rows.items()).encode('ascii')
digest = hashlib.sha256(manifest).hexdigest()
print(f'B4 transfer pins={len(rows)} normalized-manifest={digest}', flush=True)
if 'UNREADABLE' in rows.values() or len(paths) != want or len(paths) != len(rows) or expected not in ('--manifest', digest):
    sys.stdout.write(manifest.decode('ascii'))
    sys.exit(f'B4 transfer pin mismatch (expected {want} unique files; enumerated {len(paths)})')
for key in (wrapper, *includes):
    print(f'{rows[key]}  {key}', flush=True)
PY
if [[ $1 == --manifest ]]; then exit 0; fi

version=${GOTOOLCHAIN:?setup: missing gate toolchain pin}
export GOENV=off GOWORK=off GOFLAGS=-mod=readonly GOPROXY=off GONOPROXY=none GOSUMDB=off GOTOOLCHAIN=local
if [[ $(go env GOVERSION) != "$version" ]]; then
    export PATH="$(go env GOMODCACHE)/golang.org/toolchain@v0.0.1-$version.$(go env GOHOSTOS)-$(go env GOHOSTARCH)/bin:$PATH"
fi
if [[ $(go env GOVERSION) != "$version" ]]; then
    printf 'setup: pinned toolchain %s not installed or cached\n' "$version" >&2
    exit 1
fi
build=$(mktemp -d /tmp/b4bin.XXXXXX)
trap 'rm -rf "$build"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
go build -o "$build/arclet" ./cmd/arclet
# The outer wrapper starts PG18. The PTY child speaks only to the scripted
# Unix HTTP gateway; provider SSE is upstream of this boundary, not TUI input.
/usr/bin/python3 -u "$driver" "$build/arclet" "$mode"

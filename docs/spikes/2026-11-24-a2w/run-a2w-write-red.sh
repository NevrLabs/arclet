#!/bin/bash
set -euo pipefail
# From the checkout root, use --manifest for the offline transfer digest.
# Ship all four includes with macbook-gate.py and its default preview wrapper.
runner=docs/spikes/2026-11-24-a2w/run-a2w-write-red.sh
src=${runner%/*}/a2w_write_test.go.in
dst=internal/engine/a2w_write_test.go
includes=("$runner" "$src" docs/plans/write-tools-design.md docs/plans/write-tools-design-review.md)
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
# Local reconstruction: 33 cmd + 45 internal + 2 plans + 3 SQL + 8 explicit.
want = 92  # owner bump: + internal/engine/workspace_write.go (A2-write impl v2)
missing = False
rows = []
for key in sorted(paths):
    # The transfer stages the preview wrapper itself at gate.sh.
    path = Path('gate.sh' if key == wrapper and expected != '--manifest' else key)
    try:
        digest = hashlib.sha256(path.read_bytes()).hexdigest()
    except OSError:
        digest = 'UNREADABLE'
        missing = True
    rows.append(f'{digest}  {key}\n')
manifest = ''.join(rows).encode('ascii')
digest = hashlib.sha256(manifest).hexdigest()
print(f'A2W transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
if missing or len(paths) != want or len(paths) != len(set(paths)) or expected not in ('--manifest', digest):
    sys.stdout.write(manifest.decode('ascii'))
    sys.exit(f'A2W transfer pin mismatch (expected {want} files)')
PY
if [[ $1 == --manifest ]]; then exit 0; fi

# Use the gate-selected installed/cached toolchain, never Go's network selector.
version=${GOTOOLCHAIN:?setup: missing gate toolchain pin}
export GOENV=off GOWORK=off GOFLAGS=-mod=readonly GOPROXY=off GONOPROXY=none GOSUMDB=off GOTOOLCHAIN=local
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
if [[ -n $formatted ]]; then "$gofmt" -d "$dst"; exit 1; fi
go test -count=1 -v -timeout 240s -run '^TestTurnWorkspaceWriteApproval' ./internal/engine/ -args "$mode"

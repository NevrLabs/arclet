#!/bin/bash
set -euo pipefail
# Use --manifest from the adopted checkout. Run via macbook-gate.py's
# default preview wrapper, which supplies a disposable workspace and PG18.
runner=docs/spikes/2026-11-25-d2/run-definitions-import.sh
src=${runner%/*}/definitions_import_test.go.in
dst=cmd/arclet/definitions_import_test.go
includes=("$runner" "$src" docs/plans/definitions-import-design.md docs/plans/definitions-import-design-review.md)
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
for path, want in zip(includes[2:], (
        '1ca740ffa2f9e88e0df1eb2c25c1ab6192f912a35e532961fc124b497a2d7825',
        '095c9c01a16ea4ac15135534dd07a78fb51b45382577ee9860b56385098a91f8')):
    if hashlib.sha256(Path(path).read_bytes()).hexdigest() != want:
        sys.exit(f'D2 bound design mismatch: {path}')
wrapper = 'docs/spikes/2026-11-19-local-preview/run-fixture.sh'
paths = [str(p) for d in ('cmd', 'internal') for p in Path(d).rglob('*')
         if p.is_file() and '__pycache__' not in p.parts and p.suffix != '.pyc']
paths += [str(p) for p in Path('docs/plans').glob('*.py')]
paths += [str(p) for p in Path('docs/spikes').glob('*/*.sql')]
paths += ['go.mod', 'go.sum', 'scripts/gate.sh', wrapper, *includes]
added = {'internal/importer/definitions.go', 'internal/engine/definitions.go',
         'internal/engine/migrations/0010_definition_candidates.sql'}
present = added.intersection(paths)
want_added = added if mode == 'green' or (expected == '--manifest' and present) else set()
want = 97 + len(want_added)  # adopted post-D3s/B4/C6 RED inventory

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
print(f'D2 transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
if expected == '--manifest':
    sys.stdout.write(manifest.decode('ascii'))
if missing or present != want_added or len(paths) != want or len(paths) != len(set(paths)) or expected not in ('--manifest', digest):
    if expected != '--manifest':
        sys.stdout.write(manifest.decode('ascii'))
    sys.exit(f'D2 transfer pin mismatch (expected {want} files)')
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
go test -count=1 -v -timeout 420s -run '^TestDefinitionsImport$' ./cmd/arclet/ -args "$mode"

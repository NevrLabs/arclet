#!/bin/bash
set -euo pipefail
# Use --manifest in the checkout; execute via the disposable PG18 wrapper.
runner=docs/spikes/2026-11-25-sr03/run-fair-drive.sh
src=${runner%/*}/fair_drive_test.go.in
dst=cmd/arclet/fair_drive_test.go
includes=("$runner" "$src" docs/plans/fair-drive-design.md docs/plans/fair-drive-design-review.md)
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
bound = {
    includes[2]: '9c79646d4aeb0edda7117fb6eecf296cbdcfb29f3ddd16fb40255ae3704a00ab',
    includes[3]: 'e89d317e8db2214e996cb2cf8263911ca691329b297d2a5993922525b78c5a5d',
    'internal/engine/run.go': '4330588a3f913cc0861ec4985c82aa72094dd1371aa5dba9f3d049c4d29a04d2',
    'internal/engine/schedule.go': '5cc98c5655cf534e76e50aa1654e7e6a61bf6d03b764c21814e7ef06caf19759',
}
if mode == 'red' and expected != '--manifest':
    bound.update({
        'cmd/arclet/main.go': '134ce0f5c5a0e16887aae81a85d8c670b27a8c79aa9c0981785495e1ec1ee0d3',
        'internal/engine/engine.go': '1dcc76f82eb3b7583502311c33ae030b9d825ea1bd3c389708941126a76b5238',
        'internal/engine/conversation.go': '9819deb3c4b7cb1545e45dcd92b5daca56a87437e248619dfb795636e74987b2',
    })
wrapper = 'docs/spikes/2026-11-19-local-preview/run-fixture.sh'
paths = [str(p) for d in ('cmd', 'internal') for p in Path(d).rglob('*')
         if p.is_file() and '__pycache__' not in p.parts and p.suffix != '.pyc']
paths += [str(p) for p in Path('docs/plans').glob('*.py')]
paths += [str(p) for p in Path('docs/spikes').glob('*/*.sql')]
paths += ['go.mod', 'go.sum', 'scripts/gate.sh', wrapper, *includes]
want = 100  # D2-adopted inventory, identical count in RED and GREEN.

pins = {}
rows = []
for key in sorted(paths):
    path = Path('gate.sh' if key == wrapper and expected != '--manifest' else key)
    try:
        digest = hashlib.sha256(path.read_bytes()).hexdigest()
    except OSError:
        digest = 'UNREADABLE'
    pins[key] = digest
    rows.append(f'{digest}  {key}\n')
manifest = ''.join(rows).encode('ascii')
digest = hashlib.sha256(manifest).hexdigest()
print(f'SR-03 transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
mismatch = [key for key, pin in bound.items() if pins.get(key) != pin]
invalid = ('UNREADABLE' in pins.values() or mismatch or len(paths) != want
           or len(paths) != len(pins) or expected not in ('--manifest', digest))
if expected == '--manifest' or invalid:
    print(manifest.decode('ascii'), end='', flush=True)
if mismatch:
    print('SR-03 bound byte mismatch: ' + ', '.join(mismatch), file=sys.stderr)
if invalid:
    sys.exit(f'SR-03 transfer pin mismatch (expected {want} files)')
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
shasum -a 256 "$runner" "$dst" "${includes[@]:2}" internal/engine/{run,schedule}.go
gofmt="$(go env GOROOT)/bin/gofmt"
formatted=$("$gofmt" -l "$dst")
if [[ -n $formatted ]]; then printf 'setup: staged fixture is not gofmt clean\n' >&2; exit 1; fi
if [[ $mode == green ]]; then
    go test -race -count=1 -v -timeout 540s -run '^TestFairDrive$' ./cmd/arclet/ -args "$mode"
    go test -race -count=1 -v -timeout 180s -run '^Test(Admission|AdmissionRollsBackIfOutboxFails|CancelAdmission|LeaseFence|LeaseLockOrders|SelfFence|AttemptsReconcile|Drain|Replay|Stream.*|TurnKill9|TurnToolOrderingBeforeLaterTurn|ReadySessions.*|Editor.*|Schedule.*|TimeoutRacesSignal)$' ./internal/engine/
else
    go test -count=1 -v -timeout 90s -run '^TestFairDrive$' ./cmd/arclet/ -args "$mode"
fi

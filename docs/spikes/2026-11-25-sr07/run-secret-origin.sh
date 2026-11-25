#!/bin/bash
set -euo pipefail
# Run from the checkout with --manifest, or inside the default MacBook gate.
runner=docs/spikes/2026-11-25-sr07/run-secret-origin.sh
src=${runner%/*}/secret_origin_test.go.in
dst=cmd/arclet/secret_origin_test.go
includes=("$runner" "$src" docs/plans/secret-origin-design.md docs/plans/secret-origin-design-review.md)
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
manifest_only = expected == '--manifest'

def bind(path, want):
    if not Path(path).is_file() or hashlib.sha256(Path(path).read_bytes()).hexdigest() != want:
        sys.exit(f'SR-07 bound input mismatch: {path}')

bind(includes[2], '3e21d81d671da2b83072460cdeea9bbf36517d06cd133043451bc6cb1c094b97')
bind(includes[3], 'd02a0ff5c69cfd8c9e50044442e2b24934ef8be88cfee799f5a1d399110892ba')

# BEGIN ADOPTED PRODUCT PRE-IMAGE PINS (owner may rebind before RED).
product_pins = {
    'cmd/arclet/main.go': '3e51d47d82832a1ed5ce3f0c3d2a9497747799c19ce2fd87a4208456e871cbbb',
    'cmd/arclet/doctor.go': '58dfd0d1211323530f83815fd2d0ecc86d95eedcc03dbf3c211f88dff1efd454',
    'cmd/arclet/doctor_test.go': 'c2fdbebf1351d03b51c24eb2e05f1fac40de9e6e94acf4461e25760ef722d14b',
    'cmd/arclet/backup.go': 'b784ddce9e8f671151c27d8253369468fc7d5f22026f60615e701509714e3ff7',
    'internal/secrets/store.go': '1c137906a6b56ba0008d8a2317c7d6386abd1c85fc8d3787b832a68175778245',
    'internal/secrets/store_test.go': 'd27d8bc18a755c87067a34e24005cf17170de79645e7b52582df1d580f6bfdbe',
    'internal/openai/client.go': 'ac7e269f788f5e0fbe303c72d001139d24b13b2a7ad63161fc4e59eede591a8e',
    'internal/engine/migrate.go': '4af37c01f9a4189be97133df07d2b4bfd0fc4a87c0d9b64cba41d3ee0db5955a',
    'docs/plans/preview-smoke.py': '8a60a32d4445d510928288ee2c0329133ec71a45b6fa778b0b5597fce231e8c5',
    'README.md': '448493cfddc3cd1a83c3b4c0488f935eda2453755016301e984ba35d36ab6b41',
}
# END ADOPTED PRODUCT PRE-IMAGE PINS.

wrapper = 'docs/spikes/2026-11-19-local-preview/run-fixture.sh'
paths = [str(p) for d in ('cmd', 'internal') for p in Path(d).rglob('*')
         if p.is_file() and '__pycache__' not in p.parts and p.suffix != '.pyc']
# Explicit gate inputs; other Python/SQL files auto-shipped by the launcher
# are not consumed by this focused gate. README is a checkout-only bind.
paths += [
    'docs/plans/preview-smoke.py',
    'docs/plans/tui-smoke.py',
    'docs/spikes/2026-11-20-import/hermes-schema.sql',
    'docs/spikes/2026-11-21-migrate/pre-ledger.sql',
    'go.mod', 'go.sum', 'scripts/gate.sh', wrapper, *includes,
]
new = 'internal/engine/migrations/0012_secret_origin.sql'
present = new in paths
want_new = present if manifest_only else mode == 'green'
want = 103 + want_new
rows = []
missing = False
for key in sorted(paths):
    path = Path('gate.sh' if key == wrapper and not manifest_only else key)
    try:
        digest = hashlib.sha256(path.read_bytes()).hexdigest()
    except OSError:
        digest = 'UNREADABLE'
        missing = True
    rows.append(f'{digest}  {key}\n')
manifest = ''.join(rows).encode('ascii')
digest = hashlib.sha256(manifest).hexdigest()
print(f'SR-07 transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
bad = missing or present != want_new or len(paths) != want or len(paths) != len(set(paths)) or expected not in ('--manifest', digest)
if manifest_only or bad:
    sys.stdout.write(manifest.decode('ascii'))
if bad:
    sys.exit(f'SR-07 transfer pin mismatch (expected {want} files; 0012 required: {want_new})')
if not want_new:
    for path, pin in product_pins.items():
        if path != 'README.md' or manifest_only:
            bind(path, pin)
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
go test -count=1 -v -timeout 420s -run '^TestSecretOrigin$' ./cmd/arclet/ -args "$mode"

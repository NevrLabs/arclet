#!/bin/bash
set -euo pipefail
# Use --manifest from the adopted checkout. Run via macbook-gate.py's
# default preview wrapper, which supplies a disposable workspace and PG18.
runner=docs/spikes/2026-11-25-d3s/run-skill-catalog.sh
src=${runner%/*}/skill_catalog_test.go.in
dst=cmd/arclet/skill_catalog_test.go
includes=("$runner" "$src" docs/plans/skill-catalog-design.md docs/plans/skill-catalog-design-review.md)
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
        'c34e55de5b0c882055ef82c4d81f0bc26161bd083d700262cdf0b0380706f085',
        'cee32246463fab6a4087f3783e58b6f5dd04847e8f2591a2459fa7650e6e037d')):
    if hashlib.sha256(Path(path).read_bytes()).hexdigest() != want:
        sys.exit(f'D3s bound design mismatch: {path}')
wrapper = 'docs/spikes/2026-11-19-local-preview/run-fixture.sh'
paths = [str(p) for d in ('cmd', 'internal') for p in Path(d).rglob('*')
         if p.is_file() and '__pycache__' not in p.parts and p.suffix != '.pyc']
paths += [str(p) for p in Path('docs/plans').glob('*.py')]
paths += [str(p) for p in Path('docs/spikes').glob('*/*.sql')]
paths += ['go.mod', 'go.sum', 'scripts/gate.sh', wrapper, *includes]
added = {'internal/engine/skill.go', 'internal/engine/migrations/0009_skill_selection.sql'}
present = added.intersection(paths)
want_added = added if mode == 'green' or (expected == '--manifest' and present) else set()
want = 95 + len(want_added)  # adopted D3 memory baseline, then two slice-2 product files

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
print(f'D3s transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
if expected == '--manifest':
    sys.stdout.write(manifest.decode('ascii'))
if missing or present != want_added or len(paths) != want or len(paths) != len(set(paths)) or expected not in ('--manifest', digest):
    if expected != '--manifest':
        sys.stdout.write(manifest.decode('ascii'))
    sys.exit(f'D3s transfer pin mismatch (expected {want} files)')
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
if [[ -n $formatted ]]; then "$gofmt" -d "$dst"; exit 1; fi
if [[ $mode == green ]]; then
    # Build the schema-readiness probe against the exact adopted v8 migrator.
    # Overlay only in the compiler; neither the checkout nor the gate copy's
    # production source is modified. v8 accepts v8 before it must reject v9.
    scratch=$(mktemp -d "$PWD/.d3s.XXXXXX")
    trap 'rm -rf "$scratch"; rm -f "$dst"' EXIT
    /usr/bin/python3 - "$scratch" <<'PY'
import hashlib
import json
import re
import sys
from pathlib import Path

scratch = Path(sys.argv[1])
source = Path('internal/engine/migrate.go').resolve()
old = re.sub(rb', "skill_selection"(?=\s*[,}])', b'', source.read_bytes(), count=1)
old = re.sub(rb'(?<=const currentCatalog = ")[0-9a-f]{64}',
             b'c2f09fada9198f9b93620340ff7dc8da3f147deb70ac10a46da5ff53652bd613', old, count=1)
if hashlib.sha256(old).hexdigest() != '2e600050884ab8431ec85fdd5008c063af33d358bf1726617b02e2440aed1307':
    sys.exit('setup: cannot reconstruct the pinned v8 migrator')
(scratch / 'migrate.go').write_bytes(old)
(scratch / 'overlay.json').write_text(json.dumps({'Replace': {str(source): str(scratch / 'migrate.go')}}))
PY
    mkdir "$scratch/probe"
    /bin/cat > "$scratch/probe/readiness_test.go" <<'GO'
package readiness

import (
	"os"
	"strings"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
)

func TestV8Readiness(t *testing.T) {
	pool, err := engine.Connect(t.Context(), os.Getenv("ARCLET_DSN"), engine.DefaultLimits)
	if err != nil {
		t.Fatal("cannot open disposable PostgreSQL connection")
	}
	defer pool.Close()
	err = engine.SchemaReady(t.Context(), pool)
	switch os.Args[len(os.Args)-1] {
	case "8":
		if err != nil {
			t.Fatal("v8 readiness rejected the issued v8 schema")
		}
	case "9":
		if err == nil || !strings.Contains(err.Error(), "schema version 9 is ahead of this binary (8)") {
			t.Fatal("v8 readiness did not reject the v9 ledger as ahead")
		}
	default:
		t.Fatal("missing readiness version")
	}
}
GO
    formatted=$("$gofmt" -l "$scratch/probe/readiness_test.go")
    if [[ -n $formatted ]]; then "$gofmt" -d "$scratch/probe/readiness_test.go"; exit 1; fi
    go test -overlay "$scratch/overlay.json" -c -o "$scratch/v8-probe" "$scratch/probe"
    export ARCLET_D3S_V8_PROBE="$scratch/v8-probe"
fi
go test -count=1 -v -timeout 420s -run '^TestSkillCatalog$' ./cmd/arclet/ -args "$mode"

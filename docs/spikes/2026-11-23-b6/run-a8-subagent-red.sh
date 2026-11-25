#!/bin/bash
set -euo pipefail
# From the checkout root, get a fresh digest with this script's --manifest.
# Transfer each entry in includes with macbook-gate.py --include, using the
# default preview wrapper (no --red rewrite). Pass this focused command:
#   /bin/bash docs/spikes/2026-11-23-b6/run-a8-subagent-red.sh <digest> [red|green]
# Preserve receipts: a8-subagent-red.log, then a8-subagent-red-retryN.log
# with a fresh N; use separate a8-subagent-green[-retryN].log receipts.
runner=docs/spikes/2026-11-23-b6/run-a8-subagent-red.sh
spike=${runner%/*}
src=$spike/a8_subagent_test.go.in
dst=internal/engine/a8_subagent_test.go
includes=(
    "$runner" "$src" docs/plans/child-tasks-design.md docs/plans/child-tasks-design-review.md
    "$spike/run-a6-compaction-red.sh"
)
if [[ $# == 1 && $1 == --manifest ]]; then
    manifest_only=1
else
    manifest_only=0
    [[ $# -ge 1 && $# -le 2 && $1 =~ ^[0-9a-f]{64}$ && ( $# == 1 || $2 =~ ^(red|green)$ ) ]]
    [[ ! -e .git && ! -L .git && ! -e $dst && ! -L $dst && -n ${ARCLET_TEST_DSN:-} ]]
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
# A8 uses existing task/attempt/checkpoint storage in both modes.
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
print(f'A8 subagent transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
if missing or len(paths) != want or len(paths) != len(set(paths)) or expected not in ('--manifest', digest):
    sys.stdout.write(manifest.decode('ascii'))
    sys.exit(f'A8 subagent transfer pin mismatch (expected {want} files)')
PY
if (( manifest_only )); then exit 0; fi
trap 'rm -f "$dst"' EXIT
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
formatted=$("$gofmt" -l "$dst")
if [[ -n $formatted ]]; then "$gofmt" -d "$dst"; exit 1; fi
printf 'setup: staged engine fixture matches template; gofmt clean (%s)\n' "$version"
export ARCLET_A8_SUBAGENT_MODE=$mode
unset ARCLET_A8_WORKER_MODE
if [[ $mode == red ]]; then
    go test -v -count=1 -timeout 90s ./internal/engine -run '^TestA8Kill9ChildSettlement$'
    exit
fi
go test -v -count=1 -timeout 240s ./internal/engine \
    -run '^(TestA8(Kill9ChildSettlement|SettlementOrders|Fanout|SpawnDefense|CancelChild|ResultBounds|RestartFanout)|TestCancelSettledEditorResult)$'

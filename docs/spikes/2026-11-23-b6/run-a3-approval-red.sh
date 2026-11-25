#!/bin/bash
set -euo pipefail
# From the checkout root, get a fresh digest with this script's --manifest.
# Transfer each entry in includes with macbook-gate.py --include, using the
# default preview wrapper (no --red rewrite). Pass this focused command:
#   /bin/bash docs/spikes/2026-11-23-b6/run-a3-approval-red.sh <digest> [red|green]
# Preserve existing receipts: --out a3-approval-red.log on first run, then
# a3-approval-red-retryN.log with a new N for each subsequent attempt.
runner=docs/spikes/2026-11-23-b6/run-a3-approval-red.sh
spike=${runner%/*}
src=$spike/a3_approval_test.go.in
dst=internal/engine/a3_approval_test.go
includes=(
    "$runner" "$src" docs/plans/approval-waits-design.md docs/plans/approval-waits-design-review.md
    "$spike/messaging_test.go.in" "$spike/run-messaging-red.sh"
)
if [[ $# == 1 && $1 == --manifest ]]; then
    manifest_only=1
else
    manifest_only=0
    [[ $# -ge 1 && $# -le 2 && $1 =~ ^[0-9a-f]{64}$ && ( $# == 1 || $2 =~ ^(red|green)$ ) ]]
    [[ ! -e .git && ! -e $dst && ! -L $dst && -n ${ARCLET_TEST_DSN:-} ]]
fi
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
print(f'A3 approval transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
if missing or len(paths) != 92 or len(paths) != len(set(paths)) or expected not in ('--manifest', digest):
    sys.stdout.write(manifest.decode('ascii'))
    sys.exit('A3 approval transfer pin mismatch')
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
export ARCLET_A3_APPROVAL_MODE=${2:-red}
if [[ $ARCLET_A3_APPROVAL_MODE == red ]]; then
    pattern='^TestApprovalWaitPublished$'
else
    pattern='^TestApproval(WaitPublished|ForeignSessionRejected|WaitOrders)$'
fi
go test -v -count=1 -timeout 90s ./internal/engine -run "$pattern"

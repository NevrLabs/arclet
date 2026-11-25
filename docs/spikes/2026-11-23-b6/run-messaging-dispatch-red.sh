#!/bin/bash
set -euo pipefail
# Use macbook-gate.py's unmodified preview wrapper with this focused command:
#   /bin/bash docs/spikes/2026-11-23-b6/run-messaging-dispatch-red.sh <fresh manifest SHA-256>
# Pass every entry in includes via --include; keep the original --out receipt
# and use messaging-dispatch-red-retryN.log for subsequent attempts.
runner=docs/spikes/2026-11-23-b6/run-messaging-dispatch-red.sh
spike=${runner%/*}
src=$spike/messaging_dispatch_test.go.in
dst=cmd/arclet/messaging_dispatch_test.go
includes=(
    "$runner" "$src" docs/plans/messaging-design.md docs/plans/messaging-design-review.md
    "$spike/run-messaging-red.sh" "$spike/messaging_test.go.in"
    "$spike/messaging-green.log" "$spike/messaging-red-retry1.log" "$spike/messaging-queue-review.md"
)
[[ $# -ge 1 && $# -le 2 && $1 =~ ^[0-9a-f]{64}$ && ( $# == 1 || $2 =~ ^(red|green)$ ) && ! -e .git && -f gate.sh && ! -e $dst && ! -L $dst && -n ${ARCLET_TEST_DSN:-} ]]
shasum -a 256 "${includes[@]}"
/usr/bin/python3 - "$1" "${includes[@]}" <<'PY'
import hashlib
import sys
from pathlib import Path

wrapper = 'docs/spikes/2026-11-19-local-preview/run-fixture.sh'
paths = [str(p) for d in ('cmd', 'internal') for p in Path(d).rglob('*') if p.is_file()]
paths += [str(p) for p in Path('docs/plans').glob('*.py')]
paths += [str(p) for p in Path('docs/spikes').glob('*/*.sql')]
paths += ['go.mod', 'go.sum', 'scripts/gate.sh', wrapper, *sys.argv[2:]]
manifest = ''.join(f'{hashlib.sha256(Path("gate.sh" if p == wrapper else p).read_bytes()).hexdigest()}  {p}\n' for p in sorted(paths)).encode('ascii')
digest = hashlib.sha256(manifest).hexdigest()
print(f'B6 messaging DISPATCH RED transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
if len(paths) != 95 or len(paths) != len(set(paths)) or digest != sys.argv[1]:
    sys.stdout.write(manifest.decode('ascii'))
    sys.exit('B6 messaging DISPATCH RED transfer pin mismatch')
PY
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
printf 'setup: staged gateway fixture matches template; gofmt clean (%s)\n' "$version"
export ARCLET_B6_DISPATCH_MODE="${2:-${ARCLET_B6_DISPATCH_MODE:-red}}"
go test -v -count=1 -timeout 75s ./cmd/arclet -run '^TestMessagingDispatch$'

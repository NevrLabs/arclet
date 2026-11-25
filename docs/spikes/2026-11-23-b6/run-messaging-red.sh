#!/bin/bash
set -euo pipefail
# Run through macbook-gate.py with the unmodified preview wrapper and focused command.
runner=docs/spikes/2026-11-23-b6/run-messaging-red.sh
src=${runner%/*}/messaging_test.go.in
dst=internal/engine/messaging_test.go
spec=docs/plans/messaging-design.md
review=docs/plans/messaging-design-review.md
donor=docs/spikes/2026-11-22-b3
[[ ! -e .git && -f gate.sh && ! -e $dst && ! -L $dst && -n ${ARCLET_TEST_DSN:-} ]]
shasum -a 256 "$runner" "$src" "$spec" "$review" "$donor/editor_intent_test.go.in" "$donor/run-editor-intent-red.sh"
/usr/bin/python3 - "$1" "$runner" "$src" "$spec" "$review" "$donor/editor_intent_test.go.in" "$donor/run-editor-intent-red.sh" <<'PY'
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
print(f'B6 messaging RED transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
if len(paths) != 92 or len(paths) != len(set(paths)) or digest != sys.argv[1]:
    sys.exit('B6 messaging RED transfer pin mismatch')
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
printf 'setup: staged engine fixture matches template; gofmt clean (%s)\n' "$version"
go test -v -count=1 -timeout 45s ./internal/engine -run '^TestMessagingQueue$'

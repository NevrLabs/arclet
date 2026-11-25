#!/bin/bash
set -euo pipefail
runner=docs/spikes/2026-11-22-b3/run-editor-relay-orders.sh
src=${runner%/*}/editor_relay_order_test.go.in
dst=cmd/arclet/editor_relay_order_test.go
[[ ! -e $dst && ! -L $dst && -n ${ARCLET_TEST_DSN:-} ]]
# Keep both adapter gate inputs in the seed manifest; neither is executed here.
donor=${runner%/*}/run-editor-relay-adapter-red.sh
wire=${runner%/*}/editor_relay_adapter_test.go.in
/usr/bin/python3 - "$1" "$donor" "$wire" "$runner" "$src" <<'PY'
import hashlib
import sys
from pathlib import Path

# The launcher stages run-fixture.sh as gate.sh; scripts/gate.sh is separate.
wrapper = 'docs/spikes/2026-11-19-local-preview/run-fixture.sh'
paths = [str(p) for d in ('cmd', 'internal') for p in Path(d).rglob('*') if p.is_file()]
paths += [str(p) for p in Path('docs/plans').glob('*.py')]
paths += [str(p) for p in Path('docs/spikes').glob('*/*.sql')]
paths += ['go.mod', 'go.sum', 'scripts/gate.sh', wrapper, *sys.argv[2:]]
manifest = ''.join(f'{hashlib.sha256(Path("gate.sh" if p == wrapper else p).read_bytes()).hexdigest()}  {p}\n' for p in sorted(paths)).encode('ascii')
digest = hashlib.sha256(manifest).hexdigest()
print(f'Relay orders transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
if len(paths) != 89 or len(paths) != len(set(paths)) or digest != sys.argv[1]:
    sys.exit('Relay orders transfer pin mismatch')
sys.stdout.write(manifest.decode('ascii'))
PY
trap 'rm -f "$dst"' EXIT
cp "$src" "$dst"
cmp -s "$src" "$dst"
shasum -a 256 "$dst"
if [[ -n $(gofmt -l "$dst") ]]; then gofmt -d "$dst"; exit 1; fi
GOENV=off GOWORK=off GOPROXY=off go test -v -count=1 -timeout 120s ./cmd/arclet -run '^TestEditorRelayOrder$'

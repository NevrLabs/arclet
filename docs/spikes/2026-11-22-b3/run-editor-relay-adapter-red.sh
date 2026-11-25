#!/bin/bash
set -euo pipefail
runner=docs/spikes/2026-11-22-b3/run-editor-relay-adapter-red.sh
src=${runner%/*}/editor_relay_adapter_test.go.in
dst=cmd/arclet/editor_relay_adapter_test.go
[[ ! -e $dst && -n ${ARCLET_TEST_DSN:-} ]]
shasum -a 256 "$runner" "$src" docs/spikes/2026-11-21-doctor/populated-v4.sql
/usr/bin/python3 - "$1" "$runner" "$src" <<'PY'
import hashlib
import sys
from pathlib import Path

# The launcher stages run-fixture.sh as gate.sh; scripts/gate.sh is a separate pin.
wrapper = 'docs/spikes/2026-11-19-local-preview/run-fixture.sh'
paths = [str(p) for d in ('cmd', 'internal') for p in Path(d).rglob('*') if p.is_file()]
paths += [str(p) for p in Path('docs/plans').glob('*.py')]
paths += [str(p) for p in Path('docs/spikes').glob('*/*.sql')]
paths += ['go.mod', 'go.sum', 'scripts/gate.sh', wrapper, *sys.argv[2:]]
manifest = ''.join(f'{hashlib.sha256(Path("gate.sh" if p == wrapper else p).read_bytes()).hexdigest()}  {p}\n' for p in sorted(paths)).encode('ascii')
digest = hashlib.sha256(manifest).hexdigest()
print(f'Relay adapter RED transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
if len(paths) != 87 or len(paths) != len(set(paths)) or digest != sys.argv[1]:
    sys.exit('Relay adapter RED transfer pin mismatch')
PY
cp "$src" "$dst"
trap 'rm -f "$dst"' EXIT
cmp -s "$src" "$dst"
shasum -a 256 "$dst"
if [[ -n $(gofmt -l "$dst") ]]; then gofmt -d "$dst"; exit 1; fi
GOENV=off GOWORK=off GOPROXY=off go test -v -count=1 -timeout 120s ./cmd/arclet -run '^TestACPEditorRelayWire$'

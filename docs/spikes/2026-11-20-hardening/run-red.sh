#!/bin/bash
set -euo pipefail
cd "$1"
fixture=docs/spikes/2026-11-19-local-preview/run-fixture.sh
shasum -a 256 gate.sh "$fixture" docs/spikes/2026-11-20-import/hermes-schema.sql
# These checks record absent behavior in the base that runtime smoke alone
# cannot distinguish: the exact SQL shape, pre-chmod mask and gate coverage.
grep -nF 'OR s.request_id=$4' cmd/arclet/import.go
grep -nE 'net.Listen\("unix"|os.Chmod\(path, 0600\)' cmd/arclet/main.go
if ! grep -nF 'cmd/govulncheck@' "$fixture"; then echo 'ABSENT: govulncheck in fixture runner'; fi
grep -E 'golang.org/x/(text|crypto) ' go.mod
# A failing Go test must not suppress the independent CLI smoke result.
python3 - "$fixture" "$1" <<'PY'
from pathlib import Path
import subprocess
import sys
script = Path(sys.argv[1]).read_text().replace('go test -v -count=1 -timeout 4m ./...',
    'status=0\ngo test -v -count=1 -timeout 4m ./... || status=$?\necho "Go tests exit $status"')
result = subprocess.run(['/bin/bash', '-s', '--', sys.argv[2]], input=script + '\nexit "$status"\n', text=True)
sys.exit(result.returncode)
PY

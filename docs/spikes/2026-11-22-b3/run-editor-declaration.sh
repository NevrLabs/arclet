#!/bin/bash
set -euo pipefail
runner=docs/spikes/2026-11-22-b3/run-editor-declaration.sh
shasum -a 256 "$runner"
# The shared gate prints the same inputs to the receipt. Check all shipped
# inputs and this selector before running any tests.
/usr/bin/python3 - "$1" "$runner" <<'PY'
import hashlib
import sys
from pathlib import Path

paths = [str(p) for d in ('cmd', 'internal') for p in Path(d).rglob('*') if p.is_file()]
paths += [str(p) for p in Path('docs/plans').glob('*.py')]
paths += [str(p) for p in Path('docs/spikes').glob('*/*.sql')]
paths += ['go.mod', 'go.sum', 'scripts/gate.sh', 'docs/spikes/2026-11-19-local-preview/run-fixture.sh', sys.argv[2]]
wrapper = 'docs/spikes/2026-11-19-local-preview/run-fixture.sh'
manifest = ''.join(
    f'{hashlib.sha256(Path("gate.sh" if p == wrapper else p).read_bytes()).hexdigest()}  {p}\n'
    for p in sorted(paths)
).encode('ascii')
digest = hashlib.sha256(manifest).hexdigest()
print(f'declaration input pins={len(paths)} normalized-manifest={digest}', flush=True)
if len(paths) != len(set(paths)) or digest != sys.argv[1]:
    sys.exit('declaration input pin mismatch')
PY
for file in cmd/arclet/editor_declaration_test.go internal/engine/editor_declaration_test.go \
  cmd/arclet/main.go cmd/arclet/editor_ingress.go internal/engine/engine.go internal/engine/conversation.go; do
  if [[ -n $(gofmt -l "$file") ]]; then
    gofmt -d "$file"
    exit 1
  fi
done
case "$2" in
  red) go test -v -count=1 -timeout 70s ./cmd/arclet ./internal/engine -run '^TestEditorDeclaration(HTTP|SameLeaseRetry)$' ;;
  green)
    go test -v -count=1 -timeout 75s ./cmd/arclet -run '^Test(Editor(DeclarationHTTP|FirstAttemptHTTP|AdmissionHTTP|HolderHTTP|Revoke(Staged|HTTP))|ACPEditor(Custody|ConnectionLoss))$'
    go test -v -count=1 -timeout 45s ./internal/engine -run '^Test(Editor(DeclarationSameLeaseRetry|FirstAttemptClaim|ClaimDrain|ModelArguments|ResultFinish)|ReservedEditorTool|SubmitTurnOnce|TurnToolLoop|TurnToolAuthorityAcrossRecovery|CancelSettledEditorResult)$'
    ;;
  *) exit 2 ;;
esac

#!/bin/bash
set -euo pipefail
runner=docs/spikes/2026-11-22-b3/run-editor-spawn-only-green.sh
[[ -n ${ARCLET_TEST_DSN:-} ]]
shasum -a 256 "$runner" docs/spikes/2026-11-21-doctor/populated-v4.sql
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
print(f'spawn-only transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
if len(paths) != 86 or len(paths) != len(set(paths)) or digest != sys.argv[1]:
    sys.exit('spawn-only transfer pin mismatch')
PY
if [[ -n $(gofmt -l internal/engine/{conversation,engine,run,editor_spawn_only_test,editor_spawn_order_test}.go cmd/arclet/editor_declaration_test.go) ]]; then
  gofmt -d internal/engine/{conversation,engine,run,editor_spawn_only_test,editor_spawn_order_test}.go cmd/arclet/editor_declaration_test.go
  exit 1
fi
GOENV=off GOWORK=off GOPROXY=off go test -v -count=1 -timeout 45s ./internal/engine -run '^Test(Editor(SpawnOnly|SpawnOrder|DeclarationSameLeaseRetry|ModelArguments|ResultFinish)|ReservedEditorTool|SpawnCommitReceipt|CancelSettledEditorResult|CancelTurnTool|TurnContext(Boundary|MandatoryOverflow|DropsHistoryForTools|OversizeChild|LegacyAndDirectResults)|TurnTool(Loop|OrderingBeforeLaterTurn|StepLimit|AuthorityAcrossRecovery|LostResult)|TurnRejectsBadCalls)$'
GOENV=off GOWORK=off GOPROXY=off go test -v -count=1 -timeout 75s ./cmd/arclet -run '^TestEditorDeclarationHTTP$'

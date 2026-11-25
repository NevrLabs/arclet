#!/bin/bash
set -euo pipefail
# Run --manifest at the checkout root. Launch from an exact manifest mirror
# plus scripts/macbook-gate.py, with the default PG18 wrapper (no --runner/--red):
# python3 -u scripts/macbook-gate.py --out "$receipt" \
#   --include docs/spikes/2026-11-25-a9/run-model-selector.sh \
#   --include docs/spikes/2026-11-25-a9/model_selector_test.go.in \
#   --include docs/plans/model-selector-design.md \
#   --include docs/plans/model-selector-design-review.md \
#   -- /bin/bash docs/spikes/2026-11-25-a9/run-model-selector.sh "$digest" red
runner=docs/spikes/2026-11-25-a9/run-model-selector.sh
src=${runner%/*}/model_selector_test.go.in
dst=internal/engine/a9_model_selector_test.go
green_dst=internal/engine/a9_model_selector_green_test.go
includes=("$runner" "$src" docs/plans/model-selector-design.md docs/plans/model-selector-design-review.md)
if [[ $# != 1 || $1 != --manifest ]]; then
    if ! [[ $# -ge 1 && $# -le 2 && $1 =~ ^[0-9a-f]{64}$ && ${2:-red} =~ ^(red|green)$ && ( $# == 1 || -n $2 ) ]]; then
        printf 'usage: %s --manifest | <64-hex digest> [red|green]\n' "$runner" >&2
        exit 2
    fi
    if [[ -e .git || -L .git || -e $dst || -L $dst || -e $green_dst || -L $green_dst || -z ${ARCLET_TEST_DSN:-} ]]; then
        printf 'setup: require a disposable workspace, unstaged destinations and ARCLET_TEST_DSN\n' >&2
        exit 1
    fi
fi
mode=${2:-red}
/usr/bin/python3 - "$1" "$mode" "${includes[@]}" <<'PY'
import hashlib
import sys
from pathlib import Path

expected, mode, *includes = sys.argv[1:]
manifest_only = expected == '--manifest'
wrapper = 'docs/spikes/2026-11-19-local-preview/run-fixture.sh'
# Proposed GREEN allocation; agree on these paths before implementation.
added = {
    'internal/engine/migrations/0013_session_model.sql',
    'internal/engine/session_model.go',
    'internal/openai/registry.go',
}
# Pin the launcher's build trees without exclusions. Other shipped inputs
# are listed explicitly so unrelated smoke docs/SQL do not enter this lane.
paths = [str(p) for root in ('cmd', 'internal') for p in Path(root).rglob('*')
         if not p.is_dir() or p.is_symlink()]
paths += [
    'go.mod', 'go.sum', 'scripts/gate.sh', wrapper,
    'docs/plans/preview-smoke.py', 'docs/plans/tui-smoke.py',
    'docs/spikes/2026-11-20-import/hermes-schema.sql',
    'docs/spikes/2026-11-21-migrate/pre-ledger.sql',
    *includes,
]
if manifest_only and added & set(paths):
    mode = 'green'  # Partial GREEN inventories fail below.
want_added = added if mode == 'green' else set()
want = 105 + len(want_added)
rows, pins = [], {}
for key in sorted(paths):
    path = Path('gate.sh' if key == wrapper and not manifest_only else key)
    try:
        pins[key] = hashlib.sha256(path.read_bytes()).hexdigest() if not path.is_symlink() and path.is_file() else 'UNREADABLE'
    except OSError:
        pins[key] = 'UNREADABLE'
    rows.append(f'{pins[key]}  {key}\n')
manifest = ''.join(rows).encode('utf-8')
digest = hashlib.sha256(manifest).hexdigest()
print(f'A9 transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
if manifest_only:
    sys.stdout.write(manifest.decode('utf-8'))

def mismatch(message):
    if not manifest_only:
        sys.stdout.write(manifest.decode('utf-8'))
    sys.exit(message)

seen_added = added & pins.keys()
if ('UNREADABLE' in pins.values() or len(paths) != len(pins) or len(paths) != want
        or seen_added != want_added or expected not in ('--manifest', digest)):
    mismatch(f'A9 transfer pin mismatch (expected {want} files in {mode}; '
             f'missing added paths={sorted(want_added - seen_added)}; '
             f'unexpected added paths={sorted(seen_added - want_added)})')
bound = {
    includes[2]: '04af827012b09ef79ee1b12cd2caa12973a154dd2dcc20af4c18acf03738e1bd',
    includes[3]: 'b07527d91188da3daa899b3473a535945e8d2e7ea8a66ecddfadb05196839565',
}
if mode == 'red':
    bound.update({
        'internal/engine/engine.go': 'a38c7bf678fafd8b7556e36a003804de9bc0da629562b25cc604e7d8c78551c8',
        'internal/engine/conversation.go': '61973be9e4c07ee080a4aaf8d5b13739302d66f8f09b369228cb373f4c24deac',
        'internal/engine/run.go': 'e2fc0c3ae50823e46cc976474451636177b55a63cc28e2d50ba264f389699eda',
        'internal/engine/migrate.go': '2d7d5537ad13be6800d3ad75e5050aff4b7fe8ee79b3a076e9ba4548d31324a7',
        'internal/openai/client.go': 'cf672b4f7186bb44fc05ec3d35ba7528c6ff89a908552256149f837b959b6c14',
    })
for key, want_digest in bound.items():
    if pins.get(key) != want_digest:
        mismatch(f'A9 bound input mismatch: {key}')
PY
if [[ $1 == --manifest ]]; then exit 0; fi

version=${GOTOOLCHAIN:?setup: missing gate toolchain pin}
export GOENV=off GOWORK=off GOFLAGS=-mod=readonly GOPROXY=off GONOPROXY=none GOSUMDB=off GOTOOLCHAIN=local
export PGPASSFILE="$PWD/.a9-no-pgpass"
if [[ -e $PGPASSFILE || -L $PGPASSFILE ]]; then
    printf 'setup: fixture password-file path must be absent\n' >&2
    exit 1
fi
if [[ $(go env GOVERSION) != "$version" ]]; then
    export PATH="$(go env GOMODCACHE)/golang.org/toolchain@v0.0.1-$version.$(go env GOHOSTOS)-$(go env GOHOSTARCH)/bin:$PATH"
fi
if [[ $(go env GOVERSION) != "$version" ]]; then
    printf 'setup: pinned toolchain %s not installed or cached\n' "$version" >&2
    exit 1
fi

(set -o noclobber; : > "$dst")
green_staged=0
trap 'rm -f "$dst"; if [[ $green_staged == 1 ]]; then rm -f "$green_dst"; fi' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cp "$src" "$dst"
cmp -s "$src" "$dst"
shasum -a 256 "$runner" "$dst" "${includes[2]}" "${includes[3]}"
gofmt="$(go env GOROOT)/bin/gofmt"
check_format() {
    local formatted
    formatted=$("$gofmt" -l "$1")
    if [[ -n $formatted ]]; then
        printf 'setup: staged fixture is not gofmt clean: %s\n' "$1" >&2
        exit 1
    fi
}
check_format "$dst"
run_test() {
    go test -count=1 -v -timeout 180s -run '^TestA9ModelSelector$' ./internal/engine/ -args "$mode"
}
if [[ $mode == red ]]; then
    run_test
    exit 0
fi

# GREEN only: this binding requires the proposed production API. It only
# supplies operator config and calls the setter; it does not route requests.
(set -o noclobber; : > "$green_dst")
green_staged=1
cat > "$green_dst" <<'GO'
package engine_test

import (
	"context"
	"testing"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/openai"
)

func init() { a9ConfigureNamed = a9NamedModelSwitch }

func a9NamedModelSwitch(t *testing.T, ctx context.Context, e *engine.Engine, baseA, baseB string) func(context.Context) error {
	t.Helper()
	defaultChoice := engine.ModelChoice{ProviderID: a9ProviderA, ModelID: a9ModelA}
	registry, err := openai.NewModelRegistry(ctx, e.Pool, nil, false, defaultChoice, []openai.NamedProvider{
		{ID: a9ProviderA, Wire: "openai-chat", BaseURL: baseA, Models: []openai.NamedModel{
			{ID: a9ModelA, Label: "Fixture A", ContextTokens: 8192},
		}},
		{ID: a9ProviderB, Wire: "openai-chat", BaseURL: baseB, Models: []openai.NamedModel{
			{ID: a9ModelB, Label: "Fixture B", ContextTokens: 8192},
		}},
	})
	a9Must(t, "construct named A/B registry", err)
	e.ModelRegistry = registry
	return func(ctx context.Context) error {
		return e.SetSessionModel(ctx, a9Session, engine.ModelChoice{ProviderID: a9ProviderB, ModelID: a9ModelB})
	}
}
GO
shasum -a 256 "$green_dst"
check_format "$green_dst"
run_test

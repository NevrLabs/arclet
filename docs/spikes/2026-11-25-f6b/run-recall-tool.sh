#!/bin/bash
set -euo pipefail
# Use --manifest in the adopted checkout. Run via the standard MacBook
# launcher, which supplies the disposable workspace and PostgreSQL 18.
runner=docs/spikes/2026-11-25-f6b/run-recall-tool.sh
src=${runner%/*}/recall_tool_test.go.in
dst=cmd/arclet/recall_tool_test.go
includes=("$runner" "$src" docs/plans/session-recall-tool-design.md docs/plans/session-recall-tool-design-review.md)
if [[ $# != 1 || $1 != --manifest ]]; then
    if ! [[ $# -ge 1 && $# -le 2 && $1 =~ ^[0-9a-f]{64}$ && ${2:-red} =~ ^(red|green)$ && ( $# == 1 || -n $2 ) ]]; then
        printf 'usage: %s --manifest | <64-hex digest> [red|green]\n' "$runner" >&2
        exit 2
    fi
    if [[ -e .git || -L .git || -e $dst || -L $dst || -z ${ARCLET_TEST_DSN:-} ]]; then
        printf 'setup: require a disposable workspace, unstaged destination and ARCLET_TEST_DSN\n' >&2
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
added = 'internal/engine/session_recall.go'
# cmd/ and internal/ are the launcher's build input trees. No filters;
# an input unsupported by the launcher (e.g. a cache file) fails the pin check.
paths = [str(p) for root in ('cmd', 'internal') for p in Path(root).rglob('*')
         if not p.is_dir() or p.is_symlink()]
# Run the launcher from a disposable mirror populated from this manifest,
# plus the launcher itself. Its automatic globs then see only these inputs.
paths += [
    'go.mod', 'go.sum', 'scripts/gate.sh', wrapper,
    'docs/plans/preview-smoke.py', 'docs/plans/tui-smoke.py',
    'docs/spikes/2026-11-20-import/hermes-schema.sql',
    'docs/spikes/2026-11-21-migrate/pre-ledger.sql',
    *includes,
]
if manifest_only and added in paths:
    mode = 'green'
# Owner re-pin 2026-11-25: SR-07 adopted (+0012, main.go/migrate.go rebound).
want = 104 + (mode == 'green')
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
print(f'F6b transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
if manifest_only:
    sys.stdout.write(manifest.decode('utf-8'))
if ('UNREADABLE' in pins.values() or len(paths) != len(pins) or len(paths) != want
        or (added in pins) != (mode == 'green') or expected not in ('--manifest', digest)):
    if not manifest_only:
        sys.stdout.write(manifest.decode('utf-8'))
    sys.exit(f'F6b transfer pin mismatch (expected {want} files in {mode})')
bound = {
    includes[2]: 'e7db7bf49e33bce75cbcb086aa053bf5e830565d4c04458398b319e559d0dcf3',
    includes[3]: 'bb5f81f7f28029ce742a8a13f31c8d953e2c7ed4b05217d46c846302632dd254',
    'internal/engine/engine.go': 'a38c7bf678fafd8b7556e36a003804de9bc0da629562b25cc604e7d8c78551c8',
    'internal/engine/migrate.go': '2d7d5537ad13be6800d3ad75e5050aff4b7fe8ee79b3a076e9ba4548d31324a7',
    'internal/engine/schedule.go': '5cc98c5655cf534e76e50aa1654e7e6a61bf6d03b764c21814e7ef06caf19759',
    'internal/tools/tools.go': '43e62361b62ca6b927ca59c486aa0318fb6df9c59e79fb94f48fa102eea5400e',
}
if mode == 'red':
    bound.update({
        'cmd/arclet/main.go': '58bb76be667c8e163b689940e5f2defac19fa736d924c968e00a76e33fdcc4a0',
        'internal/engine/search.go': '07c48760af1b4daf6f541addb3bb6a33a6676cf01cc674bbb63faec89ccb0188',
        'internal/engine/conversation.go': '2248cc58f7e93157fea394ed8b98c097624a6e18a8258190fb8a80081716b4fb',
        'internal/engine/run.go': '4330588a3f913cc0861ec4985c82aa72094dd1371aa5dba9f3d049c4d29a04d2',
    })
for key, want_digest in bound.items():
    if pins.get(key) != want_digest:
        sys.exit(f'F6b bound input mismatch: {key}')
trailer = b'7af3a9513379df55ec32697e10cf00b41262ce47e680f32fbdd6867467bcaf92'
review = Path(includes[3]).read_bytes()
prefix, marker, suffix = review.partition(b'REPORT docs/plans/session-recall-tool-design-review.md sha256 ')
if not marker or suffix.strip() != trailer + b' VERDICT GO-with-amendments' or hashlib.sha256(prefix).hexdigest().encode() != trailer:
    sys.exit('F6b review trailer mismatch')
PY
if [[ $1 == --manifest ]]; then exit 0; fi

version=${GOTOOLCHAIN:?setup: missing gate toolchain pin}
export GOENV=off GOWORK=off GOFLAGS=-mod=readonly GOPROXY=off GONOPROXY=none GOSUMDB=off GOTOOLCHAIN=local
export PGPASSFILE=/dev/null
if [[ $(go env GOVERSION) != "$version" ]]; then
    export PATH="$(go env GOMODCACHE)/golang.org/toolchain@v0.0.1-$version.$(go env GOHOSTOS)-$(go env GOHOSTARCH)/bin:$PATH"
fi
if [[ $(go env GOVERSION) != "$version" ]]; then
    printf 'setup: pinned toolchain %s not installed or cached\n' "$version" >&2
    exit 1
fi
(set -o noclobber; : > "$dst")
trap 'rm -f "$dst"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cp "$src" "$dst"
cmp -s "$src" "$dst"
shasum -a 256 "$runner" "$dst" "${includes[2]}" "${includes[3]}"
gofmt="$(go env GOROOT)/bin/gofmt"
formatted=$("$gofmt" -l "$dst")
if [[ -n $formatted ]]; then printf 'setup: staged fixture is not gofmt clean\n' >&2; exit 1; fi
go test -count=1 -v -timeout 420s -run '^TestF6bRecallTool$' ./cmd/arclet/ -args "$mode"

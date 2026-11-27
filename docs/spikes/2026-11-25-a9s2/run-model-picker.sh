#!/bin/bash
set -euo pipefail
umask 077
# Owner gate only: project the --manifest rows to a private mirror, verifying
# the copied bytes and manifest. From the mirror, invoke the local launcher:
# python3 -u <checkout>/scripts/macbook-gate.py --out <absolute-receipt> \
#   --runner docs/spikes/2026-11-25-a9s2/run-model-picker.sh \
#   --include docs/spikes/2026-11-25-a9s2/model_picker_smoke.py \
#   --include docs/plans/model-selector-design.md \
#   --include docs/plans/model-selector-design-review.md \
#   --include docs/plans/model-selector-impl-review.md -- <digest> red|green
# No launcher --red: this runner owns mode selection and provisions PG18.
# The two write-default donor files were bound in the source checkout only.
runner=docs/spikes/2026-11-25-a9s2/run-model-picker.sh
smoke=${runner%/*}/model_picker_smoke.py
includes=(
    "$smoke"
    docs/plans/model-selector-design.md
    docs/plans/model-selector-design-review.md
    docs/plans/model-selector-impl-review.md
)
if [[ $# != 1 || $1 != --manifest ]]; then
    if ! [[ $# -ge 2 && $# -le 3 && $1 == /*/arclet-gate.* && $2 =~ ^[0-9a-f]{64}$ && ${3:-red} =~ ^(red|green)$ && ( $# == 2 || -n $3 ) ]]; then
        printf 'usage: %s --manifest | <gate workspace> <64-hex digest> [red|green]\n' "$runner" >&2
        exit 2
    fi
    cd "$1"
    shift
    if [[ -e .git || -L .git || ! -f gate.sh || -L gate.sh ]]; then
        printf 'setup: require a disposable launcher workspace and root gate.sh\n' >&2
        exit 1
    fi
fi
mode=${2:-red}
/usr/bin/python3 - "$1" "$mode" "$runner" "${includes[@]}" <<'PY'
import hashlib
import sys
from pathlib import Path

expected, mode, wrapper, *includes = sys.argv[1:]
manifest_only = expected == '--manifest'
added = {'cmd/arclet/model.go'}
sources = {str(p) for root in ('cmd', 'internal') for p in Path(root).rglob('*')
           if not p.is_dir() or p.is_symlink()}
paths = [*sources, 'go.mod', 'go.sum', 'scripts/gate.sh', 'docs/plans/preview-smoke.py', wrapper, *includes]
if manifest_only and added.intersection(sources):
    mode = 'green'
needed = added if mode == 'green' else set()
want = 108 + len(needed)
baseline_paths = hashlib.sha256(''.join(f'{p}\n' for p in sorted(sources - needed)).encode()).hexdigest()
want_baseline_paths = 'b9afdd42ab9362b2140478fc6888d41b9f13bd22053c8dd7161948630c44261a'
rows, pins = [], {}
for key in sorted(paths):
    path = Path('gate.sh' if key == wrapper and not manifest_only else key)
    try:
        pins[key] = hashlib.sha256(path.read_bytes()).hexdigest() if not path.is_symlink() and path.is_file() else 'UNREADABLE'
    except OSError:
        pins[key] = 'UNREADABLE'
    rows.append(f'{pins[key]}  {key}\n')
manifest = ''.join(rows)
digest = hashlib.sha256(manifest.encode('utf-8')).hexdigest()
print(f'A9S2 transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
bound = {
    includes[1]: '04af827012b09ef79ee1b12cd2caa12973a154dd2dcc20af4c18acf03738e1bd',
    includes[2]: 'b07527d91188da3daa899b3473a535945e8d2e7ea8a66ecddfadb05196839565',
    includes[3]: 'e02dd9272fdf63abce2f506111d87b45aacc9ad7bfdbfd7917935d816acfd005',
    'scripts/gate.sh': 'd55dbb0a3e8edcda16671583feaaa004415a4a53f2580e0116ebda628cb543f9',
    'cmd/arclet/skill.go': 'd01edd17e4359aa8ad72cae3bbf6cac475b96d339e7566c0cd479349e15d477e',
    'internal/openai/registry.go': '0efb619295a904e7627451db373689d58b980f7b7a8b3c953a59a6bcb7238f52',
    'internal/openai/client.go': 'cf672b4f7186bb44fc05ec3d35ba7528c6ff89a908552256149f837b959b6c14',
}
if mode == 'red':
    bound.update({
        'docs/plans/preview-smoke.py': '10d2d2078daf1207d17f104b9dea4f711e51a79a6aea2282b865b707f3ef3657',
        'cmd/arclet/main.go': '8235331502e3ba68931018d999da2911c9e5cce26a6ba5acdeff1b19e3f14af1',
        'cmd/arclet/acp.go': '6875e6433c343e1dbaad17ffbf8c547e0d97f43f21b2c3106c528d6b2ae8d6c3',
        'internal/engine/session_model.go': '4344dc67d95a81b778ad858daa5c6c06147619d1094ea75c0745810b8c7d6127',
    })
wrong = sorted(k for k, pin in bound.items() if pins.get(k) != pin)
observed_added = added.intersection(pins)
mismatch = ('UNREADABLE' in pins.values() or len(paths) != len(pins) or len(paths) != want
            or observed_added != needed or baseline_paths != want_baseline_paths
            or wrong or expected not in ('--manifest', digest))
if manifest_only or mismatch:
    sys.stdout.write(manifest)
if mismatch:
    sys.exit(f'A9S2 pin mismatch in {mode}: expected {want} files and added {sorted(needed)}; '
             f'observed {len(paths)} files and added {sorted(observed_added)}; bound inputs changed: {wrong}; '
             f'baseline path digest got {baseline_paths}, want {want_baseline_paths}')
PY
if [[ $1 == --manifest ]]; then exit 0; fi

export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
pg=$HOME/.cache/arclet-spike/postgresql-18.7.0-aarch64-apple-darwin/bin
version=$(sed -n 's/^export GOTOOLCHAIN=//p' scripts/gate.sh)
[[ $version =~ ^go[0-9]+\.[0-9]+\.[0-9]+$ ]] || { printf 'setup: missing gate toolchain pin\n' >&2; exit 1; }
export GOENV=off GOWORK=off GOFLAGS=-mod=readonly GOPROXY=off GONOPROXY=none GOSUMDB=off GOTOOLCHAIN=local
if [[ $(go env GOVERSION) != "$version" ]]; then
    export PATH="$(go env GOMODCACHE)/golang.org/toolchain@v0.0.1-$version.$(go env GOHOSTOS)-$(go env GOHOSTARCH)/bin:$PATH"
fi
[[ $(go env GOVERSION) == "$version" ]] || { printf 'setup: pinned toolchain %s not installed or cached\n' "$version" >&2; exit 1; }
go version
pg_version=$("$pg/pg_ctl" --version)
printf '%s\n' "$pg_version"
[[ $pg_version == 'pg_ctl (PostgreSQL) 18.'* ]] || { printf 'setup: expected PostgreSQL 18\n' >&2; exit 1; }

D=$(mktemp -d /private/tmp/a9s2.XXXXXX)
smoke_pid=
cleanup() {
    if [[ -n $smoke_pid ]]; then
        kill -TERM "$smoke_pid" 2>/dev/null || true
        wait "$smoke_pid" || true
    fi
    if "$pg/pg_ctl" -D "$D/data" -m fast -w stop >/dev/null 2>&1 || [[ ! -f $D/data/postmaster.pid ]]; then
        rm -rf "$D"
    else
        printf 'setup: cannot stop scratch PostgreSQL; leaving %s for cleanup\n' "$D" >&2
        return 1
    fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

mkdir "$D/sock"
"$pg/initdb" -D "$D/data" -U arclet -A trust --locale=C -E UTF8 --no-sync >/dev/null
"$pg/pg_ctl" -D "$D/data" -l "$D/pg.log" -w -o "-k $D/sock -c listen_addresses='' -p 54329 -c synchronous_commit=on -c fsync=on" start
shasum -a 256 gate.sh "${includes[@]}" docs/plans/preview-smoke.py
go build -o "$D/arclet" ./cmd/arclet
/usr/bin/env -i PATH=/usr/bin:/bin /usr/bin/python3 -u "$smoke" "$mode" "$D/arclet" "$pg" "$D" &
smoke_pid=$!
status=0
wait "$smoke_pid" || status=$?
smoke_pid=
exit "$status"

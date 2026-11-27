#!/bin/bash
set -euo pipefail
umask 077
# Owner gate only: copy only verified --manifest rows and the unchanged local
# launcher to a private projection. Recheck the manifest there, then run:
# python3 -u <checkout>/scripts/macbook-gate.py --out <absolute-receipt> \
#   --runner docs/spikes/2026-11-25-cards/run-tool-cards.sh \
#   --include docs/spikes/2026-11-25-cards/tool_cards_smoke.py \
#   --include docs/plans/acp-tool-cards-design.md \
#   --include docs/plans/acp-tool-cards-design-review.md \
#   --include docs/spikes/2026-11-25-a9s2/model_picker_smoke.py \
#   --include docs/spikes/2026-11-25-a9s2/run-model-picker.sh -- <digest> red|green
# No launcher --red. This wrapper owns mode selection and provisions PG18.
# Raw ACP traces stay private in the disposable launcher workspace, not the receipt.
runner=docs/spikes/2026-11-25-cards/run-tool-cards.sh
smoke=${runner%/*}/tool_cards_smoke.py
includes=(
    "$smoke"
    docs/plans/acp-tool-cards-design.md
    docs/plans/acp-tool-cards-design-review.md
    docs/spikes/2026-11-25-a9s2/model_picker_smoke.py
    docs/spikes/2026-11-25-a9s2/run-model-picker.sh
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
added = {'cmd/arclet/toolcards.go'}  # proposed GREEN path; owner rebinds after picker adoption
sources = {str(p) for root in ('cmd', 'internal') for p in Path(root).rglob('*')
           if not p.is_dir() or p.is_symlink()}
preview = 'docs/plans/preview-smoke.py'
paths = [*sources, 'go.mod', 'go.sum', 'scripts/gate.sh', preview, wrapper, *includes]
if manifest_only and added.intersection(sources):
    mode = 'green'
needed = added if mode == 'green' else set()
want = 110 + len(needed)
baseline_paths = hashlib.sha256(''.join(f'{p}\n' for p in sorted(sources - needed)).encode()).hexdigest()
want_baseline_paths = '06b0b4ed4c9689dd9d6ed54f40b352a86f3acbbd2a32b6b4fa3b1f9f0e9e9376'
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
print(f'TOOL-CARDS transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
bound = {
    includes[1]: 'f8d6d390b9b7459b8aac1185f158db0018e7ad76110f7b57e1c7243714b49d1d',
    includes[2]: '8a4d3c4862e68922aa896db5bc421a76a5fbaeeb3443d1a174f0aa6df1050543',
    includes[3]: 'a21cf045419d036357a9e98b614006653277d91b392425dc2f93e142c6d87320',
    includes[4]: 'e4873add5eb5eecafd73abf5227a4012cb359e67aed79aed63a01b6384b37334',
}
if mode == 'red':
    bound[preview] = '10d2d2078daf1207d17f104b9dea4f711e51a79a6aea2282b865b707f3ef3657'
wrong = sorted(k for k, pin in bound.items() if pins.get(k) != pin)
observed_added = added.intersection(sources)
unshippable = sorted(p for p in sources if '__pycache__' in p or p.endswith('.pyc'))
mismatch = ('UNREADABLE' in pins.values() or len(paths) != len(pins) or len(paths) != want
            or observed_added != needed or baseline_paths != want_baseline_paths
            or wrong or unshippable or expected not in ('--manifest', digest))
if manifest_only or mismatch:
    sys.stdout.write(manifest)
if mismatch:
    sys.exit(f'TOOL-CARDS pin mismatch in {mode}: expected {want} files and added {sorted(needed)}; '
             f'observed {len(paths)} files and added {sorted(observed_added)}; bound inputs changed: {wrong}; '
             f'unshippable: {unshippable}; baseline path digest got {baseline_paths}, want {want_baseline_paths}')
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

D=$(mktemp -d /private/tmp/cards.XXXXXX)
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

mkdir "$D/sock" tool-cards-wire
"$pg/initdb" -D "$D/data" -U arclet -A trust --locale=C -E UTF8 --no-sync >/dev/null
"$pg/pg_ctl" -D "$D/data" -l "$D/pg.log" -w -o "-k $D/sock -c listen_addresses='' -p 54329 -c synchronous_commit=on -c fsync=on" start
shasum -a 256 gate.sh "${includes[@]}" docs/plans/preview-smoke.py
go build -o "$D/arclet" ./cmd/arclet
/usr/bin/env -i PATH=/usr/bin:/bin /usr/bin/python3 -u "$smoke" "$mode" "$D/arclet" "$pg" "$D" "$PWD/tool-cards-wire" &
smoke_pid=$!
status=0
wait "$smoke_pid" || status=$?
smoke_pid=
exit "$status"

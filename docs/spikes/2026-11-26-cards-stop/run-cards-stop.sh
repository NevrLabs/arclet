#!/bin/bash
set -euo pipefail
umask 077
# Owner GREEN only: project exactly the verified --manifest rows plus the
# unchanged launcher. Recheck the manifest in the projection, then run there:
# python3 -u <checkout>/scripts/macbook-gate.py --out <absolute-receipt> \
#   --runner docs/spikes/2026-11-26-cards-stop/run-cards-stop.sh \
#   --include docs/spikes/2026-11-26-cards-stop/cards_stop_smoke.py \
#   --include docs/plans/acp-tool-cards-design.md \
#   --include docs/plans/acp-tool-cards-impl-review.md \
#   --include docs/spikes/2026-11-25-cards/tool_cards_smoke.py \
#   --include docs/spikes/2026-11-25-a9s2/model_picker_smoke.py -- <digest> green
# No launcher --red. The launcher ships this wrapper as root gate.sh.
runner=docs/spikes/2026-11-26-cards-stop/run-cards-stop.sh
smoke=${runner%/*}/cards_stop_smoke.py
includes=(
    "$smoke"
    docs/plans/acp-tool-cards-design.md
    docs/plans/acp-tool-cards-impl-review.md
    docs/spikes/2026-11-25-cards/tool_cards_smoke.py
    docs/spikes/2026-11-25-a9s2/model_picker_smoke.py
)
if [[ $# != 1 || $1 != --manifest ]]; then
    if ! [[ $# == 3 && $1 == /*/arclet-gate.* && $2 =~ ^[0-9a-f]{64}$ && $3 == green ]]; then
        printf 'usage: %s --manifest | <gate workspace> <64-hex digest> green\n' "$runner" >&2
        exit 2
    fi
    cd "$1"
    shift
    if [[ -e .git || -L .git || ! -f gate.sh || -L gate.sh ]]; then
        printf 'FAIL: setup: expected a disposable launcher workspace and root gate.sh\n' >&2
        exit 1
    fi
fi
/usr/bin/python3 - "$1" "$runner" "${includes[@]}" <<'PY'
import hashlib
import sys
from pathlib import Path

expected, wrapper, *includes = sys.argv[1:]
manifest_only = expected == '--manifest'
# Match scripts/macbook-gate.py: whole build trees, auto-shipped Python/SQL,
# module files, shared gate, selected wrapper slot and explicit includes.
auto = [p for pattern in ('plans/*.py', 'spikes/*/*.sql') for p in Path('docs').glob(pattern)]
sources = [p for root in ('cmd', 'internal') for p in Path(root).rglob('*')
           if p.is_symlink() or not p.is_dir()]
paths = sorted(map(str, [*sources, *auto, 'go.mod', 'go.sum', 'scripts/gate.sh', wrapper, *includes]))
want = 119  # 104 build-tree + 6 automatic docs + 3 module/shared + 1 wrapper + 5 includes
want_paths = '6e1bc569572343ae3d03e99a2017ed6a18054da8b08ce02bdd0f3237c072570b'
path_digest = hashlib.sha256(''.join(p + '\n' for p in paths).encode()).hexdigest()
unshippable = [p for p in paths if any('__pycache__' in part or part.endswith('.pyc') for part in Path(p).parts)]
rows, pins = [], {}
for key in paths:
    path = Path('gate.sh' if key == wrapper and not manifest_only else key)
    try:
        pin = (hashlib.sha256(path.read_bytes()).hexdigest()
               if key not in unshippable and not path.is_symlink() and path.is_file() else 'UNREADABLE')
    except OSError:
        pin = 'UNREADABLE'
    pins[key] = pin
    rows.append(f'{pin}  {key}\n')
manifest = ''.join(rows)
digest = hashlib.sha256(manifest.encode()).hexdigest()
print(f'CARDS-STOP transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
bound = {
    'docs/plans/acp-tool-cards-design.md': 'f8d6d390b9b7459b8aac1185f158db0018e7ad76110f7b57e1c7243714b49d1d',
    'docs/plans/acp-tool-cards-impl-review.md': 'f56301937be7937f665c2d33957ee16f4c39a5acace55d9b1c7d884980b12d91',
    'docs/plans/preview-smoke.py': '0b4ef059c4e14194a206257121e345fdefefc977e758d9ab19316e713dfa265c',
    'docs/spikes/2026-11-25-cards/tool_cards_smoke.py': '0ed8f6f2278bd8f9e5b11f6943b1312e534250b002f7e26ca176be20ff8798e1',
    'docs/spikes/2026-11-25-a9s2/model_picker_smoke.py': 'a21cf045419d036357a9e98b614006653277d91b392425dc2f93e142c6d87320',
    'cmd/arclet/acp.go': 'ea733ea2c6e690dd5621aa56662a4a2420294edcea97f7f99e5c971c425922bc',
    'cmd/arclet/main.go': '3b1b12fe08be85dad20373679469fc3d71d2b47a7e5b352f360a6ad4f32de661',
    'cmd/arclet/toolcards.go': '56d0f76c066280feeb40ff37ac28e1998f7f17da6d2a2a1b2825301094918606',
    'internal/engine/engine.go': '87bb921a4400bfeac2f2e233415280bcd4b475d55a78e47d6766482611e096d8',
    'internal/engine/run.go': '1f2fc977360b4283eb3e3eb847ff316e7d71ed77821dea3b9245048631ce5060',
    'internal/engine/workspace_write.go': 'a921779fe67efc9b0eeff8008a51073c0da232a6240a9d9bb6e6ec46a04f70f2',
    'internal/engine/workspace_undo.go': '39b90e604231b61b29d4142fce4ef63d398c1e67cecd1006ce3c7a896605df28',
}
wrong = sorted(k for k, pin in bound.items() if pins.get(k) != pin)
mismatch = ('UNREADABLE' in pins.values() or len(paths) != want or len(pins) != want or
            path_digest != want_paths or wrong or expected not in ('--manifest', digest))
if manifest_only or mismatch:
    sys.stdout.write(manifest)
if mismatch:
    sys.exit(f'FAIL: CARDS-STOP pin mismatch: expected {want} files, got {len(paths)} ({len(pins)} unique); '
             f'bound inputs changed: {wrong}; unshippable: {unshippable}; '
             f'path digest got {path_digest}, want {want_paths}; digest matched={expected in ("--manifest", digest)}')
PY
if [[ $1 == --manifest ]]; then exit 0; fi

export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
pg=$HOME/.cache/arclet-spike/postgresql-18.7.0-aarch64-apple-darwin/bin
version=$(sed -n 's/^export GOTOOLCHAIN=//p' scripts/gate.sh)
[[ $version =~ ^go[0-9]+\.[0-9]+\.[0-9]+$ ]] || { printf 'FAIL: setup: missing gate toolchain pin\n' >&2; exit 1; }
export GOENV=off GOWORK=off GOFLAGS=-mod=readonly GOPROXY=off GONOPROXY=none GOSUMDB=off GOTOOLCHAIN=local
if [[ $(go env GOVERSION) != "$version" ]]; then
    export PATH="$(go env GOMODCACHE)/golang.org/toolchain@v0.0.1-$version.$(go env GOHOSTOS)-$(go env GOHOSTARCH)/bin:$PATH"
fi
[[ $(go env GOVERSION) == "$version" ]] || { printf 'FAIL: setup: pinned toolchain unavailable\n' >&2; exit 1; }
pg_version=$("$pg/pg_ctl" --version)
[[ $pg_version == 'pg_ctl (PostgreSQL) 18.'* ]] || { printf 'FAIL: setup: expected PostgreSQL 18\n' >&2; exit 1; }
printf 'EVIDENCE: toolchain %s; %s\n' "$version" "$pg_version"

D=$(mktemp -d /private/tmp/cards-stop.XXXXXX)
smoke_pid=
cleanup() {
    if [[ -n $smoke_pid ]]; then
        kill -TERM "$smoke_pid" 2>/dev/null || true
        wait "$smoke_pid" || true
    fi
    if "$pg/pg_ctl" -D "$D/data" -m fast -w stop >/dev/null 2>&1 || [[ ! -f $D/data/postmaster.pid ]]; then
        rm -rf "$D"
    else
        printf 'FAIL: setup: cannot stop disposable PostgreSQL; retained %s\n' "$D" >&2
        return 1
    fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Captured setup logs and ACP traces stay private in the launcher workspace.
mkdir "$D/sock" cards-stop-wire
setup() {
    local stage=$1 status=0
    shift
    "$@" >"cards-stop-wire/$stage.log" 2>&1 || status=$?
    if [[ $status != 0 ]]; then
        printf 'FAIL: setup: %s exit=%s (details withheld)\n' "$stage" "$status" >&2
        return "$status"
    fi
}
setup initdb "$pg/initdb" -D "$D/data" -U arclet -A trust --locale=C -E UTF8 --no-sync
setup pg-start "$pg/pg_ctl" -D "$D/data" -l "$PWD/cards-stop-wire/postgresql.log" -w \
    -o "-k $D/sock -c listen_addresses='' -p 54329 -c synchronous_commit=on -c fsync=on" start
shasum -a 256 gate.sh "${includes[@]}" docs/plans/preview-smoke.py
setup build go build -o "$D/arclet" ./cmd/arclet
/usr/bin/env -i PATH=/usr/bin:/bin /usr/bin/python3 -u "$smoke" green "$D/arclet" "$pg" "$D" "$PWD/cards-stop-wire" &
smoke_pid=$!
status=0
wait "$smoke_pid" || status=$?
smoke_pid=
exit "$status"

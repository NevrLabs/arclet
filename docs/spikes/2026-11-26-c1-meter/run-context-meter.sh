#!/bin/bash
set -euo pipefail
umask 077
# From the bound checkout, capture --manifest successfully before launching:
# python3 -u scripts/macbook-gate.py --red --out <fresh-red-receipt> \
#   --runner docs/spikes/2026-11-26-c1-meter/run-context-meter.sh \
#   --include docs/spikes/2026-11-26-c1-meter/context_meter_smoke.py \
#   --include docs/plans/context-reasoning-design.md \
#   --include docs/spikes/2026-11-25-a9s2/model_picker_smoke.py \
#   --include docs/spikes/2026-11-25-cards/tool_cards_smoke.py -- <digest> red
# For GREEN omit launcher --red, use the new --manifest digest and pass green.
runner=docs/spikes/2026-11-26-c1-meter/run-context-meter.sh
smoke=${runner%/*}/context_meter_smoke.py
includes=(
    "$smoke"
    docs/plans/context-reasoning-design.md
    docs/spikes/2026-11-25-a9s2/model_picker_smoke.py
    docs/spikes/2026-11-25-cards/tool_cards_smoke.py
)
if [[ $# != 1 || $1 != --manifest ]]; then
    if ! [[ $# == 3 && $1 == /*/arclet-gate.* && $2 =~ ^[0-9a-f]{64}$ && $3 =~ ^(red|green)$ ]]; then
        printf 'FAIL: setup: usage: %s --manifest | <gate workspace> <64-hex digest> red|green\n' "$runner" >&2
        exit 2
    fi
    cd "$1"
    shift
    if [[ -e .git || -L .git || ! -f gate.sh || -L gate.sh ]]; then
        printf 'FAIL: setup: expected disposable launcher workspace and root gate.sh\n' >&2
        exit 1
    fi
fi
mode=${2:-red}
/usr/bin/python3 - "$1" "$mode" "$runner" "${includes[@]}" <<'PY'
import hashlib
import re
import sys
from pathlib import Path

expected, mode, wrapper, *includes = sys.argv[1:]
manifest_only = expected == '--manifest'
shared = 'scripts/gate.sh'
added = 'internal/engine/migrations/0015_context_estimate.sql'
auto = [str(p) for pattern in ('plans/*.py', 'spikes/*/*.sql') for p in Path('docs').glob(pattern)]
sources = [str(p) for root in ('cmd', 'internal') for p in Path(root).rglob('*')
           if p.is_symlink() or not p.is_dir()]
paths = sorted([*sources, *auto, 'go.mod', 'go.sum', shared, wrapper, *includes])
if manifest_only and added in paths:
    mode = 'green'
want = 118 + (mode == 'green')  # cards-stop's 119-row donor, with one fewer explicit include
baseline = ''.join(x + '\n' for x in paths if x != added)
path_digest = hashlib.sha256(baseline.encode()).hexdigest()
want_paths = '2144ad9a37bdb91702fae01e5c5aa26ab01a5e70ecb33a0d1127f53516de0b22'
rows, pins, original_shared = [], {}, None
for key in paths:
    path = Path('gate.sh' if key == wrapper and not manifest_only else key)
    try:
        if path.is_symlink() or not path.is_file() or any('__pycache__' in p or p.endswith('.pyc') for p in path.parts):
            raise OSError
        data = path.read_bytes()
        if key == shared and manifest_only and mode == 'red':
            # The launcher's --red strips the shared script's two sweep lines.
            # Validate the full local input too, but hash the bytes being shipped.
            original_shared = hashlib.sha256(data).hexdigest()
            data = ''.join(line for line in data.decode().splitlines(True)
                           if not line.startswith(('go vet ', 'go test '))).encode()
        pins[key] = hashlib.sha256(data).hexdigest()
    except (OSError, UnicodeError):
        pins[key] = 'UNREADABLE'
    rows.append(f'{pins[key]}  {key}\n')
manifest = ''.join(rows)
digest = hashlib.sha256(manifest.encode()).hexdigest()
print(f'C1 transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
shared_full = 'd55dbb0a3e8edcda16671583feaaa004415a4a53f2580e0116ebda628cb543f9'
bound = {
    includes[1]: '1c30e6fdd4db7d60224e0b602779b539d21260c97582d8662069779323bad557',
    includes[2]: 'a21cf045419d036357a9e98b614006653277d91b392425dc2f93e142c6d87320',
    includes[3]: '0ed8f6f2278bd8f9e5b11f6943b1312e534250b002f7e26ca176be20ff8798e1',
    shared: shared_full if mode == 'green' else '2eb5bb0a119753a1a2f91e6cc0237ed83c1163641308119b652c21ae588c30d0',
    'cmd/arclet/main.go': '3b1b12fe08be85dad20373679469fc3d71d2b47a7e5b352f360a6ad4f32de661',
    'internal/engine/run.go': '1f2fc977360b4283eb3e3eb847ff316e7d71ed77821dea3b9245048631ce5060',
    'internal/engine/migrations/0007_context_event.sql': 'c068f2ea81c78c08d23e2a032911a6792d51f5cf4ec0a79902e2fa3bba588851',
}
if mode == 'red':
    bound.update({
        'docs/plans/preview-smoke.py': '0b4ef059c4e14194a206257121e345fdefefc977e758d9ab19316e713dfa265c',
        'docs/plans/soak.py': 'd787fa44e00986407babd805f74dcb98833d595e9877604e0f00141af912e97d',
        'cmd/arclet/acp.go': 'ea733ea2c6e690dd5621aa56662a4a2420294edcea97f7f99e5c971c425922bc',
        'internal/engine/conversation.go': '883250c4217f1ba870b71d1be204031d16b5f36da94d33f78072428b8f33f328',
        'internal/engine/engine.go': '87bb921a4400bfeac2f2e233415280bcd4b475d55a78e47d6766482611e096d8',
        'internal/engine/migrate.go': '8bb2eb965fffc901828b1f6ac2a3a735e4f76b3ebfc97d407895806e83e978a7',
    })
wrong = sorted(k for k, pin in bound.items() if pins.get(k) != pin)
if manifest_only and mode == 'red' and original_shared != shared_full:
    wrong.append(shared + ' (unfiltered source)')
mismatch = (len(paths) != want or len(pins) != want or path_digest != want_paths or
            (added in pins) != (mode == 'green') or wrong or expected not in ('--manifest', digest) or
            not all(re.fullmatch('[0-9a-f]{64}', pin) for pin in pins.values()))
if manifest_only or mismatch:
    sys.stdout.write(manifest)
if mismatch:
    sys.exit(f'FAIL: setup: C1 {mode} pin mismatch: expected {want}, found {len(paths)} ({len(pins)} unique); '
             f'changed bound inputs={wrong}; path digest={path_digest}; digest matched={expected in ("--manifest", digest)}')
PY
if [[ $1 == --manifest ]]; then exit 0; fi

export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
pg=$HOME/.cache/arclet-spike/postgresql-18.7.0-aarch64-apple-darwin/bin
version=$(sed -n 's/^export GOTOOLCHAIN=//p' scripts/gate.sh)
[[ $version =~ ^go[0-9]+\.[0-9]+\.[0-9]+$ ]] || { printf 'FAIL: setup: missing toolchain pin\n' >&2; exit 1; }
export GOENV=off GOWORK=off GOFLAGS=-mod=readonly GOPROXY=off GONOPROXY=none GOSUMDB=off GOTOOLCHAIN=local
if [[ $(go env GOVERSION) != "$version" ]]; then
    export PATH="$(go env GOMODCACHE)/golang.org/toolchain@v0.0.1-$version.$(go env GOHOSTOS)-$(go env GOHOSTARCH)/bin:$PATH"
fi
[[ $(go env GOVERSION) == "$version" ]] || { printf 'FAIL: setup: pinned toolchain unavailable\n' >&2; exit 1; }
pg_version=$("$pg/pg_ctl" --version)
[[ $pg_version == 'pg_ctl (PostgreSQL) 18.'* ]] || { printf 'FAIL: setup: expected PostgreSQL 18\n' >&2; exit 1; }
printf 'EVIDENCE: toolchain %s; %s\n' "$version" "$pg_version"

D=$(mktemp -d /private/tmp/c1.XXXXXX)
smoke_pid=
cleanup() {
    if [[ -n $smoke_pid ]]; then
        kill -TERM "$smoke_pid" 2>/dev/null || true
        wait "$smoke_pid" || true
    fi
    if "$pg/pg_ctl" -D "$D/data" -m fast -w stop >/dev/null 2>&1 || [[ ! -f $D/data/postmaster.pid ]]; then
        rm -rf "$D"
    else
        printf 'FAIL: setup: cannot stop disposable PostgreSQL\n' >&2
        return 1
    fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

mkdir "$D/sock"
setup() {
    local stage=$1 status=0
    shift
    "$@" >"$D/$stage.log" 2>&1 || status=$?
    if [[ $status != 0 ]]; then
        printf 'FAIL: setup: %s exit=%s (details withheld)\n' "$stage" "$status" >&2
        return "$status"
    fi
}
setup initdb "$pg/initdb" -D "$D/data" -U arclet -A trust --locale=C -E UTF8 --no-sync
setup pg-start "$pg/pg_ctl" -D "$D/data" -l "$D/pg.log" -w \
    -o "-k $D/sock -c listen_addresses='' -p 54329 -c synchronous_commit=on -c fsync=on" start
shasum -a 256 gate.sh "$smoke" | while IFS= read -r pin; do printf 'EVIDENCE: %s\n' "$pin"; done
setup build go build -o "$D/arclet" ./cmd/arclet
/usr/bin/env -i PATH=/usr/bin:/bin /usr/bin/python3 -u "$smoke" "$mode" "$D/arclet" "$pg" "$D" &
smoke_pid=$!
status=0
wait "$smoke_pid" || status=$?
smoke_pid=
exit "$status"

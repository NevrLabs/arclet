#!/bin/bash
set -euo pipefail
umask 077
# Owner gate only: project the --manifest rows to a private mirror, verifying
# each hash against the copied bytes. From that mirror, run:
# python3 -u <checkout>/scripts/macbook-gate.py --out <absolute-receipt> \
#   --runner docs/spikes/2026-11-25-wd/run-write-default.sh \
#   --include docs/spikes/2026-11-25-wd/write_default_smoke.py \
#   --include docs/plans/write-default-design.md \
#   --include docs/plans/write-default-design-review.md \
#   --include docs/spikes/2026-11-24-a2w/composed_write_smoke.py \
#   --include docs/spikes/2026-11-24-a2w/run-composed-write.sh \
#   --include docs/spikes/2026-11-25-f6b/run-recall-tool.sh -- <digest> red|green
# No launcher --red: this runner owns mode selection and provisions its own PG18.
runner=docs/spikes/2026-11-25-wd/run-write-default.sh
smoke=${runner%/*}/write_default_smoke.py
includes=(
    "$smoke"
    docs/plans/write-default-design.md
    docs/plans/write-default-design-review.md
    docs/spikes/2026-11-24-a2w/composed_write_smoke.py
    docs/spikes/2026-11-24-a2w/run-composed-write.sh
    docs/spikes/2026-11-25-f6b/run-recall-tool.sh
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
# Implementation paths. Owner rebind 2026-11-25 after A9 adoption: baseline
# 104 -> 107 (A9 0013/session_model.go/registry.go), A9 pre-images re-pinned.
added = {
    'cmd/arclet/workspace_undo.go',
    'internal/engine/workspace_undo.go',
    'internal/engine/migrations/0014_workspace_undo.sql',
}
sources = {str(p) for root in ('cmd', 'internal') for p in Path(root).rglob('*')
           if not p.is_dir() or p.is_symlink()}
paths = [*sources, 'go.mod', 'go.sum', 'scripts/gate.sh', 'docs/plans/preview-smoke.py', wrapper, *includes]
if manifest_only and added.intersection(sources):
    mode = 'green'
needed = added if mode == 'green' else set()
want = 107 + len(needed)
baseline_paths = hashlib.sha256(''.join(f'{p}\n' for p in sorted(sources - needed)).encode()).hexdigest()
want_baseline_paths = '5dc69b87704f1c051ca7493c34ec96baf767baef4af1b2a90181f53b7937cd11'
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
print(f'WD transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
bound = {
    includes[1]: '51b0174f51b5e496df5e165c30639b7df0d3fe524d80873c6a0cc601e3adb1cd',
    includes[2]: '7a9be10a25696c4d936a1d7b4c6d150ddf00090789a18ec08c29977a70f327eb',
    includes[3]: '6a4758696671b7d2ea609fb1a8e3df8991404dd1a17463c2c05b7cd9b31ffa89',
    includes[4]: 'b9eca7b387a740de6a4d37669f5fc79959dcfca2847ee58e860ae6e6871e63c2',
    includes[5]: '4e8b73b15e76085268d017e2da929f64fef8df4161f22ff00b0c6276685b70d6',
    'scripts/gate.sh': 'd55dbb0a3e8edcda16671583feaaa004415a4a53f2580e0116ebda628cb543f9',
}
if mode == 'red':
    # Owner repair: preview-smoke.py is a sanctioned slice-1 re-pin (migration
    # ledger, default write offer), so it is bound to the v13 bytes in RED only.
    bound.update({
        'docs/plans/preview-smoke.py': '1c7b0f9f457a542369489d9515fb4e9819af6938751756e187bfb29ab9750f33',
        'cmd/arclet/main.go': 'f9ba9bb03d63778e55f124f5d0ac99774f559e896aedd2ffbc1fd641beed8980',
        'cmd/arclet/acp.go': '6875e6433c343e1dbaad17ffbf8c547e0d97f43f21b2c3106c528d6b2ae8d6c3',
        'internal/engine/conversation.go': '883250c4217f1ba870b71d1be204031d16b5f36da94d33f78072428b8f33f328',
        'internal/engine/engine.go': '87bb921a4400bfeac2f2e233415280bcd4b475d55a78e47d6766482611e096d8',
        'internal/engine/migrate.go': '2ea41092fdfa1708b48a9a7ac85af89072fccfba97016245eb2290dac8e9f43c',
        'internal/engine/workspace_write.go': 'e10421ff27634adf7c6231e69276f39fe8c12105a58540e07a2290494dc31bfe',
    })
wrong = sorted(k for k, pin in bound.items() if pins.get(k) != pin)
observed_added = added.intersection(pins)
mismatch = ('UNREADABLE' in pins.values() or len(paths) != len(pins) or len(paths) != want
            or observed_added != needed or baseline_paths != want_baseline_paths
            or wrong or expected not in ('--manifest', digest))
if manifest_only or mismatch:
    sys.stdout.write(manifest)
if mismatch:
    sys.exit(f'WD pin mismatch in {mode}: expected {want} files and added {sorted(needed)}; '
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

D=$(mktemp -d /private/tmp/wd.XXXXXX)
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
shasum -a 256 gate.sh "$smoke" "${includes[@]:1}"
go build -o "$D/arclet" ./cmd/arclet
/usr/bin/env -i PATH=/usr/bin:/bin /usr/bin/python3 -u "$smoke" "$mode" "$D/arclet" "$pg" "$D" &
smoke_pid=$!
status=0
wait "$smoke_pid" || status=$?
smoke_pid=
exit "$status"

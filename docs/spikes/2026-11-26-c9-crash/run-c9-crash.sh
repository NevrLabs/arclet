#!/bin/bash
set -euo pipefail
umask 077
# Run natively on eternus with the owner's prebuilt binary. Obtain the digest
# with --manifest; pass <digest> <absolute binary> <binary SHA> <delegated parent> green.
# The checkout pins below include source provenance; no source is built or installed.

runner=docs/spikes/2026-11-26-c9-crash/run-c9-crash.sh
smoke=${runner%/*}/c9_crash_smoke.py
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.."
expected=${1:-}
binary_sha=755c0955d6e5a99e573fb4f6088441d1c7461f9102d6d93d79980f46f9d7c627
if [[ $expected == --manifest && $# == 1 ]]; then
    mode=green
elif [[ $# == 5 && $expected =~ ^[0-9a-f]{64}$ && $2 == /* && $3 == "$binary_sha" &&
        $4 == /sys/fs/cgroup/* && $5 == green ]]; then
    mode=$5
else
    printf 'usage: %s --manifest | <64-hex manifest> <absolute prebuilt binary> <adopted binary SHA> <delegated cgroup parent> green\n' "$runner" >&2
    exit 2
fi

/usr/bin/python3 -I -B - "$expected" "$runner" "$smoke" <<'PY'
import hashlib
from pathlib import Path
import sys

expected, wrapper, smoke = sys.argv[1:]
bound = {
    'docs/plans/test-runner-sandbox-design.md': 'c7689d6c517651d50f3152a279dfb27beb68d0565cccb946a3cdcb3e3b50a9fd',
    'docs/plans/test-runner-sandbox-impl-review.md': '1694e3292b23efb48fbca2a3eace618af5408f72bb1625f6880c391e8227e112',
    'docs/plans/preview-smoke.py': '0b4ef059c4e14194a206257121e345fdefefc977e758d9ab19316e713dfa265c',
    'docs/spikes/2026-11-25-c9/run_tests_smoke.py': 'e3e731fc26f43b62775ef2b1e6180d7111f005f9b96ce7772832ce187f922947',
    'docs/spikes/2026-11-25-c9/run-run-tests.sh': '14130ae8ed16d06615b60da37e7fa4b387285f68d1f4552e2a34ae7b592a80fa',
    'internal/engine/run_tests.go': 'e3d23c8ae646d4b1a7d53d55eb772a12d03cd7d97c229e2b6ff8a8c8e47301a2',
    'internal/engine/run_tests_linux.go': 'a552c7a15952eeb018b968d840730de0d9d0a2ffd623263746b8ba62714b2d49',
    'cmd/arclet/run_tests.go': 'cdf9047892f77f318b8083fb130cb24ed9d6e638d72b32029ce20e6a87dfe2d6',
    'internal/engine/run.go': '1f2fc977360b4283eb3e3eb847ff316e7d71ed77821dea3b9245048631ce5060',
}
paths = sorted(set(bound) | {wrapper, smoke})
pins = {}
for path in paths:
    p = Path(path)
    try:
        pins[path] = hashlib.sha256(p.read_bytes()).hexdigest() if p.is_file() and not p.is_symlink() else 'UNREADABLE'
    except OSError:
        pins[path] = 'UNREADABLE'
manifest = ''.join(f'{pins[path]}  {path}\n' for path in paths)
digest = hashlib.sha256(manifest.encode()).hexdigest()
print(f'C9 crash pins={len(paths)} normalized-manifest={digest}', flush=True)
wrong = [path for path, pin in sorted(bound.items()) if pins[path] != pin]
mismatch = len(paths) != 11 or 'UNREADABLE' in pins.values() or wrong or expected not in ('--manifest', digest)
if expected == '--manifest' or mismatch:
    sys.stdout.write(manifest)
if mismatch:
    sys.exit(f'C9 crash pin mismatch in green: expected 11 files; observed {len(paths)}; bound inputs changed: {wrong}; '
             f'expected manifest {expected}, observed {digest}')
PY
if [[ $expected == --manifest ]]; then exit 0; fi

export PATH=/usr/bin:/bin
if ! [[ $(uname -s) == Linux && $(uname -m) == x86_64 && $(id -u) != 0 ]]; then
    printf 'setup: require native Linux x86_64 and a non-root disposable test user\n' >&2
    exit 1
fi
pg=/usr/lib/postgresql/18/bin
[[ -x $pg/pg_ctl ]] || { printf 'setup: host prerequisite missing: PostgreSQL 18\n' >&2; exit 1; }
D=$(mktemp -d -- "$HOME/.cache/c9-crash.XXXXXXXX")
smoke_pid=
clean() {
    if [[ -n $smoke_pid ]]; then
        kill -TERM "$smoke_pid" 2>/dev/null || true
        wait "$smoke_pid" || true
    fi
    if [[ -f $D/data/postmaster.pid ]]; then
        if ! "${pg_cmd[@]}" "$pg/pg_ctl" -D "$D/data" -m fast -t 10 -w stop >"$D/stop.out" 2>"$D/stop.err" &&
           ! "${pg_cmd[@]}" "$pg/pg_ctl" -D "$D/data" -m immediate -t 10 -w stop >>"$D/stop.out" 2>>"$D/stop.err" &&
           [[ -f $D/data/postmaster.pid ]]; then
            printf 'setup: cannot stop scratch PostgreSQL; kept %s for owner cleanup\n' "$D" >&2
            return 1
        fi
    fi
    rm -rf -- "$D"
}
pg_cmd=(/usr/bin/env -i PATH=/usr/bin:/bin "HOME=$D" "PGPASSFILE=$D/absent.pgpass" LC_ALL=C)
trap clean EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if ! [[ -f $2 && -x $2 ]] || ! cp -- "$2" "$D/arclet"; then
    printf 'setup: expected a readable executable prebuilt binary\n' >&2
    exit 1
fi
chmod 500 "$D/arclet"
binary_pin=$(sha256sum "$D/arclet")
if [[ ${binary_pin%% *} != "$binary_sha" ]]; then
    printf 'setup: prebuilt binary SHA-256 mismatch\n' >&2
    exit 1
fi
/usr/bin/python3 -I -B - "$D/arclet" <<'PY'
from pathlib import Path
import sys
with Path(sys.argv[1]).open('rb') as binary:
    eh = binary.read(20)
if eh[:7] != b'\x7fELF\x02\x01\x01' or eh[18:20] != b'\x3e\x00':
    sys.exit('setup: expected a Linux amd64 ELF executable')
PY
printf 'C9 crash mode=%s prebuilt-binary-sha256=%s\n' "$mode" "$binary_sha"
if ! "${pg_cmd[@]}" "$pg/pg_ctl" --version >"$D/version.out" 2>"$D/version.err" ||
   ! [[ $(<"$D/version.out") == 'pg_ctl (PostgreSQL) 18.'* ]]; then
    printf 'setup: expected PostgreSQL 18\n' >&2
    exit 1
fi
mkdir "$D/sock"
if ! "${pg_cmd[@]}" "$pg/initdb" -D "$D/data" -U arclet -A trust --locale=C -E UTF8 --no-sync \
        >"$D/init.out" 2>"$D/init.err"; then
    printf 'setup: scratch PostgreSQL initdb failed (raw output withheld)\n' >&2
    exit 1
fi
if ! "${pg_cmd[@]}" "$pg/pg_ctl" -D "$D/data" -l "$D/pg.log" -t 15 -w \
        -o "-k $D/sock -c listen_addresses='' -p 54329 -c synchronous_commit=on -c fsync=on" start \
        >"$D/start.out" 2>"$D/start.err"; then
    printf 'setup: scratch PostgreSQL start failed (raw output withheld)\n' >&2
    exit 1
fi
/usr/bin/env -i PATH=/usr/bin:/bin "HOME=$D" /usr/bin/python3 -I -B -u "$smoke" "$mode" "$D/arclet" "$pg" "$D" "$4" &
smoke_pid=$!
status=0
wait "$smoke_pid" || status=$?
smoke_pid=
exit "$status"

#!/bin/bash
set -euo pipefail
umask 077
# Owner only. Rebind after the model-picker lane settles. Build from the exact
# owner-bound RED or candidate source snapshot on the MacBook gate, with its
# pinned Go toolchain and gate lock:
#   GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -mod=readonly -trimpath -o /absolute/private/arclet-linux-amd64 ./cmd/arclet
#   shasum -a 256 /absolute/private/arclet-linux-amd64
# From the checkout, get the manifest with:
#   bash docs/spikes/2026-11-25-c9/run-run-tests.sh --manifest red  # or green
# Project exactly its seven file
# rows to a private directory on eternus with the same relative paths; verify
# those bytes and the same --manifest there. No product sources are transferred
# for this run. Copy the prebuilt binary separately, with executable mode.
# On eternus, in that private projection, as a non-root test user, run:
#   r=docs/spikes/2026-11-25-c9/run-run-tests.sh
#   bash "$r" <manifest-digest> /absolute/private/arclet-linux-amd64 <binary-sha256> - red \
#     >/absolute/private/c9-red.stdout.log 2>/absolute/private/c9-red.stderr.log
#   bash "$r" <manifest-digest> /absolute/private/arclet-linux-amd64 <binary-sha256> /sys/fs/cgroup/<delegated-parent> green \
#     >/absolute/private/c9-green.stdout.log 2>/absolute/private/c9-green.stderr.log
# Use fresh receipts per attempt. RED is expected nonzero only at the named
# oracle; no launcher --red filter. GREEN needs preinstalled non-setuid bwrap
# with the Ubuntu AppArmor profile and an operator-provisioned private v2
# parent with cpu/memory/pids delegated; the runner creates a fresh subtree.
# PG18 listens only on a private Unix socket; no live install, database or Go.

runner=docs/spikes/2026-11-25-c9/run-run-tests.sh
smoke=${runner%/*}/run_tests_smoke.py
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.."
expected=${1:-}
if [[ $expected == --manifest ]]; then
    [[ $# -le 2 ]] || exit 2
    mode=${2-red}
else
    if ! [[ $# -ge 4 && $# -le 5 && $expected =~ ^[0-9a-f]{64}$ && $2 == /* &&
            $3 =~ ^[0-9a-f]{64}$ && ( $4 == - || $4 == /sys/fs/cgroup/* ) ]]; then
        printf 'usage: %s --manifest [red|green] | <64-hex manifest> <absolute prebuilt binary> <64-hex binary SHA> <delegated cgroup parent or -> [red|green]\n' "$runner" >&2
        exit 2
    fi
    mode=${5-red}
fi
[[ $mode == red || $mode == green ]] || { printf 'setup: expected mode red or green\n' >&2; exit 2; }

# Standalone Linux projection: the wrapper occupies its own relative slot
# (no launcher alias). The separately supplied binary is pinned below.
/usr/bin/python3 -I -B - "$expected" "$mode" "$runner" "$smoke" <<'PY'
import hashlib
from pathlib import Path
import sys

expected, mode, wrapper, smoke = sys.argv[1:]
bound = {
    'docs/plans/test-runner-sandbox-design.md': 'c7689d6c517651d50f3152a279dfb27beb68d0565cccb946a3cdcb3e3b50a9fd',
    'docs/plans/test-runner-sandbox-design-review.md': '8caeebb5a23a7640afd218aeb09083d876307432fba7f1c93a0dbe00712ca7c0',
    'docs/spikes/2026-11-25-a9s2/model_picker_smoke.py': 'a21cf045419d036357a9e98b614006653277d91b392425dc2f93e142c6d87320',
    'docs/spikes/2026-11-25-a9s2/run-model-picker.sh': 'e4873add5eb5eecafd73abf5227a4012cb359e67aed79aed63a01b6384b37334',
}
preview = 'docs/plans/preview-smoke.py'
if mode == 'red':
    bound[preview] = '10d2d2078daf1207d17f104b9dea4f711e51a79a6aea2282b865b707f3ef3657'
paths = sorted(set(bound) | {preview, wrapper, smoke})
pins = {}
for path in paths:
    p = Path(path)
    try:
        pins[path] = hashlib.sha256(p.read_bytes()).hexdigest() if p.is_file() and not p.is_symlink() else 'UNREADABLE'
    except OSError:
        pins[path] = 'UNREADABLE'
manifest = ''.join(f'{pins[path]}  {path}\n' for path in paths)
digest = hashlib.sha256(manifest.encode()).hexdigest()
print(f'C9 transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
wrong = [path for path, pin in sorted(bound.items()) if pins[path] != pin]
mismatch = len(paths) != 7 or 'UNREADABLE' in pins.values() or wrong or expected not in ('--manifest', digest)
if expected == '--manifest' or mismatch:
    sys.stdout.write(manifest)
if mismatch:
    sys.exit(f'C9 pin mismatch in {mode}: expected 7 files; observed {len(paths)}; bound inputs changed: {wrong}; '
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
D=$(mktemp -d /tmp/c9.XXXXXXXX)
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
if [[ ${binary_pin%% *} != "$3" ]]; then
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
printf 'C9 mode=%s prebuilt-binary-sha256=%s\n' "$mode" "$3"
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

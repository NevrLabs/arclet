#!/bin/bash
set -euo pipefail
umask 077
# Owner gate only: project the --manifest rows to a private mirror, verifying
# each hash against the copied bytes. From that mirror, run:
# python3 -u <checkout>/scripts/macbook-gate.py --out <absolute-receipt> \
#   --runner docs/spikes/2026-11-25-wd/run-write-default-hardening.sh \
#   --include docs/spikes/2026-11-25-wd/write_default_hardening_smoke.py \
#   --include docs/spikes/2026-11-25-wd/write_default_smoke.py \
#   --include docs/spikes/2026-11-25-wd/run-write-default.sh \
#   --include docs/plans/write-default-impl-review.md \
#   --include docs/plans/write-default-design.md \
#   --include docs/plans/write-default-design-review.md \
#   --include docs/spikes/2026-11-24-a2w/composed_write_smoke.py \
#   --include docs/spikes/2026-11-24-a2w/run-composed-write.sh \
#   --include docs/spikes/2026-11-25-f6b/run-recall-tool.sh -- <digest> green
# No launcher --red: this coverage gate provisions its own PG18.
runner=docs/spikes/2026-11-25-wd/run-write-default-hardening.sh
smoke=${runner%/*}/write_default_hardening_smoke.py
includes=(
    "$smoke"
    docs/spikes/2026-11-25-wd/write_default_smoke.py
    docs/spikes/2026-11-25-wd/run-write-default.sh
    docs/plans/write-default-impl-review.md
    docs/plans/write-default-design.md
    docs/plans/write-default-design-review.md
    docs/spikes/2026-11-24-a2w/composed_write_smoke.py
    docs/spikes/2026-11-24-a2w/run-composed-write.sh
    docs/spikes/2026-11-25-f6b/run-recall-tool.sh
)
if [[ $# != 1 || $1 != --manifest ]]; then
    if ! [[ $# == 3 && $1 == /*/arclet-gate.* && $2 =~ ^[0-9a-f]{64}$ && $3 == green ]]; then
        printf 'usage: %s --manifest | <gate workspace> <64-hex digest> green\n' "$runner" >&2
        exit 2
    fi
    cd "$1"
    shift
    if [[ -e .git || -L .git || ! -f gate.sh || -L gate.sh ]]; then
        printf 'setup: require a disposable launcher workspace and root gate.sh\n' >&2
        exit 1
    fi
fi
/usr/bin/python3 - "$1" "$runner" "${includes[@]}" <<'PY'
import hashlib
import sys
from pathlib import Path

expected, wrapper, *includes = sys.argv[1:]
manifest_only = expected == '--manifest'
# The complete adopted build-root inventory, with no candidate additions.
sources = {str(p) for root in ('cmd', 'internal') for p in Path(root).rglob('*')
           if not p.is_dir() or p.is_symlink()}
paths = [*sources, 'go.mod', 'go.sum', 'scripts/gate.sh', 'docs/plans/preview-smoke.py', wrapper, *includes]
want = 113
source_paths = hashlib.sha256(''.join(f'{p}\n' for p in sorted(sources)).encode()).hexdigest()
want_source_paths = 'b9afdd42ab9362b2140478fc6888d41b9f13bd22053c8dd7161948630c44261a'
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
print(f'WD hardening transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
bound = {
    'docs/spikes/2026-11-25-wd/write_default_smoke.py': '2215da11d5a66e50a7357a67ef557923d7eeb3bd580303247650e4f089fa387d',
    'docs/spikes/2026-11-25-wd/run-write-default.sh': 'c900fadf67b619eb66e3650216eaae1d6064046ba52920bdbeb9b050b4060257',
    'docs/plans/write-default-impl-review.md': '3020deb23a2d168e9f820ddf671b99e66610a70c3c720065d548608c17e0180a',
    'docs/plans/write-default-design.md': '51b0174f51b5e496df5e165c30639b7df0d3fe524d80873c6a0cc601e3adb1cd',
    'docs/plans/write-default-design-review.md': '7a9be10a25696c4d936a1d7b4c6d150ddf00090789a18ec08c29977a70f327eb',
    'docs/spikes/2026-11-24-a2w/composed_write_smoke.py': '6a4758696671b7d2ea609fb1a8e3df8991404dd1a17463c2c05b7cd9b31ffa89',
    'docs/spikes/2026-11-24-a2w/run-composed-write.sh': 'b9eca7b387a740de6a4d37669f5fc79959dcfca2847ee58e860ae6e6871e63c2',
    'docs/spikes/2026-11-25-f6b/run-recall-tool.sh': '4e8b73b15e76085268d017e2da929f64fef8df4161f22ff00b0c6276685b70d6',
    'scripts/gate.sh': 'd55dbb0a3e8edcda16671583feaaa004415a4a53f2580e0116ebda628cb543f9',
    'docs/plans/preview-smoke.py': '10d2d2078daf1207d17f104b9dea4f711e51a79a6aea2282b865b707f3ef3657',
    'internal/engine/workspace_write.go': 'a921779fe67efc9b0eeff8008a51073c0da232a6240a9d9bb6e6ec46a04f70f2',
    'internal/engine/workspace_undo.go': 'ae38060a40e4c61b6f0796db0aed976bf12d4db4b6f9a7f3a2da36f6b88940c4',
    'cmd/arclet/main.go': '8235331502e3ba68931018d999da2911c9e5cce26a6ba5acdeff1b19e3f14af1',
    'cmd/arclet/workspace_undo.go': 'c8ac9f70b31f0887f8a8bc24d103484534d69156d377510ebad4be98a302785d',
    'internal/engine/migrations/0014_workspace_undo.sql': '4a87fda80b64ad0e65bfcfbda4344e3d8bbd15924a095de6b998c180a761ca1a',
}
wrong = sorted(k for k, pin in bound.items() if pins.get(k) != pin)
mismatch = ('UNREADABLE' in pins.values() or len(paths) != len(pins) or len(paths) != want
            or source_paths != want_source_paths or wrong or expected not in ('--manifest', digest))
if manifest_only or mismatch:
    sys.stdout.write(manifest)
if mismatch:
    sys.exit(f'WD hardening pin mismatch in green: expected {want} files; observed {len(paths)}; '
             f'bound inputs changed: {wrong}; build-root path digest got {source_paths}, want {want_source_paths}; '
             f'normalized-manifest pin matched: {expected in ("--manifest", digest)}')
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

D=$(mktemp -d /private/tmp/wdh.XXXXXX)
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
shasum -a 256 gate.sh "${includes[@]}"
go build -o "$D/arclet" ./cmd/arclet
/usr/bin/env -i PATH=/usr/bin:/bin /usr/bin/python3 -u "$smoke" "$2" "$D/arclet" "$pg" "$D" &
smoke_pid=$!
status=0
wait "$smoke_pid" || status=$?
smoke_pid=
exit "$status"

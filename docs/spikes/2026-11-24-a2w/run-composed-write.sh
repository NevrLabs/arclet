#!/bin/bash
set -euo pipefail
umask 077
export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
cd "$1"
pg=$HOME/.cache/arclet-spike/postgresql-18.7.0-aarch64-apple-darwin/bin
smoke=docs/spikes/2026-11-24-a2w/composed_write_smoke.py
runner=${smoke%/*}/run-composed-write.sh

# macbook-gate.py transfers this runner as gate.sh and the shared pin separately.
find cmd internal -type f | LC_ALL=C sort | xargs shasum -a 256
shasum -a 256 go.mod go.sum docs/plans/preview-smoke.py scripts/gate.sh "$smoke"
runner_hash=$(shasum -a 256 "$0")
printf '%s  %s\n' "${runner_hash%% *}" "$runner"

# Like the focused A2W runner, select the gate's installed/cached toolchain offline.
version=$(sed -n 's/^export GOTOOLCHAIN=//p' scripts/gate.sh)
[[ $version =~ ^go[0-9]+\.[0-9]+\.[0-9]+$ ]] || { printf 'Missing gate toolchain pin\n' >&2; exit 1; }
export GOENV=off GOWORK=off GOFLAGS=-mod=readonly GOPROXY=off GONOPROXY=none GOSUMDB=off GOTOOLCHAIN=local
if [[ $(go env GOVERSION) != "$version" ]]; then
    export PATH="$(go env GOMODCACHE)/golang.org/toolchain@v0.0.1-$version.$(go env GOHOSTOS)-$(go env GOHOSTARCH)/bin:$PATH"
fi
[[ $(go env GOVERSION) == "$version" ]] || { printf 'Pinned toolchain %s not installed or cached\n' "$version" >&2; exit 1; }
go version
pg_version=$("$pg/pg_ctl" --version)
printf '%s\n' "$pg_version"
[[ $pg_version == 'pg_ctl (PostgreSQL) 18.'* ]] || { printf 'Expected PostgreSQL 18\n' >&2; exit 1; }

D=$(mktemp -d /private/tmp/a2w.XXXXXX)
smoke_pid=
cleanup() {
    if [[ -n $smoke_pid ]]; then
        # Python owns the gateway/ACP children and reaps them on SIGTERM.
        kill -TERM "$smoke_pid" 2>/dev/null || true
        wait "$smoke_pid" || true
    fi
    if "$pg/pg_ctl" -D "$D/data" -m fast -w stop >/dev/null 2>&1 || [[ ! -f $D/data/postmaster.pid ]]; then
        rm -rf "$D"
    else
        printf 'Cannot stop scratch PostgreSQL; leaving %s for cleanup\n' "$D" >&2
        return 1
    fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Same private Unix-socket PG18 setup as scripts/gate.sh, with a short Darwin path.
mkdir "$D/sock"
"$pg/initdb" -D "$D/data" -U arclet -A trust --locale=C -E UTF8 --no-sync >/dev/null
"$pg/pg_ctl" -D "$D/data" -l "$D/pg.log" -w -o "-k $D/sock -c listen_addresses='' -p 54329" start
go build -o "$D/arclet" ./cmd/arclet
/usr/bin/env -i PATH="$PATH" PGPASSFILE=/dev/null /usr/bin/python3 -u "$smoke" "$D/arclet" "$pg" "$D" &
smoke_pid=$!
status=0
wait "$smoke_pid" || status=$?
smoke_pid=
exit "$status"

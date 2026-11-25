#!/bin/bash
set -euo pipefail
export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
export GOTOOLCHAIN=go1.26.11
cd "$1"
shift
runner=docs/spikes/2026-11-25-e5/run-soak.sh
cmp "$0" "$runner"
find cmd internal -type f | sort | xargs shasum -a 256
shasum -a 256 "$0" "$runner" go.mod go.sum docs/plans/soak.py docs/plans/preview-smoke.py
go version
PGB=$HOME/.cache/arclet-spike/postgresql-18.7.0-aarch64-apple-darwin/bin
"$PGB/psql" --version
D=$(mktemp -d "$HOME/work/ar.XXXXXX")
cleanup() { if "$PGB/pg_ctl" -D "$D/data" -m fast -w stop >/dev/null 2>&1 || [[ ! -f "$D/data/postmaster.pid" ]]; then rm -rf "$D"; fi; }
trap cleanup EXIT
mkdir -m 700 "$D/sock"
"$PGB/initdb" -D "$D/data" -U arclet -A trust --no-sync >/dev/null
"$PGB/pg_ctl" -D "$D/data" -l "$D/pg.log" -w -o "-k $D/sock -c listen_addresses='' -p 54329" start
go build -o "$D/arclet" ./cmd/arclet
shasum -a 256 "$D/arclet"
/usr/bin/time -p /usr/bin/python3 -u docs/plans/soak.py "$D/arclet" "$PGB/psql" "$D" "$@"

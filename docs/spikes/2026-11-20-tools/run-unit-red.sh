#!/bin/bash
# RED: lane tests against unchanged production code (2c1bd3e). No vet; test exit is the result.
set -uo pipefail
export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
cd "$1"
PGB=$HOME/.cache/arclet-spike/postgresql-18.7.0-aarch64-apple-darwin/bin
D=$(mktemp -d /private/tmp/apg.XXXXXX)
cleanup() { if "$PGB/pg_ctl" -D "$D/data" -m fast -w stop >/dev/null 2>&1 || [[ ! -f "$D/data/postmaster.pid" ]]; then rm -rf "$D"; fi; }
trap cleanup EXIT
mkdir "$D/sock"
"$PGB/initdb" -D "$D/data" -U arclet -A trust --no-sync >/dev/null
"$PGB/pg_ctl" -D "$D/data" -l "$D/pg.log" -w -o "-k $D/sock -c listen_addresses='' -p 54329" start >/dev/null
export ARCLET_TEST_DSN="postgres://arclet@/postgres?host=$D/sock&port=54329&sslmode=disable"
find cmd internal -type f | sort | xargs shasum -a 256
go test -v -count=1 -timeout 4m ./internal/openai/ ./internal/tools/ ./internal/engine/ -run 'Tool|Turn|Wire|StreamFailures|OpenFailures|Workspace|ReadFile|ListDir|Search|Cancelled'

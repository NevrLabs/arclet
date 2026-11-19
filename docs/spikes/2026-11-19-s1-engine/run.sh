#!/bin/bash
# Spike S1+S2 gate (ADR 0001): PostgreSQL 18 + go test on the MacBook.
# Usage: bash run.sh <workspace>   (workspace holds the arclet source tree)
# Process-crash evidence against a surviving PostgreSQL. The cluster runs with
# fsync=off: this says nothing about database or host crash durability.
set -euo pipefail
export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
W=${1:?workspace}
PGV=18.7.0
PGT=postgresql-$PGV-aarch64-apple-darwin
PG_SHA256=86456c0ed99d2466524eaa074db6580cf7d748b91042e252c83eaca9a9d216e7 # theseus-rs release asset
CACHE=$HOME/.cache/arclet-spike
mkdir -p "$CACHE"
cd "$W"

echo "== host"
uname -mrs; sw_vers -productVersion
echo "cpus $(sysctl -n hw.ncpu)  memory_bytes $(sysctl -n hw.memsize)"
go version; date -u +%FT%TZ

echo "== postgres $PGV"
if [ ! -f "$CACHE/$PGT.tar.gz" ]; then
  curl -fsSL -o "$CACHE/$PGT.tar.gz" "https://github.com/theseus-rs/postgresql-binaries/releases/download/$PGV/$PGT.tar.gz"
fi
got=$(shasum -a 256 "$CACHE/$PGT.tar.gz" | awk '{print $1}')
[ "$got" = "$PG_SHA256" ] || { echo "ASSERT FAIL postgres archive sha256 $got != $PG_SHA256"; exit 1; }
echo "ASSERT PASS postgres archive sha256 $got"
rm -rf "$CACHE/$PGT" && mkdir -p "$CACHE/$PGT" && tar -xzf "$CACHE/$PGT.tar.gz" -C "$CACHE/$PGT" --strip-components=1
PGB=$CACHE/$PGT/bin
"$PGB/postgres" --version

D=$(mktemp -d "$HOME/work/arclet-s1-pg.XXXX")
SOCK=$D/sock; mkdir -p "$SOCK"
cleanup() { "$PGB/pg_ctl" -D "$D/data" -m immediate stop >/dev/null 2>&1 || true; rm -rf "$D"; }
trap cleanup EXIT
"$PGB/initdb" -D "$D/data" -U arclet -A trust --no-sync >/dev/null
"$PGB/pg_ctl" -D "$D/data" -l "$D/pg.log" -w -o "-k $SOCK -c listen_addresses='' -p 54329 -c fsync=off" start
export ARCLET_TEST_DSN="postgres://arclet@/postgres?host=$SOCK&port=54329&sslmode=disable"

echo "== go mod download / verify / vet"
go mod download
go mod verify
go vet ./...
echo "== source manifest (exact test inputs, after dependency preparation)"
find . -type f -not -path './.git/*' -not -name '*.log' | sort | xargs shasum -a 256
go list -m all

echo "== go test"
set +e
go test -v -count=1 -timeout 15m ./...
rc=$?
echo "== S2 memory (separate process, ARCLET_S2=1)"
ARCLET_S2=1 go test -v -count=1 -timeout 10m -run '^TestS2Memory$' ./internal/engine || rc=1
set -e
echo "== postgres log tail"; tail -5 "$D/pg.log"
echo "run.sh exit=$rc"
exit $rc

#!/bin/bash
# Spike S1 gate (ADR 0001): PostgreSQL 18 + go test on the MacBook.
# Usage: bash run.sh <workspace>   (workspace holds the arclet source tree)
set -euo pipefail
export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
W=${1:?workspace}
PGV=18.7.0
PGT=postgresql-$PGV-aarch64-apple-darwin
CACHE=$HOME/.cache/arclet-spike
mkdir -p "$CACHE"
cd "$W"

echo "== host"; uname -mrs; sw_vers -productVersion; go version; date -u +%FT%TZ
echo "== source manifest"; find . -type f -not -path './.git/*' -not -name '*.log' | sort | xargs shasum -a 256

echo "== postgres $PGV"
if [ ! -x "$CACHE/$PGT/bin/postgres" ]; then
  base=https://github.com/theseus-rs/postgresql-binaries/releases/download/$PGV
  curl -fsSL -o "$CACHE/$PGT.tar.gz" "$base/$PGT.tar.gz"
  curl -fsSL -o "$CACHE/$PGT.tar.gz.sha256" "$base/$PGT.tar.gz.sha256"
  want=$(awk '{print $1}' "$CACHE/$PGT.tar.gz.sha256")
  got=$(shasum -a 256 "$CACHE/$PGT.tar.gz" | awk '{print $1}')
  [ "$want" = "$got" ] || { echo "ASSERT FAIL postgres checksum $got != $want"; exit 1; }
  echo "ASSERT PASS postgres checksum $got"
  mkdir -p "$CACHE/$PGT" && tar -xzf "$CACHE/$PGT.tar.gz" -C "$CACHE/$PGT" --strip-components=1
fi
PGB=$CACHE/$PGT/bin
"$PGB/postgres" --version

D=$(mktemp -d "$HOME/work/arclet-s1-pg.XXXX")
SOCK=$D/sock; mkdir -p "$SOCK"
cleanup() { "$PGB/pg_ctl" -D "$D/data" -m immediate stop >/dev/null 2>&1 || true; rm -rf "$D"; }
trap cleanup EXIT
"$PGB/initdb" -D "$D/data" -U arclet -A trust --no-sync >/dev/null
"$PGB/pg_ctl" -D "$D/data" -l "$D/pg.log" -w -o "-k $SOCK -c listen_addresses='' -p 54329 -c fsync=off" start
export ARCLET_TEST_DSN="postgres://arclet@/postgres?host=$SOCK&port=54329&sslmode=disable"

echo "== go mod tidy / vet"
go mod tidy
go vet ./...
echo "== go test"
set +e
go test -v -count=1 -timeout 15m ./...
rc=$?
echo "== S2 memory (separate process, ARCLET_S2=1)"
ARCLET_S2=1 go test -v -count=1 -timeout 10m -run '^TestS2Memory$' ./internal/engine || rc=1
set -e
echo "== postgres log tail"; tail -5 "$D/pg.log"
exit $rc

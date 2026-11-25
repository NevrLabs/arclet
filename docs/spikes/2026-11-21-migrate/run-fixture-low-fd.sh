#!/bin/bash
set -euo pipefail
export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
# Use a patched toolchain for both the scan and the binaries it gates.
export GOTOOLCHAIN=go1.26.11
# Keep this disposable run within the MacBook's available file descriptors.
export GOFLAGS=-p=1 GOMAXPROCS=2
cd "$1"
PGB=$HOME/.cache/arclet-spike/postgresql-18.7.0-aarch64-apple-darwin/bin
D=$(mktemp -d /private/tmp/apg.XXXXXX)
cleanup() { if "$PGB/pg_ctl" -D "$D/data" -m fast -w stop >/dev/null 2>&1 || [[ ! -f "$D/data/postmaster.pid" ]]; then rm -rf "$D"; fi; }
trap cleanup EXIT
mkdir "$D/sock"
"$PGB/initdb" -D "$D/data" -U arclet -A trust --no-sync -c max_files_per_process=64 -c io_method=sync >/dev/null
"$PGB/pg_ctl" -D "$D/data" -l "$D/pg.log" -w -o "-k $D/sock -c listen_addresses='' -p 54329 -c max_files_per_process=64 -c io_method=sync" start
export ARCLET_TEST_DSN="postgres://arclet@/postgres?host=$D/sock&port=54329&sslmode=disable"
export ARCLET_DSN=$ARCLET_TEST_DSN
export ARCLET_TEST_PSQL="$PGB/psql"
find cmd internal -type f | sort | xargs shasum -a 256
shasum -a 256 "$0" go.mod go.sum docs/plans/preview-smoke.py docs/plans/tui-smoke.py \
  docs/spikes/2026-11-20-import/hermes-schema.sql docs/spikes/2026-11-21-migrate/pre-ledger.sql
if [[ -n $(gofmt -l cmd internal) ]]; then gofmt -d cmd internal; exit 1; fi
go mod verify
go version
go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...
go vet ./...
go test -v -count=1 -timeout 4m ./...
go build -o "$D/arclet" ./cmd/arclet
ARCLET_TEST_TUI_CAPTURE="$PWD/tui.capture" /usr/bin/python3 docs/plans/preview-smoke.py "$D/arclet"

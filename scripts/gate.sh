#!/bin/bash
# Portable Arclet gate: one disposable PostgreSQL 18 cluster on a Unix socket,
# then the full check chain. Shared by the MacBook runner
# (docs/spikes/2026-11-19-local-preview/run-fixture.sh, via
# scripts/macbook-gate.py) and CI (.github/workflows/ci.yml).
#
# Usage: gate.sh WORKSPACE PGBIN [FOCUSED_COMMAND ...]
#   WORKSPACE  checkout/workspace root holding cmd/ internal/ go.mod docs/plans/
#   PGBIN      directory with initdb, pg_ctl and psql from PostgreSQL 18
#
# Lines starting with "go vet " / "go test " are stripped by
# scripts/macbook-gate.py --red; keep that format if you move them.
set -euo pipefail
WS=$1
PGB=$2
shift 2
HASH="sha256sum"; command -v shasum >/dev/null 2>&1 && HASH="shasum -a 256"
cd "$WS"
# Use the exact toolchain for both the scan and the binaries it gates.
GOTOOLCHAIN=$(awk '$1 == "toolchain" { n++; if (NF == 2 && $2 ~ /^go1\.[0-9]+\.[0-9]+$/) v=$2 }
    END { if (n != 1 || !v) exit 1; print v }' go.mod) || {
    printf '%s\n' 'gate: expected one exact toolchain directive in go.mod' >&2
    exit 1
}
export GOTOOLCHAIN
tmp=${TMPDIR:-/tmp}
D=$(mktemp -d "${tmp%/}/apg.XXXXXX")
cleanup() { if "$PGB/pg_ctl" -D "$D/data" -m fast -w stop >/dev/null 2>&1 || [[ ! -f "$D/data/postmaster.pid" ]]; then rm -rf "$D"; fi; }
trap cleanup EXIT
mkdir "$D/sock"
"$PGB/initdb" -D "$D/data" -U arclet -A trust --no-sync >/dev/null
"$PGB/pg_ctl" -D "$D/data" -l "$D/pg.log" -w -o "-k $D/sock -c listen_addresses='' -p 54329" start
export ARCLET_TEST_DSN="postgres://arclet@/postgres?host=$D/sock&port=54329&sslmode=disable"
export ARCLET_DSN=$ARCLET_TEST_DSN
export ARCLET_TEST_PSQL="$PGB/psql"
find cmd internal -type f | sort | xargs $HASH
if [[ -n ${ARCLET_GATE_RUNNER:-} ]]; then $HASH "$ARCLET_GATE_RUNNER"; fi
$HASH scripts/gate.sh go.mod go.sum docs/plans/preview-smoke.py docs/plans/tui-smoke.py \
  docs/spikes/2026-11-20-import/hermes-schema.sql docs/spikes/2026-11-21-migrate/pre-ledger.sql
if (( $# > 0 )); then
  "$@"
  exit
fi
if [[ -n $(gofmt -l cmd internal) ]]; then gofmt -d cmd internal; exit 1; fi
go mod verify
go version
go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...
go vet ./...
go test -v -count=1 -timeout 4m ./...
go build -o "$D/arclet" ./cmd/arclet
"$D/arclet" version
ARCLET_TEST_TUI_CAPTURE="$PWD/tui.capture" python3 docs/plans/preview-smoke.py "$D/arclet"

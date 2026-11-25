#!/bin/bash
set -euo pipefail
root=docs/spikes/2026-11-21-backup
pins=$({ find cmd internal -type f; printf '%s\n' gate.sh scripts/gate.sh go.mod go.sum \
  docs/plans/{preview-smoke,tui-smoke}.py docs/spikes/2026-11-21-migrate/pre-ledger.sql \
  docs/spikes/2026-11-20-import/hermes-schema.sql docs/spikes/2026-11-21-doctor/populated-v4.sql \
  "$root/run-restored-readiness.sh"; } | LC_ALL=C sort | xargs /usr/bin/shasum -a 256)
actual=$(printf '%s\n' "$pins" | /usr/bin/shasum -a 256)
printf 'C6 manifest %s\n' "${actual%% *}"
[ "${actual%% *}" = "$1" ] || { printf 'C6 input manifest mismatch\n'; exit 2; }
export GOENV=off GOWORK=off GOPROXY=off
"$ARCLET_TEST_PSQL" --version
go version
formatted=$(gofmt -l cmd/arclet/backup*.go)
if [ -n "$formatted" ]; then printf 'not gofmt-formatted: %s\n' "$formatted"; exit 2; fi
binary=$(mktemp "$PWD/.arclet-backup.XXXXXX")
trap 'rm -f "$binary"' EXIT
go build -mod=readonly -o "$binary" ./cmd/arclet
python3 docs/plans/preview-smoke.py "$binary" --backup-only

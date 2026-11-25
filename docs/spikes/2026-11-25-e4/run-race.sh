#!/bin/bash
# E4: full Go suite under the race detector, via the shared gate's focused mode
# (one disposable PostgreSQL 18 cluster, same env as the full gate).
set -euo pipefail
export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
ARCLET_GATE_RUNNER="$0" exec /bin/bash "$1/scripts/gate.sh" "$1" \
  "$HOME/.cache/arclet-spike/postgresql-18.7.0-aarch64-apple-darwin/bin" \
  go test -race -count=1 -timeout 25m ./...

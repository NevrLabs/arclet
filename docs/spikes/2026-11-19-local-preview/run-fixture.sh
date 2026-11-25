#!/bin/bash
set -euo pipefail
export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
# Everything the gate checks now lives in the shared portable script
# scripts/gate.sh (shipped into the workspace by scripts/macbook-gate.py);
# this runner only supplies the MacBook-specific environment and the local
# PostgreSQL 18 build.
ARCLET_GATE_RUNNER="$0" exec /bin/bash "$1/scripts/gate.sh" "$1" \
  "$HOME/.cache/arclet-spike/postgresql-18.7.0-aarch64-apple-darwin/bin" "${@:2}"

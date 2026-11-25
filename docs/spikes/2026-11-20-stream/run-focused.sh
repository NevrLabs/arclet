#!/bin/bash
# Reuse the fixture's cluster setup and manifest; run only engine cancellation.
set -euo pipefail
shasum -a 256 "$0"
exec /bin/bash "$1/docs/spikes/2026-11-19-local-preview/run-fixture.sh" "$1" \
  go test -v -count=1 ./internal/engine -run '^TestCancelAdmission$'

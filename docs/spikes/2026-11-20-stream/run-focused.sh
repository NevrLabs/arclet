#!/bin/bash
# Reuse the fixture's cluster setup and manifest; run only engine cancellation.
set -euo pipefail
runner=docs/spikes/2026-11-19-local-preview/run-fixture.sh
{ sed -n '1,16p' "$runner"; printf '\n%s\n' 'go test -v -count=1 ./internal/engine -run ^TestCancelAdmission$'; } | bash -s -- "$1"

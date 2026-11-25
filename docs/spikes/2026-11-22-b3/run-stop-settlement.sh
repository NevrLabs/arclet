#!/bin/bash
set -euo pipefail
shasum -a 256 "$0"
exec go test -v -count=1 -timeout 45s ./internal/engine -run '^TestCancelSettledEditorResult$'

#!/bin/bash
set -euo pipefail
shasum -a 256 "$0"
if [[ ${1:-} == red ]]; then
  # Expose what the old ID-only API can tell a caller, without editing product source.
  shim=internal/engine/editor_admission_baseline_test.go
  test ! -e "$shim"
  trap 'rm -f "$shim"' EXIT
  printf '%s\n' 'package engine' 'import "context"' \
    'func (e *Engine) SubmitTurnOnce(ctx context.Context, session, requestID, prompt, skill string) (int64, bool, error) {' \
    'id, err := e.SubmitTurn(ctx, session, requestID, prompt, skill)' \
    'return id, id != 0, err' '}' > "$shim"
  shasum -a 256 "$shim"
fi
go test -v -count=1 -timeout 45s ./internal/engine -run '^TestSubmitTurnOnce$'

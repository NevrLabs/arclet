#!/bin/bash
set -euo pipefail
shasum -a 256 "$0"
if [[ ${1:-} == red ]]; then
  shim=internal/engine/editor_spawn_baseline_test.go
  test ! -e "$shim"
  trap 'rm -f "$shim"' EXIT
  printf '%s\n' 'package engine' 'import ("context"; "github.com/jackc/pgx/v5")' \
    'func (l *Lease) finishWithChild(ctx context.Context, t *task, out Outcome, extra func(pgx.Tx) error) (int64, error) {' \
    'return 0, l.finish(ctx, t, out, extra)' '}' > "$shim"
  shasum -a 256 "$shim"
fi
go test -v -count=1 -timeout 45s ./internal/engine -run '^TestSpawnCommitReceipt$'

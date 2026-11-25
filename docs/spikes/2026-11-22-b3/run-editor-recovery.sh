#!/bin/bash
set -euo pipefail
src=${0%/*}/editor_recovery_test.go.in
dst=internal/engine/editor_recovery_test.go
test ! -e "$dst"
cp "$src" "$dst"
trap 'rm -f "$dst"' EXIT
shasum -a 256 "$0" "$src" "$dst"
test -z "$(gofmt -l "$dst")"
go test -v -count=1 -timeout 45s ./internal/engine -run '^TestRecoverSettledEditorResult$'

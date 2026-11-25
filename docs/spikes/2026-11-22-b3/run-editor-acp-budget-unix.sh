#!/bin/bash
set -euo pipefail
src=${0%/*}/editor_acp_budget_unix_test.go.in
dst=cmd/arclet/editor_acp_budget_unix_test.go
test ! -e "$dst"
cp "$src" "$dst"
trap 'rm -f "$dst"' EXIT
shasum -a 256 "$0" "$src" "$dst"
if [ -n "$(gofmt -l "$dst")" ]; then gofmt -d "$dst"; exit 1; fi
go test -v -count=1 -timeout 15s ./cmd/arclet -run '^TestACPEditorRevokeBudgetUnix$'

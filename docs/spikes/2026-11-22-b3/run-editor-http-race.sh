#!/bin/bash
set -euo pipefail
src=${0%/*}/editor_http_race_test.go.in
dst=cmd/arclet/editor_http_race_test.go
test ! -e "$dst"
cp "$src" "$dst"
trap 'rm -f "$dst"' EXIT
shasum -a 256 "$0" "$src" "$dst"
test -z "$(gofmt -l "$dst")"
go test -v -count=1 -timeout 40s ./cmd/arclet -run '^TestEditorConcurrentAdmissionHTTP$'

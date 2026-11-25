#!/bin/bash
set -euo pipefail
src=${0%/*}/editor_gateway_sigterm_test.go.in
dst=cmd/arclet/editor_gateway_sigterm_test.go
test ! -e "$dst"
bin=$(mktemp "$PWD/arclet-sigterm.XXXXXX")
trap 'rm -f "$dst" "$bin"' EXIT
cp "$src" "$dst"
shasum -a 256 "$0" "$src" "$dst"
if [ -n "$(gofmt -l "$dst")" ]; then gofmt -d "$dst"; exit 1; fi
go build -o "$bin" ./cmd/arclet
printf 'Built fixture binary SHA-256: %s\n' "$(shasum -a 256 "$bin" | cut -d ' ' -f 1)"
ARCLET_FIXTURE_BINARY="$bin" go test -v -count=1 -timeout 25s ./cmd/arclet -run '^TestEditorGatewaySIGTERM$'

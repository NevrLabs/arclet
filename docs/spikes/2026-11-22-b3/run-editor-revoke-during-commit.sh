#!/bin/bash
set -euo pipefail
src=${0%/*}/editor_revoke_during_commit_test.go.in
dst=cmd/arclet/editor_revoke_during_commit_test.go
test ! -e "$dst"
cp "$src" "$dst"
trap 'rm -f "$dst"' EXIT
shasum -a 256 "$0" "$src" "$dst"
if [ -n "$(gofmt -l "$dst")" ]; then gofmt -d "$dst"; exit 1; fi
go test -v -count=1 -timeout 25s ./cmd/arclet -run '^TestEditorRevokeDuringCommit$'

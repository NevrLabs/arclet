#!/bin/bash
set -euo pipefail
src=${0%/*}/editor_spawn_order_test.go.in
dst=internal/engine/editor_spawn_order_test.go
[[ ! -e $dst && -n ${ARCLET_TEST_DSN:-} ]]
cp "$src" "$dst"
trap 'rm -f "$dst"' EXIT
shasum -a 256 "$0" "$src" "$dst" docs/spikes/2026-11-21-doctor/populated-v4.sql
if [[ -n $(gofmt -l "$dst") ]]; then gofmt -d "$dst"; exit 1; fi
GOENV=off GOWORK=off GOPROXY=off go test -v -count=1 -timeout 45s ./internal/engine -run '^TestEditorSpawnOrder$'

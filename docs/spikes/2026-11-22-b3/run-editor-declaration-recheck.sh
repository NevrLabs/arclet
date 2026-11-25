#!/bin/bash
set -euo pipefail
dir=${0%/*}
delta=$dir/editor-declaration-recheck.patch
base=cmd/arclet/editor_declaration_test.go
shasum -a 256 "$0" "$delta" docs/spikes/2026-11-21-doctor/populated-v4.sql
/usr/bin/patch -s -F 0 -p1 < "$delta"
actual=$(shasum -a 256 "$base")
# A distinct path in the receipt keeps the adopted preimage pin unambiguous.
printf '%s  %s\n' "${actual%% *}" "$base.applied"
[[ ${actual%% *} == "$1" ]]
if [[ -n $(gofmt -l "$base") ]]; then gofmt -d "$base"; exit 1; fi
GOENV=off GOWORK=off GOPROXY=off go test -v -count=1 -timeout 65s ./cmd/arclet -run '^TestEditorDeclarationHTTP$'

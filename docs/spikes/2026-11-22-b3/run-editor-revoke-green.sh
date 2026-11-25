#!/bin/bash
set -euo pipefail
shasum -a 256 "$0"
files=(cmd/arclet/{editor_ingress,editor_revoke_test,main}.go)
if [ -n "$(gofmt -l "${files[@]}")" ]; then gofmt -d "${files[@]}"; exit 1; fi
go test -v -count=1 -timeout 45s ./cmd/arclet -run '^TestEditor(Revoke|Holder|Admission|FirstAttempt)'

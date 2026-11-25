#!/bin/bash
set -euo pipefail
shasum -a 256 "$0"
format=$(gofmt -l cmd/arclet/acp.go cmd/arclet/acp_revoke_test.go)
if [ -n "$format" ]; then
  gofmt -d $format
  exit 1
fi
go test -v -race -count=1 -timeout 45s ./cmd/arclet -run '^TestACP'

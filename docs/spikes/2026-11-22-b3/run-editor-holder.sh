#!/bin/bash
set -euo pipefail
shasum -a 256 "$0"
format=$(gofmt -l cmd/arclet/editor_ingress_test.go cmd/arclet/editor_ingress.go cmd/arclet/main.go)
if [ -n "$format" ]; then
  gofmt -d $format
  exit 1
fi
go test -v -count=1 -timeout 45s ./cmd/arclet -run '^TestEditor(Admission|Holder)HTTP$'

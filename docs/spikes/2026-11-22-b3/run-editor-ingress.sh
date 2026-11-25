#!/bin/bash
set -euo pipefail
shasum -a 256 "$0"
format=$(gofmt -l cmd/arclet/editor_ingress_test.go)
test -z "$format"
go test -v -count=1 -timeout 45s ./cmd/arclet -run '^TestEditorAdmissionHTTP$'

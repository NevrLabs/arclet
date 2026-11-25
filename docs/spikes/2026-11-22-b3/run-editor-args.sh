#!/bin/bash
set -euo pipefail
shasum -a 256 "$0"
gofmt_files=$(gofmt -l internal/engine/editor_args_test.go)
test -z "$gofmt_files"
go test -v -count=1 -timeout 45s ./internal/engine -run '^(TestEditorModelArguments|TestReservedEditorTool|TestTurnRejectsBadCalls)$'

#!/bin/bash
set -euo pipefail
shasum -a 256 "$0"
files=(cmd/arclet/{editor_ingress,editor_ingress_test,editor_claim_test,main}.go internal/engine/{engine,conversation,schedule,editor_claim_test}.go)
if [ -n "$(gofmt -l "${files[@]}")" ]; then
  gofmt -d "${files[@]}"
  exit 1
fi
go test -v -count=1 -timeout 45s ./cmd/arclet -run '^Test(ACP|Editor(Admission|Holder|FirstAttempt)HTTP)'
go test -v -count=1 -timeout 45s ./internal/engine -run '^Test(SubmitTurnOnce|EditorFirstAttemptClaim|Schedule)'

#!/bin/bash
set -euo pipefail
shasum -a 256 "$0"
go test -v -count=1 -timeout 45s ./cmd/arclet -run '^Test(ACP|Editor(Admission|Holder|FirstAttempt)HTTP)'
go test -v -count=1 -timeout 45s ./internal/engine -run '^TestSubmitTurnOnce$'

#!/bin/bash
set -euo pipefail
go test -v -count=1 -timeout 45s ./cmd/arclet -run '^TestEditor(Revoke|Holder|Admission|FirstAttempt)'

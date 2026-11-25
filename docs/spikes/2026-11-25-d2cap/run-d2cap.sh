#!/bin/bash
set -euo pipefail
/usr/bin/shasum -a 256 internal/importer/definitions{,_cap_test}.go
status=0
go test -race -count=1 -v -run 'TestReadSkill' ./internal/importer/ || status=$?
go vet ./internal/importer/
exit "$status"

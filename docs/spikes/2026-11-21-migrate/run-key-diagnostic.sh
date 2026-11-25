#!/bin/bash
set -euo pipefail
export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
export GOTOOLCHAIN=go1.26.11 GOFLAGS=-p=1 GOMAXPROCS=2
cd "$1"
shasum -a 256 "$0" go.mod go.sum internal/secrets/*.go
go version
if [[ -n $(gofmt -l internal/secrets) ]]; then gofmt -d internal/secrets; exit 1; fi
go test -v -count=1 -timeout 30s ./internal/secrets

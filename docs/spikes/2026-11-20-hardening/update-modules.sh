#!/bin/bash
set -euo pipefail
export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
cd "$1"
go version
shasum -a 256 gate.sh go.mod go.sum
go get golang.org/x/text@v0.44.0 golang.org/x/crypto@v0.59.0
go mod tidy
shasum -a 256 go.mod go.sum

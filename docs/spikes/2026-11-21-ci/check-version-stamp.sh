#!/bin/bash
# Verify Go's real VCS stamp with an isolated Git fixture and the CI receipt pattern.
set -euo pipefail
export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
export GOTOOLCHAIN=go1.26.11
cd "$1"
fixture=$(mktemp -d "$PWD/stamp.XXXXXX")
trap 'rm -rf "$fixture"' EXIT
cp -R cmd internal go.mod go.sum "$fixture/"
cd "$fixture"
git init -q
git add cmd internal go.mod go.sum
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm fixture
revision=$(git rev-parse HEAD)
[[ -z $(git status --porcelain) ]]
# The old placement creates an untracked file before building.
go build -o "$1/stamp-dirty" ./cmd/arclet | tee receipt.log
"$1/stamp-dirty" version | grep -E "^arclet [^[:space:]]+ rev $revision dirty$"
rm receipt.log
# The new placement stays outside the Git root and preserves the VCS stamp.
go build -o "$1/stamp-clean" ./cmd/arclet | tee "$1/stamp-check.log"
"$1/stamp-clean" version | tee -a "$1/stamp-check.log"
grep -E "^arclet [^[:space:]]+ rev $revision clean$" "$1/stamp-check.log"
[[ -z $(git status --porcelain) ]]

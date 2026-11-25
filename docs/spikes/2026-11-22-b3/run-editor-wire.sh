#!/bin/bash
set -euo pipefail
fixture=docs/spikes/2026-11-22-b3/editor_wire_test.go
shasum -a 256 "$0" "$fixture"
export GOENV=off GOWORK=off GOPROXY=off
exec go test -mod=readonly -v -count=1 -timeout 20s -run '^TestEditorWireSDK$' "$fixture"

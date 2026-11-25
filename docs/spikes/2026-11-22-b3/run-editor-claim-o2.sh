#!/bin/bash
set -euo pipefail
shasum -a 256 "$0"
for case in ack race; do
  /bin/bash "${0%/*}/run-editor-http-$case.sh"
done

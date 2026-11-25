#!/bin/bash
# Linux counterpart of the macOS run-local-model.sh, using the gate's scratch DB.
set -euo pipefail
binary=$1
D=$(mktemp -d)
provider= gateway=
stop_gateway() { kill -TERM "$gateway"; wait "$gateway"; gateway=; }
cleanup() {
  if [[ -n $gateway ]]; then stop_gateway || true; fi
  if [[ -n $provider ]]; then kill -TERM "$provider" 2>/dev/null || true; wait "$provider" || true; fi
}
trap cleanup EXIT
printf '%s\n' '74a4da8c9fdbcd15bd1f6d01d621410d31c6fc00986f5eb687824e7b93d7a9db  model.gguf' | sha256sum -c -
tar -xzf /src/llama.tar.gz -C "$D"
llama=$(find "$D" -name llama-server -type f)
"$llama" --version
port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
"$llama" -m "$PWD/model.gguf" --host 127.0.0.1 --port "$port" --alias arclet-local \
  -c 4096 -n 128 -t 2 -ngl 0 -np 1 > "$D/model-server.log" 2>&1 &
provider=$!
for ((i=0; i<120; i++)); do
  if ! kill -0 "$provider" 2>/dev/null; then cat "$D/model-server.log"; exit 1; fi
  if curl -fsS --max-time 1 "http://127.0.0.1:$port/health" >/dev/null 2>&1; then break; fi
  sleep .25
done
curl -fsS --max-time 2 "http://127.0.0.1:$port/health"
printf '\n'
export ARCLET_HOME="$D/home" ARCLET_ENDPOINT="http://127.0.0.1:$port/v1/chat/completions"
export ARCLET_MODEL=arclet-local ARCLET_SKILL=brief
unset ARCLET_API_KEY ARCLET_PROVIDER_SECRET
mkdir -m 700 "$ARCLET_HOME"
mkdir -p "$ARCLET_HOME/skills/brief"
printf '%s\n' '---' 'name: brief' '---' 'Answer with only the requested word.' > "$ARCLET_HOME/skills/brief/SKILL.md"
"$binary" init
start_gateway() {
  "$binary" serve & gateway=$!
  for ((i=0; i<100; i++)); do
    kill -0 "$gateway" 2>/dev/null || return 1
    if [[ -S $ARCLET_HOME/gateway.sock ]]; then return 0; fi
    sleep .05
  done
  return 1
}
start_gateway
printf '/remember The project color is violet.\nReply with exactly the capital of France.\n' | timeout 45 "$binary" chat proof > "$D/first"
grep -Fx 'Arclet: Session note saved.' "$D/first" || grep -Fx '> Arclet: Session note saved.' "$D/first"
grep -Ei '^.*Arclet: Paris[.!]?$' "$D/first"
stop_gateway
start_gateway
printf '/memory\nWhat is the project color in the saved session note? Reply with that color only.\n' | timeout 45 "$binary" chat proof > "$D/second"
grep -Fx 'The project color is violet.' "$D/second"
grep -Ei '^.*Arclet: violet[.!]?$' "$D/second"
"$binary" history proof > "$D/history"
grep -Ei '^Arclet: Paris[.!]?$' "$D/history"
grep -Ei '^Arclet: violet[.!]?$' "$D/history"
session=$(python3 - "$binary" <<'PY'
import os, sys, runpy

binary = sys.argv[1]
runpy.run_path('docs/plans/tui-smoke.py')['run_tui'](
    binary, os.environ, 'terminal-proof', 'Reply with exactly the capital of France.', 'Paris')
print(runpy.run_path('docs/plans/preview-smoke.py')['acp_smoke'](binary, os.environ, (
    ('The project color is violet. Reply with the project color only.', r'(?i)\s*violet[.!]?\s*'),
    ('What is the project color? Reply with the color only.', r'(?i)\s*violet[.!]?\s*'),
)))
PY
)
stop_gateway
start_gateway
"$binary" history "$session" > "$D/acp-history"
python3 - "$D/acp-history" <<'PY'
from pathlib import Path
import re, sys

first, reply, second, recalled = Path(sys.argv[1]).read_text().splitlines()
assert first == 'You: The project color is violet. Reply with the project color only.'
assert second == 'You: What is the project color? Reply with the color only.'
assert all(re.fullmatch(r'Arclet: violet[.!]?', line.strip(), re.I) for line in (reply, recalled))
PY
stop_gateway
echo 'PASS: local Qwen via CLI, PTY and ACP; note and replies survived gateway restart.'

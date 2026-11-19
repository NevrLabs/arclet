#!/bin/bash
set -euo pipefail
umask 077
export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
cd "$1"
assets=$2
pg=$HOME/.cache/arclet-spike/postgresql-18.7.0-aarch64-apple-darwin/bin
D=$(mktemp -d /private/tmp/alive.XXXXXX)
provider= gateway=
stop_gateway() { if [[ -n $gateway ]]; then kill -TERM "$gateway"; wait "$gateway"; gateway=; fi; }
cleanup() {
  if [[ -n $gateway ]]; then kill -TERM "$gateway" 2>/dev/null || true; wait "$gateway" || true; fi
  if [[ -n $provider ]]; then kill -TERM "$provider" 2>/dev/null || true; wait "$provider" || true; fi
  if "$pg/pg_ctl" -D "$D/data" -m fast -w stop >/dev/null 2>&1 || [[ ! -f $D/data/postmaster.pid ]]; then rm -rf "$D"; fi
}
trap cleanup EXIT
sw_vers
printf '%s\n' '3486ab83d0e561e1771b1eafc6719804d89fb74e81c47aab7c1a418c96e6b532  llama.tar.gz' '74a4da8c9fdbcd15bd1f6d01d621410d31c6fc00986f5eb687824e7b93d7a9db  model.gguf' | (cd "$assets" && shasum -a 256 -c -)
find cmd internal -type f | sort | xargs shasum -a 256
shasum -a 256 go.mod go.sum docs/plans/tui-smoke.py docs/plans/preview-smoke.py "$0"
mkdir "$D/sock" "$D/llama"
/usr/bin/tar -xzf "$assets/llama.tar.gz" -C "$D/llama"
"$pg/initdb" -D "$D/data" -U arclet -A trust --no-sync >/dev/null
"$pg/pg_ctl" -D "$D/data" -l "$D/pg.log" -w -o "-k $D/sock -c listen_addresses='' -p 54329" start
port=$(/usr/bin/python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
"$D/llama/llama-b12535/llama-server" -m "$assets/model.gguf" --host 127.0.0.1 --port "$port" --alias arclet-local -c 4096 -n 128 -t 2 -ngl 0 -np 1 > "$PWD/model-server.log" 2>&1 &
provider=$!
for ((i=0; i<120; i++)); do
  kill -0 "$provider" 2>/dev/null || exit 2
  if /usr/bin/curl -fsS --max-time 1 "http://127.0.0.1:$port/health" >/dev/null 2>&1; then break; fi
  sleep .25
done
/usr/bin/curl -fsS --max-time 2 "http://127.0.0.1:$port/health"
printf '\n'
export ARCLET_DSN="postgres://arclet@/postgres?host=$D/sock&port=54329&sslmode=disable"
export ARCLET_HOME="$D/home" ARCLET_ENDPOINT="http://127.0.0.1:$port/v1/chat/completions" ARCLET_MODEL=arclet-local
unset ARCLET_API_KEY ARCLET_PROVIDER_SECRET
export ARCLET_SKILL=brief
mkdir -m 700 "$ARCLET_HOME"
mkdir -p "$ARCLET_HOME/skills/brief"
printf '%s\n' '---' 'name: brief' '---' 'Answer with only the requested word.' > "$ARCLET_HOME/skills/brief/SKILL.md"

go build -o "$D/arclet" ./cmd/arclet
"$D/arclet" init
start_gateway() {
  "$D/arclet" serve & gateway=$!
  for ((i=0; i<100; i++)); do
    kill -0 "$gateway" 2>/dev/null || return 2
    if [[ -S $ARCLET_HOME/gateway.sock ]]; then return 0; fi
    sleep .05
  done
  return 2
}
start_gateway
printf '/remember The project color is violet.\nReply with exactly the capital of France.\n' | "$D/arclet" chat proof > "$D/first"
/usr/bin/grep -Ex '(> )?Arclet: Session note saved\.' "$D/first" || { /bin/cat "$D/first"; exit 1; }
/usr/bin/grep -Ei '^.*Arclet: Paris[.!]?$' "$D/first"
stop_gateway
start_gateway
printf '/memory\nWhat is the project color in the saved session note? Reply with that color only.\n' | "$D/arclet" chat proof > "$D/second"
/usr/bin/grep -Fx 'The project color is violet.' "$D/second"
/usr/bin/grep -Ei '^.*Arclet: violet[.!]?$' "$D/second"
"$D/arclet" history proof > "$D/history"
/usr/bin/grep -Ei '^Arclet: Paris[.!]?$' "$D/history"
/usr/bin/grep -Ei '^Arclet: violet[.!]?$' "$D/history"
/usr/bin/python3 - "$D/arclet" "$PWD/tui-live.capture" <<'PY'
import os, sys, runpy
from pathlib import Path
run = runpy.run_path('docs/plans/tui-smoke.py')['run_tui']
Path(sys.argv[2]).write_bytes(run(sys.argv[1], os.environ, 'terminal-proof', 'Reply with exactly the capital of France.', 'Paris'))
PY
stop_gateway
printf '%s\n' 'PASS: real local Qwen inference through Arclet; PostgreSQL history and note recovered after gateway restart.'
start_gateway
session=$(/usr/bin/python3 - "$D/arclet" <<'PY'
import os, sys, runpy

smoke = runpy.run_path('docs/plans/preview-smoke.py')['acp_smoke']
print(smoke(sys.argv[1], os.environ, (
    ('The project color is violet. Reply with the project color only.', r'(?i)\s*violet[.!]?\s*'),
    ('What is the project color? Reply with the color only.', r'(?i)\s*violet[.!]?\s*'),
)))
PY
)
stop_gateway
start_gateway
"$D/arclet" history "$session" > "$D/acp-history"
/usr/bin/python3 - "$D/acp-history" <<'PY'
from pathlib import Path
import re, sys

first, reply, second, recalled = Path(sys.argv[1]).read_text().splitlines()
assert first == 'You: The project color is violet. Reply with the project color only.'
assert second == 'You: What is the project color? Reply with the color only.'
assert all(re.fullmatch(r'Arclet: violet[.!]?', line.strip(), re.I) for line in (reply, recalled))
PY
stop_gateway
printf '%s\n' 'PASS: local Qwen recalled the project color on a second ACP prompt; both replies survived gateway restart.'

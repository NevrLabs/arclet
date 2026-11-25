#!/bin/bash
# MacBook entry point for scripts/macbook-gate.py --runner.
set -euo pipefail
export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
cd "$1"
mode=${2:-all}
case "$mode" in all|systemd) ;; *) echo 'expected all or systemd' >&2; exit 2;; esac
[[ $mode != all || $# == 3 ]]
[[ $(uname -sm) == 'Darwin arm64' ]]
docker() { command docker --context colima "$@"; }
[[ $(docker info --format '{{.OSType}}/{{.Architecture}}/{{.CgroupVersion}}') == linux/aarch64/2 ]]
docker version --format 'Colima Docker {{.Server.Version}}'
pg=postgres@sha256:e754b839f447639b7004895f4d8a4bfcb4e9dbe3a1bc035f27f646562a16fd61
job=${PWD##*/}-linux
spike=docs/spikes/2026-11-20-linux
container=
cleanup() {
  if [[ -n $container ]]; then
    docker rm -fv "$container" >/dev/null
    echo 'Removed disposable Linux container and anonymous volumes.'
  fi
  # Automatic Go toolchain extraction can leave read-only directories even with -modcacherw.
  if [[ -d modules ]]; then chmod -R u+w modules; fi
  rm -rf go.tar.gz llama.tar.gz modules
}
umask 077
trap cleanup EXIT
# Use the Mac's trusted TLS path, then Go's checksum-verified file proxy in Linux.
GOFLAGS=-modcacherw GOMODCACHE="$PWD/modules" go mod download
curl -fsSL --retry 2 --max-time 120 https://go.dev/dl/go1.26.11.linux-arm64.tar.gz -o go.tar.gz
printf '%s\n' '6c2f29b458b5add0835f18b776f69c8881a6d88428f1484a6da55755e620757e  go.tar.gz' | shasum -a 256 -c -
assets=()
if [[ $mode == all ]]; then
  shasum -a 256 "$spike/run-qwen.sh"
  assets=(--mount "type=bind,source=$3/model.gguf,target=/model.gguf,readonly")
  curl -fsSL --retry 2 --max-time 120 https://github.com/ggml-org/llama.cpp/releases/download/b12535/llama-b12535-bin-ubuntu-arm64.tar.gz -o llama.tar.gz
  printf '%s\n' '2712d2bf3b387744d1db5f59aed51d7602d94653e06495cd6bf79ff541ea08b8  llama.tar.gz' | shasum -a 256 -c -
fi
shasum -a 256 gate.sh "$spike/run-in-container.sh" "$spike/check-systemd.py"
for f in deploy/systemd/arclet.service deploy/launchd/dev.arclet.gateway.plist; do
  if [[ -f $f ]]; then shasum -a 256 "$f"; fi
done
if [[ -f deploy/launchd/dev.arclet.gateway.plist ]]; then
  /usr/bin/plutil -lint deploy/launchd/dev.arclet.gateway.plist
fi
# No published ports, host cgroups, Docker socket or host write mounts.
container=$(docker run -d --name "$job" --platform linux/arm64 --privileged --cgroupns=private \
  --tmpfs /run --tmpfs /run/lock --memory 4g --cpus 4 \
  --mount "type=bind,source=$PWD,target=/src,readonly" ${assets[@]+"${assets[@]}"} \
  -e container=docker -e DEBIAN_FRONTEND=noninteractive --entrypoint /bin/bash "$pg" \
  -c 'set -e; apt-get -qq update; apt-get -qq install -y --no-install-recommends systemd systemd-sysv libpam-systemd dbus python3 file procps curl libgomp1 gcc libc6-dev; tar -xzf /src/go.tar.gz -C /opt; exec /sbin/init')
for ((i=0; i<180; i++)); do
  if docker exec "$container" systemctl show -p SystemState --value 2>/dev/null | grep -Eq '^(running|degraded)$'; then break; fi
  if [[ $(docker inspect --format '{{.State.Running}}' "$container") != true ]]; then break; fi
  sleep 1
done
docker logs "$container"
docker exec "$container" systemctl show -p SystemState --value | grep -E '^(running|degraded)$'
docker exec "$container" /bin/bash "/src/$spike/run-in-container.sh" "$mode"

#!/bin/bash
set -euo pipefail
spike=docs/spikes/2026-11-20-linux
pg=/usr/lib/postgresql/18/bin
mode=$1
if [[ $EUID == 0 ]]; then
  uname -smr
  . /etc/os-release
  echo "$PRETTY_NAME"
  systemctl --version
  useradd --create-home arclet
  mkdir /srv/arclet
  cp -R /src/cmd /src/internal /src/go.mod /src/go.sum /src/docs /srv/arclet/
  cp -R /src/modules/cache/download /srv/arclet/proxy
  if [[ $mode == all ]]; then
    install -m 444 /model.gguf /srv/arclet/model.gguf
  fi
  chown -R arclet:arclet /srv/arclet
  if [[ -f /src/deploy/systemd/arclet.service ]]; then
    runuser -u arclet -- mkdir -p /home/arclet/.config/systemd/user
    install -m 644 /src/deploy/systemd/arclet.service /home/arclet/.config/systemd/user/
  fi
  uid=$(id -u arclet)
  loginctl enable-linger arclet
  systemctl start "user@$uid.service"
  exec runuser -u arclet -- env PATH="/opt/go/bin:$pg:$PATH" GOTOOLCHAIN=local \
    XDG_RUNTIME_DIR="/run/user/$uid" DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$uid/bus" \
    /bin/bash "/srv/arclet/$spike/run-in-container.sh" "$mode"
fi

cd /srv/arclet
umask 077
export TERM=xterm-256color GOPROXY=file:///srv/arclet/proxy
D=$(mktemp -d /var/tmp/arclet.XXXXXX)
export TMPDIR="$D"
trap 'pg_ctl -D "$D/pg" -m fast -w stop >/dev/null 2>&1 || true; rm -rf "$D"' EXIT
pg_ctl --version
go version
mkdir "$D/sock"
initdb -D "$D/pg" -U arclet -A trust --no-sync >/dev/null
pg_ctl -D "$D/pg" -l "$D/pg.log" -w -o "-k $D/sock -c listen_addresses='' -p 54329" start
export ARCLET_TEST_DSN="postgres://arclet@/postgres?host=$D/sock&port=54329&sslmode=disable"
export ARCLET_TEST_PSQL="$pg/psql"
psql "$ARCLET_TEST_DSN" -XAt -c 'SHOW server_version'
find cmd internal -type f -print0 | sort -z | xargs -0 sha256sum
sha256sum go.mod go.sum docs/plans/{preview-smoke,tui-smoke}.py
if [[ $mode == all ]]; then
  if [[ -n $(gofmt -l cmd internal) ]]; then gofmt -d cmd internal; exit 1; fi
  go mod verify
  go vet ./...
  ARCLET_S2=1 go test -v -count=1 -timeout 4m ./...
fi
install -d "$HOME/.local/bin"
arm="$HOME/.local/bin/arclet"
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o "$arm" ./cmd/arclet
if [[ $mode == all ]]; then
  amd="$D/arclet-amd64"
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o "$amd" ./cmd/arclet
  file "$arm" "$amd"
  sha256sum "$arm" "$amd"
  echo '=== native arm64 preview smoke ==='
  createdb --maintenance-db="$ARCLET_TEST_DSN" preview
  ARCLET_DSN="${ARCLET_TEST_DSN/\/postgres?/\/preview?}" python3 docs/plans/preview-smoke.py "$arm"
fi

echo '=== systemd user-service smoke ==='
createdb --maintenance-db="$ARCLET_TEST_DSN" supervised
ARCLET_DSN="${ARCLET_TEST_DSN/\/postgres?/\/supervised?}" python3 "$spike/check-systemd.py"
if [[ $mode == all ]]; then
  echo '=== native arm64 Qwen proof ==='
  createdb --maintenance-db="$ARCLET_TEST_DSN" qwen
  ARCLET_DSN="${ARCLET_TEST_DSN/\/postgres?/\/qwen?}" bash "$spike/run-qwen.sh" "$arm"
fi

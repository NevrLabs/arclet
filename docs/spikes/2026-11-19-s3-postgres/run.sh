#!/bin/bash
# ADR 0001 P7/S3: synthetic Apple Silicon macOS scratch clusters only.
set -euo pipefail
export PATH=/usr/bin:/bin:/usr/sbin:/sbin LC_ALL=C
umask 077
fail() { echo "FAIL: $*" >&2; exit 1; }
[[ $# == 0 && $(uname -s) == Darwin && $(uname -m) == arm64 && $EUID != 0 ]] ||
  fail 'run with no arguments as a non-root Apple Silicon macOS user'

# Same upstream release asset and SHA-256 as S1, not an Arclet release bundle.
version=18.7.0
asset=postgresql-$version-aarch64-apple-darwin.tar.gz
sha=86456c0ed99d2466524eaa074db6580cf7d748b91042e252c83eaca9a9d216e7
port=54329
shasum -a 256 "$0"
uname -mrs; sw_vers -productVersion; date -u +%FT%TZ
work=$(mktemp -d /private/tmp/arclet-s3.XXXXXX)
bin=$work/pg/bin
printf 'scratch=%s\n' "$work"
pg() {
  local tool=$1; shift
  env -i PATH="$PATH" HOME="$work" TMPDIR="$work" LC_ALL=C PGPASSFILE=/dev/null \
    PGCONNECT_TIMEOUT=5 "$bin/$tool" "$@"
}
client() {
  local tool=$1 cluster=$2 user=$3; shift 3
  pg "$tool" -h "$work/$cluster.sock" -p "$port" -U "$user" -d postgres "$@"
}
sql() { client psql "$1" "$2" -X -w -v ON_ERROR_STOP=1 -qAt "${@:3}"; }
cleanup() {
  local rc=$? cluster dir
  trap - EXIT
  # Only stop a responding server identified through this run's private socket.
  # Never signal a bare PID or remove a lock file or shared-memory segment.
  for cluster in dst src; do
    [[ -f "$work/$cluster/postmaster.pid" ]] || continue
    if dir=$(sql "$cluster" "${cluster}_admin" -c 'SHOW data_directory') &&
       [[ $dir == "$work/$cluster" ]] &&
       pg pg_ctl -D "$dir" -w -t 15 -m fast stop; then
      continue
    fi
    rc=1
  done
  if (( rc == 0 )); then
    rm -rf -- "$work" || rc=1
  else
    printf 'Failure: scratch retained at %s; inspect logs before cleanup.\n' "$work" >&2
  fi
  printf 'S3 scratch slice exit=%s\n' "$rc"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cd "$work"

# Ignore user curl settings, proxies, and credentials; download only the public asset.
env -i PATH="$PATH" HOME="$work" curl -q -fsSL --max-time 180 -o "$asset" \
  "https://github.com/theseus-rs/postgresql-binaries/releases/download/$version/$asset"
printf '%s  %s\n' "$sha" "$asset" | shasum -a 256 -c -
mkdir pg
tar -xzf "$asset" -C pg --strip-components=1
pg postgres --version

start() { pg pg_ctl -D "$work/$1" -l "$work/$2.log" -w -t 30 start; }
cluster_init() {
  local cluster=$1
  mkdir "$work/$cluster.sock"
  # ponytail: trust inside the 0700 scratch socket directory only; no product auth drill.
  pg initdb -D "$work/$cluster" -U "${cluster}_admin" --locale=C --encoding=UTF8 \
    --auth-local=trust --auth-host=reject >"$cluster.init.log"
  cat >>"$work/$cluster/postgresql.conf" <<EOF
listen_addresses = ''
unix_socket_directories = '$work/$cluster.sock'
unix_socket_permissions = 0700
port = $port
shared_buffers = 32MB
max_connections = 20
EOF
  start "$cluster" "$cluster"
}
cluster_init src

# One idle snapshot before any client connects. RSS sum is not unique physical memory.
read -r pid <src/postmaster.pid
printf 'idle sample: PID PPID RSS_KiB COMMAND\n'
ps -axo pid=,ppid=,rss=,comm= | awk -v pid="$pid" '
  $1 == pid || $2 == pid { print; total += $3; count++; if ($1 == pid && $3 > 0) found=1 }
  END {
    if (!found) exit 1
    printf "idle RSS: summed ps RSS=%d KiB across %d processes (postmaster + direct children)\n", total, count
  }'
[[ $(sql src src_admin -c "SELECT current_setting('listen_addresses') = '' AND inet_server_addr() IS NULL") == t ]] ||
  fail 'source is not socket-only'

# Exercise the native interlock; an unrelated startup failure isn't a pass.
cp src/postmaster.pid live.pid
if start src duplicate >duplicate.ctl.log 2>&1; then fail 'duplicate startup unexpectedly succeeded'; fi
cat duplicate.ctl.log duplicate.log
# Match the server error, not pg_ctl's preliminary warning.
grep -Eq 'FATAL: +lock file "postmaster\.pid" already exists' duplicate.log || fail 'missing live-PGDATA refusal'
cmp src/postmaster.pid live.pid || fail 'first postmaster lock changed'
[[ $(sql src src_admin -c 'SELECT 1') == 1 ]] || fail 'first server stopped responding'
echo 'PASS: live PGDATA refused second startup; original still serves queries'

sql src src_admin <<'SQL'
CREATE ROLE spike_app LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE;
CREATE TABLE public.fixture (id integer PRIMARY KEY, label text NOT NULL);
ALTER TABLE public.fixture OWNER TO spike_app;
INSERT INTO public.fixture VALUES (1, 'synthetic-one'), (2, 'synthetic-two');
SQL

backup() {
  local stage
  stage=$(mktemp -d "$work/backup.XXXXXX") || return 1
  # Explicit checks: this function also runs in an if condition (no errexit).
  pg pg_dumpall -w -h "$work/src.sock" -p "$port" -U src_admin -l postgres \
    --globals-only >"$stage/globals.sql" || return 1
  client pg_dump src src_admin -w -Fc -f "$stage/database.dump" || return 1
  sql src src_admin -c "SELECT name, setting, unit FROM pg_settings
    WHERE name IN ('server_version', 'listen_addresses', 'shared_buffers', 'max_connections', 'fsync') ORDER BY name;
    SELECT extname, extversion FROM pg_extension ORDER BY extname;" >"$stage/manifest.txt" || return 1
  if [[ $1 == corrupt ]]; then
    printf 'deliberately invalid archive\n' >"$stage/database.dump" || return 1
  fi
  if ! pg pg_restore --list "$stage/database.dump" >"$stage/toc.txt"; then
    echo 'Backup rejected: pg_restore --list failed; not publishing' >&2
    return 2
  fi
  # ponytail: same-filesystem rename is atomic for readers, not a power-loss durability test.
  tar -cf "$stage/publish.tar" -C "$stage" globals.sql database.dump manifest.txt toc.txt || return 1
  mv -f "$stage/publish.tar" "$work/backup.tar" || return 1
}
backup good
shasum -a 256 backup.tar >good.sha256
cat good.sha256
if backup corrupt; then fail 'corrupted backup unexpectedly published'; else rc=$?; fi
[[ $rc == 2 ]] || fail 'backup failed before the intended list check'
shasum -a 256 -c good.sha256
echo 'PASS: rejected backup left the previous good artifact unchanged'

cluster_init dst
[[ $(sql dst dst_admin -c 'SHOW data_directory') == "$work/dst" ]] || fail 'wrong restore destination'
[[ $(sql dst dst_admin -c "SELECT current_setting('listen_addresses') = '' AND inet_server_addr() IS NULL") == t ]] ||
  fail 'destination is not socket-only'
mkdir restore
tar -xf backup.tar -C restore
cat restore/manifest.txt
# Different bootstrap role lets globals replay with ON_ERROR_STOP and no ignored SQL errors.
sql dst dst_admin -f restore/globals.sql
client pg_restore dst dst_admin -w --exit-on-error --single-transaction restore/database.dump
[[ $(sql dst dst_admin -c "SELECT rolcanlogin AND NOT (rolsuper OR rolinherit OR rolcreatedb OR rolcreaterole)
  FROM pg_roles WHERE rolname = 'spike_app'") == t ]] || fail 'fixture role not restored'
[[ $(sql dst dst_admin -c "SELECT tableowner FROM pg_tables WHERE schemaname = 'public' AND tablename = 'fixture'") == spike_app ]] ||
  fail 'fixture ownership not restored'
[[ $(sql dst spike_app -c 'SELECT id, label FROM public.fixture ORDER BY id') == $'1|synthetic-one\n2|synthetic-two' ]] ||
  fail 'restored rows differ'
echo 'PASS: published artifact restored into different scratch PGDATA; role, owner and rows verified'

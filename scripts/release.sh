#!/bin/sh
set -efu
export LC_ALL=C
umask 077

fail() { printf 'release: %s\n' "$*" >&2; exit 1; }
usage() { fail 'usage: release.sh --version <semver> --out <dir> --sign-key <path>'; }
version='' out='' key=''
while [ "$#" -gt 0 ]; do
    [ "$#" -ge 2 ] || usage
    case $1 in
        --version) version=$2 ;;
        --out) out=$2 ;;
        --sign-key) key=$2 ;;
        *) usage ;;
    esac
    shift 2
done
[ -n "$out" ] || usage
if [ -z "$key" ] || [ ! -f "$key" ] || [ ! -s "$key" ]; then
    fail 'an explicit private signing key is required'
fi
# Numeric prerelease identifiers cannot have leading zeroes; build identifiers can.
n='(0|[1-9][0-9]*)'
p="($n|[0-9]*[a-zA-Z-][0-9a-zA-Z-]*)"
b='[0-9a-zA-Z-]+'
printf '%s\n' "$version" | awk -v re="^${n}[.]${n}[.]$n(-$p([.]$p)*)?([+]$b([.]$b)*)?$" \
    'NR != 1 || $0 !~ re { exit 1 }' || fail 'invalid SemVer'
case ${SOURCE_DATE_EPOCH-} in
    ''|*[!0-9]*) fail 'SOURCE_DATE_EPOCH must be a nonnegative Unix timestamp' ;;
esac

case $out in /*) ;; *) out=$PWD/$out ;; esac
case $key in /*) ;; *) key=$PWD/$key ;; esac
cd -P "$(dirname "$0")/.."
case $(uname -s) in
    Darwin) stamp=$(date -u -r "$SOURCE_DATE_EPOCH" +%Y%m%d%H%M.%S) ;;
    Linux) stamp=$(date -u -d "@$SOURCE_DATE_EPOCH" +%Y%m%d%H%M.%S) ;;
    *) fail 'unsupported build host' ;;
esac
export TZ=UTC0 COPYFILE_DISABLE=1
unset GZIP TAR_OPTIONS SSH_AUTH_SOCK SSH_AGENT_PID
GOTOOLCHAIN=$(awk '$1 == "toolchain" { n++; if (NF == 2 && $2 ~ /^go1\.[0-9]+\.[0-9]+$/) v=$2 }
    END { if (n != 1 || !v) exit 1; print v }' go.mod) ||
    fail 'expected one exact toolchain directive in go.mod'
export GOTOOLCHAIN GOENV=off GOWORK=off GOFLAGS='' GOEXPERIMENT='' GOTELEMETRY=off
export GOPROXY=off CGO_ENABLED=0 GOAMD64=v1 GOARM64=v8.0

# ponytail: use a fresh, private output directory per invocation; no shared
# writer lock or publication transaction.
targets='darwin-arm64 linux-amd64 linux-arm64'
mkdir -p "$out"
set --
for target in $targets; do set -- "$@" "arclet-$version-$target.tar.gz"; done
set -- "$@" install.sh
for name in "$@" SHA256SUMS SHA256SUMS.sig; do
    if [ -e "$out/$name" ] || [ -L "$out/$name" ]; then fail "output already exists: $name"; fi
done

# Populate the pinned toolchain and module cache before invoking this script.
go mod verify
work=$(mktemp -d "$out/.arclet-release.XXXXXX")
trap 'rm -rf "$work"' 0
trap 'exit 1' HUP INT TERM
stage=$work/payload
mkdir -p "$stage/docs" "$stage/deploy/launchd" "$stage/deploy/systemd"
for target in $targets; do
    GOOS=${target%-*} GOARCH=${target#*-} go build -mod=readonly -trimpath -buildvcs=false \
        -ldflags='-s -w -buildid=' -o "$stage/arclet" ./cmd/arclet
    case $target in
        darwin-*) units='deploy/launchd/dev.arclet.backup.plist deploy/launchd/dev.arclet.gateway.plist' ;;
        linux-*) units='deploy/systemd/arclet-backup.service deploy/systemd/arclet-backup.timer deploy/systemd/arclet.service' ;;
    esac
    (
        # Release paths are literal, whitespace-free and in byte-sorted order.
        # shellcheck disable=SC2086
        set -- LICENSE.md README.md arclet $units docs/backup.md docs/install.md
        for name do
            [ "$name" = arclet ] || install -m 0644 "$name" "$stage/$name"
        done
        cd "$stage"
        chmod 0755 arclet
        touch -t "$stamp" "$@"
        # Track the producer's exit independently; POSIX sh has no pipefail.
        {
            case $(uname -s) in
                Darwin) tar --format ustar --uid 0 --gid 0 --uname root --gname root \
                            --no-acls --no-xattrs --no-fflags -cf - "$@" ;;
                Linux) tar --format ustar --owner=root:0 --group=root:0 -cf - "$@" ;;
            esac && : > "$work/tar-$target.ok"
        } | gzip -n -9 > "$work/arclet-$version-$target.tar.gz"
        [ -f "$work/tar-$target.ok" ] || fail "archive creation failed: $target"
    )
done
install -m 0755 scripts/install.sh "$work/install.sh"
(
    cd "$work"
    if command -v sha256sum >/dev/null 2>&1; then sha256sum "$@"
    else shasum -a 256 "$@"; fi > SHA256SUMS
    ssh-keygen -Y sign -n arclet-release -f "$key" SHA256SUMS
)
for name in "$@" SHA256SUMS SHA256SUMS.sig; do
    chmod a+r "$work/$name"
    mv "$work/$name" "$out/$name"
done

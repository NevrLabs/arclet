#!/bin/sh
set -efu
export LC_ALL=C COPYFILE_DISABLE=1
umask 077
unset TAR_OPTIONS GZIP

fail() { printf 'install: %s\n' "$*" >&2; exit 1; }
usage() {
    fail 'usage: install.sh --version <semver> --prefix <absolute> --artifacts <dir> --allowed-signers <file> | --uninstall --prefix <absolute>'
}
valid_version() {
    n='(0|[1-9][0-9]*)'
    p="($n|[0-9]*[a-zA-Z-][0-9a-zA-Z-]*)"
    b='[0-9a-zA-Z-]+'
    printf '%s\n' "$1" | awk -v re="^${n}[.]${n}[.]$n(-$p([.]$p)*)?([+]$b([.]$b)*)?$" \
        'NR != 1 || $0 !~ re { exit 1 }'
}

uninstall=0
version='' prefix='' artifacts='' allowed=''
if [ "${1-}" = --uninstall ]; then uninstall=1; shift; fi
while [ "$#" -gt 0 ]; do
    [ "$#" -ge 2 ] || usage
    case $1 in
        --prefix) prefix=$2 ;;
        --version) [ "$uninstall" = 0 ] || usage; version=$2 ;;
        --artifacts) [ "$uninstall" = 0 ] || usage; artifacts=$2 ;;
        --allowed-signers) [ "$uninstall" = 0 ] || usage; allowed=$2 ;;
        *) usage ;;
    esac
    shift 2
done
case $prefix in /*) ;; *) fail 'prefix must be absolute' ;; esac
prefix=${prefix%/}
case $prefix/ in /|*//*|*/../*|*/./*) fail 'use a non-root prefix without empty, . or .. components' ;; esac

case $(uname -sm) in
    'Darwin arm64') target=darwin-arm64; platform=launchd
        units='deploy/launchd/dev.arclet.backup.plist deploy/launchd/dev.arclet.gateway.plist' ;;
    'Linux aarch64'|'Linux x86_64')
        case $(uname -m) in aarch64) target=linux-arm64 ;; *) target=linux-amd64 ;; esac
        platform=systemd
        units='deploy/systemd/arclet-backup.service deploy/systemd/arclet-backup.timer deploy/systemd/arclet.service' ;;
    *) fail 'unsupported host' ;;
esac
files="LICENSE.md README.md $units docs/backup.md docs/install.md"
bin=$prefix/bin
share=$prefix/share/arclet
active=$bin/arclet
prev=$bin/arclet.prev
state=$share/.arclet-release

# ponytail: user-controlled prefix, one operator at a time; use dirfd-based
# operations and a lock if hostile or concurrent prefix writers are in scope.
check_dirs() (
    for dir do
        while [ -n "$dir" ]; do
            if [ -L "$dir" ] || { [ -e "$dir" ] && [ ! -d "$dir" ]; }; then fail "unsafe directory: $dir"; fi
            dir=${dir%/*}
        done
    done
)
check_leaf() {
    if [ -L "$1" ] || { [ -e "$1" ] && [ ! -f "$1" ]; }; then fail "unsafe file: $1"; fi
}

dirs="share/arclet/deploy/$platform share/arclet/deploy share/arclet/docs share/arclet share bin"
check_dirs "$share/docs" "$share/deploy/$platform" "$bin"
check_leaf "$state"
old='' old_hash='' old_prev=no created=''
if [ -f "$state" ]; then
    {
        IFS= read -r old && IFS= read -r old_hash && IFS= read -r old_prev && IFS= read -r created
    } < "$state" || fail 'invalid installed release identity'
    valid_version "$old" || fail 'invalid installed release version'
    case $old_hash in *[!0-9a-f]*) fail 'invalid installed release digest' ;; esac
    [ "${#old_hash}" = 64 ] || fail 'invalid installed release digest'
    case $old_prev in yes|no) ;; *) fail 'invalid predecessor status' ;; esac
    for dir in $created; do
        case " $dirs " in *" $dir "*) ;; *) fail 'invalid owned directory' ;; esac
    done
fi

check_destination() {
    check_leaf "$1"
    [ -n "$2" ] || [ ! -e "$1" ] || fail "refusing unowned destination: $1"
}
if [ "$uninstall" = 1 ] && [ -z "$old" ]; then exit 0; fi
check_destination "$active" "$old"
if [ "$old_prev" = yes ]; then
    check_destination "$prev" "$old"
elif [ "$uninstall" = 0 ]; then
    check_destination "$prev" ''
fi
for file in $files; do check_destination "$share/$file" "$old"; done

if [ "$uninstall" = 1 ]; then
    for file in $files; do rm -f "$share/$file"; done
    if [ "$old_prev" = yes ]; then rm -f "$prev"; fi
    rm -f "$active" "$state"
    for dir in $dirs; do
        case " $created " in *" $dir "*) rmdir "$prefix/$dir" 2>/dev/null || : ;; esac
    done
    exit 0
fi

if [ -z "$artifacts" ] || [ -z "$allowed" ]; then usage; fi
valid_version "$version" || fail 'invalid SemVer'
case $artifacts in /*) ;; *) artifacts=$PWD/$artifacts ;; esac
case $allowed in /*) ;; *) allowed=$PWD/$allowed ;; esac
name=arclet-$version-$target.tar.gz
base=${TMPDIR:-/tmp}
case $base in /*) ;; *) base=$PWD/$base ;; esac
work=$(mktemp -d "$base/arclet-install.XXXXXX")
bin_stage='' share_stage=''
cleanup() {
    [ -z "$bin_stage" ] || rm -rf "$bin_stage"
    [ -z "$share_stage" ] || rm -rf "$share_stage"
    rm -rf "$work"
}
trap cleanup 0
trap 'exit 1' HUP INT TERM
snapshot() {
    [ -f "$1" ] || fail "required input missing: ${1##*/}"
    cp "$1" "$work/$2"
}
snapshot "$allowed" signers
for file in SHA256SUMS SHA256SUMS.sig "$name"; do snapshot "$artifacts/$file" "$file"; done
sums=$work/SHA256SUMS
archive=$work/$name

# Probe the operation, not an OpenSSH version string. Trust is checked separately.
ssh-keygen -Y check-novalidate -n arclet-release -s "$sums.sig" < "$sums" >/dev/null 2>&1 ||
    fail 'SSHSIG unavailable or invalid release signature'
ssh-keygen -Y verify -f "$work/signers" -I arclet-release -n arclet-release -s "$sums.sig" < "$sums" >/dev/null ||
    fail 'release signature is not trusted'
expected=$(awk -v name="$name" '$2 == name {
    if (NF != 2 || length($1) != 64 || $1 ~ /[^0-9a-f]/ || $0 != $1 "  " name) exit 1
    hash = $1; count++
} END { if (count != 1) exit 1; print hash }' "$sums") || fail 'missing or ambiguous signed archive checksum'
if command -v sha256sum >/dev/null 2>&1; then actual=$(sha256sum < "$archive")
else actual=$(shasum -a 256 < "$archive"); fi
[ "${actual%% *}" = "$expected" ] || fail 'archive checksum mismatch'

# Preserve absolute paths in the listing so the exact-name check rejects them.
# Check names separately: verbose listings alone cannot delimit paths with spaces.
# $files is a fixed whitespace-separated inventory; globbing is disabled.
# shellcheck disable=SC2086
printf '%s\n' arclet $files | sort > "$work/expected"
tar -Ptzf "$archive" > "$work/names" || fail 'cannot list archive'
sort "$work/names" > "$work/sorted"
cmp -s "$work/expected" "$work/sorted" || fail 'unexpected archive inventory'
tar -Ptvzf "$archive" > "$work/types" || fail 'cannot list archive types'
awk 'substr($0,1,1) != "-" || / link to / { exit 1 }
     END { if (NR != n) exit 1 }' n="$(wc -l < "$work/expected")" "$work/types" || fail 'non-regular archive member'

if [ "$old" = "$version" ]; then
    [ "$old_hash" = "$expected" ] || fail 'same version names a different archive'
    printf 'Arclet %s already installed (verified).\n' "$version"
    exit 0
fi
if [ -n "$old" ]; then [ -f "$active" ] || fail 'installed binary missing'; fi
mkdir "$work/payload"
set -- --no-same-owner --no-same-permissions
if [ "$platform" = launchd ]; then set -- "$@" --no-acls --no-xattrs --no-fflags; fi
tar -xzf "$archive" "$@" -C "$work/payload"

for dir in $dirs; do
    if [ ! -d "$prefix/$dir" ]; then created="$created $dir"; fi
done
(umask 022; mkdir -p "$bin" "$share/docs" "$share/deploy/$platform")
bin_stage=$(mktemp -d "$bin/.arclet.XXXXXX")
share_stage=$(mktemp -d "$share/.arclet.XXXXXX")
install -m 0755 "$work/payload/arclet" "$bin_stage/arclet"
if [ -n "$old" ]; then
    install -m 0755 "$active" "$bin_stage/arclet.prev"
    old_prev=yes
fi
mkdir -p "$share_stage/docs" "$share_stage/deploy/$platform"
for file in $files; do install -m 0644 "$work/payload/$file" "$share_stage/$file"; done
printf '%s\n' "$version" "$expected" "$old_prev" "$created" > "$share_stage/identity"

for file in $files; do mv -f "$share_stage/$file" "$share/$file"; done
if [ "$old_prev" = yes ]; then mv -f "$bin_stage/arclet.prev" "$prev"; fi
mv -f "$bin_stage/arclet" "$active"
mv -f "$share_stage/identity" "$state"
printf 'Installed Arclet %s at %s. Provision PostgreSQL 18 and configure Arclet separately; see %s/docs/install.md.\n' \
    "$version" "$active" "$share"

#!/bin/bash
set -euo pipefail
mode=$1
shift
if [[ ! -f scripts/release.sh ]]; then
    printf '%s\n' 'C7: scripts/release.sh absent; want two independent byte-identical linux/amd64 tarballs and a verified SHA256SUMS.'
    rc=1
else
    echo 'PASS O1 release script present'
    rc=0
fi
if [[ "$mode" == red ]]; then
    printf '%s\n' \
        'SKIP O2 reproducibility: GREEN needs release.sh and both independent builds' \
        'SKIP O3 signing: GREEN needs release.sh and SHA256SUMS' \
        'SKIP O4 macOS install: GREEN needs install.sh and signed artifacts' \
        'SKIP O5 reinstall and upgrade: GREEN needs verified installs of two versions' \
        'SKIP O6 Linux arm64 install: GREEN needs a signed Linux artifact and reusable W1 container' \
        'SKIP O6 uninstall: GREEN needs an installed prefix'
    exit "$rc"
fi
[[ "$mode" == green && "$rc" == 0 ]]
sh -n scripts/release.sh
sh -n scripts/install.sh
umask 077
# Keep all fixture state (including the throwaway key) inside the gate workspace.
work=$(mktemp -d "$PWD/.c7.XXXXXX")
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT
python3 - "$work" "$@" <<'PY'
import gzip
import hashlib
import io
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import tarfile

root, *paths = sys.argv[1:]
work = Path(root).resolve()
version, upgrade = '0.0.0-c7gate', '0.0.0-c7gate.1'
expected_version = b'arclet (devel) rev unknown clean\n'
epoch = 1795180365  # committer time of bound design base 15e22fc4d960
namespace = 'arclet-release'
targets = ('darwin-arm64', 'linux-amd64', 'linux-arm64')
source = Path.cwd()
common = {'arclet', 'LICENSE.md', 'README.md', 'docs/install.md', 'docs/backup.md'}

def check(ok, reason):
    if not ok:
        sys.exit(f'C7: {reason}')

def passed(order):
    print(f'PASS {order}', flush=True)

def run(argv, *, env, cwd=None, stdin=None, ok=True):
    p = subprocess.run([str(x) for x in argv], env=env, cwd=cwd, input=stdin,
                       stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=900)
    check((p.returncode == 0) == ok, f'{argv[0]} {argv[1]} exited {p.returncode}, want '
          f'{"success" if ok else "refusal"}\n{p.stdout.decode(errors="replace")}')
    return p.stdout

def sha(data):
    return hashlib.sha256(data).hexdigest()

def unit_paths(target):
    return (['deploy/launchd/dev.arclet.backup.plist', 'deploy/launchd/dev.arclet.gateway.plist']
            if target == 'darwin-arm64' else
            ['deploy/systemd/arclet-backup.service', 'deploy/systemd/arclet-backup.timer', 'deploy/systemd/arclet.service'])

def archive(out, ver, target='darwin-arm64'):
    return out / f'arclet-{ver}-{target}.tar.gz'

home = work / 'home'
home.mkdir()
scratch = work / 'scratch'
scratch.mkdir()
env = {'PATH': os.environ['PATH'], 'HOME': str(home), 'LC_ALL': 'C', 'TMPDIR': str(scratch),
       'SOURCE_DATE_EPOCH': str(epoch), 'GOENV': 'off', 'GOWORK': 'off', 'GOTOOLCHAIN': 'go1.26.11',
       'CGO_ENABLED': '0', 'GOAMD64': 'v1', 'GOARM64': 'v8.0', 'GOTELEMETRY': 'off'}
# The toolchain can bootstrap during preflight, not during the offline builds.
# Owner repair: run() merges stderr, and a first-use toolchain download notice precedes the path.
goroot = Path(os.fsdecode(run(['go', 'env', 'GOROOT'], env=env).strip().splitlines()[-1]))
go = goroot / 'bin/go'
check(run([go, 'version'], env=env).split()[2] == b'go1.26.11', 'wrong release toolchain')

def shim(directory, name, script):
    path = directory / name
    path.write_text('#!/bin/sh\nset -eu\n' + script)
    path.chmod(0o755)
    return path

build_shims = work / 'build-shims'
build_shims.mkdir()
shim(build_shims, 'go', '''if [ "${1-}" = build ]; then
    printf '%s\\n' "$GOOS/$GOARCH $GOCACHE $GOMODCACHE $GOPATH $TMPDIR $GOPROXY $CGO_ENABLED" >> "$C7_BUILD_TRACE"
fi
exec "$C7_GO" "$@"
''')

def preflight(label):
    slot = work / label
    tree, out = slot / 'src', slot / 'out'
    tree.mkdir(parents=True)
    out.mkdir()
    for p in paths:
        dest = tree / p
        dest.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(source / p, dest)
    e = dict(env)
    for name in ('GOCACHE', 'GOMODCACHE', 'GOPATH', 'TMPDIR'):
        directory = slot / name
        directory.mkdir()
        e[name] = str(directory)
    before = [(tree / p).read_bytes() for p in ('go.mod', 'go.sum')]
    run([go, 'mod', 'download'], env=e, cwd=tree)
    run([go, 'mod', 'verify'], env=e, cwd=tree)
    check(before == [(tree / p).read_bytes() for p in ('go.mod', 'go.sum')], f'{label}: module preflight changed pinned inputs')
    e.update(GOPROXY='off', C7_BUILD_TRACE=str(slot / 'build.trace'), C7_GO=str(go),
             PATH=f'{build_shims}:{env["PATH"]}')
    return tree, out, e

def release(tree, e, *args, ok=True):
    return run(['sh', 'scripts/release.sh', *args], env=e, cwd=tree, ok=ok)

def build_trace(e):
    cache = ' '.join(e[n] for n in ('GOCACHE', 'GOMODCACHE', 'GOPATH', 'TMPDIR', 'GOPROXY', 'CGO_ENABLED'))
    want = sorted(f'{t.replace("-", "/")} {cache}' for t in targets)
    trace = Path(e['C7_BUILD_TRACE'])
    check(trace.is_file() and sorted(trace.read_text().splitlines()) == want, 'release build did not use the isolated offline CGO-free inputs')
    print(f'C7 builds: {cache}', flush=True)

def payload(out, ver, target):
    path = archive(out, ver, target)
    header = path.read_bytes()[:10]
    check(len(header) == 10 and header[:4] == b'\x1f\x8b\x08\x00' and header[4:8] == bytes(4),
          f'{path.name}: gzip header has flags or a timestamp (want gzip -n)')
    with tarfile.open(path, 'r:gz') as tar:
        members = tar.getmembers()
        names = sorted(common | set(unit_paths(target)))
        check([m.name for m in members] == names, f'{path.name}: unexpected or unsorted members')
        for m in members:
            check(m.isfile() and not m.pax_headers and (m.uid, m.gid, m.mtime, m.mode) ==
                  (0, 0, epoch, 0o755 if m.name == 'arclet' else 0o644), f'{path.name}: bad metadata for {m.name}')
        result = {m.name: tar.extractfile(m).read() for m in members}  # in-memory reads only
    check(gzip.open(path, 'rb').read(265)[257:265] == b'ustar\x0000', f'{path.name}: expected ustar headers')
    for name in names:
        if name != 'arclet':
            check(result[name] == (source / name).read_bytes(), f'{path.name}: wrong payload for {name}')
    return result

def verify_sums(out, ver):
    expected = sorted([archive(out, ver, t).name for t in targets] + ['install.sh'])
    sums = [(sha((out / name).read_bytes()), name) for name in expected]
    check((out / 'SHA256SUMS').read_text() == ''.join(f'{h}  {n}\n' for h, n in sums),
          f'{ver}: SHA256SUMS missing, unsorted or incorrect')
    check((out / 'install.sh').read_bytes() == (source / 'scripts/install.sh').read_bytes(), 'shipped installer changed')

key = work / 'gate-ed25519'
allowed = work / 'allowed_signers'
ssh_keygen = '/usr/bin/ssh-keygen'
run([ssh_keygen, '-q', '-t', 'ed25519', '-N', '', '-f', key], env=env)
pub = ' '.join(key.with_suffix('.pub').read_text().split()[:2])
allowed.write_text(f'{namespace} namespaces="{namespace}" {pub}\n')

def verify_signature(out):
    run([ssh_keygen, '-Y', 'verify', '-f', allowed, '-I', namespace, '-n', namespace,
         '-s', out / 'SHA256SUMS.sig'], env=env, stdin=(out / 'SHA256SUMS').read_bytes())

left, a, ea = preflight('build-a')
right, b, eb = preflight('build-b')
for tree, out, e in ((left, a, ea), (right, b, eb)):
    release(tree, e, '--version', version, '--out', out, '--sign-key', key)
    build_trace(e)
    verify_sums(out, version)
    print(f'C7 build root={tree} output={out}', flush=True)
check((a / 'SHA256SUMS').read_bytes() == (b / 'SHA256SUMS').read_bytes(), 'independent SHA256SUMS differ')
for target in targets:
    check(archive(a, version, target).read_bytes() == archive(b, version, target).read_bytes(), f'{target}: independent archives differ')
    data = payload(a, version, target)
    binary = work / target
    binary.write_bytes(data['arclet'])
    meta = run([go, 'version', '-m', binary], env=ea).decode().splitlines()
    check(any(line.split()[:3] == ['mod', 'github.com/NevrLabs/arclet', '(devel)'] for line in meta),
          f'{target}: expected the untagged BuildInfo module version')
    os_name, arch = target.split('-')
    cpu = {'amd64': 'GOAMD64=v1', 'arm64': 'GOARM64=v8.0'}[arch]
    settings = {line.strip().split('\t', 1)[1] for line in meta if line.strip().startswith('build\t')}
    check({f'GOOS={os_name}', f'GOARCH={arch}', cpu, 'CGO_ENABLED=0', '-trimpath=true'} <= settings and
          not any(s.startswith('vcs.') for s in settings), f'{target}: unexpected BuildInfo settings')
passed('O2/M2/m2/m3: three byte-identical target pairs, manifest digests, BuildInfo and normalized tar/gzip')

unsigned = work / 'no-key'
unsigned.mkdir()
release(left, ea, '--version', version, '--out', unsigned, ok=False)
check(not any(unsigned.rglob('*.sig')), 'keyless invocation signed output')
for out in (a, b):
    verify_signature(out)
    verify_sums(out, version)
passed('O3/m4: explicit key required, real OpenSSH namespace signature verified')

# PATH recorders block service-manager and database clients and record tar's
# listing/extraction boundary. Negatives must never even try a tar extraction.
probes = work / 'install-shims'
probes.mkdir()
trace = work / 'install.trace'
for name in ('launchctl', 'systemctl', 'sudo', 'psql', 'initdb', 'pg_ctl', 'curl', 'wget'):
    shim(probes, name, 'printf "forbidden:%s\\n" "${0##*/}" >> "$C7_TRACE"\nexit 97\n')
shim(probes, 'tar', '''for arg do
    case "$arg" in
        --extract|--get) event=extract ;;
        --list) event=list ;;
        --*) continue ;;
        -[a-zA-Z]*|[tx]|[tx][fpvz]*)
            case "${arg#-}" in
                *x*) event=extract ;;
                *t*) event=list ;;
                *) continue ;;
            esac ;;
        *) continue ;;
    esac
    printf '%s\\n' "$event" >> "$C7_TRACE"
    [ "$event" != extract ] || [ "$C7_DENY_EXTRACT" = 0 ] || exit 98
    break
done
exec /usr/bin/tar "$@"
''')
shim(probes, 'ssh-keygen', '''case " $* " in
    *' -Y '*) printf 'ssh-Y\\n' >> "$C7_TRACE" ;;
esac
if [ "$C7_NO_SSHSIG" = 1 ] && [ "${1-}" = -Y ]; then
    printf 'unsupported -Y\\n' >&2; exit 1
fi
if [ "${1-}" = -Y ] && [ "${2-}" = verify ]; then
    /usr/bin/ssh-keygen "$@"
    printf 'signature-verified\\n' >> "$C7_TRACE"
else
    exec /usr/bin/ssh-keygen "$@"
fi
''')
shim(probes, 'ssh', 'printf "version-probe\\n" >> "$C7_TRACE"\nexit 99\n')
shim(probes, 'mv', '''for arg do
    if [ "${arg#-}" = "$arg" ] && [ "$arg" != "$C7_ACTIVE" ]; then src=$arg; fi
    dst=$arg
done
if [ "${dst-}" = "$C7_ACTIVE" ]; then
    [ -f "${src-}" ] && [ "$src" != "$dst" ] &&
    [ "$(/usr/bin/shasum -a 256 "$dst" | cut -d ' ' -f1)" = "$C7_PREVIOUS" ] &&
    [ "$(/usr/bin/stat -f %d "$src")" = "$(/usr/bin/stat -f %d "$dst")" ] || exit 96
    printf 'atomic-rename\\n' >> "$C7_TRACE"
fi
exec /bin/mv "$@"
''')
# Only enable the rename probe for the upgrade; normal install may use mv too.
install_env = dict(env, PATH=f'{probes}:{env["PATH"]}', C7_TRACE=str(trace),
                   C7_ACTIVE='', C7_NO_SSHSIG='0', C7_DENY_EXTRACT='0')
arc_home, db = work / 'arclet-home', work / 'scratch-db'
arc_home.mkdir()
db.mkdir()
(arc_home / 'config').write_text('keep config\n')
(arc_home / 'data').mkdir()
(arc_home / 'data/state').write_text('keep Arclet data\n')
(db / 'sentinel').write_text('keep DB\n')
install_env.update(ARCLET_HOME=str(arc_home), ARCLET_DSN=f'postgres://arclet@/c7?host={db}&port=1')

def snapshot(directory):
    result = {}
    for p in [directory, *directory.rglob('*')]:
        st = p.lstat()
        result[str(p.relative_to(directory))] = (st.st_mode, st.st_ino, st.st_mtime_ns,
            sha(p.read_bytes()) if stat.S_ISREG(st.st_mode) else os.readlink(p) if p.is_symlink() else None)
    return result

retained = (snapshot(home), snapshot(arc_home), snapshot(db))

def installer(out, ver, prefix, *, reject=False, no_sshsig=False, rename_from=None, uninstall=False):
    trace.write_bytes(b'')
    # Owner repair: baseline per installer call so release() builds between installs are not attributed to the installer.
    retained = (snapshot(home), snapshot(arc_home), snapshot(db))
    e = dict(install_env, C7_DENY_EXTRACT=str(int(reject)), C7_NO_SSHSIG=str(int(no_sshsig)))
    if rename_from is not None:
        e.update(C7_ACTIVE=str(prefix / 'bin/arclet'), C7_PREVIOUS=sha(rename_from))
    argv = (['--uninstall', '--prefix', prefix] if uninstall else
            ['--version', ver, '--prefix', prefix, '--artifacts', out, '--allowed-signers', allowed])
    output = run(['sh', out / 'install.sh', *argv], env=e, cwd=work, ok=not reject)
    events = trace.read_text().splitlines()
    check(not any(s.startswith('forbidden:') or s == 'version-probe' for s in events), 'installer called a service manager, DB tool, sudo or ssh version probe')
    after = (snapshot(home), snapshot(arc_home), snapshot(db))
    changed = sorted(k for b, a in zip(retained, after) for k in set(b) | set(a) if b.get(k) != a.get(k))
    check(retained == after, f'installer changed HOME, ARCLET_HOME or DB sentinel: {changed[:8]}')
    if reject:
        check('extract' not in events, 'refusal attempted extraction')
    if rename_from is not None:
        check(events.count('atomic-rename') == 1, 'upgrade did not rename an independent temporary file over the live binary')
    return output, events

prefix = work / 'prefix with spaces'
(prefix / 'bin').mkdir(parents=True)
(prefix / 'share/arclet').mkdir(parents=True)
(prefix / 'bin/unrelated').write_text('keep unrelated executable\n')
(prefix / 'share/arclet/unrelated').write_text('keep unrelated documentation\n')
clean = snapshot(prefix)
mac = payload(a, version, 'darwin-arm64')

def sign_fixture(out):
    manifest = out / 'SHA256SUMS'
    manifest.write_text(''.join(f'{sha(p.read_bytes())}  {p.name}\n' for p in sorted(out.iterdir())
                                if p.name == 'install.sh' or p.name.endswith('.tar.gz')))
    (out / 'SHA256SUMS.sig').unlink()
    run([ssh_keygen, '-Y', 'sign', '-f', key, '-n', namespace, manifest], env=env)
    verify_signature(out)
    verify_sums(out, version)

# Use a separate authentic bundle per refusal so an earlier guard cannot
# hide a missing archive-member check. No fixture archive is extracted here.
for case in ('tampered-tarball', 'bad-signature', 'missing-signature', 'no-sshsig',
             'traversal', 'absolute', 'symlink', 'hardlink', 'duplicate'):
    bundle = work / case
    shutil.copytree(a, bundle)
    tarpath = archive(bundle, version)
    if case == 'tampered-tarball':
        with tarpath.open('ab') as f:
            f.write(b'C7 trailing byte drift')
    elif case == 'bad-signature':
        (bundle / 'SHA256SUMS.sig').write_text('not an SSHSIG\n')
    elif case == 'missing-signature':
        (bundle / 'SHA256SUMS.sig').unlink()
    elif case != 'no-sshsig':
        bad_name = {'traversal': '../c7-escape', 'absolute': str(work / 'c7-escape'),
                    'symlink': 'LICENSE.md', 'hardlink': 'LICENSE.md', 'duplicate': 'arclet'}[case]
        # Links replace an expected path; an exact-name check alone cannot catch them.
        entries = list(mac.items())
        if case not in ('symlink', 'hardlink'):
            entries.append((bad_name, mac.get(bad_name, b'fixture negative\n')))
        with tarfile.open(tarpath, 'w:gz', format=tarfile.USTAR_FORMAT) as tar:
            for name, data in sorted(entries):
                member = tarfile.TarInfo(name)
                member.mode = 0o755 if name == 'arclet' else 0o644
                member.mtime = epoch
                if name == bad_name and case in ('symlink', 'hardlink'):
                    member.type = tarfile.SYMTYPE if case == 'symlink' else tarfile.LNKTYPE
                    member.linkname = 'arclet'
                    tar.addfile(member)
                else:
                    member.size = len(data)
                    tar.addfile(member, io.BytesIO(data))
        sign_fixture(bundle)
    _, events = installer(bundle, version, prefix, reject=True, no_sshsig=case == 'no-sshsig')
    check(snapshot(prefix) == clean, f'{case}: refusal changed the prefix')
    if case in ('traversal', 'absolute', 'symlink', 'hardlink', 'duplicate'):
        check('signature-verified' in events and 'list' in events and
              events.index('signature-verified') < events.index('list'),
              f'{case}: no authenticated pre-extraction listing was observed')
    elif case == 'tampered-tarball':
        check('signature-verified' in events and 'list' not in events, 'checksum refusal must precede listing')
    else:
        check('signature-verified' not in events and 'list' not in events, f'{case}: accessed archive without signature verification')
    if case == 'no-sshsig':
        check('ssh-Y' in events, 'installer did not probe SSHSIG capability')
    passed(f'O4/A1/m1 {case}: refused before extraction')

# Verify installer bytes *before* executing the shipped installer, as operators must.
verify_signature(a)
verify_sums(a, version)
_, events = installer(a, version, prefix)
check({'signature-verified', 'list', 'extract'} <= set(events) and
      events.index('signature-verified') < events.index('list') < events.index('extract'),
      'positive install did not verify, list, then extract')
binary = prefix / 'bin/arclet'
check(binary.read_bytes() == mac['arclet'], 'installed binary differs from verified artifact')
check(run([binary, 'version'], env=install_env) == expected_version, 'unexpected exact untagged arclet version output')
share = prefix / 'share/arclet'
installed = {sha(p.read_bytes()): p for p in share.rglob('*') if p.is_file()}
for name, data in mac.items():
    if name != 'arclet':
        check(sha(data) in installed, f'missing installed doc or template {name}')
    if name.endswith('.plist'):
        run(['/usr/bin/plutil', '-lint', installed[sha(data)]], env=env)
passed('O4/M2 macOS: verified install, exact version, template lint and no service calls')

before = snapshot(prefix)
for invalid in ('tampered-tarball', 'bad-signature'):
    installer(work / invalid, version, prefix, reject=True)
    check(snapshot(prefix) == before, f'{invalid}: invalid same-version reinstall changed the prefix')
_, events = installer(a, version, prefix)
check('signature-verified' in events and snapshot(prefix) == before,
      'same-version reinstall was not a verified no-op')
passed('O5/M1 install twice: intact inputs no-op, corrupt inputs refused; prefix and data unchanged')

# Reuse only scratch build B. Change an ordinary CLI usage string to force a
# distinct real binary without adding a linker variable or changing BuildInfo.
main = right / 'cmd/arclet/main.go'
main_text = main.read_text()
check('usage: arclet init |' in main_text, 'upgrade discriminator missing in staged source')
main.write_text(main_text.replace('usage: arclet init |', 'usage: arclet init (upgrade fixture) |', 1))
next_out = work / 'upgrade'
next_out.mkdir()
release(right, eb, '--version', upgrade, '--out', next_out, '--sign-key', key)
verify_signature(next_out)
verify_sums(next_out, upgrade)
up = payload(next_out, upgrade, 'darwin-arm64')['arclet']
check(up != mac['arclet'], 'upgrade fixture did not build a different binary')
old_inode = binary.stat().st_ino
installer(next_out, upgrade, prefix, rename_from=mac['arclet'])
check(binary.read_bytes() == up and binary.stat().st_ino != old_inode and
      binary.with_name('arclet.prev').read_bytes() == mac['arclet'], 'upgrade did not replace the binary and retain arclet.prev')
check(run([binary, 'version'], env=install_env) == expected_version, 'unexpected upgraded binary BuildInfo')
passed('O5/M1 upgrade: atomic rename, exact predecessor retained, data untouched')

# Reuse the W1 Colima context and cached PG18 image, not its privileged
# rebuild/systemd harness. No image pull, package setup, network, or host writes.
image = 'postgres@sha256:e754b839f447639b7004895f4d8a4bfcb4e9dbe3a1bc035f27f646562a16fd61'
docker = shutil.which('docker', path=env['PATH'])
reason = 'W1 Docker CLI not available'
if docker:
    colima = [docker, '--context', 'colima']
    # Docker context metadata lives in the operator's default Docker config.
    docker_env = {'PATH': env['PATH'], 'HOME': str(Path.home()), 'LC_ALL': 'C'}
    def probe(argv):
        return subprocess.run(argv, env=docker_env, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=30)
    info = probe(colima + ['info', '--format', '{{.OSType}}/{{.Architecture}}/{{.CgroupVersion}}'])
    reason = 'W1 Colima linux/aarch64 cgroup-v2 context unavailable'
    if info.returncode == 0 and info.stdout.strip() == b'linux/aarch64/2':
        reason = 'W1 pinned PG18 image not cached (C7 does not pull images)'
        if probe(colima + ['image', 'inspect', '--format', '{{.Id}}', image]).returncode == 0:
            linux_bundle = work / 'linux-bundle'
            shutil.copytree(a, linux_bundle)
            shutil.copyfile(allowed, linux_bundle / 'allowed_signers')
            linux_bundle.chmod(0o755)
            for p in linux_bundle.iterdir():
                p.chmod(0o644)
            guest = colima + ['run', '--rm', '--pull=never', '--network=none', '--platform', 'linux/arm64',
                              '--user', '65534:65534', '--mount', f'type=bind,source={linux_bundle},target=/dist,readonly',
                              '--entrypoint', '/bin/sh', image]
            tool = probe(guest + ['-c', 'command -v ssh-keygen'])
            reason = 'W1 cached image cannot run an unprivileged SSHSIG installer without extra setup'
            if tool.returncode == 0:
                guest_script = '''set -eu
cd /dist
[ "$(uname -sm)" = 'Linux aarch64' ]
ssh-keygen -Y verify -f allowed_signers -I arclet-release -n arclet-release -s SHA256SUMS.sig < SHA256SUMS
sha256sum -c SHA256SUMS
D=$(mktemp -d)
export HOME="$D" ARCLET_HOME="$D/data" C7_TRACE="$D/service.trace"
mkdir "$ARCLET_HOME" "$D/shims"
printf keep > "$ARCLET_HOME/sentinel"
for tool in launchctl systemctl; do
    printf '#!/bin/sh\\nprintf called >> "$C7_TRACE"\\nexit 97\\n' > "$D/shims/$tool"
    chmod 755 "$D/shims/$tool"
done
export PATH="$D/shims:$PATH"
sh install.sh --version "$1" --prefix "$D/prefix" --artifacts /dist --allowed-signers /dist/allowed_signers
[ "$("$D/prefix/bin/arclet" version)" = 'arclet (devel) rev unknown clean' ]
[ "$(sha256sum "$D/prefix/bin/arclet" | cut -d ' ' -f1)" = "$2" ]
for unit in arclet.service arclet-backup.service arclet-backup.timer; do
    path="deploy/systemd/$unit"
    tar -xOzf "arclet-$1-linux-arm64.tar.gz" "$path" > "$D/$unit"
    cmp "$D/$unit" "$D/prefix/share/arclet/$path"
done
printf unrelated > "$D/prefix/bin/unrelated"
sh install.sh --uninstall --prefix "$D/prefix"
for unit in arclet.service arclet-backup.service arclet-backup.timer; do
    [ ! -e "$D/prefix/share/arclet/deploy/systemd/$unit" ]
done
[ ! -e "$D/prefix/bin/arclet" ] && [ ! -e "$C7_TRACE" ]
[ "$(cat "$D/prefix/bin/unrelated")" = unrelated ] && [ "$(cat "$ARCLET_HOME/sentinel")" = keep ]
'''
                linux = payload(a, version, 'linux-arm64')['arclet']
                run(guest + ['-c', guest_script, 'c7-linux', version, sha(linux)], env=docker_env)
                passed('O6 Linux arm64: W1 Colima artifact install, version and uninstall without rebuilding')
                reason = ''
if reason:
    print(f'SKIP O6 Linux arm64 install: {reason}', flush=True)

installer(next_out, upgrade, prefix, uninstall=True)
# Directory mtimes change as owned entries come and go. Files and directory
# identities/modes must survive, and there must be no newly installed entries.
after = snapshot(prefix)
check({p: (s[:2] if stat.S_ISDIR(s[0]) else s) for p, s in after.items()} ==
      {p: (s[:2] if stat.S_ISDIR(s[0]) else s) for p, s in clean.items()}, 'uninstall left installed files or removed unrelated files')
passed('O6 uninstall: installed files (including arclet.prev) removed; unrelated prefix files and data retained')

doc = (source / 'docs/install.md').read_text()
check(re.search(r'arclet-release\s+namespaces="arclet-release"\s+ssh-ed25519\s+AAAA', doc) and
      all(text in doc for text in ('SHA256SUMS.sig', 'ssh-keygen -Y verify', 'arclet.prev', 'ARCLET_HOME')),
      'install.md lacks the pinned allowed_signers form or verified install/rollback documentation')
passed('m4 operator documentation: namespaced allowed_signers line and verification/retention instructions')
PY

#!/bin/bash
set -euo pipefail
# From the checkout root, use --manifest for the offline transfer digest.
# Pass the includes below to macbook-gate.py with its default preview wrapper;
# for GREEN, add each of the three example paths as a --include too.
runner=docs/spikes/2026-11-25-c6/run-backup-keep.sh
src=${runner%/*}/backup_keep_test.go.in
dst=cmd/arclet/backup_keep_test.go
includes=("$runner" "$src" docs/plans/backup-retention-design.md docs/plans/backup-retention-design-review.md docs/backup.md)
examples=(deploy/systemd/arclet-backup.service deploy/systemd/arclet-backup.timer deploy/launchd/dev.arclet.backup.plist)
if [[ $# != 1 || $1 != --manifest ]]; then
    if ! [[ $# -ge 1 && $# -le 2 && $1 =~ ^[0-9a-f]{64}$ && ${2:-red} =~ ^(red|green)$ && ( $# == 1 || -n $2 ) ]]; then
        printf 'usage: %s --manifest | <64-hex digest> [red|green]\n' "$runner" >&2
        exit 2
    fi
    if [[ -e .git || -L .git || -e $dst || -L $dst || -z ${ARCLET_TEST_DSN:-} ]]; then
        printf 'setup: require a disposable workspace, unstaged destination and ARCLET_TEST_DSN\n' >&2
        exit 1
    fi
fi
mode=${2:-red}
/usr/bin/python3 - "$1" "$mode" "${examples[@]}" "${includes[@]}" <<'PY'
import hashlib
import sys
from pathlib import Path

expected, mode, service, timer, plist, *includes = sys.argv[1:]
examples = [p for p in (service, timer, plist) if Path(p).exists() or Path(p).is_symlink()]
wrapper = 'docs/spikes/2026-11-19-local-preview/run-fixture.sh'
paths = [str(p) for d in ('cmd', 'internal') for p in Path(d).rglob('*')
         if p.is_file() and '__pycache__' not in p.parts and p.suffix != '.pyc']
paths += [str(p) for p in Path('docs/plans').glob('*.py')]
paths += [str(p) for p in Path('docs/spikes').glob('*/*.sql')]
paths += ['go.mod', 'go.sum', 'scripts/gate.sh', wrapper, *includes, *examples]
base = 96  # owner bump: +internal/engine/memory.go +migrations/0008_memory.sql (D3 GREEN memory-green-owner2.log)
want = base + (len(examples) if expected == '--manifest' else 3 * (mode == 'green'))
bind = {
    'docs/plans/backup-retention-design.md': 'c3d17e9b2cd3f92de801e1aaed95eba2b9b258325f4fe8ac857fc94b8a3ff5df',
    'docs/plans/backup-retention-design-review.md': '973c7196a4a5b8303d75626c5952f591a0e603f6922c3a253e59eed80fed4bcc',
}
if mode == 'red' and (expected != '--manifest' or not examples):
    bind.update({
        'cmd/arclet/backup.go': '35c80b939151ff28ced8edfe253f30d03bcbf923d673c3a75b34eb26874601a7',
        'docs/backup.md': 'aeb70d39dc07584e08be636b6a7c3c22908a02f18da92ac2cb15b0de0e16a507',
    })
rows, observed = [], {}
for key in sorted(paths):
    path = Path('gate.sh' if key == wrapper and expected != '--manifest' else key)
    try:
        digest = hashlib.sha256(path.read_bytes()).hexdigest()
    except OSError:
        digest = 'UNREADABLE'
    rows.append(f'{digest}  {key}\n')
    observed[key] = digest
manifest = ''.join(rows).encode('ascii')
digest = hashlib.sha256(manifest).hexdigest()
print(f'C6-F1 transfer pins={len(paths)} normalized-manifest={digest}', flush=True)
drifts = [key for key, sha in bind.items() if observed.get(key) != sha]
if (drifts or 'UNREADABLE' in observed.values() or len(paths) != want or len(paths) != len(observed)
        or len(examples) != want - base or 'cmd/arclet/backup.go' not in observed
        or expected not in ('--manifest', digest)):
    sys.stdout.write(manifest.decode('ascii'))
    sys.exit(f'C6-F1 transfer pin mismatch (expected {want} files, bound input drift: {drifts})')
PY
if [[ $1 == --manifest ]]; then exit 0; fi

if [[ $mode == green ]]; then
    # M1: MacBook lint + static units, not a claim of native timer firing.
    /usr/bin/plutil -lint "${examples[2]}"
    C6_EXAMPLE_ARGV=$(/usr/bin/python3 - "${examples[@]}" <<'PY'
import json
import plistlib
import re
import shlex
import sys
from pathlib import Path, PurePosixPath
from urllib.parse import parse_qs, urlsplit


def check(ok, label):
    if not ok:
        sys.exit('order9 scheduler examples: ' + label)


def unit(path):
    sections = {}
    section = None
    for raw in Path(path).read_text().splitlines():
        line = raw.strip()
        if not line or line.startswith(('#', ';')):
            continue
        if line.startswith('[') and line.endswith(']'):
            name = line[1:-1]
            check(name not in sections, 'duplicate unit section')
            section = sections[name] = {}
        else:
            key, sep, value = line.partition('=')
            check(section is not None and sep and key not in section, 'invalid or duplicate unit key')
            section[key] = value
    return sections


def path_list(value):
    return bool(value) and all(absolute(part) for part in value.split(':'))


def absolute(value):
    return isinstance(value, str) and value.startswith('/') and '..' not in value.split('/')


service, timer = map(unit, sys.argv[1:3])
check(set(service) == {'Unit', 'Service'} and set(service['Unit']) == {'Description'}, 'service sections or [Unit] keys')
s = service['Service']
check(set(s) == {'Type', 'ExecStart', 'EnvironmentFile', 'Environment'}, 'service keys (no Restart or extra environment)')
check(s['Type'] == 'oneshot', 'service is not oneshot')
check(s['EnvironmentFile'] in ('%h/.config/arclet/backup.env', '%h/.arclet/backup.env'), 'expected a per-user backup.env')
check(all(not re.search(r'(?i)postgres(?:ql)?://|(?:ARCLET_DSN|PGPASSWORD|SECRET|TOKEN)\s*=', value)
          for section in service.values() for value in section.values()), 'inline connection or secret assignment')
env = shlex.split(s['Environment'])
check(len(env) == 1 and env[0].startswith('PATH=') and path_list(env[0][5:]), 'expected only an explicit client PATH')
linux = shlex.split(s['ExecStart'])
check(linux == ['%h/.local/bin/arclet', 'backup', '--out', '%h/.arclet/backups', '--keep', '7'], 'systemd ExecStart argv')
check(set(timer) == {'Unit', 'Timer', 'Install'} and set(timer['Unit']) == {'Description'}, 'timer sections or [Unit] keys')
trigger = timer['Timer']
check(set(trigger) in ({'OnCalendar', 'Persistent'}, {'OnCalendar', 'Persistent', 'Unit'}), 'timer keys')
check(trigger['OnCalendar'] in ('*-*-* 04:15', '*-*-* 04:15:00') and trigger['Persistent'] == 'true'
      and trigger.get('Unit', 'arclet-backup.service') == 'arclet-backup.service', 'daily 04:15 persistent backup trigger')
check(timer['Install'] == {'WantedBy': 'timers.target'}, 'timer install target')

with open(sys.argv[3], 'rb') as f:
    plist = plistlib.load(f)
check(plist.get('Label') == 'dev.arclet.backup' and 'KeepAlive' not in plist and 'RunAtLoad' not in plist
      and 'Program' not in plist and 'StartInterval' not in plist, 'launchd label, program or trigger overrides')
check(plist.get('StartCalendarInterval') == {'Hour': 4, 'Minute': 15}, 'launchd daily 04:15 trigger')
mac = plist.get('ProgramArguments')
check(isinstance(mac, list) and len(mac) == 6 and mac[1:3] == linux[1:3] and mac[4:] == linux[4:]
      and absolute(mac[0]) and mac[0].endswith('/.local/bin/arclet')
      and absolute(mac[3]) and mac[3].endswith('/.arclet/backups'), 'launchd ProgramArguments argv')
for key in ('StandardOutPath', 'StandardErrorPath'):
    log = plist.get(key)
    check(absolute(log) and PurePosixPath(log) != PurePosixPath(mac[3])
          and PurePosixPath(mac[3]) not in PurePosixPath(log).parents, 'launchd log path inside backup DIR or not absolute')
env = plist.get('EnvironmentVariables', {})
check(set(env) == {'PATH', 'ARCLET_DSN'} and path_list(env['PATH']), 'launchd environment keys or client PATH')
dsn = urlsplit(env['ARCLET_DSN'])
query = parse_qs(dsn.query, strict_parsing=True)
check(dsn.scheme in ('postgres', 'postgresql') and re.fullmatch(r'[A-Za-z0-9_.-]+@', dsn.netloc)
      and re.fullmatch(r'/[A-Za-z0-9_-]+', dsn.path) and not dsn.fragment
      and set(query) <= {'host', 'port', 'sslmode'} and all(len(v) == 1 for v in query.values())
      and absolute(query.get('host', [''])[0]) and query.get('sslmode', ['disable']) == ['disable'],
      'launchd requires a passwordless Unix-socket DSN')
print(json.dumps({'systemd': linux, 'launchd': mac}))
PY
)
    export C6_EXAMPLE_ARGV
    # Normalize Markdown wrapping and markup; assert operator-facing claims.
    docs=$(tr '\n' ' ' < docs/backup.md | tr -d '`*' | tr -s ' ')
    grep -Eiq 'arclet backup --out DIR (\[--keep N\]|--keep N)' <<< "$docs"
    grep -Eiq '(integer.{0,80}(>= ?1|≥ ?1|at least (1|one)|positive|greater than (0|zero))|(positive|nonzero) integer|N *(>=|≥) *1)' <<< "$docs"
    grep -Eiq '((--keep )?7.{0,120}(example|not (a |the )?default)|(example|e\.g\.).{0,120}--keep 7)' <<< "$docs"
    grep -Eiq '(no (prun|retention|default)|does not (scan|prune)|not (a |the )?default|off by default)' <<< "$docs"
    grep -Eiq '(busy.{0,160}(without|omitt?(ed|ing)?|unset).{0,80}--keep|(without|omitt?(ed|ing)?|unset).{0,80}--keep.{0,160}busy|--keep.{0,40}(unset|omitted|absent).{0,160}busy|busy.{0,160}--keep.{0,40}(unset|omitted|absent))' <<< "$docs"
    grep -Eiq '(busy.{0,120}(exit|before pg_dump)|exit.{0,120}busy)' <<< "$docs"
    grep -Eiq 'backup\.env.{0,160}0600|0600.{0,160}backup\.env' <<< "$docs"
    for term in 'systemctl' 'journalctl' 'lingering|linger' 'launchctl bootstrap' 'launchctl bootout' 'login|logged.in'; do
        grep -Eiq "$term" <<< "$docs"
    done
    printf 'order9: plist lint, static unit/argv and docs checks passed; systemd-analyze --user verify deferred (no Linux gate host)\n'
fi

version=${GOTOOLCHAIN:?setup: missing gate toolchain pin}
export GOENV=off GOWORK=off GOFLAGS=-mod=readonly GOPROXY=off GONOPROXY=none GOSUMDB=off GOTOOLCHAIN=local
export PGPASSFILE=/dev/null
if [[ $(go env GOVERSION) != "$version" ]]; then
    export PATH="$(go env GOMODCACHE)/golang.org/toolchain@v0.0.1-$version.$(go env GOHOSTOS)-$(go env GOHOSTARCH)/bin:$PATH"
fi
if [[ $(go env GOVERSION) != "$version" ]]; then
    printf 'setup: pinned toolchain %s not installed or cached\n' "$version" >&2
    exit 1
fi
(set -o noclobber; : > "$dst")
trap 'rm -f "$dst"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cp "$src" "$dst"
cmp -s "$src" "$dst"
shasum -a 256 "$runner" "$dst"
gofmt="$(go env GOROOT)/bin/gofmt"
formatted=$("$gofmt" -l "$dst")
if [[ -n $formatted ]]; then "$gofmt" -d "$dst"; exit 1; fi
go test -count=1 -v -timeout 240s -run '^TestBackupKeep$' ./cmd/arclet/ -args "$mode"

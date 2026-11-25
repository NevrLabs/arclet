#!/bin/bash
# From the checkout, use --manifest. Copy only those path rows (checking each
# SHA-256) into a temporary root. Run the checkout's unmodified macbook-gate.py
# from that root with --runner <this relative path> --out <absolute receipt>,
# each other row outside cmd/, internal/, go.mod and go.sum as an --include,
# then -- <digest> [red|green]. The launcher's root gate.sh is the runner slot.
# Do not run the launcher from the actual checkout: it transfers whole trees.
set -euo pipefail
export PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
export LC_ALL=C
exec python3 - "$0" "$@" <<'PY'
import hashlib
import os
from pathlib import Path
import re
import subprocess
import sys

spike = 'docs/spikes/2026-11-25-c7'
runner = f'{spike}/run-release.sh'
driver = f'{spike}/release_test.sh'
products = ('scripts/release.sh', 'scripts/install.sh')
bound = {
    'docs/plans/release-design.md': '5c62cfbe00f708d3b70c22de367bcdced57a6164cd11167a7874e9bc55bdb26a',
    'docs/plans/release-design-review.md': 'eaaa7ea33fde1e0917790654eadae017db81c1f3770630755bba6341c9844010',
}
preimage = '76770605c1466bbbccde0e2bd8a2cca2dae00d9d3f57f9498401496051bfdc52'
review_prefix = '47d62856feace23898cd6ad44ba04bade2d18134465228a3cbdca893660e234d'

def stop(message):
    sys.exit(f'C7 setup: {message}')

def sha(data):
    return hashlib.sha256(data).hexdigest()

def build_input(path):
    # No tests, deleted inputs, unrelated commands, repo metadata, or doc globs.
    go_file = path.endswith('.go') and not path.endswith('_test.go')
    return ((go_file and (path.startswith('internal/') or Path(path).parent == Path('cmd/arclet')))
            or re.fullmatch(r'internal/engine/migrations/(?:0[^/]*|catalog)\.sql', path))

script, *args = sys.argv[1:]
transport = Path(script).name == 'gate.sh'
if transport:
    # macbook-gate.py prepends the isolated workspace path to --runner argv.
    if not args or Path(args.pop(0)).resolve() != Path.cwd():
        stop('unexpected MacBook workspace')
manifest = args == ['--manifest'] and not transport
if not manifest and (not 1 <= len(args) <= 2 or not re.fullmatch(r'[a-f0-9]{64}', args[0])
                     or (len(args) == 2 and args[1] not in ('red', 'green'))):
    stop('usage: run-release.sh --manifest | <64-hex digest> [red|green]')

present = [p for p in products if os.path.lexists(p)]
if present not in ([], list(products)):
    stop('release and install scripts must both be absent or both present')
mode = ('green' if present else 'red') if manifest else (args[1] if len(args) == 2 else 'red')
if (mode == 'green') != bool(present):
    stop(f'{mode} does not match staged release/install script inventory')
if mode == 'red':
    bound['docs/install.md'] = preimage
for path, digest in bound.items():
    data = Path(path).read_bytes()
    if sha(data) != digest:
        stop(f'bound SHA-256 mismatch: {path}')
    if path.endswith('-review.md'):
        prefix, _, trailer = data.rpartition(b'\nREPORT ')
        want = f'{path} sha256 {review_prefix} VERDICT GO-with-amendments'.encode()
        if sha(prefix + b'\n') != review_prefix or trailer.rstrip(b'\n') != want:
            stop('review trailer mismatch')

if manifest:
    raw = subprocess.check_output(['git', 'ls-files', '-z', '-c', '-o', '--exclude-standard', '--',
                                   'cmd/arclet', 'internal'])
    candidates = map(os.fsdecode, raw.rstrip(b'\0').split(b'\0'))
else:
    # The launcher is run from an exact-list scratch tree, not the checkout.
    candidates = (str(p) for root in ('cmd/arclet', 'internal') for p in Path(root).rglob('*'))
inputs = {p for p in candidates if build_input(p) and os.path.lexists(p)}
if not {'cmd/arclet/main.go', 'cmd/arclet/version.go', 'internal/engine/migrations/catalog.sql'} <= inputs:
    stop('build input inventory is incomplete')
paths = sorted(inputs | {
    runner, driver, 'LICENSE.md', 'README.md', 'docs/install.md', 'docs/backup.md', 'go.mod', 'go.sum',
    *bound, *present,
    'deploy/launchd/dev.arclet.backup.plist', 'deploy/launchd/dev.arclet.gateway.plist',
    'deploy/systemd/arclet-backup.service', 'deploy/systemd/arclet-backup.timer', 'deploy/systemd/arclet.service',
})
rows = []
for path in paths:
    if not re.fullmatch(r'[A-Za-z0-9_./-]+', path):
        stop('unexpected inventory path')
    file = Path(script if transport and path == runner else path)
    if file.is_symlink() or not file.is_file():
        stop(f'not a regular input: {path}')
    rows.append(f'{sha(file.read_bytes())}  {path}\n')
body = ''.join(rows)
digest = sha(body.encode())
print(f'C7 manifest pins={len(rows)} sha256={digest}', flush=True)
print(body, end='', flush=True)
if manifest:
    sys.exit(0)
if args[0] != digest:
    stop(f'manifest mismatch: expected {args[0]}')
if subprocess.check_output(['uname', '-sm'], text=True).strip() != 'Darwin arm64':
    stop('the release gate must run on the Apple Silicon MacBook')
os.execv('/bin/bash', ['/bin/bash', driver, mode, *paths])
PY

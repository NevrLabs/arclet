#!/usr/bin/env python3
"""Run an Arclet gate on the MacBook under the shared verification lock.

Run from a checkout root (any worktree). Ships cmd/, internal/, go.mod, go.sum,
docs/plans/*.py, SQL fixtures, the shared gate if present, and any --include
paths into a fresh private MacBook workspace,
runs the runner script there under ~/.cache/hermes-verification.lock, and copies
the receipt back to --out after checking its hash and scanning for credentials.

  scripts/macbook-gate.py --out docs/spikes/<dir>/fixture-x.log
  scripts/macbook-gate.py --red --out .../x-red.log          # skip go vet/test lines
  scripts/macbook-gate.py --runner my.sh --out r.log -- ARG   # extra runner args
  scripts/macbook-gate.py --fetch /Users/rpw/work/arclet-gate.XXXX --out r.log

The runner receives the workspace path as $1, then any extra args. Never
overwrites --out. A local timeout leaves the remote job running: rerun with
--fetch WORKSPACE once it finishes instead of launching a duplicate.
"""
import argparse
import hashlib
import io
import re
import shlex
import subprocess
import sys
import tarfile
from pathlib import Path

SSH = ['ssh', '-J', 'talos', '-o', 'BatchMode=yes', '-o', 'StrictHostKeyChecking=yes',
       '-o', 'ConnectTimeout=10', 'macbook']
LOCK = ('import fcntl, os, subprocess, sys; '
        'l = open(os.path.expanduser("~/.cache/hermes-verification.lock"), "a"); '
        'fcntl.flock(l, fcntl.LOCK_EX); sys.exit(subprocess.call(sys.argv[1:]))')
SECRET = re.compile(rb'gh[pousr]_[A-Za-z0-9]{25,}|sk-[A-Za-z0-9_-]{24,}|'
                    rb'(?:postgres(?:ql)?|https?)://[^\s:/@]+:[^\s@]+@|-----BEGIN [A-Z ]*PRIVATE KEY')
WORKSPACE = re.compile(r'/Users/rpw/work/arclet-gate\.[A-Za-z0-9]+')


def remote(cmd, timeout, data=None):
    try:
        return subprocess.run(SSH + [cmd], input=data, capture_output=True, timeout=timeout)
    except subprocess.TimeoutExpired:
        return None


def fetch(ws, out, rc):
    q = remote(f'/usr/bin/shasum -a 256 {ws}/receipt.log; cat {ws}/exit 2>/dev/null', 30)
    if q is None or q.returncode != 0:
        sys.exit(f'cannot read receipt in {ws}')
    m = re.search(rb'^([a-f0-9]{64})  ', q.stdout, re.M)
    status = q.stdout.decode().splitlines()[-1].strip() if rc is None else str(rc)
    body = remote(f'/bin/cat {ws}/receipt.log', 60)
    if not m or body is None or hashlib.sha256(body.stdout).hexdigest() != m[1].decode():
        sys.exit('receipt hash mismatch; not saved')
    if SECRET.search(body.stdout):
        sys.exit('receipt matched a credential pattern; not saved')
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_bytes(body.stdout)
    print(f'workspace {ws}\nexit {status}\nreceipt {out} sha256 {m[1].decode()}')
    print('\n'.join(body.stdout.decode(errors='replace').splitlines()[-15:]))
    return 0 if status == '0' else 1


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--out', required=True)
    ap.add_argument('--runner', default='docs/spikes/2026-11-19-local-preview/run-fixture.sh')
    ap.add_argument('--red', action='store_true', help='drop go vet / go test lines from the runner')
    ap.add_argument('--include', action='append', default=[])
    ap.add_argument('--timeout', type=int, default=1800, help='local wait, including lock queue')
    ap.add_argument('--fetch', help='retrieve the receipt of an existing workspace')
    ap.add_argument('args', nargs='*')
    a = ap.parse_args()
    out = Path(a.out)
    if out.exists():
        sys.exit(f'refusing to overwrite {out}')
    if a.fetch:
        if not WORKSPACE.fullmatch(a.fetch):
            sys.exit('unexpected workspace path')
        return fetch(a.fetch, out, None)

    runner = Path(a.runner).read_text()
    gate_path = Path('scripts/gate.sh')
    gate = gate_path.read_text() if gate_path.exists() else None
    if a.red:
        strip = lambda t: ''.join(l for l in t.splitlines(True) if not l.startswith(('go vet ', 'go test ')))
        runner = strip(runner)
        if gate is not None:
            gate = strip(gate)  # the vet/test lines live in the shared gate script
    head = subprocess.run(['git', 'rev-parse', 'HEAD'], capture_output=True, text=True).stdout.strip() or 'unknown'
    dirty = subprocess.run(['git', 'status', '--porcelain', '--untracked-files=no'], capture_output=True, text=True).stdout.strip()
    fixtures = sorted(map(str, Path('docs/spikes').glob('*/*.sql')))  # smoke fixtures (e.g. Hermes schema)
    paths = ['cmd', 'internal', 'go.mod', 'go.sum', *sorted(map(str, Path('docs/plans').glob('*.py'))), *fixtures,
             *[p for p in a.include if p not in fixtures]]
    skip = lambda t: None if '__pycache__' in t.name or t.name.endswith('.pyc') else t
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode='w:gz') as tar:
        for p in paths:
            tar.add(p, filter=skip)
        if gate is not None:  # shared portable gate, used by the runner and CI
            gdata = gate.encode()
            ginfo = tarfile.TarInfo('scripts/gate.sh')
            ginfo.size, ginfo.mode = len(gdata), 0o700
            tar.addfile(ginfo, io.BytesIO(gdata))
        data = runner.encode()
        info = tarfile.TarInfo('gate.sh')
        info.size, info.mode = len(data), 0o700
        tar.addfile(info, io.BytesIO(data))

    q = remote('umask 077; mkdir -p "$HOME/work"; mktemp -d "$HOME/work/arclet-gate.XXXXXX"', 30)
    ws = q.stdout.decode().strip() if q and q.returncode == 0 else ''
    if not WORKSPACE.fullmatch(ws):
        sys.exit('could not create a MacBook workspace (check the talos jump and macbook host key)')
    print(f'workspace {ws}', flush=True)
    q = remote(f'umask 077; /usr/bin/tar -xzf - -C {ws}', 120, buf.getvalue())
    if q is None or q.returncode != 0:
        sys.exit('transfer failed')
    argv = ' '.join(shlex.quote(x) for x in a.args)
    origin = f'checkout {head}' + (' (with uncommitted changes)' if dirty else '')
    cmd = (f'cd {ws} && echo {shlex.quote(origin)} > {ws}/receipt.log && '
           f'/usr/bin/python3 -c {shlex.quote(LOCK)} /bin/bash {ws}/gate.sh {ws} {argv} '
           f'>> {ws}/receipt.log 2>&1; rc=$?; echo "exit=$rc" >> {ws}/receipt.log; echo $rc > {ws}/exit; exit $rc')
    q = remote(cmd, a.timeout)
    if q is None:
        sys.exit(f'local wait expired; the job may still be running. Later: '
                 f'scripts/macbook-gate.py --fetch {ws} --out {out}')
    return fetch(ws, out, q.returncode)


if __name__ == '__main__':
    sys.exit(main())

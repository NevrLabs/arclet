#!/usr/bin/env python3
"""C9 coverage on the adopted Linux binary; run only via run-c9-crash.sh."""
from contextlib import closing, contextmanager
import ctypes
from hashlib import sha256
import json
import os
from pathlib import Path
import re
from runpy import run_path
import select
import signal
import struct
import subprocess
import sys
from tempfile import TemporaryFile
from threading import Thread

# Reuse the donor's actual CONTROL turn, including ACP, committed read and outbox checks.
donor = run_path(str(Path(__file__).resolve().parents[1] / '2026-11-25-c9/run_tests_smoke.py'))
Check, require, until, wire = (donor[k] for k in ('Check', 'require', 'until', 'wire'))
RUN, FINAL = donor['RUN'], donor['FINAL']
INTERRUPTED = {'interrupted': True, 'note': 'may have partially run'}

GUEST = r'''import errno
import json
import os
from pathlib import Path
import signal
import subprocess
import sys

case = sys.argv[1]
if case == 'hold':
    chain = sys.argv[2:]
    if chain == ['--grandchild']:
        signals = {signal.SIGUSR1}
        signal.pthread_sigmask(signal.SIG_BLOCK, signals)
        tmp = Path('/tmp/c9-pid.tmp')
        tmp.write_text(str(os.getpid()) + '\n')
        tmp.rename('/tmp/c9-pid')
        print('C9_GRANDCHILD_STARTED', flush=True)
        signal.sigwait(signals)
        sys.exit(0)
    child = chain == ['--child']
    sys.exit(subprocess.call([sys.executable, '-IB', __file__, case, '--grandchild' if child else '--child'],
                             start_new_session=child))

if case == 'storage':
    def write(path):
        try:
            with open(path, 'wb') as f:
                f.write(b'c9')
        except OSError as exc:
            return errno.errorcode[exc.errno]
        return 'ok'

    results = {p: write(p) for p in ('/x', '/dev/x', '/dev/shm/x', '/tmp/x', '/dev/null')}
    fs = os.statvfs('/tmp')
    results['tmp_bytes'] = fs.f_frsize * fs.f_blocks
    results['tmp_readback'] = Path('/tmp/x').read_bytes() == b'c9' if results['/tmp/x'] == 'ok' else False
    try:
        with open('/dev/urandom', 'rb', buffering=0) as f:
            results['urandom'] = len(f.read(16)) == 16
    except OSError as exc:
        results['urandom'] = errno.errorcode[exc.errno]
    print(json.dumps(results), flush=True)
elif case == 'exit137':
    print('C9_NORMAL_137', flush=True)
    sys.exit(137)
elif case == 'sigkill':
    print('C9_SIGNAL_9', flush=True)
    os.kill(os.getpid(), signal.SIGKILL)
    sys.exit(99)
elif case == 'second':
    print('C9_SECOND_STARTED', flush=True)
else:
    sys.exit(98)
'''


class ProductGap(Check):
    """An observed behavior violation, not a fixture setup/transport error."""


def expect(ok, message):
    if not ok:
        raise ProductGap(message)


class Provider(donor['Provider']):
    def do_POST(self):
        server = self.server
        try:
            size = int(self.headers['Content-Length'])
            require(self.path == '/c9/chat/completions' and self.headers.get('Authorization') is None
                    and 0 < size <= 256 * 1024, 'provider request path/auth/size')
            req = json.loads(self.rfile.read(size))
            require(req['model'] == donor['MODEL'] and req['stream'] is True, 'provider model/stream')
            if callable(server.batches):
                batch = server.batches(req)
            else:
                step = len(server.requests)
                require(step < len(server.batches), 'unexpected extra model request')
                batch = server.batches[step]
            delta = {'tool_calls': [dict(call, index=i) for i, call in enumerate(batch)]} if batch else {'content': FINAL}
            reason = 'tool_calls' if batch else 'stop'
            server.requests.append(req)
            self.sse({'choices': [{'index': 0, 'delta': delta}]},
                     {'choices': [{'index': 0, 'delta': {}, 'finish_reason': reason}]})
        except Exception as exc:
            server.error = str(exc) if isinstance(exc, Check) else type(exc).__name__
            self.send_error(500, 'fixture provider failed')


@contextmanager
def recorder(batches):
    with donor['Recorder'](('127.0.0.1', 0), Provider) as server:
        server.batches, server.requests, server.connections, server.error = batches, [], 0, None
        worker = Thread(target=server.serve_forever, daemon=True)
        worker.start()
        try:
            yield server
        finally:
            server.shutdown()
            worker.join()


class Fixture(donor['Fixture']):
    session = 'c9-coverage'
    request = 'original'

    def stage(self, port):
        (self.workspace / 'fixture.py').write_text(GUEST)
        self.config.write_text(json.dumps({'cgroup_parent': str(self.parent), 'templates': {
            name: {'argv': ['/usr/bin/python3', '-IB', '/workspace/fixture.py', name]}
            for name in ('hold', 'storage', 'exit137', 'sigkill', 'second')
        }}))
        self.env['ARCLET_RUN_TESTS'] = str(self.config)
        self.env['ARCLET_ENDPOINT'] = f'http://127.0.0.1:{port}/c9/chat/completions'

    def submit(self, request='original', prompt=None, *, session=None):
        with closing(donor['preview']['UnixHTTP'](self.sock)) as conn:
            conn.request('POST', f'/session/{session or self.session}',
                         json.dumps({'request': request, 'prompt': prompt or self.prompt}),
                         {'Content-Type': 'application/json'})
            with conn.getresponse() as response:
                require(response.status == 202, f'turn admission: HTTP {response.status}, expected 202')
                receipt = json.loads(response.read(4096))
                require(receipt.get('request') == request and receipt.get('state') == 'accepted', 'wrong admission receipt')

    def root(self, snap, request='original', *, session=None):
        ids = [t for s, r, t in snap['admissions'] if (s, r) == (session or self.session, request)]
        require(len(ids) == 1, f'{request}: expected one committed admission')
        return next(t for t in snap['tasks'] if t['id'] == ids[0])

    def children(self, snap, call=None, *, session=None, request='original'):
        root = self.root(snap, request, session=session)['id']
        digest = sha256(call.encode()).hexdigest() if call else None
        return [t for t in snap['tasks'] if t['parent'] == root and t['kind'] == 'tool'
                and t['input'].get('tool') == 'run_tests' and (not call or t['input'].get('call_digest') == digest)]

    def wait_done(self, server, seconds=15, request='original'):
        def probe():
            require(not server.error, f'provider setup/transport: {server.error}')
            snap = self.observe(f'{request}: terminal readback')
            root = self.root(snap, request)
            if root['state'] in ('done', 'faulted'):
                require(root['state'] == 'done' and root['result'] == {'text': FINAL}, f'{request}: wrong terminal turn')
                return snap
            return None
        return until(seconds, probe, f'{request}: committed turn did not settle within {seconds}s')

    def paired(self, snap, req, call):
        children = self.children(snap, call)
        require(len(children) == 1 and children[0]['state'] == 'done', 'expected exactly one committed tool child for call')
        replies = [m for m in req['messages'] if m['role'] == 'tool' and m.get('tool_call_id') == call]
        require(len(replies) == 1 and json.loads(replies[0]['content']) == children[0]['result'],
                'provider reply did not match the committed child')
        return children[0]


@contextmanager
def gateway(f):
    with TemporaryFile(dir=f.home) as log, subprocess.Popen([f.binary, 'serve'], env=f.env, cwd=f.workspace,
            stdin=subprocess.DEVNULL, stdout=log, stderr=log) as child:
        def status():
            require(child.poll() is None, f'gateway exited before /status: exit={child.returncode}')
            try:
                donor['http'](f.sock, '/status')
                return True
            except (FileNotFoundError, ConnectionRefusedError):
                return False

        try:
            until(10, status, 'gateway did not reach /status')
            yield child
            require(child.poll() in (None, -signal.SIGKILL), 'unexpected gateway exit')
        finally:
            if child.poll() is None:
                child.terminate()
                try:
                    require(child.wait(timeout=12) == 0, 'gateway did not shut down cleanly')
                except subprocess.TimeoutExpired:
                    child.kill()
                    child.wait(timeout=5)
                    raise Check('gateway shutdown timed out') from None


@contextmanager
def job_creations(parent):
    """Kernel event log, not polling: detect even short-lived second job leaves."""
    libc = ctypes.CDLL(None, use_errno=True)
    fd = libc.inotify_init1(os.O_NONBLOCK | os.O_CLOEXEC)
    require(fd >= 0, 'inotify initialization failed')
    try:
        require(libc.inotify_add_watch(fd, os.fsencode(parent), ctypes.c_uint32(0x100)) >= 0,
                'inotify could not watch the disposable cgroup parent')  # IN_CREATE
        names = []

        def read():
            event = struct.Struct('iIII')
            while True:
                try:
                    data = os.read(fd, 65536)
                except BlockingIOError:
                    return names.copy()
                i = 0
                while i < len(data):
                    _, mask, _, size = event.unpack_from(data, i)
                    i += event.size
                    require(not mask & 0x4000, 'inotify event queue overflowed')  # IN_Q_OVERFLOW
                    name = os.fsdecode(data[i:i + size].split(b'\0', 1)[0])
                    i += size
                    if mask & 0x100 and name.startswith('arclet-c9-') and not name.startswith('arclet-c9-probe-'):
                        names.append(name)
        yield read
    finally:
        os.close(fd)


def call(name, tag=RUN):
    return wire('run_tests', tag, {'name': name})


def offered(req):
    return [t['function']['name'] for t in req.get('tools', [])].count('run_tests') == 1


def no_leaves(f):
    return not any(p.is_dir() for p in f.parent.iterdir())


def hold_barrier(f, server, creations):
    # Independent kernel membership, namespace PID marker and process start time.
    job = until(15, lambda: donor['live_job'](f.parent), 'no live job with a marked grandchild')
    # Independent PostgreSQL connection: the correlated child is running and its intent committed.
    live = f.observe('hold barrier: committed intent')
    rows = f.children(live, RUN)
    require(len(rows) == 1 and rows[0]['state'] == 'running' and rows[0]['result'] is None
            and rows[0]['input'].get('args') == {'name': 'hold'}, 'no paired running child with unsettled result')
    child = rows[0]
    f.run_intent(child, live)
    plan = json.loads(f.sql(f"SELECT args FROM arclet_core.intent WHERE task_id={int(child['id'])}", 'hold intent plan'))
    st = job.leaf.stat()
    require((plan['cgroup_parent'], plan['leaf'], plan['device'], plan['inode']) ==
            (str(f.parent), job.leaf.name, st.st_dev, st.st_ino), 'committed intent does not name the observed leaf')
    require(len(server.requests) == 1 and offered(server.requests[0]), 'held test was not offered at first dispatch')
    require(creations() == [job.leaf.name], 'expected exactly one job leaf at hold barrier')
    return job, child


def crash_after_intent(f):
    with recorder([[call('hold')], [], []]) as server, job_creations(f.parent) as creations:
        f.stage(server.server_port)
        with gateway(f) as original:
            f.doctor()
            require(no_leaves(f), 'job parent was not empty before crash arm admission')
            f.submit()
            job, child = hold_barrier(f, server, creations)
            with closing_fd(os.pidfd_open(job.grandchild)) as marker_pidfd:
                require(job.grandchild_alive() and not select.select([marker_pidfd], [], [], 0)[0]
                        and donor['populated'](job.leaf), 'marked grandchild no longer live at SIGKILL barrier')
                marker = Path('/proc') / str(job.grandchild) / 'root/tmp/c9-pid'
                require(marker.read_text().splitlines() == [str(donor['ns_pid'](job.grandchild))],
                        'expected exactly one grandchild start marker at the crash barrier')
                # Kill only this fixture's gateway, never its cgroup or the child.
                original.kill()
                require(original.wait(timeout=5) == -signal.SIGKILL, 'did not reap the SIGKILLed gateway')
            require(job.leaf.stat().st_ino == job.inode, 'original leaf not present before restart')
            before_restart = int(donor['populated'](job.leaf))
            rows = f.children(f.observe('after SIGKILL, before restart'), RUN)
            require(len(rows) == 1 and rows[0]['id'] == child['id'] and rows[0]['result'] is None,
                    'child already settled or changed before restart')
            print(f'EVIDENCE: crash-after-intent: one committed intent and live marker before SIGKILL; '
                  f'original leaf still present, populated={before_restart}, before restart', flush=True)
        with gateway(f):
            # Registration recovery runs before /status. Parent-death signaling alone cannot unlink a leaf.
            expect(not donor['populated'](job.leaf), 'recovery left the original leaf populated at /status')
            snap = f.wait_done(server, seconds=50)  # Shipping lease TTL is 30s; don't mutate expiry.
            require(len(server.requests) == 2, 'missing or extra provider request during crash recovery')
            recovered = f.paired(snap, server.requests[1], RUN)
            expect(recovered['id'] == child['id'] and recovered['result'] == INTERRUPTED
                   and len(f.children(snap)) == 1, 'original child did not settle exactly once as interrupted')
            f.run_intent(recovered, snap)
            f.submit('next', 'Check the run_tests offer after crash recovery.')
            after = f.wait_done(server, request='next')
            require(len(server.requests) == 3 and server.requests[2]['messages'][-1] ==
                    {'role': 'user', 'content': 'Check the run_tests offer after crash recovery.'}, 'missing next-turn model request')
            expect(offered(server.requests[2]), 'run_tests not offered on the next turn')
            expect(f.children(after) == [recovered], 'durable interrupted child changed after the next turn')
            # The original marked process can start only once per launch. Monitor job-leaf creation
            # through both turns, so a replay cannot hide by deleting a second leaf between snapshots.
            expect(creations() == [job.leaf.name], 'another job leaf was created after the original start marker')
            expect(no_leaves(f), 'job parent not empty after recovery and next turn')
            print('EVIDENCE: crash-after-intent: one observed grandchild start marker, one job leaf, '
                  'one durable interrupted result; tool reoffered', flush=True)


@contextmanager
def closing_fd(fd):
    try:
        yield fd
    finally:
        os.close(fd)


def run_once(f, name):
    with recorder([[call(name)], []]) as server, job_creations(f.parent) as creations:
        f.stage(server.server_port)
        with gateway(f):
            f.doctor()
            f.submit()
            snap = f.wait_done(server)
            require(len(server.requests) == 2 and offered(server.requests[0]), 'expected an offered run and paired follow-up')
            child = f.paired(snap, server.requests[1], RUN)
            f.run_intent(child, snap)
            require(len(creations()) == 1 and no_leaves(f), 'expected a single job leaf followed by cleanup')
            return child['result']


def m1_storage_bound(f):
    reply = run_once(f, 'storage')
    require(donor['exited'](reply, 0), 'guest storage workload did not complete normally')
    seen = json.loads(reply['output'])
    expect(all(seen[p] in ('EROFS', 'EACCES') for p in ('/x', '/dev/x', '/dev/shm/x'))
           and seen['/tmp/x'] == 'ok' and seen['tmp_readback'] is True and seen['tmp_bytes'] == 268435456
           and seen['/dev/null'] == 'ok' and seen['urandom'] is True, 'M1 guest storage or device check failed')
    print('EVIDENCE: m1-storage-bound: three writes denied, /tmp readback OK at 268435456 bytes; devices usable', flush=True)


def signal_vs_exit(make):
    normal = run_once(make('normal-137'), 'exit137')
    killed = run_once(make('signal-9'), 'sigkill')
    require(normal.get('output', '').splitlines() == ['C9_NORMAL_137']
            and killed.get('output', '').splitlines() == ['C9_SIGNAL_9'], 'missing exit/signal workload markers')
    expect(donor['exited'](normal, 137) and 'signal' not in normal, 'normal exit 137 not reported exactly')
    expect(killed.get('status') == 'signal' and killed.get('signal') == signal.SIGKILL
           and killed.get('exit_code') is None and killed.get('truncated') is False
           and type(killed.get('duration_ms')) is int and killed['duration_ms'] >= 0,
           'SIGKILL was not reported as signal 9 with no invented exit code')


def busy(f):
    second = 'c9-second'
    b = {'session': 'c9-busy-b', 'request': 'busy-b'}
    prompt_a = 'Run the C9 busy-hold template.'
    prompt_b = 'Run the C9 busy-contender template.'
    scripts = {prompt_a: [call('hold')], prompt_b: [call('second', second)]}
    requests = {prompt: [] for prompt in scripts}

    def held(snap):
        root = f.root(snap)
        rows = f.children(snap, RUN)
        return (root['state'] == 'waiting' and len(rows) == 1 and rows[0]['id'] == child['id']
                and rows[0]['state'] == 'running' and rows[0]['result'] is None
                and job.grandchild_alive() and donor['populated'](job.leaf))

    def reply(req):
        user = req['messages'][0]
        prompt = user.get('content')
        require(user['role'] == 'user' and prompt in scripts, 'busy: unknown session prompt')
        seen = requests[prompt]
        require(len(seen) < 2, 'busy: unexpected extra request for session')
        if prompt == prompt_b and not seen:
            snap = f.observe('busy: overlap before B receives its tool call')
            root_b = f.root(snap, **b)
            require(held(snap) and root_b['state'] == 'running', 'busy: sessions did not overlap at B model dispatch')
            print(f'EVIDENCE: busy: A {f.session}/original child={child["id"]} running, leaf populated; '
                  f'B {b["session"]}/{b["request"]} turn={root_b["id"]} running at first model request '
                  f'(run_tests offered={offered(req)})', flush=True)
        batch = [] if seen else scripts[prompt]
        seen.append(req)
        return batch

    with recorder(reply) as server, job_creations(f.parent) as creations:
        f.stage(server.server_port)
        with gateway(f):
            f.doctor()
            f.submit(prompt=prompt_a)
            job, child = hold_barrier(f, server, creations)

            def contender_done():
                require(not server.error, f'provider setup/transport: {server.error}')
                snap = f.observe('busy: check B terminal result while A holds')
                require(held(snap), 'busy: A stopped holding before B settled')
                return snap if f.root(snap, **b)['state'] in ('done', 'faulted') else None

            with closing_fd(os.pidfd_open(job.grandchild)) as pidfd:
                try:
                    f.submit(prompt=prompt_b, **b)
                    timeout = 'busy: B did not finish before A was released'
                    try:
                        snap = until(15, contender_done, timeout)
                    except Check as exc:
                        if str(exc) != timeout:
                            raise
                        raise ProductGap(f'{timeout}; B model requests={len(requests[prompt_b])}, '
                                         f'job leaves created={len(creations())}') from None
                    root_b = f.root(snap, **b)
                    rows = f.children(snap, **b)
                    follow = requests[prompt_b][1]['messages'] if len(requests[prompt_b]) == 2 else []
                    second_started = 'C9_SECOND_STARTED' in json.dumps([rows, follow])
                    leaves = creations()
                    error = {'error': 'busy'}
                    child_busy = (len(rows) == 1 and rows[0]['state'] == 'done' and rows[0]['result'] == error
                                  and rows[0]['input'].get('call_digest') == sha256(second.encode()).hexdigest()
                                  and rows[0]['input'].get('args') == {'name': 'second'})
                    follow_busy = (len(follow) == 3
                                   and follow[1] == {'role': 'assistant', 'content': '', 'tool_calls': scripts[prompt_b]}
                                   and follow[2].get('role') == 'tool' and follow[2].get('tool_call_id') == second
                                   and json.loads(follow[2]['content']) == error)
                    print(f'EVIDENCE: busy: before A release, B state={root_b["state"]}, exact busy child={child_busy}, '
                          f'exact busy follow-up={follow_busy}, job leaves created={len(leaves)}, '
                          f'second start marker={second_started}', flush=True)
                    expect(child_busy and follow_busy and root_b['state'] == 'done' and root_b['result'] == {'text': FINAL}
                           and leaves == [job.leaf.name] and not second_started,
                           'busy: B did not complete with an exact busy refusal while A held')
                    require(not select.select([pidfd], [], [], 0)[0], 'busy: A grandchild exited before release')
                finally:
                    if not select.select([pidfd], [], [], 0)[0]:
                        signal.pidfd_send_signal(pidfd, signal.SIGUSR1)

            snap = f.wait_done(server)
            require(len(requests[prompt_a]) == len(requests[prompt_b]) == 2, 'busy: missing or extra model request')
            first = f.paired(snap, requests[prompt_a][1], RUN)
            require(donor['exited'](first['result'], 0) and first['result']['output'].splitlines() == ['C9_GRANDCHILD_STARTED'],
                    'first held workload did not complete after release')
            f.run_intent(first, snap)
            expect(creations() == [job.leaf.name] and no_leaves(f), 'busy: second job leaf created or a leaf left behind')
            print('EVIDENCE: busy: A completed after release; one job leaf ever created, none remain', flush=True)


def run(binary, pg, scratch, parent):
    arms = ('CONTROL', 'crash-after-intent', 'm1-storage-bound', 'signal-vs-exit', 'busy')
    failed = False
    for arm in arms:
        try:
            with donor['delegated'](parent, f'{scratch.name}-{arm}') as cgroup:
                def make(label):
                    return Fixture(binary, pg, scratch, label, '', {'name': donor['NAME']}, cgroup, True)

                if arm == 'CONTROL':
                    f = donor['Fixture'](binary, pg, scratch, 'primary', 'exit', {'name': donor['NAME']}, cgroup, True)
                    donor['allowlisted'](f, 'green')
                elif arm == 'crash-after-intent':
                    crash_after_intent(make(arm))
                elif arm == 'm1-storage-bound':
                    m1_storage_bound(make(arm))
                elif arm == 'signal-vs-exit':
                    signal_vs_exit(make)
                else:
                    busy(make(arm))
        except Exception as exc:
            detail = str(exc) if isinstance(exc, Check) else f'{type(exc).__name__} (raw output withheld)'
            kind = 'PRODUCT' if isinstance(exc, ProductGap) else 'CHECK'
            # If cleanup also failed, retain the oracle classification instead of masking it.
            if isinstance(exc.__context__, ProductGap):
                detail = f'{detail}; also PRODUCT: {exc.__context__}'
            print(f'FAIL: {arm}: {kind}: {detail}', flush=True)
            failed = True
        else:
            print(f'PASS: {arm}', flush=True)
    return int(failed)


if __name__ == '__main__':
    if len(sys.argv) != 6 or sys.argv[1] != 'green':
        sys.exit('usage: c9_crash_smoke.py green ARCLET PG_BIN SCRATCH CGROUP_PARENT')
    signal.signal(signal.SIGTERM, donor['interrupt'])
    sys.exit(run(*(Path(p).resolve(strict=True) for p in sys.argv[2:5]), sys.argv[5]))

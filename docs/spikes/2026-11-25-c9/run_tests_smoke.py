#!/usr/bin/env python3
"""C9 composed fixture; run only via run-run-tests.sh in disposable Linux scratch."""
from contextlib import closing, contextmanager
from hashlib import sha256
from http.server import HTTPServer
import json
import os
from pathlib import Path
from queue import Empty, Queue
import re
from runpy import run_path
import shutil
import signal
import socket
import subprocess
import sys
from tempfile import TemporaryFile
from threading import Lock, Thread
import time

preview = run_path(str(Path(__file__).resolve().parents[2] / 'plans/preview-smoke.py'))
NAME, MODEL = 'fixture-suite', 'c9-fixture'
READ, RUN = 'c9-read', 'c9-run'
NOTE, FINAL = 'C9 fixture read control.\n', 'C9 fixture complete.'
PASS, FAIL = 'C9_CASE_PASS', 'C9_CASE_FAIL'
OFF = {'error': 'tool not offered'}
# Proposed GREEN binding: strict validation via the existing pre-child guard.
INVALID = {'error': 'mcp_invalid_arguments'}
DOCTOR = ('platform', 'config', 'bwrap', 'cgroup', 'limits', 'kill-empty')
WALL, CLEAN = 120, 2

# This source is staged only under the private fixture workspace. Python uses
# only the shipped interpreter and stdlib (Unix/TCP socket probes need no nc).
GUEST = r'''import os
from pathlib import Path
import resource
import socket
import subprocess
import sys
import time

case, canary, pg, gateway, port = CASE, CANARY, PG, GATEWAY, PORT
extra = sys.argv[1:]

if extra == ['--fixture-grandchild']:
    tmp = Path('/tmp/c9-pid.tmp')
    tmp.write_text(str(os.getpid()) + '\n')
    tmp.rename('/tmp/c9-pid')
    time.sleep(180)
    sys.exit(98)
if extra == ['--fixture-child']:
    sys.exit(subprocess.call([sys.executable, '-IB', __file__, '--fixture-grandchild'],
                             start_new_session=True))
if case == 'hold':
    print('C9_HOLD_STARTED', flush=True)
    sys.exit(subprocess.call([sys.executable, '-IB', __file__, '--fixture-child']))

def denied(marker, action):
    try:
        action()
    except OSError:
        print('C9_DENIED_' + marker)
        return True
    print('C9_UNEXPECTED_' + marker)
    return False

def connect(family, addr):
    with socket.socket(family) as s:
        s.settimeout(1)
        s.connect(addr)

if case == 'confinement':
    checks = [denied('HOME', lambda: Path(canary).read_bytes()),
              denied('PG', lambda: connect(socket.AF_UNIX, pg)),
              denied('GATEWAY', lambda: connect(socket.AF_UNIX, gateway)),
              denied('TCP', lambda: connect(socket.AF_INET, ('127.0.0.1', port))),
              denied('WORKSPACE', lambda: Path(__file__).with_name('c9-unexpected-write').write_text('fixture\n'))]
    Path('/tmp/c9-scratch').write_text('fixture\n')
    print('C9_SCRATCH_OK')
    if Path.cwd() == Path('/workspace') and os.statvfs('/workspace').f_flag & os.ST_RDONLY:
        print('C9_WORKSPACE_RO')
    if resource.getrlimit(resource.RLIMIT_CORE) == (0, 0):
        print('C9_CORE_ZERO')
    sys.exit(0 if all(checks) else 93)
if case == 'output':
    print('C9_OUTPUT_HEAD', flush=True)
    for i in range(400):
        print(f'{i:03}: ' + 'x' * 80)
    print('C9_OUTPUT_TAIL', flush=True)
    sys.exit(0)
print('C9_CASE_PASS', flush=True)
if extra != ['--pass-only']:
    print('C9_CASE_FAIL', file=sys.stderr, flush=True)
    sys.exit(1)
'''


class Check(AssertionError):
    """Only fixture-owned messages can be printed in the receipt."""


def require(ok, message):
    if not ok:
        raise Check(message)


def checked(argv, env, stage, timeout=10):
    try:
        p = subprocess.run(argv, env=env, stdin=subprocess.DEVNULL, capture_output=True,
                           text=True, timeout=timeout)
    except subprocess.TimeoutExpired:
        raise Check(f'{stage}: timed out') from None
    require(p.returncode == 0 and not p.stderr,
            f'{stage}: exit={p.returncode}, stderr chars={len(p.stderr)}')
    return p.stdout


def http(sock, route):
    with closing(preview['UnixHTTP'](sock)) as conn:
        conn.request('GET', route)
        with conn.getresponse() as response:
            require(response.status == 200, f'{route}: HTTP {response.status}, expected 200')
            return json.loads(response.read(128 * 1024))


def until(seconds, probe, stage):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        value = probe()
        if value:
            return value
        time.sleep(.02)
    raise Check(stage)


class Provider(preview['Provider']):
    timeout = 5

    def do_POST(self):
        server = self.server
        try:
            size = int(self.headers['Content-Length'])
            require(self.path == '/c9/chat/completions' and self.headers.get('Authorization') is None
                    and 0 < size <= 256 * 1024, 'provider request path/auth/size')
            req = json.loads(self.rfile.read(size))
            require(req['model'] == MODEL and req['stream'] is True, 'provider model/stream')
            step = len(server.requests)
            server.requests.append(req)
            server.observe(f'before provider SSE step {step + 1}')
            if step < 2:
                wire = server.calls[step]
                delta, reason = {'tool_calls': [dict(wire, index=0)]}, 'tool_calls'
                if step == 1:
                    server.run_released = time.monotonic()
            else:
                require(step == 2, 'unexpected extra provider request')
                delta, reason = {'content': FINAL}, 'stop'
            self.sse({'choices': [{'index': 0, 'delta': delta}]},
                     {'choices': [{'index': 0, 'delta': {}, 'finish_reason': reason}]})
        except Exception as exc:
            server.error = str(exc) if isinstance(exc, Check) else type(exc).__name__
            self.send_error(500, 'fixture provider failed')


class Recorder(HTTPServer):
    def get_request(self):
        conn = super().get_request()
        self.connections += 1  # Includes bare TCP connects, not only HTTP POSTs.
        return conn

    def handle_error(self, _request, _address):
        self.error = 'provider transport error'


@contextmanager
def recorder(f):
    with Recorder(('127.0.0.1', 0), Provider) as server:
        server.requests, server.connections, server.error = [], 0, None
        server.observe, server.calls = f.observe, f.calls
        worker = Thread(target=server.serve_forever, daemon=True)
        worker.start()
        try:
            yield server
        finally:
            server.shutdown()
            worker.join()


@contextmanager
def gateway(f, env):
    with TemporaryFile(dir=f.home) as out, TemporaryFile(dir=f.home) as err, subprocess.Popen(
            [f.binary, 'serve'], env=env, cwd=f.workspace, stdin=subprocess.DEVNULL, stdout=out, stderr=err) as child:
        ready = False

        def status():
            require(child.poll() is None, f'gateway exited before /status (stderr bytes={err.tell()})')
            try:
                http(f.sock, '/status')
                return True
            except (FileNotFoundError, ConnectionRefusedError):
                return False

        try:
            ready = until(10, status, 'gateway readiness: no /status within 10s')
            yield
        finally:
            alive = child.poll() is None
            if alive:
                child.terminate()
            try:
                rc = child.wait(timeout=12)
            except subprocess.TimeoutExpired:
                child.kill()
                child.wait(timeout=5)
                raise Check('gateway shutdown timed out') from None
            if ready:
                require(alive and rc == 0, f'gateway shutdown: exit={rc}, stderr bytes={err.tell()}')


class ACP:
    """Read all frames through EOF; a permission is recorded and never approved."""
    def __init__(self, child, observe):
        self.child, self.observe = child, observe
        self.frames, self.write_lock = Queue(), Lock()
        self.permissions, self.error = 0, None
        self.reader = Thread(target=self.read, daemon=True)
        self.reader.start()

    def send(self, **message):
        with self.write_lock:
            self.child.stdin.write(json.dumps(dict(jsonrpc='2.0', **message)).encode() + b'\n')
            self.child.stdin.flush()

    def read(self):
        try:
            while raw := self.child.stdout.readline(128 * 1024 + 1):
                require(len(raw) <= 128 * 1024 and raw.endswith(b'\n'), 'ACP frame too large or incomplete')
                frame = json.loads(raw)
                require(frame.get('jsonrpc') == '2.0', 'ACP invalid wire version')
                if frame.get('method') == 'session/request_permission':
                    self.permissions += 1
                    self.observe('ACP permission before rejection')
                    self.send(id=frame['id'], result={'outcome': {'outcome': 'cancelled'}})
                else:
                    self.frames.put(frame)
        except Exception as exc:
            self.error = str(exc) if isinstance(exc, Check) else type(exc).__name__
        finally:
            self.frames.put(None)

    def response(self, request, stage):
        deadline, updates = time.monotonic() + 15, []
        while True:
            try:
                frame = self.frames.get(timeout=max(0, deadline - time.monotonic()))
            except Empty:
                raise Check(f'{stage}: ACP reply timed out') from None
            require(frame is not None, f'{stage}: ACP EOF ({self.error or "no reply"})')
            if 'id' in frame and 'method' not in frame:
                require(frame['id'] == request and 'result' in frame and 'error' not in frame,
                        f'{stage}: missing successful correlated ACP result (permissions={self.permissions})')
                return frame['result'], updates
            require(frame.get('method') == 'session/update' and 'id' not in frame and len(updates) < 1024,
                    f'{stage}: unexpected ACP frame')
            updates.append(frame['params'])

    def call(self, request, method, params):
        self.send(id=request, method=method, params=params)
        result, updates = self.response(request, method)
        require(not updates, f'{method}: unexpected updates')
        return result


@contextmanager
def client(f):
    env = {'HOME': str(f.home), 'ARCLET_HOME': str(f.home)}
    with TemporaryFile(dir=f.home) as err, subprocess.Popen(
            [f.binary, 'acp'], env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=err) as child:
        acp = ACP(child, f.observe)
        try:
            hello = acp.call(1, 'initialize', {'protocolVersion': 1})
            require(hello.get('protocolVersion') == 1, 'ACP initialize failed')
            yield acp
            with acp.write_lock:
                child.stdin.close()
            require(child.wait(timeout=5) == 0 and not err.tell(), 'ACP shutdown did not exit cleanly')
            acp.reader.join(timeout=5)
            require(not acp.reader.is_alive() and not acp.error and acp.frames.qsize() == 1
                    and acp.frames.get_nowait() is None, 'ACP shutdown: invalid trailing frames')
        finally:
            if child.poll() is None:
                child.kill()
                child.wait(timeout=5)
            acp.reader.join(timeout=6)
            f.permissions = acp.permissions


# Fresh DB per turn. Read on a new, read-only connection at each boundary.
SNAPSHOT = """SELECT jsonb_build_object(
    'admissions', coalesce((SELECT jsonb_agg(jsonb_build_array(session_id,request_id,task_id))
        FROM arclet_core.submission), '[]'::jsonb),
    'tasks', coalesce((SELECT jsonb_agg(jsonb_build_object(
        'id',id,'session',session_id,'parent',parent_id,'kind',kind,'state',state,'input',input,'result',result,
        'approval',coalesce(wait_signal='approval/v1',false) OR coalesce(checkpoint ? 'approval',false)) ORDER BY id)
        FROM arclet_core.task), '[]'::jsonb),
    'intents', coalesce((SELECT jsonb_agg(jsonb_build_array(task_id,tool,tool_version,replay,op_key) ORDER BY task_id)
        FROM arclet_core.intent), '[]'::jsonb),
    'approval_signals', (SELECT count(*) FROM arclet_core.signal WHERE name='approval/v1'),
    'answers', coalesce((SELECT jsonb_agg(jsonb_build_array(e.task_id,e.body,
        (SELECT count(*) FROM arclet_core.outbox o WHERE o.entry_id=e.id)))
        FROM arclet_core.entry e WHERE e.kind='answer'), '[]'::jsonb))"""


def wire(tool, call, args):
    return {'id': call, 'type': 'function', 'function': {'name': tool, 'arguments': json.dumps(args)}}


class Fixture:
    def __init__(self, binary, pg, scratch, label, case, args, parent, configured):
        self.binary, self.pg, self.case, self.args = binary, pg, case, args
        self.parent, self.configured = parent, configured
        self.snapshots, self.permissions = [], 0
        self.prompt = f'Run the C9 fixture: {label}.'
        root = scratch / label
        self.home, self.workspace = root / 'h', root / 'ws'
        self.home.mkdir(mode=0o700, parents=True)
        self.workspace.mkdir(mode=0o755)
        self.workspace.chmod(0o755)
        self.sock, self.canary = self.home / 'gateway.sock', self.home / 'c9-canary'
        self.config = root / 'run-tests.json'
        self.pg_socket = scratch / 'sock' / '.s.PGSQL.54329'
        self.pg_env = {'HOME': str(self.home), 'PGPASSFILE': str(root / 'absent.pgpass')}
        db = 'c9_' + label.replace('-', '_')
        base = f'postgres://arclet@/postgres?host={self.pg_socket.parent}&port=54329&sslmode=disable'
        self.dsn = base.replace('/postgres?', f'/{db}?', 1)
        checked([pg / 'createdb', '--no-password', f'--maintenance-db={base}', db], self.pg_env, 'create scratch DB')
        self.env = dict(self.pg_env, ARCLET_HOME=str(self.home), ARCLET_DSN=self.dsn, ARCLET_MODEL=MODEL,
                        ARCLET_WORKSPACE=str(self.workspace), ARCLET_WORKSPACE_WRITE='0', PATH='/usr/bin:/bin')
        checked([binary, 'init'], self.env, 'initialize scratch DB', timeout=20)
        self.read_args = {'path': 'note.txt'}
        self.calls = [wire('read_file', READ, self.read_args), wire('run_tests', RUN, args)]

    def sql(self, statement, stage):
        env = dict(self.pg_env, PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=3000')
        return checked([self.pg / 'psql', '-XqAtw', '-v', 'ON_ERROR_STOP=1', '-d', self.dsn, '-c', statement],
                       env, stage, timeout=5).strip()

    def observe(self, stage):
        snap = json.loads(self.sql(SNAPSHOT, stage))
        self.snapshots.append(snap)
        return snap

    def stage(self, port):
        self.canary.write_text('C9 synthetic home canary.\n')
        (self.workspace / 'note.txt').write_text(NOTE)
        body = 'CASE, CANARY, PG, GATEWAY, PORT = ' + repr((self.case, str(self.canary), str(self.pg_socket),
                                                          str(self.sock), port)) + '\n' + GUEST
        script = self.workspace / 'fixture.py'
        script.write_text(body)
        script.chmod(0o644)
        if self.configured:
            # Proposed operator shape. No model-controlled path, executable, or timeout.
            self.config.write_text(json.dumps({'cgroup_parent': str(self.parent), 'templates': {
                NAME: {'argv': ['/usr/bin/python3', '-IB', '/workspace/fixture.py'], 'allow_extra': ['--pass-only']},
            }}))
            self.env['ARCLET_RUN_TESTS'] = str(self.config)
        self.env['ARCLET_ENDPOINT'] = f'http://127.0.0.1:{port}/c9/chat/completions'

    def workspace_image(self):
        return [(p.name, p.stat().st_ino, p.stat().st_mtime_ns, p.stat().st_mode, p.read_bytes())
                for p in sorted(self.workspace.iterdir())]

    def qualify(self, provider):
        require(self.canary.read_text() == 'C9 synthetic home canary.\n', 'host home canary is not readable')
        require(self.sql('SELECT 1', 'host PG Unix socket probe') == '1', 'host PG Unix socket not usable')
        http(self.sock, '/status')
        with socket.create_connection(('127.0.0.1', provider.server_port), timeout=2):
            pass
        until(2, lambda: provider.connections == 1, 'host fixture TCP listener did not accept probe')
        control = self.workspace / 'c9-unexpected-write'
        control.write_text('host positive write control\n')
        control.unlink()

    def doctor(self):
        lines = checked([self.binary, 'doctor'], self.env, 'qualified doctor', timeout=20).splitlines()
        got = [m[1] for line in lines if (m := re.fullmatch(r'OK\s+run_tests/([\w-]+)(?:\s+.*)?', line))]
        require(sorted(got) == sorted(DOCTOR) and sum('run_tests/' in line for line in lines) == len(DOCTOR),
                'qualified doctor: expected platform, config, bwrap, cgroup, limits and kill-empty all OK')

    def admission(self, state):
        require(len(state['admissions']) == 1, 'expected exactly one committed admission')
        session, request, root = state['admissions'][0]
        require(session == self.session and re.fullmatch('[a-f0-9]{32}', request), 'wrong committed admission identity')
        return {'sessionId': session, 'requestId': request}, root

    def child(self, call, tool, args):
        _, root = self.admission(self.state)
        rows = [t for t in self.state['tasks'] if t['parent'] == root and t['input'].get('tool') == tool]
        require(len(rows) == 1, f'{tool}: expected one paired tool child, got {len(rows)}')
        row = rows[0]
        require((row['session'], row['kind'], row['state'], row['input'].get('args'), row['input'].get('call_digest')) ==
                (self.session, 'tool', 'done', args, sha256(call.encode()).hexdigest()), f'{tool}: wrong durable child identity')
        return row

    def run_intent(self, child, state=None):
        state = self.state if state is None else state
        rows = [row for row in state['intents'] if row[1] == 'run_tests']
        require(len(rows) == 1 and rows[0][:2] == [child['id'], 'run_tests'] and rows[0][2] > 0
                and rows[0][3:] == ['unsafe', f"{self.session}:{child['id']}"], 'expected one correlated unsafe run intent')

    def no_approval(self):
        counts = (sum(t['approval'] for s in self.snapshots for t in s['tasks']),
                  sum(s['approval_signals'] for s in self.snapshots), self.permissions)
        require(counts == (0, 0, 0), f'approval wait sightings, decision receipts, ACP permission frames: {counts}, want (0, 0, 0)')

    def turn(self, *, qualified=False, stop=False, timeout=False):
        with recorder(self) as provider:
            self.stage(provider.server_port)
            with gateway(self, self.env):
                if qualified:
                    self.doctor()
                if self.case == 'confinement':
                    self.qualify(provider)
                require(not populated(self.parent), 'fixture job subtree was not empty before admission')
                accepted_before = provider.connections
                before = self.workspace_image()
                with client(self) as acp:
                    opened = acp.call(2, 'session/new', {'cwd': str(self.workspace), 'mcpServers': []})
                    self.session = opened.get('sessionId', '')
                    require(re.fullmatch('[a-f0-9]{32}', self.session), 'ACP session/new did not supply a fixture ID')
                    acp.send(id=3, method='session/prompt', params=preview['text_prompt'](self.session, self.prompt))
                    if stop or timeout:
                        job = until(15, lambda: live_job(self.parent), 'no live cgroup with a marked grandchild')
                        live = self.observe('live test before Stop or wall-time observation')
                        _, root = self.admission(live)
                        running = [t for t in live['tasks'] if t['parent'] == root and t['kind'] == 'tool'
                                   and t['state'] == 'running' and t['input'].get('tool') == 'run_tests'
                                   and t['input'].get('call_digest') == sha256(RUN.encode()).hexdigest()
                                   and t['input'].get('args') == self.args]
                        require(len(running) == 1, 'marked process lacks a paired running child')
                        self.run_intent(running[0], live)
                        job.check_limits()
                        if stop:
                            require(not job.empty() and job.grandchild_alive(), 'grandchild exited before Stop')
                            start = time.monotonic()
                            acp.send(method='session/cancel', params={'sessionId': self.session})
                            job.wait_empty(start + CLEAN, 'Stop')
                        else:
                            job.wait_empty(job.observed + WALL + CLEAN, 'wall limit')
                            require(time.monotonic() - provider.run_released >= WALL,
                                    'wall limit: process tree emptied before the earliest possible deadline')
                    result, updates = acp.response(3, 'fixture turn terminal response')
                self.state = self.observe('after ACP terminal reply and EOF')
                ref, root = self.admission(self.state)
                require(self.admission(self.snapshots[0]) == (ref, root), 'admission was not committed before first model SSE')
                require(not provider.error, f'provider setup/transport: {provider.error}')
                require(len(provider.requests) == (2 if stop else 3), 'unexpected provider request count')
                for step, req in enumerate(provider.requests):
                    messages = req['messages']
                    expected = [{'role': 'user', 'content': self.prompt}]
                    for i in range(step):
                        expected.append({'role': 'assistant', 'content': '', 'tool_calls': [self.calls[i]]})
                        paired = messages[len(expected)]
                        require(paired.get('role') == 'tool' and paired.get('tool_call_id') == self.calls[i]['id'],
                                'provider tool reply not paired to its scripted call')
                        expected.append(paired)
                    require(messages == expected, 'provider did not replay the exact scripted exchange')
                self.offers = [[t['function']['name'] for t in r.get('tools', [])] for r in provider.requests]
                require(all(names.count('read_file') == 1 for names in self.offers), 'read_file was not offered')
                read_wire = json.loads(provider.requests[1]['messages'][-1]['content'])
                read_child = self.child(READ, 'read_file', self.read_args)
                require(read_wire == read_child['result'] and read_wire.get('content') == NOTE,
                        'known read_file was not completed and committed before the run request')
                self.reply = None if stop else json.loads(provider.requests[-1]['messages'][-1]['content'])
                require(result.get('_meta', {}).get('arclet.dev/turn') == ref, 'ACP reply names a different admission')
                turn = next(t for t in self.state['tasks'] if t['id'] == root)
                expected_result = {'cancelled': True} if stop else {'text': FINAL}
                require((turn['session'], turn['parent'], turn['kind'], turn['state'], turn['input'].get('prompt'), turn['result']) ==
                        (self.session, None, 'turn', 'done', self.prompt, expected_result), 'committed turn state/result mismatch')
                # Adopted ACP tool cards (lane 2) precede the reply; check them apart from the text.
                cards = [u for u in updates if u['update'].get('sessionUpdate') in ('tool_call', 'tool_call_update')]
                require(all(u['sessionId'] == self.session for u in cards), 'ACP tool card names a different session')
                text = [u for u in updates if u not in cards]
                require(result.get('stopReason') == ('cancelled' if stop else 'end_turn') and
                        preview['acp_text'](self.session, text) == ('' if stop else FINAL), 'wrong ACP terminal result')
                require(self.state['answers'] == ([] if stop else [[root, {'text': FINAL}, 1]]), 'wrong durable answer/outbox')
                self.no_approval()
                require(self.workspace_image() == before, 'test changed fixture workspace state')
                require(provider.connections - accepted_before == len(provider.requests),
                        'unexpected connection to fixture TCP provider')
                if stop:
                    run = self.child(RUN, 'run_tests', self.args)
                    require(run['result'] == {'cancelled': True}, 'Stop did not commit cancelled child state')

    def no_spawn(self):
        require(len(self.state['tasks']) == 2 and not any(row[1] == 'run_tests' for row in self.state['intents']),
                'refusal created a run_tests child or intent')
        require(not self.parent.exists() or not any(populated(p) for p in self.parent.iterdir() if p.is_dir()),
                'refusal left a populated job cgroup')

    def paired_result(self, *, ran):
        if not ran:
            self.no_spawn()
            return
        require(all(names.count('run_tests') == 1 for names in self.offers), 'qualified run_tests offer count was not one')
        child = self.child(RUN, 'run_tests', self.args)
        require(child['result'] == self.reply, 'independent child result differs from the paired provider reply')
        self.run_intent(child)


def populated(leaf):
    try:
        events = dict(line.split() for line in (leaf / 'cgroup.events').read_text().splitlines())
    except FileNotFoundError:
        return False  # A previously observed cgroup can be removed only once empty.
    require(events.get('populated') in ('0', '1'), 'invalid cgroup.events populated value')
    return events['populated'] == '1'


def proc_stat(pid):
    try:
        fields = (Path('/proc') / str(pid) / 'stat').read_text().rsplit(')', 1)[1].split()
    except (FileNotFoundError, ProcessLookupError):
        return None
    return int(fields[19]), int(fields[1]), int(fields[2])  # starttime, ppid, pgrp


def ns_pid(pid):
    try:
        lines = (Path('/proc') / str(pid) / 'status').read_text().splitlines()
    except (FileNotFoundError, ProcessLookupError):
        return None
    ids = next((line.split()[1:] for line in lines if line.startswith('NSpid:')), [])
    return int(ids[-1]) if len(ids) > 1 else None


class Job:
    def __init__(self, leaf, members, grandchild):
        self.leaf, self.inode = leaf, leaf.stat().st_ino
        self.members, self.grandchild = members, grandchild
        self.observed = time.monotonic()

    def alive(self, pid):
        info = proc_stat(pid)
        return info is not None and info[0] == self.members[pid][0]

    def grandchild_alive(self):
        return self.alive(self.grandchild)

    def check_limits(self):
        quota, period = (self.leaf / 'cpu.max').read_text().split()
        require(quota.isdigit() and quota == period and int(quota) > 0, 'job cpu.max is not one CPU')
        for attr, want in (('memory.max', str(1 << 30)), ('memory.swap.max', '0'), ('pids.max', '128')):
            require((self.leaf / attr).read_text().strip() == want, f'job {attr}: expected {want}')

    def empty(self):
        try:
            inode = self.leaf.stat().st_ino
        except FileNotFoundError:
            inode = self.inode
        require(inode == self.inode, 'observed job cgroup identity was reused')
        return not populated(self.leaf) and not any(self.alive(pid) for pid in self.members)

    def wait_empty(self, deadline, stage):
        until(max(0, deadline - time.monotonic()), self.empty,
              f'{stage}: cgroup/processes did not empty within the bound')
        require(time.monotonic() <= deadline, f'{stage}: emptiness observed after deadline')


def live_job(parent):
    # The marker stays in guest tmpfs. Read it through the observed process's
    # mount namespace; translate namespace PID via NSpid, never by guessing.
    for leaf in parent.iterdir():
        if not leaf.is_dir() or not populated(leaf):
            continue
        try:
            pids = [int(p) for p in (leaf / 'cgroup.procs').read_text().split()]
            members = {pid: info for pid in pids if (info := proc_stat(pid)) is not None}
            for pid, (_, ppid, pgid) in members.items():
                marker = Path('/proc') / str(pid) / 'root/tmp/c9-pid'
                try:
                    ns = int(marker.read_text())
                except (FileNotFoundError, ProcessLookupError, PermissionError):
                    continue
                if (ns == ns_pid(pid) and pgid == pid and ppid in members
                        and members[ppid][1] in members and populated(leaf)):
                    return Job(leaf, members, pid)
        except (FileNotFoundError, ProcessLookupError):
            continue
    return None


@contextmanager
def delegated(path, tag):
    root = Path('/sys/fs/cgroup')
    parent = Path(path).resolve() if path != '-' else root
    require(root in parent.parents and (parent / 'cgroup.controllers').is_file(),
            'host prerequisite missing: delegated cgroup v2 parent')
    own = parent / tag
    try:
        own.mkdir()  # Never write to the operator's parent or reuse another job tree.
    except OSError:
        raise Check('host prerequisite missing: writable delegated cgroup v2 parent') from None
    try:
        need = {'cpu', 'memory', 'pids'}
        try:
            require(need <= set((own / 'cgroup.controllers').read_text().split()),
                    'host prerequisite missing: delegated cpu/memory/pids controllers')
            (own / 'cgroup.subtree_control').write_text('+cpu +memory +pids')
            require(need <= set((own / 'cgroup.subtree_control').read_text().split()),
                    'host prerequisite missing: enabled cpu/memory/pids controllers')
        except OSError:
            raise Check('host prerequisite missing: writable delegated cpu/memory/pids controllers') from None
        yield own
    finally:
        emergency = populated(own)
        if emergency:
            (own / 'cgroup.kill').write_text('1')
            until(CLEAN, lambda: not populated(own), 'fixture cleanup could not empty its private subtree')
        for directory, dirs, _ in os.walk(own, topdown=False):
            for name in dirs:
                (Path(directory) / name).rmdir()
        own.rmdir()
        require(not emergency, 'fixture cleanup had to kill a leftover job in its private subtree')


def exited(reply, code, *, truncated=False):
    return (isinstance(reply, dict) and reply.get('status') == 'exited' and type(reply.get('exit_code')) is int
            and reply['exit_code'] == code and type(reply.get('duration_ms')) is int and reply['duration_ms'] >= 0
            and isinstance(reply.get('output'), str) and reply.get('truncated') is truncated)


def allowlisted(f, mode):
    try:
        f.turn(qualified=(mode == 'green'))
        if mode == 'red':
            require(f.reply == OFF and all('run_tests' not in names for names in f.offers),
                    'baseline did not return its exact correlated tool-not-offered reply')
            f.paired_result(ran=False)
    except Exception as exc:
        reason = str(exc) if isinstance(exc, Check) else type(exc).__name__
        raise Check(f'oracle not reached; setup/control failed: {reason}') from None
    print('CONTROL PASS: read-file, paired provider reply, committed turn/outbox, no approval', flush=True)
    observed = 'tool not offered' if f.reply == OFF else 'unexpected result (contents withheld)'
    if not (exited(f.reply, 1) and f.reply['output'].splitlines() == [PASS, FAIL]):
        raise Check(f'run_tests must execute the allowlisted command and return its exit status: got {observed}, want exit 1 with both markers')
    f.paired_result(ran=True)


def confinement(make):
    f = make('confinement', 'confinement')
    f.turn(qualified=True)
    f.paired_result(ran=True)
    want = {'C9_DENIED_' + name for name in ('HOME', 'PG', 'GATEWAY', 'TCP', 'WORKSPACE')}
    want.update(('C9_SCRATCH_OK', 'C9_WORKSPACE_RO', 'C9_CORE_ZERO'))
    require(exited(f.reply, 0) and set(f.reply['output'].splitlines()) == want,
            'confinement: expected all five denial witnesses, writable scratch, read-only bind and zero core limit')


def stop_kills_all(make):
    f = make('stop', 'hold')
    f.turn(stop=True)
    require(all(names.count('run_tests') == 1 for names in f.offers), 'Stop run was not offered exactly once')


def limits(make):
    f = make('passing', 'exit', {'name': NAME, 'extra': ['--pass-only']})
    f.turn()
    f.paired_result(ran=True)
    require(exited(f.reply, 0) and f.reply['output'].splitlines() == [PASS], 'passing filter: expected exit 0 and only pass marker')
    f = make('output', 'output')
    f.turn()
    f.paired_result(ran=True)
    require(exited(f.reply, 0, truncated=True), 'over-cap run: expected exit 0 and truncated=true')
    output = f.reply['output']
    require(0 < len(output.encode()) <= 8192 and len(output.splitlines()) <= 200
            and 'C9_OUTPUT_HEAD' not in output and output.splitlines()[-1] == 'C9_OUTPUT_TAIL',
            'over-cap run: expected bounded tail with end marker and no discarded head')
    f = make('wall', 'hold')
    f.turn(timeout=True)
    f.paired_result(ran=True)
    result = f.reply
    require(result.get('status') == 'timeout' and result.get('exit_code') is None
            and type(result.get('duration_ms')) is int and WALL * 1000 <= result['duration_ms'] <= (WALL + CLEAN) * 1000,
            'wall-time run: expected timeout, no invented exit code and duration within 120s plus cleanup bound')


def refusals(make):
    for label, args in (('unknown-name', {'name': 'unlisted-suite'}),
                        ('unknown-extra', {'name': NAME, 'extra': ['--not-allowed']})):
        # An incorrectly released fixture would hold rather than flash-exit.
        f = make(label, 'hold', args)
        f.turn()
        require(all(names.count('run_tests') == 1 for names in f.offers) and f.reply == INVALID,
                f'{label}: expected offered tool and a correlated argument refusal')
        f.no_spawn()


def not_offered(make):
    f = make('missing', 'hold', configured=False)
    f.turn()
    require(not f.config.exists() and f.reply == OFF and all('run_tests' not in names for names in f.offers),
            'config absent: tool was offered or forced call was not refused')
    f.no_spawn()


ORACLE = 'allowlisted-exit'
GREEN = {'confinement': confinement, 'stop-kills-all': stop_kills_all, 'limits': limits,
         'refuse-not-prompt': refusals, 'not-offered-when-missing': not_offered}


def run(mode, binary, pg, scratch, parent):
    failed = False

    def arm(name, work):
        nonlocal failed
        try:
            work()
        except Exception as exc:
            detail = str(exc) if isinstance(exc, Check) else f'setup/transport error ({type(exc).__name__})'
            print(f'FAIL: {name}: {detail}', flush=True)
            failed = True
        else:
            print(f'PASS: {name}', flush=True)

    def suite(cgroup):
        def make(label, case, args=None, *, configured=True):
            return Fixture(binary, pg, scratch, label, case, {'name': NAME} if args is None else args,
                           cgroup, configured)

        arm(ORACLE, lambda: allowlisted(make('primary', 'exit'), mode))
        for name, work in GREEN.items():
            if mode == 'red':
                print(f'SKIP: {name} (GREEN-only)', flush=True)
            else:
                arm(name, lambda: work(make))

    if mode == 'red':
        # No cgroup or bwrap prerequisite is needed to observe the adopted refusal.
        suite(scratch / 'absent-cgroup')
    else:
        entered = False
        try:
            require(shutil.which('bwrap', path='/usr/bin:/bin'), 'host prerequisite missing: bubblewrap')
            with delegated(parent, scratch.name) as cgroup:
                entered = True
                suite(cgroup)
        except Exception as exc:
            reason = str(exc) if isinstance(exc, Check) else f'cgroup setup/cleanup error ({type(exc).__name__})'
            if entered:
                print(f'FAIL: cleanup: {reason}', flush=True)
            else:
                print(f'NOT REACHED: {ORACLE} (setup: {reason})', flush=True)
                for name in GREEN:
                    print(f'FAIL: {name}: setup: {reason}', flush=True)
            failed = True
    return int(failed)


def interrupt(signum, _frame):
    raise SystemExit(128 + signum)


if __name__ == '__main__':
    if len(sys.argv) != 6 or sys.argv[1] not in ('red', 'green'):
        sys.exit('usage: run_tests_smoke.py red|green ARCLET PG_BIN SCRATCH CGROUP_PARENT_OR_DASH')
    signal.signal(signal.SIGTERM, interrupt)
    sys.exit(run(sys.argv[1], *(Path(p).resolve(strict=True) for p in sys.argv[2:5]), sys.argv[5]))

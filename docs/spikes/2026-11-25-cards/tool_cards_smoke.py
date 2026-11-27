#!/usr/bin/env python3
"""Tool cards slice 1: a composed fixture for the disposable PG18 gate."""
from contextlib import contextmanager
from hashlib import sha256
from http.server import HTTPServer
import json
import os
from pathlib import Path
import re
from runpy import run_path
import select
import signal
import subprocess
import sys
from tempfile import TemporaryFile
from threading import Event, Thread
import time

DOCS = Path(__file__).resolve().parents[2]
donor = run_path(str(DOCS / 'spikes/2026-11-25-a9s2/model_picker_smoke.py'))
Check, require, checked, http, preview = (donor[k] for k in ('Check', 'require', 'checked', 'http', 'preview'))
PROMPT, ANSWER, MODEL = 'Run the tool card fixture.', 'Tool card fixture complete.', 'fixture-cards'
TURN, UPDATE, PERMISSION = 'arclet.dev/turn', 'session/update', 'session/request_permission'
START, PATCH = 'tool_call', 'tool_call_update'
BEFORE, AFTER = b'header\nold\n', b'header\nnew\n'
WRITTEN, NO_MATCH = {'status': 'written'}, {'error': 'workspace_edit_matches'}
READ = {'content': 'new\n', 'start_line': 2, 'end_line': 2, 'total_lines': 2, 'truncated': False}
ID = re.compile(r'[a-f0-9]{32}')
MAX_SIDE = 4096

# One statement on a separate read-only connection. Fresh DBs make counts global.
SNAPSHOT = """SELECT jsonb_build_object(
  'admissions', ARRAY(SELECT jsonb_build_array(session_id, request_id, task_id)
    FROM arclet_core.submission ORDER BY task_id),
  'tasks', ARRAY(SELECT jsonb_build_object('id',id,'session',session_id,'parent',parent_id,
    'kind',kind,'state',state,'input',input,'result',result) FROM arclet_core.task ORDER BY id),
  'intents', ARRAY(SELECT jsonb_build_object('child',task_id,'key',op_key,'tool',tool,
    'version',tool_version,'replay',replay,'format',args->>'format','ordered',workspace_order > 0)
    FROM arclet_core.intent ORDER BY task_id),
  'undo', ARRAY(SELECT jsonb_build_object('key',u.op_key,'path',u.path,'state',u.disposition,
    'before',encode(u.pre_bytes,'hex'),'after',u.post_sha256,'settled',u.settled_at IS NOT NULL,
    'stamped',u.post_stamp IS NOT NULL) FROM arclet_core.workspace_undo u ORDER BY u.op_key),
  'answers', ARRAY(SELECT jsonb_build_array(task_id,body) FROM arclet_core.entry
    WHERE kind='answer' ORDER BY task_id),
  'waits', (SELECT count(*) FROM arclet_core.task WHERE wait_signal='approval/v1'
    OR checkpoint ? 'approval'),
  'signals', (SELECT count(*) FROM arclet_core.signal WHERE name='approval/v1'))"""


def count(stage, got, want):
    require(got == want, f'{stage}: got {got}, want {want}')  # integers only


def decode(raw, stage):
    def pairs(items):
        obj = dict(items)
        require(len(obj) == len(items), stage + ': duplicate JSON member')
        return obj

    def invalid(_):
        raise Check(stage + ': non-JSON numeric constant')

    try:
        return json.loads(raw, object_pairs_hook=pairs, parse_constant=invalid)
    except ValueError:
        raise Check(stage + ': invalid JSON') from None


class ACP:
    """The preview client discards framing and cannot receive agent requests."""
    def __init__(self, child, trace, stderr):
        self.child, self.trace, self.stderr = child, trace, stderr  # owner repair: Popen.stderr is None for a file
        self.buffer, self.permissions, self.frames = bytearray(), [], []

    def send(self, **message):
        self.child.stdin.write(json.dumps(dict(jsonrpc='2.0', **message)).encode() + b'\n')
        self.child.stdin.flush()

    def receive(self, deadline, stage):
        while b'\n' not in self.buffer:
            remaining = deadline - time.monotonic()
            require(remaining > 0 and bool(select.select([self.child.stdout], [], [], remaining)[0]),
                    stage + ': timed out waiting for ACP stdout')
            chunk = os.read(self.child.stdout.fileno(), 4096)
            if not chunk:
                require(not self.buffer, stage + ': partial frame at EOF')
                return None
            self.trace.write(chunk)  # exact stdout bytes, including newlines and reply order
            self.buffer.extend(chunk)
            require(len(self.buffer) <= 128 * 1024, stage + ': ACP frame exceeds 128 KiB')
        end = self.buffer.index(b'\n')
        try:
            line = bytes(self.buffer[:end]).decode('utf-8', errors='strict')
        except UnicodeDecodeError:
            raise Check(stage + ': ACP frame is not UTF-8') from None
        frame = decode(line, stage)
        del self.buffer[:end + 1]
        require(isinstance(frame, dict) and frame.get('jsonrpc') == '2.0', stage + ': bad JSON-RPC envelope')
        self.frames.append((time.monotonic(), frame))
        require(len(self.frames) <= 2048, stage + ': too many ACP frames')
        return frame

    def notification(self, frame, stage, *, reject):
        if frame.get('method') == PERMISSION:
            require(set(frame) == {'jsonrpc', 'id', 'method', 'params'} and
                    type(frame['id']) in (str, int) and isinstance(frame['params'], dict),
                    stage + ': malformed permission request')
            self.permissions.append(frame)
            if reject:
                options = [o['optionId'] for o in frame['params']['options'] if o['kind'] == 'reject_once']
                require(len(options) == 1 and bool(options[0]), stage + ': expected one reject option')
                self.send(id=frame['id'], result={'outcome': {'outcome': 'selected', 'optionId': options[0]}})
            return None
        require(set(frame) == {'jsonrpc', 'method', 'params'} and frame['method'] == UPDATE and
                isinstance(frame['params'], dict) and isinstance(frame['params'].get('sessionId'), str) and
                isinstance(frame['params'].get('update'), dict) and
                isinstance(frame['params']['update'].get('sessionUpdate'), str),
                stage + ': expected an ID-less session/update notification')
        return frame['params']

    def call(self, request, method, params):
        self.send(id=request, method=method, params=params)
        deadline, updates = time.monotonic() + 20, []
        while True:
            frame = self.receive(deadline, method)
            require(frame is not None, method + ': EOF before response')
            if 'method' not in frame:
                require(type(frame.get('id')) is int and frame['id'] == request and
                        set(frame) == {'jsonrpc', 'id', 'result'} and isinstance(frame['result'], dict),
                        method + ': expected a correlated success response')
                return frame['result'], updates
            update = self.notification(frame, method, reject=True)
            if update is not None:
                updates.append((self.frames[-1][0], update))

    def finish(self):
        self.child.stdin.close()
        deadline, late = time.monotonic() + 5, []
        while True:
            frame = self.receive(deadline, 'ACP shutdown')
            if frame is None:
                break
            update = self.notification(frame, 'ACP shutdown', reject=False)
            if update is not None:
                late.append(update)
        count('ACP exit after stdin EOF', self.child.wait(timeout=5), 0)
        count('ACP stderr bytes', self.stderr.tell(), 0)
        return late


class Script(preview['Provider']):
    timeout = 8

    def do_POST(self):
        server = self.server
        step = len(server.requests)
        try:
            size = int(self.headers['Content-Length'])
            require(0 < size <= 256 * 1024 and self.path == '/chat' and
                    self.headers.get('Authorization') is None, 'provider request envelope differs')
            req = decode(self.rfile.read(size), 'provider request')
            server.requests.append(req)
            require(step <= len(server.calls), 'provider received an extra request')
            server.snapshots.append(server.fixture.snapshot('before provider step ' + str(step + 1)))
            if step < len(server.calls):
                delta, finish = {'tool_calls': [dict(server.calls[step], index=0)]}, 'tool_calls'
            else:
                # ponytail: a timed window spans multiple 250 ms ACP polls; use a
                # poll observer if timing needs deterministic qualification. Missing cards never stall RED.
                server.release.wait(server.hold)
                server.answer_at = time.monotonic()
                delta, finish = {'content': ANSWER}, 'stop'
            self.sse({'choices': [{'index': 0, 'delta': delta}]},
                     {'choices': [{'index': 0, 'delta': {}, 'finish_reason': finish}]})
        except (Check, OSError, ValueError, KeyError, TypeError) as exc:
            server.error = str(exc) if isinstance(exc, Check) else type(exc).__name__
            self.send_error(400)


class ScriptServer(HTTPServer):
    def handle_error(self, _request, _address):
        self.error = 'provider handler failed'  # never print raw captured values


@contextmanager
def provider(fixture, calls, hold):
    with ScriptServer(('127.0.0.1', 0), Script) as server:
        server.fixture, server.calls, server.hold = fixture, calls, hold
        server.requests, server.snapshots, server.error, server.answer_at = [], [], None, None
        server.release = Event()
        worker = Thread(target=server.serve_forever, daemon=True)
        worker.start()
        try:
            yield server
        finally:
            server.release.set()
            server.shutdown()
            worker.join()


class Fixture:
    def __init__(self, binary, pg, root, traces):
        self.binary, self.pg, self.traces = binary, pg, traces
        self.home, self.ws = root / 'h', root / 'ws'
        self.home.mkdir(mode=0o700, parents=True)
        self.ws.mkdir(mode=0o700)
        self.sock = self.home / 'gateway.sock'
        pg_env = {'HOME': str(self.home), 'PGPASSFILE': str(root / 'absent.pgpass')}
        base = f'postgres://arclet@/postgres?host={root.parent}/sock&port=54329&sslmode=disable'
        db = 'cards_' + root.name
        checked([pg / 'createdb', '--no-password', f'--maintenance-db={base}', db], pg_env, 'create scratch DB')
        self.dsn = base.replace('/postgres?', f'/{db}?', 1)
        self.env = dict(pg_env, ARCLET_HOME=str(self.home), ARCLET_DSN=self.dsn, ARCLET_WORKSPACE=str(self.ws))
        self.read_env = dict(pg_env, PGOPTIONS='-c default_transaction_read_only=on')
        checked([binary, 'migrate'], self.env, 'migrate scratch DB')

    def snapshot(self, stage):
        return decode(checked([self.pg / 'psql', '-XqAtw', '-v', 'ON_ERROR_STOP=1', '-d', self.dsn,
                               '-c', SNAPSHOT], self.read_env, stage, timeout=5), stage)

    @contextmanager
    def serve(self, server, opt_out):
        env = dict(self.env, ARCLET_ENDPOINT=f'http://127.0.0.1:{server.server_port}/chat', ARCLET_MODEL=MODEL)
        if opt_out:
            env['ARCLET_ACP_DIFFS'] = '0'
        with TemporaryFile(dir=self.home) as stderr, subprocess.Popen(
                [self.binary, 'serve'], env=env, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                stderr=stderr) as child:
            ready = False
            try:
                deadline = time.monotonic() + 10
                while time.monotonic() < deadline:
                    require(child.poll() is None, f'gateway exited before /status (stderr bytes={stderr.tell()})')
                    try:
                        status, _, _ = http(self.sock, 'GET', '/status')
                    except (FileNotFoundError, ConnectionRefusedError):
                        time.sleep(.05)
                        continue
                    count('gateway /status', status, 200)
                    ready = True
                    break
                require(ready, 'gateway readiness: /status not reached in 10s')
                yield
            finally:
                if child.poll() is None:
                    child.terminate()
                try:
                    status = child.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    child.kill()
                    child.wait()
                    raise Check('gateway did not stop after SIGTERM') from None
                if ready:
                    count('gateway shutdown', status, 0)

    @contextmanager
    def acp(self, label):
        env = {'HOME': str(self.home), 'ARCLET_HOME': str(self.home)}
        with (self.traces / (label + '.ndjson')).open('xb', buffering=0) as trace, TemporaryFile(dir=self.home) as stderr:
            with subprocess.Popen([self.binary, 'acp'], env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                  stderr=stderr) as child:
                client = ACP(child, trace, stderr)
                try:
                    hello, updates = client.call(1, 'initialize', {'protocolVersion': 1})
                    require(hello.get('protocolVersion') == 1 and not updates and
                            hello.get('agentCapabilities', {}).get('loadSession') is True,
                            'ACP initialize: expected v1, loadSession capability and no updates')
                    yield client
                finally:
                    if child.poll() is None:
                        child.kill()
                        child.wait(timeout=5)

    def live(self):
        status, cache, raw = http(self.sock, 'GET', f'/session/{self.session}/{self.request}/live')
        count('gateway live HTTP status', status, 200)
        require(cache == 'no-store', 'gateway card snapshot expected Cache-Control: no-store')
        body = decode(raw, 'gateway live')
        require(body.get('state') == 'done' and body.get('request') == self.request,
                'gateway live must return the exact settled turn')
        return body


def tool(call_id, name, args):
    return {'id': call_id, 'type': 'function', 'function': {'name': name, 'arguments': json.dumps(args)}}


def provider_control(server, expected):
    require(server.error is None, 'scripted provider recorded a request or observer failure: ' + (server.error or 'none'))
    count('provider request count', len(server.requests), len(expected) + 1)
    prefix = [{'role': 'user', 'content': PROMPT}]
    for step, req in enumerate(server.requests):
        require(req.get('model') == MODEL and req.get('stream') is True, 'provider model or stream mode differs')
        offered = {t['function']['name'] for t in req.get('tools', [])}
        require({c['function']['name'] for c in server.calls} <= offered, 'scripted tools were not offered by default')
        messages = req['messages']
        if step == 0:
            require(messages == prefix, 'first provider open: exact user prompt expected')
            continue
        call = server.calls[step - 1]
        count('post-tool message count', len(messages), len(prefix) + 2)
        require(messages[:-2] == prefix, 'post-tool request did not retain the prior exchange')
        assistant, reply = messages[-2:]
        count('post-tool assistant call count', len(assistant.get('tool_calls', [])), 1)
        got = assistant['tool_calls'][0]
        require(assistant.get('role') == 'assistant' and got['id'] == call['id'] and got['type'] == 'function' and
                got['function']['name'] == call['function']['name'] and
                decode(got['function']['arguments'], 'provider tool arguments') ==
                decode(call['function']['arguments'], 'script tool arguments'), 'provider call identity or arguments differ')
        require(reply.get('role') == 'tool' and reply.get('tool_call_id') == call['id'] and
                decode(reply['content'], 'provider tool result') == expected[step - 1],
                'provider tool result must match the exact scripted call and expected result')
        prefix = messages


def committed(f, state, calls, expected, path, before, after, failed):
    count('independent reader submission count', len(state['admissions']), 1)
    session, f.request, root = state['admissions'][0]
    require(session == f.session and bool(ID.fullmatch(f.request)), 'committed admission does not match ACP session')
    tasks = state['tasks']
    count('independent reader task count', len(tasks), 1 + len(calls))
    roots = [t for t in tasks if t['id'] == root]
    require(len(roots) == 1 and (roots[0]['session'], roots[0]['parent'], roots[0]['kind'],
            roots[0]['state'], roots[0]['result']) == (session, None, 'turn', 'done', {'text': ANSWER}),
            'independent reader expected exact settled root answer')
    require(state['answers'] == [[root, {'text': ANSWER}]], 'expected one exact durable answer for the root')
    children = [t for t in tasks if t['session'] == session and t['parent'] == root and t['kind'] == 'tool']
    count('independent reader direct tool child count', len(children), len(calls))
    # Ordinary read tools have a safe execution receipt too. Only the edit's
    # ordered auto-write intent may have a linked workspace undo record.
    intents = [i for i in state['intents'] if i['tool'] == 'edit_file']
    count('independent reader total intent count', len(state['intents']), len(calls) - int(failed))
    ids = {}
    for call, result in zip(calls, expected):
        name = call['function']['name']
        args = decode(call['function']['arguments'], 'script arguments')
        matches = [t for t in children if t['input'].get('tool') == name and t['input'].get('args') == args
                   and t['input'].get('call_digest') == sha256(call['id'].encode()).hexdigest()]
        count(f'{name} exact durable child count', len(matches), 1)
        child = matches[0]
        require((child['state'], child['result']) == ('done', result), f'{name}: durable state or result differs')
        ids[name] = f"arclet:{root}:{child['id']}"
        key = f"{session}:{child['id']}"
        if name == 'read_file':
            require([i for i in state['intents'] if i['child'] == child['id']] == [
                dict(child=child['id'], key=key, tool=name, version=1, replay='safe', format=None, ordered=None)],
                'expected one safe execution intent for read_file, without workspace order')
        elif not failed:
            count('applied workspace intent count', len(intents), 1)
            require(intents == [dict(child=child['id'], key=key, tool=name, version=1, replay='unsafe',
                                     format='workspace-auto-write/v1', ordered=True)],
                    'expected the auto-write intent bound to the exact edit child')
            count('applied workspace undo count', len(state['undo']), 1)
            require(state['undo'] == [dict(key=key, path=path, state='applied', before=before.hex(),
                                          after=sha256(after).hexdigest(), settled=True, stamped=True)],
                    'expected linked applied undo with exact pre-image and post digest')
    if failed:
        count('non-matching edit intent count', len(state['intents']), 0)
        count('non-matching edit undo count', len(state['undo']), 0)
    return ids


def exact_bytes(path, expected):
    got = path.read_bytes()
    require(got == expected, f'workspace bytes differ: got {len(got)} bytes sha256={sha256(got).hexdigest()}, '
                            f'want {len(expected)} bytes sha256={sha256(expected).hexdigest()}')


@contextmanager
def turn(f, label, *, path='demo.txt', before=BEFORE, after=AFTER, old='old', replacement='new',
         read=False, failed=False, opt_out=False, hold=0):
    target = f.ws / path
    target.write_bytes(before)
    target.chmod(0o600)

    def stamp():
        s = target.stat()
        return s.st_dev, s.st_ino, s.st_mtime_ns, s.st_ctime_ns

    seeded = stamp()
    calls = [tool('call_cards_edit', 'edit_file', {'path': path, 'old_string': old, 'new_string': replacement})]
    expected = [NO_MATCH if failed else WRITTEN]
    if read:
        calls.append(tool('call_cards_read', 'read_file', {'path': path, 'start_line': 2}))
        expected.append(READ)
    params = {'cwd': str(f.ws), 'mcpServers': []}
    with provider(f, calls, hold) as server, f.serve(server, opt_out):
        with f.acp(label) as client:
            opened, updates = client.call(2, 'session/new', params)
            f.session = opened.get('sessionId', '')
            require(bool(ID.fullmatch(f.session)) and not updates, 'ACP session/new: expected a hex ID and no updates')
            result, f.updates = client.call(3, 'session/prompt', preview['text_prompt'](f.session, PROMPT))
            f.late = client.finish()
            f.prompt_frames = client.frames
        state = f.snapshot('independent committed readback after ACP prompt reply and EOF')
        f.ids = committed(f, state, calls, expected, path, before, after, failed)
        provider_control(server, expected)
        require(server.snapshots[0]['admissions'] == state['admissions'], 'provider first open did not observe the exact admission')
        for i, snap in enumerate([*server.snapshots, state], 1):
            count(f'observer {i} durable approval waits', snap['waits'], 0)
            count(f'observer {i} durable approval receipts', snap['signals'], 0)
        exact_bytes(target, after)
        require(sorted(p.name for p in f.ws.iterdir()) == [path], 'workspace must contain just the seeded file')
        if failed:
            require(stamp() == seeded, 'non-matching edit changed the seeded file identity or timestamps')
        count('ACP permission requests through EOF', len(client.permissions), 0)
        require(result.get('stopReason') == 'end_turn' and result.get('_meta', {}).get(TURN) ==
                {'sessionId': f.session, 'requestId': f.request}, 'ACP prompt must finish normally for the committed admission')
        require(all(p['sessionId'] == f.session for _, p in f.updates), 'ACP update belongs to another session')
        require(text(f.updates, 'agent_message_chunk') == ANSWER, 'ACP final answer differs from scripted answer')
        f.answer_at = server.answer_at
        yield server, state


def text(updates, kind):
    chunks = [p['update']['content'] for _, p in updates if p['update']['sessionUpdate'] == kind]
    require(all(c.get('type') == 'text' for c in chunks), 'expected ACP text content blocks')
    return ''.join(c['text'] for c in chunks)


def diff(path, before, after):
    return {'path': path, 'oldText': before.decode(), 'newText': after.decode()}


def acp_diff(value):
    return [] if value is None else [dict(type='diff', **value)]


def composed_oracle(f):
    edit_ids = {u['toolCallId'] for _, p in f.updates for u in [p['update']]
                if u['sessionUpdate'] == START and u.get('kind') == 'edit' and isinstance(u.get('toolCallId'), str)}
    n = sum(1 for _, p in f.updates if p['update'].get('toolCallId') in edit_ids and
            p['update'].get('sessionUpdate') in (START, PATCH) and
            acp_diff(diff('demo.txt', BEFORE, AFTER)) == p['update'].get('content'))
    require(n == 1, f'acp must emit an edit tool_call with a journaled diff: got {n}, want 1')


def card_frames(f, updates, late):
    def is_card(p):
        return p['update']['sessionUpdate'] in (START, PATCH)
    require(not any(is_card(p) for p in late), 'tool cards must not arrive after the RPC reply')
    cards = [(i, at, p['update']) for i, (at, p) in enumerate(updates) if is_card(p)]
    require(all(p['sessionId'] == f.session for _, p in updates), 'tool card connection received another session')
    require(all(isinstance(u.get('toolCallId'), str) for _, _, u in cards), 'ACP card ID must be a string')
    return cards


def locations(value, path, line, where):
    if path is None:
        require(value in (None, []), where + ': expected no disclosed location')
        return
    require(isinstance(value, list) and len(value) == 1 and isinstance(value[0], dict),
            where + ': expected exactly one file location')
    loc = value[0]
    require(set(loc) <= {'path', 'line'} and loc.get('path') == path, where + ': expected exact relative fixture path')
    if 'line' in loc:
        require(type(loc['line']) is int and loc['line'] >= 1 and (line is None or loc['line'] == line),
                where + ': wrong 1-based line number')
    if line is not None and where.startswith('read'):
        require(loc.get('line') == line, where + ': expected read start_line')


def card(cards, cid, kind, path, *, status='completed', value=None, line=None, before=None):
    rows = [(i, at, u) for i, at, u in cards if u['toolCallId'] == cid]
    count(kind + ' start count', sum(u['sessionUpdate'] == START for _, _, u in rows), 1)
    count(kind + ' terminal update count', sum(u['sessionUpdate'] == PATCH and
          u.get('status') in ('completed', 'failed') for _, _, u in rows), 1)
    start, end = rows[0][2], rows[-1][2]
    require(start['sessionUpdate'] == START and start.get('kind') == kind and start.get('status') == 'pending' and
            isinstance(start.get('title'), str) and bool(start['title']), kind + ': expected pending start with kind and title')
    content = end.get('content')
    require(end['sessionUpdate'] == PATCH and end.get('status') == status and
            (content == acp_diff(value) or (value is None and content is None)),
            kind + ': terminal status or exact diff content differs')
    if before is not None:
        require(rows[-1][1] < before, kind + ': expected terminal card while provider continuation was held')
    locations(start.get('locations'), path, line, kind + ' start')
    visible, phase = start.get('locations') or [], 'pending'
    for i, (_, _, u) in enumerate(rows):
        require('rawInput' not in u and 'rawOutput' not in u and
                set(u) <= {'sessionUpdate', 'toolCallId', 'title', 'kind', 'status', 'locations', 'content'},
                kind + ': card has unexpected or raw fields')
        require(i == len(rows) - 1 or u.get('content') in (None, []), kind + ': premature or forbidden file payload')
        if not i:
            continue
        now, loc = u.get('status', phase), u.get('locations', visible)
        require(now in (phase, 'in_progress', status), kind + ': invalid status or regression')
        if u.get('locations') is not None:
            locations(loc, path, line, kind + ' update')
        loc = visible if loc is None else loc
        require((now, loc) != (phase, visible) or bool(u.get('content')), kind + ': duplicate unchanged update')
        visible, phase = loc, now
    return rows[0][0], rows[-1][0]


def gateway_cards(f, want):
    rows = f.live().get('tools')
    require(isinstance(rows, list), 'gateway live tools must be an array')
    count('gateway live card count', len(rows), len(want))
    for row, (name, kind, path, line, status, value) in zip(rows, want):
        require(isinstance(row, dict) and set(row) <= {'id', 'title', 'kind', 'status', 'locations', 'diff'} and
                (row.get('id'), row.get('kind'), row.get('status')) == (f.ids[name], kind, status) and
                isinstance(row.get('title'), str) and bool(row['title']),
                kind + ': gateway card metadata or child-ID order differs')
        require(row.get('diff') == value, kind + ': gateway diff differs from the expected exact value or absence')
        locations(row.get('locations'), path, line, kind + ' gateway')
    return rows


def pair(f, *, opt_out=False):
    value = None if opt_out else diff('demo.txt', BEFORE, AFTER)
    return [('edit_file', 'edit', 'demo.txt', 2, 'completed', value),
            ('read_file', 'read', 'demo.txt', 2, 'completed', None)]


def edit_wire(f):
    cards = card_frames(f, f.updates, f.late)
    card(cards, f.ids['edit_file'], 'edit', 'demo.txt', value=diff('demo.txt', BEFORE, AFTER), line=2, before=f.answer_at)
    gateway_cards(f, pair(f))


def read_wire(f):
    cards = card_frames(f, f.updates, f.late)
    require({u['toolCallId'] for _, _, u in cards} == set(f.ids.values()), 'ACP must emit only the two distinct durable card IDs')
    card(cards, f.ids['read_file'], 'read', 'demo.txt', line=2, before=f.answer_at)


def load_replay(f, server, settled):
    target = f.ws / 'demo.txt'
    drift = b'fixture bytes changed after commit\n'
    target.write_bytes(drift)
    n = len(server.requests)
    with f.acp('load-replay') as client:
        _, updates = client.call(2, 'session/load', {'sessionId': f.session, 'cwd': str(f.ws), 'mcpServers': []})
        late = client.finish()
    cards = card_frames(f, updates, late)
    require({u['toolCallId'] for _, _, u in cards} == set(f.ids.values()), 'load must replay exactly the live durable card IDs')
    user = [i for i, (_, p) in enumerate(updates) if p['update']['sessionUpdate'] == 'user_message_chunk']
    answer = [i for i, (_, p) in enumerate(updates) if p['update']['sessionUpdate'] == 'agent_message_chunk']
    require(user and answer and text(updates, 'user_message_chunk') == PROMPT and
            text(updates, 'agent_message_chunk') == ANSWER, 'load must replay the exact prompt and answer')
    for name, kind, path, line, status, value in pair(f):
        start, end = card(cards, f.ids[name], kind, path, status=status, value=value, line=line)
        require(max(user) < start < end < min(answer), kind + ': replay cards must follow user text and precede answer')
    gateway_cards(f, pair(f))
    count('provider requests added by session/load', len(server.requests) - n, 0)
    count('ACP permission requests on session/load', len(client.permissions), 0)
    require(f.snapshot('post-load independent readback') == settled, 'session/load changed durable work or journal rows')
    exact_bytes(target, drift)


def assert_single(f, *, path='demo.txt', status='completed', value=None):
    cards = card_frames(f, f.updates, f.late)
    cid = f.ids['edit_file']
    require({u['toolCallId'] for _, _, u in cards} == {cid}, 'expected exactly one ACP edit card identity')
    card(cards, cid, 'edit', path, status=status, value=value, line=2 if value is not None else None)
    return gateway_cards(f, [('edit_file', 'edit', path, 2 if value is not None else None, status, value)])


def arm_opt_out(f):
    with turn(f, 'diffs-opt-out', read=True, opt_out=True):
        cards = card_frames(f, f.updates, f.late)
        require({u['toolCallId'] for _, _, u in cards} == set(f.ids.values()), 'opt-out must retain both durable cards')
        for name, kind, path, line, status, value in pair(f, opt_out=True):
            card(cards, f.ids[name], kind, path, status=status, value=value, line=line)
        gateway_cards(f, pair(f, opt_out=True))


def arm_failed(f):
    with turn(f, 'failed-tool-card', old='does-not-match', after=BEFORE, failed=True):
        assert_single(f, status='failed')


def arm_size(make):
    for size in (MAX_SIDE, MAX_SIDE + 1):
        f = make('size' + str(size))
        before, after = (b'x' * (size - 5) + b'\n' + part + b'\n' for part in (b'old', b'new'))
        require(len(before) == len(after) == size, 'fixture boundary must use exact decoded byte lengths')
        try:
            with turn(f, 'diff-size-' + str(size), before=before, after=after):
                assert_single(f, value=diff('demo.txt', before, after) if size == MAX_SIDE else None)
        except Check as exc:
            raise Check(f'{size} bytes per side: {exc}') from None


def arm_secret(f):
    before, after = b'fixture-env-marker\nfixture-env-before\n', b'fixture-env-marker\nfixture-env-after\n'
    with turn(f, 'secret-path-suppressed', path='.env', before=before, after=after,
              old='fixture-env-before', replacement='fixture-env-after'):
        rows = assert_single(f, path=None)
        wire = json.dumps([rows, f.prompt_frames], ensure_ascii=False)
        require(not any(s in wire for s in ('fixture-env-marker', 'fixture-env-before', 'fixture-env-after')),
                'secret path must not expose either side on ACP or gateway wire')


ARMS = ('edit-card-wire', 'read-card', 'diffs-opt-out', 'failed-tool-card', 'load-replay',
        'oversize-diff-bounded', 'secret-path-suppressed')


def run(mode, binary, pg, scratch, traces):
    failures = []

    def report(name, test):
        try:
            test()
        except Check as exc:
            failures.append(name)
            print(f'FAIL: {name}: {exc}')
        except Exception as exc:
            failures.append(name)
            print(f'FAIL: {name}: unexpected {type(exc).__name__} (details withheld)')
        else:
            print(f'PASS: {name}')

    def make(label):
        return Fixture(binary, pg, scratch / label, traces)

    reached = False
    try:
        f = make('base')
        with turn(f, 'composed', read=True, hold=2.0) as (server, state):
            print('PASS: composed controls (committed child results, one applied intent/undo, exact bytes, no permission, end_turn)')
            reached = True
            report('composed-red', lambda: composed_oracle(f))
            if mode == 'green':
                report('edit-card-wire', lambda: edit_wire(f))
                report('read-card', lambda: read_wire(f))
                # Load last on this gateway: it deliberately replaces the post-image on disk.
                report('load-replay', lambda: load_replay(f, server, state))
    except Exception as exc:
        failures.append('composed-control')
        safe = str(exc) if isinstance(exc, Check) else f'unexpected {type(exc).__name__} (details withheld)'
        print(f'FAIL: composed {"teardown" if reached else "setup/control"}: {safe}')
        if not reached:
            missing = 'composed-red' if mode == 'red' else 'composed-red, edit-card-wire, read-card, load-replay'
            print(f'NOT REACHED: {missing}')
    if mode == 'red':
        for name in ARMS:
            print(f'SKIP: {name}: GREEN-only tool card assertion')
    else:
        report('diffs-opt-out', lambda: arm_opt_out(make('optout')))
        report('failed-tool-card', lambda: arm_failed(make('failed')))
        report('oversize-diff-bounded', lambda: arm_size(make))
        report('secret-path-suppressed', lambda: arm_secret(make('secretpath')))
    return bool(failures)


def interrupt(signum, _frame):
    raise SystemExit(128 + signum)


if __name__ == '__main__':
    if len(sys.argv) != 6 or sys.argv[1] not in ('red', 'green'):
        sys.exit('usage: tool_cards_smoke.py red|green <binary> <pg-bin> <scratch> <private-trace-dir>')
    signal.signal(signal.SIGTERM, interrupt)
    signal.signal(signal.SIGINT, interrupt)
    sys.exit(run(sys.argv[1], *map(Path, sys.argv[2:])))

#!/usr/bin/env python3
"""Run against an empty disposable PostgreSQL 18 DB, with ARCLET_DSN set."""
from contextlib import closing, contextmanager
from hashlib import sha256
import http.client
import http.server
from runpy import run_path
import json
import os
from pathlib import Path
import re
import secrets
import select
import shutil
import socket
import socketserver
import sqlite3
import subprocess
import sys
import tempfile
import threading
import time
from urllib.parse import parse_qs, urlsplit


class UnixHTTP(http.client.HTTPConnection):
    def __init__(self, path):
        super().__init__('arclet', timeout=3)
        self.path = path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX)
        self.sock.settimeout(self.timeout)
        self.sock.connect(str(self.path))


@contextmanager
def hold_ack(gateway_path):
    """Forward admission to the real gateway and hold its 202 until released."""
    received, release = threading.Event(), threading.Event()
    posts = []

    class HoldAck(http.server.BaseHTTPRequestHandler):
        timeout = 5

        def do_GET(self):
            if self.path != '/session/pre-ack':
                self.send_error(404)
                return
            self.send_response(200)
            self.end_headers()
            self.wfile.write(b'[]')

        def do_POST(self):
            assert re.fullmatch(r'/session/[A-Za-z0-9_-]{1,64}', self.path)
            body = self.rfile.read(int(self.headers['Content-Length']))
            with closing(UnixHTTP(gateway_path)) as conn:
                conn.request('POST', self.path, body, {'Content-Type': 'application/json'})
                response = conn.getresponse()
                ack = json.loads(response.read())
                if response.status != 202 or ack['request'] != json.loads(body)['request']:
                    self.send_error(502)
                    return
            posts.append(json.loads(body))
            received.set()
            release.wait()  # Do not send any response bytes to the client.

        def log_message(self, *args):
            pass

    with tempfile.TemporaryDirectory(prefix='arclet-ack-') as home:
        with socketserver.UnixStreamServer(str(Path(home) / 'gateway.sock'), HoldAck) as server:
            worker = threading.Thread(target=server.serve_forever)
            worker.start()
            try:
                yield home, received, posts
            finally:
                release.set()
                server.shutdown()
                worker.join()


def quit_before_ack(binary, env, gateway_path, run_tui):
    with hold_ack(gateway_path) as (home, received, posts):
        capture = run_tui(binary, dict(env, ARCLET_HOME=home), 'pre-ack', 'first', '',
                          before_ack=received)
    assert len(posts) == 1 and posts[0]['prompt'] == 'first'
    before, teardown, after = capture.partition(b'\x1b[?1049l')
    assert b'Submitting...' in before and b'Arclet: Pending' not in before and b'Submission unconfirmed' not in before
    match = re.search(rb'arclet history pre-ack ([a-f0-9]{32})`\. Do not resend', after)
    assert teardown and match, 'TUI did not print the exact request lookup after quit before acknowledgment'
    request = match[1].decode()
    assert request == posts[0]['request'], 'exit hint named a different request'
    return request


@contextmanager
def acp_client(binary, home):
    with subprocess.Popen([binary, 'acp'], env={'ARCLET_HOME': home}, stdin=subprocess.PIPE,
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE) as child:
        buffer = bytearray()

        def send(method, params, **fields):
            child.stdin.write(json.dumps(dict(jsonrpc='2.0', method=method, params=params, **fields)).encode() + b'\n')
            child.stdin.flush()

        def call(request, method, params, on_update=None):
            send(method, params, id=request)
            deadline = time.monotonic() + 8
            updates = []
            while True:
                if b'\n' not in buffer:
                    remaining = deadline - time.monotonic()
                    assert remaining > 0 and select.select([child.stdout], [], [], remaining)[0], f'ACP timed out: {method}'
                    chunk = os.read(child.stdout.fileno(), 4096)
                    assert chunk, f'ACP closed before replying: {method}'
                    buffer.extend(chunk)
                    assert len(buffer) <= 128 * 1024
                    continue
                end = buffer.index(b'\n')
                message = json.loads(buffer[:end])
                del buffer[:end + 1]
                assert message['jsonrpc'] == '2.0'
                if 'id' in message:
                    assert message['id'] == request
                    return message, updates
                assert message['method'] == 'session/update'
                updates.append(message['params'])
                if on_update:
                    on_update(message['params'])
                assert len(updates) <= 2048

        try:
            hello, updates = call(1, 'initialize', {'protocolVersion': 1})
            assert hello['result']['protocolVersion'] == 1 and not updates
            assert not hello['result'].get('agentCapabilities', {}).get('loadSession')
            opened, updates = call(2, 'session/new', {'cwd': home, 'mcpServers': []})
            session = opened['result']['sessionId']
            assert re.fullmatch(r'[a-f0-9]{32}', session) and not updates
            yield child, send, call, session
        finally:
            if child.poll() is None:
                child.kill()
                child.wait(timeout=3)


def text_prompt(session, text):
    return {'sessionId': session, 'prompt': [{'type': 'text', 'text': text}]}


def acp_smoke(binary, env, turns=(('first', 'one'), ('acp-second', 'acp-two'))):
    with acp_client(binary, env['ARCLET_HOME']) as (child, send, call, session):
        refusal, updates = call(3, 'session/prompt', {'sessionId': session, 'prompt': [
            {'type': 'image', 'mimeType': 'image/png', 'data': 'AA=='}]})
        assert 'error' in refusal and not updates
        for request, (text, expected) in enumerate(turns, start=4):
            done, updates = call(request, 'session/prompt', text_prompt(session, text))
            assert done['result']['stopReason'] == 'end_turn'
            assert re.fullmatch(expected, acp_text(session, updates)), 'unexpected ACP reply'
        child.stdin.close()
        assert child.wait(timeout=5) == 0
        assert not child.stderr.read(), 'settled ACP turns should not print recovery hints'
        return session


def acp_text(session, updates):
    for params in updates:
        assert params['sessionId'] == session
        assert params['update']['sessionUpdate'] == 'agent_message_chunk'
        assert params['update']['content']['type'] == 'text'
    return ''.join(params['update']['content']['text'] for params in updates)


def acp_stream_stop(binary, home, path, query, provider, cli):
    with acp_client(binary, home) as (child, send, call, session):
        def operation(method, target):
            with closing(UnixHTTP(path)) as conn:
                conn.request(method, target)
                resp = conn.getresponse()
                assert resp.status == 200, (method, target, resp.status)
                return json.loads(resp.read())

        def check_live(params):
            assert acp_text(session, [params]) == 'partial 🌈', 'first chunk must arrive before provider EOF'
            request = query(f"SELECT request_id FROM arclet_core.submission WHERE session_id='{session}' ORDER BY task_id DESC LIMIT 1")
            assert re.fullmatch(r'[a-f0-9]{32}', request)
            base = f'/session/{session}/{request}'
            assert operation('GET', base)['state'] == 'running'
            live = operation('GET', base + '/live')
            assert live['attempt'] == 1 and live['text'] == 'partial 🌈'
            assert operation('GET', base + '/live?attempt=1&offset=8')['text'] == '🌈'
            assert not operation('GET', base + '/live?attempt=1&offset=9').get('text')

        def release(params):
            if not provider.live_release.is_set():
                check_live(params)
                provider.live_release.set()

        provider.live_release.clear()
        try:
            done, chunks = call(3, 'session/prompt', text_prompt(session, 'stream fixture'), release)
            assert acp_text(session, chunks) == 'partial 🌈 then final'
            assert len(chunks) == 2 and done['result']['stopReason'] == 'end_turn'
            request = done['result']['_meta']['arclet.dev/turn']['requestId']
            finished = f'/session/{session}/{request}'
            assert operation('POST', finished + '/cancel') == operation('GET', finished)
            assert cli('cancel', session, request) == 'You: stream fixture\nArclet: partial 🌈 then final\n'
            print('PASS: ACP streamed ordered Unicode deltas before end_turn; cancel after commit was a no-op')
            provider.live_release.clear()
            sent = False

            def stop(params):
                nonlocal sent
                assert not sent, 'cancelled prompt emitted additional reply text'
                check_live(params)
                send('session/cancel', {'sessionId': session})
                sent = True

            stopped, chunks = call(4, 'session/prompt', text_prompt(session, 'stream fixture'), stop)
            assert acp_text(session, chunks) == 'partial 🌈' and stopped['result']['stopReason'] == 'cancelled'
            reference = stopped['result']['_meta']['arclet.dev/turn']
            endpoint = f"/session/{session}/{reference['requestId']}"
            result = operation('GET', endpoint)
            assert result['state'] == 'cancelled' and not result.get('text')
            assert operation('GET', endpoint + '/live')['state'] == 'cancelled'
            assert cli('cancel', session, reference['requestId']).startswith('You: stream fixture\nArclet: cancelled')
            assert query(f"SELECT count(*) FROM arclet_core.entry WHERE session_id='{session}' AND kind='answer'") == '1'
            next_turn, chunks = call(5, 'session/prompt', text_prompt(session, 'after stream'))
            assert acp_text(session, chunks) == 'continued' and next_turn['result']['stopReason'] == 'end_turn'
            child.stdin.close()
            assert child.wait(timeout=5) == 0 and not child.stderr.read()
            print('PASS: ACP session/cancel stopped the exact admission with no committed reply; the session continued')
        finally:
            provider.live_release.set()


def acp_boundaries(binary, home, query):
    count = 'SELECT count(*) FROM arclet_core.submission'
    before = query(count)
    with acp_client(binary, home) as (child, send, call, session):
        send('session/prompt', text_prompt(session, 'first'))
        send('session/prompt', text_prompt(session, 'first'), id=None)
        reply, updates = call('barrier', 'session/prompt', text_prompt('unknown', 'first'))
        assert query(count) == before, 'ACP notification admitted work'
        assert 'error' in reply and not updates
        # Exercise the exact bound with a non-admitting request.
        frame = b'{"jsonrpc":"2.0","id":5,"method":"initialize","params":{"protocolVersion":1}}'
        limit = 128 * 1024
        child.stdin.write(frame.ljust(limit - 1) + b'\n')
        child.stdin.flush()
        assert select.select([child.stdout], [], [], 5)[0], 'ACP rejected a frame at the limit'
        assert json.loads(child.stdout.readline())['id'] == 5
        try:
            child.stdin.write(frame.ljust(limit) + b'\n')
            child.stdin.flush()
        except BrokenPipeError:
            pass  # The reader may close before the last byte is written.
        assert child.wait(timeout=5) != 0, 'ACP accepted an oversized frame'
        assert child.stdout.read() == b'' and b'ACP frame exceeds 128 KiB' in child.stderr.read()
        assert query(count) == before


def acp_quit_before_ack(binary, gateway_path):
    with hold_ack(gateway_path) as (home, received, posts):
        with acp_client(binary, home) as (child, send, call, session):
            send('session/prompt', text_prompt(session, 'first'), id=3)
            assert received.wait(5), 'ACP turn did not reach durable admission'
            blocked, updates = call(4, 'session/prompt', text_prompt(session, 'first'))
            assert not updates and blocked['error']['data']['requestId'] == posts[0]['request']
            child.stdin.close()
            assert child.wait(timeout=5) == 0
            assert not child.stdout.read(), 'unacknowledged ACP turn emitted a response'
            diagnostic = child.stderr.read()
    assert len(posts) == 1
    request = posts[0]['request']
    assert f'arclet history {session} {request}'.encode() in diagnostic, 'ACP lost the original request ID'
    return session, request


SKILL = '---\nname: demo\n---\nAnswer briefly.\n'


class Provider(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        self.server.calls += 1
        if self.headers.get('Authorization') != 'Bearer ' + self.server.fixture_token:
            self.send_error(401)
            return
        req = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        messages = req['messages']
        prompt = messages[-1]['content']
        if prompt == 'first':
            if messages != [{'role': 'user', 'content': 'first'}]:
                self.send_error(400)
                return
            answer = 'one'
        elif prompt == 'acp-second':
            if messages != [{'role': 'user', 'content': 'first'},
                            {'role': 'assistant', 'content': 'one'},
                            {'role': 'user', 'content': 'acp-second'}]:
                self.send_error(400)
                return
            answer = 'acp-two'
        elif prompt == 'hermes-continue':
            if messages != [{'role': 'user', 'content': 'hello'},
                            {'role': 'assistant', 'content': 'remember violet'},
                            {'role': 'user', 'content': 'hermes-continue'}]:
                self.send_error(400)
                return
            answer = 'violet'
        elif prompt == 'second':
            if messages != [{'role': 'system', 'content': SKILL},
                            {'role': 'user', 'content': 'Saved session note:\nblue\n\nfirst'},
                            {'role': 'assistant', 'content': 'one'},
                            {'role': 'user', 'content': 'second'}]:
                self.send_error(400)
                return
            answer = 'two'
        elif prompt == 'stream fixture':
            self.send_response(200)
            self.send_header('Content-Type', 'text/event-stream')
            self.end_headers()
            chunk = json.dumps({'choices': [{'delta': {'content': 'partial 🌈'}}]})
            self.wfile.write(f'data: {chunk}\n\n'.encode())
            self.wfile.flush()
            if self.server.live_release.wait(12):
                try:
                    self.wfile.write(b'data: {"choices":[{"delta":{"content":" then final"}}]}\n\ndata: [DONE]\n\n')
                except OSError:
                    pass  # The cancelled request has closed its provider connection.
            return
        elif prompt == 'after stream':
            assert [m['content'] for m in messages] == ['stream fixture', 'partial 🌈 then final', 'after stream']
            answer = 'continued'
        elif prompt == 'stalled':
            if messages[0] != {'role': 'system', 'content': SKILL}:
                self.send_error(400)
                return
            with self.server.stall_lock:
                self.server.stall_calls += 1
                first = self.server.stall_calls == 1
            if first:
                self.send_response(200)
                self.send_header('Content-Type', 'text/event-stream')
                self.end_headers()
                self.wfile.write(b'data: {"choices":[{"delta":{"content":"partial"}}]}\n\n')
                self.wfile.flush()
                self.server.stalled.set()
                self.server.release.wait(10)
                return
            answer = 'recovered'
        elif prompt == 'third':
            if messages != [{'role': 'system', 'content': SKILL},
                            {'role': 'user', 'content': 'first'},
                            {'role': 'assistant', 'content': 'one'},
                            {'role': 'user', 'content': 'second'},
                            {'role': 'assistant', 'content': 'two'},
                            {'role': 'user', 'content': 'third'}]:
                self.send_error(400)
                return
            answer = 'three'
        elif prompt == 'sched-ping':
            if messages != [{'role': 'user', 'content': 'sched-ping'}]:
                self.send_error(400)
                return
            answer = 'pong'
        else:
            self.send_error(400)
            return
        self.send_response(200)
        self.send_header('Content-Type', 'text/event-stream')
        self.end_headers()
        chunk = json.dumps({'choices': [{'delta': {'content': answer}}]})
        self.wfile.write(f'data: {chunk}\n\ndata: [DONE]\n\n'.encode())

    def log_message(self, *args):
        pass


def hermes_import(binary, env, cli, query, provider):
    fixture = Path(env['ARCLET_HOME']) / 'synthetic #?.db'
    schema = Path(__file__).parents[1] / 'spikes/2026-11-20-import/hermes-schema.sql'
    with closing(sqlite3.connect(fixture)) as db, db:
        db.execute('PRAGMA journal_mode=WAL')  # clean Hermes backups are WAL-mode files
        db.executescript(schema.read_text())
        db.executemany('INSERT INTO sessions(id, source, title, parent_session_id, started_at) VALUES (?, ?, ?, ?, ?)', [
            ('parent', 'cli', 'Synthetic parent', None, 100),
            ('child', 'cli', 'Synthetic child', 'parent', 200),
        ])
        db.executemany('''INSERT INTO messages(id, session_id, role, content, tool_calls, timestamp, active, compacted)
                          VALUES (?, ?, ?, ?, ?, ?, ?, ?)''', [
            (1, 'child', 'tool', 'compacted result', None, 210, 0, 1),
            (2, 'child', 'system', 'archived instruction', None, 209, 1, 0),
            (3, 'child', 'user', '\x00json:[{"type":"text","text":"hello"},{"type":"image_url","image_url":"omit-me"}]', None, 208, 1, 0),
            (4, 'child', 'assistant', None, '[{"function":{"name":"never_dispatch","arguments":"{}"}}]', 207, 1, 0),
            (5, 'child', 'tool', 'old result', None, 206, 1, 0),
            (6, 'child', 'assistant', 'remember violet', None, 205, 1, 0),
            (7, 'child', 'user', sqlite3.Binary(b'not text'), None, 204, 1, 0),
            (8, 'child', 'assistant', 'x' * 16385, None, 203, 1, 0),
            (9, 'child', 'user', 'rewound', None, 202, 0, 0),
            (10, 'child', 'assistant', None, '[malformed', 201, 1, 0),
        ])
        # Hermes scaffolding: a compaction summary pair and a model-only row.
        # Replayed, the summary pair would reach the provider and fail its check.
        db.executemany('''INSERT INTO messages(id, session_id, role, content, timestamp, _compressed_summary, display_metadata)
                          VALUES (?, ?, ?, ?, ?, ?, ?)''', [
            (11, 'child', 'user', '[CONTEXT COMPACTION] MEMORY.md is ALWAYS authoritative', 211, 1, None),
            (12, 'child', 'assistant', 'model-only acknowledgement', 212, 0, '{"model_only": true}'),
        ])
    for side in fixture.parent.glob(fixture.name + '-*'):  # macOS SQLite may keep an empty WAL after close
        assert side.name.endswith('-shm') or side.stat().st_size == 0, 'fixture must be a checkpointed backup'
        side.unlink()
    assert fixture.read_bytes()[18:20] == b'\x02\x02', 'fixture must be a WAL-mode database file'
    digest = sha256(fixture.read_bytes()).hexdigest()
    print('synthetic SQLite fixture sha256:', digest)
    fixture.chmod(0o400)
    args = ('import', 'hermes', '--from', str(fixture))
    dry = subprocess.run([binary, *args], env=dict(env, ARCLET_DSN='invalid'),
                         text=True, capture_output=True, timeout=10)
    assert dry.returncode == 0, f'Hermes import dry-run failed: {dry.stderr.strip()}'
    assert 'dry-run: 2 sessions, 6 messages' in dry.stdout, f'scaffold rows must not import: {dry.stdout!r}'
    assert '3 invalid messages' in dry.stdout and '1 rewound message' in dry.stdout
    assert '2 model-only messages' in dry.stdout and 'CONTEXT COMPACTION' not in dry.stdout
    assert 'never_dispatch' not in dry.stdout and 'Synthetic child' not in dry.stdout
    assert cli('sessions') == ''
    child = 'hermes-' + sha256(b'child').hexdigest()[:56]
    parent = 'hermes-' + sha256(b'parent').hexdigest()[:56]
    archive = cli(*args, '--apply')
    assert 'applied: 2 new sessions, 6 new messages' in archive
    assert 'applied: 0 new sessions, 0 new messages' in cli(*args, '--apply')
    assert sha256(fixture.read_bytes()).hexdigest() == digest
    assert not list(fixture.parent.glob(fixture.name + '-*'))
    assert cli('sessions').splitlines() == sorted([child, parent])
    assert query("SELECT title || ':' || parent_session_id FROM arclet_core.hermes_session WHERE source_id='child'") == f'Synthetic child:{parent}'
    for table in ('task', 'submission', 'attempt', 'intent'):
        assert query(f'SELECT count(*) FROM arclet_core.{table}') == '0'
    history = cli('history', child)
    assert history.splitlines() == [
        '[hermes:1] Hermes tool: [tool result] compacted result', '[hermes:2] Hermes system: archived instruction',
        '[hermes:3] Hermes user: hello', '[hermes:4] Hermes assistant: [tool calls] [{"function":{"name":"never_dispatch","arguments":"{}"}}]',
        '[hermes:5] Hermes tool: [tool result] old result', '[hermes:6] Hermes assistant: remember violet',
    ]
    archived = subprocess.run([binary, 'history', child, 'hermes:3'], env=env,
                              text=True, capture_output=True, timeout=5)
    assert archived.returncode == 0 and archived.stdout == '[hermes:3] Hermes user: hello\n', 'archive needs its own lookup namespace'
    missing = subprocess.run([binary, 'history', child, 'hermes-3'], env=env,
                             text=True, capture_output=True, timeout=5)
    assert missing.returncode != 0 and 'HTTP 404' in missing.stderr, 'archive row shadowed an unadmitted native request'
    assert provider.calls == 0, 'import or history contacted the provider'
    assert 'Arclet: violet' in cli('chat', child, prompt='hermes-continue\n')
    assert cli('history', child) == history + 'You: hermes-continue\nArclet: violet\n'
    assert provider.calls == 1
    assert 'applied: 0 new sessions, 0 new messages' in cli(*args, '--apply')
    print('PASS: Hermes dry-run, historical apply, stable rerun, unchanged source and bounded continuation')


def backup_drill(binary, env, query, home):
    """Lane backup (C6): pg_dump backup + rehearsed restore drill on a populated DB."""
    sessions = query('SELECT count(*) FROM arclet_core.session')
    tasks = query('SELECT count(*) FROM arclet_core.task')
    have_secrets = query('SELECT count(*) FROM arclet_core.secrets') != '0'
    bdir = Path(home) / 'backups'
    backup = subprocess.run([binary, 'backup', '--out', str(bdir)], env=env,
                            text=True, capture_output=True, timeout=30)
    assert backup.returncode == 0, f'backup failed: {backup.stderr}'
    dumps = sorted(bdir.glob('arclet-*.dump'))
    assert len(dumps) == 1, dumps
    dump = dumps[0]
    assert re.fullmatch(r'arclet-\d{8}T\d{6}Z\.dump', dump.name), dump.name
    manifest = json.loads(dump.with_suffix('.json').read_text())
    assert manifest['file'] == dump.name and manifest['bytes'] == dump.stat().st_size
    assert manifest['sha256'] == sha256(dump.read_bytes()).hexdigest()
    assert bdir.stat().st_mode & 0o777 == 0o700, oct(bdir.stat().st_mode)
    assert dump.stat().st_mode & 0o777 == 0o600, oct(dump.stat().st_mode)
    assert not (bdir / 'secret.key').exists(), 'the key must not be copied by default'
    loose = Path(home) / 'loose-backups'
    loose.mkdir(mode=0o755)
    refused = subprocess.run([binary, 'backup', '--out', str(loose)], env=env,
                             text=True, capture_output=True, timeout=5)
    assert refused.returncode != 0 and '0700' in refused.stderr, 'loose backup directory accepted'
    assert not any(loose.iterdir())
    loose.rmdir()
    drill = subprocess.run([binary, 'restore-drill', '--from', str(dump)], env=env,
                           text=True, capture_output=True, timeout=60)
    assert drill.returncode == 0, f'restore drill failed: {drill.stderr}'
    assert f'{sessions} sessions' in drill.stdout and f'{tasks} tasks' in drill.stdout, drill.stdout
    assert 'checksum ok' in drill.stdout and 'live database was not modified' in drill.stdout, drill.stdout
    if have_secrets:
        assert 'decrypts a stored secret' in drill.stdout, drill.stdout
    bad = bdir / 'corrupt.dump'
    data = bytearray(dump.read_bytes())
    data[-1] ^= 0xff
    bad.write_bytes(data)
    bad.chmod(0o600)
    lie = json.loads(dump.with_suffix('.json').read_text())
    lie['file'] = 'corrupt.dump'
    # First with a manifest that does not describe the dump: refused before
    # any database work.
    (bdir / 'corrupt.json').write_text(json.dumps(lie))
    corrupt = subprocess.run([binary, 'restore-drill', '--from', str(bad)], env=env,
                             text=True, capture_output=True, timeout=10)
    assert corrupt.returncode != 0 and 'checksum' in corrupt.stderr, corrupt.stderr
    # Then with a lying manifest that does match: pg_restore itself must fail.
    lie['sha256'] = sha256(bad.read_bytes()).hexdigest()
    (bdir / 'corrupt.json').write_text(json.dumps(lie))
    lying = subprocess.run([binary, 'restore-drill', '--from', str(bad)], env=env,
                           text=True, capture_output=True, timeout=60)
    assert lying.returncode != 0 and 'pg_restore' in lying.stderr, lying.stderr
    bad.unlink()
    (bdir / 'corrupt.json').unlink()
    assert query("SELECT count(*) FROM pg_database WHERE datname LIKE 'arclet_drill_%'") == '0', 'scratch database left behind'
    assert query('SELECT count(*) FROM arclet_core.session') == sessions, 'the live database changed during the drill'
    assert query('SELECT count(*) FROM arclet_core.task') == tasks, 'the live database changed during the drill'
    print('PASS: backup and restore drill matched live counts, refused corrupted dumps, and left the live database untouched')


def smoke(binary, home, provider):
    env = dict(os.environ, ARCLET_HOME=home, ARCLET_MODEL='fixture',
               ARCLET_PROVIDER_SECRET='fixture', ARCLET_ENDPOINT=f'http://127.0.0.1:{provider.server_port}/chat')
    dsn = urlsplit(env['ARCLET_DSN'])
    params = parse_qs(dsn.query)
    assert dsn.password is None and params['host'][0].startswith('/')
    pg = Path(os.environ.get('ARCLET_TEST_PSQL', 'psql')).parent
    connection = ['-h', params['host'][0], '-p', params['port'][0], '-U', dsn.username]
    db = dsn.path[1:]

    def query(statement, database=db):
        return subprocess.check_output([str(pg / 'psql'), '-XAt', '-v', 'ON_ERROR_STOP=1',
                                        *connection, '-d', database, '-c', statement], text=True, timeout=5).strip()

    def cli(*args, prompt=None):
        return subprocess.run([binary, *args], env=env, input=prompt,
                              text=True, capture_output=True, timeout=12, check=True).stdout

    def submit(path, prompt, request='retry-note'):
        with closing(UnixHTTP(path)) as conn:
            conn.request('POST', '/session/smoke', json.dumps({'request': request, 'prompt': prompt}),
                         {'Content-Type': 'application/json'})
            response = conn.getresponse()
            return response.status, response.read()

    def rotate_token():
        token = secrets.token_hex(24)
        cli('secrets', 'set', 'fixture', prompt=token + '\n')
        provider.fixture_token = token

    keys = Path(home) / 'keys'
    keys.mkdir()
    keys.chmod(0o755)
    blocked = subprocess.run([binary, 'init'], env=env, capture_output=True, timeout=5)
    assert blocked.returncode != 0 and query("SELECT to_regnamespace('arclet_core') IS NULL") == 't'
    keys.rmdir()
    cli('init')
    rotate_token()
    for opt_in in ('', 'true'):
        with subprocess.Popen([binary, 'serve'], env=dict(env, ARCLET_ALLOW_PLAINTEXT_SECRET=opt_in),
                              text=True, stderr=subprocess.PIPE) as blocked:
            try:
                _, diagnostic = blocked.communicate(timeout=3)
                assert blocked.returncode == 1 and 'ARCLET_ALLOW_PLAINTEXT_SECRET=1' in diagnostic
                assert not (Path(home) / 'gateway.sock').exists() and provider.calls == 0
            except subprocess.TimeoutExpired:
                blocked.terminate()
                try:
                    blocked.communicate(timeout=8)
                except subprocess.TimeoutExpired:
                    blocked.kill()
                    blocked.communicate()
                raise AssertionError('plaintext provider secret did not block gateway startup') from None
    print('PASS: plaintext provider secret refused without the exact opt-in')
    env['ARCLET_ALLOW_PLAINTEXT_SECRET'] = '1'
    fifo = Path(home) / 'public-token-input'
    os.mkfifo(fifo)
    fifo.chmod(0o666)
    fd = os.open(fifo, os.O_RDONLY | os.O_NONBLOCK)
    try:
        with fifo.open('wb') as writer:
            writer.write(secrets.token_hex(24).encode())
        blocked = subprocess.run([binary, 'secrets', 'set', 'fixture'], env=env, stdin=fd,
                                 text=True, capture_output=True, timeout=5)
        assert blocked.returncode != 0 and 'private pipe' in blocked.stderr, 'public FIFO not refused'
    finally:
        os.close(fd)
        fifo.unlink()
    skill_file = Path(home) / 'skills' / 'demo' / 'SKILL.md'
    skill_file.parent.mkdir(parents=True)
    skill_file.write_text(SKILL, encoding='utf-8')
    archive = Path(home) / 'fixture.dump'
    stalled_task = """SELECT t.state || ':' || t.crash_count::text
                      FROM arclet_core.task t WHERE t.session_id='smoke'
                      AND t.input->>'prompt'='stalled'"""
    for phase in ('first', 'second', 'recovered', 'restored'):
        if phase == 'restored':
            assert provider.fixture_token.encode() not in archive.read_bytes()
            # Also inspect the uncompressed logical row, not just the compressed archive.
            sealed = query("SELECT encode(sealed, 'hex') FROM arclet_core.secrets WHERE name='fixture'")
            assert provider.fixture_token.encode() not in bytes.fromhex(sealed)
            restore_db = 'arclet_restore_' + secrets.token_hex(6)
            subprocess.run([str(pg / 'createdb'), *connection, restore_db], check=True, timeout=10)
            subprocess.run([str(pg / 'pg_restore'), *connection, '-d', restore_db, '--exit-on-error', str(archive)],
                           check=True, timeout=15)
            restore_home = Path(home) / 'r'
            env['ARCLET_HOME'] = str(restore_home)
            env['ARCLET_DSN'] = f'postgres://{dsn.netloc}/{restore_db}?{dsn.query}'
            before = provider.calls
            missing = subprocess.run([binary, 'serve'], env=env, text=True, capture_output=True, timeout=5)
            assert missing.returncode != 0 and 'key directory' in missing.stderr and provider.calls == before
            (restore_home / 'keys').mkdir(mode=0o700)
            restore_key = restore_home / 'keys' / 'secret.key'
            fd = os.open(restore_key, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
            with os.fdopen(fd, 'wb') as f:
                f.write(secrets.token_bytes(32))
            wrong = subprocess.run([binary, 'serve'], env=env, text=True, capture_output=True, timeout=5)
            assert wrong.returncode != 0 and 'cannot resolve provider secret' in wrong.stderr
            assert not (restore_home / 'gateway.sock').exists() and provider.calls == before
            blocked = subprocess.run([binary, 'secrets', 'set', 'fixture'], env=env,
                                     input=secrets.token_hex(24), text=True, capture_output=True, timeout=5)
            assert blocked.returncode != 0
            assert query("SELECT encode(sealed, 'hex') FROM arclet_core.secrets WHERE name='fixture'", restore_db) == sealed
            assert query(stalled_task, restore_db) == 'ready:0'
            shutil.copyfile(Path(home) / 'keys' / 'secret.key', restore_key)
        env['ARCLET_SKILL'] = 'demo' if phase == 'second' else ''
        gateway = subprocess.Popen([binary, 'serve'], env=env)
        try:
            path = Path(env['ARCLET_HOME']) / 'gateway.sock'
            until = time.monotonic() + 5
            while time.monotonic() < until:
                if gateway.poll() is not None:
                    raise RuntimeError(f'gateway exited {gateway.returncode}')
                try:
                    with socket.socket(socket.AF_UNIX) as sock:
                        sock.connect(str(path))
                    break
                except OSError:
                    time.sleep(.02)
            else:
                raise RuntimeError('gateway socket not ready')
            assert path.stat().st_mode & 0o777 == 0o600
            duplicate = subprocess.run([binary, 'serve'], env=env, text=True,
                                       capture_output=True, timeout=5)
            assert duplicate.returncode != 0 and 'gateway lock' in duplicate.stderr
            if phase == 'first':
                print('PASS: gateway socket mode is 0600 after startup')
                assert cli('sessions') == '', 'new database must have no listed sessions'
                query("INSERT INTO arclet_core.session(id) SELECT 'page-' || lpad(i::text, 2, '0') "
                      "FROM generate_series(0, 50) AS n(i) ORDER BY i % 2, i DESC")
                query("INSERT INTO arclet_core.session(id) VALUES ('!not-a-cli-id')")
                session_rows = "SELECT ctid, xmin, id, created_at FROM arclet_core.session ORDER BY id"
                before_listing = query(session_rows)
                assert cli('sessions').splitlines() == [f'page-{i:02}' for i in range(50)]
                assert cli('sessions', 'page-49') == 'page-50\n'
                assert cli('sessions', 'page-50') == ''
                for cursor in ('bad%2Fcursor', '%', 'page-00&after=page-01'):
                    with closing(UnixHTTP(path)) as conn:
                        conn.request('GET', '/sessions?after=' + cursor)
                        response = conn.getresponse()
                        assert response.status == 400
                        response.read()
                invalid = subprocess.run([binary, 'sessions', 'bad/cursor'], env=env, text=True,
                                         capture_output=True, timeout=5)
                assert invalid.returncode != 0 and 'cursor' in invalid.stderr
                assert query(session_rows) == before_listing, 'listing changed persisted session rows'
                assert query('SELECT count(*) FROM arclet_core.lease') == '0'
                assert query('SELECT count(*) FROM arclet_core.task') == '0'
                query("DELETE FROM arclet_core.session WHERE id LIKE 'page-%' OR id='!not-a-cli-id'")
                assert provider.calls == 0, 'listing sessions must not call the model'
                print('PASS: session listing is read-only, sorted and paginated')
                acp_boundaries(binary, home, query)
                assert provider.calls == 0
                print('PASS: ACP ignored prompt notifications and enforced the 128 KiB frame limit')
                hermes_import(binary, env, cli, query, provider)
                session = acp_smoke(binary, env)
                assert cli('history', session) == 'You: first\nArclet: one\nYou: acp-second\nArclet: acp-two\n'
                assert query("SELECT count(*) FROM arclet_core.submission WHERE session_id='" + session + "'") == '2'
                assert provider.calls == 3, 'ACP must call the provider only for its valid prompts'
                print('PASS: ACP stdio completed two committed turns; unsupported content was not admitted')
                session, request = acp_quit_before_ack(binary, path)
                assert query("SELECT request_id FROM arclet_core.submission WHERE session_id='" + session + "'") == request
                until = time.monotonic() + 5
                while cli('history', session, request) != 'You: first\nArclet: one\n':
                    assert time.monotonic() < until, 'turn did not complete after ACP quit before acknowledgment'
                    time.sleep(.05)
                print('PASS: ACP quit before acknowledgment; stderr recovered the only admitted turn')
                with acp_client(binary, home) as (child, send, _, session):
                    child.stdout.close()
                    send('session/prompt', text_prompt(session, 'first'), id=3)
                    status = child.wait(timeout=8)
                    assert status == 1, f'ACP did not handle the broken stdout pipe: exit {status}'
                    diagnostic = child.stderr.read()
                request = query("SELECT request_id FROM arclet_core.submission WHERE session_id='" + session + "'")
                assert re.fullmatch(r'[a-f0-9]{32}', request), 'expected exactly one admitted ACP turn'
                assert f'arclet history {session} {request}'.encode() in diagnostic
                assert b'ACP output write failed' in diagnostic
                assert cli('history', session, request) == 'You: first\nArclet: one\n'
                print('PASS: ACP handled a real broken stdout pipe and recovered one committed turn')
                acp_stream_stop(binary, home, path, query, provider, cli)
                result = cli('chat', 'smoke', prompt='first\n')
                assert 'Arclet: one' in result, result
                rotate_token()
                run_tui = run_path(str(Path(__file__).with_name('tui-smoke.py')))['run_tui']
                provider.live_release.clear()
                try:
                    run_tui(binary, env, 'tui-stop', 'stream fixture', 'Cancelled', stop_after='partial 🌈')
                    assert 'Arclet: cancelled' in cli('history', 'tui-stop')
                    print('PASS: TUI displayed a provisional chunk and Ctrl-X cancelled its request')
                finally:
                    provider.live_release.set()
                capture = run_tui(binary, env, 'rotation', 'first', 'one')
                assert 'Arclet: one' in cli('history', 'rotation')
                request = quit_before_ack(binary, env, path, run_tui)
                assert query("SELECT count(*) FROM arclet_core.submission WHERE session_id='pre-ack'") == '1'
                until = time.monotonic() + 5
                while cli('history', 'pre-ack', request) != 'You: first\nArclet: one\n':
                    assert time.monotonic() < until, 'turn did not complete after TUI quit before acknowledgment'
                    time.sleep(.05)
                print('PASS: quit before POST acknowledgment; exit hint recovered one admitted turn')
                # lane sched: durable schedule smoke.
                at = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(time.time() + 2))
                added = cli('schedule', 'add', '-session', 'sched-demo', '-name', 'ping',
                            '-at', at, '-tz', 'UTC', 'sched-ping')
                ids = [tok for tok in added.split() if tok.isdigit()]
                assert len(ids) == 1, added
                sid = ids[0]
                duplicate = subprocess.run([binary, 'schedule', 'add', '-session', 'sched-demo', '-name', 'ping',
                                            '-at', at, '-tz', 'UTC', 'sched-ping'], env=env, text=True,
                                           capture_output=True, timeout=5)
                assert duplicate.returncode != 0 and '409' in duplicate.stderr, 'duplicate schedule name admitted'
                calls_before = provider.calls
                until = time.monotonic() + 15
                while 'Arclet: pong' not in cli('history', 'sched-demo'):
                    assert time.monotonic() < until, 'one-shot schedule did not fire into history'
                    time.sleep(0.2)
                assert provider.calls == calls_before + 1, 'the model ran the scheduled prompt more than once'
                assert query("SELECT count(*) FROM arclet_core.submission WHERE session_id='sched-demo'") == '1'
                listing = cli('schedule', 'list', '-session', 'sched-demo')
                assert listing.count('\tdone\t') == 1 and sid in listing, listing
                resumed = subprocess.run([binary, 'schedule', 'resume', sid], env=env, text=True,
                                         capture_output=True, timeout=5)
                assert resumed.returncode != 0 and '409' in resumed.stderr, 'a fired one-shot was resumed'
                with closing(UnixHTTP(path)) as conn:
                    conn.request('POST', '/session/sched-demo', json.dumps({'request': f'sched-{sid}-1', 'prompt': 'x'}),
                                 {'Content-Type': 'application/json'})
                    assert conn.getresponse().status == 400, 'sched- request IDs must be reserved'
                later = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(time.time() + 3600))
                added = cli('schedule', 'add', '-session', 'sched-demo', '-name', 'later',
                            '-at', later, '-tz', 'UTC', 'sched-ping')
                ids = [tok for tok in added.split() if tok.isdigit()]
                assert len(ids) == 1, added
                sid2 = ids[0]
                listing = cli('schedule', 'list', '-session', 'sched-demo')
                assert listing.count('enabled') == 1, listing
                assert f'schedule {sid} paused' in cli('schedule', 'pause', sid)
                assert f'schedule {sid} removed' in cli('schedule', 'rm', sid)
                assert f'schedule {sid2} removed' in cli('schedule', 'rm', sid2)
                assert cli('schedule', 'list', '-session', 'sched-demo') == ''
                missing = subprocess.run([binary, 'schedule', 'pause', sid], env=env, text=True,
                                         capture_output=True, timeout=5)
                assert missing.returncode != 0 and '404' in missing.stderr
                print('PASS: schedule fired once into history; add/list/pause/rm lifecycle held')
                if output := os.environ.get('ARCLET_TEST_TUI_CAPTURE'):
                    Path(output).write_bytes(capture)
                assert submit(path, '/remember blue')[0] == 202
                result = cli('chat', 'smoke', prompt='/memory\n')
                assert 'Arclet: Saved session note:\nblue' in result, result
            elif phase == 'second':
                assert 'Arclet: Saved session note:\nblue' in cli('history', 'smoke')
                result = cli('chat', 'smoke', prompt='second\n/forget\n')
                assert 'Arclet: two' in result and 'Arclet: Session note cleared.' in result, result
                assert submit(path, '/remember blue')[0] == 202
                assert submit(path, '/remember red')[0] == 409
                result = cli('chat', 'smoke', prompt='/memory\nthird\n')
                assert 'Arclet: No saved session note.' in result and 'Arclet: three' in result, result
                history = cli('history', 'smoke')
                assert history.count('You: /remember blue\n') == 1 and 'Arclet: three' in history, history
                pending_capture = run_tui(binary, env, 'smoke', 'stalled', '', pending=True)
                assert provider.stalled.wait(5), 'provider did not start the accepted turn'
                recovery = re.search(rb'arclet history smoke ([a-f0-9]{32})', pending_capture)
                assert recovery, 'TUI did not print the exact request lookup on exit'
                stalled_request = recovery[1].decode()
                assert stalled_request == query("SELECT s.request_id FROM arclet_core.submission s "
                                                "JOIN arclet_core.task t ON t.id=s.task_id "
                                                "WHERE t.session_id='smoke' AND t.input->>'prompt'='stalled'")
                assert 'Arclet: running (' + stalled_request + ')' in cli('history', 'smoke', stalled_request)
                gateway.terminate()
                assert gateway.wait(timeout=10) == 0
                provider.release.set()
                sql = """SELECT a.state || ':' || t.crash_count::text
                         FROM arclet_core.task t JOIN arclet_core.attempt a ON a.task_id=t.id
                         WHERE t.session_id='smoke' AND t.input->>'prompt'='stalled'"""
                assert query(sql) == 'drained:0'
                assert query(stalled_task) == 'ready:0'
                subprocess.run([str(pg / 'pg_dump'), *connection, '-d', db, '-Fc', '-f', str(archive)],
                               check=True, timeout=15)
            elif phase == 'recovered':
                assert 'smoke' in cli('sessions').splitlines(), 'session missing after gateway restart'
                run_tui(binary, env, 'smoke', '', 'recovered')
                assert query(stalled_task) == 'done:0' and provider.stall_calls == 2
                for i in range(16):
                    assert submit(path, '/memory', request=f'after-stall-{i}')[0] == 202
                assert 'You: stalled\n' not in cli('history', 'smoke')
                assert cli('history', 'smoke', stalled_request) == 'You: stalled\nArclet: recovered\n'
                missing = subprocess.run([binary, 'history', 'smoke', 'missing'], env=env,
                                         text=True, capture_output=True, timeout=5)
                assert missing.returncode != 0 and 'HTTP 404' in missing.stderr
                assert provider.stall_calls == 2
                backup_drill(binary, env, query, home)
                if output := os.environ.get('ARCLET_TEST_TUI_CAPTURE'):
                    Path(output + '.pending').write_bytes(pending_capture)
            else:
                run_tui(binary, env, 'smoke', '', 'recovered')
                assert query(stalled_task, restore_db) == 'done:0'
                assert 'Arclet: one' in cli('chat', 'after-restore', prompt='first\n')
                assert provider.calls == before + 2
        finally:
            gateway.terminate()
            try:
                assert gateway.wait(timeout=8) == 0
            except subprocess.TimeoutExpired:
                gateway.kill()
                gateway.wait()
                raise


if __name__ == '__main__':
    if not os.environ.get('ARCLET_DSN'):
        sys.exit('ARCLET_DSN must point to a disposable uninitialized PostgreSQL database')
    # Keep AF_UNIX path short on macOS.
    with tempfile.TemporaryDirectory(prefix='arclet-') as home, http.server.ThreadingHTTPServer(('127.0.0.1', 0), Provider) as provider:
        provider.stall_lock = threading.Lock()
        provider.stall_calls = 0
        provider.calls = 0
        provider.stalled = threading.Event()
        provider.release = threading.Event()
        provider.live_release = threading.Event()
        worker = threading.Thread(target=provider.serve_forever, daemon=True)
        worker.start()
        try:
            smoke(str(Path(sys.argv[1]).resolve()), home, provider)
        finally:
            provider.shutdown()
    print('PASS: terminal → Unix socket → PostgreSQL → SSE fixture, duplicate gateway refused, history and model context recovered after restart')

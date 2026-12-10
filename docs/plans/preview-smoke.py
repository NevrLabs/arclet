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
            if re.fullmatch(r'/session/[A-Za-z0-9_-]{1,64}/approval-mode', self.path):
                with closing(UnixHTTP(gateway_path)) as conn:
                    conn.request('GET', self.path)
                    response = conn.getresponse()
                    self.send_response(response.status)
                    self.end_headers()
                    self.wfile.write(response.read())
                return
            if self.path != '/session/pre-ack':
                self.send_error(404)
                return
            self.send_response(200)
            self.end_headers()
            self.wfile.write(b'[]')

        def do_POST(self):
            assert re.fullmatch(r'/session/[A-Za-z0-9_-]{1,64}(/workspace)?', self.path)
            body = self.rfile.read(int(self.headers['Content-Length']))
            if self.path.endswith('/workspace'):
                with closing(UnixHTTP(gateway_path)) as conn:
                    conn.request('POST', self.path, body, {'Content-Type': 'application/json'})
                    response = conn.getresponse()
                    payload = response.read()
                    self.send_response(response.status)
                    self.end_headers()
                    self.wfile.write(payload)
                return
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
def acp_client(binary, home, open_session=True):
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
            caps = hello['result']['agentCapabilities']
            assert caps.get('loadSession') is True, 'ACP does not advertise session/load'
            assert caps['sessionCapabilities']['list'] == {}
            session = None
            if open_session:
                opened, updates = call(2, 'session/new', {'cwd': home, 'mcpServers': []})
                session = opened['result']['sessionId']
                assert re.fullmatch(r'[a-f0-9]{32}', session)
                assert [u['update']['sessionUpdate'] for u in updates] == ['available_commands_update'], updates
                assert updates[0]['update']['availableCommands'] == [
                    {'description': 'Show Arclet session status', 'name': 'status'}], updates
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


def acp_transcript(updates):
    """Client-rendered transcript chunks, without session advisories."""
    return [u for u in updates if u['update']['sessionUpdate'] in ('user_message_chunk', 'agent_message_chunk')]


def acp_text(session, updates):
    for params in acp_transcript(updates):
        assert params['sessionId'] == session
        assert params['update']['sessionUpdate'] == 'agent_message_chunk'
        assert params['update']['content']['type'] == 'text'
    return ''.join(params['update']['content']['text'] for params in acp_transcript(updates))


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
            if params['update']['sessionUpdate'] != 'agent_message_chunk':
                return
            if not provider.live_release.is_set():
                check_live(params)
                provider.live_release.set()

        provider.live_release.clear()
        try:
            done, chunks = call(3, 'session/prompt', text_prompt(session, 'stream fixture'), release)
            assert acp_text(session, chunks) == 'partial 🌈 then final'
            assert len(acp_transcript(chunks)) == 2 and done['result']['stopReason'] == 'end_turn'
            request = done['result']['_meta']['arclet.dev/turn']['requestId']
            finished = f'/session/{session}/{request}'
            assert operation('POST', finished + '/cancel') == operation('GET', finished)
            assert cli('cancel', session, request) == 'You: stream fixture\nArclet: partial 🌈 then final\n'
            print('PASS: ACP streamed ordered Unicode deltas before end_turn; cancel after commit was a no-op')
            provider.live_release.clear()
            sent = False

            def stop(params):
                nonlocal sent
                if params['update']['sessionUpdate'] != 'agent_message_chunk':
                    return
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


def acp_load_smoke(binary, home, cli, provider):
    # Two model turns separated by enough CLI memory reads to cross both the
    # CLI's recent-history window and multiple ACP history pages.
    session = 'acp-cli-history'
    prompts = ['first'] + ['/memory'] * 16 + ['acp-second']
    replies = ['one'] + ['No saved session note.'] * 16 + ['acp-two']
    assert 'Arclet: acp-two' in cli('chat', session, prompt='\n'.join(prompts) + '\n')
    imported = 'hermes-' + sha256(b'child').hexdigest()[:56]
    imported_history = cli('history', imported).splitlines()
    assert len(imported_history) == 8 and all(row.startswith('[hermes:') for row in imported_history[:6])
    user, agent = 'user_message_chunk', 'agent_message_chunk'
    before = cli('sessions'), provider.calls
    with acp_client(binary, home, open_session=False) as (child, _, call, _):
        listed, updates = call(3, 'session/list', {'cwd': home})
        assert not updates and not listed['result'].get('nextCursor')
        assert [row['sessionId'] for row in listed['result']['sessions']] == before[0].splitlines()
        assert all(row['cwd'] == home for row in listed['result']['sessions'])
        for request, target, expected in (
            (4, session, [(role, text) for pair in zip(prompts, replies)
                          for role, text in zip((user, agent), pair)]),
            (5, imported, [(agent, line) for line in imported_history[:6]] +
             [(user, 'hermes-continue'), (agent, 'violet')]),
        ):
            loaded, updates = call(request, 'session/load', {'sessionId': target, 'cwd': home, 'mcpServers': []})
            assert loaded.get('result', {}).get('_meta') == {'arclet.dev/loadedSession': target}, loaded
            replayed = acp_transcript(updates)
            assert len({update['update']['messageId'] for update in replayed}) == len(expected)
            assert all(update['sessionId'] == target and update['update']['content']['type'] == 'text'
                       for update in replayed)
            assert [(update['update']['sessionUpdate'], update['update']['content']['text'])
                    for update in replayed] == expected, f'wrong ACP replay for {target}'
        refused, updates = call(6, 'session/load', {'sessionId': 'missing-acp-history', 'cwd': home})
        assert refused['error']['code'] == -32002 and not updates
        child.stdin.close()
        assert child.wait(timeout=5) == 0 and not child.stderr.read()
    assert (cli('sessions'), provider.calls) == before, 'ACP load/list created a session or contacted the model'
    print('PASS: ACP listed sessions and replayed all 18 CLI turns plus imported history once in order')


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
        assert query(f"SELECT workspace_binding->>'mode' FROM arclet_core.session WHERE id='{session}'") == 'default'
    # This particular fixture deliberately never admitted work. Remove its
    # bound session before the independent import test's empty-db control.
    query(f"DELETE FROM arclet_core.lease WHERE session_id='{session}'; "
          f"DELETE FROM arclet_core.session WHERE id='{session}'")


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
TOOL_CALLS = [{'id': 'call_read', 'type': 'function',
               'function': {'name': 'read_file', 'arguments': '{"path":"notes.txt"}'}},
              {'id': 'call_escape', 'type': 'function',
               'function': {'name': 'read_file', 'arguments': '{"path":"../outside.txt"}'}}]


class Provider(http.server.BaseHTTPRequestHandler):
    def sse(self, *chunks):
        self.send_response(200)
        self.send_header('Content-Type', 'text/event-stream')
        self.end_headers()
        self.wfile.write(b''.join(b'data: ' + json.dumps(c).encode() + b'\n\n' for c in chunks) + b'data: [DONE]\n\n')

    def tool_turn(self, req):
        """Step 1 asks for two reads (one escapes the workspace); step 2 must carry both results."""
        messages = req['messages']
        expected = ['edit_file', 'list_dir', 'read_file', 'search', 'session_read', 'session_send', 'session_start', 'update_plan', 'write_file']
        if sorted(t['function']['name'] for t in req.get('tools', [])) != expected:
            self.send_error(400)
            return
        if len(messages) == 1:
            # Split the first call's arguments across frames to exercise delta accumulation.
            self.sse({'choices': [{'delta': {'tool_calls': [{'index': 0, 'id': 'call_read', 'type': 'function',
                                                             'function': {'name': 'read_file', 'arguments': '{"path":'}}]}}]},
                     {'choices': [{'delta': {'tool_calls': [{'index': 0, 'function': {'arguments': '"notes.txt"}'}},
                                                            {'index': 1, 'id': 'call_escape', 'type': 'function',
                                                             'function': {'name': 'read_file',
                                                                          'arguments': '{"path":"../outside.txt"}'}}]}}]},
                     {'choices': [{'delta': {}, 'finish_reason': 'tool_calls'}]})
            return
        if (len(messages) != 4 or messages[:2] != [{'role': 'user', 'content': 'read-notes'},
                                                   {'role': 'assistant', 'content': '', 'tool_calls': TOOL_CALLS}]
                or [(m['role'], m.get('tool_call_id')) for m in messages[2:]] != [('tool', 'call_read'), ('tool', 'call_escape')]
                or 'amber' not in json.loads(messages[2]['content']).get('content', '')
                or 'error' not in json.loads(messages[3]['content']) or 'leak' in messages[3]['content']):
            self.send_error(400)
            return
        self.server.tool_results.append(messages[2:])
        self.sse({'choices': [{'delta': {'content': 'amber'}}]})

    def do_POST(self):
        self.server.calls += 1
        if self.headers.get('Authorization') != 'Bearer ' + self.server.fixture_token:
            self.send_error(401)
            return
        req = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        messages = req['messages']
        if messages[0] == {'role': 'user', 'content': 'read-notes'}:
            self.tool_turn(req)
            return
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


def doctor_upgrade(binary, env, db, query, snapshot_schema):
    home = Path(env['ARCLET_HOME'])
    path = home / 'gateway.sock'
    ledger = 'SELECT * FROM arclet_core.schema_version ORDER BY version'

    def populated_rows():
        rows = query('''SELECT jsonb_build_array(to_jsonb(s) - 'parent_id' - 'workspace_binding' - 'approval_mode', l, to_jsonb(t) - 'created_at', a, to_jsonb(sc) - 'destination_id')
            FROM arclet_core.session s JOIN arclet_core.lease l ON l.session_id=s.id
            JOIN arclet_core.task t ON t.session_id=s.id
            LEFT JOIN arclet_core.attempt a ON a.task_id=t.id
            JOIN arclet_core.schedule sc ON sc.session_id=s.id ORDER BY t.id''', db)
        return rows, query('SELECT last_value, is_called FROM arclet_core.task_id_seq', db)

    def cli(*args, code=0, input_text=None):
        result = subprocess.run([binary, *args], env=env, input=input_text,
                                text=True, capture_output=True, timeout=10)
        assert result.returncode == code, f'{args[0]}: expected exit {code}, got {result.returncode}'
        return result.stdout, result.stderr

    before = snapshot_schema(db), query(ledger, db), populated_rows()
    assert len(before[1].splitlines()) == 4 and len(before[2][0].splitlines()) == 2
    hint = 'run arclet migrate --plan, then arclet migrate'
    migration_dir = Path(__file__).resolve().parents[2] / 'internal/engine/migrations'
    pending = ['0005_task_created_at.sql', '0006_messaging.sql', '0007_context_event.sql', '0008_memory.sql', '0009_skill_selection.sql', '0010_definition_candidates.sql', '0011_session_search.sql', '0012_secret_origin.sql', '0013_session_model.sql', '0014_workspace_undo.sql', '0015_tool_source.sql', '0016_session_tool_rule.sql', '0017_session_children.sql', '0018_session_workspace.sql', '0019_session_approval_mode.sql', '0020_intent_approval_attribution.sql', '0021_context_estimate.sql', '0022_session_reasoning.sql', '0023_delivery_lineage.sql', '0024_workspace_abandoned.sql', '0025_workspace_patch.sql']
    expected_plan = ['apply ' + name for name in pending]
    plan, stderr = cli('migrate', '--plan')
    assert plan.splitlines() == expected_plan and not stderr, 'v4 plan did not list exactly the pending migrations'
    assert not list(home.iterdir())
    assert (snapshot_schema(db), query(ledger, db), populated_rows()) == before, 'plan wrote to v4'
    for args, code, expected in (
        ('doctor', 1, 'FAIL  schema: Arclet schema is not ready; ' + hint),
        ('serve', 1, hint),
        ('status', 1, 'gateway unavailable'),
    ):
        stdout, stderr = cli(args, code=code)
        assert expected in (stdout if args == 'doctor' else stderr), f'{args}: wrong diagnostic'
        assert env['ARCLET_DSN'] not in stdout + stderr, f'{args}: leaked DSN'
        assert not list(home.iterdir()), f'{args}: changed the install directory'
        assert (snapshot_schema(db), query(ledger, db), populated_rows()) == before, f'{args}: wrote to v4'
    print('PASS: populated v4 doctor/serve refused, status had no gateway, plan listed only the pending step; no writes')

    assert cli('migrate')[0].splitlines() == expected_plan
    expected_ledger = before[1] + ''.join(
        f'\n{version}|{sha256((migration_dir / name).read_bytes()).hexdigest()}'
        for version, name in enumerate(pending, 5)
    )
    assert query(ledger, db) == expected_ledger
    assert populated_rows() == before[2], 'migration changed old task/session/lease/attempt/schedule data or sequence'
    assert query("SELECT count(*) FROM arclet_core.session WHERE approval_mode='accept-edits'", db) == '1'
    assert query('SELECT count(created_at) FROM arclet_core.task', db) == '2'
    assert cli('migrate', '--plan')[0].splitlines() == ['Arclet schema is up to date']
    assert not list(home.iterdir()), 'migration wrote install files'

    # A v4 install already has a key; synthesize one without running `init`.
    keys = home / 'keys'
    keys.mkdir(mode=0o700)
    key = secrets.token_bytes(32)
    with os.fdopen(os.open(keys / 'secret.key', os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), 'wb') as f:
        f.write(key)
    token = secrets.token_hex(24)
    env.update(ARCLET_PROVIDER_SECRET='fixture', ARCLET_ALLOW_PLAINTEXT_SECRET='1')
    cli('secrets', 'set', 'fixture', '--origin', env['ARCLET_ENDPOINT'].removesuffix('/chat'), input_text=token + '\n')
    with subprocess.Popen([binary, 'serve'], env=env) as gateway:
        try:
            deadline = time.monotonic() + 5
            while True:
                assert gateway.poll() is None and time.monotonic() < deadline, 'upgraded gateway did not start'
                try:
                    with closing(UnixHTTP(path)) as conn:
                        conn.request('GET', '/status')
                        response = conn.getresponse()
                        raw = response.read().decode()
                        assert response.status == 200, f'/status returned HTTP {response.status}'
                    break
                except (FileNotFoundError, ConnectionRefusedError):
                    time.sleep(.02)
            report = json.loads(raw)
            assert report['sessions'] == report['running_attempts'] == report['enabled_schedules'] == 1
            assert report['tasks'] == {'ready': 1, 'running': 1} and report['oldest_ready_seconds'] >= 0
            doctor, stderr = cli('doctor')
            # Both optional sandbox tools are off; every other check is OK.
            lines = doctor.splitlines()
            assert sum(line.startswith('OFF   run_tests/') for line in lines) == 1
            assert lines.count('OFF   shell/config ARCLET_SHELL is not enabled') == 1
            assert lines.count('OK    redaction 0 stored value(s) under 8 bytes') == 1
            assert lines.count('OFF   teams_alerts ARCLET_TEAMS_ALERTS is not enabled') == 1
            assert len(lines) == 14 and sum(line.startswith('OK    ') for line in lines) == 11
            status, status_err = cli('status')
            assert 'tasks      ready 1, running 1' in status and 'attempts   1 running' in status
            for output in (raw, doctor + stderr, status + status_err):
                assert not any(value in output for value in (env['ARCLET_DSN'], token, key.hex(),
                                                              'v4-private-prompt', 'v4-private-session')), 'diagnostics leaked fixture data'
        finally:
            gateway.terminate()
            try:
                assert gateway.wait(timeout=8) == 0
            except subprocess.TimeoutExpired:
                gateway.kill()
                gateway.wait()
                raise
    print('PASS: explicit v4 upgrade preserved data and issued checksums; /status, CLI and doctor passed without disclosures')


def backup_readiness(binary, env, query, db, current):
    """Run only against the gate's disposable, quiescent source database."""
    inventory = 'SELECT datname FROM pg_database ORDER BY datname'
    rows = """SELECT jsonb_build_array(
      (SELECT jsonb_agg(to_jsonb(s) ORDER BY s.id) FROM arclet_core.session s),
      (SELECT jsonb_agg(to_jsonb(t) ORDER BY t.id) FROM arclet_core.task t),
      (SELECT jsonb_agg(to_jsonb(v) ORDER BY v.version) FROM arclet_core.schema_version v),
      (SELECT jsonb_agg(to_jsonb(k) ORDER BY k.name) FROM arclet_core.secrets k))"""
    before = query(inventory, 'postgres'), query(rows, db)
    failures = []
    with tempfile.TemporaryDirectory(prefix='arclet-backup-') as tmp:
        root = Path(tmp)
        backups = root / 'backups'

        def call(*args, **override):
            return subprocess.run([binary, *args], env=dict(env, **override), text=True,
                                  capture_output=True, timeout=30)

        result = call('backup', '--out', str(backups))
        assert result.returncode == 0, ('backup failed', result.stderr)
        (published,) = backups.iterdir()
        assert re.fullmatch(r'arclet-\d{8}T\d{6}Z', published.name)
        dump = published / (published.name + '.dump')
        manifest = dump.with_suffix('.json')
        assert set(published.iterdir()) == {dump, manifest}
        for path, mode in ((backups, 0o700), (published, 0o700), (dump, 0o600), (manifest, 0o600)):
            assert path.stat().st_mode & 0o777 == mode
        record = json.loads(manifest.read_text())
        digest = sha256(dump.read_bytes()).hexdigest()
        assert (record['file'], record['bytes'], record['sha256']) == (dump.name, dump.stat().st_size, digest)

        def drill(path, home=env['ARCLET_HOME']):
            result = call('restore-drill', '--from', str(path), ARCLET_HOME=str(home))
            assert (query(inventory, 'postgres'), query(rows, db)) == before, 'drill changed source or leaked a database'
            return result

        def refused(result, diagnostic):
            return result.returncode == 1 and diagnostic in result.stderr and 'snapshot ready' not in result.stdout

        if not current:
            result = drill(dump)
            if not refused(result, 'Arclet schema is not ready'):
                assert result.returncode == 0 and 'scratch database dropped' in result.stdout, 'v4 archive did not restore'
                failures.append('v4 restored but was not refused by A7 readiness')
            return failures

        result = drill(dump)
        assert result.returncode == 0 and 'decrypts a stored secret' in result.stdout, 'paired-key v13 restore failed'
        schema_v = query('SELECT max(version) FROM arclet_core.schema_version', db)
        if f'snapshot ready: schema v{schema_v}, sha256 {digest}' not in result.stdout:
            actual = next((l for l in result.stdout.splitlines() if 'snapshot ready' in l), '<no snapshot-ready line>')
            failures.append(f'paired-key v13 did not report the verified snapshot (smoke digest {digest}, schema v{schema_v}): {actual}')
        else:
            assert result.stdout.index('scratch database dropped') < result.stdout.index('snapshot ready')

        other = root / 'other'
        other.mkdir(mode=0o700)
        result = drill(dump, other)
        if not refused(result, 'install key unavailable'):
            assert result.returncode == 0 and 'scratch database dropped' in result.stdout, 'missing-key drill failed unexpectedly'
            failures.append('populated v13 accepted a missing key')
        (other / 'keys').mkdir(mode=0o700)
        wrong = other / 'keys' / 'secret.key'
        with os.fdopen(os.open(wrong, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), 'wb') as f:
            f.write(secrets.token_bytes(32))
        assert refused(drill(dump, other), 'did not decrypt')

        bad = root / 'bad.dump'
        bad.write_bytes(b'not a PostgreSQL archive')
        bad_manifest = bad.with_suffix('.json')
        record.update(file=bad.name, bytes=bad.stat().st_size)
        bad_manifest.write_text(json.dumps(record))
        assert refused(drill(bad), 'checksum mismatch')
        record['sha256'] = sha256(bad.read_bytes()).hexdigest()
        bad_manifest.write_text(json.dumps(record))
        assert refused(drill(bad), 'pg_restore failed')
    return failures


def migration_smoke(binary, home, pg, connection, dsn, query, mode=None):
    root = Path(__file__).resolve().parents[2]
    fixture = (root / 'docs/spikes/2026-11-21-migrate/pre-ledger.sql').read_text()
    base, schedules, archive, hardening = re.split(r'^-- lane: ', fixture, flags=re.M)
    blocks = [block.split('\n', 1)[1] for block in (schedules, archive, hardening)]
    catalog = (root / 'internal/engine/migrations/catalog.sql').read_text()
    ledger = 'arclet_core.schema_version'
    prefix = 'a7_' + secrets.token_hex(4)
    databases = []

    def create(suffix):
        db = prefix + '_' + suffix
        subprocess.run([str(pg / 'createdb'), *connection, db], check=True, timeout=5)
        databases.append(db)
        return db

    def command(db, *args):
        # No provider credential is needed. Successful serve must not block this fixture.
        env = dict(os.environ, ARCLET_DSN=f'postgres://{dsn.netloc}/{db}?{dsn.query}', ARCLET_HOME=home,
                   ARCLET_ENDPOINT='http://127.0.0.1:1/chat', ARCLET_MODEL='migration-fixture', ARCLET_PROVIDER_SECRET='')
        return subprocess.run([binary, *args], env=env, text=True, capture_output=True, timeout=15)

    def run(db, *args, refusal=None):
        result = command(db, *args)
        if refusal:
            assert result.returncode == 1 and refusal in result.stderr, (args, result.stderr)
            assert not (Path(home) / 'gateway.sock').exists()
        else:
            assert result.returncode == 0, (args, result.stderr)
        return result.stdout

    def seed(db, mask):
        query(base + ''.join(block for i, block in enumerate(blocks) if mask & (1 << i)), db)

    def fingerprint(db):
        return query('SET search_path = pg_catalog;' + catalog, db)

    def dump(db):
        result = subprocess.check_output([str(pg / 'pg_dump'), *connection, '-d', db,
                                          '--schema-only', '--no-owner', '--no-privileges',
                                          '-n', 'arclet_core', '-T', ledger], text=True, timeout=10)
        return re.sub(r'^\\(?:un)?restrict .*\n', '', result, flags=re.M)

    def versions(db):
        return query(f"SELECT string_agg(version::text, ',' ORDER BY version) FROM {ledger}", db)

    try:
        v4 = create('v4')
        sql = root / 'internal/engine/migrations'
        fixture = root / 'docs/spikes/2026-11-21-doctor/populated-v4.sql'
        fixture_bytes = fixture.read_bytes()
        print(f'{sha256(fixture_bytes).hexdigest()}  {fixture.relative_to(root)}', flush=True)
        v4_sql = []
        for version, checksum in re.findall(rb"\(([1-4]), '([0-9a-f]{64})'\)", fixture_bytes):
            migration, = sql.glob(f'{int(version):04}_*.sql')
            data = migration.read_bytes()
            assert sha256(data).hexdigest() == checksum.decode(), f'issued migration changed: {migration.name}'
            v4_sql.append(data.decode())
        assert len(v4_sql) == 4
        query('\n'.join([*v4_sql, fixture_bytes.decode()]), v4)
        with tempfile.TemporaryDirectory(prefix='arclet-v4-') as v4_home:
            env = dict(os.environ, ARCLET_DSN=f'postgres://{dsn.netloc}/{v4}?{dsn.query}', ARCLET_HOME=v4_home,
                       ARCLET_ENDPOINT='http://127.0.0.1:1/chat', ARCLET_MODEL='doctor-fixture',
                       ARCLET_PROVIDER_SECRET='', ARCLET_SKILL='')
            if mode != '--migrations-only':
                backup_failures = backup_readiness(binary, env, query, v4, current=False)
                if mode == '--backup-only':
                    return backup_failures
                assert not backup_failures, '; '.join(backup_failures)
            doctor_upgrade(binary, env, v4, query, lambda db: (dump(db), fingerprint(db)))

        # Also prints reproducible pre-ledger pins on the baseline RED run.
        known = [create(str(mask)) for mask in range(8)]
        for mask, db in enumerate(known):
            seed(db, mask)
            print(f'legacy catalog {mask}: {fingerprint(db)}', flush=True)
        legacy = known[0]
        query("""INSERT INTO arclet_core.session (id) VALUES ('legacy');
            INSERT INTO arclet_core.lease (session_id,generation) VALUES ('legacy',7);
            INSERT INTO arclet_core.task (session_id,kind,state,input,result)
                VALUES ('legacy','turn','done','{"prompt":"keep me"}','{"cancelled":true}');
            INSERT INTO arclet_core.submission VALUES ('legacy','preserve',decode('cafe','hex'),1);
            INSERT INTO arclet_core.entry (session_id,kind,body) VALUES ('legacy','user','{"text":"keep me"}');
            INSERT INTO arclet_core.outbox (entry_id) VALUES (1);""", legacy)
        rows = """SELECT jsonb_build_array(to_jsonb(s) - 'parent_id' - 'workspace_binding' - 'approval_mode',l,to_jsonb(t) - 'created_at',to_jsonb(u) - 'report',e,o) FROM arclet_core.session s
            JOIN arclet_core.lease l ON l.session_id=s.id JOIN arclet_core.task t ON t.session_id=s.id
            JOIN arclet_core.submission u ON u.task_id=t.id JOIN arclet_core.entry e ON e.session_id=s.id
            JOIN arclet_core.outbox o ON o.entry_id=e.id"""
        before = query(rows, legacy)
        current_version = 25
        current_versions = ','.join(map(str, range(1, current_version + 1)))
        plan = run(legacy, 'migrate', '--plan')
        assert all(f'{i:04}' in plan for i in range(1, current_version + 1))
        assert query(f"SELECT to_regclass('{ledger}') IS NULL", legacy) == 't'
        run(legacy, 'serve', refusal='arclet migrate')
        run(legacy, 'migrate')
        assert versions(legacy) == current_versions and query(rows, legacy) == before
        assert query("SELECT nextval('arclet_core.task_id_seq')", legacy) == '2'
        print('PASS: read-only plan; populated d94011d upgrade preserved six rows, cancellation marker and next task ID')

        fresh = create('fresh')
        run(fresh, 'init')
        assert dump(fresh) == dump(legacy)
        for db in known[1:]:
            run(db, 'migrate')
            assert versions(db) == current_versions and dump(db) == dump(fresh)
        print('PASS: all 8 known pre-ledger layouts converge to the fresh init pg_dump schema (excluding ledger)')

        drift = create('drift')
        seed(drift, 7)
        query('ALTER TABLE arclet_core.task ALTER COLUMN phase SET DEFAULT 9', drift)
        before = fingerprint(drift)
        for args in [('migrate', '--plan'), ('migrate',), ('serve',)]:
            run(drift, *args, refusal='unknown pre-ledger schema')
        assert fingerprint(drift) == before
        unledgered = create('unledgered_doctor')
        seed(unledgered, 7)
        query('ALTER TABLE arclet_core.task ADD COLUMN created_at timestamptz NOT NULL DEFAULT clock_timestamp()',
              unledgered)
        before = dump(unledgered), fingerprint(unledgered)
        for args in [('migrate', '--plan'), ('migrate',), ('serve',)]:
            run(unledgered, *args, refusal='unknown pre-ledger schema')
            assert (dump(unledgered), fingerprint(unledgered)) == before
            assert query(f"SELECT to_regclass('{ledger}') IS NULL", unledgered) == 't'
        print('PASS: doctor-era pre-ledger schema refused without adoption or writes')
        query('DROP TABLE arclet_core.schedule', fresh)
        for args in [('migrate', '--plan'), ('migrate',), ('serve',)]:
            run(fresh, *args, refusal='catalog drift after schema_version')
        assert versions(fresh) == current_versions
        print('PASS: changed default before adoption and missing table after adoption refused by plan/apply/serve')

        invalid = create('invalid')
        seed(invalid, 0)
        query("""INSERT INTO arclet_core.session (id) VALUES ('legacy');
            INSERT INTO arclet_core.task (session_id,kind) VALUES ('legacy','turn');
            INSERT INTO arclet_core.submission VALUES ('legacy','old:id',decode('cafe','hex'),1);""", invalid)
        before = fingerprint(invalid)
        run(invalid, 'migrate', refusal='0004')
        assert fingerprint(invalid) == before and query('SELECT request_id FROM arclet_core.submission', invalid) == 'old:id'
        print('PASS: failed hardening rolls back earlier DDL and the ledger without rewriting legacy IDs')

        for sql, reason in [(f"INSERT INTO {ledger} (version, checksum) VALUES ({current_version + 1}, repeat('0',64))", 'ahead'),
                            (f"UPDATE {ledger} SET checksum=repeat('0',64) WHERE version=1", 'checksum'),
                            (f'DELETE FROM {ledger} WHERE version=2', 'gap')]:
            db = create(reason)
            run(db, 'migrate')
            query(sql, db)
            before = query(f'SELECT * FROM {ledger} ORDER BY version', db)
            for args in [('migrate', '--plan'), ('migrate',), ('serve',)]:
                run(db, *args, refusal=reason)
            assert query(f'SELECT * FROM {ledger} ORDER BY version', db) == before
        print('PASS: ahead, changed checksum and missing ledger version refused by plan/apply/serve')

        race = create('race')
        seed(race, 0)
        # Hold the same lock and observe both CLI transactions waiting on it before releasing.
        from concurrent.futures import ThreadPoolExecutor
        with subprocess.Popen([str(pg / 'psql'), '-XAtq', *connection, '-d', race],
                              stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True) as holder:
            with ThreadPoolExecutor(2) as workers:
                holder.stdin.write('BEGIN; SELECT pg_advisory_xact_lock(1095910220, 1);\n')
                holder.stdin.flush()
                try:
                    assert select.select([holder.stdout], [], [], 5)[0] and holder.stdout.readline() == '\n'
                    upgrades = [workers.submit(command, race, 'migrate') for _ in range(2)]
                    deadline = time.monotonic() + 3
                    while query("SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND NOT granted "
                                "AND database=(SELECT oid FROM pg_database WHERE datname=current_database())", race) != '2':
                        assert time.monotonic() < deadline, 'did not observe two migration lock waiters'
                        time.sleep(.02)
                finally:
                    holder.stdin.close()  # EOF rolls back and releases the barrier
                    holder.wait(timeout=5)
                for upgrade in upgrades:
                    result = upgrade.result()
                    assert result.returncode == 0, result.stderr
        assert versions(race) == current_versions and dump(race) == dump(legacy)
        print('PASS: two observed advisory-lock waiters converge to one valid ledger')
    finally:
        for db in reversed(databases):
            subprocess.run([str(pg / 'dropdb'), *connection, '--force', db], check=True, timeout=5)


def smoke(binary, home, workspace, provider, mode=None):
    workspace.mkdir()
    (workspace / 'notes.txt').write_text('tool-secret-word: amber\n', encoding='utf-8')
    (workspace.parent / 'outside.txt').write_text('leak\n', encoding='utf-8')
    env = dict(os.environ, ARCLET_HOME=home, ARCLET_MODEL='fixture', ARCLET_WORKSPACE=str(workspace),
               ARCLET_PROVIDER_SECRET='fixture', ARCLET_ENDPOINT=f'http://127.0.0.1:{provider.server_port}/chat')
    origin = env['ARCLET_ENDPOINT'].removesuffix('/chat')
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
        result = subprocess.run([binary, *args], env=env, input=prompt,
                                text=True, capture_output=True, timeout=12)
        assert result.returncode == 0, (args, result.stderr)
        return result.stdout

    def submit(path, prompt, request='retry-note'):
        with closing(UnixHTTP(path)) as conn:
            conn.request('POST', '/session/smoke', json.dumps({'request': request, 'prompt': prompt}),
                         {'Content-Type': 'application/json'})
            response = conn.getresponse()
            return response.status, response.read()

    def rotate_token():
        token = secrets.token_hex(24)
        result = subprocess.run([binary, 'secrets', 'set', 'fixture', '--origin', origin],
                                env=dict(env, ARCLET_ALLOW_PLAINTEXT_SECRET='1'), input=token + '\n',
                                text=True, capture_output=True, timeout=12)
        assert result.returncode == 0, 'provider secret rotation failed'
        provider.fixture_token = token

    with tempfile.TemporaryDirectory(prefix='arclet-migrate-') as migration_home:
        backup_failures = migration_smoke(binary, migration_home, pg, connection, dsn, query, mode)
    if mode == '--migrations-only':
        return
    if mode == '--backup-only':
        cli('init')
        rotate_token()
        query("INSERT INTO arclet_core.session (id) VALUES ('backup-fixture'); "
              "INSERT INTO arclet_core.task (session_id,kind,state,input) "
              "VALUES ('backup-fixture','turn','ready','{}')")
        backup_failures += backup_readiness(binary, env, query, db, current=True)
        assert not backup_failures, '; '.join(backup_failures)
        print('PASS: v4 readiness refusal and v13 snapshot, key controls, corruption and scratch cleanup')
        return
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
    for root in (home, params['host'][0]):
        try:
            blocked = subprocess.run([binary, 'serve'], env=dict(env, ARCLET_WORKSPACE=root),
                                     text=True, capture_output=True, timeout=5)
        except subprocess.TimeoutExpired:
            raise AssertionError('gateway accepted an overlapping workspace') from None
        assert blocked.returncode == 1 and 'ARCLET_WORKSPACE' in blocked.stderr
        assert not (Path(home) / 'gateway.sock').exists() and provider.calls == 0
    print('PASS: workspace overlapping the install home or PostgreSQL socket directory refused')
    fifo = Path(home) / 'public-token-input'
    os.mkfifo(fifo)
    fifo.chmod(0o666)
    fd = os.open(fifo, os.O_RDONLY | os.O_NONBLOCK)
    try:
        with fifo.open('wb') as writer:
            writer.write(secrets.token_hex(24).encode())
        blocked = subprocess.run([binary, 'secrets', 'set', 'fixture', '--origin', origin], env=env, stdin=fd,
                                 text=True, capture_output=True, timeout=5)
        assert (blocked.returncode, blocked.stdout, blocked.stderr) == (
            1, '', 'supply the secret on stdin from a private pipe or an owned mode-0600 file\n'
        ), 'public FIFO not refused'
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
            secret_row = "SELECT encode(sealed, 'hex'), provider_origin FROM arclet_core.secrets WHERE name='fixture'"
            binding = query(secret_row)
            sealed = binding.split('|', 1)[0]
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
            blocked = subprocess.run([binary, 'secrets', 'set', 'fixture', '--origin', origin], env=env,
                                     input=secrets.token_hex(24), text=True, capture_output=True, timeout=5)
            assert (blocked.returncode, blocked.stdout, blocked.stderr) == (1, '', 'cannot store provider secret\n')
            assert query(secret_row, restore_db) == binding
            assert query(stalled_task, restore_db) == 'ready:0'
            shutil.copyfile(Path(home) / 'keys' / 'secret.key', restore_key)
            # D3 A-1: restored standing memory belongs to the old install until the operator adopts it.
            foreign = subprocess.run([binary, 'serve'], env=env, text=True, capture_output=True, timeout=5)
            assert foreign.returncode != 0 and "run 'arclet memory adopt'" in foreign.stderr, foreign.stderr
            assert not (restore_home / 'gateway.sock').exists() and provider.calls == before
            adopted = subprocess.run([binary, 'memory', 'adopt'], env=env, text=True, capture_output=True, timeout=10)
            assert adopted.returncode == 0 and 'memory scope adopted' in adopted.stdout, adopted.stdout + adopted.stderr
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
            assert duplicate.returncode != 0 and 'gateway lock' in duplicate.stderr, duplicate.stderr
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
                acp_load_smoke(binary, home, cli, provider)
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
                result = cli('chat', 'tools', prompt='read-notes\n')
                assert 'Arclet: amber' in result, result
                assert len(provider.tool_results) == 1, 'second model step did not carry both tool results'
                assert cli('history', 'tools') == 'You: read-notes\nArclet: amber\n'
                assert query("SELECT string_agg(i.tool || ':' || i.replay, ',' ORDER BY i.task_id) FROM arclet_core.intent i "
                             "JOIN arclet_core.task t ON t.id=i.task_id WHERE t.session_id='tools'") == 'read_file:safe,read_file:safe'
                print('PASS: model tool round trip: two read_file intents, escape refused, final answer in history')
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
                failures = backup_readiness(binary, env, query, db, current=True)
                assert not failures, '; '.join(failures)
                print('PASS: v4 readiness refusal and current-schema snapshot, key controls, corruption and scratch cleanup')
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
    if len(sys.argv) < 2 or sys.argv[2:] not in ([], ['--migrations-only'], ['--backup-only']):
        sys.exit('usage: preview-smoke.py ARCLET [--migrations-only|--backup-only]')
    if not os.environ.get('ARCLET_DSN'):
        sys.exit('ARCLET_DSN must point to a disposable uninitialized PostgreSQL database')
    # Keep AF_UNIX path short on macOS.
    with tempfile.TemporaryDirectory(prefix='arclet-') as root, http.server.ThreadingHTTPServer(('127.0.0.1', 0), Provider) as provider:
        home = str(Path(root) / 'h')
        Path(home).mkdir(mode=0o700)
        provider.stall_lock = threading.Lock()
        provider.stall_calls = 0
        provider.calls = 0
        provider.tool_results = []
        provider.stalled = threading.Event()
        provider.release = threading.Event()
        provider.live_release = threading.Event()
        worker = threading.Thread(target=provider.serve_forever, daemon=True)
        worker.start()
        try:
            smoke(str(Path(sys.argv[1]).resolve()), home, Path(root) / 'ws', provider, mode=next(iter(sys.argv[2:]), None))
        finally:
            provider.shutdown()
    if len(sys.argv) == 2:
        print('PASS: terminal → Unix socket → PostgreSQL → SSE fixture, duplicate gateway refused, history and model context recovered after restart')

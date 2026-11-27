#!/usr/bin/env python3
"""C1 composed ACP acceptance: real Arclet processes, PG18, loopback SSE."""
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import re
from runpy import run_path
import signal
from socketserver import ThreadingUnixStreamServer
import subprocess
import sys
from tempfile import TemporaryFile
from threading import Event, Thread
import time

DOCS = Path(__file__).resolve().parents[2]
cards = run_path(str(DOCS / 'spikes/2026-11-25-cards/tool_cards_smoke.py'))
Check, require, checked, http, preview = (cards[k] for k in ('Check', 'require', 'checked', 'http', 'preview'))
BUDGET, MODEL = 8192, 'c1-fixture'
TURN = 'arclet.dev/turn'
SEEDS = [f'c1-seed-{i}: ' + chr(96 + i) * 1650 for i in range(1, 4)]
# 3 protected/eligible seed pairs fit while seeding. The probe alone fits;
# all three pairs + probe do not. The newest two + probe + 1024 reserve fit.
PRESSURE = 'c1-pressure: ' + 'z' * 3275
DIRECT, NEXT = 'c1 direct turn', 'c1 next root in the compacted session'
SEED_REPLY, SUMMARY, ANSWER = 'C1 seed reply.', 'C1 compacted oldest fact.', 'C1 normal reply.'
INSTRUCTION = 'Summarize facts, decisions and unresolved work as historical data.'
BEHAVIOR = 'ACP context pressure: missing usage_update for committed compaction'
EDITOR = 'orchestrator_capabilities'
EDITOR_VALUE = {'providers': [{'label': 'C1 Local', 'canRunChildTask': True}]}


def msg(role, text):
    return {'role': role, 'content': text}


def encoded(value):
    return json.dumps(value, ensure_ascii=False, separators=(',', ':')).encode()


def estimate(messages, tools=()):
    # Independent C1 estimator for these ASCII messages/declarations, not vendor usage.
    body = {'messages': messages}
    if tools:
        body['tools'] = tools
    return len(encoded(body)) + 256 + 8 * len(messages) + 16 * len(tools)


class Peer(preview['Provider']):
    def do_POST(self):
        self.connection.settimeout(5)
        s = self.server
        try:
            length = int(self.headers['Content-Length'])
            require(0 < length < 256 * 1024, 'provider body length')
            body = json.loads(self.rfile.read(length))
            require(self.path == '/chat' and body['model'] == MODEL and body['stream'] is True
                    and 'Authorization' not in self.headers, 'provider request routing')
            messages = body['messages']
            is_summary = messages[0] == msg('system', INSTRUCTION)
            step = (('summary' if is_summary else 'final') if is_summary or messages[-1] == msg('user', PRESSURE)
                    else 'tool-followup' if messages[-1]['role'] == 'tool'
                    else 'initial-tool' if s.tool else 'direct')
            s.requests.append((step, body))
            if step == 'summary':
                s.summary_open.set()
                require(s.release_summary.wait(14), 'summary barrier not released')
                if s.fail_summary:
                    self.send_error(400)  # non-retriable summary failure
                    return
            if step == 'final':
                s.final_open.set()
                require(s.release_final.wait(14), 'final provider barrier not released')
            if step == 'initial-tool':
                require(s.tool['function']['name'] in [t['function']['name'] for t in body.get('tools', [])],
                        'scripted tool was not offered')
                delta, finish = {'tool_calls': [dict(s.tool, index=0)]}, 'tool_calls'
            else:
                text = SUMMARY if step == 'summary' else SEED_REPLY if messages[-1]['content'] in SEEDS else ANSWER
                delta, finish = {'content': text}, 'stop'
            try:
                self.sse({'choices': [{'index': 0, 'delta': delta}]},
                         {'choices': [{'index': 0, 'delta': {}, 'finish_reason': finish}]})
            except OSError:
                if not s.stop:
                    raise
        except Exception:
            s.invalid += 1
            self.close_connection = True


class PeerServer(ThreadingHTTPServer):
    def handle_error(self, _request, _address):
        self.invalid += 1


@contextmanager
def provider(*, held=False, fail=False, stop=False, tool=None):
    with PeerServer(('127.0.0.1', 0), Peer) as s:
        s.requests, s.invalid, s.fail_summary, s.stop, s.tool = [], 0, fail, stop, tool
        s.summary_open, s.final_open, s.release_summary, s.release_final = (Event() for _ in range(4))
        if not held:
            s.release_summary.set()
            s.release_final.set()
        worker = Thread(target=s.serve_forever, daemon=True)
        worker.start()
        try:
            yield s
        finally:
            s.release_summary.set()
            s.release_final.set()
            s.shutdown()
            worker.join()


def hex_id(value):
    require(isinstance(value, str) and re.fullmatch(r'[a-f0-9]{32}', value), 'invalid ACP fixture identity')
    return value


def wait_for(stage, predicate, seconds=8):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        observed = predicate()
        if observed:
            return observed
        time.sleep(.025)
    raise Check(stage + ': deadline expired')


class Fixture(cards['Fixture']):
    @contextmanager
    def serve(self, peer, *, memory=False):
        # No workspace tools in meter arithmetic arms; scope the memory opt-in
        # to the single approval custody scenario.
        original = self.env
        self.env = dict(original, ARCLET_ENDPOINT=f'http://127.0.0.1:{peer.server_port}/chat',
                        ARCLET_MODEL=MODEL, ARCLET_CONTEXT_TOKENS=str(BUDGET))
        self.env.pop('ARCLET_WORKSPACE', None)
        if memory:
            self.env['ARCLET_MEMORY_WRITE'] = '1'
        try:
            with TemporaryFile(dir=self.home) as errors, subprocess.Popen(
                    [self.binary, 'serve'], env=self.env, stdin=subprocess.DEVNULL,
                    stdout=subprocess.DEVNULL, stderr=errors) as server:
                def ready():
                    require(server.poll() is None, f'gateway exited before readiness (stderr bytes={errors.tell()})')
                    try:
                        return http(self.sock, 'GET', '/status')[0] == 200
                    except (FileNotFoundError, ConnectionRefusedError):
                        return False
                try:
                    wait_for('gateway /status', ready)
                    yield
                finally:
                    if server.poll() is None:
                        server.terminate()
                    try:
                        status = server.wait(timeout=8)
                    except subprocess.TimeoutExpired:
                        server.kill()
                        server.wait(timeout=5)
                        raise Check('gateway did not stop after SIGTERM') from None
                    require(status == 0, f'gateway shutdown: exit={status}; stderr bytes={errors.tell()}')
        finally:
            self.env = original

    def sql(self, query, stage):
        return json.loads(checked([self.pg / 'psql', '-XqAtw', '-v', 'ON_ERROR_STOP=1', '-d', self.dsn,
                                   '-c', query], self.read_env, stage, timeout=5))

    def read(self, sid, prompt):
        # Read-only independent SQL, in one snapshot. Scope by actual session
        # and fixture prompt before the ACP reply; correlate its request ID later.
        sid = hex_id(sid)
        prompt = "'" + prompt.replace("'", "''") + "'"
        rows = self.sql(f"""SELECT to_jsonb(ARRAY(SELECT jsonb_build_object(
            'id', r.id, 'request', s.request_id, 'state', r.state, 'result', r.result,
            'budget', r.input->'context_budget',
            'children', ARRAY(SELECT jsonb_build_object('id', c.id, 'kind', c.kind,
               'state', c.state, 'input', c.input, 'result', c.result,
               'approval', c.checkpoint->'approval') FROM arclet_core.task c
               WHERE c.parent_id=r.id AND c.session_id=r.session_id ORDER BY c.id),
            'events', ARRAY(SELECT jsonb_build_object('id', e.id, 'task', e.task_id,
               'stage', e.disposition, 'used', e.after_estimate, 'before', e.before_estimate,
               'revision', e.revision, 'coverage', e.coverage, 'reason', e.reason)
               FROM arclet_core.context_event e WHERE e.session_id=r.session_id AND e.root_task_id=r.id ORDER BY e.id),
            'history', ARRAY(SELECT jsonb_build_array(e.kind, e.body, o.entry_id IS NOT NULL)
               FROM arclet_core.entry e LEFT JOIN arclet_core.outbox o ON o.entry_id=e.id
               WHERE e.session_id=r.session_id AND e.task_id=r.id AND e.kind IN ('inbox','answer') ORDER BY e.id),
            'intents', ARRAY(SELECT jsonb_build_array(i.task_id, i.tool, i.args)
               FROM arclet_core.intent i JOIN arclet_core.task c ON c.id=i.task_id
               WHERE c.parent_id=r.id AND c.session_id=r.session_id ORDER BY c.id),
            'approvals', ARRAY(SELECT jsonb_build_array(a.task_id, a.wait_id, a.value, a.bind)
               FROM arclet_core.signal a JOIN arclet_core.task c ON c.id=a.task_id
               WHERE c.parent_id=r.id AND c.session_id=r.session_id AND a.name='approval/v1' ORDER BY a.task_id))
            FROM arclet_core.submission s JOIN arclet_core.task r ON r.id=s.task_id AND r.session_id=s.session_id
            WHERE s.session_id='{sid}' AND r.parent_id IS NULL AND r.kind='turn' AND r.input->>'prompt'={prompt}))""",
                        'independent root/child/context/history snapshot')
        require(len(rows) <= 1, 'multiple admissions for an exact fixture prompt')
        return rows[0] if rows else None


class RequestTrace(BaseHTTPRequestHandler):
    # No transport replies are synthesized: forward real responses. The fast
    # arm gates the first /live *before* it takes the production DB snapshot.
    def do_GET(self):
        self.forward('GET')

    def do_POST(self):
        self.forward('POST')

    def forward(self, method):
        s = self.server
        tracked = self.path.split('?')[0].endswith('/live')
        try:
            if tracked:
                s.polls.append(self.path.split('?')[0])
                s.poll_open.set()
                require(s.release.wait(12), 'live forwarding barrier not released')
            body = self.rfile.read(int(self.headers['Content-Length'])) if 'Content-Length' in self.headers else None
            status, cache, raw = http(s.gateway, method, self.path, body)
            if tracked:
                s.snapshots.append(json.loads(raw))
            self.send_response(status)
            if cache:
                self.send_header('Cache-Control', cache)
            if raw:
                self.send_header('Content-Type', 'application/json')
            self.end_headers()
            if raw:
                self.wfile.write(raw)
        except Exception:
            s.invalid += 1
            self.close_connection = True

    def log_message(self, *_args):
        pass


@contextmanager
def trace_polls(f, *, held=False):
    home = f.home.parent / 'proxy'
    home.mkdir(mode=0o700)
    with ThreadingUnixStreamServer(str(home / 'gateway.sock'), RequestTrace) as trace:
        trace.gateway, trace.polls, trace.snapshots, trace.invalid = f.sock, [], [], 0
        trace.poll_open, trace.release = Event(), Event()
        if not held:
            trace.release.set()
        worker = Thread(target=trace.serve_forever, daemon=True)
        worker.start()
        try:
            yield home, trace
        finally:
            trace.release.set()
            trace.shutdown()
            worker.join()


class ACP(cards['ACP']):
    def __init__(self, child, sink, errors):
        super().__init__(child, sink, errors)
        self.editor_steps = []

    def notification(self, frame, stage, *, reject):
        method, params = frame.get('method'), frame.get('params', {})
        if method == cards['PERMISSION']:
            require(reject, stage + ': unexpected late permission')
            self.permissions.append(frame)
            return None  # approval arm verifies SQL before sending its decision
        if method in ('mcp/connect', 'mcp/message', 'mcp/disconnect'):
            require(reject, stage + ': unexpected late editor frame')
            inner = params.get('method', method)
            self.editor_steps.append(inner)
            conn = 'c1-editor-connection'
            if method == 'mcp/connect':
                require(params == {'serverId': 't3-code'}, 'editor connect target')
                result = {'connectionId': conn}
            else:
                require(params.get('connectionId') == conn, 'editor connection custody')
                if inner == 'notifications/initialized':
                    require('id' not in frame, 'editor initialized must be ID-less')
                    return None
                result = {
                    'initialize': {'protocolVersion': '2025-06-18', 'capabilities': {'tools': {}},
                                   'serverInfo': {'name': 't3-code', 'version': '1'}},
                    'tools/list': {'tools': [{'name': EDITOR, 'inputSchema': {'type': 'object'}}]},
                    'tools/call': {'structuredContent': {'providers': [
                        {'displayName': 'C1 Local', 'canRunChildTask': True}]}},
                    'mcp/disconnect': {},
                }[inner]
                if inner == 'tools/call':
                    require(params.get('params') == {'name': EDITOR, 'arguments': {}}, 'editor call arguments')
            self.send(id=frame['id'], result=result)
            return None
        return super().notification(frame, stage, reject=reject)


@contextmanager
def acp(f, home=None):
    home = str(home or f.home)
    with TemporaryFile() as errors, open(os.devnull, 'wb') as sink, subprocess.Popen(
            [f.binary, 'acp'], env={'HOME': home, 'ARCLET_HOME': home}, stdin=subprocess.PIPE,
            stdout=subprocess.PIPE, stderr=errors) as child:
        client = ACP(child, sink, errors)
        try:
            hello, updates = client.call(1, 'initialize', {'protocolVersion': 1})
            require(hello.get('protocolVersion') == 1 and not updates, 'ACP initialize did not return v1')
            yield client
            require(not client.finish(), 'notifications after correlated reply')
        finally:
            if child.poll() is None:
                child.kill()
                child.wait(timeout=5)


def opened(f, client, request=2, *, editor=False):
    options = [{'type': 'acp', 'name': 't3-code', 'serverId': 't3-code'}] if editor else []
    result, updates = client.call(request, 'session/new', {'cwd': str(f.ws), 'mcpServers': options})
    require(not updates, 'session/new emitted unexpected updates')
    return hex_id(result.get('sessionId'))


def submit(client, sid, request, prompt):
    client.send(id=request, method='session/prompt', params=preview['text_prompt'](sid, prompt))


def drain(client, sid, request, frames, *, until=None):
    deadline = time.monotonic() + 12
    while True:
        frame = client.receive(deadline, 'active ACP prompt')
        require(frame is not None, 'ACP closed before exact prompt result')
        if 'method' not in frame:
            require(until is None and type(frame.get('id')) is int and frame['id'] == request
                    and ('result' in frame) != ('error' in frame), 'early or uncorrelated ACP prompt result')
            return frame
        update = client.notification(frame, 'active ACP prompt', reject=True)
        if update is not None:
            frames.append(update)
        if until is not None and until():
            return


def text(updates, kind='agent_message_chunk'):
    return cards['text']([(0, p) for p in updates], kind)


def success(f, sid, prompt, frame, updates, answer):
    root = f.read(sid, prompt)
    require(root and root['state'] == 'done' and root['result'] == {'text': answer},
            'independent SQL: normal root result not committed')
    require(root['budget'] == {'version': 1, 'tokens': BUDGET, 'explicit': True}, 'independent SQL: wrong admitted budget')
    require(root['history'] == [
        ['inbox', {'kind': 'turn', 'request_id': root['request'],
                   'input': {'prompt': prompt, 'context_budget': root['budget']}}, True],
        ['answer', {'text': answer}, True]], 'independent SQL: wrong canonical inbox/answer or outbox cardinality')
    result = frame.get('result', {})
    require(result.get('stopReason') == 'end_turn' and result.get('_meta', {}).get(TURN) ==
            {'sessionId': sid, 'requestId': root['request']}, 'ACP prompt result does not match committed root')
    require(text(updates) == answer, 'ACP text does not match committed normal answer')
    return root


def seed(f, client, sid):
    roots = []
    for n, prompt in enumerate(SEEDS, 3):
        submit(client, sid, n, prompt)
        updates = []
        frame = drain(client, sid, n, updates)
        root = success(f, sid, prompt, frame, updates, SEED_REPLY)
        require(not root['children'] and not events(root, 'compacted'), 'pressure setup: a seed compacted')
        roots.append(root)
    return roots


def events(root, kind):
    return [e for e in root['events'] if e['stage'] == kind]


def quote(root):
    return [{'Kind': 'native', 'First': root['id'], 'Last': root['id'], 'User': SEEDS[0], 'Reply': SEED_REPLY}]


def compaction(root, peer, seeds):
    # This is RED's independent control, not a /live self-report.
    receipts = events(root, 'compacted')
    require(len(receipts) == len(root['children']) == 1, 'independent SQL: expected exactly one compaction child and publication')
    receipt, child = receipts[0], root['children'][0]
    require((child['kind'], child['state'], child['result'], receipt['task'], receipt['revision'], receipt['reason']) ==
            ('context_compact', 'done', {'text': SUMMARY}, child['id'], 1, 'published'),
            'independent SQL: compaction publication does not match the committed child')
    coverage = receipt['coverage']
    require(len(coverage) == 1 and (coverage[0]['kind'], coverage[0]['first_id'], coverage[0]['last_id'],
                                    coverage[0]['pair_count']) == ('native', seeds[0]['id'], seeds[0]['id'], 1),
            'independent SQL: publication did not cover exactly the oldest pair')
    require(not peer.invalid and [s for s, _ in peer.requests] == ['direct'] * 3 + ['summary', 'final'],
            'loopback SSE: expected three seeds, one summarizer, one normal reply, no other calls')
    request = peer.requests[3][1]
    require(len(request['messages']) == 2 and json.loads(request['messages'][1]['content']) == quote(seeds[0])
            and not request.get('tools'), 'loopback SSE: summarizer did not receive exactly the oldest pair without tools')
    retained = [m for p in SEEDS[1:] for m in (msg('user', p), msg('assistant', SEED_REPLY))]
    wanted = [msg('assistant', 'Context summary:\n' + SUMMARY), *retained, msg('user', PRESSURE)]
    require(peer.requests[4][1]['messages'] == wanted, 'loopback SSE: normal request did not use the published summary and protected suffix')
    return receipt


def usage(updates):
    return [p for p in updates if p['update']['sessionUpdate'] == 'usage_update']


def meter(sid, updates, *wanted):
    samples = usage(updates)
    require(len(samples) == len(wanted), f'meter sample count: expected {len(wanted)}, observed {len(samples)}')
    for p, (used, size, stage, revision) in zip(samples, wanted):
        u = p['update']
        meta = {'arclet.dev/contextEstimate': True, 'arclet.dev/contextStage': stage}
        if revision is not None:
            meta['arclet.dev/contextRevision'] = revision
            require(type(u.get('_meta', {}).get('arclet.dev/contextRevision')) is int, 'meter revision is not an integer')
        require(p['sessionId'] == sid and 'cost' not in u and
                type(u.get('used')) is int and type(u.get('size')) is int and
                used >= 0 and size == BUDGET and u['used'] == used and u['size'] == size and
                u.get('_meta') == meta and u['_meta']['arclet.dev/contextEstimate'] is True,
                'meter wire identity, estimate, size, stage, revision or absent cost differs')


def admission(root):
    matches = events(root, 'context_estimated')
    require(len(matches) == 1 and matches[0]['task'] == root['id'], 'independent SQL: expected one initial estimate on the root')
    return matches[0]['used'], root['budget']['tokens'], 'admitted', None


def published(root, receipt):
    return receipt['used'], root['budget']['tokens'], 'compacted', receipt['revision']


def compaction_values(root, receipt):
    # Mirror the documented projection using fixture bytes, not provider usage.
    pairs = [(msg('user', p), msg('assistant', SEED_REPLY)) for p in SEEDS]
    pre = estimate([m for pair in pairs for m in pair] + [msg('user', PRESSURE)])
    summary = msg('assistant', 'Context summary:\n' + SUMMARY)
    post = estimate([summary, *[m for pair in pairs[1:] for m in pair], msg('user', PRESSURE)])
    require(receipt['before'] == pre and admission(root)[0] == pre and receipt['used'] == post
            and pre > BUDGET >= post, 'independent projected bytes disagree with pre/post receipt estimates')


def red_control(f):
    with provider() as peer, f.serve(peer), acp(f) as client:
        sid = opened(f, client)
        seeds = seed(f, client, sid)
        updates = []
        submit(client, sid, 6, PRESSURE)
        frame = drain(client, sid, 6, updates)
        root = success(f, sid, PRESSURE, frame, updates, ANSWER)
        compaction(root, peer, seeds)
    print('CONTROL PASS: exact ACP root; independent SQL verified one published compaction and one normal answer/outbox; loopback SSE verified one summary then one normal reply')
    return sid, updates


def direct(f):
    with provider() as peer, f.serve(peer), acp(f) as client:
        sid = opened(f, client)
        updates = []
        submit(client, sid, 3, DIRECT)
        root = success(f, sid, DIRECT, drain(client, sid, 3, updates), updates, ANSWER)
        require(not peer.invalid and [s for s, _ in peer.requests] == ['direct'] and
                peer.requests[0][1]['messages'] == [msg('user', DIRECT)] and not peer.requests[0][1].get('tools'),
                'direct: wrong provider projection')
        require(not root['children'] and not events(root, 'compacted') and admission(root)[0] == estimate([msg('user', DIRECT)]),
                'direct: estimate does not match independently projected input bytes')
        meter(sid, updates, admission(root))
        require(updates[0]['update']['sessionUpdate'] == 'usage_update', 'direct: estimate did not precede text')


def held(f, outcome):
    with provider(held=True, fail=outcome == 'failed', stop=outcome == 'stop') as peer, f.serve(peer):
        with trace_polls(f) as (home, trace), acp(f, home) as client:
            sid = opened(f, client)
            seeds = seed(f, client, sid)
            updates = []
            submit(client, sid, 6, PRESSURE)
            require(peer.summary_open.wait(8), 'held summarizer did not open')
            drain(client, sid, 6, updates, until=lambda: bool(usage(updates)))
            pending = f.read(sid, PRESSURE)
            require(pending['state'] == 'waiting' and len(pending['children']) == 1
                    and pending['children'][0]['state'] == 'running' and not events(pending, 'compacted'),
                    'independent SQL: no running unpublished summary at hold')
            meter(sid, updates, admission(pending))
            polls = len(trace.snapshots)
            wait_for('at least two repeat polls while the same summary is held', lambda: len(trace.snapshots) >= polls + 2)
            if outcome == 'stop':
                client.send(method='session/cancel', params={'sessionId': sid})
            else:
                peer.release_summary.set()
            if outcome == 'published':
                require(peer.final_open.wait(8), 'normal continuation did not reach its provider hold')
                drain(client, sid, 6, updates, until=lambda: len(usage(updates)) >= 2)
                resumed = f.read(sid, PRESSURE)
                receipt = compaction(resumed, peer, seeds)
                require(resumed['state'] == 'running' and not any(e[0] == 'answer' for e in resumed['history']),
                        'second sample must be visible after publication with the reply held')
                compaction_values(resumed, receipt)
                meter(sid, updates, admission(resumed), published(resumed, receipt))
                peer.release_final.set()
            frame = drain(client, sid, 6, updates)
            if outcome != 'published':
                expect = {'cancelled': True} if outcome == 'stop' else {'error': 'context_compaction_failed'}
                root = f.read(sid, PRESSURE)
                require(root and root['state'] == 'done' and root['result'] == expect and
                        len(root['children']) == 1 and root['children'][0]['state'] == 'done' and
                        root['children'][0]['result'] == expect and not events(root, 'compacted') and
                        not any(e[0] == 'answer' for e in root['history']), 'Stop/failure did not settle without publication or answer')
                require(not peer.invalid and [s for s, _ in peer.requests] == ['direct'] * 3 + ['summary'],
                        'Stop/failure opened an unexpected provider request')
                meter(sid, updates, admission(root))
                require(not text(updates), 'uncommitted summary escaped as ACP text')
                if outcome == 'stop':
                    result = frame.get('result', {})
                    require(result.get('stopReason') == 'cancelled' and result.get('_meta', {}).get(TURN) ==
                            {'sessionId': sid, 'requestId': root['request']}, 'Stop did not confirm exact durable cancellation')
                else:
                    require('error' in frame and len(events(root, 'context_compaction_failed')) == 1,
                            'failed summarizer did not return the ACP failure for its durable refusal')
            else:
                root = success(f, sid, PRESSURE, frame, updates, ANSWER)
                meter(sid, updates, admission(root), published(root, receipt))
                require(not trace.invalid and not client.permissions and not client.editor_steps,
                        'held text-only turn disturbed live/approval/editor custody')
                # Same session, different root must not replay its earlier revision.
                for n, target, prompt in [(7, sid, NEXT), (9, opened(f, client, 8), DIRECT)]:
                    fresh = []
                    submit(client, target, n, prompt)
                    next_root = success(f, target, prompt, drain(client, target, n, fresh), fresh, ANSWER)
                    meter(target, fresh, admission(next_root))
                    require(not events(next_root, 'compacted'), 'fixture follow-up unexpectedly compacted')
        if outcome == 'published':
            events_before = f.read(sid, PRESSURE)
            calls_before = len(peer.requests)
            with acp(f) as client:
                _, replay = client.call(2, 'session/load', {'sessionId': sid, 'cwd': str(f.ws), 'mcpServers': []})
                require(not usage(replay) and all(p['sessionId'] == sid for p in replay), 'canonical replay emitted usage or foreign updates')
                require(text(replay, 'user_message_chunk') == ''.join([*SEEDS, PRESSURE, NEXT]) and
                        text(replay) == SEED_REPLY * 3 + ANSWER * 2, 'canonical replay rewrote covered inputs or normal answers')
                require(not client.permissions and not client.editor_steps, 'completed replay reopened approval/editor custody')
            require(f.read(sid, PRESSURE) == events_before and len(peer.requests) == calls_before,
                    'canonical replay mutated durable state or called the model')


def fast(f):
    with provider() as peer, f.serve(peer), acp(f) as seed_client:
        sid = opened(f, seed_client)
        seeds = seed(f, seed_client, sid)
        with trace_polls(f, held=True) as (home, trace), acp(f, home) as client:
            _, replay = client.call(2, 'session/load', {'sessionId': sid, 'cwd': str(f.ws), 'mcpServers': []})
            require(not usage(replay), 'fast arm received historical meter samples')
            updates = []
            submit(client, sid, 3, PRESSURE)
            require(trace.poll_open.wait(8), 'first ACP /live poll never reached forwarding barrier')
            root = wait_for('both publications committed before forwarding first /live poll',
                            lambda: (r if (r := f.read(sid, PRESSURE)) and r['state'] == 'done' else None))
            receipt = compaction(root, peer, seeds)
            compaction_values(root, receipt)
            require(not trace.snapshots, 'first /live snapshot already crossed the barrier')
            trace.release.set()
            frame = drain(client, sid, 3, updates)
            success(f, sid, PRESSURE, frame, updates, ANSWER)
            require(not trace.invalid and trace.polls == [f"/session/{sid}/{root['request']}/live"] and
                    len(trace.snapshots) == 1 and trace.snapshots[0]['state'] == 'done',
                    'fast completion was not observed in one real terminal poll')
            meter(sid, updates, admission(root), published(root, receipt))
            require([p['update']['sessionUpdate'] for p in updates[:2]] == ['usage_update'] * 2,
                    'coalesced estimates did not precede the normal text/result')


def custody(f, *, editor):
    prompt = 'c1 editor custody' if editor else 'c1 approval custody'
    tool = cards['tool']('c1-custody', EDITOR if editor else 'memory',
                         {} if editor else {'action': 'add', 'kind': 'memory', 'text': 'C1 approval payload'})
    with provider(tool=tool) as peer, f.serve(peer, memory=not editor), acp(f) as client:
        sid = opened(f, client, editor=editor)
        updates = []
        submit(client, sid, 3, prompt)
        if not editor:
            drain(client, sid, 3, updates, until=lambda: bool(client.permissions))
            frame = client.permissions[0]
            root = f.read(sid, prompt)
            require(root['state'] == 'waiting' and len(root['children']) == 1 and not root['approvals']
                    and not root['intents'], 'approval did not hold the original root without effects')
            child = root['children'][0]
            review = child['approval']
            require(child['state'] == 'sleeping' and review['session_id'] == sid and review['root_id'] == root['id']
                    and review['task_id'] == child['id'] and review['review']['text'].endswith('"C1 approval payload"')
                    and frame['params']['sessionId'] == sid and frame['params']['toolCall']['toolCallId'] ==
                    f"approval:{child['id']}:{review['wait_id']}", 'approval wire did not bind to the committed review')
            options = frame['params']['options']
            require([o['kind'] for o in options] == ['reject_once'], 'unattested ACP fixture gained an allow option')
            client.send(id=frame['id'], result={'outcome': {'outcome': 'selected', 'optionId': options[0]['optionId']}})
        root = success(f, sid, prompt, drain(client, sid, 3, updates), updates, ANSWER)
        require(not peer.invalid and [s for s, _ in peer.requests] == ['initial-tool', 'tool-followup'] and
                len(root['children']) == 1, 'custody continuation did not settle exactly one scripted child')
        child = root['children'][0]
        result = EDITOR_VALUE if editor else {'error': 'approval_denied'}
        continuation = peer.requests[1][1]['messages'][-1]
        require(child['state'] == 'done' and child['input']['tool'] == tool['function']['name'] and child['result'] == result
                and continuation['role'] == 'tool' and continuation['tool_call_id'] == tool['id']
                and json.loads(continuation['content']) == result, 'custody result was not committed and paired to the original model call')
        if editor:
            require(client.editor_steps == ['mcp/connect', 'initialize', 'notifications/initialized', 'tools/list',
                                            'tools/call', 'mcp/disconnect'] and not client.permissions and
                    not root['approvals'] and root['intents'] == [[child['id'], EDITOR, {}]],
                    'editor custody did not retain its one-shot relay and original intent')
        else:
            require(not root['intents'] and not client.editor_steps and len(client.permissions) == 1 and
                    root['approvals'] == [[child['id'], review['wait_id'], 'reject_once', review['bind']]] and
                    f.sql('SELECT entries FROM arclet_core.standing_memory WHERE singleton', 'approval memory readback') == [],
                    'approval rejection changed custody or created a memory effect')
        first = peer.requests[0][1]
        require(admission(root)[0] == estimate(first['messages'], first['tools']),
                'custody arm changed the first dispatch estimate')
        meter(sid, updates, admission(root))


def run(mode, binary, pg, scratch):
    def fixture(name):
        return Fixture(binary, pg, scratch / name, scratch)

    green = {
        'direct-first-estimate': lambda: direct(fixture('direct')),
        'held-summary-publication-values-repeat-poll-cross-root-canonical-history': lambda: held(fixture('held'), 'published'),
        'fast-completion-both-samples-one-poll': lambda: fast(fixture('fast')),
        'stop-no-uncommitted-sample': lambda: held(fixture('stop'), 'stop'),
        'failure-no-uncommitted-sample': lambda: held(fixture('failed'), 'failed'),
        'approval-custody': lambda: custody(fixture('approval'), editor=False),
        'editor-custody': lambda: custody(fixture('editor'), editor=True),
    }
    failed = True
    try:
        sid, updates = red_control(fixture('control'))
    except Check as exc:
        print(f'FAIL: SETUP: {exc}')
        print('NOT REACHED: committed-compaction usage_update oracle')
    except Exception as exc:
        print(f'FAIL: SETUP: {type(exc).__name__} (details withheld)')
        print('NOT REACHED: committed-compaction usage_update oracle')
    else:
        if any(p['sessionId'] == sid and p['update'].get('_meta', {}).get('arclet.dev/contextStage') == 'compacted'
               for p in usage(updates)):
            print('PASS: committed-compaction usage_update before exact ACP prompt result')
            failed = False
        else:
            print(f'FAIL: {BEHAVIOR}')
    for name, arm in green.items():
        if mode == 'red':
            print(f'SKIP: {name} (GREEN-only)')
            continue
        try:
            arm()
        except Check as exc:
            print(f'FAIL: {name}: {exc}')
            failed = True
        except Exception as exc:
            print(f'FAIL: {name}: {type(exc).__name__} (details withheld)')
            failed = True
        else:
            print(f'PASS: {name}')
    return int(failed)


def interrupt(signum, _frame):
    raise SystemExit(128 + signum)


if __name__ == '__main__':
    if len(sys.argv) != 5 or sys.argv[1] not in ('red', 'green'):
        sys.exit('usage: context_meter_smoke.py red|green ARCLET PG_BIN SCRATCH')
    signal.signal(signal.SIGTERM, interrupt)
    sys.exit(run(sys.argv[1], *(Path(x).resolve(strict=True) for x in sys.argv[2:])))

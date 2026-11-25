#!/usr/bin/env python3
"""Composed A2-write acceptance. Run via run-composed-write.sh on a scratch PG18 cluster."""
from contextlib import ExitStack, closing, contextmanager
from hashlib import sha256
from http.server import HTTPServer
import json
import os
from pathlib import Path
import re
from runpy import run_path
import select
import signal
import stat
import subprocess
import sys
import threading
import time

preview = run_path(str(Path(__file__).resolve().parents[2] / 'plans/preview-smoke.py'))
UnixHTTP = preview['UnixHTTP']
text_prompt = preview['text_prompt']
TURN = 'arclet.dev/turn'
PERMISSION = 'session/request_permission'
CALL = 'a2w-call'
FINAL = 'A2 write fixture complete.'
OK = {'status': 'written'}
DENIED = {'error': 'approval_denied'}
OFF = {'error': 'tool not offered'}


def expect(what, got, want):
    if got != want:
        raise AssertionError(f'{what}: observed {got!r}; expected {want!r}')


def rpc(request, method, params):
    return dict(id=request, method=method, params=params)


def http(path, endpoint):
    with closing(UnixHTTP(path)) as conn:
        conn.request('GET', endpoint)
        response = conn.getresponse()
        body = response.read()
        expect(f'GET {endpoint}: {body!r}', response.status, 200)
        return json.loads(body)


@contextmanager
def gateway(binary, env):
    with subprocess.Popen([binary, 'serve'], env=env) as child:
        try:
            path = Path(env['ARCLET_HOME']) / 'gateway.sock'
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                expect('gateway alive at startup', child.poll(), None)
                try:
                    http(path, '/status')
                    break
                except (FileNotFoundError, ConnectionRefusedError):
                    time.sleep(.05)
            else:
                raise AssertionError(f'{path}: gateway socket did not answer /status in 10s; expected HTTP 200')
            yield path
        finally:
            if child.poll() is None:
                child.terminate()
            try:
                expect('gateway exit after SIGTERM', child.wait(timeout=12), 0)
            except subprocess.TimeoutExpired:
                child.kill()
                child.wait()
                raise AssertionError('gateway still running after 12s; expected clean SIGTERM exit') from None


@contextmanager
def review_client(binary, home, attested):
    # The pinned acp_client handles only responses and updates and fixes the child env.
    # This variant reads raw frames so we can stop at an unanswered agent request.
    env = {'ARCLET_HOME': str(home)}
    if attested:
        env['ARCLET_ACP_WRITE_REVIEW'] = '1'
    with subprocess.Popen([binary, 'acp'], env=env, stdin=subprocess.PIPE,
                          stdout=subprocess.PIPE) as child:
        buffer = bytearray()

        def send(**message):
            child.stdin.write(json.dumps(dict(jsonrpc='2.0', **message)).encode() + b'\n')
            child.stdin.flush()

        def receive(deadline, waiting_for):
            while b'\n' not in buffer:
                remaining = deadline - time.monotonic()
                if remaining <= 0 or not select.select([child.stdout], [], [], remaining)[0]:
                    raise AssertionError(f'ACP timed out with {bytes(buffer)!r}; expected {waiting_for}')
                chunk = os.read(child.stdout.fileno(), 4096)
                if not chunk:
                    raise AssertionError(f'ACP EOF (exit {child.poll()}); expected {waiting_for}')
                buffer.extend(chunk)
                if len(buffer) >= 128 * 1024 and b'\n' not in buffer[:128 * 1024]:
                    raise AssertionError(f'ACP frame exceeds {128 * 1024} bytes; expected a newline within the limit')
            end = buffer.index(b'\n')
            frame = json.loads(buffer[:end])
            del buffer[:end + 1]
            expect('ACP wire version', frame.get('jsonrpc'), '2.0')
            return frame

        def response(request, on_permission=None):
            updates, deadline = [], time.monotonic() + 20
            while True:
                frame = receive(deadline, f'reply to {request!r}')
                if 'id' in frame and 'method' not in frame:
                    expect(f'ACP reply ID in {frame}', frame['id'], request)
                    return frame, updates
                if 'id' in frame and on_permission is not None:
                    on_permission(frame)
                else:
                    expect(f'ACP notification while waiting for {request!r}', frame.get('method'), 'session/update')
                    expect('ACP notification has no ID', 'id' in frame, False)
                    updates.append(frame['params'])

        def call(request, method, params):
            send(**rpc(request, method, params))
            return response(request)

        def finish():
            child.stdin.close()
            expect('ACP exit after stdin EOF', child.wait(timeout=5), 0)
            expect('ACP trailing output after last RPC', bytes(buffer) + child.stdout.read(), b'')

        try:
            hello, updates = call(1, 'initialize', {'protocolVersion': 1})
            expect('ACP initialize', (hello.get('result', {}).get('protocolVersion'), updates), (1, []))
            yield send, call, response, receive, finish
        finally:
            if child.poll() is None:
                child.kill()
                child.wait(timeout=5)


class WriteProvider(preview['Provider']):
    timeout = 5

    def do_POST(self):
        req = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        self.server.requests.append(req)
        step = len(self.server.requests)
        if step == 1:
            delta = {'tool_calls': [dict(self.server.tool_call, index=0)]}
            reason = 'tool_calls'
        elif step == 2:
            delta, reason = {'content': FINAL}, 'stop'
        else:
            self.send_error(400, 'Unexpected fixture request after final answer')
            return
        self.sse({'choices': [{'index': 0, 'delta': delta}]},
                 {'choices': [{'index': 0, 'delta': {}, 'finish_reason': reason}]})


# Like preview-smoke's psql observer, but each SELECT runs read-only and in its
# own connection. The standalone fixture owns a fresh database per scenario.
SNAPSHOT = """SELECT jsonb_build_object(
    'submissions', coalesce((SELECT jsonb_agg(jsonb_build_array(session_id,request_id,task_id))
        FROM arclet_core.submission), '[]'::jsonb),
    'tasks', coalesce((SELECT jsonb_agg(jsonb_build_object(
        'id',id,'parent',parent_id,'kind',kind,'state',state,'input',input,'result',result,
        'wait_id',phase,'wait_signal',wait_signal,'bind',wait_bind,'wake_at',wake_at,
        'approval',checkpoint->'approval','plan',checkpoint->'approval_operation') ORDER BY id)
        FROM arclet_core.task), '[]'::jsonb),
    'intents', coalesce((SELECT jsonb_agg(to_jsonb(i)) FROM arclet_core.intent i), '[]'::jsonb),
    'signals', coalesce((SELECT jsonb_agg(to_jsonb(s)) FROM arclet_core.signal s), '[]'::jsonb),
    'answers', coalesce((SELECT jsonb_agg(jsonb_build_array(task_id,body))
        FROM arclet_core.entry WHERE kind='answer'), '[]'::jsonb))"""


def scenario(binary, pg, root, name, *, allow=False, attested=True, enabled=True, restart=False, edit=False):
    home, workspace = root / 'h', root / 'ws'
    home.mkdir(mode=0o700, parents=True)
    workspace.mkdir(mode=0o700)
    target = workspace / 'note.txt'
    before, after = (b'keep before here\nlast\n', b'keep after here\nlast\n') if edit else (b'before\n', b'after\n')
    target.write_bytes(before)
    target.chmod(0o644)
    original = target.stat()
    tool, args = ('edit_file', {'old_string': 'before', 'new_string': 'after'}) if edit else (
        'write_file', {'content': after.decode()})
    args['path'] = target.name
    wire_call = {'id': CALL, 'type': 'function', 'function': {'name': tool, 'arguments': json.dumps(args)}}
    action, edits = ('edit', 1) if edit else ('overwrite', 0)
    diff = '--- a/note.txt\n+++ b/note.txt\n' + (
        '@@ -1,2 +1,2 @@\n-keep before here\n+keep after here\n last\n' if edit else '@@ -1,1 +1,1 @@\n-before\n+after\n')
    review = dict(tool=tool, action=action, target=target.name, prior_bytes=len(before), result_bytes=len(after),
                  edit_count=edits, mode=0o644, diff=diff, review_complete=True)
    result = OK if allow else DENIED if enabled else OFF
    prompt = f'Run the {name} workspace fixture.'
    user = {'role': 'user', 'content': prompt}
    session_params = {'cwd': str(workspace), 'mcpServers': []}
    db = f'a2w_{root.name}'
    base = f'postgres://arclet@/postgres?host={root.parent}/sock&port=54329&sslmode=disable'
    subprocess.run([pg / 'createdb', f'--maintenance-db={base}', db], check=True, timeout=10)
    dsn = base.replace('/postgres?', f'/{db}?', 1)

    def snapshot():
        return json.loads(subprocess.check_output([pg / 'psql', '-XAt', '-v', 'ON_ERROR_STOP=1', '-d', dsn,
                                                  '-c', SNAPSHOT], text=True, timeout=5,
                                                 env={'PGOPTIONS': '-c default_transaction_read_only=on',
                                                      'PGPASSFILE': '/dev/null'}))

    def disk(written):
        expect('workspace entries (including stage residue)', sorted(p.name for p in workspace.iterdir()), ['note.txt'])
        st = target.lstat()
        expect('note.txt regular file/mode/owner/group/link count',
               (st.st_mode, st.st_uid, st.st_gid, st.st_nlink),
               (stat.S_IFREG | 0o644, original.st_uid, original.st_gid, 1))
        expect('note.txt bytes', target.read_bytes(), after if written else before)
        if written:
            expect(f'note.txt replaced inode {original.st_ino} with {st.st_ino}', st.st_ino == original.st_ino, False)
        else:
            expect('unchanged note.txt identity and timestamps', (st.st_ino, st.st_mtime_ns, st.st_ctime_ns),
                   (original.st_ino, original.st_mtime_ns, original.st_ctime_ns))

    def admission(state):
        expect('admission count', len(state['submissions']), 1)
        bound_session, request, root_id = state['submissions'][0]
        expect('admitted session', bound_session, session)
        expect('request is a hex ID', bool(re.fullmatch(r'[a-f0-9]{32}', request)), True)
        return {'sessionId': session, 'requestId': request}, root_id

    def model_calls(count):
        expect('provider request count and payloads', len(provider.requests), count)
        names = ['list_dir', 'read_file', 'search'] + (['edit_file', 'write_file'] if enabled else [])
        for i, req in enumerate(provider.requests, 1):
            expect(f'model step {i} configuration', (req['model'], req['stream']), ('a2w-fixture', True))
            expect(f'model step {i} declared tools', sorted(t['function']['name'] for t in req.get('tools', [])), sorted(names))
        expect('first model messages', provider.requests[0]['messages'], [user])
        if count == 2:
            msgs = provider.requests[1]['messages']
            expect('second model messages before result', msgs[:-1], [user, {'role': 'assistant', 'content': '', 'tool_calls': [wire_call]}])
            expect('second model correlated tool result',
                   (msgs[-1]['role'], msgs[-1].get('tool_call_id'), json.loads(msgs[-1]['content'])), ('tool', CALL, result))

    offer = pending = None
    responses = []

    def check_offer(frame):
        nonlocal offer, pending
        expect('first and only permission RPC', (offer, frame.get('method')), (None, PERMISSION))
        expect(f'permission request carries a JSON-RPC ID: {frame}', frame.get('id') is not None, True)
        offer = frame
        pending = snapshot()
        ref, root_id = admission(pending)
        expect('pending tasks', [(t['kind'], t['state']) for t in pending['tasks']], [('turn', 'waiting'), ('tool', 'sleeping')])
        child = pending['tasks'][1]
        desc = child['approval'] or {}
        expect('committed approval tuple', (child['parent'], child['wait_signal'], desc.get('session_id'),
               desc.get('root_id'), desc.get('task_id'), desc.get('wait_id'), desc.get('bind')),
               (root_id, 'approval/v1', ref['sessionId'], root_id, child['id'], child['wait_id'], child['bind']))
        expect('committed review', desc.get('review'), review)
        expect('no side records before permission', (pending['intents'], pending['signals'], pending['answers']), ([], [], []))
        disk(False)
        model_calls(1)
        params = frame['params']
        expect('ACP offer session', params['sessionId'], session)
        call = params['toolCall']
        expect('ACP approval target ID', call['toolCallId'], f"approval:{child['id']}:{child['wait_id']}")
        summary = f'{tool}: {action} note.txt ({len(before)} bytes → {len(after)} bytes, {edits} edits, mode 0644; expires '
        expect('ACP approval title', call['title'].split('; expires ')[0] + '; expires ', summary)
        expect('ACP bounded plain-text unified diff', call['content'], [{'type': 'content', 'content': {'type': 'text', 'text': diff}}])
        options = params['options']
        want = [('allow_once', 'Allow once'), ('reject_once', 'Reject once')] if attested else [('reject_once', 'Reject once')]
        expect('ACP one-shot options', [(o['kind'], o['name']) for o in options], want)
        ids = {o['kind']: o['optionId'] for o in options}
        expect('ACP choice IDs are nonempty and distinct', (all(ids.values()), len(set(ids.values()))), (True, len(want)))
        return ids['allow_once' if allow else 'reject_once'] if not restart else None

    def answer(frame):
        expect('permission requested in default-OFF lane', enabled, True)
        option = check_offer(frame)
        responses.append(option)
        send(id=frame['id'], result={'outcome': {'outcome': 'selected', 'optionId': option}})

    with HTTPServer(('127.0.0.1', 0), WriteProvider) as provider:
        provider.requests, provider.tool_call = [], wire_call
        env = dict(ARCLET_HOME=str(home), ARCLET_DSN=dsn, ARCLET_WORKSPACE=str(workspace), ARCLET_MODEL='a2w-fixture',
                   ARCLET_ENDPOINT=f'http://127.0.0.1:{provider.server_port}/chat', PGPASSFILE='/dev/null')
        if enabled:
            env['ARCLET_WORKSPACE_WRITE'] = '1'
        subprocess.run([binary, 'migrate'], env=env, check=True, timeout=15, stdout=subprocess.DEVNULL)
        worker = threading.Thread(target=provider.serve_forever, daemon=True)
        worker.start()
        try:
            with ExitStack() as acp, gateway(binary, env) as sock:
                send, call, response, receive, finish = acp.enter_context(review_client(binary, home, attested))
                opened, updates = call(2, 'session/new', session_params)
                session = opened.get('result', {}).get('sessionId', '')
                expect(f'ACP session/new: {opened}', (bool(re.fullmatch(r'[a-f0-9]{32}', session)), updates), (True, []))
                send(**rpc(3, 'session/prompt', text_prompt(session, prompt)))
                if restart:
                    # Receive the offer but keep ACP alive and silent until SIGTERM
                    # stops the gateway. The context managers unwind in that order.
                    check_offer(receive(time.monotonic() + 20, PERMISSION))
                else:
                    done, updates = response(3, answer)
                    finish()
                    state = snapshot()
                    ref, root_id = admission(state)
                    expect('ACP terminal response', done.get('result', done), {'stopReason': 'end_turn', '_meta': {TURN: ref}})
                    expect('ACP final text', preview['acp_text'](session, updates), FINAL)
                    expect('permission selections', len(responses), int(enabled))
                    model_calls(2)
                    disk(allow)
                    expect('terminal tasks', [(t['kind'], t['state'], t['result']) for t in state['tasks']],
                           [('turn', 'done', {'text': FINAL})] + ([('tool', 'done', result)] if enabled else []))
                    expect('durable answer exactly once', state['answers'], [[root_id, {'text': FINAL}]])
                    expect('session history exactly once', http(sock, f'/session/{session}'),
                           [{'request': ref['requestId'], 'prompt': prompt, 'state': 'done', 'text': FINAL}])
                    intents, signals = [], []
                    if enabled:
                        child = pending['tasks'][1]
                        expect('correlated child input', {k: child['input'].get(k) for k in ('tool', 'args', 'call_digest')},
                               dict(tool=tool, args=args, call_digest=sha256(CALL.encode()).hexdigest()))
                        wait = dict(task_id=child['id'], wait_id=child['wait_id'], bind=child['bind'])
                        signals.append(dict(wait, name='approval/v1', sender=f'local-unix:uid:{os.geteuid()}',
                                            value='allow_once' if allow else 'reject_once'))
                        if allow:
                            intents.append(dict(task_id=child['id'], tool=tool, tool_version=1, replay='unsafe',
                                                args=dict(plan=child['plan'], wait_id=child['wait_id'], bind=child['bind']),
                                                op_key=f"{session}:{child['id']}"))
                    expect('durable decision receipts', state['signals'], signals)
                    expect('durable intents', state['intents'], intents)
                    if name.startswith('S1 '):
                        with preview['acp_client'](binary, str(home)) as (_, _, history_call, _):
                            loaded, replay = history_call(3, 'session/load', dict(session_params, sessionId=session))
                            expect('settled ACP load', loaded.get('result', loaded), {'_meta': {'arclet.dev/loadedSession': session}})
                            expect('ACP history replay', [(u['update']['sessionUpdate'], u['update']['content']['text']) for u in replay],
                                   [('user_message_chunk', prompt), ('agent_message_chunk', FINAL)])
            if restart:
                expect('durable pending rows after SIGTERM', snapshot(), pending)
                with gateway(binary, env):
                    ref, _ = admission(pending)
                    with review_client(binary, home, attested) as (_, call, _, _, finish):
                        loaded, replay = call(2, 'session/load', dict(session_params, sessionId=session))
                        expect('pending ACP load recovers exact request', loaded.get('result', loaded),
                               {'_meta': {'arclet.dev/loadedSession': session, TURN: ref}})
                        expect('pending history has the user prompt only',
                               [(u['update']['sessionUpdate'], u['update']['content']['text']) for u in replay],
                               [('user_message_chunk', prompt)])
                        blocked, updates = call(3, 'session/prompt', text_prompt(session, 'Must not readmit'))
                        expect(f'loaded session refuses a new prompt: {blocked}',
                               (blocked.get('error', {}).get('data'), updates), (ref, []))
                        finish()
                    expect('restart/load leave exact pending rows, no decisions or intents', snapshot(), pending)
                    model_calls(1)
                    disk(False)
        except Exception as exc:
            raise AssertionError(f'{name}: {exc}; provider requests={provider.requests!r}') from exc
        finally:
            provider.shutdown()
            worker.join()
    print(f'PASS: {name}')


def interrupt(signum, _frame):
    raise SystemExit(128 + signum)  # Unwind the ACP and gateway context managers.


if __name__ == '__main__':
    binary, pg, scratch = map(Path, sys.argv[1:])
    signal.signal(signal.SIGTERM, interrupt)
    scenario(binary, pg, scratch / 's1', 'S1 allow once', allow=True)
    scenario(binary, pg, scratch / 's2', 'S2 reject once')
    scenario(binary, pg, scratch / 's3', 'S3 no write-review attestation', attested=False)
    scenario(binary, pg, scratch / 's4', 'S4 default OFF', enabled=False)
    # session/load is history-only (acpSession.created stays false). Do not
    # replace the missing ACP resume path with a privileged HTTP decision.
    scenario(binary, pg, scratch / 's5', 'S5 pending survives restart; history-only load (re-offer/Allow deferred)', restart=True)
    scenario(binary, pg, scratch / 's6', 'S6 unique edit_file replacement', allow=True, edit=True)

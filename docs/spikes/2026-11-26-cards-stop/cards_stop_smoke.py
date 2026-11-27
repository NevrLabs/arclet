#!/usr/bin/env python3
"""Owner GREEN only: composed ACP Stop coverage on the adopted Arclet binary."""
from contextlib import contextmanager
from hashlib import sha256
from http.server import ThreadingHTTPServer
from pathlib import Path
from runpy import run_path
import signal
import subprocess
import sys
from tempfile import TemporaryFile
from threading import Event, Lock, Thread
import time

cards = run_path(str(Path(__file__).resolve().parents[1] / '2026-11-25-cards/tool_cards_smoke.py'))
Check, require, count, decode = (cards[k] for k in ('Check', 'require', 'count', 'decode'))
START, PATCH, PROMPT, BEFORE, AFTER, WRITTEN = (cards[k] for k in
    ('START', 'PATCH', 'PROMPT', 'BEFORE', 'AFTER', 'WRITTEN'))
TARGET = 'demo.txt'
ARGS = {'path': TARGET, 'old_string': 'old', 'new_string': 'new'}
CALL = cards['tool']('call_cards_stop_edit', 'edit_file', ARGS)
CANCELLED = {'cancelled': True}
GATEWAY = 'cards_stop_gateway'
HOLDER = 'cards_stop_holder'
# workspace_write.go:617 -> workspace_undo.go:130, before any lease fence.
EDIT_SELECT = 'SELECT op_key,tool,tool_version,workspace_order,args,replay FROM arclet_core.intent WHERE task_id=$1'

# Keep this independent read usable while the intent table is held. The full
# journal snapshot is read only outside the hold.
CUSTODY = """SELECT to_jsonb(ARRAY(SELECT jsonb_build_object(
    'session',s.session_id,'request',s.request_id,'root',r.id,'root_state',r.state,'root_result',r.result,
    'child',c.id,'child_state',c.state,'child_result',c.result,'input',c.input,
    'attempts',ARRAY(SELECT jsonb_build_array(attempt_no,lease_generation,state)
        FROM arclet_core.attempt WHERE task_id=c.id ORDER BY attempt_no))
    FROM arclet_core.submission s
    JOIN arclet_core.task r ON r.id=s.task_id AND r.session_id=s.session_id AND r.kind='turn' AND r.parent_id IS NULL
    JOIN arclet_core.task c ON c.parent_id=r.id AND c.session_id=s.session_id AND c.kind='tool'))"""


def sql(f, query, stage):
    return cards['checked']([f.pg / 'psql', '-XqAtw', '-v', 'ON_ERROR_STOP=1', '-d', f.dsn, '-c', query],
                            f.read_env, stage, timeout=4).strip()


def wait_for(stage, probe):
    deadline = time.monotonic() + 6
    while time.monotonic() < deadline:
        result = probe()
        if result:
            return result
        time.sleep(.05)
    raise Check(stage + ': timed out')


def holder_pid(f):
    return sql(f, f"""SELECT a.pid FROM pg_stat_activity a JOIN pg_locks l USING (pid)
        WHERE a.datname=current_database() AND a.application_name='{HOLDER}'
        AND l.relation='arclet_core.intent'::regclass AND l.locktype='relation'
        AND l.mode='AccessExclusiveLock' AND l.granted""", 'observe granted intent lock')


@contextmanager
def hold_intent(f):
    # Acquired after first provider open, so admission, readiness and context
    # assembly are not the waiter. Cancel only needs lease/task/attempt rows;
    # failed and active card projections do not read the journal.
    env = dict(f.read_env, PGAPPNAME=HOLDER)
    with TemporaryFile(dir=f.home) as stderr, subprocess.Popen(
            [f.pg / 'psql', '-XqAtw', '-v', 'ON_ERROR_STOP=1', '-d', f.dsn], env=env,
            stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, stderr=stderr) as holder:
        try:
            holder.stdin.write(b'BEGIN READ WRITE; LOCK TABLE arclet_core.intent IN ACCESS EXCLUSIVE MODE;\n')
            holder.stdin.flush()
            pid = wait_for('intent lock granted', lambda: holder_pid(f))
            require(pid.isdecimal(), 'expected exactly one intent lock holder PID')
            yield pid
        finally:
            try:
                holder.communicate(input=b'ROLLBACK;\n', timeout=5)
            except subprocess.TimeoutExpired:
                holder.kill()
                holder.wait()
                raise Check('intent lock holder did not roll back and exit') from None
            count('intent lock holder exit', holder.returncode, 0)
            count('intent lock holder stderr bytes', stderr.tell(), 0)


def blocked_edit(f, holder):
    return sql(f, f"""SELECT a.pid FROM pg_stat_activity a JOIN pg_locks l USING (pid)
        WHERE a.datname=current_database() AND a.pid<>pg_backend_pid()
        AND a.backend_type='client backend' AND a.application_name='{GATEWAY}'
        AND a.state='active' AND a.wait_event_type='Lock' AND a.wait_event='relation'
        AND l.relation='arclet_core.intent'::regclass AND l.locktype='relation'
        AND l.mode='AccessShareLock' AND NOT l.granted
        AND a.query='{EDIT_SELECT}' AND {holder}=ANY(pg_blocking_pids(a.pid))""", 'observe exact edit waiter')


class StopProvider(cards['preview']['Provider']):
    timeout = 8

    def do_POST(self):
        peer = self.server
        try:
            size = int(self.headers['Content-Length'])
            require(0 < size <= 256 * 1024 and self.path == '/chat' and
                    self.headers.get('Authorization') is None, 'unexpected provider request envelope')
            request = decode(self.rfile.read(size), 'Stop provider request')
            with peer.record_lock:
                step = len(peer.requests)
                peer.requests.append(request)
            if step == 0:
                peer.first = peer.fixture.snapshot('before the first provider response')
                peer.first_open.set()
                require(peer.allow_edit.wait(20), 'fixture did not release the scripted edit')
                self.sse({'choices': [{'index': 0, 'delta': {'tool_calls': [dict(CALL, index=0)]}}]},
                         {'choices': [{'index': 0, 'delta': {}, 'finish_reason': 'tool_calls'}]})
            else:
                require(step == 1 and peer.want_final, 'unexpected extra provider request')
                peer.final_open.set()
                # No headers, answer bytes or SSE end marker, even on release.
                peer.release.wait()
        except Exception as exc:
            peer.error = str(exc) if isinstance(exc, Check) else type(exc).__name__
            self.send_error(400)


class StopServer(ThreadingHTTPServer):
    # Count overlapping requests while the final response is held, and join
    # all handlers at close so cleanup cannot hide an extra provider request.
    daemon_threads = False

    def handle_error(self, _request, _address):
        self.error = 'provider handler failed'


@contextmanager
def stop_provider(f, want_final):
    with StopServer(('127.0.0.1', 0), StopProvider) as peer:
        peer.fixture, peer.calls, peer.want_final = f, [CALL], want_final
        peer.requests, peer.error, peer.record_lock = [], None, Lock()
        peer.first_open, peer.allow_edit, peer.final_open, peer.release = (Event() for _ in range(4))
        worker = Thread(target=peer.serve_forever)
        worker.start()
        try:
            yield peer
        finally:
            peer.allow_edit.set()
            peer.release.set()
            peer.shutdown()
            worker.join()


def custody(f, cid, stage):
    rows = decode(sql(f, CUSTODY, stage), stage)
    count(stage + ': admissions with a direct tool child', len(rows), 1)
    row = rows[0]
    require(row['session'] == f.session and cards['ID'].fullmatch(row['request']) and
            cid == f"arclet:{row['root']}:{row['child']}", stage + ': card does not identify the admitted child')
    payload = row['input']
    require(payload.get('tool') == 'edit_file' and payload.get('args') == ARGS and
            payload.get('call_digest') == sha256(CALL['id'].encode()).hexdigest(),
            stage + ': durable child does not match the scripted call')
    count(stage + ': child attempts', len(row['attempts']), 1)
    return row


def effect(f, receipt, *, written, cancelled):
    stage = 'independent journal ' + ('after Stop' if cancelled else 'before settled Stop')
    snap = f.snapshot(stage)
    root, child = receipt['root'], receipt['child']
    require(snap['admissions'] == [[f.session, receipt['request'], root]], stage + ': admission changed')
    require([(t['id'], t['state'], t['result']) for t in snap['tasks']] == [
        (root, 'done' if cancelled else 'running', CANCELLED if cancelled else None),
        (child, 'done', WRITTEN if written else CANCELLED)], stage + ': unexpected root/child verdict or extra task')
    require(not snap['answers'] and snap['waits'] == snap['signals'] == 0, stage + ': stored answer or approval')
    key = f'{f.session}:{child}'
    intents = [dict(child=child, key=key, tool='edit_file', version=1, replay='unsafe',
                    format='workspace-auto-write/v1', ordered=True)] if written else []
    undo = [dict(key=key, path=TARGET, state='applied', before=BEFORE.hex(), after=sha256(AFTER).hexdigest(),
                 settled=True, stamped=True)] if written else []
    count(stage + ': intent count', len(snap['intents']), len(intents))
    count(stage + ': undo count', len(snap['undo']), len(undo))
    require(snap['intents'] == intents and snap['undo'] == undo, stage + ': linked intent/undo proof differs')
    cards['exact_bytes'](f.ws / TARGET, AFTER if written else BEFORE)
    require(sorted(p.name for p in f.ws.iterdir()) == [TARGET], stage + ': extra workspace entry')
    return snap


def stamp(path):
    s = path.stat()
    return s.st_dev, s.st_ino, s.st_mtime_ns, s.st_ctime_ns


def read_prompt(client, updates, stage, until=None):
    deadline = time.monotonic() + 12
    while True:
        frame = client.receive(deadline, stage)
        require(frame is not None, stage + ': EOF is not a prompt result')
        if 'method' not in frame:
            require(until is None, stage + ': prompt replied before the required card')
            require(set(frame) == {'jsonrpc', 'id', 'result'} and type(frame['id']) is int and frame['id'] == 3 and
                    isinstance(frame['result'], dict), stage + ': expected correlated prompt success')
            return frame['result']
        params = client.notification(frame, stage, reject=True)
        if params is not None:
            updates.append((client.frames[-1][0], params))
            if until is not None and until(params['update']):
                return params['update']


def cancel_prompt(f, client, updates, cid, pre, stage):
    client.send(method='session/cancel', params={'sessionId': f.session})  # ID-less notification
    reply = read_prompt(client, updates, stage)
    require(reply.get('stopReason') == 'cancelled' and reply.get('_meta', {}).get(cards['TURN']) ==
            {'sessionId': f.session, 'requestId': pre['request']}, stage + ': wrong Stop reply or turn identity')
    post = custody(f, cid, stage + ': after prompt reply, with ACP stdin open')
    require((post['root'], post['request'], post['root_state'], post['root_result']) ==
            (pre['root'], pre['request'], 'done', CANCELLED), stage + ': root was not durably cancelled')
    return post


def verify_card(f, updates, late, cid, status, value):
    wire = cards['card_frames'](f, updates, late)
    require({u['toolCallId'] for _, _, u in wire} == {cid}, 'expected only the exact durable edit card ID')
    return cards['card'](wire, cid, 'edit', TARGET, status=status, value=value, line=2 if value else None)


def stop_turn(f, peer, name, active):
    target = f.ws / TARGET
    target.write_bytes(BEFORE)
    target.chmod(0o600)
    pinned = stamp(target)
    with f.acp(name) as client:
        opened, updates = client.call(2, 'session/new', {'cwd': str(f.ws), 'mcpServers': []})
        f.session = opened.get('sessionId', '')
        require(cards['ID'].fullmatch(f.session) and not updates, 'session/new did not return a fresh session')
        client.send(id=3, method='session/prompt', params=cards['preview']['text_prompt'](f.session, PROMPT))
        require(peer.first_open.wait(8), 'first provider open did not reach the edit barrier')

        if active:
            with hold_intent(f) as holder:
                peer.allow_edit.set()
                visible = read_prompt(client, updates, 'observe active edit start', lambda u:
                                      u['sessionUpdate'] == START and u.get('kind') == 'edit' and
                                      u.get('status') in ('pending', 'in_progress'))
                cid = visible['toolCallId']
                # The card is projected when the child exists, before pick commits
                # its attempt; the blocked edit SELECT proves the attempt is durable.
                wait_for('edit SELECT blocked before active custody', lambda: blocked_edit(f, holder))
                pre = custody(f, cid, 'before active Stop')
                require((pre['root_state'], pre['root_result'], pre['child_state'], pre['child_result'],
                         pre['attempts'][0][2]) == ('waiting', None, 'running', None, 'running'),
                        'active edit and its attempt must be unsettled')
                cards['exact_bytes'](target, BEFORE)
                # ponytail: span two ACP polls to sample unchanged updates;
                # the exact blocked statement, not this delay, is the barrier.
                time.sleep(.55)
                waiter = wait_for('edit SELECT blocked before active Stop', lambda: blocked_edit(f, holder))
                require(waiter.isdecimal(), 'expected exactly one matching edit waiter before Stop')
                post = cancel_prompt(f, client, updates, cid, pre, name)
                require((post['child_state'], post['child_result'], post['attempts']) ==
                        ('done', CANCELLED, [[*pre['attempts'][0][:2], 'done']]),
                        'the original edit and attempt did not cancel under the hold')
                wait_for('cancelled edit left the intent hold', lambda: not blocked_edit(f, holder))
                require(holder_pid(f) == holder, 'intent lock was released before durable Stop proof')
                print('EVIDENCE: stop-active-card: exact edit SELECT blocked before Stop; original child cancelled before unlock')
        else:
            peer.allow_edit.set()
            visible = read_prompt(client, updates, 'observe committed edit card', lambda u:
                                  u['sessionUpdate'] == PATCH and u.get('status') == 'completed')
            cid = visible['toolCallId']
            require(peer.final_open.wait(8), 'continuation provider request did not reach the answer hold')
            pre = custody(f, cid, 'before settled Stop')
            require((pre['child_state'], pre['child_result'], pre['attempts'][0][2]) == ('done', WRITTEN, 'done'),
                    'completed card must be backed by a settled write and attempt')
            journal = effect(f, pre, written=True, cancelled=False)
            pinned = stamp(target)
            value = cards['diff'](TARGET, BEFORE, AFTER)
            verify_card(f, updates, [], cid, 'completed', value)
            before_stop = len(updates)
            post = cancel_prompt(f, client, updates, cid, pre, name)
            require((post['child_state'], post['child_result'], post['attempts']) ==
                    (pre['child_state'], pre['child_result'], pre['attempts']), 'Stop rewrote the settled edit or attempt')
            count('updates after Stop on the settled edit', len(updates) - before_stop, 0)

        written = post['child_result'] == WRITTEN
        status = 'completed' if written else 'failed'  # independent exact child result/attempt, not the root reply
        settled = effect(f, post, written=written, cancelled=True)
        if not active:
            require((settled['intents'], settled['undo']) == (journal['intents'], journal['undo']),
                    'Stop did not retain the committed journal')
        require(stamp(target) == pinned, 'Stop altered the seeded/settled file identity or timestamps')
        value = cards['diff'](TARGET, BEFORE, AFTER) if written else None
        # This assertion sees only pre-reply frames, with stdin still open. EOF
        # is used below only to check for late notifications and permissions.
        verify_card(f, updates, [], cid, status, value)
        late = client.finish()
        require(not late and all(p['update']['sessionUpdate'] in (START, PATCH) for _, p in updates),
                'unexpected non-card update or update after Stop reply')
        count('ACP permission requests through EOF', len(client.permissions), 0)
    require(peer.first['admissions'] == settled['admissions'], 'first provider open did not see the exact admission')
    cards['provider_control'](peer, [WRITTEN] if written else [])
    return post['request'], cid, status, settled, pinned


def reload_after_stop(f, peer, stopped):
    request, cid, status, settled, pinned = stopped
    before = len(peer.requests)
    with f.acp('reload-after-stop') as client:
        _, updates = client.call(2, 'session/load', {'sessionId': f.session, 'cwd': str(f.ws), 'mcpServers': []})
        late = client.finish()
    start, _ = verify_card(f, updates, late, cid, status, None)
    require(not late and all(p['update']['sessionUpdate'] in (START, PATCH, 'user_message_chunk') for _, p in updates),
            'cancelled reload emitted an unexpected update')
    users = [(i, p['update']) for i, (_, p) in enumerate(updates) if p['update']['sessionUpdate'] == 'user_message_chunk']
    require(users and all(i < start and u.get('messageId') == 'user:' + request for i, u in users) and
            cards['text'](updates, 'user_message_chunk') == PROMPT, 'reload did not replay the original user prompt before its card')
    count('provider requests on reload', len(peer.requests) - before, 0)
    count('ACP permission requests on reload through EOF', len(client.permissions), 0)
    require(f.snapshot('independent readback after reload') == settled, 'reload changed durable tasks or effects')
    cards['exact_bytes'](f.ws / TARGET, BEFORE)
    require(stamp(f.ws / TARGET) == pinned, 'reload changed the seeded file identity or timestamps')


def run(binary, pg, scratch, traces):
    failures = []

    def report(name, fn):
        try:
            result = fn()
        except Exception as exc:
            failures.append(name)
            safe = str(exc) if isinstance(exc, Check) else f'unexpected {type(exc).__name__} (details withheld)'
            print(f'FAIL: {name}: {safe}')
            return None
        print(f'PASS: {name}')
        return result

    def baseline():
        f = cards['Fixture'](binary, pg, scratch / 'base', traces)
        with cards['turn'](f, 'composed', read=True, hold=2.0):
            cards['composed_oracle'](f)
            cards['edit_wire'](f)
            cards['read_wire'](f)

    def stop_case(name, active):
        reached = False
        try:
            f = cards['Fixture'](binary, pg, scratch / ('active' if active else 'settled'), traces)
            f.env['ARCLET_DSN'] = f.dsn + '&application_name=' + GATEWAY
            with stop_provider(f, want_final=not active) as peer, f.serve(peer, False):
                reached = True
                result = report(name, lambda: stop_turn(f, peer, name, active))
                if active and result is not None:
                    report('reload-after-stop', lambda: reload_after_stop(f, peer, result))
                elif active:
                    print('NOT REACHED: reload-after-stop (active Stop did not pass)')
            if result is not None:
                # Recount after the gateway is down and provider handlers have joined.
                cards['provider_control'](peer, [] if active else [WRITTEN])
        except Exception as exc:
            failures.append(name)
            safe = str(exc) if isinstance(exc, Check) else f'unexpected {type(exc).__name__} (details withheld)'
            print(f'FAIL: {name} {"teardown" if reached else "setup"}: {safe}')
            if active and not reached:
                print('NOT REACHED: reload-after-stop (active Stop setup failed)')

    report('composed-control', baseline)
    stop_case('stop-active-card', True)
    stop_case('stop-after-settled-card', False)
    return bool(failures)


if __name__ == '__main__':
    if len(sys.argv) != 6 or sys.argv[1] != 'green':
        sys.exit('usage: cards_stop_smoke.py green <binary> <pg-bin> <scratch> <private-trace-dir>')
    signal.signal(signal.SIGTERM, cards['interrupt'])
    signal.signal(signal.SIGINT, cards['interrupt'])
    sys.exit(run(*map(Path, sys.argv[2:])))

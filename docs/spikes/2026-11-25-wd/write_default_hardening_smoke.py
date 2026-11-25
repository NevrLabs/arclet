#!/usr/bin/env python3
"""Owner-run composed acceptance on adopted bytes; see run-write-default-hardening.sh."""
from contextlib import ExitStack, contextmanager, nullcontext
from hashlib import sha256
from http.server import HTTPServer
import json
import os
from pathlib import Path
import re
from runpy import run_path
import signal
import subprocess
import sys
from tempfile import TemporaryFile
import threading
import time

wd = run_path(str(Path(__file__).with_name('write_default_smoke.py')))
Fixture, WriteProvider = wd['Fixture'], wd['WriteProvider']
acp_client, gateway, http = wd['acp_client'], wd['gateway'], wd['http']
expect, image, rpc = wd['expect'], wd['image'], wd['rpc']
CALL, MODEL, FINAL, TURN = (wd[k] for k in ('CALL', 'MODEL', 'FINAL', 'TURN'))
OK, DENIED, UNDO = wd['OK'], wd['DENIED'], wd['UNDO_TABLE']
TOOLS = sorted(wd['READS'] + wd['WRITES'])
PROMPT = 'Run the write-default hardening fixture turn.'
BEFORE, AFTER, MODE = b'hardening pre-image\n', b'hardening post-image\n', 0o640
CAP, REVIEW_SCAN, RECORDS = 1 << 20, (1 << 20) + (8 << 10), 1024
LOCK_KEY = 741419  # on the disposable database only


def poll(stage, fn, timeout):
    until = time.monotonic() + timeout
    while time.monotonic() < until:
        value = fn()
        if value:
            return value
        time.sleep(.04)
    raise AssertionError(f'{stage}: expected observation before {timeout}s; observed none')


class Hardening(Fixture):
    seed_session = None

    def snapshot(self, stage):
        rows = super().snapshot(stage)
        if self.seed_session is not None:
            # Exclude only the already settled budget seed, not unexpected admissions.
            ids = {t['id'] for t in rows['tasks'] if t['session'] == self.seed_session}
            rows['tasks'] = [t for t in rows['tasks'] if t['id'] not in ids]
            for key, index in (('submissions', 2), ('answers', 0)):
                rows[key] = [r for r in rows[key] if r[index] not in ids]
            for key in ('intents', 'signals'):
                rows[key] = [r for r in rows[key] if r['task_id'] not in ids]
        return rows

    def child(self, state, stage, status, result):
        matches = self.matching_children(state)
        expect(f'{stage}: matching children / total tasks', (len(matches), len(state['tasks'])), (1, 2))
        child = matches[0]
        expect(f'{stage}: child state', child['state'], status)
        expect(f'{stage}: child result is exact', child['result'] == result, True)
        return child

    def record(self, stage):
        return json.loads(self.sql(f"""SELECT coalesce(jsonb_agg(to_jsonb(u)), '[]')
            FROM {UNDO} u JOIN arclet_core.intent i USING (op_key)
            JOIN arclet_core.task t ON t.id=i.task_id WHERE t.session_id='{self.session}'""", stage))

    def linked(self, state, child, before, after, disposition):
        self.op_key = f"{self.session}:{child['id']}"
        intents = state['intents']
        expect(f'{disposition}: one immutable automatic intent',
               [(i['task_id'], i['op_key'], i['tool'], i['tool_version'], i['replay'],
                 i['args'].get('format'), (i['workspace_order'] or 0) > 0) for i in intents],
               [(child['id'], self.op_key, self.tool, 1, 'unsafe', 'workspace-auto-write/v1', True)])
        records = self.record(f'{disposition}: read committed undo row')
        expect(f'{disposition}: undo row count', len(records), 1)
        row = records[0]
        expect(f'{disposition}: undo key, version, path, disposition, absent',
               (row['op_key'], row['version'], row['path'], row['disposition'], row['pre_absent']),
               (self.op_key, 1, self.target.name, disposition, before is None))  # owner repair: disposition was omitted from the expected tuple
        expect(f'{disposition}: install-bound scope and intent path',
               (row['install_scope'] == self.sql("SELECT encode(scope,'hex') FROM arclet_core.standing_memory WHERE singleton",
                                                 f'{disposition}: read bound install'),
                1 <= len(row['root_scope'].encode()) <= 1024,
                (row['root_scope'], row['path']) == (intents[0]['args']['scope'], intents[0]['args']['path'])),
               (True, True, True))
        expect(f'{disposition}: post digest', row['post_sha256'], sha256(after).hexdigest())
        if before is not None:
            expect(f'{disposition}: exact journaled pre-image and metadata',
                   (row['pre_bytes'] == '\\x' + before[0].hex(), row['pre_mode'], row['pre_uid'], row['pre_gid']),
                   (True, *before[1:4]))
        else:
            expect(f'{disposition}: absence has no pre-image fields',
                   tuple(row[k] for k in ('pre_bytes', 'pre_mode', 'pre_uid', 'pre_gid', 'pre_stamp')), (None,) * 5)
        return row

    def disk(self, stage, before):
        current = image(self.target)
        # Include identity and timestamps: changing a file and writing the same bytes back is not a no-op.
        summary = lambda im: None if im is None else (len(im[0]), sha256(im[0]).hexdigest(), *im[1:])
        expect(stage, summary(current), summary(before))

    def restored(self, before, applied):
        self.undo()
        restored = image(self.target)
        expect('offline undo restores exact bytes/mode/uid/gid', restored is not None and restored[:4] == before[:4], True)
        rows = self.record('offline undo: read retained record after restore')
        expect('offline undo: retained count', len(rows), 1)
        row = rows[0]
        expect('offline undo: restored disposition, restore stage, settlement',
               (row['disposition'], row['restore_stage'] is not None, row['settled_at'] is not None),
               ('restored', True, True))
        changed = {'disposition', 'restore_stage', 'settled_at'}
        expect('offline undo: original journal fields retained',
               all(row[k] == v for k, v in applied.items() if k not in changed), True)


@contextmanager
def provider_for(f, tool, args):
    f.tool, f.args = tool, args
    f.permissions, f.transitions = [], []
    f.wire = {'id': CALL, 'type': 'function', 'function': {'name': tool, 'arguments': json.dumps(args)}}

    def observe(stage):
        state = f.snapshot(stage)
        f.transitions.append((stage, state))
        return state

    with HTTPServer(('127.0.0.1', 0), WriteProvider) as provider:
        f.requests = provider.requests = []
        provider.tool_call, provider.observe, provider.observer_error = f.wire, observe, None
        f.env['ARCLET_ENDPOINT'] = f'http://127.0.0.1:{provider.server_port}/chat'
        worker = threading.Thread(target=provider.serve_forever, daemon=True)
        worker.start()
        try:
            yield observe
        finally:
            provider.shutdown()
            worker.join()
            if provider.observer_error is not None:
                raise provider.observer_error


def start_prompt(f, send, call):
    opened, updates = call(2, 'session/new', {'cwd': str(f.workspace), 'mcpServers': []})
    f.session = opened.get('result', {}).get('sessionId', '')
    expect('ACP new session ID shape / updates', (bool(re.fullmatch(r'[a-f0-9]{32}', f.session)), len(updates)), (True, 0))
    send(**rpc(3, 'session/prompt', wd['text_prompt'](f.session, PROMPT)))


def verify_turn(f, sock, result):
    ref, root = f.admission(f.state)
    expect('first model open has same committed admission', f.admission(f.transitions[0][1]) == (ref, root), True)
    expect('one durable root answer', f.state['answers'] == [[root, {'text': FINAL}]], True)
    expect('terminal durable root', [(t['parent'], t['kind'], t['state'], t['result'] == {'text': FINAL})
           for t in f.state['tasks'] if t['id'] == root], [(None, 'turn', 'done', True)])
    expect('one root history result', http(sock, f'/session/{f.session}') == [
        {'request': ref['requestId'], 'prompt': PROMPT, 'state': 'done', 'text': FINAL}], True)
    expect('provider requests: initial tool call then follow-up', len(f.requests), 2)
    for step, req in enumerate(f.requests, 1):
        expect(f'provider request {step}: model and streaming', (req['model'] == MODEL, req['stream']), (True, True))
        expect(f'provider request {step}: default offers',
               sorted(t['function']['name'] for t in req.get('tools', [])), TOOLS)
    messages = [{'role': 'user', 'content': PROMPT}]
    expect('first provider open: exact prompt', f.requests[0]['messages'] == messages, True)
    followup = f.requests[1]['messages']
    expect('post-tool open: exact call in prefix', followup[:-1] == messages + [
        {'role': 'assistant', 'content': '', 'tool_calls': [f.wire]}], True)
    reply = followup[-1]
    expect('post-tool open: correlated tool result',
           (reply['role'], reply.get('tool_call_id') == CALL, json.loads(reply['content']) == result), ('tool', True, True))
    f.child(f.state, 'terminal DB readback', 'done', result)
    return ref


def turn(f, tool, args, result, *, before_reject=None, after_turn=None, setup=nullcontext):
    with provider_for(f, tool, args) as observe, gateway(f.binary, f.env) as sock, setup():
        def permission(frame):
            expect('ACP permission before decision: expected prompt', before_reject is not None, True)
            reject = before_reject(observe('ACP permission before reject: committed wait'), frame)
            send(id=frame['id'], result={'outcome': {'outcome': 'selected', 'optionId': reject}})

        with acp_client(f.binary, f.home, permission, f.permissions) as (send, call, response, finish):
            start_prompt(f, send, call)
            done, updates = response(3, 'ACP terminal reply after reject' if before_reject else 'ACP terminal reply without approval')
            finish()
        f.state = observe('after ACP terminal reply and EOF')
        ref = verify_turn(f, sock, result)
        expect('ACP terminal result and correlated committed admission', done.get('result') ==
               {'stopReason': 'end_turn', '_meta': {TURN: ref}}, True)
        expect('ACP final text', wd['preview']['acp_text'](f.session, updates) == FINAL, True)
        if after_turn is not None:
            after_turn()


def write(f, after=AFTER):
    return {'path': f.target.name, 'content': after.decode()}


def seed(f, data=BEFORE):
    f.target.write_bytes(data)
    f.target.chmod(MODE)
    return image(f.target)


def expect_applied(f, child, before, after):
    expect('automatic write: waits / receipts / ACP permission frames', f.approval_counts(), (0, 0, 0))
    current = image(f.target)
    expect('automatic write: exact post bytes and preserved metadata',
           current is not None and current[:4] == (after, *before[1:4]), True)
    row = f.linked(f.state, child, before, after, 'applied')
    dev, ino = f.target.stat().st_dev, current[4]
    expect('applied journal binds the actual post-file identity and is settled',
           (row['apply_stage'], (row['post_stamp'] or '').startswith(f'{dev}:{ino}:'), row['settled_at'] is not None),
           (f'{dev}:{ino}', True, True))
    return row


def overwrite_journaled(f):
    before = seed(f)
    turn(f, 'write_file', write(f), OK)
    child = f.child(f.state, 'overwrite', 'done', OK)
    row = expect_applied(f, child, before, AFTER)
    f.restored(before, row)
    expect('overwrite and undo: no stage residue', sorted(p.name for p in f.workspace.iterdir()), [f.target.name])


def no_write(f, state, stage, before, retained, entries):
    expect(f'{stage}: no intent and no linked undo row for the attempted turn',
           (len(state['intents']), len(f.record(f'{stage}: read committed journal'))), (0, 0))
    expect(f'{stage}: journal baseline intact', retained(), True)
    f.disk(f'{stage}: target unchanged', before)
    expect(f'{stage}: workspace entries unchanged', sorted(p.name for p in f.workspace.iterdir()), entries)


def journal_empty(f):
    return f.sql(f'SELECT count(*) FROM {UNDO}', 'read global undo count') == '0'


def fallback(f, tool, args, before, result_bytes, *, retained=None, setup=nullcontext, complete=True):
    receipt = []
    retained = retained or (lambda: journal_empty(f))
    entries = sorted(p.name for p in f.workspace.iterdir())
    expect('fallback setup: seeded target and no staging files',
           (f.target.name in entries, any(p.startswith('.arclet-stage-') for p in entries)), (True, False))

    def before_reject(state, frame):
        ref, root = f.admission(state)
        child = f.child(state, 'before reject', 'sleeping', None)
        expect('before reject: committed waiting root', [t['state'] for t in state['tasks'] if t['id'] == root], ['waiting'])
        desc = child['approval'] or {}
        wait, bind = child['wait_id'], child['bind']
        expect('before reject: bound descriptor for exact child',
               (child['wait_signal'], desc.get('name'), desc.get('version'), desc.get('session_id'),
                desc.get('root_id'), desc.get('task_id'), desc.get('wait_id'), desc.get('bind')),
               (wd['APPROVAL'], wd['APPROVAL'], 1, ref['sessionId'], root, child['id'], wait, bind))
        expect('before reject: first committed wait with valid bind', (wait, bool(re.fullmatch(r'[0-9a-f]{64}', bind or ''))), (1, True))
        expect('before reject: exact committed deadline still in force', f.sql(f"""SELECT count(*) FROM arclet_core.task
            WHERE id={child['id']} AND state='sleeping' AND wake_at > clock_timestamp()
            AND (checkpoint->'approval'->>'deadline')::timestamptz=wake_at""", 'read exact approval deadline'), '1')
        expect('before reject: approval-plan format', (child['plan'] or {}).get('format'), 'workspace-write/v1')
        review = desc.get('review', {})
        fields = ('tool', 'action', 'target', 'prior_bytes', 'result_bytes', 'edit_count', 'mode', 'review_complete')
        expect('before reject: typed review', tuple(review.get(k) for k in fields),
               (tool, 'edit' if tool == 'edit_file' else 'overwrite', f.target.name, len(before[0]),
                result_bytes, int(tool == 'edit_file'), before[1], complete))
        expect('before reject: no decision or answer yet', (len(state['signals']), len(state['answers'])), (0, 0))
        params = frame['params']
        expect('before reject: ACP wire ID, exact wait and full-review text',
               (bool(frame.get('id')), params['sessionId'], params['toolCall']['toolCallId'],
                params['toolCall']['content'] == [{'type': 'content', 'content': {'type': 'text', 'text': review['diff']}}]),
               (True, f.session, f"approval:{child['id']}:{wait}", True))
        options = params['options']
        expect('before reject: unattested ACP offers reject only',
               [(o['kind'], o['name'], bool(o['optionId'])) for o in options], [('reject_once', 'Reject once', True)])
        no_write(f, state, 'before reject', before, retained, entries)
        receipt.append(dict(task_id=child['id'], wait_id=wait, name=wd['APPROVAL'], value='reject_once',
                            bind=bind, sender=f'local-unix:uid:{os.geteuid()}'))
        return options[0]['optionId']

    def after_turn():
        expect('after reject: one exact durable receipt', (len(receipt), f.state['signals'] == receipt), (1, True))
        expect('after reject: waits / receipts / ACP permission frames', f.approval_counts(), (1, 1, 1))
        no_write(f, f.state, 'after reject', before, retained, entries)

    turn(f, tool, args, DENIED, before_reject=before_reject, after_turn=after_turn, setup=setup)


def fallback_over_cap(f, size, old_size):
    # UTF-8, no NULs, sole literal match on its own line. The short edit's
    # diff fits; the at-scan edit clips but is still valid for Reject.
    old = 'z' * old_size
    data = old.encode() + b'\n' + (b'x\n' * size)[:size - old_size - 1]
    args = {'path': f.target.name, 'old_string': old, 'new_string': 'Z'}
    expect('over-cap setup: exact pre-image bytes and one match', (len(data), data.count(old.encode())), (size, 1))
    post_size = len(data) - len(old) + 1
    expect('over-cap setup: fits edit output and OpenAI 16 KiB arguments limits',
           (post_size <= CAP, len(json.dumps(args).encode()) <= 16 << 10), (True, True))
    before = seed(f, data)
    if size <= REVIEW_SCAN:
        fallback(f, 'edit_file', args, before, post_size, complete=size < REVIEW_SCAN)
    else:
        turn(f, 'edit_file', args, {'error': 'workspace_input_too_large'})
        expect('past review scan: waits / receipts / ACP frames', f.approval_counts(), (0, 0, 0))
        no_write(f, f.state, 'past review scan', before, lambda: journal_empty(f), [f.target.name])


def budget_digest(f):
    return json.loads(f.sql(f"""SELECT jsonb_build_array(count(*), coalesce(sum(octet_length(pre_bytes)),0),
           count(*) FILTER (WHERE disposition='applied' AND settled_at >= clock_timestamp() - interval '30 days'
             AND install_scope=(SELECT encode(scope,'hex') FROM arclet_core.standing_memory WHERE singleton)),
           encode(sha256(convert_to(coalesce(string_agg(to_jsonb(u)::text || to_jsonb(i)::text, E'\\n' ORDER BY u.op_key),''),
             'UTF8')), 'hex')) FROM {UNDO} u JOIN arclet_core.intent i USING (op_key)""",
                            'read whole budget and immutable-intent digest'))


def fallback_budget_full(f):
    f.target = f.workspace / 'seed.txt'
    turn(f, 'write_file', write(f), OK)
    source = f.child(f.state, 'budget seed: genuine create', 'done', OK)
    f.linked(f.state, source, None, AFTER, 'applied')
    # Clone a real absent-create row with its exact valid plan, bound scope,
    # mode/hash/stamps and state. Use fresh terminal task PKs, session:task
    # keys and positive sequence values for both FKs in 0001/0014. The seed
    # session is separate; only the per-install budget affects the test turn.
    f.sql(f"""WITH children AS (
        INSERT INTO arclet_core.task(session_id,parent_id,kind,state,input,result)
        SELECT t.session_id,t.parent_id,t.kind,t.state,t.input,t.result FROM arclet_core.task t
        CROSS JOIN generate_series(1,{RECORDS - 1}) WHERE t.id={source['id']}
        RETURNING id,session_id
      ), intents AS (
        INSERT INTO arclet_core.intent(task_id,tool,tool_version,replay,args,op_key,workspace_order)
        SELECT c.id,i.tool,i.tool_version,i.replay,i.args,c.session_id||':'||c.id,nextval('arclet_core.workspace_write_order')
        FROM children c CROSS JOIN arclet_core.intent i WHERE i.task_id={source['id']}
        RETURNING op_key
      ) INSERT INTO {UNDO}(op_key,version,install_scope,root_scope,path,pre_absent,post_sha256,
                          apply_stage,post_stamp,disposition,settled_at)
        SELECT i.op_key,u.version,u.install_scope,u.root_scope,u.path,u.pre_absent,u.post_sha256,
               u.apply_stage,u.post_stamp,u.disposition,u.settled_at
        FROM intents i CROSS JOIN {UNDO} u WHERE u.op_key='{f.op_key}'""", 'seed 1023 unexpired journal rows via SQL', write=True)
    baseline = budget_digest(f)
    expect('budget seed: exactly record cap, zero byte pressure, all unexpired and bound', baseline[:3], [RECORDS, 0, RECORDS])
    seed_file = f.target
    seed_image = image(seed_file)
    f.target = f.workspace / 'note.txt'
    before = seed(f)
    f.seed_session = f.session

    def retained():
        current = budget_digest(f)
        expect('budget readback: exact count / bytes / unexpired rows', current[:3], baseline[:3])
        expect('budget readback: all journal and intent rows unchanged', current[3], baseline[3])
        return image(seed_file) == seed_image

    fallback(f, 'write_file', write(f), before, len(AFTER), retained=retained)


@contextmanager
def journal_fault(f):
    # Install only AFTER gateway schema-readiness; the catalog pins triggers.
    f.sql(f"""CREATE SEQUENCE public.wdh_fault_seen;
      CREATE FUNCTION public.wdh_raise() RETURNS trigger LANGUAGE plpgsql AS $$
      BEGIN
        PERFORM nextval('public.wdh_fault_seen'); -- nontransactional witness
        RAISE EXCEPTION 'fixture: journal insertion unavailable';
      END; $$;
      CREATE TRIGGER wdh_fault BEFORE INSERT ON {UNDO}
      FOR EACH ROW EXECUTE FUNCTION public.wdh_raise()""", 'install scratch insert exception', write=True)
    try:
        yield
    finally:
        f.sql(f"""DROP TRIGGER wdh_fault ON {UNDO}; DROP FUNCTION public.wdh_raise();
            DROP SEQUENCE public.wdh_fault_seen""", 'remove scratch insert exception', write=True)


def fallback_journal_unavailable(f):
    before = seed(f)

    def retained():
        # Shipping INSERT order is intent then undo, in one transaction. The
        # exception must precede any durable intent; nextval survives rollback.
        return (journal_empty(f) and f.sql('SELECT last_value,is_called FROM public.wdh_fault_seen',
                                           'confirm one failing journal insertion') == '1|t')

    # Check both sides of Reject with the fault still installed.
    fallback(f, 'write_file', write(f), before, len(AFTER), retained=retained, setup=lambda: journal_fault(f))
    expect('journal fault removed after reject', f.sql(f"""SELECT count(*) FROM pg_trigger
        WHERE tgrelid='{UNDO}'::regclass AND tgname='wdh_fault'""", 'read fault trigger catalog after cleanup'), '0')


@contextmanager
def crash_gateway(f):
    # The donor's gateway enforces exit 0; the sacrificial serve must be reaped
    # with -SIGKILL instead. Use its normal helpers everywhere else.
    env = dict(f.env, ARCLET_DSN=f.dsn + '&application_name=wdh_gateway')
    with TemporaryFile(dir=f.home) as out, TemporaryFile(dir=f.home) as err, subprocess.Popen(
            [f.binary, 'serve'], env=env, stdin=subprocess.DEVNULL, stdout=out, stderr=err) as child:
        try:
            sock = f.home / 'gateway.sock'

            def ready():
                expect(f'crash gateway startup alive (stderr bytes={err.tell()})', child.poll(), None)
                try:
                    return http(sock, '/status')
                except (FileNotFoundError, ConnectionRefusedError):
                    return None

            poll('crash gateway /status', ready, 10)
            yield child
        finally:
            if child.poll() is None:
                child.kill()
                child.wait(timeout=5)


@contextmanager
def crash_barrier(f, victim, after_rename):
    column = 'disposition' if after_rename else 'apply_stage'
    condition = "NEW.disposition = 'applied'" if after_rename else 'NEW.apply_stage IS NOT NULL'
    # An AFTER trigger waits inside the specific apply transaction, not in any
    # of the initial journal reads or INSERTs. Never leave it installed at restart.
    f.sql(f"""CREATE FUNCTION public.wdh_hold() RETURNS trigger LANGUAGE plpgsql SET lock_timeout TO '0' AS $$
      BEGIN
        PERFORM pg_advisory_xact_lock({LOCK_KEY});
        RETURN NEW;
      END; $$;
      CREATE TRIGGER wdh_hold AFTER UPDATE OF {column} ON {UNDO}
      FOR EACH ROW WHEN ({condition}) EXECUTE FUNCTION public.wdh_hold()""", 'install scratch apply barrier', write=True)
    try:
        env = dict(f.pg_env, PGAPPNAME='wdh_holder')
        with TemporaryFile(dir=f.home) as out, TemporaryFile(dir=f.home) as err, subprocess.Popen(
                [f.pg / 'psql', '-XqAtw', '-v', 'ON_ERROR_STOP=1', '-d', f.dsn], env=env,
                stdin=subprocess.PIPE, stdout=out, stderr=err) as holder:
            try:
                holder.stdin.write(f'BEGIN; SELECT pg_advisory_xact_lock({LOCK_KEY});\n'.encode())
                holder.stdin.flush()
                pid = poll('independent advisory-lock holder ready', lambda: f.sql(f"""SELECT a.pid FROM pg_stat_activity a
                    JOIN pg_locks l USING (pid) WHERE a.datname=current_database() AND a.application_name='wdh_holder'
                    AND l.locktype='advisory' AND l.classid=0 AND l.objid={LOCK_KEY} AND l.objsubid=1 AND l.granted""",
                    'identify granted advisory lock'), 5)
                expect('one advisory-lock holder PID', pid.isdecimal(), True)
                yield int(pid)
            finally:
                # Even a failed oracle must not release a blocked live writer.
                if victim.poll() is None:
                    victim.kill()
                    victim.wait(timeout=5)
                try:
                    holder.communicate(input=b'ROLLBACK;\n', timeout=5)
                except subprocess.TimeoutExpired:
                    holder.kill()
                    holder.wait(timeout=5)
                    raise AssertionError('advisory-lock holder: expected rollback/exit; observed timeout') from None
                expect('advisory-lock holder exit and stderr bytes', (holder.returncode, err.tell()), (0, 0))
    finally:
        f.sql(f'DROP TRIGGER wdh_hold ON {UNDO}; DROP FUNCTION public.wdh_hold()', 'remove scratch apply barrier', write=True)


def attempts(f, child_id):
    return json.loads(f.sql(f"""SELECT jsonb_agg(jsonb_build_array(attempt_no,lease_generation,state) ORDER BY attempt_no)
        FROM arclet_core.attempt WHERE task_id={child_id}""", 'read exact tool attempts and lease generations'))


def crash_order(f, after_rename):
    before = seed(f)
    prefix = f"UPDATE arclet_core.workspace_undo SET {'disposition=' if after_rename else 'apply_stage='}"

    def no_permission(_):
        raise AssertionError('crash order: expected zero ACP approval requests; observed a permission frame')

    with provider_for(f, 'write_file', write(f)) as observe, ExitStack() as pins:
        pins.enter_context(f.target.open('rb'))  # keep the original inode allocated
        with crash_gateway(f) as victim, crash_barrier(f, victim, after_rename) as blocker, acp_client(
                f.binary, f.home, no_permission, f.permissions) as (send, call, _, _):
            start_prompt(f, send, call)
            def blocked():
                return f.sql(f"""SELECT pid FROM pg_stat_activity
                    WHERE datname=current_database() AND pid<>pg_backend_pid() AND backend_type='client backend'
                    AND application_name='wdh_gateway' AND state='active' AND wait_event_type='Lock' AND wait_event='advisory'
                    AND starts_with(query,'{prefix}') AND {blocker}=ANY(pg_blocking_pids(pid))""", 'read gateway barrier wait')

            pid = poll('apply barrier: exact gateway statement blocked', blocked, 5)
            expect('apply barrier: one exact blocked backend PID', len(pid.splitlines()), 1)
            expect('apply barrier: PID format', pid.isdecimal(), True)
            state = observe('apply barrier: independent committed snapshot before SIGKILL')
            child = f.child(state, 'at apply barrier', 'running', None)
            expect('apply barrier: phase zero and no approval wait',
                   (child['wait_id'], child['wait_signal'], child['approval'], len(state['signals'])), (0, None, None, 0))
            pending = f.linked(state, child, before, AFTER, 'pending')
            initial_attempts = attempts(f, child['id'])
            expect('apply barrier: exactly one running child attempt',
                   [(a[0], a[2]) for a in initial_attempts], [(1, 'running')])
            at_kill = image(f.target)
            expect('apply barrier: target still exists', at_kill is not None, True)
            dev, ino = f.target.stat().st_dev, at_kill[4]
            expect('before kill: unsettled record', (pending['post_stamp'], pending['settled_at'], len(state['answers'])), (None, None, 0))
            stages = list(f.workspace.glob('.arclet-stage-*'))
            if after_rename:
                expect('after rename: target is the recorded replacement',
                       (at_kill[:4] == (AFTER, *before[1:4]), at_kill[4] != before[4], pending['apply_stage'], len(stages)),
                       (True, True, f'{dev}:{ino}', 0))
            else:
                f.disk('before rename: exact original is still on disk', before)
                expect('before rename: one stage, not yet committed', (len(stages), pending['apply_stage']), (1, None))
                expect('before rename: exact staged replacement', image(stages[0])[:4] == (AFTER, *before[1:4]), True)
            order = 'after rename, before settlement' if after_rename else 'after journal commit, before rename'
            print(f'  crash barrier: {order}; exact gateway SQL blocked, committed DB and disk checked', flush=True)
            # Keep the observed inode alive across replay: a second rename cannot
            # accidentally pass by reusing the old inode number.
            observed = pins.enter_context(f.target.open('rb'))
            victim.kill()
            expect('sacrificial gateway reaped with SIGKILL', victim.wait(timeout=5), -signal.SIGKILL)
            # Do not release the barrier and let the old UPDATE finish. PID
            # came from the exact pg_blocking_pids observation above.
            f.sql(f'SET client_min_messages=error; SELECT pg_terminate_backend({int(pid)},3000)',
                  'retire only the killed gateway backend before releasing lock', write=True)
            poll('dead gateway backend retired while barrier held', lambda: f.sql(
                f'SELECT count(*) FROM pg_stat_activity WHERE pid={int(pid)}', 'confirm backend retired') == '0', 5)
            f.disk('after SIGKILL before releasing barrier: target unchanged', at_kill)
            expect('after SIGKILL: exact pending journal retained',
                   f.record('read pending undo after backend retirement') == [pending], True)
            expect('after SIGKILL: original attempt was not retried before the kill',
                   attempts(f, child['id']), initial_attempts)
        # Wait on shipping lease expiry/reconciliation; no lease mutation and no
        # second prompt. The first ACP pipe was deliberately dropped at SIGKILL.
        def answer():
            snapshot = f.snapshot('poll committed root answer after restart')
            return snapshot if snapshot['answers'] else None

        with gateway(f.binary, f.env) as sock:
            ref, root = f.admission(state)
            f.state = poll('replacement gateway: original root settles after lease takeover', answer, 45)
            verify_turn(f, sock, OK)
            row = expect_applied(f, f.child(f.state, 'recovered child', 'done', OK), before, AFTER)
            expect('restart: same admission and same immutable intent',
                   (f.admission(f.state) == (ref, root), f.state['intents'] == state['intents']), (True, True))
            changed = {'apply_stage', 'post_stamp', 'settled_at', 'disposition'}
            expect('restart: original undo row retained', all(row[k] == v for k, v in pending.items() if k not in changed), True)
            replayed = attempts(f, child['id'])
            expect('replay: interrupted original and one successful attempt',
                   [(a[0], a[2]) for a in replayed], [(1, 'interrupted'), (2, 'done')])
            expect('replay: new lease generation', replayed[1][1] > replayed[0][1] == initial_attempts[0][1], True)
            if after_rename:
                f.disk('replay after rename: exact post inode and stamp, no duplicate replacement', at_kill)
                expect('replay after rename: same recorded stage identity', row['apply_stage'], pending['apply_stage'])
            expect('replay: target inode equality to pinned kill image',
                   f.target.stat().st_ino == os.fstat(observed.fileno()).st_ino, after_rename)
            with acp_client(f.binary, f.home, no_permission, f.permissions) as (_, call, _, finish):
                loaded, updates = call(2, 'session/load', {'sessionId': f.session, 'cwd': str(f.workspace), 'mcpServers': []})
                expect('ACP restart history is the original session', loaded.get('result', {}).get('_meta') ==
                       {'arclet.dev/loadedSession': f.session}, True)
                expect('ACP restart replays original prompt and answer once',
                       [(u['update']['sessionUpdate'], u['update']['content']['text']) for u in updates] ==
                       [('user_message_chunk', PROMPT), ('agent_message_chunk', FINAL)], True)
                finish()
        f.restored(before, row)


def main(binary, pg, scratch):
    make = lambda name: Hardening(binary, pg, scratch / name, 'green')
    arms = (
        ('overwrite-journaled', lambda: overwrite_journaled(make('overwrite'))),
        ('fallback-over-cap', lambda: fallback_over_cap(make('cap'), CAP + 1, 6)),
        ('fallback-over-cap/at-review-scan', lambda: fallback_over_cap(make('scan'), REVIEW_SCAN, 8193)),
        ('fallback-over-cap/past-review-scan', lambda: fallback_over_cap(make('past'), REVIEW_SCAN + 1, 8194)),
        ('fallback-budget-full', lambda: fallback_budget_full(make('budget'))),
        ('fallback-journal-unavailable', lambda: fallback_journal_unavailable(make('fault'))),
        ('crash-orders/before-rename', lambda: crash_order(make('crash_pre'), False)),
        ('crash-orders/before-settlement', lambda: crash_order(make('crash_post'), True)),
    )
    failures = 0
    for name, run in arms:
        try:
            run()
        except AssertionError as exc:
            print(f'FAIL: {name}: {exc}', flush=True)
            failures += 1
        except Exception as exc:
            print(f'FAIL: {name}: setup/transport error ({type(exc).__name__})', flush=True)
            failures += 1
        else:
            print(f'PASS: {name}', flush=True)
    return int(failures != 0)


if __name__ == '__main__':
    if len(sys.argv) != 5 or sys.argv[1] != 'green':
        sys.exit('usage: write_default_hardening_smoke.py green ARCLET PG_BIN SCRATCH')
    signal.signal(signal.SIGTERM, wd['interrupt'])
    sys.exit(main(*(Path(p).resolve(strict=True) for p in sys.argv[2:])))

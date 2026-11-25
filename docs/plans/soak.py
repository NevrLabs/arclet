#!/usr/bin/env python3
"""Run via run-soak.sh on a private PostgreSQL 18 fixture, never a live DSN."""
import argparse
from collections import Counter
from contextlib import closing, contextmanager
from http.server import ThreadingHTTPServer
from io import BytesIO
import json
import os
from pathlib import Path
import random
from runpy import run_path
import secrets
import signal
import subprocess
import sys
import threading
import time

smoke = run_path(str(Path(__file__).with_name('preview-smoke.py')))
UnixHTTP, Provider = smoke['UnixHTTP'], smoke['Provider']
ANSWER = 'partial 🌈 then final'
RECONCILE_BOUND = 8  # fair-drive-design.md:22 (strictly less than, after DB expiry)
TOOL = 'mcp__fixture__probe'
TOOL_RESULT = 'fixture read result'
COMPACT_INSTRUCTION = 'Summarize facts, decisions and unresolved work as historical data.'
SUMMARY = 'Earlier fixture turns finished.'


def mcp_peer():
    # Same stdio dialect as the SR-03 D4 fixture; no external effects.
    for line in sys.stdin:
        req = json.loads(line)
        if req['method'] == 'initialize':
            result = dict(protocolVersion='2025-06-18', capabilities={'tools': {}},
                          serverInfo={'name': 'fixture', 'version': '1'})
        elif req['method'] == 'tools/list':
            result = {'tools': [dict(name='probe', description='Fixture read-only probe',
                                     inputSchema=dict(type='object', properties={},
                                                      additionalProperties=False, required=[]))]}
        elif req['method'] == 'tools/call':
            assert req['params'] == {'name': 'probe', 'arguments': {}}, req['params']
            time.sleep(0.3)
            result = {'content': [{'type': 'text', 'text': TOOL_RESULT}]}
        else:
            continue
        try:
            print(json.dumps(dict(jsonrpc='2.0', id=req['id'], result=result)), flush=True)
        except BrokenPipeError:
            return  # killed gateway; stdin also closes when it dies


def tool_prompt(prompt):
    return prompt.startswith('soak-direct-') and int(prompt.rsplit('-', 1)[1]) % 4 == 0


class TaggedStream(Provider):
    def do_POST(self):
        # Reuse the preview stub's auth and actual SSE bytes. Only tag the input
        # so repeated attempts can be attributed to the original turn.
        if self.headers.get('Authorization') != 'Bearer ' + self.server.fixture_token:
            self.send_error(401)
            return
        request = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        if request['messages'][0] == {'role': 'system', 'content': COMPACT_INSTRUCTION}:
            assert not request.get('tools')
            self.sse({'choices': [{'delta': {'content': SUMMARY}}]},
                     {'choices': [{'delta': {}, 'finish_reason': 'stop'}]})
            return
        message = request['messages'][-1]
        followup = message['role'] == 'tool'
        prompt = next(m['content'] for m in reversed(request['messages']) if m['role'] == 'user')
        assert prompt.startswith('soak-'), prompt
        if not followup and tool_prompt(prompt):
            assert any(t['function']['name'] == TOOL for t in request.get('tools', [])), prompt
        if followup:
            assert tool_prompt(prompt) and TOOL_RESULT in message['content'], (prompt, message)
        with self.server.lock:
            self.server.calls_by_prompt[prompt] += 1
            first = self.server.calls_by_prompt[prompt] == 1
        if tool_prompt(prompt) and not followup:
            self.sse({'choices': [{'delta': {'tool_calls': [{'index': 0, 'id': 'call_probe',
                       'type': 'function', 'function': {'name': TOOL, 'arguments': '{}'}}]}}]},
                     {'choices': [{'delta': {}, 'finish_reason': 'tool_calls'}]})
            return
        self.server.active.prompt = prompt
        self.server.active.delay = 3 if first and prompt.startswith(('soak-crash-', 'soak-cancel-')) else 0.12
        message['content'] = 'stream fixture'
        payload = json.dumps(request).encode()
        self.headers.replace_header('Content-Length', str(len(payload)))
        self.rfile = BytesIO(payload)
        super().do_POST()


class StreamRelease:
    def __init__(self, provider):
        self.provider = provider

    def wait(self, timeout):
        # Provider calls this after flushing its first SSE chunk.
        p = self.provider
        with p.lock:
            p.started.add(p.active.prompt)
        time.sleep(min(timeout, p.active.delay))
        return True


@contextmanager
def fixture():
    with ThreadingHTTPServer(('127.0.0.1', 0), TaggedStream) as p:
        p.calls, p.fixture_token = 0, secrets.token_hex(24)
        p.calls_by_prompt, p.started = Counter(), set()
        p.active, p.lock = threading.local(), threading.Lock()
        p.live_release = StreamRelease(p)
        worker = threading.Thread(target=p.serve_forever, daemon=True)
        worker.start()
        try:
            yield p
        finally:
            p.shutdown()
            worker.join()


# A single statement gives a consistent view of admissions, leases, results,
# attempts and the committed reply (excluding provisional/aborted stream text).
TASKS = """
SELECT jsonb_build_object('at', extract(epoch FROM clock_timestamp()),
                          'tasks', coalesce(jsonb_agg(to_jsonb(q) ORDER BY q.id), '[]')) FROM (
    SELECT t.id, t.parent_id, t.session_id AS session,
           coalesce(p.input->>'prompt', t.input->>'prompt', t.input #>> '{}') AS prompt,
           t.state, t.result, t.kind, t.crash_count, t.input->>'tool' AS tool,
           (SELECT count(*) FROM arclet_core.context_event c
            WHERE c.task_id=t.id AND c.root_task_id=t.parent_id AND c.disposition='compacted') AS publications,
           (SELECT op_key FROM arclet_core.intent i WHERE i.task_id=t.id AND i.replay='safe') AS op_key,
           ARRAY(SELECT request_id FROM arclet_core.submission s WHERE s.task_id=t.id
                 AND s.session_id=t.session_id ORDER BY request_id) AS requests,
           (SELECT count(*) FROM arclet_core.submission s WHERE s.task_id=t.id) AS submissions,
           (SELECT count(*) FROM arclet_core.attempt a WHERE a.task_id=t.id) AS attempts,
           (SELECT count(*) FROM arclet_core.attempt a WHERE a.task_id=t.id AND a.state='interrupted') AS interrupted,
           (SELECT count(*) FROM arclet_core.attempt a WHERE a.task_id=t.id AND a.state='running'
              AND a.runtime_id=l.runtime_id AND a.lease_generation=l.generation) AS running_owner,
           ARRAY(SELECT a.attempt_no FROM arclet_core.attempt a
                 WHERE a.task_id=t.id AND a.state='interrupted' ORDER BY a.attempt_no) AS interrupted_ids,
           a.attempt_no AS running_attempt, extract(epoch FROM a.started_at) AS running_since,
           l.runtime_id IS NOT NULL AND l.expires_at IS NOT NULL AS has_lease,
           l.generation, extract(epoch FROM l.expires_at) AS expires_at,
           greatest(0, extract(epoch FROM statement_timestamp()-l.expires_at)) AS expired_seconds,
           ARRAY(SELECT jsonb_build_array(e.id, e.body->>'text', e.session_id,
                      ARRAY(SELECT o.id FROM arclet_core.outbox o WHERE o.entry_id=e.id ORDER BY o.id))
                 FROM arclet_core.entry e WHERE e.task_id=t.id AND e.kind='answer' ORDER BY e.id) AS answers
    FROM arclet_core.task t LEFT JOIN arclet_core.lease l ON l.session_id=t.session_id
    LEFT JOIN arclet_core.task p ON p.id=t.parent_id
    LEFT JOIN arclet_core.attempt a ON a.task_id=t.id AND a.state='running'
) q
"""


def until(predicate, seconds, label):
    deadline = time.monotonic() + seconds
    while True:
        result = predicate()
        if result:
            return result
        assert time.monotonic() < deadline, f'timed out: {label}'
        time.sleep(0.05)


class Soak:
    def __init__(self, binary, psql, scratch, provider):
        self.binary, self.provider = binary, provider
        scratch = scratch.resolve()
        assert scratch.stat().st_uid == os.getuid() and scratch.stat().st_mode & 0o077 == 0
        socket = scratch / 'sock'
        assert (socket / '.s.PGSQL.54329').is_socket()
        dsn = f'postgres://arclet@/postgres?host={socket}&port=54329&sslmode=disable'
        self.psql = [psql, '-XwAt', '-v', 'ON_ERROR_STOP=1', '-d', dsn, '-c']
        self.env = dict(PATH=os.environ['PATH'], ARCLET_DSN=dsn, ARCLET_HOME=str(scratch / 'home'),
                        ARCLET_MODEL='fixture', ARCLET_PROVIDER_SECRET='fixture', ARCLET_ALLOW_PLAINTEXT_SECRET='1',
                        ARCLET_ENDPOINT=f'http://127.0.0.1:{provider.server_port}/chat')
        self.env['ARCLET_MCP_STDIO'] = json.dumps(dict(server='fixture', command=sys.executable,
            args=['-u', str(Path(__file__).resolve()), '--mcp-peer'], cwd=str(scratch),
            env_allow=[], revision='fixture-v1', tools={'probe': 'safe'}))
        self.path = Path(self.env['ARCLET_HOME']) / 'gateway.sock'
        self.expected, self.task_ids, self.committed = {}, {}, {}
        self.cancelled = set()
        self.running, self.reconciled = {}, set()
        self.children = {}
        self.max_reconcile = 0
        self.gateway = None
        self.kills = self.restarts = self.checks = self.admissions = 0
        assert self.sql("SELECT to_regnamespace('arclet_core') IS NULL") == 't', 'fixture database must be empty'
        self.cli('init')  # Applies the current migrations and initializes the private install key.
        versions = self.sql('SELECT string_agg(version::text, \',\' ORDER BY version) FROM arclet_core.schema_version')
        assert versions == ','.join(map(str, range(1, 13))), ('expected migrations 0001–0012', versions)
        print('schema migrations=0001..0012')
        self.cli('secrets', 'set', 'fixture', '--origin', self.env['ARCLET_ENDPOINT'].removesuffix('/chat'),
                 prompt=provider.fixture_token + '\n')  # SR-07: provider secrets bind to an origin

    def sql(self, statement):
        return subprocess.check_output(self.psql + [statement], env={'PATH': os.environ['PATH']},
                                       text=True, timeout=5).strip()

    def cli(self, *args, prompt=None):
        return subprocess.run([self.binary, *args], env=self.env, input=prompt,
                              text=True, stdout=subprocess.PIPE, timeout=10, check=True).stdout

    def http(self, method, path, status=200, payload=None):
        with closing(UnixHTTP(self.path)) as conn:
            conn.request(method, path, None if payload is None else json.dumps(payload),
                         {'Content-Type': 'application/json'})
            reply = conn.getresponse()
            body = reply.read()
            assert reply.status == status, (method, path, reply.status, body)
            return json.loads(body)

    def start(self):
        assert self.gateway is None
        self.started_at = float(self.sql('SELECT extract(epoch FROM clock_timestamp())'))
        self.gateway = subprocess.Popen([self.binary, 'serve'], env=self.env)

        def ready():
            assert self.gateway.poll() is None, f'gateway exited {self.gateway.returncode}'
            try:
                self.http('GET', '/sessions')
            except (FileNotFoundError, ConnectionError):
                return False
            return True

        until(ready, 5, 'gateway readiness')

    def kill(self):
        assert self.gateway.poll() is None, f'gateway exited before SIGKILL: {self.gateway.returncode}'
        self.gateway.kill()
        assert self.gateway.wait(timeout=5) == -signal.SIGKILL
        self.gateway = None
        self.kills += 1
        self.snapshot()  # Capture the dead owner's final attempt and lease, before takeover.

    def close(self):
        if self.gateway is not None:
            self.gateway.terminate()
            try:
                self.gateway.wait(timeout=8)
            except subprocess.TimeoutExpired:
                self.gateway.kill()
                self.gateway.wait(timeout=5)
                raise

    def post(self, session, request, prompt):
        ack = self.http('POST', f'/session/{session}', 202, {'request': request, 'prompt': prompt})
        assert ack['request'] == request and ack['state'] == 'accepted', ack
        self.expected[prompt] = (session, request, False)

    def check_leases(self, rows, observed_at):
        running = {}
        for row in rows:
            task = row['id']
            for attempt in row['interrupted_ids']:
                key = task, attempt
                if key in self.reconciled:
                    continue
                assert key in self.running, ('unmeasured interrupted attempt', key, row)
                expiry, generation = self.running[key]
                latency = observed_at - expiry
                self.max_reconcile = max(self.max_reconcile, latency)
                print(f'reconciled task={task} session={row["session"]} prompt={row["prompt"]} '
                      f'attempt={attempt} generation={generation} expiry={expiry:.6f} '
                      f'observed_at={observed_at:.6f} latency_ms={latency * 1000:.3f}')
                assert 0 <= latency < RECONCILE_BOUND and row['generation'] > generation, (
                    'expired lease reconciled outside SR-03 bound or without a new fence', latency, row)
                self.reconciled.add(key)
            if row['state'] == 'running' or row['running_attempt'] is not None:
                assert row['state'] == 'running' and row['has_lease'] and row['running_owner'] == 1, (
                    'running task lacks a matching lease and attempt', row)
                assert row['expired_seconds'] < RECONCILE_BOUND, ('unreconciled expired lease', row)
                running[task, row['running_attempt']] = row['expires_at'], row['generation']
        self.running = running

    def snapshot(self, final=False):
        # Sample the provider first: each HTTP call follows a committed attempt.
        with self.provider.lock:
            calls = self.provider.calls_by_prompt.copy()
        sample = json.loads(self.sql(TASKS))
        rows = sample['tasks']
        self.admissions = sum(row['submissions'] for row in rows)
        self.check_leases(rows, sample['at'])
        seen, pending, children = set(), set(), set()
        for row in rows:
            prompt, task = row['prompt'], row['id']
            if row['parent_id'] is not None:
                kind = row['kind']
                assert (prompt in self.expected
                        and (row['session'], row['parent_id']) == (self.expected[prompt][0], self.task_ids[prompt])
                        and not row['submissions'] and not row['answers']), ('unexpected child lineage', row)
                # Compaction may publish more than one batch per root; unlike a
                # tool call it is not identified solely by the parent prompt.
                if kind == 'context_compact':
                    key = (kind, task)
                    if row['state'] == 'done':
                        assert row['result'] == {'text': SUMMARY} and row['publications'] == 1, (
                            'compaction did not publish its fixture summary exactly once', row)
                else:
                    key = (kind, prompt)
                    assert kind == 'tool' and row['tool'] == TOOL and tool_prompt(prompt), ('unexpected child kind', row)
                    if row['state'] in ('done', 'faulted'):
                        assert row['op_key'] == f'{row["session"]}:{task}', ('missing safe tool intent', row)
                    if row['state'] == 'done':
                        assert row['result'] == [TOOL_RESULT], ('tool did not return the fixture result', row)
                assert key not in children and self.children.setdefault(key, task) == task, (
                    'duplicate or replaced child', row)
                children.add(key)
                if row['state'] == 'faulted':
                    assert (row['result'] == {'error': 'restart_limit'}
                            and row['interrupted'] == row['crash_count'] >= 5), ('unexpected child fault', row)
                elif row['state'] != 'done':
                    pending.add(prompt)
                continue
            assert prompt in self.expected and prompt not in seen, ('unexpected/duplicate task', row)
            seen.add(prompt)
            session, request, _ = self.expected[prompt]
            assert (row['session'], row['requests'], row['submissions'], row['kind']) == (
                session, [request], 1, 'turn'), ('submission/task cardinality or identity', row)
            assert self.task_ids.setdefault(prompt, task) == task, ('admission replaced', row)
            assert calls[prompt] <= row['attempts'], ('more provider calls than attempts', calls[prompt], row)
            state, result, answers = row['state'], row['result'] or {}, row['answers']
            if prompt in self.cancelled:
                assert state == 'done' and result == {'cancelled': True} and not answers and calls[prompt] == 1, (
                    'mid-stream cancellation did not settle without reply text', row)
            elif state == 'done':
                assert (result == {'text': ANSWER} and len(answers) == 1 and answers[0][1:3] == [ANSWER, session]
                        and len(answers[0][3]) == 1 and row['attempts'] >= 1), (
                            'done turn lacks exactly one matching committed reply', row)
                assert not tool_prompt(prompt) or calls[prompt] >= 2, ('tool turn skipped provider follow-up', row)
                assert self.committed.setdefault(prompt, answers[0]) == answers[0], ('committed reply replaced', row)
            else:
                assert not answers and prompt not in self.committed, ('early or lost committed reply', row)
                if state == 'faulted':
                    assert result == {'error': 'restart_limit'} and row['interrupted'] == row['crash_count'] >= 5, (
                        'unexpected turn failure', row)
                else:
                    pending.add(prompt)
        assert self.children.keys() <= children, ('missing tool child', self.children.keys() - children)
        assert calls.keys() <= seen, ('provider called without a tracked task', calls.keys() - seen)
        for prompt in self.expected.keys() - seen:
            # A due one-shot may still be queued for dispatch, but can't vanish
            # after admission and must be admitted by the final snapshot.
            assert self.expected[prompt][2] and prompt not in self.task_ids, ('missing admission', prompt)
            pending.add(prompt)
        if final:
            assert not pending, ('work did not settle', sorted(pending))
        self.checks += 1
        return rows, pending

    def chat(self, session, prompt):
        assert self.cli('chat', session, prompt=prompt + '\n').endswith(f'Arclet: {ANSWER}\n> ')
        # The scriptable client chooses its own request ID. Read it by the
        # unique fixture prompt, then require that same ID on every snapshot.
        request = self.sql(f"""SELECT s.request_id FROM arclet_core.submission s
            JOIN arclet_core.task t ON t.id=s.task_id
            WHERE s.session_id='{session}' AND t.input->>'prompt'='{prompt}'""")
        assert len(request) == 32 and all(c in '0123456789abcdef' for c in request), (prompt, request)
        self.expected[prompt] = (session, request, False)

    def schedule(self, session, prompt):
        at = int(time.time()) + 1
        output = self.cli('schedule', 'add', '-session', session, '-name', prompt,
                          '-at', time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(at)), prompt)
        schedule_id = int(output.split()[2])
        self.expected[prompt] = (session, f'sched-{schedule_id}-{at}', True)

    def cancel_stream(self, session, request, prompt):
        def streaming():
            with self.provider.lock:
                return prompt in self.provider.started

        until(streaming, 5, f'{prompt} first provider chunk')
        result = self.http('POST', f'/session/{session}/{request}/cancel')
        assert result['request'] == request and result['state'] == 'cancelled' and not result.get('text'), result
        self.cancelled.add(prompt)

    def random_kills(self, seed, iterations, continuous):
        rng = random.Random(seed)
        modes = Counter()
        for i in range(1, iterations + 1):
            session, request = f'direct-{rng.randrange(6)}', f'direct-{i}'
            prompt = f'soak-{request}'
            if i % 20 == 1:
                self.chat(f'cli-{i}', f'soak-cli-{i}')
            if i % 10 == 1:
                self.schedule(f'schedule-{i % 3}', f'soak-schedule-{i}')
            if i % 20 == 2:
                cancel = f'cancel-{i}'
                self.post(cancel, cancel, f'soak-{cancel}')
                self.cancel_stream(cancel, cancel, f'soak-{cancel}')
            self.post(session, request, prompt)
            delay = rng.uniform(0.02, 0.45)
            time.sleep(delay)
            rows, _ = self.snapshot()
            running = [r for r in rows if (r['running_since'] or 0) >= self.started_at
                       and r['expired_seconds'] == 0]
            modes['running' if running else 'idle'] += 1
            modes['tool'] += any(r['kind'] == 'tool' and r['op_key'] for r in running)
            active = [(r['prompt'], r['kind']) for r in running]
            # Log before signalling, so a failed restart identifies the last kill.
            print(f'iteration={i} delay_ms={delay * 1000:.1f} request={request} session={session} running={active}')
            self.kill()
            self.start()
            self.restarts += 1
            self.snapshot()  # Inspect before replay can mask a lost admission.
            self.post(session, request, prompt)
            if not continuous and i % 25 == 0:
                until(lambda: not self.snapshot()[1], 50, f'burst ending at iteration {i} settles')
        # The turnaround budget here is for all work, not the per-lease bound
        # enforced by every snapshot, including throughout this drain.
        print('final drain: no further kills or admissions')
        until(lambda: not self.snapshot()[1], 90, 'all acknowledged turns and one-shots settle')
        rows, _ = self.snapshot(final=True)
        roots = [r for r in rows if r['parent_id'] is None]
        tools = [r for r in rows if r['kind'] == 'tool']
        compactions = [r for r in rows if r['kind'] == 'context_compact']
        outcomes = Counter('cancelled' if r['prompt'] in self.cancelled else r['state'] for r in roots)
        with self.provider.lock:
            calls = sum(self.provider.calls_by_prompt.values())
        assert iterations < 20 or (modes['running'] and modes['idle'] and outcomes['cancelled']), 'missing soak coverage'
        assert iterations < 200 or (modes['tool'] and any(r['interrupted'] for r in tools)), 'no tool crash coverage'
        print(f'PASS: seed={seed} random_kills={iterations} prekill_running={modes["running"]} '
              f'prekill_idle={modes["idle"]} prekill_tool={modes["tool"]} '
              f'sessions={len({r["session"] for r in rows})} admissions={len(roots)} '
              f'direct_ids={iterations + 1 + len(self.cancelled)} '
              f'cli_ids={sum(p.startswith("soak-cli-") for p in self.expected)} '
              f'schedule_ids={sum(s[2] for s in self.expected.values())} '
              f'done={outcomes["done"]} cancelled={outcomes["cancelled"]} faulted={outcomes["faulted"]} '
              f'tool_children={len(tools)} tool_interruptions={sum(r["interrupted"] for r in tools)} '
              f'compaction_children={len(compactions)} publications={sum(r["publications"] for r in compactions)} '
              f'interruptions={sum(r["interrupted"] for r in rows)} '
              f'provider_calls={calls} attempts={sum(r["attempts"] for r in rows)} violations=0')

    def warmup(self):
        prompt, session, request = 'soak-crash-0', 'warmup', 'crash-0'
        self.post(session, request, prompt)
        endpoint = f'/session/{session}/{request}/live'
        until(lambda: self.http('GET', endpoint).get('text') == 'partial 🌈', 5, 'committed live checkpoint')
        self.kill()
        self.start()
        self.restarts += 1
        self.snapshot()
        self.post(session, request, prompt)  # Same ID and payload after a real interrupted attempt.
        until(lambda: not self.snapshot()[1], 38, 'natural lease expiry and interrupted turn recovery')
        rows, _ = self.snapshot(final=True)
        assert len(rows) == 1 and rows[0]['interrupted'] == 1 and rows[0]['attempts'] == 2, rows
        print('PASS: SIGKILL after a committed checkpoint; natural lease takeover replayed exactly one attempt')
        return rows[0]['id']


def deadline(*_):
    raise TimeoutError('soak exceeded its 1100s lock budget')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('binary')
    parser.add_argument('psql')
    parser.add_argument('scratch', type=Path)
    parser.add_argument('--seed', type=int, default=66)
    parser.add_argument('--iterations', type=int, default=200, choices=range(1, 1001), metavar='1..1000')
    parser.add_argument('--oracle-red', action='store_true', help='remove one committed reply in the disposable DB')
    parser.add_argument('--continuous', action='store_true', default=True, help='no between-burst drains (default)')
    parser.add_argument('--no-continuous', dest='continuous', action='store_false', help='drain every 25 kills')
    args = parser.parse_args()
    signal.signal(signal.SIGALRM, deadline)
    signal.alarm(1100)
    print(f'seed={args.seed} requested_random_kills={args.iterations} oracle_red={args.oracle_red} '
          f'continuous={args.continuous} reconcile_bound_ms=<{RECONCILE_BOUND * 1000}')
    with fixture() as provider:
        soak = Soak(args.binary, args.psql, args.scratch, provider)
        try:
            soak.start()
            task = soak.warmup()
            if args.oracle_red:
                soak.sql(f"""DELETE FROM arclet_core.outbox WHERE entry_id IN
                    (SELECT id FROM arclet_core.entry WHERE task_id={task} AND kind='answer');
                    DELETE FROM arclet_core.entry WHERE task_id={task} AND kind='answer'""")
                soak.snapshot(final=True)
                raise RuntimeError('negative control did not detect missing reply')
            soak.random_kills(args.seed, args.iterations, args.continuous)
        finally:
            print(f'census seed={args.seed} kills={soak.kills} restarts={soak.restarts} '
                  f'admissions={soak.admissions} snapshots={soak.checks} reconciled={len(soak.reconciled)} '
                  f'max_reconcile_ms={soak.max_reconcile * 1000:.3f}')
            soak.close()


if __name__ == '__main__':
    if sys.argv[1:] == ['--mcp-peer']:
        mcp_peer()
    else:
        main()

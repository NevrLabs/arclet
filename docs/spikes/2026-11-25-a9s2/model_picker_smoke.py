#!/usr/bin/env python3
"""A9 slice 2: run only via run-model-picker.sh in disposable gate scratch."""
from contextlib import closing, contextmanager
from copy import deepcopy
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
from threading import Thread
import time

preview = run_path(str(Path(__file__).resolve().parents[2] / 'plans/preview-smoke.py'))
UnixHTTP = preview['UnixHTTP']
TURN = 'arclet.dev/turn'
REPLY = 'Model picker fixture complete.'
PROBE, MARKER = 'a9s2-positive-probe-b', 'a9s2-next-prompt'
A = {'provider': 'a', 'model': 'fixture-a'}
B = {'provider': 'b', 'model': 'fixture-b:2026'}  # provider/model split at the first colon
A_VALUE, B_VALUE = 'a:' + A['model'], 'b:' + B['model']
LABELS = ('Fixture A', 'Fixture B')
CHAT_PATH = '/a9s2/v1/chat/completions'
SECRET_NAME = 'fixture_a9s2_secret_name'
SECRET_VALUE = b'fixture-a9s2-secret-value\n'  # synthetic; never sent to either recorder
MUTEX = 'ARCLET_MODELS is mutually exclusive with ARCLET_ENDPOINT, ARCLET_MODEL, and ARCLET_PROVIDER_SECRET'
BAD_CONFIG = 'invalid ARCLET_MODELS'
DRAIN = 'ARCLET_MODELS requires draining unsettled model-bearing tasks without a frozen model_selection'
UNKNOWN = {'unknown_provider': 'Unknown provider', 'unknown_model': 'Unknown model for provider'}
UNKNOWN_PROVIDER = {'provider': 'unlisted-provider', 'model': B['model']}
UNKNOWN_MODEL = {'provider': B['provider'], 'model': 'unlisted-model'}
LEGACY_REFUSAL_DETAIL = 'Expected sessionId, configId, and a valid skill value'


class Check(AssertionError):
    """Only fixture-owned, safe diagnostics are included in receipts."""


def require(ok, stage):
    if not ok:
        raise Check(stage)


def command(argv, env, stage, *, stdin=subprocess.DEVNULL, timeout=15):
    try:
        return subprocess.run(argv, env=env, stdin=stdin, capture_output=True,
                              text=True, encoding='utf-8', timeout=timeout)
    except subprocess.TimeoutExpired:
        raise Check(f'{stage}: command timed out') from None


def checked(argv, env, stage, **kwargs):
    result = command(argv, env, stage, **kwargs)
    require(result.returncode == 0 and not result.stderr,
            f'{stage}: exit={result.returncode}, stderr bytes={len(result.stderr)}')
    return result.stdout


def http(sock, method, route, body=None):
    with closing(UnixHTTP(sock)) as conn:
        conn.request(method, route, body, {'Content-Type': 'application/json'} if body is not None else {})
        with conn.getresponse() as response:
            return response.status, response.getheader('Cache-Control'), response.read(256 * 1024 + 1)


class Recorder(preview['Provider']):
    def log_message(self, _fmt, *_args):
        pass

    def do_POST(self):
        self.connection.settimeout(5)
        try:
            size = int(self.headers['Content-Length'])
            if not 0 < size <= 256 * 1024:
                raise ValueError
            body = json.loads(self.rfile.read(size))
            prompt = next(m['content'] for m in reversed(body['messages']) if m['role'] == 'user')
            if not isinstance(prompt, str) or not isinstance(body['model'], str):
                raise ValueError
        except (KeyError, StopIteration, TypeError, ValueError, OSError):
            self.server.invalid += 1
            self.send_error(400)
            return
        # Answer valid misroutes too, so a wrong origin cannot turn into a setup failure.
        self.server.requests.append((prompt, body['model'], self.path, body['stream'] is True,
                                     self.headers.get('Authorization') is None))
        self.sse({'choices': [{'index': 0, 'delta': {'content': REPLY}}]},
                 {'choices': [{'index': 0, 'delta': {}, 'finish_reason': 'stop'}]})


class RecorderServer(HTTPServer):
    def handle_error(self, _request, _address):
        self.invalid += 1  # no raw exceptions or request data in the receipt


@contextmanager
def recorder():
    with RecorderServer(('127.0.0.1', 0), Recorder) as server:
        server.requests, server.invalid = [], 0
        server.base = f'http://127.0.0.1:{server.server_port}/a9s2/v1'
        thread = Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            yield server
        finally:
            server.shutdown()
            thread.join()


class Fixture:
    def __init__(self, binary, pg, root, a, b, *, init=False):
        self.binary, self.pg, self.a, self.b = binary, pg, a, b
        self.home = root / 'h'
        self.home.mkdir(mode=0o700, parents=True)
        self.sock = self.home / 'gateway.sock'
        self.config = root / 'models.json'
        self.pg_env = {'HOME': str(self.home), 'PGPASSFILE': str(root / 'absent.pgpass')}
        db = 'a9s2_' + root.name
        base = f'postgres://arclet@/postgres?host={root.parent}/sock&port=54329&sslmode=disable'
        self.dsn = base.replace('/postgres?', f'/{db}?', 1)
        checked([pg / 'createdb', '--no-password', f'--maintenance-db={base}', db], self.pg_env, 'create scratch DB')
        self.cli_env = {'HOME': str(self.home), 'ARCLET_HOME': str(self.home)}
        self.env = dict(self.cli_env, PGPASSFILE=self.pg_env['PGPASSFILE'], ARCLET_DSN=self.dsn)
        checked([binary, 'init' if init else 'migrate'], self.env, 'initialize scratch DB')
        self.catalog = {'default': A, 'providers': [
            {'id': choice['provider'], 'wire': 'openai-chat', 'base_url': server.base, 'secret': '',
             'models': [{'id': choice['model'], 'label': label, 'context_tokens': 8192}]}
            for choice, server, label in zip((A, B), (a, b), LABELS)
        ]}

    def legacy(self, origin='a'):
        server, model = (self.a, A['model']) if origin == 'a' else (self.b, B['model'])
        return dict(self.env, ARCLET_ENDPOINT=server.base + '/chat/completions', ARCLET_MODEL=model)

    def named(self, data=None, mode=0o600):
        self.config.write_bytes(json.dumps(self.catalog).encode() if data is None else data)
        self.config.chmod(mode)
        return dict(self.env, ARCLET_MODELS=str(self.config))

    def sql(self, statement, stage, *, write=False):
        env = dict(self.pg_env, PGOPTIONS='-c default_transaction_read_only=' + ('off' if write else 'on'))
        return checked([self.pg / 'psql', '-XqAtw', '-v', 'ON_ERROR_STOP=1', '-d', self.dsn, '-c', statement],
                       env, stage, timeout=5).strip()

    def cli(self, *args):
        output = checked([self.binary, *args], self.cli_env, 'CLI ' + ' '.join(args[:2]))
        self.safe(output)
        return output

    def safe(self, body):
        # Decode JSON before checking too, so escaped field values cannot hide a reference.
        body = body.decode('utf-8') if isinstance(body, bytes) else body
        try:
            body = json.dumps(json.loads(body), ensure_ascii=False)
        except json.JSONDecodeError:
            pass
        require(not any(s in body for s in ('http://', 'https://', SECRET_NAME, SECRET_VALUE.decode().strip())),
                'model surface exposed a URL or secret reference')

    def api(self, method, route, status=200, body=None):
        got, cache, raw = http(self.sock, method, route, body)
        require(got == status, f'{method} {route}: HTTP {got}, expected {status}')
        require(cache == 'no-store', 'model API response must be no-store')
        self.safe(raw)
        return raw

    @contextmanager
    def serve(self, env):
        with TemporaryFile(dir=self.home) as stdout, TemporaryFile(dir=self.home) as stderr, subprocess.Popen(
                [self.binary, 'serve'], env=env, stdin=subprocess.DEVNULL, stdout=stdout, stderr=stderr) as child:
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
                    require(status == 200, f'gateway readiness: /status HTTP {status}')
                    ready = True
                    break
                require(ready, 'gateway readiness: no /status within 10s')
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
                    require(status == 0, f'gateway shutdown: exit={status}')

    def refused_start(self, env, stage, message):
        require(not self.sock.exists(), stage + ': stale gateway socket before start')
        with TemporaryFile(dir=self.home) as stdout, TemporaryFile(dir=self.home) as stderr, subprocess.Popen(
                [self.binary, 'serve'], env=env, stdin=subprocess.DEVNULL, stdout=stdout, stderr=stderr) as child:
            try:
                deadline = time.monotonic() + 10
                while True:
                    require(not self.sock.exists(), stage + ': created a gateway socket')
                    status = child.poll()
                    if status is not None:
                        break
                    require(time.monotonic() < deadline, stage + ': did not refuse startup within 10s')
                    time.sleep(.01)
                stderr.seek(0)
                actual = stderr.read(4096)
                require(status == 1 and stdout.tell() == 0 and actual == (message + '\n').encode(),
                        f'{stage}: expected exit 1 with {message!r} and no stdout; '
                        f'got exit={status}, stderr bytes={len(actual)}')
                require(not self.sock.exists(), stage + ': left a gateway socket')
            finally:
                if child.poll() is None:
                    child.kill()
                    child.wait(timeout=5)

    def saved(self, session):
        require(re.fullmatch(r'[a-z0-9_-]{1,64}', session) is not None, 'invalid fixture SQL session ID')
        return json.loads(self.sql(f"""SELECT coalesce(jsonb_agg(jsonb_build_object(
            'provider',provider_id,'model',model_id)), '[]'::jsonb)
            FROM arclet_core.session_model WHERE session_id='{session}'""", 'committed session model'))


@contextmanager
def acp(f):
    # The shared client initializes and creates an unused session. Use fresh request
    # IDs for the session/new reply we inspect, and fresh pipes for session/load.
    with preview['acp_client'](f.binary, str(f.home)) as (child, _, call, _):
        yield call
        child.stdin.close()
        require(child.wait(timeout=5) == 0 and not child.stderr.read(), 'ACP shutdown after stdin EOF')


def ok(call, request, method, params):
    frame, updates = call(request, method, params)
    require('result' in frame and 'error' not in frame, method + ': expected successful ACP result')
    require(not updates, method + ': unexpected ACP notifications')
    return frame['result']


def session_args(f):
    return {'cwd': str(f.home), 'mcpServers': []}


def new(f, call):
    result = ok(call, 3, 'session/new', session_args(f))
    require(re.fullmatch(r'[a-f0-9]{32}', result.get('sessionId', '')) is not None, 'session/new: missing session ID')
    return result


def config(call, request, session, value, option='model'):
    return call(request, 'session/set_config_option', {'sessionId': session, 'configId': option, 'value': value})


def option_result(call, request, session, value, option='model'):
    frame, updates = config(call, request, session, value, option)
    require('result' in frame and 'error' not in frame and not updates, f'ACP set {option}: expected configOptions')
    return frame['result']


def baseline_control(frame, updates):
    # Record the exact returned error object when it has only known-safe wire text.
    # A new/unexpected refusal shape must not become the behavioral routing oracle.
    error = frame.get('error', {})
    safe_strings = {'Invalid params', 'Invalid Params', 'Invalid parameters', LEGACY_REFUSAL_DETAIL}
    detail = error.get('data')
    if isinstance(detail, dict) and len(detail) == 1 and next(iter(detail)) in {'details', 'message', 'reason'}:
        detail = next(iter(detail.values()))
    if (not updates and set(error) <= {'code', 'message', 'data'} and error.get('code') == -32602
            and isinstance(error.get('message'), str) and error['message'] in safe_strings
            and (detail is None or isinstance(detail, str) and detail in safe_strings)):
        print('CONTROL: baseline model setter refusal ' + json.dumps(error, sort_keys=True), flush=True)
    else:
        print('CONTROL: baseline model setter returned an unexpected frame (contents withheld)', flush=True)


def committed_turn(f, call, request, session, marker):
    frame, updates = call(request, 'session/prompt', preview['text_prompt'](session, marker))
    result = frame.get('result', {})
    require(result.get('stopReason') == 'end_turn', 'ACP prompt did not settle as end_turn')
    require(preview['acp_text'](session, updates) == REPLY, 'ACP prompt missed the complete SSE reply')
    ref = result.get('_meta', {}).get(TURN, {})
    req_id = ref.get('requestId', '')
    require(ref.get('sessionId') == session and re.fullmatch(r'[a-f0-9]{32}', req_id) is not None,
            'ACP prompt reply lacks its admission identity')
    rows = json.loads(f.sql(f"""SELECT coalesce(jsonb_agg(jsonb_build_array(
        s.request_id, t.session_id, t.parent_id, t.kind, t.state, t.input->'prompt', t.result,
        (SELECT coalesce(jsonb_agg(e.body), '[]'::jsonb) FROM arclet_core.entry e
         WHERE e.task_id=t.id AND e.session_id=t.session_id AND e.kind='answer'),
        (SELECT count(*) FROM arclet_core.entry e JOIN arclet_core.outbox o ON o.entry_id=e.id
         WHERE e.task_id=t.id AND e.session_id=t.session_id AND e.kind='answer'))), '[]'::jsonb)
        FROM arclet_core.submission s JOIN arclet_core.task t ON t.id=s.task_id
        WHERE s.session_id='{session}'""", 'independent turn readback'))
    require(rows == [[req_id, session, None, 'turn', 'done', marker, {'text': REPLY}, [{'text': REPLY}], 1]],
            'independent reader did not see exactly one correlated admission, done turn, answer and answer outbox')


def wire(marker, choice):
    return (marker, choice['model'], CHAT_PATH, True, True)


def switch(fixture, mode, a, b):
    # Qualify B through the shipping adapter on a separate install/DB. Its request
    # is not eligible for the switch assertion, even if it arrives twice.
    try:
        probe = fixture('probe')
        with probe.serve(probe.legacy('b')), acp(probe) as call:
            committed_turn(probe, call, 4, new(probe, call)['sessionId'], PROBE)
        require(b.requests == [wire(PROBE, B)] and not a.requests and not a.invalid and not b.invalid,
                'B positive probe did not record exactly one complete keyless request at B only')
        print('CONTROL PASS: recorder-b-positive-probe', flush=True)
        a_at, b_at = len(a.requests), len(b.requests)

        f = fixture('switch')
        with f.serve(f.legacy() if mode == 'red' else f.named()), acp(f) as call:
            session = new(f, call)['sessionId']
            frame, updates = config(call, 4, session, B_VALUE)
            if mode == 'red':
                baseline_control(frame, updates)
            committed_turn(f, call, 5, session, MARKER)
        require(not a.invalid and not b.invalid, 'switch provider recorder rejected an invalid request')
        print('CONTROL PASS: switch-turn-committed', flush=True)
    except Exception as exc:
        reason = str(exc) if isinstance(exc, Check) else type(exc).__name__
        raise Check(f'oracle not reached; setup/control failed: {reason}') from None

    a_rows, b_rows = a.requests[a_at:], b.requests[b_at:]
    a_count, b_count = (sum(row[0] == MARKER for row in rows) for rows in (a_rows, b_rows))
    if (a_count, b_count) != (0, 1) or a_rows or b_rows != [wire(MARKER, B)]:
        raise Check(f'acp model picker switch must send the next prompt to origin B exactly once (observed A={a_count}, B={b_count}; expected A=0, B=1; exact B wire match={b_rows == [wire(MARKER, B)]})')


def config_options(f, result, skill_value, model_value=None, *, skill=None):
    f.safe(json.dumps(result))
    options = result['configOptions']
    by_id = {option['id']: option for option in options}
    ids = {'arclet_skill'} if model_value is None else {'arclet_skill', 'model'}
    require(set(by_id) == ids and len(options) == len(ids), 'ACP option list must contain exactly the configured pickers')
    existing = by_id['arclet_skill']
    require((existing['type'], existing['name'], existing['currentValue']) == ('select', 'Skill', skill_value),
            'ACP Skill option lost its adopted shape or value')
    require({item['value'] for item in existing['options']} >= {'inherit', 'off'}, 'ACP Skill choices missing')
    if skill is not None:
        require(existing == skill, 'ACP model operation changed the Skill option')
    if model_value is not None:
        model = by_id['model']
        require((model['category'], model['type'], model['name'], model['currentValue']) ==
                ('model', 'select', 'Model', model_value), 'ACP Model option has the wrong category, type, name or currentValue')
        choices = model['options']
        require(len(choices) == 3 and {o['value']: o['name'] for o in choices} ==
                {'inherit': 'Inherit', A_VALUE: 'a / ' + LABELS[0], B_VALUE: 'b / ' + LABELS[1]},
                'ACP Model choice values or labels differ from the catalog')
    return existing


def acp_shape(f):
    with f.serve(f.named()):
        with acp(f) as call:
            opened = new(f, call)
            session = opened['sessionId']
            initial_skill = config_options(f, opened, 'inherit', 'inherit')
            config_options(f, option_result(call, 4, session, B_VALUE), 'inherit', B_VALUE, skill=initial_skill)
            require(f.saved(session) == [B], 'ACP model switch did not commit the literal model ID')
            skill = config_options(f, option_result(call, 5, session, 'off', 'arclet_skill'), 'off', B_VALUE)
        with acp(f) as call:
            loaded = ok(call, 3, 'session/load', dict(session_args(f), sessionId=session))
            config_options(f, loaded, 'off', B_VALUE, skill=skill)
            for index, (pair, code) in enumerate(((UNKNOWN_PROVIDER, 'unknown_provider'), (UNKNOWN_MODEL, 'unknown_model')), 4):
                frame, updates = config(call, index, session, pair['provider'] + ':' + pair['model'])
                f.safe(json.dumps(frame))
                error = frame.get('error', {})
                require(not updates and 'result' not in frame and (error.get('code'), error.get('message')) ==
                        (-32602, UNKNOWN[code]) and error.get('data', {}).get('code') == code,
                        f'ACP {code}: expected -32602 with the HTTP message and code')
                require(f.saved(session) == [B], 'refused ACP selection changed the committed model')
            config_options(f, option_result(call, 6, session, 'inherit'), 'off', 'inherit', skill=skill)
            require(f.saved(session) == [], 'ACP inherit did not delete the committed selection')
            a_at, b_at = len(f.a.requests), len(f.b.requests)
            marker = 'a9s2-inherited-default'
            committed_turn(f, call, 7, session, marker)
            require(f.a.requests[a_at:] == [wire(marker, A)] and not f.b.requests[b_at:],
                    'the first prompt after ACP inherit did not use default A exactly once')


def api_and_cli(f):
    # Other arms stay keyless; register one named fixture secret here so the
    # visibility check covers a real nonempty reference. This arm makes no turns.
    env = dict(f.env, ARCLET_ALLOW_PLAINTEXT_SECRET='1')
    with TemporaryFile(dir=f.home) as token:
        token.write(SECRET_VALUE)
        token.seek(0)
        checked([f.binary, 'secrets', 'set', SECRET_NAME, '--origin', f.b.base.split('/a9s2/')[0]],
                env, 'store synthetic fixture reference', stdin=token)
    f.catalog['providers'][1]['secret'] = SECRET_NAME
    with f.serve(dict(f.named(), ARCLET_ALLOW_PLAINTEXT_SECRET='1')):
        wire_catalog = json.loads(f.api('GET', '/models'))
        want = [{'id': p['id'], 'models': p['models']} for p in f.catalog['providers']]
        require(wire_catalog['default'] == A and sorted(wire_catalog['providers'], key=lambda p: p['id']) == want,
                'GET /models must expose the explicit default and both sanitized provider catalogs')
        listing = f.cli('model', 'list')
        require(all(value in listing for value in (A_VALUE, B_VALUE, *LABELS)) and
                any('default' in line.lower() and A_VALUE in line for line in listing.splitlines()),
                'CLI model list omitted the two labeled choices or default A')

        session = 'api-session'
        route = f'/models/session/{session}'
        # Establish an existing empty session through the adopted Skill surface.
        f.cli('skill', 'inherit', session)

        def state(raw, saved, effective):
            view = json.loads(raw)
            require(view['saved'] == saved and view['effective'] == effective, 'wrong saved/effective model view')
            require(f.saved(session) == ([] if saved is None else [saved]), 'PUT response disagrees with committed row')

        state(f.api('GET', route), None, A)
        state(f.api('PUT', route, body=json.dumps(B)), B, B)
        state(f.api('GET', route), B, B)
        require(B_VALUE in f.cli('model', 'show', session), 'CLI model show did not display B')
        state(f.api('PUT', route, body='{"inherit":true}'), None, A)
        require(B_VALUE in f.cli('model', 'set', session, B['provider'], B['model']), 'CLI model set did not confirm B')
        state(f.api('GET', route), B, B)

        for pair, code in ((UNKNOWN_PROVIDER, 'unknown_provider'), (UNKNOWN_MODEL, 'unknown_model')):
            payload = f.api('PUT', route, 422, json.dumps(pair))
            require(json.loads(payload) == {'code': code, 'message': UNKNOWN[code]}, f'HTTP {code}: wrong code/message')
            bad = command([f.binary, 'model', 'set', session, pair['provider'], pair['model']],
                          f.cli_env, 'CLI unknown model choice')
            f.safe(bad.stdout + bad.stderr)
            require(bad.returncode == 1 and not bad.stdout and bad.stderr == UNKNOWN[code] + '\n',
                    f'CLI {code}: wrong refusal')
            state(f.api('GET', route), B, B)

        for body in ('{', '{}', '{"inherit":false}', '{"inherit":true,"model":"x"}',
                     '{"provider":"b","model":null}', '{"provider":"b","model":"x","extra":true}',
                     '{"inherit":true,"inherit":true}', '{"Inherit":true}', '{"inherit":true} {}'):
            f.api('PUT', route, 400, body)
            require(f.saved(session) == [B], 'malformed PUT changed the committed model')

        missing = '/models/session/missing-a9s2'
        f.api('GET', missing, 404)
        f.api('PUT', missing, 404, '{"inherit":true}')
        # owner repair: a valid first set creates the session, like Skill (model-selector-design.md:20); only read and inherit 404.
        require(f.sql("SELECT count(*) FROM arclet_core.session WHERE id='missing-a9s2'", 'missing session readback') == '0',
                'GET or inherit PUT of an unknown session created it')
        inherited = f.cli('model', 'inherit', session).lower()
        require('inherit' in inherited and A_VALUE in inherited, 'CLI model inherit did not confirm effective default A')
        state(f.api('GET', route), None, A)
        shown = f.cli('model', 'show', session).lower()
        require('inherit' in shown and A_VALUE in shown, 'CLI model show did not display inherited A')


def config_refusals(f):
    valid = json.dumps(f.catalog).encode()
    at_limit = valid + b' ' * (64 * 1024 - len(valid))
    with f.serve(f.named(at_limit, 0o644)):
        f.api('GET', '/models')
    for key, value in (('ARCLET_ENDPOINT', f.a.base + '/chat/completions'), ('ARCLET_MODEL', A['model']),
                       ('ARCLET_PROVIDER_SECRET', SECRET_NAME)):
        f.refused_start(dict(f.named(), **{key: value}), 'mixed settings ' + key, MUTEX)
    unknown, wire_bad, duplicate, bad_default = (deepcopy(f.catalog) for _ in range(4))
    unknown['providers'][0]['models'][0]['typo'] = True
    wire_bad['providers'][0]['wire'] = 'incorrect-wire'
    duplicate['providers'].append(duplicate['providers'][0])
    bad_default['default'] = UNKNOWN_MODEL
    for name, data in [('malformed JSON', b'{'), ('trailing document', valid + b' {}'),
                       ('64 KiB + 1 byte', at_limit + b' '), *[(name, json.dumps(c).encode()) for name, c in
                       [('unknown nested key', unknown), ('bad wire', wire_bad),
                        ('duplicate provider ID', duplicate), ('bad default', bad_default)]]]:
        f.refused_start(f.named(data), name, BAD_CONFIG)
    f.refused_start(f.named(mode=0o666), 'unsafe file mode', BAD_CONFIG)
    f.refused_start(dict(f.named(), ARCLET_MODELS=os.path.relpath(f.config)), 'relative path', BAD_CONFIG)


def legacy_unchanged(f):
    with f.serve(f.legacy()):
        with acp(f) as call:
            opened = new(f, call)
            session = opened['sessionId']
            config_options(f, opened, 'inherit')
            skill = config_options(f, option_result(call, 4, session, 'off', 'arclet_skill'), 'off')
        with acp(f) as call:
            loaded = ok(call, 3, 'session/load', dict(session_args(f), sessionId=session))
            config_options(f, loaded, 'off', skill=skill)


def preflight(f):
    env = f.named()
    with f.serve(env):
        f.api('GET', '/models')  # same config and install start before the seed
    f.sql("""WITH s AS (INSERT INTO arclet_core.session(id) VALUES ('legacy-pending') RETURNING id),
        l AS (INSERT INTO arclet_core.lease(session_id) SELECT id FROM s),
        t AS (INSERT INTO arclet_core.task(session_id,kind,state,input)
              SELECT id,'turn','ready','{"prompt":"a9s2 legacy queued turn"}'::jsonb FROM s RETURNING id,session_id),
        admitted AS (INSERT INTO arclet_core.submission(session_id,request_id,payload_hash,task_id)
                     SELECT session_id,'legacy-request',sha256(convert_to('turn','UTF8') || decode('00','hex') ||
                         convert_to('"a9s2 legacy queued turn"','UTF8')),id FROM t),
        inbox AS (INSERT INTO arclet_core.entry(session_id,task_id,kind,body)
                  SELECT session_id,id,'inbox','{"request_id":"legacy-request","kind":"turn",
                      "input":{"prompt":"a9s2 legacy queued turn"}}'::jsonb FROM t RETURNING id)
        INSERT INTO arclet_core.outbox(entry_id) SELECT id FROM inbox""", 'seed legacy task', write=True)
    read = """SELECT jsonb_agg(jsonb_build_array(id,kind,state,input,input ? 'model_selection'))
        FROM arclet_core.task WHERE session_id='legacy-pending'"""
    before = json.loads(f.sql(read, 'read unsettled legacy task'))
    require(len(before) == 1 and before[0][1:] == ['turn', 'ready', {'prompt': 'a9s2 legacy queued turn'}, False],
            'preflight setup did not commit one ready pre-A9 turn without a pin')
    offsets = len(f.a.requests), len(f.b.requests)
    f.refused_start(env, 'named startup with unsettled legacy turn', DRAIN)
    require(json.loads(f.sql(read, 'read legacy task after refusal')) == before and
            (len(f.a.requests), len(f.b.requests)) == offsets, 'startup refusal mutated or dispatched the legacy task')


def run(mode, binary, pg, scratch):
    failed = False

    def arm(name, fn, *, green_only=False):
        nonlocal failed
        if green_only and mode == 'red':
            print(f'SKIP: {name} (GREEN-only)', flush=True)
            return
        try:
            fn()
        except Check as exc:
            print(f'FAIL: {name}: {exc}', flush=True)
            failed = True
        except Exception as exc:
            print(f'FAIL: {name}: setup/transport error ({type(exc).__name__})', flush=True)
            failed = True
        else:
            print(f'PASS: {name}', flush=True)

    with recorder() as a, recorder() as b:
        def fixture(name, **kwargs):
            return Fixture(binary, pg, scratch / name, a, b, **kwargs)

        arm('acp-model-picker-switch', lambda: switch(fixture, mode, a, b))
        arm('acp-config-options-shape', lambda: acp_shape(fixture('shape')), green_only=True)
        arm('api-and-cli', lambda: api_and_cli(fixture('api', init=True)), green_only=True)
        arm('config-refusals', lambda: config_refusals(fixture('refusals')), green_only=True)
        arm('legacy-unchanged', lambda: legacy_unchanged(fixture('legacy')), green_only=True)
        arm('preflight-legacy-drain', lambda: preflight(fixture('drain')), green_only=True)
    return int(failed)


def interrupt(signum, _frame):
    raise SystemExit(128 + signum)  # unwind and reap the owned subprocesses


if __name__ == '__main__':
    if len(sys.argv) != 5 or sys.argv[1] not in ('red', 'green'):
        sys.exit('usage: model_picker_smoke.py red|green ARCLET PG_BIN SCRATCH')
    signal.signal(signal.SIGTERM, interrupt)
    sys.exit(run(sys.argv[1], *(Path(p).resolve(strict=True) for p in sys.argv[2:])))

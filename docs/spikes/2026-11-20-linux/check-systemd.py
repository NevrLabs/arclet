"""Exercise the real user unit; reuse the preview smoke's Unix HTTP and SSE fixture."""
from contextlib import closing
import http.server
import json
import os
from pathlib import Path
from runpy import run_path
import subprocess
import threading
import time


smoke = run_path('/srv/arclet/docs/plans/preview-smoke.py')


def command(*args, **kwargs):
    return subprocess.run(args, check=True, timeout=12, text=True, **kwargs)


def ctl(*args):
    return command('systemctl', '--user', *args, capture_output=True).stdout.strip()


def query(sql):
    return command('psql', os.environ['ARCLET_DSN'], '-XAt', '-v', 'ON_ERROR_STOP=1',
                   '-c', sql, capture_output=True).stdout.strip()


def await_value(probe, expected, label, timeout=10):
    until = time.monotonic() + timeout
    while time.monotonic() < until:
        actual = probe()
        if actual == expected:
            return
        time.sleep(.05)
    raise AssertionError(f'{label}: expected {expected!r}, last observed {actual!r}')


def request(method, route, payload=None):
    try:
        with closing(smoke['UnixHTTP'](Path.home() / '.arclet/gateway.sock')) as conn:
            conn.request(method, route, body=json.dumps(payload) if payload is not None else None)
            response = conn.getresponse()
            return response.status, response.read()
    except OSError:
        return 0, b''


def wait_ready():
    await_value(lambda: request('GET', '/sessions')[0], 200, 'gateway socket ready')


def begin(provider, session):
    with provider.stall_lock:
        provider.stall_calls = 0
        provider.stalled.clear()
        provider.release.clear()
    assert request('POST', f'/session/{session}', {'request': 'original', 'prompt': 'stalled'})[0] == 202
    assert provider.stalled.wait(5), 'accepted turn did not reach the model'
    attempts(session, 'running:0')


def attempts(session, expected):
    sql = f"""SELECT string_agg(a.state, ',' ORDER BY a.attempt_no) || ':' || t.crash_count
              FROM arclet_core.submission s JOIN arclet_core.task t ON t.id=s.task_id
              JOIN arclet_core.attempt a ON a.task_id=t.id
              WHERE s.session_id='{session}' AND s.request_id='original' GROUP BY t.id"""
    counts = f"SELECT count(*) FROM arclet_core.submission WHERE session_id='{session}'"
    assert (query(sql), query(counts)) == (expected, '1'), f'{session}: expected {expected}, one admission'
    print(f'{session}: {expected}, one admission', flush=True)


def recovered(provider, binary, session, state, timeout):
    def history():
        status, body = request('GET', f'/session/{session}/original')
        return json.loads(body)['state'] if status == 200 else None

    await_value(history, 'done', 'original turn recovered', timeout)
    attempts(session, state)
    assert provider.stall_calls == 2
    result = command(str(binary), 'history', session, 'original', capture_output=True).stdout
    assert result == 'You: stalled\nArclet: recovered\n', result


def check(provider):
    binary = Path.home() / '.local/bin/arclet'
    config = Path.home() / '.config/arclet/gateway.env'
    config.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    os.umask(0o077)
    config.write_text(f"ARCLET_DSN={os.environ['ARCLET_DSN']}\n"
                      f"ARCLET_ENDPOINT=http://127.0.0.1:{provider.server_port}/chat\n"
                      "ARCLET_MODEL=fixture\nARCLET_PROVIDER_SECRET=fixture\n"
                      "ARCLET_ALLOW_PLAINTEXT_SECRET=1\nARCLET_SKILL=demo\n")
    command(str(binary), 'init')
    skill = Path.home() / '.arclet/skills/demo/SKILL.md'
    skill.parent.mkdir(parents=True)
    skill.write_text(smoke['SKILL'])
    provider.fixture_token = 'fixture-only'
    command(str(binary), 'secrets', 'set', 'fixture', input=provider.fixture_token)

    unit = 'arclet.service'
    command('systemctl', '--user', 'enable', '--now', unit)
    command('systemd-analyze', '--user', 'verify', str(Path.home() / '.config/systemd/user' / unit))
    assert ctl('is-enabled', unit) == 'enabled'
    wait_ready()
    print('PASS: user unit enabled and serving', flush=True)
    begin(provider, 'crash')
    pid = ctl('show', '-p', 'MainPID', '--value', unit)
    assert int(pid) > 1
    ctl('kill', '--kill-whom=main', '--signal=SIGKILL', unit)
    await_value(lambda: int(ctl('show', '-p', 'NRestarts', '--value', unit)), 1,
                'systemd did not restart the SIGKILLed gateway')
    wait_ready()
    assert ctl('show', '-p', 'MainPID', '--value', unit) not in ('0', pid)
    print('PASS: SIGKILL caused one automatic restart with a new main PID', flush=True)
    provider.release.set()
    recovered(provider, binary, 'crash', 'interrupted,done:1', 40)

    begin(provider, 'stop')
    ctl('stop', unit)
    assert ctl('show', '-p', 'ActiveState', '--value', unit) == 'inactive'
    assert ctl('show', '-p', 'Result', '--value', unit) == 'success'
    assert ctl('show', '-p', 'ExecMainStatus', '--value', unit) == '0'
    assert not (Path.home() / '.arclet/gateway.sock').exists()
    attempts('stop', 'drained:0')
    assert query("SELECT runtime_id IS NULL FROM arclet_core.lease WHERE session_id='stop'") == 't'
    print('PASS: systemctl stop exited cleanly, checkpointed drain and released the lease', flush=True)
    provider.release.set()
    ctl('start', unit)
    wait_ready()
    recovered(provider, binary, 'stop', 'drained,done:0', 10)
    ctl('stop', unit)
    print('PASS: both original request IDs recovered without resubmission', flush=True)


with http.server.ThreadingHTTPServer(('127.0.0.1', 0), smoke['Provider']) as provider:
    provider.stall_lock = threading.Lock()
    provider.stalled = threading.Event()
    provider.release = threading.Event()
    provider.stall_calls = provider.calls = 0
    threading.Thread(target=provider.serve_forever, daemon=True).start()
    try:
        check(provider)
    finally:
        provider.release.set()
        provider.shutdown()

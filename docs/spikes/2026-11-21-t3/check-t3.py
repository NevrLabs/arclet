"""Isolated headless T3 Code → ACP → Arclet → PostgreSQL 18 fixture."""
from contextlib import contextmanager
import hashlib
import http.server
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import threading
import time

VERSION = '0.1.8-nightly.20261104.4165'
ARCHIVE = f't3-{VERSION}-darwin-arm64.tar.gz'
DIGEST = 'bee04f53852150471f12869640d6803368087746d1668137d00a12a9306f8ebb'


def command(*args, env=None, timeout=30, input=None):
    result = subprocess.run(args, env=env, input=input, text=True, capture_output=True, timeout=timeout)
    if result.returncode:
        # Never put raw T3 output (which can contain pairing credentials) in the receipt.
        raise AssertionError(f'{Path(args[0]).name} {args[1:3]} exited {result.returncode}')
    return result.stdout.strip()


@contextmanager
def running(args, env, ready):
    with subprocess.Popen(args, env=env, stdin=subprocess.DEVNULL,
                          stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) as child:
        try:
            deadline = time.monotonic() + 25
            while not ready.exists():
                assert child.poll() is None, f'{args[1]} stopped before readiness: {child.returncode}'
                assert time.monotonic() < deadline, f'{args[1]} readiness timed out'
                time.sleep(.1)
            yield
        finally:
            if child.poll() is None:
                child.terminate()
                try:
                    child.wait(timeout=12)
                except subprocess.TimeoutExpired:
                    child.kill()
                    child.wait(timeout=5)


def smoke(root, provider):
    archive = Path(os.getenv('ARCLET_T3_ARCHIVE') or Path.cwd() / ARCHIVE)
    if not archive.exists():
        partial = archive.with_suffix('.partial')
        print('Downloading pinned T3 archive', flush=True)
        command('curl', '-fsSL', '--connect-timeout', '15', '--max-time', '240', '-o', partial,
                f'https://github.com/pingdotgg/t3code/releases/download/v{VERSION}/{ARCHIVE}', timeout=245)
        partial.rename(archive)
    with archive.open('rb') as file:
        digest = hashlib.sha256()
        for block in iter(lambda: file.read(1048576), b''):
            digest.update(block)
    assert digest.hexdigest() == DIGEST, 'T3 archive checksum mismatch'
    command('tar', '-xzf', archive, '-C', root)
    t3, = root.glob('*/t3')
    binary = root / 'arclet'
    command('go', 'build', '-o', binary, './cmd/arclet', timeout=100)
    print(command(binary, 'version'), flush=True)
    dsn = os.environ['ARCLET_TEST_DSN']
    base_env = {'PATH': os.environ['PATH'], 'HOME': str(root), 'TMPDIR': str(root),
                'XDG_CONFIG_HOME': str(root / 'xdg-config'), 'XDG_DATA_HOME': str(root / 'xdg-data'),
                'ARCLET_HOME': str(root / 'a'), 'T3CODE_TELEMETRY_ENABLED': 'false'}
    gateway_env = dict(base_env, ARCLET_DSN=dsn, ARCLET_MODEL='fixture',
                       ARCLET_ENDPOINT=f'http://127.0.0.1:{provider.server_port}/chat',
                       ARCLET_PROVIDER_SECRET='fixture', ARCLET_ALLOW_PLAINTEXT_SECRET='1')
    command(binary, 'init', env=gateway_env)
    command(binary, 'secrets', 'set', 'fixture', env=gateway_env, input=provider.fixture_token + '\n')
    state = root / 't3-state'
    userdata = state / 'userdata'
    userdata.mkdir(parents=True)
    wire = root / 'acp-events'
    args = (['-u', str(Path(__file__).resolve()), '--trace-acp', str(binary), str(wire)]
            if os.getenv('ARCLET_T3_BROWSER') == '1' else ['acp'])
    (userdata / 'settings.json').write_text(json.dumps({'providerInstances': {'arclet': {
        'driver': 'acpRegistry', 'enabled': True, 'config': {'source': 'local',
        'commandPath': sys.executable if len(args) > 1 else str(binary),
        'commandArgs': args, 'customModels': ['fixture']},
    }}}))
    project = root / 'project'
    project.mkdir()
    browser = os.getenv('ARCLET_T3_BROWSER') == '1'
    print(command(t3, '--version', env=base_env), flush=True)
    with socket.socket() as listener:
        listener.bind(('127.0.0.1', 0))
        port = listener.getsockname()[1]
    server = [t3, 'serve', '--base-dir', state, '--mode', 'desktop', '--host', '127.0.0.1',
              '--port', str(port), '--no-browser', project]
    marker = userdata / 'server-runtime.json'
    with running([binary, 'serve'], gateway_env, root / 'a/gateway.sock'):
        with running(server, base_env, marker):
            command(t3, 'project', 'add', '--base-dir', state, project, env=base_env)
            first = json.loads(command(t3, 'thread', 'start', '--base-dir', state, project, 'first',
                                       '--provider', 'arclet', '--model', 'fixture', '--title', 'Arclet fixture thread',
                                       '--wait', '--json', env=base_env))
            assert (first['status'], first['reply']) == ('completed', 'one'), 'first T3 reply mismatch'
            print('PASS: T3 acpRegistry showed the first committed reply', flush=True)
        marker.unlink(missing_ok=True)
        with running(server, base_env, marker):
            thread = first['threadId']
            second = json.loads(command(t3, 'thread', 'send', '--base-dir', state, thread, 'acp-second',
                                        '--wait', '--json', env=base_env))
            assert (second['threadId'], second['status'], second['reply']) == (thread, 'completed', 'acp-two')
            view = json.loads(command(t3, 'thread', 'show', '--base-dir', state, thread, '--json', env=base_env))
            assert [(m['role'], m['text']) for m in view['messages']] == [
                ('user', 'first'), ('assistant', 'one'), ('user', 'acp-second'), ('assistant', 'acp-two')]
            assert (sql(dsn, "SELECT count(*) || ':' || count(DISTINCT session_id) FROM arclet_core.submission"),
                    provider.calls) == ('2:1', 2), 'unexpected admission or inference count'
            print('PASS: T3 server restart preserved the thread, context and transcript; two admissions in one session',
                  flush=True)
            if browser:
                browser_smoke(t3, state, base_env, port, thread, dsn, provider, wire)


def sql(dsn, query):
    return command(os.environ['ARCLET_TEST_PSQL'], dsn, '-XAt', '-v', 'ON_ERROR_STOP=1', '-c', query)


def trace_acp(binary, wire):
    # Forward unchanged bytes and record only synthetic fixture event labels.
    with subprocess.Popen([binary, 'acp'], stdin=subprocess.PIPE, stdout=subprocess.PIPE) as agent:
        def relay_input():
            try:
                for line in sys.stdin.buffer:
                    method = json.loads(line).get('method')
                    if method in ('session/cancel', 'session/load', 'session/resume'):
                        with wire.open('a') as log:
                            log.write(method + '\n')
                    agent.stdin.write(line)
                    agent.stdin.flush()
            except BrokenPipeError:
                pass
            finally:
                agent.stdin.close()

        threading.Thread(target=relay_input, daemon=True).start()
        try:
            for line in agent.stdout:
                frame = json.loads(line)
                if frame.get('method') == 'session/update':
                    update = frame['params']['update']
                    if update.get('content', {}).get('text', '').rstrip('\n') == 'arclet provisional rainbow':
                        with wire.open('a') as log:
                            log.write('provisional-update\n')
                sys.stdout.buffer.write(line)
                sys.stdout.buffer.flush()
        finally:
            if agent.poll() is None:
                agent.terminate()
        return agent.wait(timeout=5)


def browser_smoke(t3, state, env, port, thread, dsn, provider, wire):
    from playwright.sync_api import sync_playwright, expect
    from urllib.parse import unquote, urlsplit

    output = command(t3, 'pair', '--base-dir', state, '--label', 'Arclet fixture', env=env)
    urls = [line.removeprefix('Pairing URL: ') for line in output.splitlines() if line.startswith('Pairing URL: ')]
    assert len(urls) == 1, 'expected one scratch pairing URL'
    origin = f'http://127.0.0.1:{port}'
    assert urlsplit(urls[0]).fragment.startswith('token='), 'missing scratch pairing fragment'
    try:
        with sync_playwright() as playwright:
            chrome = playwright.chromium.launch(channel='chrome')
            try:
                page = chrome.new_page(viewport={'width': 1440, 'height': 1000})
                page.set_default_timeout(12000)
                projected = []

                def record_frame(payload):
                    marker = 'arclet provisional rainbow'
                    if (marker.encode() if isinstance(payload, bytes) else marker) in payload:
                        projected.append(True)

                page.on('websocket', lambda ws: ws.on('framereceived', record_frame))
                page.goto(origin + '/pair#' + urlsplit(urls[0]).fragment)
                row = page.locator('[data-thread-item]').filter(has_text='Arclet fixture thread')
                expect(row).to_have_count(1)
                row.locator('[data-sidebar-row]').press('Enter')
                try:
                    page.wait_for_url(lambda url: unquote(urlsplit(url).path).rstrip('/').endswith('/' + thread))
                except Exception:
                    path = unquote(urlsplit(page.url).path)
                    print(f'T3 web thread navigation: depth={len(path.strip("/").split("/"))}, '
                          f'thread_in_path={thread in path}, row={row.get_attribute("data-thread-item") is not None}',
                          flush=True)
                    raise
                assistant = page.locator('[data-message-role="assistant"]')
                for answer in ('one', 'acp-two'):
                    expect(assistant.get_by_text(answer, exact=True)).to_have_count(1)
                    expect(assistant.get_by_text(answer, exact=True)).to_be_visible()
                print('PASS: T3 web reopened the same thread with each prior reply visible once', flush=True)
                editor = page.get_by_test_id('composer-editor')
                editor.fill('arclet browser stop')
                editor.press('Enter')
                partial = assistant.get_by_text('arclet provisional rainbow', exact=True)
                stop = page.get_by_role('button', name='Stop generation', exact=True)
                streamed = True
                try:
                    expect(partial).to_be_visible(timeout=8000)
                except AssertionError:
                    streamed = False
                events = wire.read_text().splitlines() if wire.exists() else []
                checkpoint = sql(dsn, "SELECT count(*) FROM arclet_core.live WHERE text = E'arclet provisional rainbow\\n\\n'")
                print(f'T3 web stream probe: provider_calls={provider.calls}, checkpoint={checkpoint}, '
                      f'visible={streamed}, websocket_frames={len(projected)}, ACP events={events}', flush=True)
                expect(stop).to_be_visible()
                assert not provider.release.is_set(), 'fixture already released the stalled stream'
                page.screenshot(path='t3-browser-streaming.png' if streamed else 't3-browser-failure.png', timeout=5000)
                stop.click()
                expect(stop).to_have_count(0)
                cancelled = "SELECT count(*) FROM arclet_core.task WHERE result = '{\"cancelled\":true}'::jsonb"
                deadline = time.monotonic() + 8
                while sql(dsn, cancelled) != '1':
                    assert time.monotonic() < deadline, 'Stop did not durably cancel the stalled turn'
                    time.sleep(.1)
                provider.release.set()
                events = wire.read_text().splitlines()
                assert events.count('session/cancel') == 1, 'expected one ACP Stop notification'
                print('PASS: T3 web Stop durably cancelled without committed text', flush=True)
                editor.fill('arclet browser continue')
                editor.press('Enter')
                expect(assistant.get_by_text('arclet browser resumed', exact=True)).to_be_visible()
                expect(stop).to_have_count(0)
                assert (sql(dsn, "SELECT count(*) || ':' || count(DISTINCT session_id) FROM arclet_core.submission"),
                        provider.calls) == ('4:1', 4), 'unexpected browser admission or inference count'
                page.screenshot(path='t3-browser-continued.png', timeout=5000)
                print('PASS: T3 web continued in the same session without replaying the cancelled turn', flush=True)
                assert streamed, 'provisional assistant text did not render before Stop'
            finally:
                chrome.close()
    except Exception as exc:
        # Playwright errors can include the one-use pairing URL. Keep it out of receipts.
        error = str(exc).splitlines()[0]
        if 'token=' in error:
            error = 'pairing navigation failed'
        raise AssertionError(f'T3 web: {error}') from None


class Provider(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        app = self.server
        app.calls += 1
        if self.headers.get('Authorization') != 'Bearer ' + app.fixture_token:
            self.send_error(401)
            return
        request = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        messages = request['messages']
        # ACP concatenates T3's separate runtime-instruction block with the user block.
        text = messages[-1]['content'].partition('\n<runtime_info>')[0]
        # T3 attaches its own instructions on the first prompt of a connection.
        _, tag, body = text.rpartition('<user_request>')
        body, close, _ = body.partition('</user_request>')
        user_text = (body if tag and close else text).strip()
        if request['model'] != 'fixture' or messages[-1]['role'] != 'user':
            self.send_error(400)
            return
        if app.calls == 1 and len(messages) == 1 and user_text == 'first':
            app.first_message = messages[0]
            answer = 'one'
        elif (app.calls == 2 and user_text == 'acp-second' and
              messages[:-1] == [app.first_message, {'role': 'assistant', 'content': 'one'}]):
            app.history = [*messages, {'role': 'assistant', 'content': 'acp-two'}]
            answer = 'acp-two'
        elif app.calls == 3 and user_text == 'arclet browser stop' and messages[:-1] == app.history:
            self.send_response(200)
            self.send_header('Content-Type', 'text/event-stream')
            self.end_headers()
            # T3 defaults to publishing complete Markdown paragraphs, not raw token deltas.
            self.wfile.write(b'data: {"choices":[{"delta":{"content":"arclet provisional rainbow\\n\\n"}}]}\n\n')
            self.wfile.flush()
            app.release.wait(45)
            return  # Never complete this provider stream, even when cleanup releases it.
        elif app.calls == 4 and user_text == 'arclet browser continue' and messages[:-1] == app.history:
            answer = 'arclet browser resumed'
        else:
            print(f'T3 fixture rejected call {app.calls}: {len(messages)} messages, '
                  f'envelope={bool(tag and close)}, first={user_text == "first"}, '
                  f'followup={user_text == "acp-second"}', flush=True)
            self.send_error(400)
            return
        self.send_response(200)
        self.send_header('Content-Type', 'text/event-stream')
        self.end_headers()
        chunk = json.dumps({'choices': [{'delta': {'content': answer}}]})
        self.wfile.write(f'data: {chunk}\n\ndata: [DONE]\n\n'.encode())

    def log_message(self, *args):
        pass


if __name__ == '__main__':
    if len(sys.argv) == 4 and sys.argv[1] == '--trace-acp':
        sys.exit(trace_acp(sys.argv[2], Path(sys.argv[3])))
    print(hashlib.sha256(Path(__file__).read_bytes()).hexdigest(), __file__, flush=True)
    handler = Provider
    with tempfile.TemporaryDirectory(prefix='at3-') as root, \
            http.server.ThreadingHTTPServer(('127.0.0.1', 0), handler) as provider:
        provider.fixture_token = 'fixture-only'
        provider.calls = 0
        provider.release = threading.Event()
        thread = threading.Thread(target=provider.serve_forever, daemon=True)
        thread.start()
        try:
            smoke(Path(root), provider)
        finally:
            provider.shutdown()

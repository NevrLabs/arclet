"""Drive the shipping TUI on a real PTY against a scripted Unix HTTP gateway."""
import argparse
import errno
import fcntl
import hashlib
import http.server
import json
import os
import pty
import re
import select
import socketserver
import struct
import subprocess
import tempfile
import termios
import threading
import time
from contextlib import contextmanager

READY = b'Ready (Enter to send)'
CTRL_C, CTRL_O, CTRL_X = b'\x03', b'\x0f', b'\x18'
BEGIN, END = b'\x1b[200~', b'\x1b[201~'
HOME_FRAME = b'\x1b[H'
ID = re.compile(r'[0-9a-f]{32}')
FRESH = 'New session — saved on first send'.encode()
PICKER = rb'(?m)^Sessions\b'
MAX_PROMPT = 16 << 10


def same(stage, expected, observed):
    if expected != observed:
        raise AssertionError(f'{stage}: expected={ascii(expected)}; observed={ascii(observed)}')


def size_digest(s):
    data = s.encode()
    return len(data), hashlib.sha256(data).hexdigest()


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def handle_request(self):
        try:
            size = int(self.headers.get('Content-Length', '0'))
            same('request body bound', True, 0 <= size <= 65536)
            body = json.loads(self.rfile.read(size)) if size else {}
            self.server.ledger.append((self.command, self.path, body))
            answer = self.server.script(self.command, self.path, body)
            if answer is None:  # Lost acknowledgment: record the POST, then close without replying.
                return
            if isinstance(answer, bytes):  # Deliberately malformed HTTP, not a status response body.
                self.wfile.write(answer)
                return
            status, body = answer if isinstance(answer, tuple) else (200, answer)
            wire = body if isinstance(body, bytes) else json.dumps(body).encode()
            self.send_response(status)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(wire)))
            self.end_headers()
            self.wfile.write(wire)
        except (BrokenPipeError, ConnectionResetError, TimeoutError):
            pass  # Deliberately abandoned reads may close before a held response arrives.
        except Exception as exc:
            self.server.errors.append(f'{type(exc).__name__}: {ascii(str(exc))}')

    do_GET = do_POST = handle_request


class Gateway(socketserver.ThreadingUnixStreamServer):
    def __init__(self, home, script):
        self.ledger, self.errors, self.holds, self.script = [], [], [], script
        super().__init__(home + '/gateway.sock', Handler)

    def get_request(self):
        conn, addr = super().get_request()
        conn.settimeout(8)
        return conn, addr

    def hold(self):
        event = threading.Event()
        self.holds.append(event)
        return event

    def calls(self):
        return [(method, path) for method, path, _ in self.ledger]

    def posts(self):
        return [(path, body) for method, path, body in self.ledger if method == 'POST']


def held(event, response):
    same('scripted response released before deadline', True, event.wait(8))
    return response


class Terminal:
    def __init__(self, master, child):
        self.master, self.child = master, child
        self.raw = bytearray()
        self.eof = False

    def read(self, timeout):
        if self.eof or not select.select([self.master], [], [], max(0, timeout))[0]:
            return
        try:
            chunk = os.read(self.master, 8192)
        except OSError as exc:
            if exc.errno != errno.EIO:  # Linux PTY EOF; macOS can return b''.
                raise
            chunk = b''
        self.eof = not chunk
        self.raw.extend(chunk)
        same('PTY capture stays bounded', True, len(self.raw) <= 1 << 20)

    def until(self, phase, marker, start=0):
        self.wait(f'{phase} (want raw {ascii(marker)})',
                  lambda: marker in self.raw[start:], lambda: bytes(self.raw[-320:]))

    def wait(self, phase, predicate, observed):
        deadline = time.monotonic() + 5
        while not predicate():
            left = deadline - time.monotonic()
            if self.eof or left <= 0:
                stop = 'EOF' if self.eof else 'timeout'
                raise AssertionError(f'{phase}: expected stage evidence; observed {stop}, {ascii(observed())}')
            self.read(min(left, 0.05))

    def seen(self, phase, marker, start=0):
        self.wait(phase, lambda: re.search(marker, self.screen()) is not None and len(self.raw) > start,
                  self.screen)

    def screen(self):
        # Bubble Tea paints from CSI H, writing LF-only for unchanged rows.
        # ponytail: replay that renderer's row diffs, not general terminal emulation.
        rows = []
        for frame in self.raw.split(HOME_FRAME)[1:]:
            for index, line in enumerate(frame.split(b'\n')):
                line = line.removeprefix(b'\r').removesuffix(b'\r')
                if not line:
                    continue
                line, erase_below, _ = line.partition(b'\x1b[J')
                line = re.sub(rb'\x1b\[[\d;]*[HK]', b'', line)
                if line:
                    rows.extend([b''] * (index + 1 - len(rows)))
                    rows[index] = line
                if erase_below:
                    rows = rows[:index + 1]
                    break
        return b'\n'.join(rows)

    def send(self, keys):
        deadline = time.monotonic() + 5
        while keys:
            left = deadline - time.monotonic()
            if left <= 0 or not select.select([], [self.master], [], left)[1]:
                raise AssertionError('PTY send: expected complete write; observed deadline')
            try:
                keys = keys[os.write(self.master, keys):]
            except BlockingIOError:
                continue

    def paste(self, text):
        self.send(BEGIN + text.encode() + END)

    def quiet(self, phase, seconds=0.35):
        # Bounded negative observation, not a substitute for positive barriers.
        deadline = time.monotonic() + seconds
        while not self.eof and time.monotonic() < deadline:
            self.read(deadline - time.monotonic())
        same(phase + ' (child still up)', (False, None), (self.eof, self.child.poll()))

    def quit(self, key=CTRL_C):
        self.send(key)
        self.wait('terminal teardown/EOF after quit', lambda: self.eof, lambda: self.raw[-320:])
        same('clean exit after quit', 0, self.child.wait(timeout=2))
        same('alt screen restored', True, b'\x1b[?1049l' in self.raw)


@contextmanager
def fixture(binary, session, script, *, columns=120):
    # /tmp keeps the AF_UNIX socket path below Darwin's length limit.
    with tempfile.TemporaryDirectory(prefix='b4pty.', dir='/tmp') as home, Gateway(home, script) as gw:
        master, slave = pty.openpty()
        thread = threading.Thread(target=gw.serve_forever)
        thread.start()
        child = None
        try:
            try:
                fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack('HHHH', 30, columns, 0, 0))
                actual = struct.unpack('HHHH', fcntl.ioctl(slave, termios.TIOCGWINSZ, bytes(8)))
                same('PTY winsize (columns, rows)', (columns, 30), (actual[1], actual[0]))
                os.set_blocking(master, False)
                child = subprocess.Popen([binary, 'tui', session], stdin=slave, stdout=slave,
                                         stderr=subprocess.DEVNULL, start_new_session=True,
                                         env={'ARCLET_HOME': home, 'TERM': 'xterm-256color'})
            finally:
                os.close(slave)
            yield Terminal(master, child), gw
            same('scripted gateway errors', [], gw.errors)
        finally:
            os.close(master)
            if child is not None and child.poll() is None:
                child.kill()
                child.wait(timeout=2)
            for event in gw.holds:
                event.set()
            gw.shutdown()
            thread.join(timeout=2)


def turn(request, text='', *, prompt='saved question', state='done', **fields):
    return dict(request=request, prompt=prompt, state=state, text=text, **fields)


def route(routes, method, path, body):
    answer = routes.get((method, path), (404, {}))
    return answer(body) if callable(answer) else answer


def reply_tail(binary):
    path = '/session/b4-tail'
    text = '\n'.join([f'B4-LINE-{i:02d}' for i in range(1, 40)] + ['B4-TAIL-END'])
    routes = {('GET', path): [turn('tail-request', text)]}
    with fixture(binary, 'b4-tail', lambda *args: route(routes, *args)) as (tty, gw):
        tty.until('order 1: reopened committed history reached Ready', READY)
        tty.quit()
        same('order 1: exactly the direct history GET; no POST', [('GET', path)], gw.calls())
        same('order 1: reply frame displayed', True, b'B4-LINE-' in tty.raw)
        print('CONTROL 1: 120x30, direct history GET, Ready, clean Ctrl-C, no POST')
        same('B4: latest reply tail missing', b'B4-TAIL-END',
             b'B4-TAIL-END' if b'B4-TAIL-END' in tty.raw else b'<absent>')


# Distinct harmless terminal sequences and Unicode controls; never log raw terminal bytes.
CANARIES = ('\x1b[777z', '\x1b]0;B4-BEL\x07', '\x1b]0;B4-ST\x1b\\',
            '\x07', '\x01', '\x7f', '\u009b', '\u202e')
UNSAFE = ''.join(CANARIES)
INERT = '[777z]0;B4-BEL]0;B4-ST\\'


def inert(stage, raw, expected):
    forbidden = CANARIES + ('\x1b]0;B4-', '\x1b\\', '\t')
    same(stage + ': raw controls', [], [c for c in forbidden if c.encode() in raw])
    try:
        raw.decode('utf-8')  # Continuation bytes are fine inside a valid printable rune.
    except UnicodeDecodeError as exc:
        raise AssertionError(f'{stage}: expected UTF-8; observed invalid bytes at {exc.start}') from None
    for text in expected:
        value = text.encode()
        same(stage + ': inert visible text', value, value if value in raw else b'<absent>')


def sanitizer(binary, mode):
    path = '/session/b4-safe'
    turns = [turn('hermes:42', 'Imported ' + UNSAFE + ' ARC-END', prompt=''),
             turn('bad-turn', error='FAULT-BEGIN ' + UNSAFE + ' FAULT-END', state='faulted'),
             turn('safe-turn', 'SAFE-BEGIN ' + UNSAFE + ' À� SAFE-END\n```py\n\t- indented\n```',
                  prompt='SAFE-PROMPT ' + UNSAFE + ' PROMPT-END')]
    # Replace just this string's U+FFFD with one malformed byte on the wire.
    wire = json.dumps(turns, ensure_ascii=False).encode().replace('�'.encode(), b'\x80')
    routes = {('GET', path): (200, wire)}
    with fixture(binary, 'b4-safe', lambda *args: route(routes, *args)) as (tty, gw):
        tty.until('order 2: committed/archive/error loaded', READY)
        tty.paste('DRAFT-BEGIN ' + UNSAFE + ' À DRAFT-END')
        tty.until('order 2: draft reached composer', b'DRAFT-END')
        tty.quit()
        same('order 2: display/draft sends nothing', [('GET', path)], gw.calls())
        inert('order 2 history and draft', tty.raw,
              ('SAFE-BEGIN ' + INERT + ' À� SAFE-END', 'SAFE-PROMPT ' + INERT + ' PROMPT-END',
               '[hermes:42] Imported ' + INERT + ' ARC-END', 'FAULT-BEGIN ' + INERT + ' FAULT-END',
               'DRAFT-BEGIN ' + INERT + ' À DRAFT-END', '```py',
               (' ' if mode == 'red' else '    ') + '- indented', '```'))
        indent = rb'\r?\n( +)- indented(?=\r|\n|\x1b)'
        same('order 2 exact tab width', [1 if mode == 'red' else 4],
             sorted({len(x) for x in re.findall(indent, tty.raw)}))

    # A2: exchange ignores non-2xx bodies. A malformed header surfaces its
    # canary through err.Error(); the pinned Go transport quotes controls first.
    path = '/session/b4-status'
    status_wire = b'HTTP/1.1 200 OK\r\nX-B4: STATUS ' + UNSAFE.encode() + b' STATUS-END\r\n\r\n'
    # Widen this arm so the transport-error prefix cannot clip the canary.
    with fixture(binary, 'b4-status', lambda *_: status_wire, columns=320) as (tty, gw):
        tty.until('A2: gateway failure reached history status', b'STATUS-END')
        tty.seen('A2: sentinel is on the status row, not an Arclet reply',
                 rb'(?m)^(?!Arclet:)[^\n]*X-B4: STATUS [^\n]*STATUS-END')
        tty.quit()
        same('A2: failed history remains read-only', [('GET', path)], gw.calls())
        inert('A2 gateway error status', tty.raw, ('X-B4: STATUS ', 'B4-BEL', 'B4-ST', 'STATUS-END'))

    path = '/session/b4-split'
    live = path + '/split/live'
    first = 'SPLIT-HEAD À \x1b'
    second = UNSAFE.removeprefix('\x1b') + ' SPLIT-END'
    initial = live + '?attempt=0&offset=0'
    middle = live + f'?attempt=1&offset={len(first)}'
    final = live + f'?attempt=1&offset={len(first + second)}'
    routes = {('GET', path): [turn('split', state='running')],
              ('GET', initial): turn('split', first, state='running', step=0, attempt=1)}
    with fixture(binary, 'b4-split', lambda *args: route(routes, *args)) as (tty, gw):
        split, commit = gw.hold(), gw.hold()
        routes[('GET', middle)] = lambda _: held(split, turn('split', second, state='running', step=0, attempt=1))
        routes[('GET', final)] = lambda _: held(commit, turn('split', 'SPLIT-COMMITTED'))
        tty.until('order 2: first split page', b'SPLIT-HEAD')
        split.set()
        tty.until('order 2: split sentinel reached display', b'SPLIT-END')
        inert('order 2 provisional split', tty.raw, ('SPLIT-HEAD À ' + INERT + ' SPLIT-END',))
        commit.set()
        tty.until('order 2: split turn committed', b'Arclet: SPLIT-COMMITTED')
        tty.quit()
        same('order 2 split raw cursor ledger', [('GET', p) for p in (path, initial, middle, final)], gw.calls())


def check_post(stage, gw, path, prompt):
    posts = gw.posts()
    same(stage + ' POST paths', [path], [p for p, _ in posts])
    body = posts[0][1]
    same(stage + ' generated request ID', True, bool(ID.fullmatch(body.get('request', ''))))
    same(stage + ' exact prompt (bytes, SHA-256)', size_digest(prompt), size_digest(body.get('prompt', '')))
    return body['request']


def picker(binary):
    base = '/session/b4-old'
    page1 = [f'b4-page-{i:02d}' for i in range(50)]
    page2 = ['b4-page-50', 'b4-next', 'b4-page-52'] + [f'b4-page-{i:02d}' for i in range(53, 100)]
    page_routes = ('/sessions?after=', '/sessions?after=b4-page-49', '/sessions?after=b4-page-99')
    target = '/session/b4-next'
    old = [turn('old', 'OLD-CHAT')]
    next_history = [turn('next', 'OTHER-CHAT')]
    replies = {page_routes[0]: page1, page_routes[1]: page2, page_routes[2]: []}

    def script(method, path, body):
        if method == 'GET':
            if path in replies:
                value = replies[path]
                return value(body) if callable(value) else value
            if path == base:
                return old
            if path == target:
                return next_history
            if re.fullmatch(r'/session/[0-9a-f]{32}', path):
                return []
        if method == 'POST' and re.fullmatch(r'/session/[0-9a-f]{32}', path):
            return 202, turn(body['request'], 'NEW-COMMITTED', prompt=body['prompt'])
        return 404, {}

    with fixture(binary, 'b4-old', script) as (tty, gw):
        tty.until('order 3 direct chat', b'OLD-CHAT')
        tty.until('order 3 direct Ready', READY)
        same('order 3 direct startup no list', [('GET', base)], gw.calls())
        tty.send(CTRL_O)
        tty.until('picker page 1', b'b4-page-00')
        tty.send(b'\x1b[B' * 30)
        tty.until('picker scrolls past first viewport', b'b4-page-30')
        tty.send(b'\x1b[6~')
        tty.until('picker page 2', b'b4-page-50')
        tty.send(b'\x1b[6~')
        tty.wait('picker empty next-page response', lambda: ('GET', page_routes[2]) in gw.calls(), gw.calls)
        tty.quiet('picker retains page 2 after empty next page')
        tty.seen('picker page retained', b'b4-page-50')
        start = len(tty.raw)
        tty.send(b'r')
        tty.until('picker r returns to page one', b'b4-page-00', start)
        start = len(tty.raw)
        tty.send(b'\x1b[6~')
        tty.until('picker fetches second page again', b'b4-page-50', start)
        tty.send(b'\x1b[B\x1b[B\x1b[A\r')
        tty.until('picker opens selected other chat', b'OTHER-CHAT')
        tty.seen('picker replaces session and history together', rb'Arclet: b4-next\b')
        same('picker removed old history', False, b'OLD-CHAT' in tty.screen())
        same('picker paging and read-only switch', [('GET', p) for p in
             (base, *page_routes, *page_routes[:2], target)], gw.calls())
        tty.send(CTRL_O)
        tty.until('picker opens again', b'b4-page-00', len(tty.raw))
        tty.send(b'n')
        tty.until('picker n explains first-send persistence', FRESH)
        tty.quiet('fresh session before Enter')
        same('fresh session no placeholder POST', [], gw.posts())
        match = re.search(rb'Arclet: ([0-9a-f]{32})\b', tty.screen())
        same('fresh generated ID on screen', True, match is not None)
        path = '/session/' + match[1].decode()
        tty.send(b'first fresh prompt\r')
        tty.until('first actual prompt committed', b'Arclet: NEW-COMMITTED')
        tty.quit()
        check_post('first send creates selected fresh session', gw, path, 'first fresh prompt')


def picker_refusal(binary):
    base, bad, listing = '/session/b4-keeper', '/session/b4-bad-read', '/sessions?after='
    for label, page in [('failed list', (503, {})), ('empty list', []),
                        ('invalid ID', ['bad/id']), ('duplicate IDs', ['b4-dup', 'b4-dup']),
                        ('failed history', ['b4-bad-read']), ('abandoned history', ['b4-bad-read'])]:
        routes = {('GET', base): [turn('keeper', 'KEEPER-CHAT')]}
        with fixture(binary, 'b4-keeper', lambda *args: route(routes, *args)) as (tty, gw):
            list_gate, read_gate = gw.hold(), gw.hold()
            routes[('GET', listing)] = lambda _: held(list_gate, page)
            late = (503, {}) if label == 'failed history' else [turn('late', 'ABANDONED-CHAT')]
            routes[('GET', bad)] = lambda _: held(read_gate, late)
            tty.until(label + ': old chat ready', READY)
            start = len(tty.raw)
            tty.send(CTRL_O)
            tty.wait(label + ': list held', lambda: ('GET', listing) in gw.calls(), gw.calls)
            list_gate.set()
            want = [('GET', base), ('GET', listing)]
            if label.endswith('history'):
                tty.until(label + ': selectable ID returned', b'b4-bad-read', start)
                tty.send(b'\r')
                tty.wait(label + ': history read held', lambda: ('GET', bad) in gw.calls(), gw.calls)
                want.append(('GET', bad))
                tty.quiet(label + ': while history read is held')
                same(label + ': no optimistic session switch', False, b'Arclet: b4-bad-read' in tty.raw)
                if label == 'failed history':
                    read_gate.set()
                    tty.seen(label + ': failure visible', rb'(?i:HTTP 503|error|failed|could not|unable)')
                    if re.search(PICKER, tty.screen()):
                        tty.send(b'\x1b')
                else:
                    tty.send(b'\x1b')
                    tty.seen(label + ': old chat restored before release', b'KEEPER-CHAT')
                    read_gate.set()
            else:
                tty.until(label + ': Sessions overlay visible', b'Sessions', start)
                tty.quiet(label + ': rejected/empty page processed')
                tty.send(b'\r')  # Cannot select from any rejected or empty page.
                tty.quiet(label + ': Enter must not open a session')
                tty.send(b'\x1b')
            tty.seen(label + ': old chat and Ready intact', b'KEEPER-CHAT')
            tty.seen(label + ': Ready intact', re.escape(READY))
            tty.quit()
            same(label + ': no unintended request', want, gw.calls())
            same(label + ': abandoned content never rendered', False, b'ABANDONED-CHAT' in tty.raw)


def composer(binary):
    base = '/session/b4-compose'

    def script(method, path, body):
        if path == base:
            if method == 'GET':
                return []
            return 202, turn(body['request'], 'COMPOSE-OK', prompt=body['prompt'])
        return 404, {}

    with fixture(binary, 'b4-compose', script) as (tty, gw):
        tty.until('composer Ready', READY)
        tty.paste(' \t\r\n  ')
        tty.send(b'\r')
        tty.quiet('whitespace-only Enter')
        same('blank Enter sends nothing', [], gw.posts())
        # Clear any retained blank draft using normal multiline editing.
        tty.send(b'\x7f' * 8)
        tty.send(b'B4-DRAFT')
        tty.until('draft typed', b'B4-DRAFT')
        start = len(tty.raw)
        tty.send(CTRL_O + b'rn')
        tty.until('A3 chat letters inserted', b'B4-DRAFTrn', start)
        tty.quiet('A3 overlay shortcuts stayed inert')
        same('A3 no Sessions overlay', False, bool(re.search(PICKER, tty.screen())))
        same('A3 chat still has its original ID', True, b'Arclet: b4-compose' in tty.screen())
        same('A3 no picker or new session request', [('GET', base)], gw.calls())

        # Editor: Home/End act on this logical line; both cross-line deletion
        # keys and Left/Right are then exercised before the mixed-newline paste.
        tty.send(b'\x0a  second\x1b[H\x7f\x1b[D\x1b[C\x0a\x1b[D\x1b[3~\x0a\x1b[F')
        tty.seen('logical-line editor retained second line', b'  second')
        tty.paste('\r\n\t- paste\x18\x03\x0f\rpaste-end  ')
        tty.until('multiline paste visible before Enter', b'paste-end')
        tty.quiet('Ctrl-X/Ctrl-C/Ctrl-O in paste are data')
        same('multiline draft sends nothing before Enter', [('GET', base)], gw.calls())
        tty.send(b'\r')
        tty.until('multiline prompt committed once', b'Arclet: COMPOSE-OK')
        tty.quit()
        check_post('multiline send', gw, base, 'B4-DRAFTrn\n  second\n\t- paste\npaste-end  ')

    with fixture(binary, 'b4-compose', script) as (tty, gw):
        tty.until('A1 composer Ready', READY)
        # First terminator is literal input; no text or key follows it, only
        # the real closing delimiter. Bubble Tea can reparse a *trailing key*
        # after an embedded delimiter; the binding review excludes that case.
        tty.send(BEGIN + b'A1-TERMINATOR\x18\x03\x0f' + END + END)
        tty.until('A1 paste prefix was received', b'A1-TERMINATOR')
        tty.quiet('A1 no trailing-key paste must not quit')
        same('A1 no picker or submit/cancel shortcut', [('GET', base)], gw.calls())
        same('A1 no Sessions overlay', False, bool(re.search(PICKER, tty.screen())))
        tty.quit()
        same('A1 no POST even through teardown', [], gw.posts())

    with fixture(binary, 'b4-compose', script) as (tty, gw):
        tty.until('byte limit composer Ready', READY)
        exact = 'é' * ((MAX_PROMPT - 8) // 2) + 'B4-LIMIT'
        same('limit fixture bytes', MAX_PROMPT, len(exact.encode()))
        tty.paste(exact)
        tty.until('at-limit multibyte draft accepted', b'B4-LIMIT')
        # A separate two-character paste would be one byte over with a
        # one-byte hole; this catches partial acceptance as well as overflow.
        tty.send(b'\x7f')
        tty.paste('XY')
        tty.seen('one-byte-over paste refused', rb'(?i:limit|too (?:large|long)|16384)')
        tty.quiet('limit checks do not send')
        same('limit refusal before Enter', [], gw.posts())
        tty.send(b'\r')
        tty.until('remaining draft committed', b'Arclet: COMPOSE-OK')
        tty.seen('remaining draft settled before next paste', re.escape(READY))
        check_post('over-limit insertion is atomic', gw, base, exact[:-1])
        start = len(tty.raw)
        tty.paste(exact)
        tty.until('second at-limit draft accepted', b'B4-LIMIT', start)
        tty.send(b'\r')
        tty.wait('at-limit POST reached gateway', lambda: len(gw.posts()) >= 2, gw.calls)
        tty.quiet('exactly one at-limit submission')
        same('two total sends, same session', [base, base], [p for p, _ in gw.posts()])
        same('at-limit POST exact bytes and content', size_digest(exact),
             size_digest(gw.posts()[1][1].get('prompt', '')))
        tty.quit()


def live_growth(binary):
    base, request = '/session/b4-live', 'growth'
    live = base + '/' + request + '/live'
    first = 'B4-START À🌈\n' + '\n'.join(f'B4-EARLY-{i}' for i in range(14)) + '\n'
    growth = '\n'.join(f'B4-LATE-{i}' for i in range(27)) + '\nB4-LIVE-TAIL'
    step2 = 'B4-STEP-TWO À'
    responses = [turn(request, x, state='running', step=step, attempt=attempt, retried=retried)
                 for x, step, attempt, retried in [(first, 0, 1, False), (growth, 0, 1, False),
                                                   (step2, 1, 1, False), ('B4-RETRY-DRAFT', 1, 2, True)]]
    responses.append(turn(request, 'B4-CANONICAL', step=1, attempt=2, retried=True))
    offsets = [(0, 0), (1, len(first)), (1, len(first + growth)), (1, len(step2)), (1, len(step2))]
    expected = [live + f'?attempt={attempt}&offset={offset}' for attempt, offset in offsets]
    idx = 0

    def script(method, path, _):
        nonlocal idx
        if (method, path) == ('GET', base):
            return [turn(request, state='running')]
        if method == 'GET' and path.startswith(live + '?'):
            i = idx
            idx += 1
            same('live response index in script', True, i < len(responses))
            same(f'live poll {i + 1} raw cursor', expected[i], path)
            return responses[i] if i == 0 else held(gates[i - 1], responses[i])
        return 404, {}

    with fixture(binary, 'b4-live', script) as (tty, gw):
        gates = [gw.hold() for _ in range(4)]
        tty.until('live first page visible', b'B4-START')
        tty.seen('provisional status is on its own row', rb'(?m)^(?!Arclet:)[^\n]*Provisional')
        tty.send(CTRL_O + b'\r')
        tty.quiet('picker and Enter gated while unsettled')
        same('no picker, send or cancel while unsettled', [],
             [(m, p) for m, p in gw.calls() if m != 'GET' or p.startswith('/sessions')])
        gates[0].set()
        tty.until('live growth past one screen reached tail', b'B4-LIVE-TAIL')
        tty.seen('grown live reply still provisional', rb'(?m)^(?!Arclet:)[^\n]*Provisional')
        gates[1].set()
        tty.until('normal next step replaces old draft', b'B4-STEP-TWO')
        same('normal step replacement removed prior tail', False, b'B4-LIVE-TAIL' in tty.screen())
        gates[2].set()
        tty.seen('retry suppresses draft before settlement', rb'(?i:retried|retry)')
        same('retry hides old and new draft', (False, False),
             (b'B4-STEP-TWO' in tty.screen(), b'B4-RETRY-DRAFT' in tty.raw))
        gates[3].set()
        tty.until('settled live reply replaced by canonical row', b'Arclet: B4-CANONICAL')
        tty.seen('live settlement Ready', re.escape(READY))
        same('exactly one canonical visible reply row', 1, tty.screen().count(b'Arclet: B4-CANONICAL'))
        same('canonical screen did not merge drafts', [], [m for m in
             (b'B4-START', b'B4-LIVE-TAIL', b'B4-STEP-TWO', b'B4-RETRY-DRAFT') if m in tty.screen()])
        tty.quit()
        same('raw live cursor ledger', [('GET', p) for p in (base, *expected)], gw.calls())


def stop_late(binary):
    base, request = '/session/b4-stop', 'same-turn'
    live, cancel = base + '/' + request + '/live', base + '/' + request + '/cancel'
    initial = live + '?attempt=0&offset=0'
    later = live + '?attempt=1&offset=9'
    reads = 0

    def script(method, path, _):
        nonlocal reads
        if (method, path) == ('GET', base):
            reads += 1
            return [turn(request, state='running')]
        if (method, path) == ('GET', initial):
            return turn(request, 'partial 🌈' if reads == 1 else 'reopened-live', state='running', step=0, attempt=1)
        if (method, path) == ('GET', later):
            return held(stale, turn(request, 'STOP-STALE'))
        if (method, path) == ('POST', cancel):
            return held(stopped, turn(request, state='cancelled'))
        if (method, path) == ('GET', live + '?attempt=1&offset=13'):
            return held(reopened, turn(request, 'REOPENED-CANONICAL'))
        if method == 'GET' and path == '/sessions?after=':
            return ['b4-stop']
        return 404, {}

    with fixture(binary, 'b4-stop', script) as (tty, gw):
        stale, stopped, reopened = (gw.hold() for _ in range(3))
        tty.until('Stop reached active provisional reply', 'partial 🌈'.encode())
        tty.wait('Stop held old watch poll', lambda: ('GET', later) in gw.calls(), gw.calls)
        tty.send(CTRL_X * 2)
        tty.wait('Stop exact active ID reached gateway', lambda: ('POST', cancel) in gw.calls(), gw.calls)
        tty.quiet('duplicate Ctrl-X while Stop in flight')
        same('one exact-ID cancellation', [(cancel, {})], gw.posts())
        stopped.set()
        tty.until('cancel committed', b'Arclet: Cancelled')
        tty.seen('Stop restores Ready', re.escape(READY))
        tty.send(CTRL_O)
        tty.until('picker ready to reopen same ID', b'Sessions')
        tty.seen('same session listed for reopen', rb'(?m)^(?!Arclet:)[^\n]*b4-stop')
        tty.send(b'\r')
        tty.until('same request ID watched in new generation', b'reopened-live')
        new_poll = live + '?attempt=1&offset=13'
        tty.wait('new-generation poll held before releasing old result',
                 lambda: ('GET', new_poll) in gw.calls(), gw.calls)
        stale.set()
        tty.quiet('released old watch may not settle reopened turn')
        same('stale watch result never rendered', False, b'STOP-STALE' in tty.raw)
        reopened.set()
        tty.until('new generation settles independently', b'Arclet: REOPENED-CANONICAL')
        tty.quit()
        same('Stop and reopen ledger', [('GET', base), ('GET', initial), ('GET', later),
             ('POST', cancel), ('GET', '/sessions?after='), ('GET', base), ('GET', initial),
             ('GET', live + '?attempt=1&offset=13')], gw.calls())


def lost_ack(binary):
    base = '/session/b4-ack'
    admitted = []

    def script(method, path, body):
        if (method, path) == ('GET', base):
            return [turn(admitted[0], 'ACK-RECOVERED', prompt='uncertain prompt')] if admitted else []
        if (method, path) == ('POST', base):
            admitted.append(body['request'])  # Record admission before dropping the response.
            return held(drop, None)
        if admitted and (method, path) == ('GET', base + '/' + admitted[0] + '/live?attempt=0&offset=0'):
            return held(unresolved, (503, {}))
        return 404, {}

    with fixture(binary, 'b4-ack', script) as (tty, gw):
        drop, unresolved = gw.hold(), gw.hold()
        tty.until('lost ACK initial Ready', READY)
        tty.send(b'uncertain prompt\r')
        tty.until('lost ACK submitting while POST held', b'Submitting...')
        tty.wait('admission recorded before losing ACK', lambda: bool(admitted), gw.calls)
        request = check_post('lost ACK exact admission', gw, base, 'uncertain prompt')
        tty.send(b'uncertain prompt\r' + CTRL_O)
        tty.quiet('pre-ACK re-entry blocked')
        same('no early resend or list', [('GET', base), ('POST', base)], gw.calls())
        drop.set()
        live = base + '/' + request + '/live?attempt=0&offset=0'
        tty.wait('unconfirmed submit seeks exact request', lambda: ('GET', live) in gw.calls(), gw.calls)
        tty.send(b'uncertain prompt\r' + CTRL_O)
        tty.quiet('unresolved lookup in flight blocks new admission')
        unresolved.set()
        tty.until('lost ACK unresolved read advises reopen', b'do not resend')
        tty.send(b'uncertain prompt\r' + CTRL_O)
        tty.quiet('unresolved read blocks resend and picker')
        tty.quit()
        same('lost ACK ledger', [('GET', base), ('POST', base), ('GET', live)], gw.calls())
        after_screen = tty.raw.split(b'\x1b[?1049l', 1)[1]
        hint = f'arclet history b4-ack {request}'.encode()
        same('exact-ID recovery hint after terminal restoration', hint,
             hint if hint in after_screen else b'<absent>')
        with fixture(binary, 'b4-ack', script) as (reopen, reader):
            reopen.until('read-only reopen recovers committed admission', b'Arclet: ACK-RECOVERED')
            reopen.quit()
            same('reopened admission read-only', [('GET', base)], reader.calls())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('binary')
    parser.add_argument('mode', choices=('red', 'green'))
    args = parser.parse_args()
    arms = [
        ('1.reply-tail/A4', reply_tail, None),
        ('2.sanitizer/A2', lambda binary: sanitizer(binary, args.mode), None),
        ('3.picker', picker, 'requires session picker and read-only switch'),
        ('3.picker-refusal', picker_refusal, 'requires validated picker and abandoned-read handling'),
        ('3.composer/A1/A3', composer, 'requires multiline and paste-aware composer'),
        ('4.live-growth', live_growth, 'requires provisional tail and status rendering'),
        ('4.stop-late', stop_late, 'requires same-ID reopen and stale-watch fencing'),
        ('4.lost-ack', lost_ack, 'requires unresolved-state picker gating and exact-ID recovery'),
    ]
    failed = False
    for name, run, reason in arms:
        if reason and args.mode == 'red':
            print(f'SKIP {name}: GREEN only — {reason}')
            continue
        print(f'RUN {name}')
        try:
            run(os.path.abspath(args.binary))
        except (AssertionError, OSError, subprocess.TimeoutExpired) as exc:
            print(f'FAIL {name}: {exc}')
            failed = True
        else:
            print(f'PASS {name}')
    return int(failed)


if __name__ == '__main__':
    raise SystemExit(main())

"""PTY smoke check for an already-running disposable Arclet gateway."""
import errno
import fcntl
import os
import pty
import re
import select
import struct
import subprocess
import termios
import time


def run_tui(binary, env, session, prompt, expected, *, pending=False, before_ack=None, stop_after=None) -> bytes:
    """Send a prompt or reopen with an empty prompt; exit when the expected row appears.

    Return only raw PTY output, including normal terminal teardown. The TUI
    needs the fixture's ARCLET_HOME, not its database or provider credentials.
    With before_ack, wait for the submitting screen and an event proving the
    fixture has received the POST but is withholding its response.
    """
    if not env.get('ARCLET_HOME'):
        raise ValueError('ARCLET_HOME must point to the disposable fixture')
    if (prompt and (not prompt.strip() or not prompt.isprintable())) or not expected.isprintable():
        raise ValueError('prompt and expected reply must be nonempty single lines')
    child_env = {'ARCLET_HOME': env['ARCLET_HOME'], 'TERM': 'xterm-256color'}
    ready = re.compile(rb'Ready \(Enter to send\)')
    # ponytail: match one short reply row; parse the screen if multiline checks are needed.
    reply = re.compile(rb'(?<=[\r\n])' + re.escape(b'Arclet: ' + expected.encode())
                       + rb'(?=[\r\n\x1b])')
    transcript = bytearray()
    master, slave = pty.openpty()
    child = None

    def read_until(phase, timeout, marker=None):
        deadline = time.monotonic() + timeout
        start = len(transcript)
        while marker is None or not marker.search(transcript, start):
            remaining = deadline - time.monotonic()
            if remaining <= 0 or not select.select([master], [], [], remaining)[0]:
                raise TimeoutError(f'arclet tui timed out waiting for {phase}')
            try:
                chunk = os.read(master, 4096)
            except OSError as exc:
                if exc.errno != errno.EIO:  # Linux PTY EOF; macOS may return b''.
                    raise
                chunk = b''
            if not chunk:
                if marker is None:
                    return
                raise RuntimeError(f'arclet tui closed before {phase}')
            transcript.extend(chunk)

    def send(keys):
        if os.write(master, keys) != len(keys):
            raise RuntimeError('arclet tui PTY input was truncated')

    try:
        try:
            fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack('HHHH', 30, 120, 0, 0))
            os.set_blocking(master, False)
            child = subprocess.Popen([binary, 'tui', session], env=child_env,
                                     stdin=slave, stdout=slave, stderr=subprocess.DEVNULL,
                                     start_new_session=True)
        finally:
            os.close(slave)
        if prompt:
            read_until('Ready', 5, ready)
            send(prompt.encode() + b'\r')
        if before_ack is not None:
            read_until('submitting turn', 5, re.compile(rb'Submitting\.\.\.'))
            if not before_ack.wait(3):
                raise TimeoutError('fixture did not receive the submission')
        elif pending:
            read_until('accepted turn', 5, re.compile(rb'Arclet: Pending'))
        else:
            if stop_after:
                read_until('incremental reply before Stop', 5, re.compile(re.escape(stop_after.encode())))
                send(b'\x18')  # Ctrl-X; unlike Ctrl-C this must settle the admission.
            read_until('the expected reply', 12, reply)
        send(b'\x03')
        read_until('terminal teardown after Ctrl-C', 3)
        status = child.wait(timeout=2)
        if status != 0:
            raise RuntimeError(f'arclet tui exited with status {status} after Ctrl-C')
        return bytes(transcript)
    finally:
        os.close(master)
        if child is not None and child.poll() is None:
            child.kill()
            child.wait(timeout=2)

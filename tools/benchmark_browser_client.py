"""Prepare a Chromium archive reader before timing an install on Linux or Windows."""
from contextlib import contextmanager
import json
import os
from pathlib import Path
from queue import Empty, Queue
import signal
import socket
import subprocess
from threading import Thread
import time


class BrowserClient:
    def __init__(self, process):
        self.process = process
        self.messages = Queue()
        self.reader = Thread(target=self._read, daemon=True)
        self.reader.start()

    def _read(self):
        # The driver can be busy reading MCP when Chromium sees the row. Timestamp
        # immediately, on the same Python clock used for the installer download.
        for line in self.process.stdout:
            self.messages.put((time.monotonic_ns(), line.rstrip(b'\r\n')))
        self.messages.put((time.monotonic_ns(), None))

    def receive(self, timeout):
        try:
            stamp, message = self.messages.get(timeout=timeout)
        except Empty:
            raise ValueError('Timed out waiting for the Chromium archive probe') from None
        if message is None:
            raise ValueError('Chromium ended without a matching archive receipt')
        return stamp, message

    def navigate(self):
        navigation = time.monotonic_ns()
        self.process.stdin.write(b'GO\n')
        self.process.stdin.flush()
        return navigation


@contextmanager
def prepared_browser(settings):
    """Yield after the fresh browser on about:blank is ready, before downloading."""
    probe = Path(__file__).with_name('benchmark_archive_browser.js')
    process = subprocess.Popen(['node', str(probe), str(settings)], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                               start_new_session=(os.name != 'nt'))
    browser = BrowserClient(process)
    try:
        _, message = browser.receive(60)
        if message != b'READY':
            raise ValueError('Chromium did not prepare its empty browser before download')
        yield browser
    finally:
        try:
            if process.poll() is None:
                process.stdin.write(b'CANCEL\n')
                process.stdin.flush()
        except (BrokenPipeError, OSError):
            pass
        try:
            process.stdin.close()
        except (BrokenPipeError, OSError):
            pass
        try:
            process.wait(timeout=12)
        except subprocess.TimeoutExpired:
            # A stalled probe may still own a browser with multiple child processes.
            if os.name == 'nt':
                subprocess.run(['taskkill', '/T', '/F', '/PID', str(process.pid)],
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=10)
            else:
                try:
                    os.killpg(process.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
            process.wait(timeout=10)
        browser.reader.join(timeout=2)
        process.stdout.close()


def navigate_when_ready(browser, endpoint, *, phases=None):
    deadline = time.monotonic() + 40
    while time.monotonic() < deadline:
        try:
            with socket.create_connection(endpoint, timeout=0.5):
                if phases is not None:
                    phases['web_listener_seen'] = time.monotonic_ns()
                break
        except OSError:
            time.sleep(0.05)
    else:
        raise ValueError('installed Web did not open its listener')
    return browser.navigate()


def browser_result(browser, identity, start, navigation):
    visible, raw = browser.receive(60)
    receipt = json.loads(raw)
    if (not start <= navigation <= visible <= time.monotonic_ns() or not receipt.get('browser')
            or not str(receipt.get('visible_ns', '')).isdigit()
            or (receipt.get('sha256'), receipt.get('utf8_bytes')) != (identity['sha256'], identity['utf8_bytes'])):
        raise ValueError('invalid browser receipt for this installation')
    return dict(start_to_browser_archive_s=(visible-start)/1e9, browser_version=receipt['browser'],
                browser_line_sha256=receipt['sha256'], browser_visible_ns=visible)

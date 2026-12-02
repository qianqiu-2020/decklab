"""Byte-counted, rate-limited download fixtures shared by installer benchmarks."""
from contextlib import contextmanager
import hashlib
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import threading
import time
from urllib.request import ProxyHandler, build_opener


class QuietHandler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass


@contextmanager
def serving(server):
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield server
    finally:
        server.shutdown()
        thread.join()
        server.server_close()


@contextmanager
def installer_source(packages, bps):
    class Download(QuietHandler):
        def do_GET(self):
            package = packages.get(self.path)
            if package is None:
                self.send_error(HTTPStatus.NOT_FOUND)
                return
            self.send_response(200)
            self.send_header('Content-Length', str(package.stat().st_size))
            self.end_headers()
            started = time.monotonic()
            sent = 0
            with package.open('rb') as source:
                for chunk in iter(lambda: source.read(128 * 1024), b''):
                    sent += len(chunk)
                    time.sleep(max(0, started + sent * 8 / bps - time.monotonic()))
                    self.wfile.write(chunk)

    with serving(ThreadingHTTPServer(('127.0.0.1', 0), Download)) as server:
        yield f'http://127.0.0.1:{server.server_port}'


def file_digest(path):
    result = hashlib.sha256()
    with path.open('rb') as f:
        for block in iter(lambda: f.read(1024 * 1024), b''):
            result.update(block)
    return result.hexdigest()


def get_installer(url, destination, digest):
    result = hashlib.sha256()
    opener = build_opener(ProxyHandler({}))
    with opener.open(url, timeout=30) as response, destination.open('wb') as target:
        for chunk in iter(lambda: response.read(256 * 1024), b''):
            result.update(chunk)
            target.write(chunk)
    if result.hexdigest() != digest:
        raise ValueError('downloaded installer SHA-256 changed')
    destination.chmod(0o644)

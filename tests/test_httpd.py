from contextlib import ExitStack, closing
from http.client import HTTPConnection
from http.server import BaseHTTPRequestHandler
from pathlib import Path
import socket
import sys
import tempfile
import threading
import unittest

from decklab_core.httpd import BoundedThreadingTCPServer, admit_terminal_stream


class TerminalStreamCapacityTests(unittest.TestCase):
    def test_full_stream_capacity_preserves_short_requests(self):
        release = threading.Event()

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_GET(self):
                if self.path == '/terminal':
                    if not admit_terminal_stream(self):
                        self.send_error(503)
                        return
                    self.send_response(200)
                    self.send_header('Connection', 'close')
                    self.end_headers()
                    self.wfile.write(b'ready\n')
                    release.wait(5)
                else:
                    self.send_response(200)
                    self.send_header('Content-Length', '0')
                    self.end_headers()

        class Station(BoundedThreadingTCPServer):
            max_workers = 2
            max_terminal_streams = 2

        with Station(('127.0.0.1', 0), Handler) as server:
            worker = threading.Thread(target=server.serve_forever, kwargs={'poll_interval': .05})
            worker.start()

            def request(route):
                connection = open_requests.enter_context(closing(HTTPConnection(*server.server_address, timeout=2)))
                connection.request('GET', route)
                return open_requests.enter_context(closing(connection.getresponse()))

            try:
                with ExitStack() as open_requests:
                    first, second = request('/terminal'), request('/terminal')
                    self.assertEqual((first.readline(), second.readline()), (b'ready\n', b'ready\n'))
                    self.assertEqual(request('/terminal').status, 503)
                    self.assertEqual(request('/healthz').status, 200)
                    release.set()
                    self.assertEqual((first.read(), second.read()), (b'', b''))
            finally:
                release.set()
                server.shutdown()
                worker.join(2)


    def test_listener_that_hands_requests_to_the_control_server_admits_streams(self):
        # Like the HTTPS listener: its worker runs the handler with the shared
        # control server, which did not admit this connection itself.
        release = threading.Event()

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_GET(self):
                if not admit_terminal_stream(self):
                    self.send_error(503)
                    return
                self.send_response(200)
                self.send_header('Connection', 'close')
                self.end_headers()
                self.wfile.write(b'ready\n')
                self.wfile.flush()
                release.wait(5)

        class Listener(BoundedThreadingTCPServer):
            max_workers = 2
            max_terminal_streams = 1

            def finish_request(self, request, client_address):
                self.RequestHandlerClass(request, client_address, self.control)

        with BoundedThreadingTCPServer(('127.0.0.1', 0), Handler) as control, \
                Listener(('127.0.0.1', 0), Handler) as listener:
            listener.control = control
            worker = threading.Thread(target=listener.serve_forever, kwargs={'poll_interval': .05})
            worker.start()
            try:
                with ExitStack() as open_requests:
                    def request():
                        connection = open_requests.enter_context(
                            closing(HTTPConnection(*listener.server_address, timeout=2)))
                        connection.request('GET', '/terminal')
                        return open_requests.enter_context(closing(connection.getresponse()))

                    first = request()
                    self.assertEqual((first.status, first.readline()), (200, b'ready\n'))
                    self.assertEqual(request().status, 503, 'the listener stream limit must apply')
                    release.set()
            finally:
                release.set()
                listener.shutdown()
                worker.join(2)


@unittest.skipUnless(sys.platform.startswith('linux'), 'requires Linux Unix socket queue semantics')
class LocalCollectorBacklogTests(unittest.TestCase):
    def test_short_connection_burst_fits_the_existing_worker_capacity(self):
        from decklab_core.httpd import BoundedThreadingUnixServer

        with tempfile.TemporaryDirectory() as directory, ExitStack() as requests:
            address = str(Path(directory) / 'collector.sock')
            with BoundedThreadingUnixServer(address, BaseHTTPRequestHandler) as server:
                # Hold off accept() so the test does not depend on thread timing.
                for _ in range(server.max_workers):
                    client = requests.enter_context(socket.socket(socket.AF_UNIX, socket.SOCK_STREAM))
                    client.settimeout(1)
                    client.connect(address)

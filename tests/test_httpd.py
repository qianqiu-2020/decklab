from contextlib import ExitStack
from http.server import BaseHTTPRequestHandler
from pathlib import Path
import socket
import sys
import tempfile
import unittest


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

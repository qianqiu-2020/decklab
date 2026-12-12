"""Exercise Web startup with an archive and a gateway whose readiness we control."""
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack, contextmanager
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
from types import SimpleNamespace
import queue
import socket
import sys
import tempfile
import threading
import unittest
from unittest import mock

from decklab_core import control_server as control, mcp_host
from decklab_core.web_settings import WebSettings


OWNER = 'fixture-web-owner'
LOG = '/api/log?key=fixture-board&file=serial.log&off=0'
LINE = 'console ready\n'


def request(address, path, token=None, payload=None):
    conn = http.client.HTTPConnection(*address, timeout=5)
    try:
        headers = {'Authorization': 'Bearer ' + token} if token else {}
        if payload is not None:
            headers['Content-Type'] = 'application/json'
        conn.request('GET' if payload is None else 'POST', path,
                     json.dumps(payload) if payload is not None else None, headers)
        response = conn.getresponse()
        return response.status, json.loads(response.read())
    finally:
        conn.close()


@contextmanager
def archive_and_gateway(directory):
    archive = directory / 'serial.log'
    archive.write_text(LINE, encoding='utf-8')

    class Peer(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def reply(self, status, data):
            body = json.dumps(data).encode()
            self.send_response(status)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self):
            if self.path == LOG:
                self.reply(200, {'file': archive.name, 'data': archive.read_text(encoding='utf-8')})
            elif self.path == '/mcp':
                self.reply(401, {'error': 'missing credential'})
            else:
                self.reply(404, {})

        def do_POST(self):
            if self.path != '/mcp' or self.headers.get('Authorization') != 'Bearer ' + self.server.token:
                self.reply(403, {})
                return
            body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
            self.reply(200, {'jsonrpc': '2.0', 'id': body['id'], 'result': {'tools': []}})

    with ThreadingHTTPServer(('127.0.0.1', 0), Peer) as peer:
        worker = threading.Thread(target=peer.serve_forever, daemon=True)
        worker.start()
        try:
            yield peer
        finally:
            peer.shutdown()
            worker.join()


class WebStartupTests(unittest.TestCase):
    def test_plain_http_mcp_denial_drains_in_flight_post(self):
        draining = threading.Event()
        payload = b'{"jsonrpc":"2.0","id":1,"method":"tools/list"}'

        class Control(control.ControlHandler):
            def _mcp_proxy(self):
                if self.headers.get('Mcp-Method') == 'subscriptions/listen':
                    draining.set()
                return super()._mcp_proxy()

            def _small_body_length(self, limit):
                length = super()._small_body_length(limit)
                draining.set()
                return length

            def log_message(self, *_):
                pass

        with ThreadingHTTPServer(('127.0.0.1', 0), Control) as server:
            worker = threading.Thread(target=server.serve_forever, daemon=True)
            worker.start()
            try:
                host = server.mcp_host = SimpleNamespace(requests=threading.BoundedSemaphore(1),
                    snapshot=lambda: {'mcp_error': 'unavailable'})
                for expected in (401, 403, 400, 503, 429, 200):
                    draining.clear()
                    host.target = ('127.0.0.1', 0) if expected in (429, 200) else None
                    if expected == 429:
                        host.requests.acquire()
                    identity = SimpleNamespace(owner=False, credential='grant',
                                               grant=None if expected == 401 else {'scope': 'device'})
                    with self.subTest(status=expected), mock.patch.object(control, 'access_identity', return_value=identity), \
                            socket.create_connection(server.server_address, timeout=3) as connection:
                        path = '/mcp?bad' if expected == 400 else '/mcp'
                        authority = 'other.example.test' if expected == 403 else 'localhost:%d' % server.server_port
                        method = 'subscriptions/listen' if expected == 200 else 'tools/list'
                        body = payload.replace(b'tools/list', method.encode()).ljust(65536)
                        connection.sendall((f'POST {path} HTTP/1.1\r\nHost: {authority}\r\nMcp-Method: {method}\r\n'
                                            f'Content-Length: {len(body)}\r\n\r\n').encode())
                        self.assertTrue(draining.wait(2), 'request was closed with the body still in flight')
                        connection.sendall(body)
                        with http.client.HTTPResponse(connection) as response:
                            response.begin()
                            self.assertEqual(response.status, expected)
                            data = json.loads(response.read())
                            if expected == 401:
                                self.assertEqual(response.headers['WWW-Authenticate'], 'Bearer')
                                self.assertEqual(data['code'], 'unauthorized')
                            if expected == 200:
                                self.assertEqual(data['error']['code'], -32601)
                    if expected == 429:
                        host.requests.release()
            finally:
                server.shutdown()
                worker.join()

    def test_archive_and_authentication_while_gateway_is_starting(self):
        with tempfile.TemporaryDirectory() as temp, ExitStack() as scope:
            base = Path(temp)
            peer = scope.enter_context(archive_and_gateway(base))
            entered, release = threading.Event(), threading.Event()
            access_requested, mcp_requested = threading.Event(), threading.Event()
            serving = queue.Queue()

            class Control(control.ControlHandler):
                trust_loopback = False

                def _mcp_status(self):
                    if self.path == '/api/access':
                        access_requested.set()
                    return super()._mcp_status()

                def _mcp_proxy(self):
                    if self.headers.get('Authorization'):
                        mcp_requested.set()
                    return super()._mcp_proxy()

            def gateway_command(ready):
                entered.set()
                if not release.wait(10):
                    raise RuntimeError('test gateway release timed out')
                ready.write_text(json.dumps({'host': '127.0.0.1', 'port': peer.server_port}))
                return [sys.executable, '-c', 'import time; time.sleep(30)']

            settings = WebSettings(base / 'settings.json', {'DECKLAB_BASE': temp})
            scope.enter_context(mock.patch.multiple(control, SETTINGS=settings, BASE=temp, AUTH_TOKEN=OWNER,
                                                    SOCKET=peer.server_address, ControlHandler=Control))
            scope.enter_context(mock.patch.object(control.signal, 'signal'))
            scope.enter_context(mock.patch.object(mcp_host, 'BASE', temp))
            scope.enter_context(mock.patch.object(mcp_host.MCPHost, '_native_gateway', return_value=None))
            command = scope.enter_context(mock.patch.object(mcp_host.MCPHost, '_command', side_effect=gateway_command))
            scope.enter_context(mock.patch.dict(os.environ, {'DECKLAB_AGENT_TOKENS_FILE': '', 'DECKLAB_BIND': '127.0.0.1',
                    'DECKLAB_BACKEND_URL': '', 'DECKLAB_HTTPS_PORT': '0', 'DECKLAB_MCP_ENABLED': '1'}))
            scope.enter_context(mock.patch.object(sys, 'argv', ['web', '0', '127.0.0.1', '--no-browser']))
            pool = scope.enter_context(ThreadPoolExecutor(max_workers=3))
            run = pool.submit(control.main, ready=serving.put)
            server = None
            try:
                self.assertTrue(entered.wait(4), 'the gateway did not start')
                server = serving.get(timeout=3)
                address = server.server_address
                peer.token, _ = Control.grant_store.issue('device', 'EXAMPLE-001')
                self.assertEqual(request(address, LOG)[0], 401)
                self.assertEqual(request(address, '/mcp')[0], 401)
                access = pool.submit(request, address, '/api/access', OWNER)
                rpc = pool.submit(request, address, '/mcp', peer.token,
                                  {'jsonrpc': '2.0', 'id': 9, 'method': 'tools/list'})
                self.assertTrue(access_requested.wait(2))
                self.assertTrue(mcp_requested.wait(2))
                self.assertEqual(request(address, LOG, OWNER), (200, {'file': 'serial.log', 'data': LINE}))
                self.assertFalse(access.done())
                self.assertFalse(rpc.done())
                release.set()
                status, info = access.result(timeout=4)
                self.assertEqual(status, 200)
                self.assertTrue(info['mcp_enabled'])
                self.assertEqual(rpc.result(timeout=4), (200, {'jsonrpc': '2.0', 'id': 9, 'result': {'tools': []}}))
                command.assert_called_once()
            finally:
                release.set()
                if server is None and not run.done():
                    server = serving.get(timeout=5)
                if server is not None:
                    server.shutdown()
                run.result(timeout=5)

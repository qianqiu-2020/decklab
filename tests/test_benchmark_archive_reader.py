import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import secrets
import subprocess
import sys
import tempfile
import threading
import unittest
from urllib.parse import parse_qs, urlsplit

from tools.benchmark_archive_reader import check_at_endpoint


SCRIPT = Path(__file__).resolve().parents[1] / 'tools' / 'benchmark_archive_reader.py'


class ArchiveReaderTest(unittest.TestCase):
    def setUp(self):
        self.line = 'fixture 渲染完成'
        self.grant_token = secrets.token_urlsafe(24)
        self.grant_id = secrets.token_hex(8)
        self.session = secrets.token_hex(8)
        self.config = dict(owner=secrets.token_urlsafe(24), key='board-demo', serial='DEMO-001',
                           connection_id='demo-connection', archive='boot.log', anchor=64,
                           utf8_bytes=len(self.line.encode()), sha256=hashlib.sha256(self.line.encode()).hexdigest())
        self.calls = []
        self.use_sse = False
        self.bad_mcp_line = False
        self.reject_web_log = False
        fixture = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def send_data(self, status, data, content_type='application/json', headers=None):
                self.send_response(status)
                self.send_header('Content-Type', content_type)
                self.send_header('Content-Length', str(len(data)))
                for key, value in (headers or {}).items():
                    self.send_header(key, value)
                self.end_headers()
                self.wfile.write(data)

            def authorized(self, token):
                if self.headers.get('Authorization') == 'Bearer ' + token:
                    return True
                self.send_data(403, fixture.line.encode())
                return False

            def do_GET(self):
                route = urlsplit(self.path)
                fixture.calls.append(route.path)
                if not self.authorized(fixture.config['owner']):
                    return
                if route.path == '/api/devices':
                    self.send_data(200, json.dumps(fixture.devices()).encode())
                elif (route.path == '/api/log' and not fixture.reject_web_log
                      and parse_qs(route.query) == dict(key=['board-demo'], serial=['DEMO-001'],
                                                        file=['boot.log'], view=['lines'], off=['64'])):
                    self.send_data(200, json.dumps(fixture.archive(fixture.line)).encode())
                else:
                    self.send_data(400, fixture.line.encode())

            def do_POST(self):
                payload = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
                if not self.authorized(fixture.grant_token if self.path == '/mcp' else fixture.config['owner']):
                    return
                if self.path == '/api/agent-share' and payload == {'scope': 'device', 'serial': 'DEMO-001'}:
                    fixture.calls.append(self.path)
                    result = {'token': fixture.grant_token, 'grant': dict(payload, id=fixture.grant_id)}
                    return self.send_data(200, json.dumps(result).encode())
                if self.path == '/api/agent-revoke' and payload == {'id': fixture.grant_id}:
                    fixture.calls.append(self.path)
                    return self.send_data(200, json.dumps(dict(payload, ok=True)).encode())
                if self.path != '/mcp':
                    return self.send_data(404, b'{}')
                method = payload['method']
                fixture.calls.append(method)
                headers = {}
                if method == 'initialize':
                    result = {'protocolVersion': payload['params']['protocolVersion']}
                    headers['Mcp-Session-Id'] = fixture.session
                elif (self.headers.get('Mcp-Session-Id') != fixture.session
                      or not self.headers.get('Mcp-Protocol-Version')):
                    return self.send_data(400, b'{}')
                elif method == 'notifications/initialized' and 'id' not in payload:
                    return self.send_data(202, b'')
                elif method == 'tools/call':
                    params = payload['params']
                    if params == {'name': 'list_devices', 'arguments': {}}:
                        value = fixture.devices()
                    elif params == {'name': 'read_archive_log', 'arguments': {
                            'device': 'board-demo', 'file': 'boot.log', 'offset': 64}}:
                        value = fixture.archive(fixture.line + ' altered' if fixture.bad_mcp_line else fixture.line)
                    else:
                        return self.send_data(400, b'{}')
                    result = {'structuredContent': value}
                else:
                    return self.send_data(400, b'{}')
                body = json.dumps({'jsonrpc': '2.0', 'id': payload['id'], 'result': result}).encode()
                if fixture.use_sse:
                    wire = b': ping\r\n\r\ndata: {"method":"notice"}\r\n\r\ndata: ' + body + b'\r\n\r\n'
                    return self.send_data(200, wire, 'text/event-stream', headers)
                self.send_data(200, body, headers=headers)

        self.server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        thread = threading.Thread(target=self.server.serve_forever, kwargs={'poll_interval': 0.02}, daemon=True)
        thread.start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(thread.join)
        self.addCleanup(self.server.shutdown)
        self.config['url'] = 'http://127.0.0.1:' + str(self.server.server_port)

    def devices(self):
        return {'devices': [{'key': self.config['key'], 'serial': self.config['serial'], 'alive': True,
                             'connection_id': self.config['connection_id']}]}

    def archive(self, line):
        return {'key': self.config['key'], 'file': self.config['archive'], 'focus': 64,
                'lines': [{'off': 64, 'text': line}]}

    def read(self):
        with tempfile.TemporaryDirectory() as directory:
            config = Path(directory) / 'config.json'
            config.write_text(json.dumps(self.config))
            result = subprocess.run([sys.executable, str(SCRIPT), str(config)], text=True,
                                    capture_output=True, timeout=5)
        for private in (self.config['owner'], self.grant_token, self.line):
            self.assertNotIn(private, result.stdout + result.stderr)
        return result

    def test_exact_sequence_and_clocks_in_both_encodings(self):
        for self.use_sse in [False, True]:
            with self.subTest(sse=self.use_sse):
                self.calls.clear()
                result = self.read()
                self.assertEqual(result.returncode, 0, result.stderr)
                times = json.loads(result.stdout)
                self.assertEqual(set(times), {'web_ns', 'mcp_ns'})
                self.assertGreater(times['web_ns'], 0)
                self.assertGreater(times['mcp_ns'], times['web_ns'])
                self.assertEqual(self.calls, ['/api/devices', '/api/log', '/api/agent-share', 'initialize',
                                              'notifications/initialized', 'tools/call', 'tools/call',
                                              '/api/agent-revoke'])

    def test_changed_mcp_line_revokes_grant(self):
        self.bad_mcp_line = True
        result = self.read()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, '')
        self.assertIn('archive content changed', result.stderr)
        self.assertEqual(self.calls[-1], '/api/agent-revoke')

    def test_phase_receipt_uses_the_same_archive_requests(self):
        phases = {}
        times = check_at_endpoint(self.config, self.server.server_address, phases=phases)
        self.assertEqual(set(times), {'web_ns', 'mcp_ns'})
        self.assertEqual(self.calls, ['/api/devices', '/api/log', '/api/agent-share', 'initialize',
                                      'notifications/initialized', 'tools/call', 'tools/call',
                                      '/api/agent-revoke'])
        stamps = [phases['web_device_verified'], times['web_ns'], phases['mcp_grant_verified'],
                  phases['mcp_initialized'], phases['mcp_device_verified'], times['mcp_ns']]
        self.assertEqual(stamps, sorted(stamps))

    def test_web_error_stops_before_grant(self):
        self.reject_web_log = True
        result = self.read()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, '')
        self.assertEqual(self.calls, ['/api/devices', '/api/log'])

    def test_nonlocal_address_is_rejected(self):
        self.config['url'] = 'http://192.0.2.1:8080'
        self.assertNotEqual(self.read().returncode, 0)
        self.assertFalse(self.calls)

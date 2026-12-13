"""Exercise the public HTTPS probe against synthetic loopback endpoints only."""
from contextlib import closing, contextmanager
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import shutil
import socket
import ssl
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from urllib.parse import urlencode

from tools.check_station_https import CheckError, StationProbe


ROOT = Path(__file__).resolve().parents[1]
TEMPLATE = ROOT / 'packaging/nginx/station-https.conf.example'
NGINX = shutil.which('nginx')
OPENSSL = shutil.which('openssl')
OWNER = 'fixture-owner'
DEVICE = 'fixture-read'
SERIAL = 'EXAMPLE-001'
KEY = 'fixture-board'
NODE = 'station-node.example.test'
EVENTS = '/api/session-events?' + urlencode(dict(key=KEY, serial=SERIAL, sid='serial', off=0))


def certificate(base, name, alt_name='IP:127.0.0.1'):
    cert, key = base / (name + '.pem'), base / (name + '.key')
    subprocess.run([OPENSSL, 'req', '-new', '-x509', '-newkey', 'rsa:2048', '-nodes',
                    '-days', '2', '-subj', '/CN=fixture', '-addext', 'subjectAltName=' + alt_name,
                    '-keyout', str(key), '-out', str(cert)], check=True, capture_output=True, timeout=15)
    return cert, key


class Endpoint(BaseHTTPRequestHandler):
    """Canned probe replies. Unknown paths and non-empty denial probes fail closed."""

    def log_message(self, *_):
        pass

    def reply(self, status, payload, content_type='application/json', **headers):
        body = payload if isinstance(payload, bytes) else json.dumps(payload).encode()
        self.send_response(status)
        self.send_header('Content-Type', content_type)
        self.send_header('Content-Length', str(len(body)))
        for name, value in headers.items():
            self.send_header(name, value)
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        server = self.server
        server.requests.append((self.path, self.headers, None))
        auth = self.headers.get('Authorization')
        if server.fleet:
            if self.path == '/healthz':
                return self.reply(200, {'service': 'decklab-fleet'})
            return self.reply(401, {'error': 'bearer-required'},
                              **{'WWW-Authenticate': 'Bearer realm="DeckLab Fleet"'})
        if self.path == '/api/access':
            if not auth:
                return self.reply(server.challenge_status, {'code': 'unauthorized'},
                                  **{'WWW-Authenticate': 'Basic realm="decklab"'})
            if auth == 'Bearer ' + OWNER:
                return self.reply(200, {'public_origin': server.origin, 'share_host_allowed': True,
                                        'open_access': False, 'mcp_enabled': True, 'mcp_url': '/mcp',
                                        'version': '1.2.3'})
        if self.path == EVENTS and auth == 'Bearer ' + OWNER:
            self.send_response(200)
            self.send_header('Content-Type', 'text/event-stream')
            self.end_headers()
            self.wfile.write(b'data: {"key":"fixture-board","sid":"serial","off":42}\n\n')
            self.wfile.flush()
            server.stream_done.wait(15)
            return
        self.send_error(400)

    def do_POST(self):
        server = self.server
        request = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        server.requests.append((self.path, self.headers, request))
        auth = self.headers.get('Authorization')
        if self.path == '/api/update-install' and auth == 'Bearer ' + OWNER and request == {}:
            if server.relay:
                return self.reply(403, b'403: Forbidden', 'text/plain')
            return self.reply(server.install_status, {'code': 'forbidden'})
        if self.path != '/mcp':
            return self.send_error(400)
        if auth is None and request['method'] == 'tools/list':
            return self.reply(401, {'code': 'unauthorized'})
        if auth != 'Bearer ' + DEVICE:
            return self.send_error(400)
        method = request['method']
        if method == 'initialize':
            return self.reply(200, {'jsonrpc': '2.0', 'id': request['id'],
                                    'result': {'protocolVersion': '2025-11-25'}},
                              **{'Mcp-Session-Id': 'fixture-session'})
        if (self.headers.get('Mcp-Session-Id') != 'fixture-session'
                or self.headers.get('MCP-Protocol-Version') != '2025-11-25'):
            return self.send_error(400)
        params = request['params']
        if method == 'notifications/initialized':
            return self.reply(202, b'')
        if method == 'tools/list' and params == {}:
            result = {'tools': [{'name': name} for name in server.first_tools], 'nextCursor': 'last-page'}
        elif method == 'tools/list' and params == {'cursor': 'last-page'}:
            result = {'tools': [{'name': name} for name in ('read_boot', 'read_archive_log')]}
        elif method == 'tools/call' and params == {'name': 'send_input', 'arguments': {}} and server.relay:
            return self.reply(server.input_status, b'403: Forbidden', 'text/plain')
        elif method == 'tools/call' and params == {'name': 'list_devices', 'arguments': {}}:
            result = {'structuredContent': {'devices': server.devices}}
        else:
            return self.send_error(400)
        self.reply(200, {'jsonrpc': '2.0', 'id': request['id'], 'result': result})


@contextmanager
def listening(cert):
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(*cert)
    with ThreadingHTTPServer(('127.0.0.1', 0), Endpoint) as server:
        server.socket = context.wrap_socket(server.socket, server_side=True)
        server.origin = f'https://127.0.0.1:{server.server_port}'
        server.requests = []
        server.fleet = server.relay = False
        server.challenge_status = 401
        server.install_status = server.input_status = 403
        server.first_tools = ['list_devices', 'read_terminal', 'list_logs']
        server.devices = [{'key': KEY, 'serial': SERIAL, 'alive': True}]
        server.stream_done = threading.Event()
        worker = threading.Thread(target=server.serve_forever, args=(0.05,), daemon=True)
        worker.start()
        try:
            yield server
        finally:
            server.stream_done.set()
            server.shutdown()
            worker.join(3)


@contextmanager
def proxy(base, port, station_port, entry_cert, upstream_ca, upstream_name='station-node.example.test'):
    config = base / 'nginx.conf'
    content = TEMPLATE.read_text().replace('listen 443 ', f'listen 127.0.0.1:{port} ')
    content = content.replace('station.example.test', '127.0.0.1')
    content = content.replace('192.0.2.21:8443', f'127.0.0.1:{station_port}')
    content = content.replace('station-node.example.test', upstream_name)
    content = content.replace('/etc/nginx/tls/station-chain.pem', str(entry_cert[0]))
    content = content.replace('/etc/nginx/tls/station-key.pem', str(entry_cert[1]))
    content = content.replace('/etc/nginx/tls/station-upstream-ca.pem', str(upstream_ca))
    if (f'listen 127.0.0.1:{port} ' not in content
            or f'proxy_pass https://127.0.0.1:{station_port};' not in content):
        raise AssertionError('expected loopback proxy template')
    config.write_text('pid nginx.pid; daemon off; master_process off; error_log stderr;\n'
                      'events {}\nhttp { access_log off; client_body_temp_path body; '
                      'proxy_temp_path proxy; fastcgi_temp_path fastcgi; '
                      'uwsgi_temp_path uwsgi; scgi_temp_path scgi;\n' + content + '\n}\n')
    command = [NGINX, '-p', str(base) + '/', '-c', str(config)]
    subprocess.run(command + ['-t'], check=True, capture_output=True)
    with (base / 'nginx-errors.log').open('w+b') as logs:
        process = subprocess.Popen(command, stderr=logs, stdout=subprocess.DEVNULL)
        try:
            deadline = time.monotonic() + 5
            while time.monotonic() < deadline and process.poll() is None:
                try:
                    with closing(socket.create_connection(('127.0.0.1', port), .1)):
                        break
                except OSError:
                    time.sleep(.03)
            else:
                logs.seek(0)
                raise AssertionError('proxy did not open its loopback listener: ' + logs.read().decode())
            yield
        finally:
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(5)


@unittest.skipUnless(OPENSSL, 'OpenSSL is required for temporary HTTPS certificates')
class StationUpstreamTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory(prefix='decklab-https-')
        self.addCleanup(directory.cleanup)
        self.base = Path(directory.name)
        self.entry = certificate(self.base, 'entry')
        self.trust = self.entry[0]

    def cli(self, origin, *options, status=0):
        result = subprocess.run([sys.executable, str(ROOT / 'tools/check_station_https.py'),
                                 origin, *options], capture_output=True, text=True, timeout=10)
        for token in (OWNER, DEVICE):
            self.assertNotIn(token, result.stdout + result.stderr)
        self.assertEqual(result.returncode, status, result.stderr)
        return result.stderr if status else json.loads(result.stdout)

    def test_external_relay_accepts_broker_denial_and_follows_read_only_mcp_catalog(self):
        owner, device = self.base / 'owner.txt', self.base / 'device.txt'
        owner.write_text(OWNER)
        device.write_text(DEVICE)
        with listening(self.entry) as server:
            server.relay = True
            preflight = self.cli(server.origin, '--ca-file', self.trust, '--check-origin')
            self.assertTrue(preflight['station_authentication_required'])
            self.assertEqual([(path, headers.get('Authorization'), body)
                              for path, headers, body in server.requests], [('/api/access', None, None)])
            receipt = self.cli(server.origin, '--ca-file', self.trust, '--owner-token-file', owner,
                               '--device-token-file', device, '--serial', SERIAL, '--read-only-relay')
            for key in ('relay_mcp_read_only', 'relay_mcp_input_denied', 'scoped_board',
                        'remote_install_denied', 'terminal_event'):
                self.assertIs(receipt[key], True)
            self.assertEqual([body for path, _, body in server.requests if path == '/api/update-install'], [{}])
            params = [body.get('params') for path, _, body in server.requests if path == '/mcp']
            self.assertIn({'cursor': 'last-page'}, params)
            self.assertEqual([p for p in params if p and 'name' in p],
                             [{'name': 'send_input', 'arguments': {}}, {'name': 'list_devices', 'arguments': {}}])
            self.assertFalse(server.stream_done.is_set())

            probe = StationProbe(server.origin, self.trust)
            with self.assertRaises(ValueError):
                probe.access(OWNER)  # A plain broker denial is insufficient for a direct station.
            server.input_status = 200
            with self.assertRaisesRegex(CheckError, 'did not reject'):
                probe.scoped_board(DEVICE, SERIAL, read_only_relay=True)
            server.input_status = 403
            server.first_tools.append('send_input')
            with self.assertRaisesRegex(CheckError, 'outside the read-only catalog'):
                probe.scoped_board(DEVICE, SERIAL, read_only_relay=True)

    def test_external_fleet_origin_receives_no_owner_credential(self):
        with listening(self.entry) as server:
            server.fleet = True
            with self.assertRaisesRegex(CheckError, 'scheduling center'):
                StationProbe(server.origin, self.trust).access(OWNER)
            self.assertIn('scheduling center', self.cli(server.origin, '--ca-file', self.trust,
                                                        '--check-origin', status=1))
            self.assertEqual([(path, headers.get('Authorization'), headers.get('X-Forwarded-Proto'))
                              for path, headers, _ in server.requests],
                             [('/api/access', None, None), ('/healthz', None, None)] * 2)

    def test_uses_gateway_certificate_name_and_public_host_without_credentials(self):
        origin = 'https://station.example.test:9443'
        node = certificate(self.base, 'node', 'DNS:' + NODE)
        with listening(node) as server:
            address, port = server.server_address
            options = ['--upstream-ip', address, '--upstream-port', str(port), '--upstream-name', NODE,
                       '--ca-file', node[0]]
            receipt = self.cli(origin, *options)
            self.assertEqual(receipt['upstream_http_status'], 401)
            der = ssl.PEM_cert_to_DER_cert(node[0].read_text())
            self.assertEqual(receipt['leaf_sha256'], hashlib.sha256(der).hexdigest())
            self.assertEqual([(path, headers.get('Host'), headers.get('X-Forwarded-Proto'),
                               headers.get('Authorization')) for path, headers, _ in server.requests],
                             [('/api/access', 'station.example.test:9443', 'https', None)])
            self.assertIn('takes no credentials', self.cli(origin, *options, '--owner-token-file',
                                                          self.base / 'absent', status=2))
            for ca, name in ((self.trust, NODE), (node[0], 'other.example.test')):
                with self.subTest(name=name), self.assertRaises(ssl.SSLCertVerificationError):
                    StationProbe(origin, ca, upstream=server.server_address, upstream_name=name).upstream_access()
            self.assertEqual(len(server.requests), 1)
            server.challenge_status = 200
            with self.assertRaisesRegex(CheckError, 'HTTP 200'):
                StationProbe(origin, node[0], upstream=server.server_address, upstream_name=NODE).upstream_access()

    def test_station_requires_install_denial_and_exact_device_scope(self):
        with listening(self.entry) as server:
            probe = StationProbe(server.origin, self.trust)
            self.assertEqual(probe.access(OWNER), '1.2.3')
            self.assertEqual(probe.scoped_board(DEVICE, SERIAL), (KEY, '2025-11-25'))
            probe.terminal(OWNER, KEY, SERIAL)
            server.install_status = 400
            with self.assertRaisesRegex(CheckError, 'expected 403'):
                probe.access(OWNER)
            with self.assertRaisesRegex(CheckError, 'expected online board'):
                probe.scoped_board(DEVICE, 'OTHER')
            server.devices.append({'key': 'other', 'serial': 'OTHER', 'alive': True})
            with self.assertRaisesRegex(CheckError, 'exactly one board'):
                probe.scoped_board(DEVICE, SERIAL)

    @unittest.skipUnless(NGINX, 'Nginx is required for the reverse proxy integration test')
    def test_two_hop_tls_terminal_mcp_and_install_boundary(self):
        node = certificate(self.base, 'node', 'DNS:' + NODE)
        with listening(node) as station:
            with socket.socket() as reservation:
                reservation.bind(('127.0.0.1', 0))
                port = reservation.getsockname()[1]
            station.origin = f'https://127.0.0.1:{port}'
            probe = StationProbe(station.origin, self.trust)
            with proxy(self.base, port, station.server_port, self.entry, node[0]):
                with self.assertRaises(ssl.SSLCertVerificationError):
                    StationProbe(station.origin).access(OWNER)
                self.assertFalse(station.requests)
                self.assertEqual(probe.access(OWNER), '1.2.3')
                self.assertEqual(probe.scoped_board(DEVICE, SERIAL), (KEY, '2025-11-25'))
                probe.terminal(OWNER, KEY, SERIAL)
                self.assertFalse(station.stream_done.is_set())
                probe.credential_challenge({'Forwarded': 'for=192.0.2.5', 'X-Forwarded-Proto': 'http',
                                            'X-Forwarded-For': '192.0.2.5'})
                for _, headers, _ in station.requests:
                    self.assertEqual(headers.get('Host'), f'127.0.0.1:{port}')
                    self.assertEqual(headers.get('X-Forwarded-Proto'), 'https')
                    self.assertEqual(headers.get('X-Forwarded-For'), '127.0.0.1')
                    self.assertIsNone(headers.get('Forwarded'))
                count = len(station.requests)
                with probe.request('/api/access', extra_headers={'Host': 'other.example.test'}) as response:
                    self.assertEqual(response.status, 421)
                self.assertEqual(len(station.requests), count)

            for ca, name in ((self.trust, NODE), (node[0], 'wrong.example.test')):
                with self.subTest(name=name), proxy(self.base, port, station.server_port, self.entry, ca, name):
                    with probe.request('/api/access') as response:
                        self.assertEqual(response.status, 502)
                    self.assertEqual(len(station.requests), count)

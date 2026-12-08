"""Reverse proxy acceptance using two real TLS connections and synthetic devices."""
from contextlib import ExitStack, closing, contextmanager
import http.client
from http.server import BaseHTTPRequestHandler
import json
import os
from pathlib import Path
import shutil
import socket
import ssl
import subprocess
import sys
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
from unittest import mock

from decklab_core.agent_grants import AgentGrantStore
from decklab_core.control_server import ControlHandler
from decklab_core.httpd import BoundedThreadingTCPServer, WebTCPServer
from decklab_core.web_tls import https_listener, local_certificate
from decklab_core.websocket_io import WSConnection, _protocol_modules
from tools.check_station_https import CheckError, StationProbe


ROOT = Path(__file__).resolve().parents[1]
TEMPLATE = ROOT / 'packaging/nginx/station-https.conf.example'
NGINX = shutil.which('nginx')
OWNER = 'fixture-owner'
SERIAL = 'EXAMPLE-001'
KEY = 'fixture-board'
SUBPROTOCOL = 'decklab-desktop-v1'


class Fixtures(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        if self.path.startswith('/api/session-events?'):
            self.send_response(200)
            self.send_header('Content-Type', 'text/event-stream')
            self.end_headers()
            self.wfile.write(b'data: {"key":"fixture-board","sid":"serial","off":42}\n\n')
            self.wfile.flush()
            self.server.stream_done.wait(15)
        elif self.path.startswith('/api/desktop/stream?'):
            ws = WSConnection.accept(self, origins={self.headers['X-DeckLab-Desktop-Origin']},
                                     subprotocol=SUBPROTOCOL)
            try:
                ws.send('fixture-display')
                ws.send(ws.recv(timeout=4))
            finally:
                ws.close()
        else:
            self.send_error(404)

    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        if request['method'] == 'notifications/initialized':
            self.send_response(202)
            self.send_header('Content-Length', '0')
            self.end_headers()
            return
        if request['method'] == 'initialize':
            result = {'protocolVersion': '2025-11-25', 'capabilities': {}}
        else:
            result = {'structuredContent': {'devices': [{'key': KEY, 'serial': SERIAL, 'alive': True}]}}
        body = json.dumps({'jsonrpc': '2.0', 'id': request['id'], 'result': result}).encode()
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)


class QuietControl(ControlHandler):
    def log_message(self, *_):
        pass


@contextmanager
def listening(handler, certificate=None):
    with BoundedThreadingTCPServer(('127.0.0.1', 0), handler) as server:
        if certificate:
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            context.load_cert_chain(certificate)
            server.socket = context.wrap_socket(server.socket, server_side=True)
            server.https_port = server.server_address[1]
        worker = threading.Thread(target=server.serve_forever, daemon=True)
        worker.start()
        try:
            yield server
        finally:
            server.shutdown()
            worker.join(3)


@contextmanager
def proxy(base, port, station_port, entry_cert, upstream_ca, upstream_name='station-node.example.test'):
    config = base / 'nginx.conf'
    content = TEMPLATE.read_text().replace('listen 443 ', f'listen 127.0.0.1:{port} ')
    content = content.replace('station.example.test', 'localhost')
    content = content.replace('192.0.2.21:8443', f'127.0.0.1:{station_port}')
    content = content.replace('station-node.example.test', upstream_name)
    content = content.replace('/etc/nginx/tls/station-chain.pem', str(entry_cert))
    content = content.replace('/etc/nginx/tls/station-key.pem', str(entry_cert))
    content = content.replace('/etc/nginx/tls/station-upstream-ca.pem', str(upstream_ca))
    config.write_text('pid nginx.pid; daemon off; master_process off; error_log stderr;\n'
                      'events {}\nhttp { access_log off;\n' + content + '\n}\n')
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


class StationUpstreamTests(unittest.TestCase):
    def test_external_relay_accepts_broker_denial_and_follows_read_only_mcp_catalog(self):
        requests = []

        class Relay(Fixtures):
            first_tools = ['list_devices', 'read_terminal', 'list_logs']

            def reply(self, status, payload=None, headers=None):
                body = payload if isinstance(payload, bytes) else json.dumps(payload).encode('utf-8')
                self.send_response(status)
                self.send_header('Content-Type', 'text/plain' if isinstance(payload, bytes) else 'application/json')
                self.send_header('Content-Length', str(len(body)))
                for name, value in (headers or {}).items():
                    self.send_header(name, value)
                self.end_headers()
                self.wfile.write(body)

            def do_GET(self):
                if self.path != '/api/access':
                    return super().do_GET()
                if self.headers.get('Authorization') != 'Bearer ' + OWNER:
                    return self.reply(401, {'code': 'unauthorized'}, {'WWW-Authenticate': 'Basic realm="decklab"'})
                self.reply(200, {'public_origin': origin, 'share_host_allowed': True, 'open_access': False,
                                 'mcp_enabled': True, 'mcp_url': '/mcp', 'version': '1.2.3'})

            def do_POST(self):
                request = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
                requests.append((self.path, request))
                if self.path == '/api/update-install':
                    return self.reply(403, b'403: Forbidden')
                if self.headers.get('Authorization') != 'Bearer fixture-read':
                    return self.reply(401, {'code': 'unauthorized'})
                params = request.get('params', {})
                if request['method'] == 'notifications/initialized':
                    return self.reply(202, b'')
                if request['method'] == 'initialize':
                    result = {'protocolVersion': '2025-11-25'}
                elif request['method'] == 'tools/list':
                    if 'cursor' in params:
                        result = {'tools': [{'name': name} for name in ('read_boot', 'read_archive_log')]}
                    else:
                        result = {'tools': [{'name': name} for name in self.first_tools], 'nextCursor': 'last-page'}
                elif params.get('name') == 'send_input':
                    return self.reply(403, b'403: Forbidden')
                else:
                    result = {'structuredContent': {'devices': [{'key': KEY, 'serial': SERIAL, 'alive': True}]}}
                self.reply(200, {'jsonrpc': '2.0', 'id': request['id'], 'result': result})

        with tempfile.TemporaryDirectory() as directory:
            base = Path(directory)
            cert, ca = local_certificate(base / 'entry', ['localhost'])
            trust = base / 'ca.pem'
            trust.write_text(ssl.DER_cert_to_PEM_cert(ca))
            owner_file, device_file = base / 'owner.txt', base / 'device.txt'
            owner_file.write_text(OWNER)
            device_file.write_text('fixture-read')
            with listening(Relay, cert) as endpoint:
                endpoint.stream_done = threading.Event()
                endpoint.stream_done.set()
                origin = f'https://localhost:{endpoint.server_address[1]}'
                preflight = subprocess.run([sys.executable, str(ROOT / 'tools/check_station_https.py'), origin,
                    '--ca-file', str(trust), '--check-origin'], check=True, capture_output=True, text=True, timeout=8)
                self.assertTrue(json.loads(preflight.stdout)['station_authentication_required'])
                self.assertEqual(requests, [])
                result = subprocess.run([sys.executable, str(ROOT / 'tools/check_station_https.py'), origin,
                    '--ca-file', str(trust), '--owner-token-file', str(owner_file), '--device-token-file',
                    str(device_file), '--serial', SERIAL, '--read-only-relay'], check=True, capture_output=True,
                    text=True, timeout=8)
                receipt = json.loads(result.stdout)
                self.assertTrue(receipt['relay_mcp_read_only'] and receipt['relay_mcp_input_denied'])
                self.assertTrue(receipt['remote_install_denied'] and receipt['terminal_event'])
                self.assertIn(('/api/update-install', {}), requests)
                self.assertTrue(any(req.get('params') == {'cursor': 'last-page'} for _, req in requests))
                self.assertEqual([req['params']['arguments'] for _, req in requests
                                  if req.get('params', {}).get('name') == 'send_input'], [{}])
                probe = StationProbe(origin, trust)
                with self.assertRaises(ValueError):
                    probe.access(OWNER)
                with mock.patch.object(Relay, 'first_tools', ['list_devices', 'send_input']), \
                        self.assertRaisesRegex(CheckError, 'outside the read-only catalog'):
                    probe.scoped_board('fixture-read', SERIAL, read_only_relay=True)

    def test_external_fleet_origin_receives_no_owner_credential(self):
        requests = []

        class Fleet(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_GET(self):
                requests.append((self.path, self.headers.get('Authorization'),
                                 self.headers.get('X-Forwarded-Proto')))
                if self.path == '/healthz':
                    self.send_response(200)
                    self.send_header('Content-Type', 'application/json')
                    self.end_headers()
                    self.wfile.write(b'{"service":"decklab-fleet","api_version":1}')
                    return
                self.send_response(401)
                self.send_header('WWW-Authenticate', 'Bearer realm="DeckLab Fleet"')
                self.end_headers()
                self.wfile.write(b'{"error":"bearer-required"}')

        with tempfile.TemporaryDirectory() as directory:
            base = Path(directory)
            cert, ca = local_certificate(base / 'entry', ['localhost'])
            trust = base / 'ca.pem'
            trust.write_text(ssl.DER_cert_to_PEM_cert(ca))
            with listening(Fleet, cert) as endpoint:
                origin = f'https://localhost:{endpoint.server_address[1]}'
                with self.assertRaisesRegex(CheckError, 'scheduling center'):
                    StationProbe(origin, trust).access(OWNER)
                preflight = subprocess.run([sys.executable, str(ROOT / 'tools/check_station_https.py'), origin,
                    '--ca-file', str(trust), '--check-origin'], capture_output=True, text=True, timeout=8)
                self.assertEqual(preflight.returncode, 1)
                self.assertIn('scheduling center', preflight.stderr)
            self.assertEqual(requests, [('/api/access', None, None), ('/healthz', None, None)] * 2)

    def test_uses_gateway_certificate_name_and_public_host_without_credentials(self):
        requests = []

        class Control(QuietControl):
            auth_token = OWNER
            trust_loopback = True

            def _require_auth(self):
                requests.append((self.headers.get('Host'), self.headers.get('X-Forwarded-Proto'),
                                 self.headers.get('Authorization')))
                return super()._require_auth()

        name = 'station-node.example.test'
        origin = 'https://station.example.test:9443'
        with tempfile.TemporaryDirectory() as folder:
            base = Path(folder)
            station_cert, station_ca = local_certificate(base / 'station', [name])
            _, other_ca = local_certificate(base / 'other', [name])
            trusted, untrusted = base / 'trusted.pem', base / 'untrusted.pem'
            trusted.write_text(ssl.DER_cert_to_PEM_cert(station_ca))
            untrusted.write_text(ssl.DER_cert_to_PEM_cert(other_ca))
            with listening(Control, station_cert) as server:
                address, port = server.server_address
                result = subprocess.run([sys.executable, str(ROOT / 'tools/check_station_https.py'), origin,
                    '--upstream-ip', address, '--upstream-port', str(port), '--upstream-name', name,
                    '--ca-file', str(trusted)], check=True, capture_output=True, text=True, timeout=8)
                receipt = json.loads(result.stdout)
                self.assertEqual(requests, [('station.example.test:9443', 'https', None)])
                self.assertEqual(receipt['upstream_http_status'], 401)
                self.assertRegex(receipt['leaf_sha256'], r'^[a-f0-9]{64}$')
                for ca, tls_name in ((untrusted, name), (trusted, 'other.example.test')):
                    with self.subTest(ca=ca, tls_name=tls_name), self.assertRaises(ssl.SSLCertVerificationError):
                        StationProbe(origin, ca, upstream=server.server_address,
                                     upstream_name=tls_name).upstream_access()
                with mock.patch.object(Control, 'auth_token', ''), self.assertRaisesRegex(CheckError, 'HTTP 200'):
                    StationProbe(origin, trusted, upstream=server.server_address,
                                 upstream_name=name).upstream_access()


class DedicatedListenerTests(unittest.TestCase):
    def test_private_http_and_authenticated_https_share_grants(self):
        with tempfile.TemporaryDirectory() as folder, ExitStack() as stack:
            fixtures = stack.enter_context(listening(Fixtures))
            grants = AgentGrantStore(str(Path(folder) / 'grants.sqlite3'))
            stack.callback(grants.close)
            token, grant = grants.issue('device', SERIAL)

            class Control(QuietControl):
                auth_token, grant_store = OWNER, grants

            station = stack.enter_context(WebTCPServer(('127.0.0.1', 0), Control))
            station.open_update_installer = mock.Mock()
            station.mcp_host = SimpleNamespace(target=fixtures.server_address,
                snapshot=lambda: {'mcp_enabled': True, 'mcp_url': '/mcp'})
            with socket.socket() as reservation:
                reservation.bind(('127.0.0.2', 0))
                port = reservation.getsockname()[1]
            origin = f'https://127.0.0.2:{port}'
            stack.enter_context(mock.patch.dict(os.environ, DECKLAB_HTTPS_BIND='127.0.0.2', DECKLAB_HTTPS_PORT=str(port),
                DECKLAB_HTTPS_CERT='', DECKLAB_HTTPS_KEY='', DECKLAB_TRUST_LOOPBACK='1'))
            stack.enter_context(https_listener(station, folder))
            worker = threading.Thread(target=station.serve_forever)
            worker.start()
            stack.callback(worker.join)
            stack.callback(station.shutdown)
            local_port = station.server_address[1]

            def local_access(headers=None):
                connection = http.client.HTTPConnection('127.0.0.1', local_port, timeout=3)
                try:
                    connection.request('GET', '/api/access', headers=headers or {})
                    response = connection.getresponse()
                    return response.status, json.load(response)
                finally:
                    connection.close()

            self.assertEqual(local_access()[0], 401)
            self.assertEqual(local_access({'Authorization': 'Bearer ' + OWNER})[0], 200)
            self.assertEqual(local_access({'Forwarded': 'proto=https'})[0], 401)
            ca = Path(folder) / 'public-ca.pem'
            ca.write_text(ssl.DER_cert_to_PEM_cert(station.https_ca))
            probe = StationProbe(origin, ca)
            with self.assertRaises(ssl.SSLCertVerificationError):
                with StationProbe(origin).request('/api/access'):
                    pass
            for headers in ({}, {'X-Forwarded-For': '127.0.0.1', 'X-Forwarded-Proto': 'https'}):
                with probe.request('/api/access', extra_headers=headers) as response:
                    self.assertEqual(response.status, 401)
            with probe.request('/api/access', OWNER) as response:
                access = json.load(response)
                self.assertFalse(access['loopback_open'])
                self.assertFalse(access['open_access'])
                self.assertEqual(access['local_origin'], f'http://127.0.0.1:{local_port}')
            for headers in ({'Host': 'unassigned.example.test'}, {'Origin': 'https://unassigned.example.test'}):
                with probe.request('/api/access', OWNER, extra_headers=headers) as response:
                    self.assertEqual(response.status, 403)
            with probe.request('/api/update-install', OWNER, {}, {'Host': f'localhost:{port}',
                    'Origin': f'https://localhost:{port}'}) as response:
                self.assertEqual(response.status, 403)
            station.open_update_installer.assert_not_called()
            external = 'https://station.example.test'
            with mock.patch('decklab_core.control_server.PUBLIC_ORIGIN', external):
                with probe.request('/api/access', OWNER, extra_headers={'Host': 'station.example.test', 'Origin': external}) as response:
                    access = json.load(response)
                    self.assertEqual(access['public_origin'], external)
                    self.assertTrue(access['share_host_allowed'])
            self.assertEqual(probe.scoped_board(token, SERIAL), (KEY, '2025-11-25'))
            self.assertEqual(local_access({'Authorization': 'Bearer ' + token})[0], 200)
            grants.revoke(grant['id'])
            self.assertEqual(local_access({'Authorization': 'Bearer ' + token})[0], 401)
            with probe.request('/mcp', token, {'jsonrpc':'2.0', 'id':1, 'method':'tools/list'}) as response:
                self.assertEqual(response.status, 401)

    def test_dedicated_listener_requires_loopback_http_and_an_owner(self):
        for web_bind, owner in (('127.0.0.1', ''), ('0.0.0.0', OWNER)):
            with self.subTest(web_bind=web_bind), tempfile.TemporaryDirectory() as folder:
                class Control(QuietControl):
                    auth_token = owner

                # Only create a real private HTTP socket in this test.
                with WebTCPServer(('127.0.0.1', 0), Control) as station:
                    station.server_address = (web_bind, station.server_address[1])
                    with mock.patch.dict(os.environ, DECKLAB_HTTPS_BIND='127.0.0.2', DECKLAB_HTTPS_PORT='8444'), \
                            mock.patch('decklab_core.web_tls.WebTLSListener') as tls:
                        with https_listener(station, folder):
                            self.assertEqual(station.https_status['state'], 'failed')
                            self.assertEqual(station.https_status['phase'], 'configuration')
                        tls.assert_not_called()
                        self.assertIs(station.RequestHandlerClass, Control)


@unittest.skipUnless(NGINX, 'Nginx is required for the reverse proxy integration test')
class StationProxyTests(unittest.TestCase):
    def test_two_hop_tls_terminal_mcp_websocket_and_install_boundary(self):
        with tempfile.TemporaryDirectory(prefix='decklab-https-') as name, ExitStack() as stack:
            base = Path(name)
            entry_cert, entry_ca = local_certificate(base / 'entry', ['localhost'])
            station_cert, station_ca = local_certificate(base / 'station', ['127.0.0.1', 'station-node.example.test'])
            client_ca, upstream_ca = base / 'client-ca.pem', base / 'upstream-ca.pem'
            client_ca.write_text(ssl.DER_cert_to_PEM_cert(entry_ca))
            upstream_ca.write_text(ssl.DER_cert_to_PEM_cert(station_ca))
            fixtures = stack.enter_context(listening(Fixtures))
            fixtures.stream_done = threading.Event()
            stack.callback(fixtures.stream_done.set)
            grants = AgentGrantStore(':memory:')
            stack.callback(grants.close)
            device_token, _ = grants.issue('device', SERIAL)

            class Control(QuietControl):
                auth_token, agent_tokens, grant_store = OWNER, {}, grants
                collector_socket = fixtures.server_address
                trust_loopback = True

            station = stack.enter_context(listening(Control, station_cert))
            station_port = station.server_address[1]
            station.open_update_installer = mock.Mock()
            station.mcp_host = SimpleNamespace(target=fixtures.server_address,
                snapshot=lambda: {'mcp_enabled': True, 'mcp_url': '/mcp'})
            with socket.socket() as reservation:
                reservation.bind(('127.0.0.1', 0))
                port = reservation.getsockname()[1]
            origin = f'https://localhost:{port}'
            stack.enter_context(mock.patch('decklab_core.control_server.PUBLIC_ORIGIN', origin))
            with proxy(base, port, station_port, entry_cert, upstream_ca):
                with self.assertRaises(ssl.SSLCertVerificationError):
                    StationProbe(origin).access(OWNER)
                probe = StationProbe(origin, client_ca)
                self.assertTrue(probe.access(OWNER))
                self.assertEqual(probe.scoped_board(device_token, SERIAL), (KEY, '2025-11-25'))
                probe.terminal(OWNER, KEY, SERIAL)
                self.assertFalse(fixtures.stream_done.is_set())
                self.check_websocket(probe, port)
                with probe.request('/api/share-link', OWNER, {}) as response:
                    self.assertEqual(response.status, 200)
                    share_path = json.load(response)['path']
                with probe.request(share_path) as response:
                    self.assertEqual(response.status, 303)
                    self.assertEqual(response.getheader('Location'), '/')
                    cookie = response.getheader('Set-Cookie')
                    self.assertTrue(cookie.startswith('decklab_tls_share='))
                    self.assertIn('; Secure', cookie)
                with probe.request('/api/access', extra_headers={'Cookie': cookie.split(';', 1)[0]}) as response:
                    self.assertEqual(response.status, 200)
                with probe.request('/mcp', OWNER, {'jsonrpc': '2.0', 'method': 'initialize', 'id': 1}) as response:
                    self.assertEqual(response.status, 200, 'owner MCP requires TLS at the station')
                with probe.request('/api/access', OWNER, extra_headers={'Host': 'other.example.test'}) as response:
                    self.assertEqual(response.status, 421)

            direct = StationProbe(f'https://127.0.0.1:{station_port}', upstream_ca)
            with direct.request('/api/update-install', OWNER, {}) as response:
                self.assertEqual(response.status, 400, 'direct loopback owner must reach version validation')
            station.open_update_installer.assert_not_called()

            for ca, hostname in ((client_ca, 'station-node.example.test'), (upstream_ca, 'wrong.example.test')):
                with self.subTest(ca=ca.name, upstream_name=hostname), proxy(
                        base, port, station_port, entry_cert, ca, hostname):
                    with probe.request('/api/access', OWNER) as response:
                        self.assertEqual(response.status, 502, 'gateway must reject an untrusted or wrong-name upstream')

    def check_websocket(self, probe, port):
        module, events = _protocol_modules()
        peer = module.WSConnection(module.ConnectionType.CLIENT)
        request = events.Request(host=f'localhost:{port}', subprotocols=[SUBPROTOCOL],
            target=f'/api/desktop/stream?key={KEY}&serial={SERIAL}&sid=fixture&client_id=observer',
            extra_headers=[(b'authorization', f'Bearer {OWNER}'.encode()), (b'origin', probe.origin.encode())])
        with socket.create_connection(('127.0.0.1', port), 4) as stream, \
                probe.context.wrap_socket(stream, server_hostname='localhost') as secured:
            def next_event(kind):
                event = next((event for event in peer.events() if isinstance(event, kind)), None)
                while event is None:
                    data = secured.recv(4096)
                    self.assertTrue(data, f'expected {kind.__name__} before websocket close')
                    peer.receive_data(data)
                    event = next((event for event in peer.events() if isinstance(event, kind)), None)
                return event

            secured.sendall(peer.send(request))
            self.assertEqual(next_event(events.AcceptConnection).subprotocol, SUBPROTOCOL)
            self.assertEqual(next_event(events.TextMessage).data, 'fixture-display')
            secured.sendall(peer.send(events.TextMessage(data='fixture-input')))
            self.assertEqual(next_event(events.TextMessage).data, 'fixture-input')
            secured.sendall(peer.send(events.CloseConnection(code=1000)))

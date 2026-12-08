import http.client
import json
import os
from pathlib import Path
import socket
import ssl
import tempfile
import threading
import time
import unittest
from unittest.mock import patch

from decklab_core.fleet_node import FleetNode, center_post
from decklab_core.fleet_node_execution import FleetError
from decklab_core.managed_web_certificate import ManagedWebCertificate
from decklab_core.control_server import public_mcp_host_allowed
from decklab_core.httpd import WebTCPServer
from decklab_core.web_tls import https_listener, local_certificate
from decklab_fleet.certificates import StationIssuer, san_name
from decklab_fleet.http import FleetHTTP
from decklab_fleet.store import FleetError as CenterError, FleetStore


class FleetCertificatesTests(unittest.TestCase):
    def setUp(self):
        from cryptography import x509
        from cryptography.hazmat.primitives import serialization

        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.base = Path(folder.name)
        self.now = time.time()
        self.store = FleetStore(self.base / 'center.db', clock=lambda: self.now)
        self.token = 'c' * 40
        self.node_id = self.store.enroll(self.store.invite('team', 'personal'),
                                         {'name': 'first station', 'token': self.token})['node_id']
        self.names = ['192.0.2.15', '198.51.100.15']
        self.store.assign_certificate_names(self.node_id, self.names)
        center_cert, _ = local_certificate(self.base / 'ca', {'127.0.0.1'})
        key_file = center_cert.with_name('issuer.pem')
        cert = x509.load_pem_x509_certificate(key_file.read_bytes())
        chain_file = self.base / 'root.pem'
        chain_file.write_bytes(cert.public_bytes(serialization.Encoding.PEM))
        self.issuer = StationIssuer(chain_file, key_file, ['192.0.2.0/24', '198.51.100.0/24'], [])
        self.server = FleetHTTP(('127.0.0.1', 0), self.store, secure=True, station_issuer=self.issuer)
        self.origin = f'https://127.0.0.1:{self.server.server_address[1]}'
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(center_cert)
        self.server.socket = context.wrap_socket(self.server.socket, server_side=True)
        worker = threading.Thread(target=self.server.serve_forever)
        worker.start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(worker.join)
        self.addCleanup(self.server.shutdown)
        self.node = FleetNode(self.base / 'station', None, transport=self.request)
        self.addCleanup(self.node.close)
        self.node._save({**self.node._config(), 'enrolled': True, 'center_url': self.origin,
                         'node_id': self.node_id, 'token': self.token})
        self.updates = []
        self.managed = ManagedWebCertificate(self.base / 'station', self.node, 8443, deployment_only=False,
                                             update=lambda cert, status: self.updates.append((cert, status)))

    def request(self, origin, route, token, payload):
        return center_post(origin, route, token, payload, defaults=(self.origin, self.issuer.trust))

    def test_issue_renew_and_stop_after_revocation(self):
        self.managed.refresh()
        original, status = self.updates[-1]
        self.assertEqual(status, 'active')
        self.assertEqual(original['origins'], ('https://192.0.2.15:8443', 'https://198.51.100.15:8443'))
        self.assertIsNotNone(self.managed._install_from_disk(self.managed.identity()))

        # Verify the installed server key and IP SAN using a real OpenSSL handshake.
        ready = []
        with socket.create_server(('127.0.0.1', 0)) as listener:
            listener.settimeout(3)

            def receive_tls():
                with listener.accept()[0] as raw, original['context'].wrap_socket(raw, server_side=True) as peer:
                    ready.append(peer.recv(1))

            worker = threading.Thread(target=receive_tls)
            worker.start()
            try:
                trust = ssl.create_default_context(cadata=self.issuer.trust)
                with socket.create_connection(listener.getsockname(), timeout=3) as raw:
                    with trust.wrap_socket(raw, server_hostname=self.names[0]) as peer:
                        self.assertEqual(peer.getpeercert()['subjectAltName'],
                                         tuple(('IP Address', name) for name in self.names))
                        peer.sendall(b'X')
            finally:
                worker.join(4)
        self.assertEqual(ready, [b'X'])

        # Simulate a certificate approaching expiry while both services stay live.
        header, pem = self.managed.path.read_bytes().split(b'\n', 1)
        recorded = json.loads(header)
        recorded['expires'] = int(self.now) + 1800
        self.managed.path.write_bytes(json.dumps(recorded).encode('ascii') + b'\n' + pem)
        self.now += 120
        with patch.object(self.node, 'request_certificate', side_effect=OSError):
            self.managed.refresh()
        self.assertEqual(self.updates[-1], (original, 'retrying'))
        self.managed.refresh()
        renewed, status = self.updates[-1]
        self.assertEqual(status, 'active')
        self.assertGreater(renewed['expires'], original['expires'])
        self.assertIsNot(renewed['context'], original['context'])
        self.store.revoke_node(self.node_id)
        self.managed.refresh()
        self.assertEqual(self.updates[-1], (None, 'registration-refused'))

    def test_reject_requests_for_another_address_or_project_token(self):
        from cryptography import x509
        from cryptography.hazmat.primitives import hashes, serialization
        from cryptography.hazmat.primitives.asymmetric import ec

        route = '/api/fleet/station-certificate'
        with self.assertRaises(FleetError) as rejected:
            self.request(self.origin, route, self.store.project_token('team'), {})
        self.assertEqual(rejected.exception.status, 401)
        second = self.store.enroll(self.store.invite('team', 'personal'),
                                   {'name': 'second station', 'token': 'd' * 40})['node_id']
        with self.assertRaisesRegex(CenterError, 'already-assigned'):
            self.store.assign_certificate_names(second, self.names)
        key = ec.generate_private_key(ec.SECP256R1())
        csr = (x509.CertificateSigningRequestBuilder().subject_name(x509.Name([]))
               .add_extension(x509.SubjectAlternativeName([san_name('192.0.2.99')]), critical=True)
               .sign(key, hashes.SHA256()).public_bytes(serialization.Encoding.PEM).decode('ascii'))
        with self.assertRaises(FleetError) as rejected:
            self.request(self.origin, route, self.token, {'csr': csr})
        self.assertEqual(rejected.exception.status, 400)
        self.store.assign_certificate_names(self.node_id, ['203.0.113.15'])
        with self.assertRaises(FleetError) as rejected:
            self.request(self.origin, route, self.token, {})
        self.assertEqual(rejected.exception.status, 403)

    def test_center_does_not_issue_over_plain_http(self):
        with FleetHTTP(('127.0.0.1', 0), self.store, station_issuer=self.issuer) as server:
            request = http.client.HTTPConnection(*server.server_address, timeout=3)
            worker = threading.Thread(target=server.handle_request)
            worker.start()
            try:
                request.request('POST', '/api/fleet/station-certificate', '{}', {
                    'Content-Type': 'application/json', 'Authorization': 'Bearer ' + self.token})
                self.assertEqual(request.getresponse().status, 403)
            finally:
                request.close()
                worker.join()

    def test_native_listener_activates_signed_addresses(self):
        from http.server import SimpleHTTPRequestHandler

        with socket.create_server(('127.0.0.1', 0)) as available:
            port = available.getsockname()[1]
        with WebTCPServer(('127.0.0.1', 0), SimpleHTTPRequestHandler) as web:
            web.fleet_node = self.node
            with patch.dict(os.environ, DECKLAB_HTTPS_PORT=str(port), DECKLAB_HTTPS_CERT_MODE='center-issued',
                            DECKLAB_HTTPS_BIND=''):
                with https_listener(web, self.base / 'web'):
                    deadline = time.monotonic() + 3
                    while web.https_status.get('certificate') != 'center-issued' and time.monotonic() < deadline:
                        time.sleep(.02)
                    self.assertEqual(web.https_status['certificate'], 'center-issued')
                    self.assertTrue(public_mcp_host_allowed(web, f'{self.names[0]}:{port}'))
                    trust = ssl.create_default_context(cadata=web.https_ca)
                    with socket.create_connection(('127.0.0.1', port), timeout=2) as raw:
                        with trust.wrap_socket(raw, server_hostname=self.names[0]) as secured:
                            self.assertIn(('IP Address', self.names[0]), secured.getpeercert()['subjectAltName'])

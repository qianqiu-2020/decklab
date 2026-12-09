from contextlib import closing
from datetime import datetime, timedelta, timezone
import http.client
from ipaddress import ip_network
import json
import os
from pathlib import Path
import socket
import ssl
import subprocess
import tempfile
import threading
import time
import unittest
from unittest.mock import Mock, patch

from decklab_core.fleet_node import FleetNode, center_post
from decklab_core.fleet_node_execution import FleetError
from decklab_core.managed_web_certificate import ManagedWebCertificate
from decklab_core.control_server import public_mcp_host_allowed
from decklab_core.httpd import WebTCPServer
from decklab_core.web_tls import https_listener, local_certificate
from decklab_fleet.certificates import StationIssuer, san_name
from decklab_fleet.http import FleetHTTP
from decklab_fleet.store import FleetError as CenterError, FleetStore


@unittest.skipUnless(os.environ.get('DECKLAB_TEST_GO_CENTER'), 'Go resource center not built')
class WorkstationBootstrapTests(unittest.TestCase):
    def test_provisioned_internal_station_registers_and_gets_a_certificate(self):
        from cryptography import x509
        from cryptography.hazmat.primitives import serialization

        with tempfile.TemporaryDirectory() as directory:
            base = Path(directory)
            center_cert, _ = local_certificate(base / 'ca', {'127.0.0.1'})
            authority = center_cert.with_name('issuer.pem').read_bytes()
            trust = x509.load_pem_x509_certificate(authority).public_bytes(serialization.Encoding.PEM)
            chain, signer = base / 'root.pem', base / 'signer.pem'
            chain.write_bytes(trust)
            signer.write_bytes(serialization.load_pem_private_key(authority, None).private_bytes(
                serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption()))
            center = [os.environ['DECKLAB_TEST_GO_CENTER'], '--db', str(base / 'center.db')]
            name = 'rack.example.test'
            profile = subprocess.check_output(center + ['invite', 'team', '--station-name', 'Rack station',
                                                         '--certificate-addresses', name])
            with socket.create_server(('127.0.0.1', 0)) as listener:
                port = listener.getsockname()[1]
            origin = f'https://127.0.0.1:{port}'
            station = base / 'station'
            station.mkdir()
            document = station / 'fleet-bootstrap.json'
            document.write_bytes(profile)
            document.chmod(0o600)
            with subprocess.Popen(center + ['serve', '--bind', '127.0.0.1', '--port', str(port), '--cert', str(center_cert),
                                            '--key', str(center_cert), '--public-origin', origin, '--station-ca-chain', str(chain),
                                            '--station-ca-key', str(signer), '--station-ca-dns-suffix', 'example.test']) as process:
                try:
                    context = ssl.create_default_context(cadata=trust.decode('ascii'))
                    deadline = time.monotonic() + 5
                    while True:
                        try:
                            with closing(http.client.HTTPSConnection('127.0.0.1', port, context=context, timeout=1)) as connection:
                                connection.request('GET', '/healthz')
                                self.assertEqual(connection.getresponse().status, 200)
                            break
                        except OSError:
                            if process.poll() is not None or time.monotonic() >= deadline:
                                raise
                            time.sleep(.05)
                    with patch('decklab_core.fleet_node.packaged_internal', return_value=True), \
                            patch('decklab_core.fleet_node.deployment_center', return_value=(origin, trust.decode('ascii'))):
                        node = FleetNode(station, None)
                    with patch.object(node, 'sync', return_value=False):  # There is no physical collector.
                        try:
                            node.start()
                            deadline = time.monotonic() + 5
                            while document.exists() and time.monotonic() < deadline:
                                time.sleep(.05)
                            self.assertTrue(node.snapshot()['enrolled'], node.snapshot()['error'])
                            self.assertFalse(document.exists())
                            status = Mock()
                            certificate = ManagedWebCertificate(station, node, 8443, deployment_only=True, update=status)
                            certificate.refresh()
                            self.assertEqual(status.call_args.args[1], 'active')
                            self.assertEqual(certificate.active['origins'], ('https://' + name + ':8443',))
                        finally:
                            node.close()
                finally:
                    process.terminate()
                    process.wait(timeout=5)


class StationCertificateCompatibilityTests(unittest.TestCase):
    def test_issues_with_station_system_cryptography(self):
        from cryptography import x509
        from cryptography.hazmat.primitives import hashes, serialization

        with tempfile.TemporaryDirectory() as directory:
            base = Path(directory)
            center, _ = local_certificate(base / 'ca', {'127.0.0.1'})
            issuer = center.with_name('issuer.pem').read_bytes()
            key = serialization.load_pem_private_key(issuer, None)
            root = x509.load_pem_x509_certificate(issuer)
            pem = serialization.Encoding.PEM
            now = datetime.now(timezone.utc).replace(microsecond=0)
            expires = now + timedelta(days=2)
            names = ['station.example.test', '192.0.2.15']

            def sign(identity, payload):
                if not payload:
                    return {'names': names}
                csr = x509.load_pem_x509_csr(payload['csr'].encode())
                certificate = (x509.CertificateBuilder().subject_name(csr.subject).issuer_name(root.subject)
                               .public_key(csr.public_key()).serial_number(x509.random_serial_number())
                               .not_valid_before(now - timedelta(minutes=1)).not_valid_after(expires)
                               .add_extension(csr.extensions[0].value, True)
                               .add_extension(x509.AuthorityKeyIdentifier.from_issuer_public_key(key.public_key()), False)
                               .sign(key, hashes.SHA256()))
                trust = root.public_bytes(pem)
                return dict(names=names, chain=(certificate.public_bytes(pem) + trust).decode(),
                            root=trust.decode(), expires=int(expires.timestamp()))

            fleet, update = Mock(), Mock()
            fleet.certificate_identity.return_value = ('center', 'station')
            fleet.request_certificate.side_effect = sign
            managed = ManagedWebCertificate(base, fleet, 8443, deployment_only=False, update=update)
            managed.refresh()
            self.assertEqual(update.call_args.args[1], 'active')
            self.assertEqual(managed.active['names'], names)
            self.assertEqual(managed.active['expires'], int(expires.timestamp()))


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

    def use_constrained_issuer(self):
        from cryptography import x509
        from cryptography.hazmat.primitives import hashes, serialization
        from cryptography.hazmat.primitives.asymmetric import ec
        from cryptography.x509.oid import NameOID

        now = datetime.fromtimestamp(self.now, timezone.utc)
        root_key, issuer_key = (ec.generate_private_key(ec.SECP256R1()) for _ in range(2))
        root_name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, 'Test root')])
        issuer_name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, 'Test station issuer')])

        def ca(subject, key, issuer, issuer_key, depth):
            return (x509.CertificateBuilder().subject_name(subject).issuer_name(issuer).public_key(key.public_key())
                    .serial_number(x509.random_serial_number()).not_valid_before(now - timedelta(days=1))
                    .not_valid_after(now + timedelta(days=30)).add_extension(x509.BasicConstraints(True, depth), True)
                    .add_extension(x509.KeyUsage(False, False, False, False, False, True, True, None, None), True)
                    .add_extension(x509.SubjectKeyIdentifier.from_public_key(key.public_key()), False)
                    .add_extension(x509.AuthorityKeyIdentifier.from_issuer_public_key(issuer_key.public_key()), False))

        constraints = x509.NameConstraints(
            [x509.DNSName('.stations.example.test'), x509.IPAddress(ip_network('192.0.2.0/25'))],
            [x509.DNSName('reserved.stations.example.test')],
        )
        root = ca(root_name, root_key, root_name, root_key, 1).sign(root_key, hashes.SHA256())
        intermediate = (ca(issuer_name, issuer_key, root_name, root_key, 0)
                        .add_extension(constraints, True).sign(root_key, hashes.SHA256()))
        pem = serialization.Encoding.PEM
        chain_file, key_file = self.base / 'station-chain.pem', self.base / 'station-issuer-key.pem'
        chain_file.write_bytes(intermediate.public_bytes(pem) + root.public_bytes(pem))
        key_file.write_bytes(issuer_key.private_bytes(
            pem, serialization.PrivateFormat.PKCS8, serialization.NoEncryption()))
        self.server.station_issuer = StationIssuer(chain_file, key_file, ['192.0.2.0/24'], ['example.test'])
        return root.public_bytes(pem).decode('ascii')

    def test_auto_issue_constrained_dns_and_ip_and_activate_https(self):
        root = self.use_constrained_issuer()
        names = ['pico.stations.example.test', 'pico.lab.stations.example.test', '192.0.2.15']
        self.store.assign_certificate_names(self.node_id, names)
        self.names = names
        self.assert_native_listener_serves_certificate(root, (
            ('DNS', names[0]), ('DNS', names[1]), ('IP Address', names[2]),
        ))

    def test_deny_outside_ca_constraints_even_when_assigned(self):
        self.use_constrained_issuer()
        trust = ssl.create_default_context(cadata=self.issuer.trust)
        with closing(http.client.HTTPSConnection(*self.server.server_address, context=trust, timeout=3)) as connection:
            for name in ('stations.example.test', 'pico.other.example.test', 'pico.notstations.example.test',
                         'reserved.stations.example.test', '192.0.2.200'):
                with self.subTest(name=name):
                    names = ['pico.stations.example.test', name]
                    self.store.assign_certificate_names(self.node_id, names)
                    connection.request('POST', '/api/fleet/station-certificate',
                                       json.dumps({'csr': self.make_csr(names)}),
                                       {'Content-Type': 'application/json', 'Authorization': 'Bearer ' + self.token})
                    response = connection.getresponse()
                    self.assertEqual(response.status, 403)
                    self.assertEqual(json.load(response)['error'], 'station-certificate-outside-issuer-constraints')

    def test_station_rejects_issued_certificate_outside_ca_constraints(self):
        self.use_constrained_issuer()
        self.store.assign_certificate_names(self.node_id, ['pico.stations.example.test', 'stations.example.test'])
        with patch.object(self.server.station_issuer, '_verify_chain', return_value=None):
            self.managed.refresh()
        self.assertEqual(self.updates[-1], (None, 'retrying'))
        self.assertFalse(self.managed.path.exists())

    def test_issue_renew_and_stop_after_revocation(self):
        root = self.use_constrained_issuer()
        self.names = ['pico.stations.example.test', '192.0.2.15']
        self.store.assign_certificate_names(self.node_id, self.names)
        self.managed.refresh()
        original, status = self.updates[-1]
        self.assertEqual(status, 'active')
        self.assertEqual(original['origins'], ('https://pico.stations.example.test:8443', 'https://192.0.2.15:8443'))
        self.assertIsNotNone(self.managed._install_from_disk(self.managed.identity()))

        # Verify the installed server key and both SAN types using a real TLS connection.
        ready = []
        with socket.create_server(('127.0.0.1', 0)) as listener:
            listener.settimeout(3)

            def receive_tls():
                with listener.accept()[0] as raw, original['context'].wrap_socket(raw, server_side=True) as peer:
                    ready.append(peer.recv(1))

            worker = threading.Thread(target=receive_tls)
            worker.start()
            try:
                trust = ssl.create_default_context(cadata=root)
                with socket.create_connection(listener.getsockname(), timeout=3) as raw:
                    with trust.wrap_socket(raw, server_hostname=self.names[0]) as peer:
                        self.assertEqual(peer.getpeercert()['subjectAltName'],
                                         (('DNS', self.names[0]), ('IP Address', self.names[1])))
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

    @staticmethod
    def make_csr(names):
        from cryptography import x509
        from cryptography.hazmat.primitives import hashes, serialization
        from cryptography.hazmat.primitives.asymmetric import ec

        key = ec.generate_private_key(ec.SECP256R1())
        return (x509.CertificateSigningRequestBuilder().subject_name(x509.Name([]))
                .add_extension(x509.SubjectAlternativeName([san_name(name) for name in names]), critical=True)
                .sign(key, hashes.SHA256()).public_bytes(serialization.Encoding.PEM).decode('ascii'))

    def test_reject_requests_for_another_address_or_project_token(self):
        route = '/api/fleet/station-certificate'
        with self.assertRaises(FleetError) as rejected:
            self.request(self.origin, route, self.store.project_token('team'), {})
        self.assertEqual(rejected.exception.status, 401)
        second = self.store.enroll(self.store.invite('team', 'personal'),
                                   {'name': 'second station', 'token': 'd' * 40})['node_id']
        with self.assertRaisesRegex(CenterError, 'already-assigned'):
            self.store.assign_certificate_names(second, self.names)
        with self.assertRaises(FleetError) as rejected:
            self.request(self.origin, route, self.token, {'csr': self.make_csr(['192.0.2.99'])})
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
        self.assert_native_listener_serves_certificate(self.issuer.trust, tuple(('IP Address', n) for n in self.names))

    def assert_native_listener_serves_certificate(self, root, expected_sans):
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
                    trust = ssl.create_default_context(cadata=root)
                    for name in self.names:
                        with socket.create_connection(('127.0.0.1', port), timeout=2) as raw:
                            with trust.wrap_socket(raw, server_hostname=name) as secured:
                                self.assertEqual(expected_sans, secured.getpeercert()['subjectAltName'])

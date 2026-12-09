from contextlib import ExitStack, closing
from datetime import datetime, timedelta, timezone
import http.client
from ipaddress import ip_address, ip_network
import json
import os
from pathlib import Path
import shutil
import socket
import sqlite3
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
from tools.test_fleet_station import build_center_fixture, center, center_command, local_port


def sign_fixture_leaf(csr_text, issuer, key, expires):
    from cryptography import x509
    from cryptography.hazmat.primitives import hashes, serialization

    csr = x509.load_pem_x509_csr(csr_text.encode())
    leaf = (x509.CertificateBuilder().subject_name(csr.subject).issuer_name(issuer.subject)
            .public_key(csr.public_key()).serial_number(x509.random_serial_number())
            .not_valid_before(datetime.now(timezone.utc) - timedelta(minutes=1)).not_valid_after(expires)
            .add_extension(csr.extensions.get_extension_for_class(x509.SubjectAlternativeName).value, True)
            .add_extension(x509.AuthorityKeyIdentifier.from_issuer_public_key(key.public_key()), False)
            .sign(key, hashes.SHA256()))
    return leaf.public_bytes(serialization.Encoding.PEM)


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
        from cryptography.hazmat.primitives import serialization

        with tempfile.TemporaryDirectory() as directory:
            base = Path(directory)
            center, _ = local_certificate(base / 'ca', {'127.0.0.1'})
            issuer = center.with_name('issuer.pem').read_bytes()
            key = serialization.load_pem_private_key(issuer, None)
            root = x509.load_pem_x509_certificate(issuer)
            pem = serialization.Encoding.PEM
            expires = datetime.now(timezone.utc).replace(microsecond=0) + timedelta(days=2)
            names = ['station.example.test', '192.0.2.15']

            def sign(identity, payload):
                if not payload:
                    return {'names': names}
                leaf = sign_fixture_leaf(payload['csr'], root, key, expires)
                trust = root.public_bytes(pem)
                return dict(names=names, chain=(leaf + trust).decode(),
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
    @classmethod
    def setUpClass(cls):
        binary = os.environ.get('DECKLAB_TEST_GO_CENTER')
        if not binary and shutil.which('go'):
            folder = tempfile.TemporaryDirectory()
            cls.addClassCleanup(folder.cleanup)
            binary = build_center_fixture(folder.name)
        if not binary:
            raise unittest.SkipTest('Go resource center not built')
        cls.binary = binary

    def setUp(self):
        from cryptography import x509
        from cryptography.hazmat.primitives import serialization

        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.base = Path(folder.name)
        self.database = self.base / 'center.db'
        self.now = time.time()
        self.token = 'c' * 40
        tls_cert, _ = local_certificate(self.base / 'ca', {'127.0.0.1'})
        authority = tls_cert.with_name('issuer.pem').read_bytes()
        self.trust = x509.load_pem_x509_certificate(authority).public_bytes(serialization.Encoding.PEM).decode('ascii')
        self.chain, self.key, self.root = self.constrained_issuer()
        self.issuer_args = ('--station-ca-chain', self.chain, '--station-ca-key', self.key,
                            '--station-ca-ip-range', '192.0.2.0/24', '--station-ca-dns-suffix', 'example.test')
        port = local_port()
        self.origin = f'https://127.0.0.1:{port}'
        runtime = ExitStack()
        self.addCleanup(runtime.close)
        runtime.enter_context(center(self.database, port, binary=self.binary,
                                     tls=ssl.create_default_context(cadata=self.trust), args=('--cert', tls_cert, '--key', tls_cert, '--public-origin', self.origin,
                                       *self.issuer_args)))
        self.node_id = self.enroll('first station', self.token)
        self.names = ['pico.stations.example.test', '192.0.2.15']
        self.assign_names(self.names)
        self.node = FleetNode(self.base / 'station', None, transport=self.request)
        self.addCleanup(self.node.close)
        self.node._save({**self.node._config(), 'enrolled': True, 'center_url': self.origin,
                         'node_id': self.node_id, 'token': self.token})
        self.updates = []
        self.managed = ManagedWebCertificate(self.base / 'station', self.node, 8443, deployment_only=False,
                                             update=lambda cert, status: self.updates.append((cert, status)))

    def request(self, origin, route, token, payload):
        return center_post(origin, route, token, payload, defaults=(self.origin, self.trust))

    def command(self, *args):
        return center_command(self.binary, self.database, *args)

    def enroll(self, name, token):
        invitation = self.command('invite', 'team')
        return self.request(self.origin, '/api/fleet/enroll', invitation, {'name': name, 'token': token})['node_id']

    def assign_names(self, names):
        self.command('station-certificate-addresses', self.node_id, *names)

    def constrained_issuer(self):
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
        return chain_file, key_file, root.public_bytes(pem).decode('ascii')

    def test_auto_issue_constrained_dns_and_ip_and_activate_https(self):
        self.names.insert(1, 'pico.lab.stations.example.test')
        self.assign_names(self.names)
        self.assert_native_listener_serves_certificate(self.root, (
            ('DNS', self.names[0]), ('DNS', self.names[1]), ('IP Address', self.names[2]),
        ))

    def test_deny_outside_ca_constraints_even_when_assigned(self):
        for name in ('stations.example.test', 'pico.other.example.test', 'pico.notstations.example.test',
                     'reserved.stations.example.test', '192.0.2.200'):
            with self.subTest(name=name):
                names = [self.names[0], name]
                self.assign_names(names)
                with self.assertRaises(FleetError) as error:
                    self.request(self.origin, '/api/fleet/station-certificate', self.token, {'csr': self.make_csr(names)})
                self.assertEqual(error.exception.status, 403)
                self.assertIn(error.exception.code, ('station-certificate-address-not-allowed',
                                                     'station-certificate-outside-issuer-constraints'))

    def test_station_rejects_issued_certificate_outside_ca_constraints(self):
        from cryptography import x509
        from cryptography.hazmat.primitives import serialization

        chain = self.chain.read_bytes()
        issuer = x509.load_pem_x509_certificate(chain)
        key = serialization.load_pem_private_key(self.key.read_bytes(), None)
        names = [self.names[0], 'stations.example.test']
        expires = datetime.now(timezone.utc).replace(microsecond=0) + timedelta(days=2)

        def untrusted_response(identity, payload):
            if not payload:
                return {'names': names}
            leaf = sign_fixture_leaf(payload['csr'], issuer, key, expires)
            return dict(names=names, chain=(leaf + chain).decode(), root=self.root, expires=int(expires.timestamp()))

        with patch.object(self.node, 'request_certificate', side_effect=untrusted_response):
            self.managed.refresh()
        self.assertEqual(self.updates[-1], (None, 'retrying'))
        self.assertFalse(self.managed.path.exists())

    def test_issue_renew_and_stop_after_revocation(self):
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
                trust = ssl.create_default_context(cadata=self.root)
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
        with patch.object(self.node, 'request_certificate', side_effect=OSError):
            self.managed.refresh()
        self.assertEqual(self.updates[-1], (original, 'retrying'))
        # Advance the issuing record past the center's per-station retry limit.
        with closing(sqlite3.connect(self.database)) as db, db:
            db.execute('UPDATE station_certificates SET issued = issued - 120 WHERE node = ?', (self.node_id,))
        self.managed.refresh()
        renewed, status = self.updates[-1]
        self.assertEqual(status, 'active')
        self.assertGreater(renewed['expires'], recorded['expires'])
        self.assertIsNot(renewed['context'], original['context'])
        self.command('revoke-node', self.node_id)
        self.managed.refresh()
        self.assertEqual(self.updates[-1], (None, 'registration-refused'))

    @staticmethod
    def make_csr(names):
        from cryptography import x509
        from cryptography.hazmat.primitives import hashes, serialization
        from cryptography.hazmat.primitives.asymmetric import ec

        def san_name(name):
            try:
                return x509.IPAddress(ip_address(name))
            except ValueError:
                return x509.DNSName(name)

        key = ec.generate_private_key(ec.SECP256R1())
        return (x509.CertificateSigningRequestBuilder().subject_name(x509.Name([]))
                .add_extension(x509.SubjectAlternativeName([san_name(name) for name in names]), critical=True)
                .sign(key, hashes.SHA256()).public_bytes(serialization.Encoding.PEM).decode('ascii'))

    def test_reject_requests_for_another_address_or_project_token(self):
        route = '/api/fleet/station-certificate'
        with self.assertRaises(FleetError) as rejected:
            self.request(self.origin, route, self.command('project-token', 'team'), {})
        self.assertEqual(rejected.exception.status, 401)
        second = self.enroll('second station', 'd' * 40)
        with self.assertRaises(subprocess.CalledProcessError) as error:
            subprocess.check_output([self.binary, '--db', self.database, 'station-certificate-addresses',
                                     second, *self.names], stderr=subprocess.STDOUT)
        self.assertIn(b'already-assigned', error.exception.output)
        with self.assertRaises(FleetError) as rejected:
            self.request(self.origin, route, self.token, {'csr': self.make_csr(['192.0.2.99'])})
        self.assertEqual(rejected.exception.status, 400)
        self.assign_names(['203.0.113.15'])
        with self.assertRaises(FleetError) as rejected:
            self.request(self.origin, route, self.token, {})
        self.assertEqual(rejected.exception.status, 403)

    def test_center_does_not_issue_over_plain_http(self):
        result = subprocess.run([self.binary, '--db', self.database, 'serve', '--port', str(local_port()),
                                 *self.issuer_args], capture_output=True, timeout=5)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b'native HTTPS listener', result.stderr)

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
                    trust = ssl.create_default_context(cadata=self.root)
                    for name in self.names:
                        with socket.create_connection(('127.0.0.1', port), timeout=2) as raw:
                            with trust.wrap_socket(raw, server_hostname=name) as secured:
                                self.assertEqual(expected_sans, secured.getpeercert()['subjectAltName'])

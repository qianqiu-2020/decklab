"""Exercise the Go center's station issuer over authenticated loopback HTTPS.

Station key storage and listener refresh are covered by the Go station tests.
"""
from contextlib import ExitStack, closing
import http.client
from ipaddress import ip_address
import json
import os
from pathlib import Path
import shutil
import sqlite3
import ssl
import subprocess
import tempfile
import time
import unittest

from tools.test_fleet_station import build_center_fixture, center, center_command, fixture_environment, local_port


@unittest.skipUnless(shutil.which('openssl'), 'OpenSSL generates ephemeral certificates')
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

    def openssl(self, *args):
        return subprocess.run([shutil.which('openssl'), *args], cwd=self.base, capture_output=True,
                              env=fixture_environment(self.base), check=True, timeout=10, text=True).stdout

    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.base = Path(folder.name)
        self.database = self.base / 'center.db'
        self.token = 'c' * 40
        # Do not inherit extra CA or CSR extensions from a system request template.
        (self.base / 'request.cnf').write_text('[req]\ndistinguished_name=subject\n[subject]\nCN=Name\n')
        self.key_options = ('-config', 'request.cnf', '-new', '-nodes', '-newkey', 'ec', '-sha256',
                            '-pkeyopt', 'ec_paramgen_curve:prime256v1', '-pkeyopt', 'ec_param_enc:named_curve')
        self.make_issuer()
        self.openssl('req', *self.key_options, '-subj', '/CN=Loopback', '-out', 'tls.csr', '-keyout', 'tls.key')
        (self.base / 'tls.cnf').write_text(
            'basicConstraints=critical,CA:FALSE\nextendedKeyUsage=serverAuth\nkeyUsage=critical,digitalSignature\n'
            'subjectAltName=IP:127.0.0.1\nauthorityKeyIdentifier=keyid:always\n')
        self.openssl('x509', '-req', '-sha256', '-in', 'tls.csr', '-CA', 'root.pem', '-CAkey', 'root.key',
                     '-set_serial', '3', '-days', '2', '-extfile', 'tls.cnf', '-out', 'tls.pem')
        self.context = ssl.create_default_context(cafile=str(self.base / 'root.pem'))
        self.issuer_args = ('--station-ca-chain', self.base / 'chain.pem', '--station-ca-key', self.base / 'issuer.key',
                            '--station-ca-ip-range', '192.0.2.0/24', '--station-ca-dns-suffix', 'example.test')
        self.port = local_port()
        origin = f'https://127.0.0.1:{self.port}'
        runtime = center(self.database, self.port, binary=self.binary, tls=self.context,
                         args=('--cert', self.base / 'tls.pem', '--key', self.base / 'tls.key',
                               '--public-origin', origin, *self.issuer_args))
        stack = ExitStack()
        self.addCleanup(stack.close)
        stack.enter_context(runtime)
        self.node_id = self.enroll('first station', self.token)
        self.names = ['pico.stations.example.test', '192.0.2.15']
        self.assign_names(self.names)

    def request(self, route, token, payload, expected=200):
        connection = http.client.HTTPSConnection('127.0.0.1', self.port, context=self.context, timeout=5)
        try:
            connection.request('POST', '/api/fleet/' + route, json.dumps(payload),
                               {'Content-Type': 'application/json', 'Authorization': 'Bearer ' + token})
            response = connection.getresponse()
            self.assertEqual(response.status, expected)
            return json.load(response)
        finally:
            connection.close()

    def command(self, *args):
        return center_command(self.binary, self.database, *args)

    def enroll(self, name, token):
        invitation = self.command('invite', 'team')
        return self.request('enroll', invitation, {'name': name, 'token': token})['node_id']

    def assign_names(self, names):
        self.command('station-certificate-addresses', self.node_id, *names)

    def make_issuer(self):
        self.openssl('req', *self.key_options, '-x509', '-days', '30', '-subj', '/CN=Test root',
                     '-addext', 'basicConstraints=critical,CA:TRUE,pathlen:1',
                     '-addext', 'keyUsage=critical,keyCertSign,cRLSign', '-addext', 'subjectKeyIdentifier=hash',
                     '-out', 'root.pem', '-keyout', 'root.key')
        self.openssl('req', *self.key_options, '-subj', '/CN=Test station issuer',
                     '-out', 'issuer.csr', '-keyout', 'issuer.key')
        (self.base / 'issuer.cnf').write_text(
            'basicConstraints=critical,CA:TRUE,pathlen:0\n'
            'keyUsage=critical,keyCertSign,cRLSign\n'
            'nameConstraints=critical,permitted;DNS:.stations.example.test,'
            'permitted;IP:192.0.2.0/255.255.255.128,excluded;DNS:reserved.stations.example.test\n')
        self.openssl('x509', '-req', '-sha256', '-in', 'issuer.csr', '-CA', 'root.pem', '-CAkey', 'root.key',
                     '-set_serial', '2', '-days', '20', '-extfile', 'issuer.cnf', '-out', 'issuer.pem')
        (self.base / 'chain.pem').write_bytes((self.base / 'issuer.pem').read_bytes() +
                                              (self.base / 'root.pem').read_bytes())

    def make_csr(self, names):
        def entry(name):
            try:
                return 'IP:' + str(ip_address(name))
            except ValueError:
                return 'DNS:' + name
        return self.openssl('req', *self.key_options, '-subj', '/', '-keyout', 'leaf.key',
                            '-addext', 'subjectAltName=critical,' + ','.join(map(entry, names)))

    def verify_endpoint(self, server_ctx, name):
        # Test the actual TLS chain and endpoint identity without DNS or a socket.
        # LibreSSL's command line does not provide verify_ip / verify_hostname.
        to_server, to_client = ssl.MemoryBIO(), ssl.MemoryBIO()
        client = self.context.wrap_bio(to_client, to_server, server_hostname=name)
        server = server_ctx.wrap_bio(to_server, to_client, server_side=True)
        for _ in range(10):
            for peer in (client, server):
                try:
                    peer.do_handshake()
                except ssl.SSLWantReadError:
                    continue
                if peer is client:
                    return
        self.fail('TLS peer did not finish its handshake')

    def test_issue_renew_and_stop_after_revocation(self):
        self.names.insert(1, 'pico.lab.stations.example.test')
        self.assign_names(self.names)
        route = 'station-certificate'
        self.assertEqual(self.request(route, self.token, {})['names'], self.names)
        original = None
        for attempt in range(2):
            body = {'csr': self.make_csr(self.names)}
            if attempt:
                self.request(route, self.token, body, 429)
                with closing(sqlite3.connect(self.database)) as db, db:
                    db.execute('UPDATE station_certificates SET issued=issued-120 WHERE node=?', (self.node_id,))
            issued = self.request(route, self.token, body)
            self.assertEqual(self.request(route, self.token, body), issued)
            self.assertEqual(issued['names'], self.names)
            self.assertEqual(issued['root'], (self.base / 'root.pem').read_text())
            self.assertGreater(issued['expires'], time.time())
            self.assertNotEqual(issued['chain'], original)
            original = issued['chain']
            (self.base / 'leaf.pem').write_text(issued['chain'])
            ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            ctx.load_cert_chain(self.base / 'leaf.pem', self.base / 'leaf.key')
            for name in self.names:
                self.verify_endpoint(ctx, name)
            for name in ('unassigned.stations.example.test', '192.0.2.16'):
                with self.assertRaises(ssl.SSLCertVerificationError):
                    self.verify_endpoint(ctx, name)
        self.command('revoke-node', self.node_id)
        self.request(route, self.token, {}, 401)

    def test_provisioned_station_has_only_its_assigned_name(self):
        name = 'other.stations.example.test'
        profile = json.loads(self.command('invite', 'team', '--station-name', 'Rack station',
                                          '--certificate-addresses', name))
        token = 'e' * 40
        self.request('enroll', profile['registration_code'], {'name': profile['station_name'], 'token': token})
        issued = self.request('station-certificate', token, {'csr': self.make_csr([name])})
        self.assertEqual(issued['names'], [name])

    def test_deny_outside_ca_constraints_even_when_assigned(self):
        for name in ('stations.example.test', 'pico.other.example.test', 'pico.notstations.example.test',
                     'reserved.stations.example.test', '192.0.2.200'):
            with self.subTest(name=name):
                names = [self.names[0], name]
                self.assign_names(names)
                reply = self.request('station-certificate', self.token, {'csr': self.make_csr(names)}, 403)
                self.assertIn(reply['error'], ('station-certificate-address-not-allowed',
                                               'station-certificate-outside-issuer-constraints'))

    def test_reject_requests_for_another_address_or_project_token(self):
        route = 'station-certificate'
        self.request(route, self.command('project-token', 'team'), {}, 401)
        second = self.enroll('second station', 'd' * 40)
        with self.assertRaises(subprocess.CalledProcessError) as error:
            subprocess.check_output([self.binary, '--db', self.database, 'station-certificate-addresses',
                                     second, *self.names], env=fixture_environment(self.base), stderr=subprocess.STDOUT)
        self.assertIn(b'already-assigned', error.exception.output)
        self.request(route, self.token, {'csr': self.make_csr(['192.0.2.99'])}, 400)
        self.assign_names(['203.0.113.15'])
        self.request(route, self.token, {}, 403)

    def test_center_does_not_issue_over_plain_http(self):
        result = subprocess.run([self.binary, '--db', self.database, 'serve', '--port', str(local_port()),
                                 *self.issuer_args], env=fixture_environment(self.base), capture_output=True, timeout=5)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b'native HTTPS listener', result.stderr)

"""Station deployment defaults, credential scope and real TLS over loopback."""
from contextlib import ExitStack, closing
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import shutil
import ssl
import subprocess
import tempfile
import threading
import unittest
from unittest import mock

from decklab_core import fleet_defaults
from decklab_core.fleet_node import FleetError, FleetNode, center_post
from decklab_core.updates import write_packaged_update_channel
from tools.verify_release import inspect_edition


class FleetDefaultsTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.center = 'https://fleet.example.test'
        self.mirror = 'https://example.test/repository/releases/workstation'

    def test_packaged_origin_prefills_without_registration_and_saved_station_wins(self):
        write_packaged_update_channel(self.root, self.mirror)
        fleet_defaults.write_packaged_center(self.root, self.center)
        self.assertEqual(inspect_edition(self.root), 'internal')
        with mock.patch.object(fleet_defaults, 'ROOT', self.root), mock.patch.dict('os.environ', {}, clear=True):
            transport = mock.Mock(return_value={'node_id': 'a' * 32})
            # An internal install starts a bootstrap watcher. Stop it before
            # enrolling the fixture, which has no collector to synchronize.
            with closing(FleetNode(self.root, None, transport=transport)) as preview:
                self.assertEqual(preview.start().snapshot()['center_url'], self.center)
                self.assertFalse(preview.path.exists())
                transport.assert_not_called()
            node = FleetNode(self.root, None, transport=transport)
            self.addCleanup(node.close)
            with mock.patch.object(node, 'start'):
                node.enroll('https://owner.example.test', 'example-invite-code', 'workstation')
            with mock.patch.dict('os.environ', {'DECKLAB_FLEET_CENTER_URL': 'https://different.example.test'}):
                other = FleetNode(self.root, None, transport=transport)
                self.addCleanup(other.close)
                self.assertEqual(other.snapshot()['center_url'], 'https://owner.example.test')
                self.assertTrue(other.snapshot()['enrolled'])

    def test_broken_ca_only_blocks_the_configured_origin(self):
        env = {'DECKLAB_FLEET_CENTER_URL': self.center, 'DECKLAB_FLEET_CENTER_CA': str(self.root / 'missing.pem')}
        with mock.patch.dict('os.environ', env), mock.patch('decklab_core.fleet_node.center_post') as send:
            node = FleetNode(self.root, None)
            self.addCleanup(node.close)
            self.assertEqual(node.snapshot()['center_url'], self.center)
            self.assertIn('CA', node.snapshot()['error'])
            with self.assertRaises(FleetError):
                node.transport(self.center + ':443', '/api/fleet/sync', 'example', {})
            send.assert_not_called()
            node.transport('https://owner.example.test', '/api/fleet/sync', 'example', {})
            send.assert_called_once()

    def test_community_rejects_packaged_defaults_and_allows_explicit_deployment(self):
        write_packaged_update_channel(self.root)
        with self.assertRaises(FleetError):
            fleet_defaults.write_packaged_center(self.root, self.center)
        self.assertEqual(fleet_defaults.deployment_center(self.root, {}), ('', None))
        self.assertEqual(fleet_defaults.deployment_center(self.root, {'DECKLAB_FLEET_CENTER_URL': self.center}),
                         (self.center, None))
        (self.root / fleet_defaults.CONFIG_FILE).write_text(json.dumps({'url': self.center}))
        self.assertEqual(fleet_defaults.deployment_center(self.root, {}), ('', None))
        with self.assertRaises(ValueError):
            inspect_edition(self.root)
        fleet_defaults.write_packaged_center(self.root)
        self.assertEqual(inspect_edition(self.root), 'community')

    @unittest.skipUnless(shutil.which('openssl'), 'OpenSSL generates an ephemeral credential')
    def test_private_key_and_unbound_ca_are_rejected(self):
        key = self.root / 'untrusted.pem'
        subprocess.run(['openssl', 'genpkey', '-algorithm', 'ED25519', '-out', str(key)],
                       check=True, capture_output=True)
        for url in (self.center, 'http://127.0.0.1', ''):
            with self.subTest(url=url), self.assertRaises(FleetError):
                fleet_defaults.deployment_center(self.root, {'DECKLAB_FLEET_CENTER_URL': url,
                                                             'DECKLAB_FLEET_CENTER_CA': str(key)})
        self.assertEqual(fleet_defaults.deployment_center(self.root, {'DECKLAB_FLEET_CENTER_URL': 'http://localhost'}),
                         ('http://localhost', None))

    @unittest.skipUnless(shutil.which('openssl'), 'OpenSSL needed to generate an ephemeral TLS certificate')
    def test_ca_bound_to_exact_https_origin_and_redirect_does_not_forward_authorization(self):
        ca, key = self.root / 'issuer.pem', self.root / 'key.pem'
        subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                        '-keyout', str(key), '-out', str(ca), '-subj', '/CN=localhost',
                        '-addext', 'subjectAltName=IP:127.0.0.1,DNS:localhost'], check=True, capture_output=True)
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(ca, key)
        calls = []

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                calls.append((self.server.server_port, self.path, self.headers['Authorization']))
                self.rfile.read(int(self.headers['Content-Length']))
                if self.path == '/redirect':
                    self.send_response(307)
                    self.send_header('Location', other_url)
                    self.end_headers()
                else:
                    self.send_response(200)
                    self.end_headers()
                    self.wfile.write(b'{"ok":true}')

            def log_message(self, *args):
                pass

        with ExitStack() as stack:
            origins = []
            for _ in range(2):
                server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
                server.socket = context.wrap_socket(server.socket, server_side=True)
                thread = threading.Thread(target=server.serve_forever, daemon=True)
                thread.start()
                stack.callback(server.server_close)
                stack.callback(thread.join)
                stack.callback(server.shutdown)
                origins.append('https://127.0.0.1:%s' % server.server_port)
            origin, other_url = origins
            write_packaged_update_channel(self.root, self.mirror)
            fleet_defaults.write_packaged_center(self.root, origin, ca)
            defaults = fleet_defaults.deployment_center(self.root, {})
            self.assertTrue(center_post(origin, '/ok', 'example-token', {}, defaults=defaults)['ok'])
            self.assertEqual(fleet_defaults.deployment_center(self.root, {'DECKLAB_FLEET_CENTER_URL': other_url}),
                             (other_url, None))
            with self.assertRaises(FleetError):
                center_post(other_url, '/ok', 'example-token', {}, defaults=defaults)
            with self.assertRaises(FleetError):
                center_post(origin.replace('127.0.0.1', 'localhost'), '/ok', 'example-token', {}, defaults=defaults)
            with self.assertRaises(FleetError) as error:
                center_post(origin, '/redirect', 'example-token', {}, defaults=defaults)
            self.assertEqual(error.exception.status, 307)
            self.assertEqual([path for _, path, _ in calls], ['/ok', '/redirect'])

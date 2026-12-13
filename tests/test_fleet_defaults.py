"""Check packaged center origins and their trust anchors without contacting a center."""
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

from tools.release_inputs import fleet_defaults
from tools.release_inputs.fleet_defaults import CenterCAError, FleetError
from tools.release_inputs.updates import write_packaged_update_channel
from tools.verify_release import inspect_edition


class FleetDefaultsTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.center = 'https://fleet.example.test'
        self.mirror = 'https://example.test/repository/releases/workstation'

    def test_packaged_origin_and_explicit_override(self):
        write_packaged_update_channel(self.root, self.mirror)
        fleet_defaults.write_packaged_center(self.root, self.center + '/')
        self.assertEqual(inspect_edition(self.root), 'internal')
        self.assertEqual(fleet_defaults.deployment_center(self.root, {}), (self.center, None))
        override = 'https://other.example.test'
        self.assertEqual(fleet_defaults.deployment_center(self.root, {'DECKLAB_FLEET_CENTER_URL': override}),
                         (override, None))
        for invalid in ('http://fleet.example.test', self.center + '/path', self.center + '?q=test',
                        'https://user@fleet.example.test', self.center + ':0'):
            with self.subTest(invalid=invalid), self.assertRaises(FleetError):
                fleet_defaults.write_packaged_center(self.root, invalid)
        self.assertEqual(fleet_defaults.deployment_center(self.root, {}), (self.center, None))

    def test_broken_ca_identifies_the_configured_origin(self):
        env = {'DECKLAB_FLEET_CENTER_URL': self.center, 'DECKLAB_FLEET_CENTER_CA': str(self.root / 'missing.pem')}
        with self.assertRaises(CenterCAError) as failure:
            fleet_defaults.deployment_center(self.root, env)
        self.assertEqual(failure.exception.origin, self.center)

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
    def test_packaged_ca_is_bound_to_its_https_origin(self):
        ca, key = self.root / 'issuer.pem', self.root / 'key.pem'
        subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                        '-keyout', str(key), '-out', str(ca), '-subj', '/CN=localhost',
                        '-addext', 'subjectAltName=IP:127.0.0.1,DNS:localhost'], check=True, capture_output=True)
        write_packaged_update_channel(self.root, self.mirror)
        fleet_defaults.write_packaged_center(self.root, self.center, ca)
        self.assertEqual(inspect_edition(self.root), 'internal')
        self.assertEqual(fleet_defaults.deployment_center(self.root, {}), (self.center, ca.read_bytes().decode('ascii')))
        other = 'https://other.example.test'
        self.assertEqual(fleet_defaults.deployment_center(self.root, {'DECKLAB_FLEET_CENTER_URL': other}),
                         (other, None))
        with self.assertRaises(CenterCAError):
            fleet_defaults.write_packaged_center(self.root, 'http://localhost', ca)
        ca.write_bytes(ca.read_bytes() + key.read_bytes())
        with self.assertRaises(CenterCAError):
            fleet_defaults.write_packaged_center(self.root, self.center, ca)

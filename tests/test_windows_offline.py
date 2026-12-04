"""Verify strict composition of separately staged Windows offline media."""
import hashlib
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from decklab_core.version import __version__
from tools import verify_release, windows_offline


class OfflineWindowsTests(unittest.TestCase):
    def setUp(self):
        area = tempfile.TemporaryDirectory()
        self.addCleanup(area.cleanup)
        self.root = Path(area.name)
        self.names = windows_offline.offline_names(__version__)
        pe = b'MZ' + bytes(58) + (64).to_bytes(4, 'little') + b'PE\0\0'
        self.write('docker', pe)
        self.write('wsl', windows_offline.VENDOR['wsl'][2])
        self.write('setup', pe)
        self.write('receipt', b'{}')
        self.write('hermes', b'fixture archive')
        self.hashes = {role + '_sha256': hashlib.sha256(self.path(role).read_bytes()).hexdigest()
                       for role in ('docker', 'wsl', 'hermes')}
        _, workers = windows_offline.image_inputs()
        self.report = {'profile': 'complete', 'platform': 'windows-amd64',
                       'hermes_worker_files': {name: hashlib.sha256(data).hexdigest() for name, data in workers.items()}}
        self.windows = patch.object(verify_release, 'check_windows_receipt', return_value=self.report).start()
        self.addCleanup(patch.stopall)
        patch.object(verify_release, 'inspect_hermes_archive',
                     return_value={**verify_release.release_file(self.path('hermes')),
                                   'image': 'test/hermes:image', 'image_id': 'sha256:' + 'c' * 64}).start()

    def path(self, role):
        return self.root / self.names[role]

    def write(self, role, data):
        self.path(role).write_bytes(data)

    def build(self, edition='community'):
        return windows_offline.build_windows_offline(self.root, __version__, edition, **self.hashes)

    def verify(self, edition='community'):
        return windows_offline.inspect_windows_offline(self.root, __version__, edition, **self.hashes)

    def test_complete_kit_binds_role_and_exact_release_receipts(self):
        report = self.build('internal')
        self.assertEqual(self.verify('internal'), report)
        self.assertEqual(report['files']['setup']['name'], self.names['setup'])
        self.assertEqual(report['edition'], 'internal')
        self.assertEqual(self.windows.call_args.args[3], 'internal')
        with self.assertRaisesRegex(ValueError, 'manifest differs'):
            self.verify('community')
        self.assertNotIn(b'ExecutionPolicy', self.path('launcher').read_bytes())

    def test_tampered_or_wrong_vendor_inputs_are_rejected(self):
        self.build()
        self.write('wsl', self.path('wsl').read_bytes() + b'tampered')
        with self.assertRaisesRegex(ValueError, 'approved SHA-256'):
            self.verify()
        self.write('wsl', b'not MSI')
        with self.assertRaisesRegex(ValueError, 'vendor package format'):
            self.verify()

    def test_launcher_must_match_checked_manifest_and_recipe(self):
        self.build()
        self.write('launcher', b'other launcher')
        with self.assertRaisesRegex(ValueError, 'launcher differs'):
            self.verify()

    def test_complete_installation_and_worker_readback_are_required(self):
        self.report['profile'] = 'station'
        with self.assertRaisesRegex(ValueError, 'complete setup'):
            self.build()
        self.report['profile'] = 'complete'
        self.report.pop('hermes_worker_files')
        with self.assertRaisesRegex(ValueError, 'matching Hermes worker files'):
            self.build()

"""Verify strict composition of separately staged Windows offline media."""
import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from decklab_core.version import __version__
from tools import verify_release, windows_offline
from tools.windows_app_sources import INSTALLED_SOURCE_ROWS_SCHEMA


POWERSHELL = shutil.which('powershell') or shutil.which('pwsh')


class OfflineWindowsTests(unittest.TestCase):
    def setUp(self):
        area = tempfile.TemporaryDirectory()
        self.addCleanup(area.cleanup)
        self.root = Path(area.name)
        self.names = windows_offline.offline_names(__version__)
        self.installed_exe = b'fixture installed DeckLab executable'
        pe = b'MZ' + bytes(58) + (64).to_bytes(4, 'little') + b'PE\0\0'
        self.write('docker', pe)
        self.write('wsl', windows_offline.VENDOR['wsl'][2])
        self.write('setup', pe)
        self.write('receipt', b'{}')
        self.write('hermes', b'fixture archive')
        self.hashes = {role + '_sha256': hashlib.sha256(self.path(role).read_bytes()).hexdigest()
                       for role in ('docker', 'wsl', 'hermes')}
        _, workers = windows_offline.image_inputs()
        importer = windows_offline.ROOT / windows_offline.HERMES_IMPORTER
        self.importer_digest = hashlib.sha256(importer.read_bytes()).hexdigest()
        self.exe_digest = hashlib.sha256(self.installed_exe).hexdigest()
        self.report = {'profile': 'complete', 'platform': 'windows-amd64',
                       'web_host_sha256': self.exe_digest,
                       'installed_source_rows_schema': INSTALLED_SOURCE_ROWS_SCHEMA,
                       'application_source_files': {windows_offline.HERMES_IMPORTER: self.importer_digest},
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
        self.assertEqual(report['decklab_exe_sha256'], self.exe_digest)
        self.assertEqual(report['hermes_importer_sha256'], self.importer_digest)
        self.assertIn(self.exe_digest.encode(), self.path('launcher').read_bytes())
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

    def test_rancher_kit_binds_the_selected_container_installer(self):
        rancher = windows_offline.VENDOR['rancher'][2] + b'fixture msi'
        self.write('rancher', rancher)
        checks = {**self.hashes, 'rancher_sha256': hashlib.sha256(rancher).hexdigest()}
        with self.assertRaisesRegex(ValueError, 'exactly one'):
            windows_offline.build_windows_offline(self.root, __version__, 'community', **checks)
        del checks['docker_sha256']
        report = windows_offline.build_windows_offline(self.root, __version__, 'community', **checks)
        self.assertEqual(report['files']['rancher']['sha256'], checks['rancher_sha256'])
        self.assertNotIn('docker', report['files'])
        self.assertEqual(windows_offline.inspect_windows_offline(self.root, __version__, 'community', **checks), report)
        self.write('rancher', self.path('rancher').read_bytes() + b'tampered')
        with self.assertRaisesRegex(ValueError, 'approved SHA-256'):
            windows_offline.inspect_windows_offline(self.root, __version__, 'community', **checks)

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

    def test_rejects_an_unverified_or_different_hermes_importer(self):
        self.build()
        self.report['application_source_files'][windows_offline.HERMES_IMPORTER] = '0' * 64
        with self.assertRaisesRegex(ValueError, 'matching frozen Hermes importer'):
            self.verify()
        self.report.pop('application_source_files')
        with self.assertRaisesRegex(ValueError, 'matching frozen Hermes importer'):
            self.build()
        self.report.pop('web_host_sha256')
        with self.assertRaisesRegex(ValueError, 'verified decklab.exe digest'):
            self.build()

    @unittest.skipUnless(POWERSHELL, 'requires PowerShell')
    def test_refuses_same_version_edition_with_different_installed_executable(self):
        self.build()
        installation = self.root / 'installed'
        (installation / '_internal').mkdir(parents=True)
        exe = installation / 'decklab.exe'
        exe.write_bytes(b'different executable from a same-version installer')
        (installation / 'package-version.txt').write_text(__version__, encoding='ascii')
        (installation / '_internal/release-edition.txt').write_text('community', encoding='ascii')
        self.write('hermes', b'tampered')
        environment = {**os.environ, 'PROCESSOR_ARCHITECTURE': 'AMD64'}
        environment.pop('PROCESSOR_ARCHITEW6432', None)
        command = [POWERSHELL, '-NoProfile', '-NonInteractive', '-File', str(self.path('launcher')),
                   '-Action', 'LoadHermes', '-DeckLabPath', str(exe)]
        result = subprocess.run(command, env=environment, timeout=20, capture_output=True, text=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('Installed decklab.exe differs from the complete setup', result.stderr)
        exe.write_bytes(self.installed_exe)
        result = subprocess.run(command, env=environment, timeout=20, capture_output=True, text=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn('Installed decklab.exe differs', result.stderr)
        self.assertIn('asset differs from the checked release', result.stderr)

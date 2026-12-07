"""Verify the release-level Ubuntu offline kit and its consumer."""
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from tools import ubuntu_offline as offline


VERSION = '1.19.117'


class OfflineKitTests(unittest.TestCase):
    def setUp(self):
        area = tempfile.TemporaryDirectory()
        self.addCleanup(area.cleanup)
        self.root = Path(area.name)

    def write_manifest(self, edition='community', titanx=False, *, complete=False):
        path = self.root / offline.offline_names(VERSION)['manifest']
        files = {role: {'name': name, 'sha256': 'a' * 64, 'size': 10}
                 for role, name in offline.file_names(VERSION, titanx, complete=complete).items()}
        path.write_text(json.dumps({'schema': 1, 'platform': offline.TARGET,
                                    'version': VERSION, 'edition': edition, 'files': files}))
        return path

    def test_channel_and_members_are_bound(self):
        manifest = self.write_manifest()
        self.assertEqual(offline.read_manifest(manifest, VERSION, 'community')['station']['name'],
                         'decklab-station_1.19.117_amd64.deb')
        with self.assertRaisesRegex(ValueError, 'metadata mismatch'):
            offline.read_manifest(manifest, VERSION, 'internal')
        with self.assertRaisesRegex(ValueError, 'cannot include TitanX'):
            offline.read_manifest(self.write_manifest(titanx=True), VERSION, 'community')
        manifest = self.write_manifest('internal', titanx=True)
        self.assertIn('titanx', offline.read_manifest(manifest, VERSION, 'internal'))
        changed = json.loads(manifest.read_text())
        changed['files']['desktop']['name'] = '../decklab-desktop_1.19.117_amd64.deb'
        manifest.write_text(json.dumps(changed))
        with self.assertRaisesRegex(ValueError, 'asset receipt'):
            offline.read_manifest(manifest, VERSION, 'internal')

    def test_archive_versions_do_not_allow_subsets(self):
        self.root.joinpath('apt-baseline.status').write_text('sealed baseline placeholder')
        links = []
        offline.apt_configuration(self.root, links)
        for origin, _ in links:
            path = self.root / origin
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text('signed index placeholder')
        packages = [{'package': name, 'version': '1.0', 'filename': name + '_1.0_amd64.deb', 'bytes': 10}
                    for name in (*offline.ENGINE, 'iptables')]
        plan = '\n'.join(f"'https://example.test/{row['filename']}' {row['filename']} 10"
                         for row in packages[:-1])
        result = subprocess.CompletedProcess([], 0, plan, '')
        with patch.object(offline.subprocess, 'run', return_value=result) as run:
            with self.assertRaisesRegex(ValueError, 'resolved dependency closure'):
                offline._verify_closure(self.root, packages, [])
        command = run.call_args.args[0]
        self.assertIn('--print-uris', command)
        self.assertIn('--download-only', command)
        self.assertIn('Dir::State::status=' + str(self.root / 'apt-baseline.status'), command)

    def test_complete_kit_uses_one_application_package_and_ubuntu_sources(self):
        manifest = self.write_manifest(complete=True)
        files = offline.read_manifest(manifest, VERSION, 'community')
        self.assertEqual(set(files), {'complete', 'apt', 'installer'})
        self.assertEqual(files['complete']['name'], 'decklab_1.19.117_amd64.deb')
        installer = offline.installer_bytes(VERSION, 'community', files)
        self.assertNotIn(b'download.docker.com', installer)
        self.assertIn(b'--no-download install', installer)
        changed = json.loads(manifest.read_text())
        changed['files']['hermes'] = {'name': offline.offline_names(VERSION)['hermes'], 'sha256': 'a' * 64,
                                       'size': 10}
        manifest.write_text(json.dumps(changed))
        with self.assertRaisesRegex(ValueError, 'member list mismatch'):
            offline.read_manifest(manifest, VERSION, 'community')

    @unittest.skipUnless(shutil.which('sh') and shutil.which('sha256sum'), 'requires POSIX sh and sha256sum')
    def test_generated_installer_is_deterministic_and_rejects_tamper_before_apt(self):
        manifest = self.write_manifest()
        files = offline.read_manifest(manifest, VERSION, 'community')
        script = self.root / files['installer']['name']
        contents = offline.installer_bytes(VERSION, 'community', files)
        self.assertEqual(contents, offline.installer_bytes(VERSION, 'community', files))
        self.assertIn(b'--no-download', contents)
        self.assertNotIn(b'nexus', contents)
        script.write_bytes(contents)
        subprocess.run(['sh','-n',script], check=True)
        self.root.joinpath(files['apt']['name']).write_text('modified archive')
        response = subprocess.run(['sh', script, '--verify-only'], capture_output=True, text=True, timeout=6)
        self.assertNotEqual(response.returncode, 0)
        self.assertIn('FAILED', response.stdout)

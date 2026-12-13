"""Run only the assembled preinst against a synthetic dpkg database and inert files."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

from tools.check_native_install import inventory


ROOT = Path(__file__).resolve().parents[1]
SOURCE = 'usr/libexec/decklab/titanx'
NAMES = ('edge', 'case-cli')


@unittest.skipUnless(shutil.which('dpkg-query') and shutil.which('sha256sum'), 'requires Debian Essential tools')
class TitanXPreinstTests(unittest.TestCase):
    def setUp(self):
        area = tempfile.TemporaryDirectory(prefix='titanx preinst ')
        self.addCleanup(area.cleanup)
        self.root = Path(area.name)
        self.source = self.root / SOURCE
        self.source.mkdir(parents=True)
        self.destination = self.root / 'var/lib/decklab-titanx-runtime'
        self.manifest = self.root / 'usr/share/doc/decklab/titanx-components.json'
        self.manifest.parent.mkdir(parents=True)
        self.db = self.root / 'var/lib/dpkg'
        (self.db / 'info').mkdir(parents=True)
        (self.db / 'status').write_text(
            'Package: decklab\nStatus: install ok installed\nArchitecture: all\nVersion: 1.19.185\n'
            'DeckLab-Edition: internal\nMaintainer: Test <test@example.test>\nDescription: fixture\n')
        self.owned = self.db / 'info/decklab.list'
        self.owned.write_text(''.join(f'/{SOURCE}/{name}\n' for name in NAMES))
        self.payload = {name: b'#!/bin/sh\n: > "$DPKG_ROOT/ran-worker"\nexit 91\n# ' + name.encode()
                        for name in NAMES}
        for name, data in self.payload.items():
            (self.source / name).write_bytes(data)
            (self.source / name).chmod(0o755)
        self.digests = {name: hashlib.sha256(data).hexdigest() for name, data in self.payload.items()}
        self.manifest.write_text(json.dumps(self.digests, indent=2) + '\n')
        self.md5sums = self.db / 'info/decklab.md5sums'
        self.md5sums.write_text(''.join(
            f'{hashlib.md5(data, usedforsecurity=False).hexdigest()}  {SOURCE}/{name}\n'
            for name, data in self.payload.items()))
        self.control = self.root / 'control'
        self.control.mkdir()
        self.preinst = self.control / 'preinst'
        self.render(True)

    def render(self, retain):
        body = (ROOT / 'packaging/retain-titanx.sh').read_text() if retain else ''
        self.preinst.write_text((ROOT / 'packaging/preinst').read_text()
                                .replace('@TITANX_RETENTION_SOURCE@', body)
                                .replace('@RETAIN_TITANX@', 'yes' if retain else 'no')
                                .replace('@TITANX_VERSION@', '')
                                .replace('@RELEASE_EDITION@', 'internal'))
        self.preinst.chmod(0o755)

    def upgrade(self, expected=True):
        env = dict(PATH='/usr/bin:/bin', LC_ALL='C', DPKG_ADMINDIR=str(self.db), DPKG_ROOT=str(self.root),
                   DPKG_MAINTSCRIPT_PACKAGE='decklab', DECKLAB_RESTART_MARKER=str(self.root / 'restart'),
                   DECKLAB_AGENT_RESTART_MARKER=str(self.root / 'agent'),
                   DECKLAB_INSTALLED_BUILD_ID_FILE=str(self.root / 'absent-build'),
                   DECKLAB_INSTALLED_AGENT_BUILD_ID_FILE=str(self.root / 'absent-agent'))
        result = subprocess.run(['sh', self.preinst, 'upgrade', '1.19.185'], cwd=self.root, env=env,
                                timeout=10, capture_output=True, text=True)
        self.assertEqual(result.returncode == 0, expected, result.stderr)
        self.assertFalse((self.root / 'ran-worker').exists())
        self.assertFalse(list(self.destination.parent.glob('.decklab-titanx-*')))
        return result.stderr

    def verify_retained(self):
        for name in NAMES:
            path = self.destination / name
            self.assertEqual(path.read_bytes(), self.payload[name])
            self.assertEqual(path.stat().st_mode & 0o777, 0o755)
        self.assertEqual(self.destination.stat().st_mode & 0o777, 0o755)

    def test_upgrade_is_atomic_retryable_and_never_replaces_modified_content(self):
        self.assertFalse(inventory(self.control)['findings'])
        self.manifest.write_text(json.dumps(dict(reversed(list(self.digests.items())))))
        case = self.source / 'case-cli'
        case.write_bytes(b'tampered')
        self.assertIn('differs from its package manifest', self.upgrade(False))
        self.assertFalse(self.destination.exists())
        case.write_bytes(self.payload['case-cli'])
        self.upgrade()
        self.verify_retained()
        edge = self.destination / 'edge'
        identity = edge.stat().st_ino
        self.upgrade()
        self.assertEqual(edge.stat().st_ino, identity)
        edge.write_bytes(b'local')
        self.assertIn('Retained TitanX file differs', self.upgrade(False))
        self.assertEqual(edge.read_bytes(), b'local')

    def test_only_missing_doc_may_use_previous_dpkg_checksums(self):
        original = self.manifest.read_text()
        digest = self.digests['edge']
        for bad in ['{}', original + '{}', original.replace('case-cli', 'edge'),
                    original.replace('edge', 'e d g e'), original.replace(digest, digest.upper()),
                    original.replace(digest, digest[:-1]), original.replace('}', ', "extra":"x"}'),
                    original + '\x00', ' ' * 65537 + original]:
            self.manifest.write_text(bad)
            self.upgrade(False)
            self.assertFalse(self.destination.exists())
        self.manifest.unlink()
        sums = self.md5sums.read_text()
        for bad in ['', sums.splitlines()[0], sums * 2, '0' * 32 + sums[32:]]:
            self.md5sums.write_text(bad)
            self.upgrade(False)
            self.assertFalse(self.destination.exists())
        self.md5sums.write_text(sums)
        self.upgrade()
        self.upgrade()
        self.verify_retained()

    def test_untrusted_paths_fail_before_publication(self):
        for path in (self.manifest, self.manifest.parent, self.source, self.source.parent,
                     self.source / 'case-cli', self.destination.parent):
            mode = path.stat().st_mode
            path.chmod(mode | 0o002)
            self.assertIn('Untrusted TitanX', self.upgrade(False))
            path.chmod(mode)
        for path in (self.manifest, self.source / 'edge', self.source, self.manifest.parent):
            saved = path.with_name(path.name + '.bak')
            path.rename(saved)
            path.symlink_to(saved)
            self.upgrade(False)
            path.unlink()
            saved.rename(path)
        self.assertFalse(self.destination.exists())
        self.destination.symlink_to(self.source)
        self.upgrade(False)
        self.assertTrue(self.destination.is_symlink())
        self.destination.unlink()
        self.upgrade()
        edge = self.destination / 'edge'
        edge.unlink()
        edge.symlink_to(self.source / 'edge')
        self.upgrade(False)
        self.assertTrue(edge.is_symlink())

    def test_empty_insertion_and_separate_worker_ownership(self):
        self.render(False)
        self.upgrade()
        self.assertFalse(self.destination.exists())
        self.render(True)
        self.owned.write_text('/usr/lib/decklab/installation.json\n')
        self.upgrade()
        self.assertFalse(self.destination.exists())

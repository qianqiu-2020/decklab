"""Build pacman archives without root access, a live station or any devices."""
import hashlib
import io
import json
from pathlib import Path
import shutil
import subprocess
import tarfile
from tempfile import TemporaryDirectory
import unittest

from station_ca_fixture import synthetic_pem


ROOT = Path(__file__).resolve().parents[1]
RECIPE = ROOT / 'packaging/arch'
TOOLS = ('bash', 'dpkg-deb', 'bsdtar', 'gzip', 'zstd', 'jq')


@unittest.skipUnless(all(map(shutil.which, TOOLS)), 'requires dpkg-deb, bsdtar, jq and zstd')
class ArchPackageTests(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.base = Path(temp.name)
        self.root = self.base / 'root'
        self.app = self.root / 'usr/lib/decklab'
        self.write('etc/decklab/decklab.env')
        self.write('etc/sudoers.d/decklab-rescue')
        for name in ('usr/lib/decklab/decklab-mcp-gateway', 'usr/libexec/decklab/decklab-flash',
                     'usr/lib/decklab/decklab-visual-runner', 'usr/lib/decklab/platform-tools/adb',
                     'usr/lib/decklab/platform-tools/fastboot',
                     'usr/lib/decklab/desktop-worker/decklab-mcp-worker',
                     'usr/lib/decklab/terminal-worker/decklab-terminal-worker'):
            self.write(name, mode=0o755)
        self.write('usr/lib/decklab/installation.json', json.dumps({
            'version': '1.2.3', 'profile': 'complete',
            'flash_executor': '/usr/libexec/decklab/decklab-flash',
            'ram_loaders': '/usr/lib/decklab/flash-loaders/manifest.json'}))
        self.write('usr/lib/decklab/flash-loaders/manifest.json', '{}')
        self.write('lib/systemd/system/decklab-collector.service',
                   (ROOT / 'packaging/decklab-collector.service').read_text())
        self.write('lib/udev/rules.d/70-decklab-fastboot.rules',
                   (ROOT / 'packaging/70-decklab-fastboot.rules').read_text())
        self.write('DEBIAN/postinst', '#!/bin/sh\n', 0o755)
        shutil.copytree(RECIPE, self.root / 'usr/share/decklab/arch')

    def write(self, name, data='', mode=0o644):
        path = self.root / name
        path.parent.mkdir(exist_ok=True, parents=True)
        path.write_text(data)
        path.chmod(mode)

    def convert(self, edition='community', arch='amd64', extra=(), fails=False):
        self.write('DEBIAN/control',
                   f'Package: decklab\nArchitecture: {arch}\nVersion: 1.2.3\n'
                   f'DeckLab-Edition: {edition}\nMaintainer: QA\nDescription: fixture\n')
        self.write('usr/lib/decklab/release-edition.txt', edition)
        (self.root / 'DEBIAN').chmod(0o755)
        deb = self.base / 'test input.deb'
        subprocess.run(['dpkg-deb', '--build', self.root, deb], check=True, capture_output=True)
        result = subprocess.run(['bash', RECIPE / 'build.sh', deb, self.base, *extra],
                                capture_output=True, text=True)
        self.assertFalse(list(self.base.glob('.arch-*')))
        if fails:
            self.assertNotEqual(result.returncode, 0)
            self.assertFalse(list(self.base.glob('*.pkg.tar.zst')))
            return
        self.assertEqual(result.returncode, 0, result.stderr)
        package = Path(result.stdout.strip())
        from tools.verify_release import verify_arch_package
        verify_arch_package(package, self.root, '1.2.3', edition)
        with self.assertRaisesRegex(ValueError, 'package identity'):
            verify_arch_package(package, self.root, '1.2.4', edition)
        payload = subprocess.check_output(['zstd', '-dc', package])
        return tarfile.open(fileobj=io.BytesIO(payload))

    def test_community_layout_and_device_access(self):
        with self.convert(extra=('1.2.3', 'community')) as archive:
            def read(name):
                return archive.extractfile(name).read().decode()

            self.assertTrue(all(m.uid == m.gid == 0 and not m.name.startswith('lib/') for m in archive))
            self.assertIn('pkgname = decklab\n', read('.PKGINFO'))
            self.assertIn('depend = libusb\n', read('.PKGINFO'))
            self.assertIn('depend = libssl.so=3-64\n', read('.PKGINFO'))
            self.assertIn('depend = lz4\n', read('.PKGINFO'))
            self.assertEqual(archive.getmember('etc/sudoers.d').mode, 0o750)
            self.assertEqual(archive.getmember('etc/decklab/decklab.env').mode, 0o600)
            self.assertEqual(json.loads(read('usr/lib/decklab/installation.json'))['package_format'], 'pacman')
            self.assertIn('SupplementaryGroups=uucp', read('usr/lib/systemd/system/decklab-collector.service'))
            rule = read('usr/lib/udev/rules.d/70-decklab-fastboot.rules')
            self.assertEqual(rule, (ROOT / 'packaging/70-decklab-fastboot.rules').read_text()
                             .replace('GROUP="dialout"', 'GROUP="uucp"'))
            hook = read('usr/share/libalpm/hooks/90-decklab-idle.hook')
            for text in ('Target = decklab\n', 'Operation = Upgrade', 'Operation = Remove',
                         'When = PreTransaction', '--pacman-guard', 'AbortOnFail'):
                self.assertIn(text, hook)
            self.assertEqual(read('.INSTALL'), (RECIPE / 'decklab.install').read_text())
            self.assertFalse(any('trust-source' in name for name in archive.getnames()))

    def test_managed_trust_anchor_is_pinned(self):
        cert = synthetic_pem()
        der = subprocess.run(['openssl', 'x509', '-outform', 'DER'], input=cert,
                             check=True, capture_output=True).stdout
        pin = hashlib.sha256(der).hexdigest()
        self.write('DEBIAN/postinst', f"#!/bin/sh\npin='{pin}'\n", 0o755)
        self.write('usr/lib/decklab/update-channel.json', '{}')
        ca = self.app / 'station-root-ca.cer'
        ca.write_bytes(der + b'x')
        self.convert('internal', fails=True)
        ca.write_bytes(der)
        with self.convert('internal') as archive:
            self.assertIn(b'pkgname = decklab-internal\n', archive.extractfile('.PKGINFO').read())
            anchor = 'usr/share/ca-certificates/trust-source/anchors/decklab-station-' + pin + '.crt'
            self.assertEqual(archive.extractfile(anchor).read(), cert)

    def test_reject_wrong_or_incomplete_source(self):
        self.convert(arch='arm64', fails=True)
        self.convert(extra=('1.2.4', 'community'), fails=True)
        self.convert(extra=('1.2.3', 'internal'), fails=True)
        settings = self.app / 'update-channel.json'
        settings.write_text('{}')
        self.convert(fails=True)
        settings.unlink()
        for path in (self.root / 'usr/share/decklab/arch/package.sh',
                     self.root / 'usr/share/decklab/arch/build.sh',
                     self.app / 'decklab-visual-runner', self.app / 'platform-tools/adb',
                     self.app / 'platform-tools/fastboot'):
            with self.subTest(missing=path.name):
                held = self.base / path.name
                path.rename(held)
                self.convert(fails=True)
                held.rename(path)

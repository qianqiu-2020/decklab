import gzip
import hashlib
import io
import json
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile
import unittest
from unittest.mock import patch

from tools import ubuntu_offline_apt as apt


def digest(data):
    return hashlib.sha256(data).hexdigest()


@unittest.skipUnless(shutil.which('dpkg-deb'), 'Debian package tooling is required')
class UbuntuOfflineAPTTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.indices = self.root / 'indices'
        self.packages = self.root / 'packages'
        self.indices.mkdir()
        self.packages.mkdir()
        status = b'Package: fixture-base\nStatus: install ok installed\n'
        (self.root / 'stock-dpkg-status').write_bytes(status)
        baseline = patch.dict(apt.BASELINE, status_sha256=digest(status))
        baseline.start()
        self.addCleanup(baseline.stop)
        self.receipts = self.make_staging()

    def make_staging(self):
        rows = []
        index_rows = []
        for name in sorted(apt.ENGINE_PACKAGES):
            version = '5:29.1.0' if name.startswith('docker-ce') else '2.3.0'
            directory = self.root / 'fixture-package'
            (directory / 'DEBIAN').mkdir(parents=True, exist_ok=True)
            (directory / 'DEBIAN').chmod(0o755)
            (directory / 'DEBIAN/control').write_text(
                f'Package: {name}\nVersion: {version}\nArchitecture: amd64\n'
                'Maintainer: Fixture <fixture@example.test>\nDescription: Testing package\n')
            filename = apt._deb_filename({'package': name, 'version': version, 'architecture': 'amd64'})
            deb = self.packages / filename
            subprocess.run(['dpkg-deb', '--build', '--root-owner-group', str(directory), str(deb)],
                           stdout=subprocess.DEVNULL, check=True)
            checksum = digest(deb.read_bytes())
            size = deb.stat().st_size
            upstream = f'dists/jammy/pool/stable/amd64/{name}_{version.split(":")[-1]}_amd64.deb'
            rows.append({'package': name, 'version': version, 'architecture': 'amd64', 'filename': filename,
                         'signed_index': 'example-0-0_Packages', 'url': apt.DOCKER_BASE + '/' + upstream,
                         'sha256': checksum, 'bytes': size})
            index_rows.append(f'Package: {name}\nVersion: {version}\nArchitecture: amd64\n'
                              f'Filename: {upstream}\nSHA256: {checksum}\nSize: {size}\n')
        rows[0]['acquisition'] = 'https://fixture-mirror.example.test/never-exported'
        releases, signed_hashes = [], {}
        for source_id, source in enumerate(apt.SOURCES):
            release_name = f'example-{source_id}_InRelease'
            (self.indices / release_name).write_text(source['base'])
            packages = {}
            hashes = {}
            for index_id, member in enumerate(source['indices']):
                relative = member.removeprefix(source['inrelease'].removesuffix('InRelease'))
                filename = f'example-{source_id}-{index_id}_Packages'
                content = '\n'.join(index_rows).encode('utf-8') if source_id == 0 else b'\n'
                (self.indices / filename).write_bytes(content)
                packages[relative] = {'filename': filename}
                hashes[relative] = (digest(content), len(content))
            releases.append({'suite': source['suite'], 'inrelease_input': release_name,
                             'packages': packages, 'base': 'https://fixture-mirror.example.test/ubuntu'})
            signed_hashes[(source['base'], source['suite'])] = hashes
        for filename, _, _ in apt.KEYRINGS.values():
            (self.indices / filename).write_bytes(b'prepared fixture keyring')
        (self.root / 'signed-index-receipt.json').write_text(json.dumps(releases))
        (self.root / 'apt-package-receipt.json').write_text(json.dumps(rows))
        (self.root / 'upstream-package-versions.txt').write_text(
            ''.join(f"{row['package']}={row['version']}\n" for row in reversed(rows)))
        validation = patch.object(apt, '_verify_release',
                                  side_effect=lambda release, keyring, origin, suite, home:
                                  signed_hashes[(release.read_text(), suite)])
        validation.start()
        self.addCleanup(validation.stop)
        return rows

    def test_archive_rebuild_matches_and_exposes_public_sources_only(self):
        archive = self.root / 'deps.tar.gz'
        first = apt.build_dependencies(self.root, archive)
        again = self.root / 'again.tar.gz'
        self.assertEqual(first, apt.build_dependencies(self.root, again))
        self.assertEqual(archive.read_bytes(), again.read_bytes())
        destination = self.root / 'unpacked'
        destination.mkdir()
        self.assertEqual(first, apt.inspect_dependencies(archive, destination))
        self.assertEqual(destination.stat().st_mode & 0o777, 0o700)
        self.assertEqual(first['baseline'], apt.BASELINE)
        versions = sorted((destination / apt.VERSIONS).read_text().splitlines())
        self.assertEqual(versions, sorted(f"{row['package']}={row['version']}" for row in self.receipts))
        self.assertTrue((destination / 'indices/archive.ubuntu.com/ubuntu/dists/jammy/InRelease').is_file())
        self.assertTrue((destination / 'indices/security.ubuntu.com/ubuntu/dists/jammy-security/InRelease').is_file())
        self.assertNotIn('fixture-mirror.example.test', (destination / apt.MANIFEST).read_text())
        with self.assertRaisesRegex(ValueError, 'must be empty'):
            apt.inspect_dependencies(archive, destination)

    def test_package_bytes_and_signed_index_tampering_block_build(self):
        archive = self.root / 'deps.tar.gz'
        deb = self.packages / self.receipts[0]['filename']
        original = deb.read_bytes()
        deb.write_bytes(bytes(len(original)))
        with self.assertRaisesRegex(ValueError, 'does not match signed index'):
            apt.build_dependencies(self.root, archive)
        self.assertFalse(archive.exists())
        deb.write_bytes(original)
        index = self.indices / 'example-0-0_Packages'
        with index.open('ab') as handle:
            handle.write(b'\n')
        with self.assertRaisesRegex(ValueError, 'does not match signed Release'):
            apt.build_dependencies(self.root, archive)
        self.assertFalse(archive.exists())

    def test_manifest_and_member_validation_rejects_archive_tricks(self):
        paths, document = apt._staged(self.root)
        manifest = json.dumps(document).encode()
        archive = self.root / 'deps.tar.gz'
        for member, content in (
            (tarfile.TarInfo('../outside'), b'bad'),
            (tarfile.TarInfo(apt.MANIFEST), manifest),
            (tarfile.TarInfo('unexpected'), b'bad'),
            (tarfile.TarInfo(apt.VERSIONS), b'bad'),
        ):
            with self.subTest(member=member.name):
                if member.name == apt.VERSIONS:
                    member.type = tarfile.SYMTYPE
                    member.linkname = '../outside'
                else:
                    member.size = len(content)
                with tarfile.open(archive, 'w:gz', format=tarfile.USTAR_FORMAT) as tar:
                    tar.addfile(apt._tar_info(apt.MANIFEST, len(manifest)), io.BytesIO(manifest))
                    tar.addfile(member, io.BytesIO(content))
                destination = self.root / 'unpacked'
                with self.assertRaisesRegex(ValueError, 'unexpected Ubuntu offline tar member'):
                    apt.inspect_dependencies(archive, destination)
                self.assertFalse(destination.exists())
                self.assertFalse((self.root / 'outside').exists())
        with self.assertRaisesRegex(ValueError, 'duplicate offline manifest key'):
            apt._json(b'{"schema":1,"schema":2}')
        self.assertIn(apt.BASELINE_STATUS, paths)

    def test_missing_or_appended_tar_members_are_rejected(self):
        archive = self.root / 'deps.tar.gz'
        apt.build_dependencies(self.root, archive)
        content = gzip.decompress(archive.read_bytes())
        with self.assertRaisesRegex(ValueError, 'tar trailer'):
            archive.write_bytes(gzip.compress(content + b'new archive content'))
            apt.inspect_dependencies(archive)
        _, document = apt._staged(self.root)
        manifest = json.dumps(document).encode()
        with tarfile.open(archive, 'w:gz', format=tarfile.USTAR_FORMAT) as tar:
            tar.addfile(apt._tar_info(apt.MANIFEST, len(manifest)), io.BytesIO(manifest))
        with self.assertRaisesRegex(ValueError, 'missing Ubuntu offline dependency members'):
            apt.inspect_dependencies(archive)


class UbuntuOfflineSigningTest(unittest.TestCase):
    def test_only_pinned_primary_signer_can_authorize_the_release(self):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory)
            keyring = home / 'prepared.gpg'
            keyring.write_bytes(b'fixture keyring')
            release = home / 'InRelease'
            release.write_bytes(b'fixture Release')
            name = 'stable/binary-amd64/Packages'
            payload = f'Origin: Docker\nSuite: jammy\nArchitectures: amd64\nSHA256:\n {digest(b"")} 0 {name}\n'.encode()
            filename, fingerprint, _ = apt.KEYRINGS[apt.DOCKER_KEYRING]
            ring = apt.DOCKER_KEYRING, keyring
            with patch.dict(apt.KEYRINGS, {apt.DOCKER_KEYRING: (filename, fingerprint, digest(keyring.read_bytes()))}):
                with patch.object(apt.subprocess, 'run', return_value=subprocess.CompletedProcess(
                        [], 0, payload, b'[GNUPG:] VALIDSIG fixture different-primary\n')):
                    with self.assertRaisesRegex(ValueError, 'expected archive key'):
                        apt._verify_release(release, ring, 'Docker', 'jammy', home)
                with patch.object(apt.subprocess, 'run', return_value=subprocess.CompletedProcess(
                        [], 0, payload, f'[GNUPG:] VALIDSIG fixture {fingerprint}\n'.encode())):
                    self.assertEqual(apt._verify_release(release, ring, 'Docker', 'jammy', home),
                                     {name: (digest(b''), 0)})
                    with self.assertRaisesRegex(ValueError, 'unexpected Ubuntu offline Release origin'):
                        apt._verify_release(release, ring, 'Ubuntu', 'jammy', home)

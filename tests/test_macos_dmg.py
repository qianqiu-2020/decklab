"""Offline installer tests. CLT, hdiutil and 7-Zip responses are simulated."""
from contextlib import nullcontext
from hashlib import sha256
import json
from pathlib import Path
import plistlib
import stat
import struct
import subprocess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from zipfile import ZipFile, ZipInfo

from tools import build_macos_dmg as build, check_macos_dmg as check


VERSION = '1.2.3'
MACHO = struct.pack('<IIII', 0xFEEDFACF, 0x0100000C, 0, 2).ljust(64, b'\0')


class MacImageTests(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.pins = self.root / 'pins.json'
        self.pins.write_text(json.dumps({
            'targets': {'darwin-arm64': {'decklab-flash': sha256(b'community').hexdigest(),
                                         'libusb-1.0.dylib': sha256(b'library').hexdigest()}},
            'internal_executors': {'darwin-arm64': sha256(b'internal').hexdigest()},
        }))
        self.mock(build, 'PINS', self.pins)
        self.mock(build, 'run', self.mac_command)
        self.mock(check.shutil, 'which', lambda name: '7zz')
        self.mock(check.subprocess, 'check_output', self.seven_zip)
        self.volume = {}
        for name in build.SOURCES:
            (self.root / name).write_bytes(MACHO)
        (self.root / 'DeckLab.icns').write_bytes(b'icns-fixture')
        self.menu = self.root / 'Menu.zip'
        build.sign(self.root / build.MENU, self.root, build.app_info(VERSION))
        build.zip_menu(self.root / build.MENU, self.menu)

    def mock(self, module, name, value):
        p = patch.object(module, name, value)
        p.start()
        self.addCleanup(p.stop)

    def archive(self, edition, **extra):
        internal = edition == 'internal'
        archive = self.root / 'input' / edition / f'decklab-{VERSION}-macos-arm64-complete.zip'
        archive.parent.mkdir(parents=True, exist_ok=True)
        files = {
            'installation.json': json.dumps(dict(version=VERSION, platform='darwin-arm64',
                                                 profile='macos-complete', titanx_worker=internal,
                                                 offline_updates=not internal)).encode(),
            'release-edition.txt': (edition + '\n').encode(), 'flash/decklab-flash': edition.encode(),
            'decklab': MACHO, 'Install-DeckLab.command': b'i', 'Start-DeckLab.command': b's',
            'Stop-DeckLab.command': b'q', 'flash/libusb-1.0.dylib': b'library',
        }
        if internal:
            files.update(dict.fromkeys(('visual-cases.json', 'release-batch.json', 'legacy-components.json',
                                        'titanx/edge', 'titanx/case-cli', 'titanx/manifest.json',
                                        'update-channel.json', 'station-root-ca.cer'), b'fixture'))
        files.update(extra)
        rows = {name: dict(size=len(data), sha256=sha256(data).hexdigest()) for name, data in files.items()}
        files['bundle-manifest.json'] = json.dumps(dict(schema=1, scope='complete-distribution-files',
                                                       files=rows)).encode()
        with ZipFile(archive, 'w') as z:
            for name, data in files.items():
                entry = ZipInfo('DeckLab/' + name)
                entry.external_attr = (stat.S_IFREG | 0o755) << 16
                z.writestr(entry, data)
        return archive

    def mac_command(self, command, *args):
        if (command, args[0]) == ('/usr/bin/codesign', '--force'):
            root = args[-1] / 'Contents'
            hashes = {file.relative_to(root).as_posix(): dict(hash2=sha256(file.read_bytes()).digest())
                      for file in (root / 'Resources').rglob('*') if file.is_file()}
            inventory = root / '_CodeSignature' / 'CodeResources'
            inventory.parent.mkdir()
            inventory.write_bytes(plistlib.dumps(dict(files2=hashes)))
        elif (command, args[0]) == ('/usr/bin/hdiutil', 'create'):
            self.assertEqual(args[args.index('-format') + 1], 'UDZO')
            source = args[args.index('-srcfolder') + 1]
            self.volume = {'DeckLab/' + file.relative_to(source).as_posix(): file.read_bytes()
                           for file in source.rglob('*') if file.is_file()}
            args[-1].write_bytes(b'fixture')

    def seven_zip(self, args, **kwargs):
        if args[1] == 'x':
            self.assertIn('-so', args)
            return self.volume[args[-1]]
        listing = ('--\nType = Dmg\nPhysical Size = 7\n--\nType = HFS\nWARNINGS:\n'
                   'There are data after the end of archive\nTail Size = 1536\nMethod = HFS+\nCluster Size = 4096\n'
                   '----------\nPath = DeckLab/.HFS+ Private Directory Data\r\nFolder = +\nMode = dr-xr-xr-t\n\n')
        for path, data in self.volume.items():
            mode = '-rwxr-xr-x' if '/MacOS/' in path else '-rw-r--r--'
            listing += f'Path = {path}\nFolder = -\nSize = {len(data)}\nMode = {mode}\n\n'
        return (listing + '\nWarnings: 1\n').encode()

    def image(self, edition='community'):
        archive = self.archive(edition)
        digest = build.digest(archive)
        version, manifest = build.archive_identity(archive, edition, digest)
        output = self.root / 'output' / edition
        with patch.object(build, 'verify_image') as verify:
            result = build.build(self.root, version, archive, digest, edition, output,
                                 manifest, build.source_digest())
            verify.assert_called_once()
        image = output / check.dmg_name(VERSION)
        self.assertEqual(result['sha256'], build.digest(image))
        return image, archive, edition

    def test_both_editions_reuse_menu_and_retain_their_own_zip(self):
        menus = set()
        for edition in ('community', 'internal'):
            image, archive, _ = self.image(edition)
            asset, menu_hash = check.check_dmg(image, archive, edition, archive_sha256=build.digest(archive))
            self.assertEqual(asset, dict(name=image.name, size=image.stat().st_size, sha256=build.digest(image)))
            self.assertEqual(self.volume[check.APP + 'Resources/DeckLab.zip'], archive.read_bytes())
            menus.add(menu_hash)
        self.assertEqual(menus, {build.digest(self.menu)})
        self.assertTrue(build.app_info(VERSION)['LSUIElement'])
        self.assertFalse(build.app_info(VERSION, {})['LSUIElement'])
        self.assertEqual(plistlib.loads(build.localization(False, 'zh-Hans'))['CFBundleDisplayName'], '安装 DeckLab')

    def test_release_host_needs_only_one_disk_image(self):
        from tools.release_inputs import updates
        for edition in ('internal', 'community'):
            image, archive, _ = self.image(edition)
            self.assertEqual(image.name, updates.package_name('darwin', VERSION))
            original = archive.read_bytes()
            archive.unlink()
            asset, _ = check.check_dmg(image, archive, edition, extract_archive=True)
            self.assertEqual(asset['name'], image.name)
            self.assertEqual(archive.read_bytes(), original)
            archive.write_bytes(b'do not overwrite')
            with self.assertRaises(ValueError):
                check.check_dmg(image, archive, edition, extract_archive=True)
            self.assertEqual(archive.read_bytes(), b'do not overwrite')

    def test_approved_hash_channel_private_resources_and_paths(self):
        for edition, other in [('community', 'internal'), ('internal', 'community')]:
            archive = self.archive(edition)
            with self.assertRaises(ValueError):
                build.archive_identity(archive, other, build.digest(archive))
            with self.assertRaises(ValueError):
                build.archive_identity(archive, edition, '0' * 64)
        for filename in ['titanx/case-cli', 'Fleet-Center.json', 'flash/decklab-flash', 'DeckLab',
                         '../escape', 'visual-fixtures/image.png', 'update-channel.json', 'flash/libusb-1.0.dylib']:
            with self.subTest(filename=filename), self.assertRaises(ValueError):
                archive = self.archive('community', **{filename: b'other'})
                build.archive_identity(archive, 'community', build.digest(archive))

    def test_image_rejects_wrong_payload_extra_files_and_source_drift(self):
        args = self.image()
        for name in ('Resources/DeckLab.zip', 'Resources/Menu.zip', 'MacOS/DeckLabInstaller',
                     'Resources/extra', 'Info.plist', 'Resources/en.lproj/InfoPlist.strings',
                     '_CodeSignature/CodeResources'):
            with self.subTest(name=name), patch.dict(self.volume, {check.APP + name: b'wrong'}):
                with self.assertRaises(ValueError):
                    check.check_dmg(*args)
        with self.assertRaises(ValueError):
            check.check_dmg(*args, source_sha256='0' * 64)
        with patch.object(check.shutil, 'which', return_value=None), self.assertRaisesRegex(ValueError, '7z'):
            check.check_dmg(*args)

    def test_menu_files_are_deterministic_and_fail_closed_on_missing_permissions(self):
        fresh = self.root / 'new.zip'
        build.zip_menu(self.root / build.MENU, fresh)
        self.assertEqual(self.menu.read_bytes(), fresh.read_bytes())
        with ZipFile(self.menu) as good, ZipFile(fresh, 'w') as bad:
            for name in good.namelist():
                bad.writestr(name, good.read(name))
        with self.assertRaisesRegex(ValueError, 'mode'):
            check.menu_files(fresh.read_bytes())

    def test_verify_detaches_after_failed_signature(self):
        calls = []

        def reject_signature(command, *args):
            calls.append(args[0])
            if command == '/usr/bin/codesign':
                raise subprocess.CalledProcessError(1, command)

        with patch.object(build, 'run', reject_signature), self.assertRaises(subprocess.CalledProcessError):
            build.verify_image(self.root / 'test.dmg', {})
        self.assertEqual(calls, ['verify', 'attach', '--verify', 'detach'])

    def test_reuse_approved_community_gui_only(self):
        image, _, _ = self.image()
        contents = self.root / 'community' / build.INSTALLER / 'Contents'
        scratch = self.root / 'private'
        scratch.mkdir()
        approved, source = build.digest(image), build.source_digest()
        with patch.object(build, 'mounted_installer', return_value=nullcontext(contents)) as mount:
            with self.assertRaises(ValueError):
                build.reuse_gui(scratch, image, '0' * 64, VERSION, source)
            mount.assert_not_called()
            with self.assertRaises(ValueError):
                build.reuse_gui(scratch, image, approved, VERSION, '0' * 64)
            build.reuse_gui(scratch, image, approved, VERSION, source)
            self.assertEqual({f.name for f in scratch.iterdir()}, {'Menu.zip', 'DeckLab.icns', 'DeckLabInstaller'})
            self.assertEqual((scratch / 'Menu.zip').read_bytes(), self.menu.read_bytes())
            (contents / 'Resources/Menu.zip').write_bytes(b'changed')
            with self.assertRaises(ValueError):
                build.reuse_gui(scratch, image, approved, VERSION, source)
        image, _, _ = self.image('internal')
        contents = self.root / 'internal' / build.INSTALLER / 'Contents'
        with patch.object(build, 'mounted_installer', return_value=nullcontext(contents)), self.assertRaises(ValueError):
            build.reuse_gui(scratch, image, build.digest(image), VERSION, source)


if __name__ == '__main__':
    unittest.main()

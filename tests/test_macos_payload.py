"""Embedded station payload checks using synthetic Apple silicon packages."""

from hashlib import sha256
import json
from pathlib import Path
import struct
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from zipfile import ZipFile

from station_ca_fixture import station_root
from tools import build_macos, macos_cases, macos_flash, macos_install, macos_payload as plan
from tools.release_inputs import __version__, updates


SOURCE = 'https://updates.example.test/repository/fixtures/workstation'
MACHO = struct.pack('<IIII', 0xFEEDFACF, 0x0100000C, 0, 2).ljust(64, b'\0')


class MacPayloadTests(unittest.TestCase):
    def setUp(self):
        directory = TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.archive = self.root / plan.archive_name(__version__)
        private = self.root / 'pinned' / 'macos'
        private.mkdir(parents=True)
        (private / 'manifest.json').write_text(json.dumps(
            {'targets': {'darwin-arm64': {'decklab-flash': sha256(MACHO + b'public').hexdigest(),
                                         'libusb-1.0.dylib': sha256(b'fixture').hexdigest()}},
             'internal_executors': {'darwin-arm64': sha256(MACHO).hexdigest()}}), encoding='utf-8')
        pins = patch.object(macos_flash, 'COMPONENTS', private.parent)
        pins.start()
        self.addCleanup(pins.stop)

    def bundle(self, *, internal=True, online=True, version=__version__, program=MACHO, executor=MACHO, importer=None,
               library=b'fixture'):
        with TemporaryDirectory(dir=self.root) as directory:
            root = Path(directory)
            files = {*build_macos.EXECUTABLES, *macos_install.LAUNCHERS, *build_macos.FLASH_FILES,
                     *build_macos.PLATFORM_PROGRAMS, *build_macos.driver_files(), *macos_cases.PUBLIC,
                     'platform-tools/NOTICE.txt', 'platform-tools/source.properties',
                     build_macos.DESKTOP, 'desktop-worker/runtime-manifest.json',
                     'desktop-worker/_internal/desktop-runtime/freerdp/runtime-manifest.json',
                     'desktop-worker/_internal/desktop-runtime/freerdp/libdecklab-freerdp.dylib',
                     'CHANGELOG.md', 'index.html', 'static/app.js', 'mcp-catalog.json', 'installation.json'}
            if internal:
                files |= macos_cases.WORKER | macos_cases.TEAM
            if importer is not None:
                files.add(macos_flash.IMPORTER)
            programs = build_macos.executables(dict.fromkeys(files))
            for name in files:
                path = root / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(MACHO if name in programs else b'fixture')
                path.chmod(0o755 if name in programs else 0o644)
            (root / 'decklab').write_bytes(program)
            (root / macos_flash.PROGRAM).write_bytes(executor)
            (root / macos_flash.LIBRARY).write_bytes(library)
            if importer is not None:
                (root / macos_flash.IMPORTER).write_bytes(importer)
            (root / 'installation.json').write_text(json.dumps(dict(profile='macos-complete', platform='darwin-arm64',
                version=version, titanx_worker=internal, offline_updates=not online)), encoding='utf-8')
            build_macos.stage_release(root, complete=True, internal=internal,
                                      nexus_update_base=SOURCE if online else None, nexus_update_ca=None,
                                      fleet_center_url=None, fleet_center_ca=None,
                                      station_root_ca=station_root(self.root) if internal else None)
            build_macos.package(root, self.archive)

    def invoke(self, *, archive=None, source=SOURCE):
        return plan.check_archive(archive or self.archive, source)

    def test_release_pair_separates_channels_and_checks_shared_executables(self):
        cfg = self.root / 'config'
        cfg.mkdir()
        updates.write_packaged_update_channel(cfg, SOURCE, None)
        folders = {edition: self.root / edition for edition in ('community', 'internal')}
        for directory in folders.values():
            directory.mkdir()
        name = self.archive.name
        self.archive = folders['community'] / name
        self.bundle(internal=False, online=False, executor=MACHO + b'public')
        self.archive = folders['internal'] / name
        with patch(__name__ + '.SOURCE', SOURCE + '/macos'):
            self.bundle()
        with self.assertRaisesRegex(ValueError, 'update source differs'):
            plan.inspect_pair(folders, __version__, cfg, {})
        self.bundle()
        private = self.archive.read_bytes()
        self.archive = folders['community'] / name
        assets, identity = plan.inspect_pair(folders, __version__, cfg, {})
        self.assertEqual(assets['internal']['sha256'], sha256(private).hexdigest())
        self.assertNotEqual(assets['internal'], assets['community'])
        self.assertTrue(plan.valid_digest(identity))
        with self.assertRaisesRegex(ValueError, 'reviewed public source'):
            plan.inspect_pair(folders, __version__, cfg, {'static/app.js': '0' * 64})
        self.bundle(internal=False, online=False, executor=MACHO + b'public', program=MACHO + b'other')
        with self.assertRaisesRegex(ValueError, 'Shared macOS'):
            plan.inspect_pair(folders, __version__, cfg, {})
        self.bundle(internal=False, online=False)
        with self.assertRaisesRegex(ValueError, 'reviewed community'):
            plan.inspect_pair(folders, __version__, cfg, {})
        self.archive.write_bytes(private)
        with self.assertRaisesRegex(ValueError, 'community package'):
            plan.inspect_pair(folders, __version__, cfg, {})

    def test_stale_usb_library_rejected_even_with_a_matching_inventory(self):
        self.bundle(library=b'old')
        with self.assertRaisesRegex(ValueError, 'USB library'):
            self.invoke()

    def test_optional_importer_requires_pinned_apple_executable(self):
        with patch.object(macos_flash, 'importer_digest', return_value=sha256(MACHO).hexdigest()):
            self.bundle(importer=MACHO + b'changed')
            with self.assertRaisesRegex(ValueError, 'image importer'):
                self.invoke()
            self.bundle(importer=MACHO)
            self.invoke()
        wrong = MACHO[:4] + struct.pack('<I', 0x01000007) + MACHO[8:]
        with patch.object(macos_flash, 'importer_digest', return_value=sha256(wrong).hexdigest()):
            self.bundle(importer=wrong)
            with self.assertRaisesRegex(ValueError, 'Apple silicon executable'):
                self.invoke()

    def test_rejects_wrong_source_edition_profile_version_and_program(self):
        for options, expected in (
                ({'version': '0.0.1'}, 'this checkout'),
                ({'internal': False, 'online': False}, 'complete package resources'),
                ({'online': False}, 'online internal'),
                ({'program': MACHO[:4] + struct.pack('<I', 0x01000007) + MACHO[8:]}, 'Apple silicon executable'),
                ({'executor': MACHO + b'changed'}, 'reviewed internal input'),
        ):
            with self.subTest(options=list(options)):
                self.bundle(**options)
                with self.assertRaisesRegex(ValueError, expected):
                    self.invoke()
        self.bundle()
        with self.assertRaisesRegex(ValueError, 'different|differs'):
            self.invoke(source=SOURCE + '/other')
        preview = self.root / f'decklab-{__version__}-macos-arm64-preview.zip'
        self.archive.rename(preview)
        with self.assertRaisesRegex(ValueError, 'complete ZIP'):
            self.invoke(archive=preview)

    def test_manifest_and_payload_integrity_even_if_archive_uses_expected_name(self):
        self.bundle()
        original = self.archive.with_name('original.zip')
        self.archive.rename(original)
        with ZipFile(original) as source, ZipFile(self.archive, 'w') as altered:
            for member in source.infolist():
                data = source.read(member)
                altered.writestr(member, b'tampered' if member.filename == 'DeckLab/static/app.js' else data)
        with self.assertRaisesRegex(ValueError, 'Unexpected macOS archive content'):
            self.invoke()


if __name__ == '__main__':
    unittest.main()

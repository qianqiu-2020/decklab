"""Offline update plan checks using synthetic Apple silicon packages."""

import argparse
import copy
from hashlib import sha256
import json
from pathlib import Path
import struct
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from zipfile import ZipFile

from tools import build_macos, macos_cases, macos_flash, macos_install, macos_update_manifest as plan
from tools.release_inputs import __version__, updates


SOURCE = 'https://updates.example.test/repository/fixtures/workstation'
MACHO = struct.pack('<IIII', 0xFEEDFACF, 0x0100000C, 0, 2).ljust(64, b'\0')


class MacUpdateManifestTests(unittest.TestCase):
    def setUp(self):
        directory = TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.output = self.root / 'plan'
        self.archive = self.root / plan.installer_name(__version__)
        self.latest = self.output / 'latest.json'
        self.versioned = self.output / f'v{__version__}' / 'release.json'
        self.history = self.versioned.with_name('changelog.json')
        self.baseline = self.root / 'previous.json'
        private = self.root / 'pinned' / 'macos'
        private.mkdir(parents=True)
        (private / 'manifest.json').write_text(json.dumps(
            {'targets': {'darwin-arm64': {'decklab-flash': sha256(MACHO + b'public').hexdigest()}},
             'internal_executors': {'darwin-arm64': sha256(MACHO).hexdigest()}}), encoding='utf-8')
        pins = patch.object(macos_flash, 'COMPONENTS', private.parent)
        pins.start()
        self.addCleanup(pins.stop)

    def bundle(self, *, internal=True, online=True, version=__version__, program=MACHO, executor=MACHO, importer=None):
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
            if importer is not None:
                (root / macos_flash.IMPORTER).write_bytes(importer)
            (root / 'installation.json').write_text(json.dumps(dict(profile='macos-complete', platform='darwin-arm64',
                version=version, titanx_worker=internal, offline_updates=not online)), encoding='utf-8')
            build_macos.stage_release(root, complete=True, internal=internal,
                                      nexus_update_base=SOURCE if online else None, nexus_update_ca=None,
                                      fleet_center_url=None, fleet_center_ca=None)
            build_macos.package(root, self.archive)

    def invoke(self, action='generate', **overrides):
        args = dict(action=action, archive=self.archive, source=SOURCE, output=self.output,
                    previous=None, notes=None, changelog=None)
        return plan.process(argparse.Namespace(**{**args, **overrides}))

    def write_baseline(self, document):
        self.baseline.write_text(json.dumps(document), encoding='utf-8')

    def test_release_pair_separates_channels_and_checks_shared_executables(self):
        cfg = self.root / 'config'
        cfg.mkdir()
        updates.write_packaged_update_channel(cfg, SOURCE, None)
        folders = {edition: self.root / edition for edition in ('community', 'internal')}
        for directory in folders.values():
            directory.mkdir()
        name = self.archive.name
        self.archive = folders['internal'] / name
        with patch(__name__ + '.SOURCE', SOURCE + '/macos'):
            self.bundle()
        private = self.archive.read_bytes()
        self.archive = folders['community'] / name
        self.bundle(internal=False, online=False, executor=MACHO + b'public')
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

    def test_independent_plan_with_exact_archive_and_idempotent_verify(self):
        self.bundle()
        current = self.invoke()
        self.assertEqual(self.latest.read_bytes(), self.versioned.read_bytes())
        self.assertEqual(set(current['packages']), {'darwin'})
        asset = current['packages']['darwin']
        self.assertEqual(asset, dict(name=self.archive.name, size=self.archive.stat().st_size,
                                     sha256=sha256(self.archive.read_bytes()).hexdigest()))
        self.assertNotIn(SOURCE, self.latest.read_text(encoding='utf-8'))
        self.assertNotIn('changelog_sha256', current)
        self.assertFalse(self.history.exists())
        self.assertEqual(self.invoke('verify', previous=self.latest), current)
        with self.assertRaises(FileExistsError):
            self.invoke(previous=self.latest)
        self.versioned.write_bytes(b'{}')
        with self.assertRaisesRegex(ValueError, 'do not match'):
            self.invoke('verify')

    def test_changelog_has_shared_format_and_is_bound_to_this_version(self):
        self.bundle()
        changelog = self.root / 'explicit-history.md'
        body = f'## [{__version__}] - 2026-01-02\n\n- New\n\n## [0.0.1] - 2026-01-01\n\n- Prior'
        changelog.write_text('## [Unreleased]\n\n- Future\n\n' + body +
                             '\n\n[0.0.1]: https://example.test/old\n', encoding='utf-8')
        current = self.invoke(changelog=changelog)
        self.assertEqual(current['notes'], '')
        recorded = self.history.read_bytes()
        self.assertEqual(json.loads(recorded), {'schema': 1, 'version': __version__, 'changelog': body})
        self.assertEqual(current['changelog_sha256'], sha256(recorded).hexdigest())
        self.assertNotIn(body, self.latest.read_text(encoding='utf-8'))
        self.assertEqual(self.latest.read_bytes(), self.versioned.read_bytes())
        self.assertEqual(self.invoke('verify', previous=self.latest, changelog=changelog), current)
        changelog.write_bytes(changelog.read_bytes().replace(b'\n', b'\r\n'))
        self.assertEqual(self.invoke('verify', changelog=changelog), current)
        with self.assertRaisesRegex(ValueError, 'do not match'):
            self.invoke('verify')
        self.history.write_bytes(recorded + b' ')
        with self.assertRaisesRegex(ValueError, 'changelog.json'):
            self.invoke('verify', changelog=changelog)
        self.history.write_bytes(recorded)

        self.write_baseline(current)
        changelog.write_text(body.replace('- New', '- Changed'), encoding='utf-8')
        other = self.root / 'next-plan'
        with self.assertRaisesRegex(ValueError, 'different manifest'):
            self.invoke(previous=self.baseline, output=other, changelog=changelog)
        self.assertFalse(other.exists())
        previous = copy.deepcopy(current)
        del previous['changelog_sha256']
        previous['version'] = '0.0.1'
        previous['packages']['darwin']['name'] = plan.installer_name(previous['version'])
        self.write_baseline(previous)
        self.invoke(previous=self.baseline, output=other, changelog=changelog)

    def test_changelog_rejects_invalid_current_section_and_over_limit(self):
        self.bundle()
        changelog = self.root / 'explicit-history.md'
        heading = f'## [{__version__}] - 2026-01-02\n\n'
        for text, expected in (
                ('## [Unreleased]\n\n- Future', 'exactly one section'),
                (heading + '- New\n\n' + heading + '- Duplicate', 'exactly one section'),
                (heading + ' ', 'release notes are empty'),
                (heading + 'x' * (512 * 1024), 'exceeds the updater read limit'),
        ):
            with self.subTest(expected=expected):
                changelog.write_text(text, encoding='utf-8')
                with self.assertRaisesRegex(ValueError, expected):
                    self.invoke(changelog=changelog)
                self.assertFalse(self.output.exists())

    def test_previous_must_be_older_or_identical_and_exclusively_mac(self):
        self.bundle()
        current = self.invoke()
        other = self.root / 'next-plan'
        for updates_to_previous, expected in (
                ({'version': '999999.0.0'}, 'newer release'),
                ({'notes': 'changed'}, 'different manifest'),
                ({'channel_sha256': '0' * 64}, 'different update source'),
                ({'edition': 'community'}, 'independent internal'),
                ({'components': {}}, 'independent internal'),
                ({'packages': {**current['packages'], 'linux': {}}}, 'independent internal'),
                ({'packages': {'darwin': {**current['packages']['darwin'], 'sha256': '0' * 64}}}, 'different manifest'),
        ):
            with self.subTest(change=list(updates_to_previous)):
                previous = {**copy.deepcopy(current), **updates_to_previous}
                if 'version' in updates_to_previous:
                    previous['packages']['darwin']['name'] = plan.installer_name(previous['version'])
                self.write_baseline(previous)
                with self.assertRaisesRegex(ValueError, expected):
                    self.invoke(previous=self.baseline, output=other)
                self.assertFalse(other.exists())
                self.assertEqual(json.loads(self.baseline.read_bytes()), previous)
        previous = copy.deepcopy(current)
        previous['version'] = '0.0.1'
        previous['packages']['darwin']['name'] = plan.installer_name(previous['version'])
        self.write_baseline(previous)
        self.assertEqual(self.invoke(previous=self.baseline, output=other), current)

    def test_private_dmg_is_an_installer_only_and_does_not_replace_zip_updates(self):
        self.bundle()
        image = self.archive.with_suffix('.dmg')
        asset = {'name': image.name, 'size': 19, 'sha256': 'c' * 64}
        with patch('tools.check_macos_dmg.check_dmg', return_value=(asset, 'a' * 64)) as checker:
            current = self.invoke(dmg=image)
            checksum = sha256(self.archive.read_bytes()).hexdigest()
            checker.assert_called_once_with(image, self.archive, 'internal', archive_sha256=checksum)
            self.assertEqual(self.invoke('verify', dmg=image), current)
        self.assertEqual(current['default_installers'], {'darwin': asset})
        self.assertEqual(current['packages']['darwin']['name'], self.archive.name)
        self.assertEqual(current['packages']['darwin']['sha256'], checksum)
        self.assertEqual(set(current['packages']), {'darwin'})
        previous = dict(current, version='1.2.3', packages={'darwin': dict(
            current['packages']['darwin'], name=plan.installer_name('1.2.3'))})
        previous.pop('default_installers')
        plan.check_previous(previous, current)
        plan.check_previous(current, current)
        bare = {key: row for key, row in current.items() if key != 'default_installers'}
        with self.assertRaisesRegex(ValueError, 'different manifest'):
            plan.check_previous(bare, current)
        with self.assertRaisesRegex(ValueError, 'different manifest'):
            plan.check_previous(current, bare)
        for wrong in (None, {}, {'linux': asset}, {'darwin': dict(asset, name='other.dmg')},
                      {'darwin': dict(asset, sha256=checksum)}, {'darwin': dict(asset, size=True)}):
            with self.subTest(wrong=wrong), self.assertRaisesRegex(ValueError, 'DMG metadata'):
                plan.check_previous(dict(previous, default_installers=wrong), current)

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
        self.assertFalse(self.output.exists())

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
        self.assertFalse(self.output.exists())


if __name__ == '__main__':
    unittest.main()

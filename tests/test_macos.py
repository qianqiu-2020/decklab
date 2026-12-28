"""Offline macOS packaging checks. No macOS hardware or devices are opened."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import struct
import subprocess
import tempfile
import unittest
from unittest.mock import patch
from zipfile import ZipFile

from station_ca_fixture import station_root
from tools import build_macos, build_native_gateway, build_terminal_worker, bundle_manifest
from tools.check_macos_binaries import check_commands
from tools import macos_cases, macos_flash, macos_install, prepare_pgzip
from tools.rapidgzip.importer import build_importer
from tools.release_inputs import fleet_defaults, station_defaults, updates


class MacPackageTests(unittest.TestCase):
    def test_importer_build_excludes_hardware_from_its_private_copy(self):
        with tempfile.TemporaryDirectory() as temporary:
            work = Path(temporary)
            source = work / 'src'
            transport = source / 'internal' / 'transport'
            transport.mkdir(parents=True)
            (source / 'cmd').mkdir()
            for name in ('go.mod', 'go.sum'):
                (source / name).touch()
            driver = transport / 'usb_decklab_darwin.go'
            driver.write_text('package transport\n')
            stub = transport / 'usb_stub.go'
            constraint = '//go:build !windows && !linux && !darwin && !libusb\n'
            stub.write_text(constraint)
            with patch.object(build_importer.subprocess, 'run'):
                tree = build_importer.macos_module(source, work / 'build', {})
                copy = tree / 'internal' / 'transport'
                self.assertEqual((copy / stub.name).read_text(), '//go:build !windows && !linux && !libusb\n')
                self.assertFalse((copy / driver.name).exists())
                self.assertEqual(stub.read_text(), constraint)
                self.assertTrue(driver.is_file())
                stub.write_text('//go:build !windows\n')
                with self.assertRaises(ValueError):
                    build_importer.macos_module(source, work / 'changed', {})

    def test_reviewed_gzip_reader_handles_only_member_trailers(self):
        marker = prepare_pgzip.TRAILER
        snippet = f'\n\t{marker}\n\t\treturn err\n\t}}\n\t\t{marker}\n\t\t\treturn err\n\t\t}}\n'.encode()
        with self.assertRaises(ValueError):
            prepare_pgzip.strict_reader(snippet)
        with patch.object(prepare_pgzip, 'READER_SHA256', hashlib.sha256(snippet).hexdigest()):
            self.assertEqual(prepare_pgzip.strict_reader(snippet).count('io.ErrUnexpectedEOF'), 2)
        unexpected = snippet + snippet
        with patch.object(prepare_pgzip, 'READER_SHA256', hashlib.sha256(unexpected).hexdigest()):
            with self.assertRaises(ValueError):
                prepare_pgzip.strict_reader(unexpected)

    def test_gzip_build_rejects_replaced_module(self):
        for bad in ({'Replace': {}}, {'Version': 'v1.2.5'}, {'Path': 'elsewhere'}):
            info = dict({'Path': prepare_pgzip.MODULE, 'Version': 'v1.2.6'}, **bad)
            with patch.object(prepare_pgzip.subprocess, 'check_output', return_value=json.dumps(info)):
                with self.assertRaises(ValueError):
                    prepare_pgzip.prepare()

    def test_native_apple_deployment_and_linked_libraries(self):
        version = "Load command 1\n cmd LC_BUILD_VERSION\n platform 1\n minos 14.0\n"
        identity = "Load command 2\n cmd LC_ID_DYLIB\n name @loader_path/private.dylib (offset 24)\n"
        dependency = "Load command 3\n cmd LC_LOAD_DYLIB\n name /usr/lib/libSystem.B.dylib (offset 24)\n"
        check_commands(version + identity + dependency, 14)
        for invalid in (version.replace('14.0', '14.1'), version.replace('platform 1', 'platform 2'),
                        dependency, version * 2, version + dependency.replace('/usr/lib', '/opt'),
                        version + dependency.replace('LOAD_', 'LOAD_WEAK_').replace('/usr/lib', '@rpath')):
            with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                check_commands(invalid, 14)
        with self.assertRaises(ValueError):
            check_commands(version, 12)

    def test_macho_cpu_and_filetype(self):
        with tempfile.TemporaryDirectory() as directory:
            exe = Path(directory) / 'decklab'
            platform = 'darwin-arm64'
            header = struct.pack('<IIII', 0xFEEDFACF, 0x0100000C, 0, 2).ljust(64, b'\0')
            exe.write_bytes(header)
            build_native_gateway.verify_binary(exe, platform)
            for other in ('windows-amd64', 'linux-amd64', 'darwin-amd64'):
                with self.assertRaises(ValueError):
                    build_native_gateway.verify_binary(exe, other)
            for bad in (header[:16], header[:12] + struct.pack('<I', 6) + header[16:],
                        header[:4] + struct.pack('<I', 0x01000007) + header[8:],
                        b'MZ' + header[2:], b'\x7fELF' + header[4:]):
                exe.write_bytes(bad)
                with self.assertRaises(ValueError):
                    build_native_gateway.verify_binary(exe, platform)

    def test_mac_targets_only_apple_silicon(self):
        self.assertEqual(build_macos.PLATFORMS, ('darwin-arm64',))
        for targets in (build_native_gateway.TARGETS, build_terminal_worker.PLATFORMS):
            self.assertEqual({t for t in targets if t.startswith('darwin-')}, {'darwin-arm64'})
        manifest = json.loads((macos_flash.COMPONENTS / 'macos/manifest.json').read_bytes())
        self.assertEqual(set(manifest['targets']), {'darwin-arm64'})
        with self.assertRaisesRegex(ValueError, 'Unsupported macOS USB'):
            macos_flash.publish('unused', Path('unused'), 'darwin-amd64')

    def test_complete_requires_all_inputs_and_explicit_edition(self):
        inputs = dict(flash_components='flash', desktop_worker='desktop', case_components='runner')
        options = dict(platform='darwin-arm64', output='unused', terminal_worker='terminal')
        for name in inputs:
            partial = {key: value for key, value in inputs.items() if key != name}
            with self.subTest(missing=name), self.assertRaisesRegex(ValueError, 'complete workstation'):
                build_macos.build(**options, **partial, complete=True)
        for extra in (dict(internal=True), dict(case_components='runner'), dict(desktop_worker='desktop')):
            with self.subTest(extra=extra), self.assertRaisesRegex(ValueError, 'require --complete'):
                build_macos.build(**options, **extra)
        pins = json.loads((macos_flash.COMPONENTS / 'macos/manifest.json').read_bytes())
        self.assertEqual({'darwin-arm64'}, set(pins['internal_executors']))
        self.assertNotEqual(pins['internal_executors']['darwin-arm64'],
                            pins['targets']['darwin-arm64']['decklab-flash'])

    def test_center_and_update_source_require_explicit_internal_package(self):
        options = dict(platform='darwin-arm64', output='unused', terminal_worker='terminal')
        complete = dict(complete=True, flash_components='flash', desktop_worker='desktop', case_components='runner')
        for profile in ({}, dict(flash_components='flash'), complete):
            for field in ('fleet_center_url', 'fleet_center_ca', 'nexus_update_base', 'nexus_update_ca', 'station_defaults'):
                with self.subTest(profile=profile, field=field), self.assertRaisesRegex(ValueError, '--internal'):
                    build_macos.build(**options, **profile, **{field: 'unused'})
        for bad in (dict(fleet_center_url='https://center.example.test/path'), dict(fleet_center_ca='missing'),
                    dict(nexus_update_base='https://mirror.example.test'), dict(nexus_update_ca='missing')):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                build_macos.build(**options, **complete, internal=True, **bad)

    @staticmethod
    def complete_files():
        return {*macos_install.LAUNCHERS, 'CHANGELOG.md', 'installation.json',
                *macos_cases.PUBLIC, *build_macos.driver_files(), build_macos.DESKTOP,
                'desktop-worker/runtime-manifest.json', *build_macos.PLATFORM_PROGRAMS,
                'platform-tools/NOTICE.txt', 'platform-tools/source.properties',
                'desktop-worker/_internal/desktop-runtime/freerdp/libdecklab-freerdp.dylib',
                'desktop-worker/_internal/desktop-runtime/freerdp/runtime-manifest.json'}

    def test_complete_bundle_rejects_missing_components_and_partial_team_tools(self):
        # All three profiles have deterministic executable bits. In particular
        # no desktop dylib, package data or driver archive is an entry point.
        entrypoints = {*build_macos.EXECUTABLES, macos_flash.PROGRAM, *macos_install.LAUNCHERS,
                       *build_macos.PLATFORM_PROGRAMS, build_macos.DESKTOP, macos_cases.RUNNER}
        components = self.complete_files()
        public = {*build_macos.EXECUTABLES, *build_macos.FLASH_FILES, *components}
        self.assertEqual(set(build_macos.executables(dict.fromkeys(public))), entrypoints)
        extra = macos_cases.WORKER | macos_cases.TEAM
        team = public | extra
        self.assertEqual(set(build_macos.executables(dict.fromkeys(team))),
                         entrypoints | set(macos_cases.PROGRAMS))
        for item in components | extra | build_macos.FLASH_FILES:
            with self.subTest(missing=item), self.assertRaises(ValueError):
                build_macos.executables(dict.fromkeys(team - {item}))
        for item in extra:
            with self.subTest(orphan=item), self.assertRaises(ValueError):
                build_macos.executables(dict.fromkeys({*build_macos.EXECUTABLES, item}))
        for item in (*build_macos.PRIVATE_DEFAULTS, fleet_defaults.CONFIG_FILE.upper(), 'static/fleet-center.json'):
            for files in (set(build_macos.EXECUTABLES), public):
                with self.subTest(unexpected=item), self.assertRaisesRegex(ValueError, 'release settings'):
                    build_macos.executables(dict.fromkeys(files | {item}))
        for item in (station_defaults.FILENAME.upper(), 'static/' + station_defaults.FILENAME):
            with self.subTest(unexpected=item), self.assertRaisesRegex(ValueError, 'release settings'):
                build_macos.executables(dict.fromkeys(team | {item}))

    def test_internal_defaults_only_come_from_explicit_validated_input(self):
        opts = dict(complete=True, internal=True, nexus_update_base=None, nexus_update_ca=None,
                    fleet_center_url=None, fleet_center_ca=None)
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, {
                station_defaults.TITANX_URL: 'https://unused.example.test',
                station_defaults.TITANX_BROKER: 'ssl://unused.example.test:8883'}):
            root = Path(tmp)
            opts['station_root_ca'] = station_root(root)
            destination = root / station_defaults.FILENAME
            build_macos.stage_release(root, **opts)
            self.assertFalse(destination.exists())
            source = root / 'input.json'
            for values in ({'DECKLAB_BIND': '127.0.0.1'},
                           {station_defaults.MODEL_URL: 'https://example.test/?key=example'},
                           {station_defaults.TITANX_BROKER: 'ssl://user@example.test:8883'}):
                source.write_text(json.dumps(values))
                with self.subTest(field=list(values)), self.assertRaises(ValueError):
                    build_macos.stage_release(root, station_defaults=source, **opts)
                self.assertFalse(destination.exists())

    @unittest.skipUnless(os.name == 'posix' and shutil.which('openssl'), 'Unix modes and a temporary CA required')
    def test_mac_packaged_defaults_and_manifest(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            ca, key = tmp / 'ca.pem', tmp / 'key.pem'
            subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                            '-keyout', str(key), '-out', str(ca), '-subj', '/CN=example.test'],
                           check=True, capture_output=True)
            center = 'https://center.example.test'
            mirror = 'https://mirror.example.test/repository/releases/workstation'
            defaults = {station_defaults.MODEL_URL: 'https://model.example.test/v1',
                        station_defaults.IMAGE_BROWSE: 'https://images.example.test/',
                        station_defaults.TITANX_URL: 'https://cases.example.test',
                        station_defaults.TITANX_BROKER: 'ssl://broker.example.test:8883'}
            source = tmp / 'defaults.json'
            source.write_text(json.dumps(defaults))
            for internal, url, nexus in [(False, None, None), (True, None, None), (True, center, None),
                                         (True, None, mirror), (True, center, mirror)]:
                with self.subTest(internal=internal, url=url, nexus=nexus), tempfile.TemporaryDirectory() as stage:
                    root = Path(stage)
                    names = self.complete_files() | set(build_macos.EXECUTABLES) | build_macos.FLASH_FILES
                    if internal:
                        names |= macos_cases.WORKER | macos_cases.TEAM
                    for name in names:
                        file = root / name
                        file.parent.mkdir(parents=True, exist_ok=True)
                        file.write_bytes(b'fixture')
                        file.chmod(0o755)
                    metadata = dict(profile='macos-complete', platform='darwin-arm64',
                                    titanx_worker=internal, offline_updates=not nexus)
                    (root / 'installation.json').write_text(json.dumps(metadata))
                    build_macos.stage_release(root, complete=True, internal=internal, fleet_center_url=url,
                                              fleet_center_ca=ca if url else None, nexus_update_base=nexus,
                                              nexus_update_ca=ca if nexus else None,
                                              station_root_ca=ca if internal and not (url and nexus) else None,
                                              station_defaults=source if internal else None)
                    archive = build_macos.package(root, tmp / 'out.zip')
                    with ZipFile(archive) as z:
                        files = json.loads(z.read('DeckLab/' + bundle_manifest.NAME))['files']
                        self.assertIn(updates.EDITION_FILE, files)
                        self.assertEqual(fleet_defaults.CONFIG_FILE in files, bool(url))
                        self.assertEqual(updates.UPDATE_CHANNEL in files, bool(nexus))
                        self.assertEqual(updates.NEXUS_CA_FILE in files, bool(nexus))
                        self.assertEqual(station_defaults.FILENAME in files, internal)
                        self.assertEqual(build_macos.station_ca.FILENAME in files, internal)
                        if internal:
                            self.assertEqual(json.loads(z.read('DeckLab/' + station_defaults.FILENAME)), defaults)
                        self.assertNotIn('key.pem', files)
                    self.assertEqual(fleet_defaults.deployment_center(root, {}),
                                     (url, ca.read_text()) if url else ('', None))
                    if nexus:
                        self.assertEqual(updates.packaged_update_channel(root), {'nexus_base': nexus, 'nexus_ca': True})
                    if internal:
                        target = root / station_defaults.FILENAME
                        target.write_text('{"DECKLAB_TITANX_API_URL":"invalid"}')
                        with self.assertRaisesRegex(ValueError, 'TitanX'):
                            build_macos.package(root, archive)
                        target.write_text(json.dumps(defaults))
                    metadata['titanx_worker'] = not internal
                    (root / 'installation.json').write_text(json.dumps(metadata))
                    with self.assertRaisesRegex(ValueError, 'edition'):
                        build_macos.package(root, archive)

    @unittest.skipUnless(os.name == "posix", "Unix permission bits required")
    def test_archive_integrity_permissions_and_failed_rebuild(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / 'source with spaces'
            for name in build_macos.EXECUTABLES:
                p = root / name
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_bytes(b'dummy executable')
                p.chmod(0o755)
            archive = Path(directory) / 'preview.zip'
            build_macos.package(root, archive)
            original = archive.read_bytes()
            os.utime(root / 'decklab', (1560000000, 1560000000))
            build_macos.package(root, archive)
            self.assertEqual(archive.read_bytes(), original)
            with ZipFile(archive) as z:
                manifest = json.loads(z.read('DeckLab/' + bundle_manifest.NAME))
                self.assertIn('decklabctl', manifest['files'])
                self.assertEqual(manifest['files']['decklab']['kind'], 'native')
                self.assertEqual(manifest['files']['terminal-worker/decklab-terminal-worker']['kind'], 'native')
            modified = archive.with_name('modified.zip')
            with ZipFile(archive) as original_zip, ZipFile(modified, 'w') as changed:
                for entry in original_zip.infolist():
                    data = original_zip.read(entry)
                    changed.writestr(entry, b'changed' if entry.filename == 'DeckLab/decklab' else data)
            with self.assertRaisesRegex(ValueError, 'Unexpected macOS archive content'):
                build_macos.verify_archive(modified, manifest)
            (root / 'decklabctl').chmod(0o644)
            with self.assertRaisesRegex(ValueError, 'Missing execute permission'):
                build_macos.package(root, archive)
            self.assertEqual(archive.read_bytes(), original)
            (root / 'decklabctl').unlink()
            with self.assertRaisesRegex(ValueError, 'Incomplete macOS archive'):
                build_macos.package(root, archive)
            self.assertEqual(archive.read_bytes(), original)

    def test_reject_unrelated_or_ambiguous_inputs(self):
        for options in [dict(platform='linux-arm64', terminal_worker='worker'),
                        dict(platform='darwin-arm64'),
                        dict(platform='darwin-amd64', terminal_worker='worker'),
                        dict(platform='darwin-arm64', terminal_worker='worker', xterm_go='source')]:
            with self.assertRaises(ValueError):
                build_macos.build(output=Path('unused'), **options)

    @unittest.skipUnless(os.name == "posix", "Unix permission bits required")
    def test_usb_inputs_are_pinned_and_separate_from_the_serial_preview(self):
        with tempfile.TemporaryDirectory() as directory:
            temp = Path(directory)
            stage = temp / 'bundle'
            for name in build_macos.EXECUTABLES:
                exe = stage / name
                exe.parent.mkdir(parents=True, exist_ok=True)
                exe.write_bytes(b'fixture')
                exe.chmod(0o755)
            platform = 'darwin-arm64'
            cpu = build_native_gateway.TARGETS[platform]
            components = temp / 'components'
            inputs = temp / 'inputs'
            upstream = macos_flash.COMPONENTS
            (components / 'macos').mkdir(parents=True)
            (components / 'linux-amd64').mkdir()
            (inputs / platform).mkdir(parents=True)
            (inputs / 'notices').mkdir()
            shutil.copytree(upstream / 'common/flash-loaders', components / 'common/flash-loaders')
            manifest = json.loads((upstream / 'macos/manifest.json').read_bytes())
            for name in manifest['libusb']['build_files']:
                shutil.copyfile(upstream / 'macos' / name, components / 'macos' / name)
            community = json.loads((upstream / 'linux-amd64/manifest.json').read_bytes())
            name = Path(manifest['libusb']['source']).name
            (inputs / name).write_bytes(b'source')
            manifest['libusb']['sha256'] = hashlib.sha256(b'source').hexdigest()
            for key, row in community['notices']['files'].items():
                (inputs / 'notices' / key).write_bytes(key.encode())
                row['sha256'] = hashlib.sha256(key.encode()).hexdigest()
            (components / 'linux-amd64/manifest.json').write_text(json.dumps(community))
            pins = manifest['targets'][platform]

            def component(relative, kind):
                header = struct.pack('<IIII', 0xFEEDFACF, cpu, 0, kind).ljust(64, b'\0')
                key = Path(relative).name
                (inputs / platform / key).write_bytes(header)
                pins[key] = hashlib.sha256(header).hexdigest()
                (components / 'macos/manifest.json').write_text(json.dumps(manifest))

            component(macos_flash.PROGRAM, 2)
            component(macos_flash.LIBRARY, 6)
            with patch.object(macos_flash, 'COMPONENTS', components):
                with self.assertRaisesRegex(ValueError, 'digest'):
                    macos_flash.publish(inputs, temp, platform, internal=True)
                shutil.rmtree(temp / 'flash')
                macos_flash.publish(inputs, stage, platform)
                archive = build_macos.package(stage, temp / 'usb.zip')
                with ZipFile(archive) as z:
                    files = json.loads(z.read('DeckLab/' + bundle_manifest.NAME))['files']
                    for key in (macos_flash.LIBRARY, macos_flash.PROGRAM):
                        self.assertEqual(files[key]['kind'], 'native')
                        self.assertEqual(files[key]['sha256'], pins[Path(key).name])
                        mode = z.getinfo('DeckLab/' + key).external_attr >> 16
                        self.assertEqual(bool(mode & 0o111), key == macos_flash.PROGRAM)
                    loaders = json.loads(z.read('DeckLab/flash-loaders/manifest.json'))
                    self.assertEqual(set(loaders['families']), {'k1', 'k3'})
                    self.assertEqual(z.read('DeckLab/flash-third-party/' + name), b'source')
                    for filename, digest in manifest['libusb']['build_files'].items():
                        data = z.read('DeckLab/flash-third-party/' + filename)
                        self.assertEqual(hashlib.sha256(data).hexdigest(), digest)
                    self.assertIn(b'darwin-hotplug.patch', z.read('DeckLab/flash-third-party/libusb-SOURCE.txt'))
                self.assertNotIn(macos_flash.IMPORTER, files)
                component(macos_flash.IMPORTER, 2)
                (temp / 'bad').mkdir()
                (temp / 'accelerated').mkdir()
                with self.assertRaisesRegex(ValueError, 'digest'):
                    macos_flash.publish(inputs, temp / 'bad', platform)
                sibling = temp / 'accelerated'
                with patch.object(macos_flash, 'importer_digest', return_value=pins['decklab-import']):
                    macos_flash.publish(inputs, sibling, platform)
                self.assertTrue((sibling / macos_flash.IMPORTER).stat().st_mode & 0o100)
                self.assertIn(macos_flash.IMPORTER, build_macos.executables(bundle_manifest.files(sibling)))
                self.assertEqual(bundle_manifest.files(sibling)[macos_flash.IMPORTER]['kind'], 'native')
                component(macos_flash.IMPORTER, 6)
                (temp / 'wrong-type').mkdir()
                with patch.object(macos_flash, 'importer_digest', return_value=pins['decklab-import']):
                    with self.assertRaisesRegex(ValueError, 'type or CPU'):
                        macos_flash.publish(inputs, temp / 'wrong-type', platform)
                importer = inputs / platform / 'decklab-import'
                importer.unlink()
                importer.symlink_to('decklab-flash')
                (temp / 'linked').mkdir()
                with self.assertRaisesRegex(ValueError, 'non-symlink'):
                    macos_flash.publish(inputs, temp / 'linked', platform)
                importer.unlink()
                (stage / macos_flash.LIBRARY).unlink()
                with self.assertRaisesRegex(ValueError, 'Incomplete macOS USB'):
                    build_macos.package(stage, archive)
                (inputs / platform / 'decklab-flash').write_bytes(b'changed')
                with self.assertRaisesRegex(ValueError, 'digest'):
                    macos_flash.publish(inputs, temp, platform)
                shutil.rmtree(temp / 'flash')
                component(macos_flash.PROGRAM, 6)
                with self.assertRaisesRegex(ValueError, 'type or CPU'):
                    macos_flash.publish(inputs, temp, platform)
                shutil.rmtree(temp / 'flash')
                component(macos_flash.PROGRAM, 2)
                component(macos_flash.LIBRARY, 2)
                with self.assertRaisesRegex(ValueError, 'type or CPU'):
                    macos_flash.publish(inputs, temp, platform)
                shutil.rmtree(temp / 'flash')
                component(macos_flash.LIBRARY, 6)
                (components / 'common/flash-loaders/COPYING.txt').write_bytes(b'changed')
                with self.assertRaisesRegex(ValueError, 'loader inventory'):
                    macos_flash.publish(inputs, temp, platform)

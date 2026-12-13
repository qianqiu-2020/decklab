import hashlib
import json
from pathlib import Path
import tarfile
from tempfile import TemporaryDirectory
import unittest
from zipfile import ZipFile

from tools.release_inputs import __version__, titanx_component, updates
from tools.build_windows_titanx import build as build_titanx_archive


def fixture_pe(marker):
    return b'MZ' + b'\0' * 58 + b'\x40\0\0\0PE\0\0\x64\x86' + marker


def stage_test_inputs(source, edge=None):
    source.mkdir()
    (source / 'edge.exe').write_bytes(edge or fixture_pe(b'fixture Edge'))
    (source / 'case-cli.exe').write_bytes(fixture_pe(b'fixture case-cli'))
    binary = source / 'fixture-bin'
    binary.write_bytes(fixture_pe(b'fixture shell dependency'))
    shell = source / 'shell.tar.bz2'
    with tarfile.open(shell, 'w:bz2') as stream:
        for name in sorted(titanx_component.SHELL_FILES):
            stream.add(binary, arcname=name.removeprefix('shell/'))
    binary.unlink()
    (source / 'manifest.json').write_text(json.dumps({path.name: hashlib.sha256(path.read_bytes()).hexdigest()
                                                     for path in source.iterdir()}))


class WindowsTitanXTests(unittest.TestCase):
    def test_complete_upgrade_uses_the_verified_predecessor_worker(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            resources = root / '_internal'
            resources.mkdir()
            updates.write_packaged_update_channel(resources, 'https://updates.example.test/repository/software/decklab')
            (root / 'installation.json').write_text('{"profile":"complete"}')
            (root / 'package-version.txt').write_text('1.19.153')
            worker = root / titanx_component.BUNDLED_DIRECTORY
            worker.mkdir()
            edge = worker / titanx_component.EDGE
            edge.write_bytes(fixture_pe(b'preserved Edge'))
            self.assertIsNone(titanx_component.installed(root, '1.19.153'))
            manifest = titanx_component.package_header('1.19.152')
            manifest['files'] = {titanx_component.EDGE: hashlib.sha256(edge.read_bytes()).hexdigest()}
            (worker / titanx_component.MANIFEST).write_text(json.dumps(manifest))
            self.assertEqual(titanx_component.installed(root, '1.19.153'), edge)
            (root / 'package-version.txt').write_text('1.19.151')
            self.assertIsNone(titanx_component.installed(root, '1.19.151'))
            (root / 'package-version.txt').write_text('1.19.153')
            updates.write_packaged_update_channel(resources)
            self.assertIsNone(titanx_component.installed(root, '1.19.153'))

    def test_addon_build_pins_inputs_and_readback_requires_a_matching_internal_station(self):
        with TemporaryDirectory() as directory:
            area = Path(directory)
            source = area / 'reviewed'
            edge = fixture_pe(b'fixture Edge')
            stage_test_inputs(source, edge)
            version = __version__
            archive = build_titanx_archive(source, area, version)
            digest = hashlib.sha256(archive.read_bytes()).hexdigest()
            self.assertEqual(hashlib.sha256(build_titanx_archive(source, area, version).read_bytes()).hexdigest(), digest)
            root = area / '工位'
            resources = root / '_internal'
            resources.mkdir(parents=True)
            (root / 'installation.json').write_text('{"profile":"station"}')
            (root / 'package-version.txt').write_text(version)
            updates.write_packaged_update_channel(resources)
            stage = root / titanx_component.DIRECTORY
            with self.assertRaisesRegex(ValueError, 'SHA-256'):
                titanx_component.inspect_archive(archive, version, sha256='0' * 64, stage=stage)
            with self.assertRaisesRegex(ValueError, '版本'):
                titanx_component.inspect_archive(archive, '0.0.1', sha256=digest, stage=stage)
            self.assertFalse(stage.exists())
            titanx_component.inspect_archive(archive, version, sha256=digest, stage=stage)
            self.assertEqual((stage / titanx_component.EDGE).read_bytes(), edge)
            self.assertEqual((stage / titanx_component.CLI).read_bytes(), (source / 'case-cli.exe').read_bytes())
            self.assertIsNone(titanx_component.installed(root, version))
            updates.write_packaged_update_channel(resources, 'https://updates.example.test/repository/software/decklab')
            self.assertEqual(titanx_component.installed(root, version), stage / titanx_component.EDGE)
            self.assertIsNone(titanx_component.installed(root, '100.2.3'))
            (root / 'installation.json').write_text('{"profile":"complete","titanx_worker":true}')
            self.assertIsNone(titanx_component.installed(root, version))
            (source / 'edge.exe').write_bytes(fixture_pe(b'changed'))
            with self.assertRaisesRegex(ValueError, 'reviewed bundle digest'):
                build_titanx_archive(source, area, version)
            self.assertEqual(hashlib.sha256(archive.read_bytes()).hexdigest(), digest)

    def test_addon_rejects_escaping_or_conflicting_members_before_extraction(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            archive = root / 'fixture.zip'
            version = __version__
            for extra in ('shell/etc/../untrusted.exe', 'EDGE.EXE', 'shell/etc/NUL.txt', 'data/registry.sqlite3'):
                with self.subTest(extra=extra), ZipFile(archive, 'w') as bundle:
                    contents = {name: b'MZ fixture' for name in
                                (titanx_component.EDGE, titanx_component.CLI, *titanx_component.SHELL_FILES)}
                    contents[extra] = b'untrusted'
                    manifest = titanx_component.package_header(version)
                    manifest['files'] = {name: hashlib.sha256(data).hexdigest() for name, data in contents.items()}
                    bundle.writestr(titanx_component.MANIFEST, json.dumps(manifest))
                    for name, data in contents.items():
                        bundle.writestr(name, data)
                with self.assertRaises(ValueError):
                    titanx_component.inspect_archive(archive, version, stage=root / 'extracted')
                self.assertFalse((root / 'extracted').exists())

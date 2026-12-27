"""Offline macOS packaging checks. No macOS hardware or devices are opened."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import struct
import tempfile
import unittest
from unittest.mock import patch
from zipfile import ZipFile

from tools import build_macos, build_native_gateway, build_terminal_worker, bundle_manifest, macos_flash


class MacPackageTests(unittest.TestCase):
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

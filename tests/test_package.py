"""Extract the deb and run it against an empty fake serial directory, never install it."""
from contextlib import redirect_stdout
import io
import hashlib
import json
import os
from pathlib import Path
import shutil
import socket
import struct
import subprocess
import tempfile
import time
import unittest
from unittest import mock
from urllib.error import HTTPError, URLError
from urllib.request import Request, build_opener, urlopen

from decklab_core.storage import Store
from decklab_core import __version__
from tools.build_deb import ROOT, WEB_AGENT_MODULES, agent_build_id, build, collector_build_id, flash_executor_metadata, flash_notice_files
from tools import build_linux_mcp as mcp_builder
from tools.build_deb import stage_desktop_runtime
from tools.build_native_gateway import build as build_native_gateway
from tools.build_native_gateway import verify_gateway
from tools.verify_release import verify_frontend_components
from test_linux_mcp_runtime import prepare_desktop_runtime_fixture
from test_native_gateway import package_gateway_fixture

SOURCE_ROOT = Path(__file__).resolve().parents[1]


def gateway_inventory(extracted):
    return json.loads((extracted / 'usr/share/doc/decklab/mcp-gateway/inventory.json').read_text())


@unittest.skipUnless(shutil.which('dpkg-deb'), 'requires dpkg-deb')
class PackageTests(unittest.TestCase):
    def setUp(self):
        builder = mock.patch('tools.build_deb.build_gateway', side_effect=package_gateway_fixture)
        builder.start()
        self.addCleanup(builder.stop)
    def test_legacy_preinstall_uses_dpkg_inventory_even_when_channel_file_was_lost(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            db = root / 'var/lib/dpkg'
            (db / 'info').mkdir(parents=True)
            (db / 'status').write_text('Package: decklab\nStatus: install ok installed\nArchitecture: all\n'
                                       'Version: 1.0.0\nMaintainer: Test <test@example.test>\nDescription: fixture\n')
            env = dict(os.environ, DPKG_ADMINDIR=str(db), DPKG_ROOT=str(root),
                       DECKLAB_RESTART_MARKER=str(root / 'restart'), DECKLAB_AGENT_RESTART_MARKER=str(root / 'agent'))
            previous_files = db / 'info/decklab.list'
            for previous in ('community', 'internal'):
                paths = ['/usr/lib/decklab/decklabctl.py']
                if previous == 'internal':
                    paths.append('/usr/lib/decklab/update-channel.json')
                previous_files.write_text('\n'.join(paths) + '\n')
                for incoming in ('community', 'internal'):
                    script = root / 'preinst'
                    script.write_text((ROOT / 'packaging/preinst').read_text().replace('@RELEASE_EDITION@', incoming))
                    result = subprocess.run(['sh', script, 'upgrade', '1.0.0'], env=env, capture_output=True)
                    with self.subTest(previous=previous, incoming=incoming):
                        self.assertEqual(result.returncode == 0, previous == incoming, result.stderr)

    def prepare_runtime_fixture(self, root, desktop=True):
        # Package layout tests use an inert ELF header. Real frozen worker and
        # license validation run in the clean Ubuntu installation gate.
        runtime = root / 'runtime'
        runtime.mkdir()
        executable = runtime / mcp_builder.EXECUTABLE
        executable.write_bytes(b'\x7fELF\x02\x01' + bytes(12) + struct.pack('<H', 62))
        executable.chmod(0o755)
        (runtime / 'third-party').mkdir()
        (runtime / 'third-party/inventory.json').write_text('{"schema": 1}')
        target = runtime / '_internal/decklab_core'
        target.mkdir(parents=True)
        for name in mcp_builder.TARGET_SCRIPTS:
            shutil.copyfile(SOURCE_ROOT / 'decklab_core' / name, target / name)
        if desktop:
            prepare_desktop_runtime_fixture(runtime / mcp_builder.DESKTOP_RUNTIME)
        manifest = {
            'schema': 2, 'role': 'desktop-worker', 'architecture': 'amd64', 'elf_machine': 62,
            'executable': mcp_builder.EXECUTABLE, 'python_version': '3.12.16',
            'build_platform': {'os': 'ubuntu', 'version': '22.04', 'glibc': '2.35', 'machine': 'x86_64'},
            'requirements_sha256': mcp_builder.sha256(mcp_builder.LOCK),
            'source_files': {name: mcp_builder.sha256(SOURCE_ROOT / name) for name in mcp_builder.SOURCES},
            'notices': 'third-party/inventory.json', 'files': mcp_builder.runtime_files(runtime)}
        (runtime / 'runtime-manifest.json').write_text(json.dumps(manifest))
        return runtime

    def test_internal_station_separates_titanx_payload_and_preserves_an_existing_install(self):
        from test_flash_loaders import FlashLoaderTests
        from tools.verify_release import inspect_linux_titanx

        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            runtime = self.prepare_runtime_fixture(root)
            elf = b'\x7fELF\x02\x01' + bytes(12) + struct.pack('<H', 62)
            executor = root / 'decklab-flash'
            executor.write_bytes(elf)
            notices = root / 'notices'
            notices.mkdir()
            (notices / 'LICENSE').write_text('flash component fixture')
            loaders = FlashLoaderTests().bundle(root / 'loaders').parent
            workers = root / 'workers'
            workers.mkdir()
            (workers / 'edge').write_bytes(elf + b'decklab-bundled-case-cli '
                                        b'developer-edge/internal/decklab.(*Binder).startDiscoveryScan')
            (workers / 'case-cli').write_bytes(elf + b'CASE_CLI_BOARD_ENDPOINT')
            manifest = {name: hashlib.sha256((workers / name).read_bytes()).hexdigest()
                        for name in ('edge', 'case-cli')}
            (workers / 'manifest.json').write_text(json.dumps(manifest))
            version = '1.90.1'
            with mock.patch.object(mcp_builder, 'notice_module'):
                options = {'complete': True, 'runtime': runtime, 'flash_executor': executor,
                           'flash_notices': notices, 'flash_loaders': loaders, 'titanx_tools': workers,
                           'nexus_update_base': 'https://updates.example.test/repository/software/decklab'}
                complete = build(root / 'dist', version, **options)
                station = build(root / 'dist', version, separate_desktop=True, **options)
                retention = build(root / 'upgrade', version, **{**options, 'titanx_tools': None})

            addon = station.with_name(f'decklab-titanx_{version}_amd64.deb')
            for package, mode, embedded in ((complete, 'embedded', True), (station, 'separate', False)):
                extracted = root / mode
                subprocess.run(['dpkg-deb', '-x', package, extracted], check=True)
                code = extracted / 'usr/lib/decklab'
                info = json.loads((code / 'installation.json').read_text())
                self.assertEqual((info['titanx_delivery'], info['titanx_worker']), (mode, embedded))
                self.assertEqual(info['terminal_audit_default'], 'per-board-fresh')
                self.assertEqual(info['registry_owner_default'], 'go')
                self.assertEqual((code / '.collector-build-id').read_text().strip(),
                                 collector_build_id(fresh_board_audit=True, gateway_inventory=gateway_inventory(extracted)))
                self.assertEqual((extracted / 'usr/libexec/decklab/titanx/edge').is_file(), embedded)
                self.assertEqual((extracted / 'lib/systemd/system/decklab-titanx.service').is_file(), embedded)
                dependencies = subprocess.check_output(['dpkg-deb', '-f', package, 'Depends'], text=True)
                self.assertEqual('adb' in {item.strip() for item in dependencies.split(',')}, embedded)
            inspect_linux_titanx(addon, version, 'internal')
            with self.assertRaisesRegex(ValueError, 'requires an internal station'):
                inspect_linux_titanx(addon, version, 'community')
            dependencies = subprocess.check_output(['dpkg-deb', '-f', addon, 'Depends'], text=True)
            self.assertIn(f'decklab-station-internal (= {version})', dependencies)
            self.assertIn('adb', {item.strip() for item in dependencies.split(',')})

            installed = root / 'embedded'
            config = installed / 'var/lib/decklab-workbench/fixture.json'
            config.parent.mkdir(parents=True)
            config.write_bytes(b'{"test": "retained"}\n')
            admin = root / 'dpkg-admin'
            admin.mkdir()
            status = admin / 'status'
            current = ('Package: decklab-station\nStatus: install ok installed\nArchitecture: amd64\n'
                       'Version: 1.90.0\nDeckLab-Edition: internal\nDescription: fixture\n\n')
            status.write_text(current)
            control = root / 'station-control'
            subprocess.run(['dpkg-deb', '-e', station, control], check=True)
            env = dict(os.environ, DPKG_ADMINDIR=str(admin), DPKG_ROOT=str(installed),
                       DPKG_MAINTSCRIPT_PACKAGE='decklab-station',
                       DECKLAB_RESTART_MARKER=str(root / 'restart'), DECKLAB_AGENT_RESTART_MARKER=str(root / 'agent'))
            command = ['sh', control / 'preinst', 'upgrade', '1.90.0']
            blocked = subprocess.run(command, env=env, capture_output=True, text=True)
            self.assertEqual(blocked.returncode, 1)
            self.assertIn('matching decklab-titanx component', blocked.stderr)
            status.write_text(current + 'Package: decklab-titanx\nStatus: install ok unpacked\nArchitecture: amd64\n'
                              f'Version: {version}\nDeckLab-Edition: internal\nDescription: fixture\n')
            subprocess.run(command, env=env, check=True)
            self.assertEqual(config.read_bytes(), b'{"test": "retained"}\n')

            # The previous main package owned both executables. Preinst must
            # verify them before dpkg drops its old file list.
            info_dir = admin / 'info'
            info_dir.mkdir()
            (info_dir / 'decklab.list').write_text('/usr/libexec/decklab/titanx/edge\n'
                                                  '/usr/libexec/decklab/titanx/case-cli\n')
            status.write_text(current.replace('decklab-station', 'decklab'))
            retained_control = root / 'retained-control'
            subprocess.run(['dpkg-deb', '-e', retention, retained_control], check=True)
            command[1] = retained_control / 'preinst'
            env['DPKG_MAINTSCRIPT_PACKAGE'] = 'decklab'
            retained = installed / 'var/lib/decklab-titanx-runtime'
            packaged = installed / 'usr/libexec/decklab/titanx'
            original = (packaged / 'edge').read_bytes()
            (packaged / 'edge').write_bytes(b'tampered')
            result = subprocess.run(command, env=env, capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0, result.stderr)
            self.assertIn('differs from its package manifest', result.stderr)
            self.assertFalse(retained.exists())
            (packaged / 'edge').write_bytes(original)
            subprocess.run(command, env=env, check=True)
            subprocess.run(command, env=env, check=True)
            for name in manifest:
                self.assertEqual(hashlib.sha256((retained / name).read_bytes()).hexdigest(), manifest[name])
            self.assertEqual(config.read_bytes(), b'{"test": "retained"}\n')

    def test_desktop_package_hardlinks_only_matching_library_bytes_and_modes(self):
        with tempfile.TemporaryDirectory() as temporary:
            source = Path(temporary) / 'source'
            destination = Path(temporary) / 'stage'
            for folder, content, mode in [('a', b'same', 0o755), ('b', b'same', 0o755),
                                          ('c', b'other', 0o755), ('d', b'same', 0o644)]:
                directory = source / '_internal' / folder
                directory.mkdir(parents=True)
                library = directory / 'example.so.1'
                library.write_bytes(content)
                library.chmod(mode)
                (directory / 'config.json').write_text('{}')
            inventory = mcp_builder.runtime_files(source)
            stage_desktop_runtime(source, destination, inventory)
            self.assertEqual(mcp_builder.runtime_files(destination), inventory)
            installed = destination / '_internal'
            lib = installed / 'a/example.so.1'
            self.assertTrue(lib.samefile(installed / 'b/example.so.1'))
            self.assertFalse(lib.samefile(installed / 'c/example.so.1'))
            self.assertFalse(lib.samefile(installed / 'd/example.so.1'))
            self.assertFalse((installed / 'a/config.json').samefile(installed / 'b/config.json'))

    def test_complete_x64_package_rejects_missing_desktop_sdk(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            runtime = self.prepare_runtime_fixture(root, desktop=False)
            with mock.patch.object(mcp_builder, 'notice_module'), \
                    self.assertRaisesRegex(ValueError, 'Complete x64 installation requires the prepared desktop SDK'):
                build(root / 'dist', __version__, runtime=runtime, complete=True)

    def test_complete_package_preserves_the_validated_desktop_sdk(self):
        from test_flash_loaders import FlashLoaderTests
        from tools.package_desktop_runtime import validate
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            runtime = self.prepare_runtime_fixture(root)
            executor = root / 'decklab-flash'
            executor.write_bytes(b'\x7fELF\x02\x01' + bytes(12) + struct.pack('<H', 62))
            notices = root / 'notices'
            notices.mkdir()
            (notices / 'LICENSE').write_text('private flash component fixture')
            loaders = FlashLoaderTests().bundle(root / 'loaders').parent
            with mock.patch.object(mcp_builder, 'notice_module'):
                package = build(root / 'dist', __version__, runtime=runtime, complete=True,
                    flash_executor=executor, flash_notices=notices, flash_loaders=loaders)
            extracted = root / 'extracted'
            subprocess.run(['dpkg-deb', '--extract', str(package), str(extracted)], check=True,
                           stdout=subprocess.DEVNULL)
            installed = extracted / 'usr/lib/decklab'
            self.assertEqual(json.loads((installed / 'installation.json').read_text())['profile'], 'complete')
            self.assertIs(gateway_inventory(extracted)['station_registry'], True)
            self.assertEqual(validate(installed / 'mcp-runtime' / mcp_builder.DESKTOP_RUNTIME, 'linux-amd64'),
                validate(runtime / mcp_builder.DESKTOP_RUNTIME, 'linux-amd64'))
            mcp_builder.check_target_scripts(installed / 'mcp-runtime', installed / 'decklab_core')

            with mock.patch.object(mcp_builder, 'notice_module'):
                station = build(root / 'dist', __version__, runtime=runtime, complete=True,
                    flash_executor=executor, flash_notices=notices, flash_loaders=loaders,
                    separate_desktop=True)
            base = root / 'station-root'
            subprocess.run(['dpkg-deb', '-x', station, base], check=True)
            code = base / 'usr/lib/decklab'
            self.assertFalse((code / 'mcp-runtime').exists())
            self.assertTrue((code / 'decklab-mcp-gateway').is_file())
            self.assertIs(gateway_inventory(base)['station_registry'], True)
            self.assertTrue((base / 'usr/libexec/decklab/decklab-flash').is_file())
            self.assertTrue((code / 'flash-loaders/manifest.json').is_file())
            self.assertEqual(subprocess.check_output(['dpkg-deb', '-f', station, 'Package'], text=True).strip(),
                             'decklab-station')
            addon = station.with_name(f'decklab-desktop_{__version__}_amd64.deb')
            dependencies = subprocess.check_output(['dpkg-deb', '-f', addon, 'Depends'], text=True)
            self.assertIn(f'decklab-station-community (= {__version__})', dependencies)
            subprocess.run(['dpkg-deb', '-x', addon, base], check=True)
            mcp_builder.check_target_scripts(code / 'mcp-runtime', code / 'decklab_core')

    def test_packaging_requires_prepared_runtime(self):
        with tempfile.TemporaryDirectory() as temporary:
            with self.assertRaisesRegex(ValueError, 'Prepared desktop runtime is required'):
                build(Path(temporary) / 'dist', __version__, runtime=Path(temporary) / 'missing')

    def test_desktop_vendor_tree_is_packaged_unchanged_and_zip_imports_without_site_packages(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            runtime = self.prepare_runtime_fixture(root)
            with mock.patch.object(mcp_builder, 'notice_module'):
                package = build(root / 'dist', __version__, runtime=runtime)
            extracted = root / 'extract'
            subprocess.run(['dpkg-deb', '--extract', str(package), str(extracted)], check=True,
                           stdout=subprocess.DEVNULL)
            code = extracted / 'usr/lib/decklab'
            verify_frontend_components(code)
            for tree in ('novnc', 'python', 'preact'):
                original = SOURCE_ROOT / 'vendor' / tree
                installed = code / 'vendor' / tree
                expected = {path.relative_to(original) for path in original.rglob('*') if path.is_file()}
                self.assertEqual(expected, {path.relative_to(installed) for path in installed.rglob('*') if path.is_file()})
                for name in expected:
                    self.assertEqual((installed / name).read_bytes(), (original / name).read_bytes(), str(name))
            result = subprocess.run([os.sys.executable, '-S', '-c',
                'from decklab_core.websocket_io import _protocol_modules; p,e=_protocol_modules(); '
                'import h11,sys; assert p.__version__=="1.3.2" and h11.__version__=="0.16.0"; '
                'assert ".whl/" in p.__file__.replace(chr(92),"/"); assert "mcp" not in sys.modules'],
                cwd=code, capture_output=True, text=True, timeout=10)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn('ZIP importer', (extracted / 'usr/share/doc/decklab/THIRD_PARTY.md').read_text())

    def test_optional_flash_executor_is_packaged_with_dependency_digest_and_inert_example(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            runtime = self.prepare_runtime_fixture(root)
            executor = root / 'decklab-flash'
            executor.write_bytes(b'\x7fELF\x02\x01' + bytes(12) + struct.pack('<H', 62) + b'not-executed-fixture')
            notices = root / 'notices'
            notices.mkdir()
            (notices / 'LICENSE').write_text('fixture upstream notice')
            with mock.patch.object(mcp_builder, 'notice_module'):
                package = build(root / 'dist', '1.7.5~local1', runtime=runtime,
                                flash_executor=executor, flash_notices=notices)
            extracted, control = root / 'extract', root / 'control'
            subprocess.run(['dpkg-deb', '--extract', str(package), str(extracted)], check=True)
            subprocess.run(['dpkg-deb', '--control', str(package), str(control)], check=True)
            binary = extracted / 'usr/libexec/decklab/decklab-flash'
            self.assertEqual(binary.read_bytes(), executor.read_bytes())
            self.assertEqual(binary.stat().st_mode & 0o777, 0o755)
            dependencies = (control / 'control').read_text()
            for name in ('libusb-1.0-0', 'udev', 'libstdc++6', 'libgcc-s1', 'e2fsprogs',
                         'device-tree-compiler', 'initramfs-tools-core', 'lz4', 'zstd'):
                self.assertIn(', ' + name, dependencies)
            rule = (extracted / 'lib/udev/rules.d/70-decklab-fastboot.rules').read_text()
            self.assertIn('ATTR{idVendor}=="361c"', rule)
            self.assertIn('ENV{ID_USB_INTERFACES}=="*:ff4203:*"', rule)
            self.assertIn('GROUP="dialout", MODE="0660"', rule)
            self.assertNotIn('0666', rule)
            metadata = json.loads((extracted / 'usr/share/doc/decklab/flash-executor.json').read_text())
            self.assertEqual(metadata['sha256'], hashlib.sha256(executor.read_bytes()).hexdigest())
            self.assertEqual(metadata['size'], executor.stat().st_size)
            self.assertEqual(metadata['architecture'], 'amd64')
            self.assertNotIn(str(root), json.dumps(metadata))
            self.assertEqual((extracted / 'usr/share/doc/decklab/flash-third-party/LICENSE').read_text(),
                             'fixture upstream notice')
            self.assertEqual(metadata['notices'], flash_notice_files(notices))
            example = json.loads((extracted / 'usr/share/doc/decklab/examples/flash.json').read_text())
            self.assertEqual(list(example['boards']), ['YOUR-REGISTERED-BOARD-SERIAL'])
            self.assertEqual(example['boards']['YOUR-REGISTERED-BOARD-SERIAL']['flash']['argv'],
                             ['/usr/libexec/decklab/decklab-flash'])
            environment = (extracted / 'etc/decklab/decklab.env').read_text()
            self.assertFalse(any(line.startswith('DECKLAB_FLASH=') for line in environment.splitlines()))

    def test_optional_flash_executor_rejects_wrong_architecture_links_and_non_elf(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            executor = root / 'wrong-machine'
            executor.write_bytes(b'\x7fELF\x02\x01' + bytes(12) + struct.pack('<H', 183))
            with self.assertRaisesRegex(ValueError, 'architecture differs'):
                flash_executor_metadata(executor, 'amd64')
            alias = root / 'alias'
            alias.symlink_to(executor)
            with self.assertRaisesRegex(ValueError, 'non-symlink'):
                flash_executor_metadata(alias, 'arm64')
            executor.write_bytes(b'#!/bin/sh\necho unsafe\n')
            with self.assertRaisesRegex(ValueError, 'architecture differs'):
                flash_executor_metadata(executor, 'amd64')

    def test_flash_notices_reject_links(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            (root / 'LICENSE').write_text('notice')
            (root / 'alias').symlink_to(root / 'LICENSE')
            with self.assertRaisesRegex(ValueError, 'links or special'):
                flash_notice_files(root)

    def test_native_terminal_package_omits_node_scripts_and_dependency(self):
        def stage_worker_fixture(_bundle, destination, _platform):
            destination.mkdir()
            (destination / 'source.json').write_text('{}')

        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            runtime = self.prepare_runtime_fixture(root)
            with mock.patch('tools.build_deb.stage_worker', side_effect=stage_worker_fixture), \
                    mock.patch.object(mcp_builder, 'notice_module'):
                package = build(root / 'dist', '1.7.5~local1', runtime=runtime,
                                terminal_worker=root / 'native', local_fast=True)
            extracted = root / 'extract'
            subprocess.run(['dpkg-deb', '--extract', str(package), str(extracted)], check=True)
            dependencies = subprocess.check_output(['dpkg-deb', '--field', str(package), 'Depends'], text=True)
            code = extracted / 'usr/lib/decklab'
            self.assertNotIn('nodejs', dependencies)
            metadata = json.loads((code / 'installation.json').read_text())
            self.assertNotIn('terminal_audit_default', metadata)
            self.assertNotIn('registry_owner_default', metadata)
            self.assertFalse((code / 'decklab_core/terminal_worker.js').exists())
            self.assertFalse((code / 'decklab_core/terminal_snapshot.js').exists())
            self.assertTrue((code / 'terminal-worker/source.json').is_file())
            self.assertTrue((code / 'vendor/xterm.js').is_file())

    def test_collector_build_id_ignores_control_but_tracks_collector(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            (root / 'decklab_core').mkdir()
            (root / 'packaging').mkdir()
            for name in WEB_AGENT_MODULES | {'__init__.py', 'admin.py', 'control_server.py', 'mcp_host.py', 'version.py',
                                             'collector_server.py', 'desktop_proxy.py', 'desktop.py', 'board_cases.py'}:
                (root / 'decklab_core' / name).write_text(name)
            unit = root / 'packaging/decklab-collector.service'
            unit.write_text('collector unit')
            station_adb = root / 'native/mcp-gateway/internal/stationadb'
            station_adb.mkdir(parents=True)
            native = station_adb / 'terminal.go'
            native.write_text('collector-owned Go transport')
            gateway = root / 'native/mcp-gateway'
            worker_sources = []
            for directory in ('stationentry', 'stationowner', 'stationdriver', 'stationflash',
                              'redfish', 'spacemitbmc', 'modbusrtu', 'strictjson'):
                module = gateway / 'internal' / directory / 'worker.go'
                module.parent.mkdir()
                module.write_text(directory)
                worker_sources.append(module)
            go_sum = gateway / 'go.sum'
            go_sum.write_text('pinned dependency')
            worker_sources.append(go_sum)
            for name in ('main.go', 'registry-slice.mod', 'registry-slice.sum'):
                source = gateway / name
                source.write_text(name)
                worker_sources.append(source)
            original = collector_build_id(root)
            worker_manifest = root / 'terminal-worker.json'
            worker_manifest.write_text('first terminal worker')
            first_worker = collector_build_id(root, terminal_worker_manifest=worker_manifest)
            self.assertNotEqual(first_worker, original)
            self.assertNotEqual(collector_build_id(root, terminal_worker_manifest=worker_manifest,
                                                   fresh_board_audit=True), first_worker)
            node_worker = root / 'decklab_core/terminal_worker.js'
            node_worker.write_text('legacy terminal worker')
            self.assertNotEqual(collector_build_id(root), original)
            self.assertEqual(collector_build_id(root, terminal_worker_manifest=worker_manifest), first_worker)
            node_worker.unlink()
            decoder = root / 'static/serial-progress.js'
            decoder.parent.mkdir()
            decoder.write_text('legacy terminal decoder')
            self.assertNotEqual(collector_build_id(root), original)
            self.assertEqual(collector_build_id(root, terminal_worker_manifest=worker_manifest), first_worker)
            decoder.unlink()
            worker_manifest.write_text('second terminal worker')
            self.assertNotEqual(collector_build_id(root, terminal_worker_manifest=worker_manifest), first_worker)
            for name in ('fleet_web.py', 'fleet_node.py', 'fleet_defaults.py', 'fleet_node_execution.py', 'native_mcp.py'):
                (root / 'decklab_core' / name).write_text('new Web-side dispatcher')
            (root / 'decklab_core/control_server.py').write_text('new control')
            (root / 'decklab_core/static_assets.py').write_text('updated Web asset negotiation')
            (root / 'decklab_core/mcp_host.py').write_text('new control-owned MCP worker')
            (root / 'decklab_core/version.py').write_text("__version__ = 'next'")
            (root / 'decklab_core/hermes_component.py').write_text('offline image import CLI')
            (root / 'decklab_core/desktop_proxy.py').write_text('new control-owned desktop proxy')
            for name in WEB_AGENT_MODULES:
                (root / 'decklab_core' / name).write_text('new Web Agent code')
            (station_adb / 'terminal_test.go').write_text('new Go tests')
            (gateway / 'web_gateway.go').write_text('updated Web MCP server')
            (gateway / 'internal/logscan').mkdir()
            (gateway / 'internal/logscan/scan.go').write_text('updated Web archive search')
            self.assertEqual(collector_build_id(root), original)
            for source in worker_sources:
                with self.subTest(native_worker=source.parent.name):
                    content = source.read_text()
                    source.write_text(content + ' changed')
                    self.assertNotEqual(collector_build_id(root), original)
                    source.write_text(content)
            native.write_text('new native collector behavior')
            self.assertNotEqual(collector_build_id(root), original)
            native.write_text('collector-owned Go transport')
            for name in ('desktop.py', 'board_cases.py'):
                module = root / 'decklab_core' / name
                module.write_text('new collector behavior')
                self.assertNotEqual(collector_build_id(root), original)
                module.write_text(name)
            (root / 'vendor/python').mkdir(parents=True)
            wheel = root / 'vendor/python/protocol.whl'
            wheel.write_bytes(b'fixed protocol wheel')
            changed_wheel = collector_build_id(root)
            self.assertNotEqual(changed_wheel, original)
            wheel.write_bytes(b'revised protocol wheel')
            self.assertNotEqual(collector_build_id(root), changed_wheel)
            (root / 'decklab_core/collector_server.py').write_text('new collector')
            self.assertNotEqual(collector_build_id(root), original)
            changed_collector = collector_build_id(root)
            unit.write_text('new collector unit')
            self.assertNotEqual(collector_build_id(root), changed_collector)

    def test_packaged_collector_build_id_tracks_only_its_compiled_gateway_inputs(self):
        inventory = {'sha256': 'whole Web and station gateway', 'modules': {'example.test/web': 'v1.0.0'},
                     'collector': {'environment': {'GOVERSION': 'go1.26.0', 'GOARCH': 'amd64'},
                                   'arguments': ['-mod=readonly'], 'modules': {}, 'checksums': {}}}
        original = collector_build_id(gateway_inventory=inventory)
        inventory.update(sha256='changed Web gateway', modules={'example.test/web': 'v2.0.0'})
        self.assertEqual(collector_build_id(gateway_inventory=inventory), original)
        collector = inventory['collector']
        collector['arguments'] += ['-tags', 'decklab_registry_slice', '-modfile=registry-slice.mod']
        tagged = collector_build_id(gateway_inventory=inventory)
        self.assertNotEqual(tagged, original)
        collector['modules']['modernc.org/sqlite'] = 'v1.40.1'
        collector['checksums']['modernc.org/sqlite v1.40.1'] = 'h1:fixture-checksum'
        self.assertNotEqual(collector_build_id(gateway_inventory=inventory), tagged)
        with self.assertRaisesRegex(ValueError, 'missing collector build inputs'):
            collector_build_id(gateway_inventory={'sha256': 'no collector provenance'})

    def test_agent_upgrade_checks_idle_again_after_stopping_web(self):
        postinst = (ROOT / 'packaging/postinst').read_text()
        refresh = postinst[postinst.index('      refresh_agent() {'):postinst.index('      # Adopt the old node')]
        script = '''
set -e
agent_marker=$1
web_stopped=$2
before=$3
after=$4
deferred=false
systemctl() {
    if [ "$1" = show ]; then
        if [ -e "$web_stopped" ]; then echo "$after"; else echo "$before"; fi
    fi
}
service_action() {
    echo "$*"
    if [ "$1" = stop ]; then : > "$web_stopped"; fi
}
''' + refresh + '\nrefresh_agent decklab.service\n'
        for before, after in [(1, 1), (1, 2), (2, 2)]:
            with self.subTest(before=before, after=after), tempfile.TemporaryDirectory() as temporary:
                marker = Path(temporary) / 'agent-restart-required'
                marker.touch()
                output = subprocess.check_output(['sh', '-c', script, 'test', str(marker),
                    str(marker.with_name('web-stopped')), str(before), str(after)], text=True)
                self.assertEqual('stop decklab.service' in output, before == 1)
                self.assertEqual('restart decklab-agent-runner.service' in output, after == 1)
                self.assertEqual(marker.exists(), after != 1)

    def test_collector_modules_do_not_depend_on_web_agent_modules(self):
        import ast

        agent_modules = {Path(name).stem for name in WEB_AGENT_MODULES}
        for path in (ROOT / 'decklab_core').glob('*.py'):
            if path.name in WEB_AGENT_MODULES | {'control_server.py'}:
                continue
            for node in ast.walk(ast.parse(path.read_bytes(), filename=str(path))):
                if isinstance(node, ast.Import):
                    modules = [alias.name.removeprefix('decklab_core.') for alias in node.names
                               if alias.name.startswith('decklab_core.')]
                elif isinstance(node, ast.ImportFrom) and (node.level == 1 or (node.module or '').split('.')[0] == 'decklab_core'):
                    module = (node.module or '').removeprefix('decklab_core.')
                    modules = [alias.name for alias in node.names] if module in ('', 'decklab_core') else [module]
                else:
                    continue
                self.assertFalse(agent_modules.intersection(modules), f'{path.name}:{node.lineno} imports Web Agent code')

    @unittest.skipUnless(shutil.which('go'), 'requires a real native station gateway')
    def test_extracted_package_runs_and_preserves_offline_registry(self):
        from decklab_core.control_server import ControlHandler
        from decklab_core.web_assets import WEB_MCP_MODULES, WebAssets, installation_supports_web_mcp
        from tools.build_web_assets import build as build_web_assets

        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            package_version = '1.90.1'
            runtime = self.prepare_runtime_fixture(root)
            catalogue = root / 'visual-cases.json'
            catalogue.write_text(json.dumps({'gui_checks': [dict(id='SCREEN', title='Read the screen',
                session='desktop', desktop='observe', steps='Capture', assertion='The screen is visible')]}))
            for option in ('visual_cases', 'visual_fixtures'):
                with self.subTest(option=option), self.assertRaisesRegex(ValueError, 'internal release channel'):
                    build(root / 'dist', __version__, runtime=runtime, **{option: catalogue})
            # The inert gateway used by layout tests cannot discover serial
            # ports or start MCP when the extracted package is actually run.
            with mock.patch.object(mcp_builder, 'notice_module') as notices, \
                    mock.patch('tools.build_deb.build_gateway',
                               side_effect=lambda platform, output, licenses, station_registry, **_: build_native_gateway(
                                   platform, output, licenses, station_registry=station_registry)):
                package = build(root / 'dist', package_version, runtime=runtime, visual_cases=catalogue,
                                nexus_update_base='https://packages.example.test/repository/example/releases')
                notices.return_value.verify.assert_called_once_with(runtime / 'third-party', bundle=runtime)
            self.assertEqual(package.name, 'decklab_%s_amd64.deb' % package_version)
            extracted = root / 'extract'
            subprocess.run(['dpkg-deb', '--extract', str(package), str(extracted)], check=True,
                           stdout=subprocess.DEVNULL)
            installed = extracted / 'usr/lib/decklab'
            self.assertTrue(installation_supports_web_mcp(installed))
            self.assertIs(verify_gateway(installed / 'decklab-mcp-gateway', 'linux-amd64',
                                         extracted / 'usr/share/doc/decklab/mcp-gateway',
                                         require_current_source=True, station_registry=True)['station_registry'], True)
            subprocess.run(['dpkg-deb', '--control', str(package), str(root / 'control')], check=True)
            catalogue_path = 'etc/decklab/visual-cases.json'
            self.assertIn('/' + catalogue_path, (root / 'control/conffiles').read_text().splitlines())
            self.assertEqual((extracted / catalogue_path).read_bytes(), catalogue.read_bytes())
            self.assertIn('Architecture: amd64\n', (root / 'control/control').read_text())
            self.assertIn('DeckLab-Edition: internal\n', (root / 'control/control').read_text())
            self.assertEqual((extracted / 'usr/lib/decklab/release-edition.txt').read_text(), 'internal\n')
            self.assertIn('libstdc++6, libgcc-s1', (root / 'control/control').read_text())
            packaged_runtime = extracted / 'usr/lib/decklab/mcp-runtime'
            self.assertEqual((packaged_runtime / 'runtime-manifest.json').read_bytes(),
                             (runtime / 'runtime-manifest.json').read_bytes())
            worker = packaged_runtime / mcp_builder.EXECUTABLE
            self.assertEqual(worker.read_bytes(), (runtime / mcp_builder.EXECUTABLE).read_bytes())
            self.assertEqual(worker.stat().st_mode & 0o777, 0o755)
            self.assertFalse((extracted / 'usr/libexec/decklab/decklab-flash').exists())
            self.assertFalse((extracted / 'lib/udev/rules.d/70-decklab-fastboot.rules').exists())
            self.assertNotIn('libusb-1.0-0', (root / 'control/control').read_text())
            for script in ('preinst', 'postinst', 'prerm', 'postrm'):
                subprocess.run(['sh', '-n', str(root / 'control' / script)], check=True)
            preinst = (root / 'control/preinst').read_text()
            postinst = (root / 'control/postinst').read_text()
            self.assertIn('dpkg --compare-versions "$2" lt 1.3.2', postinst)
            self.assertIn('chmod 0660', postinst)
            self.assertIn('[ -e "$restart_marker" ]', postinst)
            self.assertIn('restart decklab-collector.service', postinst)
            self.assertIn('collector restarted (collector code changed)', postinst)
            self.assertIn('collector kept running (collector code unchanged)', postinst)
            self.assertIn('collector started (was not running)', postinst)
            self.assertNotIn('service_action restart decklab-titanx.service', postinst)
            address_script = postinst.split("<<'PY'", 1)[1].split('\n', 1)[1].split('\nPY\n', 1)[0]
            address_output = io.StringIO()
            address_environment = f'DECKLAB_BASE={root}\nDECKLAB_PORT=9123\nDECKLAB_BIND=0.0.0.0\n'
            with mock.patch('pathlib.Path.read_text', return_value=address_environment), \
                    mock.patch('decklab_core.network.lan_hosts', return_value=['192.0.2.161']), \
                    redirect_stdout(address_output):
                exec(compile(address_script, 'postinst-access', 'exec'), {})
            self.assertIn('http://127.0.0.1:9123/', address_output.getvalue())
            self.assertIn('http://192.0.2.161:9123/', address_output.getvalue())
            public_output = io.StringIO()
            with mock.patch('pathlib.Path.read_text', return_value=address_environment +
                            'DECKLAB_PUBLIC_ORIGIN=https://station.example.test\n'), redirect_stdout(public_output):
                exec(compile(address_script, 'postinst-access', 'exec'), {})
            self.assertIn('https://station.example.test/', public_output.getvalue())
            self.assertNotIn('http://', public_output.getvalue())
            installed_build_id = (extracted / 'usr/lib/decklab/.collector-build-id').read_text().strip()
            installed_agent_id = (extracted / 'usr/lib/decklab/.agent-build-id').read_text().strip()
            self.assertEqual(installed_build_id, collector_build_id(gateway_inventory=gateway_inventory(extracted)))
            self.assertEqual(installed_agent_id, agent_build_id())
            self.assertIn(installed_build_id, preinst)
            self.assertIn(installed_agent_id, preinst)
            old_id, marker = root / 'old-build-id', root / 'restart-required'
            old_agent_id, agent_marker = root / 'old-agent-id', root / 'agent-restart-required'
            old_id.write_text(installed_build_id + '\n')
            old_agent_id.write_text(installed_agent_id + '\n')
            admindir = root / 'dpkg'
            admindir.mkdir()
            (admindir / 'status').write_text('Status: install ok installed\n' + (root / 'control/control').read_text())
            preinst_env = dict(os.environ, DPKG_ROOT=str(extracted), DPKG_ADMINDIR=str(admindir),
                               DECKLAB_INSTALLED_BUILD_ID_FILE=str(old_id),
                               DECKLAB_RESTART_MARKER=str(marker),
                               DECKLAB_INSTALLED_AGENT_BUILD_ID_FILE=str(old_agent_id),
                               DECKLAB_AGENT_RESTART_MARKER=str(agent_marker))
            subprocess.run(['sh', str(root / 'control/preinst'), 'upgrade', '1.3.6'],
                           check=True, env=preinst_env)
            self.assertFalse(marker.exists(), 'unchanged collector must keep running')
            self.assertFalse(agent_marker.exists(), 'unchanged Agent must keep running')
            old_id.write_text('different-build\n')
            old_agent_id.unlink()
            subprocess.run(['sh', str(root / 'control/preinst'), 'upgrade', '1.3.6'],
                           check=True, env=preinst_env)
            self.assertTrue(marker.exists(), 'changed collector must restart')
            self.assertTrue(agent_marker.exists(), 'a legacy Agent without a fingerprint must reload')
            code = extracted / 'usr/lib/decklab'
            from tools.package_docs import LINK
            from urllib.parse import urlsplit, unquote
            doc_root = extracted / 'usr/share/doc/decklab'
            for guide in ('index.md', 'modules/device-identity.md', 'modules/file-transfer.md',
                          'modules/hardware-control.md', 'operations/demo.md',
                          'reference/environment.md', 'reference/http-api.md'):
                self.assertTrue((doc_root / guide).is_file(), guide)
            links_checked = 0
            for guide in doc_root.rglob('*.md'):
                for match in LINK.finditer(guide.read_text(encoding='utf-8')):
                    link = urlsplit(match[2])
                    if link.scheme or link.netloc or not link.path or link.path.startswith('/'):
                        continue
                    self.assertTrue((guide.parent / unquote(link.path)).is_file(), (guide, link.path))
                    links_checked += 1
            self.assertGreater(links_checked, 25)
            self.assertTrue((extracted / 'usr/share/doc/decklab/examples/hardware.json').is_file())
            self.assertTrue((code / 'decklab_core/hardware.py').is_file())
            self.assertTrue((code / 'decklab_core/console_protocol.py').is_file())
            self.assertTrue((code / 'decklab_core/ssh_pty.py').is_file())
            self.assertTrue((code / 'decklab_core/terminal_worker.js').is_file())
            self.assertTrue((code / 'decklab_core/terminal_snapshot.js').is_file())
            self.assertTrue((code / 'vendor/terminal/headless-LICENSE').is_file())
            self.assertTrue((extracted / 'usr/share/doc/decklab/examples/profiles.json').is_file())
            self.assertTrue((code / 'decklab_core/profiles.py').is_file())
            self.assertTrue((code / 'decklab_demo.py').is_file())
            self.assertFalse(any(extracted.rglob('SKILL*.md')))
            package_env = (extracted / 'etc/decklab/decklab.env').read_text()
            self.assertIn('DECKLAB_BASE=/data/decklab-data', package_env)
            self.assertIn('DECKLAB_BIND=0.0.0.0', package_env)
            collector_unit = (extracted / 'lib/systemd/system/decklab-collector.service').read_text()
            backend_unit = (extracted / 'lib/systemd/system/decklab-backend.service').read_text()
            control_unit = (extracted / 'lib/systemd/system/decklab.service').read_text()
            agent_unit = (extracted / 'lib/systemd/system/decklab-agent-runner.service').read_text()
            self.assertIn('RuntimeDirectory=decklab', collector_unit)
            for hardware_unit in (collector_unit, backend_unit):
                self.assertIn('KillMode=mixed', hardware_unit)
                self.assertIn('TimeoutStopSec=20', hardware_unit)
            self.assertNotIn('RuntimeDirectory=decklab', control_unit)
            self.assertIn('UMask=0007', collector_unit)
            self.assertIn('UMask=0007', control_unit)
            self.assertIn('Wants=decklab-agent-runner.service', control_unit)
            self.assertIn('ExecStart=/usr/bin/decklab-web ', control_unit)
            self.assertIn('ExecStart=/usr/bin/decklab-web ', (extracted / 'lib/systemd/system/decklab-web.service').read_text())
            self.assertIn('ExecStart=/usr/bin/decklab-control ', agent_unit)
            self.assertIn('--agent-socket /run/decklab-agent-runner/control.sock', control_unit)
            self.assertIn('--serve-agent /run/decklab-agent-runner/control.sock', agent_unit)
            self.assertIn('RuntimeDirectoryMode=0700', agent_unit)
            self.assertNotIn('PartOf=decklab.service', agent_unit)
            state, ports = root / 'state', root / 'empty-ports'
            ports.mkdir()
            store = Store(str(state / 'registry.sqlite3'))
            store.bind({'serial': 'TEST-SERIAL', 'hostname': 'test-board', 'ips': []}, 'usb-old', '/dev/old')
            store.close()
            (state / 'visual-cases.json').write_bytes((extracted / catalogue_path).read_bytes())
            with socket.socket() as sock:
                sock.bind(('127.0.0.1', 0))
                port = sock.getsockname()[1]
            collector_socket = state / 'collector.sock'
            agent_path = root / 'agent'
            agent_path.mkdir(mode=0o700)
            agent_socket = agent_path / 'control.sock'
            owner = 'packaged-station-test-password'
            opener = build_opener()
            opener.addheaders.append(('Authorization', 'Bearer ' + owner))
            urlopen = opener.open
            env = dict(os.environ, PYTHONPATH=str(code), DECKLAB_BASE=str(state),
                       DECKLAB_STATIC=str(code), DECKLAB_SOCKET=str(collector_socket),
                       DECKLAB_BY_PATH=str(ports), DECKLAB_PORT=str(port), DECKLAB_BIND='127.0.0.1',
                       DECKLAB_DEVICE_AGENT_KEY='', DECKLAB_MCP_ENABLED='1', DECKLAB_HTTPS_PORT='0',
                       DECKLAB_AUTH_TOKEN=owner)
            collector = subprocess.Popen(['python3', '-m', 'decklab_core.collector_server'], cwd=code, env=env,
                                         stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            control = runner = None

            def start_control():
                command = ('import os; from pathlib import Path; from decklab_core.web_runtime import main; '
                           'main(assets_root=Path(os.environ["DECKLAB_TEST_WEB_ASSETS"]), owner=os.getuid())')
                return subprocess.Popen(['python3', '-c', command,
                                         '--agent-socket', str(agent_socket)], cwd=code, env=env,
                                        stdout=subprocess.PIPE, stderr=subprocess.STDOUT)

            assets = WebAssets(installed, root / 'web-assets', owner=os.getuid())
            env['DECKLAB_TEST_WEB_ASSETS'] = str(assets.root)

            def stop(process):
                if process is None:
                    return
                process.terminate()
                try:
                    process.wait(timeout=8)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=2)

            try:
                for _ in range(50):
                    if collector_socket.exists():
                        break
                    if collector.poll() is not None:
                        self.fail(collector.stdout.read().decode())
                    time.sleep(.05)
                else:
                    self.fail('collector socket did not start')
                collector_pid = collector.pid
                duplicate = subprocess.run(
                    ['python3', '-m', 'decklab_core.collector_server'], cwd=code, env=env,
                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=5)
                self.assertNotEqual(duplicate.returncode, 0)
                self.assertIn('another collector already owns this runtime data directory', duplicate.stdout)
                self.assertIsNone(collector.poll(), 'duplicate launch must not disturb the live collector')
                runner = subprocess.Popen(['python3', '-m', 'decklab_core.control_server',
                                           '--serve-agent', str(agent_socket)], cwd=code, env=env,
                                          stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
                for _ in range(50):
                    if agent_socket.exists():
                        break
                    if runner.poll() is not None:
                        self.fail(runner.stdout.read().decode())
                    time.sleep(.05)
                else:
                    self.fail('Agent execution socket did not start')
                control = start_control()
                url = 'http://127.0.0.1:%d' % port
                failed_request = ''
                for _ in range(50):
                    try:
                        with urlopen(url + '/api/devices', timeout=.5) as response:
                            devices = json.load(response)['devices']
                        break
                    except (URLError, TimeoutError) as error:
                        failed_request = str(error)
                        if isinstance(error, HTTPError):
                            with error:
                                failed_request += ': ' + error.read(4096).decode(errors='replace')
                        if control.poll() is not None:
                            self.fail(control.stdout.read().decode())
                        time.sleep(.05)
                else:
                    stop(control)
                    stop(collector)
                    self.fail('isolated service did not start\n' + failed_request + '\n'
                              + control.stdout.read().decode(errors='replace')
                              + collector.stdout.read().decode(errors='replace'))
                with urlopen(url + '/api/device-agent') as response:
                    self.assertFalse(json.load(response)['configured'])
                with urlopen(url + '/healthz') as response:
                    web_health = json.load(response)
                    self.assertEqual(web_health['version'], package_version)
                    self.assertTrue(web_health['web_runtime_supported'])
                    self.assertIsNone(web_health['web_runtime'])
                with urlopen(url + '/api/access') as response:
                    web_access = json.load(response)
                    self.assertTrue(web_access['mcp_enabled'])
                    self.assertEqual(web_access['package_version'], package_version)
                self.assertEqual([(d['key'], d['serial'], d['state']) for d in devices],
                                 [('test-board', 'TEST-SERIAL', 'offline')])
                with urlopen(url + '/decklabctl.py') as response:
                    self.assertIn(b'class Client', response.read())
                for route in ('/skills/decklab-board/SKILL.md', '/decklab_mcp.py', '/requirements-mcp.txt', '/pyproject.toml'):
                    with self.assertRaises(HTTPError) as removed:
                        urlopen(url + route)
                    self.assertEqual(removed.exception.code, 404)
                    removed.exception.close()
                share = Request(url + '/api/agent-share',
                                data=json.dumps({'scope': 'device', 'serial': 'TEST-SERIAL'}).encode(),
                                headers={'Content-Type': 'application/json'})
                with urlopen(share) as response:
                    grant = json.load(response)
                scoped = Request(url + '/api/devices', headers={'Authorization': 'Bearer ' + grant['token']})
                with urlopen(scoped) as response:
                    self.assertEqual(json.load(response)['devices'][0]['serial'], 'TEST-SERIAL')
                with urlopen(url + '/api/health') as response:
                    first_health = json.load(response)
                self.assertEqual(first_health['role'], 'collector')
                self.assertEqual(first_health['version'], package_version)
                self.assertEqual(first_health['pid'], collector_pid)
                for name in ('i18n.js', 'ui-common.js', 'app.js', 'board-tests.js', 'flashing.js', 'serial-progress.js'):
                    with urlopen(url + '/static/' + name) as response:
                        self.assertIn('no-cache', response.headers['Cache-Control'])
                        self.assertEqual(response.read(), (SOURCE_ROOT / 'static' / name).read_bytes())
                with urlopen(url + '/static/icons.svg') as response:
                    self.assertIn('image/svg+xml', response.headers['Content-Type'])
                    self.assertIn('no-cache', response.headers['Cache-Control'])
                    sprite = response.read()
                    self.assertIn(b'id="i-terminal"', sprite)
                    self.assertIn(b'id="i-transfer"', sprite)
                for asset, mime, signature in (('decklab.svg', 'image/svg+xml', b'<svg'),
                                                ('decklab.png', 'image/png', b'\x89PNG')):
                    with urlopen(url + '/static/' + asset) as response:
                        self.assertIn(mime, response.headers['Content-Type'])
                        self.assertIn('no-cache', response.headers['Cache-Control'])
                        self.assertTrue(response.read().startswith(signature))
                for route in ('/registry.sqlite3', '/vendor/%2e%2e/decklab.py'):
                    with self.assertRaises(HTTPError) as error:
                        urlopen(url + route)
                    self.assertEqual(error.exception.code, 404)
                cli = subprocess.run(['python3', str(code / 'decklabctl.py'), '--url', url, 'devices'],
                                     env=dict(os.environ, DECKLAB_TOKEN=owner),
                                     capture_output=True, text=True, timeout=5)
                self.assertEqual(cli.returncode, 0, cli.stdout + cli.stderr)
                self.assertEqual(json.loads(cli.stdout)['devices'][0]['key'], 'test-board')
                stop(control)
                control.stdout.close()
                control = start_control()
                for _ in range(50):
                    try:
                        with urlopen(url + '/api/devices', timeout=.5) as response:
                            restarted = json.load(response)['devices']
                        break
                    except (URLError, TimeoutError):
                        time.sleep(.05)
                else:
                    self.fail('control plane did not restart')
                with urlopen(scoped) as response:
                    self.assertEqual(json.load(response)['devices'][0]['serial'], 'TEST-SERIAL')
                self.assertIsNone(collector.poll(), 'collector must survive control restart')
                self.assertIsNone(runner.poll(), 'the Agent runner must survive control restart')
                with urlopen(url + '/api/visual-case-catalog') as response:
                    self.assertEqual(json.load(response)['cases'][0]['id'], 'SCREEN')
                self.assertEqual(collector.pid, collector_pid)
                self.assertEqual(restarted[0]['key'], 'test-board')
                with urlopen(url + '/api/health') as response:
                    second_health = json.load(response)
                self.assertEqual(second_health['pid'], first_health['pid'])
                self.assertEqual(second_health['started'], first_health['started'])

                required = {'index.html'} | {path[1:] for path in ControlHandler.allowed_static}
                archive = root / 'web-update.zip'
                version = '1.90.2'
                digest = build_web_assets(SOURCE_ROOT, installed, version, archive, required, include_runtime=True)
                staged = assets.stage(archive, digest, required)
                self.assertTrue(WEB_MCP_MODULES <= staged.runtime_files)

                def restart_web(asset):
                    nonlocal control
                    stop(control)
                    control.stdout.close()
                    control = start_control()
                    for _ in range(60):
                        try:
                            with urlopen(url + '/healthz', timeout=.5) as response:
                                health = json.load(response)
                            break
                        except (URLError, TimeoutError):
                            if control.poll() is not None:
                                self.fail(control.stdout.read().decode())
                            time.sleep(.05)
                    else:
                        self.fail('isolated Web service did not restart')
                    self.assertEqual(health['web_assets'], {'version': asset.version, 'sha256': asset.digest} if asset else None)
                    with urlopen(url + '/api/health') as response:
                        self.assertEqual(json.load(response)['pid'], collector_pid)
                    self.assertIsNone(runner.poll())
                    call = Request(url + '/mcp', data=json.dumps({
                        'jsonrpc': '2.0', 'id': 1, 'method': 'tools/call',
                        'params': {'name': 'get_workbench_access', 'arguments': {}},
                    }).encode(), headers={'Authorization': 'Bearer ' + grant['token'],
                                         'Content-Type': 'application/json',
                                         'Accept': 'application/json, text/event-stream',
                                         'MCP-Protocol-Version': '2025-11-25'})
                    with urlopen(call, timeout=8) as response:
                        access = json.load(response)['result']['structuredContent']
                    self.assertEqual(access['web_component_version'], asset.version if asset else None)
                    self.assertEqual(access['package_version'], package_version)
                    self.assertEqual(access['grant_scope'], 'device')

                assets.change(digest, restart_web, required)
                assets.rollback(restart_web, required)
            finally:
                stop(control)
                stop(runner)
                stop(collector)
                if control and control.stdout:
                    control.stdout.close()
                if runner and runner.stdout:
                    runner.stdout.close()
                collector.stdout.close()
            restored = Store(str(state / 'registry.sqlite3'))
            self.assertEqual(restored.get('TEST-SERIAL')['label'], 'test-board')
            restored.close()

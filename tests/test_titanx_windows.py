import hashlib
import json
from pathlib import Path
from subprocess import TimeoutExpired
import tarfile
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import Mock, patch
from zipfile import ZipFile

from decklab_core import board_cases, titanx_component, titanx_windows, titanx_workbench, updates, windows_station
from decklab_core.agent_grants import AgentGrantStore
from decklab_core.web_settings import SettingsError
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

    def test_addon_packs_pinned_edge_and_installs_only_into_an_internal_matching_station(self):
        with TemporaryDirectory() as directory:
            area = Path(directory)
            source = area / 'reviewed'
            edge = fixture_pe(b'fixture Edge')
            stage_test_inputs(source, edge)
            version = updates.__version__
            archive = build_titanx_archive(source, area, version)
            digest = hashlib.sha256(archive.read_bytes()).hexdigest()
            self.assertEqual(hashlib.sha256(build_titanx_archive(source, area, version).read_bytes()).hexdigest(), digest)
            root = area / '工位'
            resources = root / '_internal'
            resources.mkdir(parents=True)
            (root / 'installation.json').write_text('{"profile":"station"}')
            (root / 'package-version.txt').write_text(version)
            updates.write_packaged_update_channel(resources)
            with self.assertRaisesRegex(ValueError, '内部工位'):
                titanx_component.install_archive(archive, root, version=version, sha256=digest)
            updates.write_packaged_update_channel(resources, 'https://updates.example.test/repository/software/decklab')
            with self.assertRaisesRegex(ValueError, 'SHA-256'):
                titanx_component.install_archive(archive, root, version=version, sha256='0' * 64)
            with self.assertRaisesRegex(ValueError, 'SHA-256'):
                titanx_component.install_archive(archive, root, version=version, sha256=None)
            self.assertFalse((root / titanx_component.DIRECTORY).exists())
            state = root / 'data' / 'titanx' / 'edge.yaml'
            state.parent.mkdir(parents=True)
            state.write_bytes(b'fixture: preserve user data\n')
            titanx_component.install_archive(archive, root, version=version, sha256=digest.upper())
            self.assertEqual(state.read_bytes(), b'fixture: preserve user data\n')
            self.assertEqual(titanx_component.installed(root, version).read_bytes(), edge)
            self.assertIsNone(titanx_component.installed(root, '100.2.3'))
            with self.assertRaisesRegex(ValueError, '已安装'):
                titanx_component.install_archive(archive, root, version=version, sha256=digest)
            # A complete upgrade uses its own worker. Keep the old add-on
            # available for rollback, and leave the runtime configuration intact.
            (root / 'installation.json').write_text('{"profile":"complete","titanx_worker":true}')
            bundled = root / 'titanx' / 'edge.exe'
            bundled.parent.mkdir()
            bundled.write_bytes(fixture_pe(b'fixture bundled Edge'))
            self.assertIsNone(titanx_component.installed(root, version))
            with patch.object(titanx_windows, 'TitanXRuntime') as runtime:
                titanx_windows.start(root, root/'data', 'http://127.0.0.1:8898', None, None)
                self.assertEqual(runtime.call_args.args[0], bundled)
            self.assertEqual(state.read_bytes(), b'fixture: preserve user data\n')
            self.assertEqual((root / titanx_component.DIRECTORY / 'edge.exe').read_bytes(), edge)

    def test_addon_rejects_escaping_or_conflicting_members_before_extraction(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            archive = root / 'fixture.zip'
            version = updates.__version__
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

    def test_split_supervisor_retains_worker_across_web_reloads_on_same_origin(self):
        with TemporaryDirectory() as directory, \
                patch.object(titanx_component, 'installed', return_value=None) as component, \
                patch.object(titanx_windows, 'AgentGrantStore') as grants, \
                patch.object(titanx_windows, 'TitanXRuntime') as runtime:
            root = Path(directory)
            (root / 'installation.json').write_text('{"profile":"station"}')
            origin = 'http://127.0.0.1:8898'
            connect = Mock()
            station = titanx_windows.StationTitanX(root, root, connect)
            self.assertEqual(station.tick(origin), 'inactive')
            grants.assert_not_called()
            component.return_value = root / titanx_component.DIRECTORY / 'edge.exe'
            worker = runtime.return_value.start.return_value
            worker.origin, worker.state = origin, 'active'
            self.assertEqual(station.tick(origin), 'active')
            self.assertEqual(station.tick(origin), 'active')
            runtime.assert_called_once_with(component.return_value, root, origin, grants.return_value, connect)
            worker.close.assert_not_called()
            self.assertEqual(station.tick(None), 'inactive')
            worker.close.assert_called_once()
            grants.return_value.close.assert_called_once()

    def test_split_supervisor_reuses_bundled_worker_and_runtime_state(self):
        with TemporaryDirectory() as directory, \
                patch.object(titanx_component, 'installed') as component, \
                patch.object(titanx_windows, 'AgentGrantStore') as grants, \
                patch.object(titanx_windows, 'TitanXRuntime') as runtime:
            root = Path(directory)
            (root / 'installation.json').write_text('{"profile":"complete","titanx_worker":true}')
            edge = root / 'titanx' / 'edge.exe'
            edge.parent.mkdir()
            base = root / 'data'
            config = base / 'titanx' / 'edge.yaml'
            config.parent.mkdir(parents=True)
            config.write_bytes(b'fixture: preserve user configuration\n')
            registry = base / 'registry.sqlite3'
            registry.write_bytes(b'fixture: preserve existing registry')
            origin = 'http://127.0.0.1:8898'
            connect = Mock()
            supervisor = titanx_windows.StationTitanX(root, base, connect)
            self.assertEqual(supervisor.tick(origin), 'inactive')
            grants.assert_not_called()
            self.assertIsNone(titanx_windows.addon_status(root, base))

            edge.write_bytes(fixture_pe(b'fixture bundled Edge'))
            worker = runtime.return_value.start.return_value
            worker.origin, worker.state = origin, 'active'
            self.assertEqual(supervisor.tick(origin), 'active')
            self.assertEqual(supervisor.tick(origin), 'active')
            (base / 'station-processes.json').write_text('{"titanx_state":"active"}')
            self.assertEqual(titanx_windows.addon_status(root, base).state, 'active')
            runtime.assert_called_once_with(edge, base, origin, grants.return_value, connect)
            component.assert_not_called()
            worker.close.assert_not_called()
            self.assertEqual(config.read_bytes(), b'fixture: preserve user configuration\n')
            self.assertEqual(registry.read_bytes(), b'fixture: preserve existing registry')

            supervisor.close()
            worker.close.assert_called_once()
            grants.return_value.close.assert_called_once()

    def test_split_supervisor_uses_only_the_active_loopback_listener(self):
        self.assertEqual(windows_station._titanx_origin('0.0.0.0', 8898), 'http://127.0.0.1:8898')
        self.assertEqual(windows_station._titanx_origin('::', 8899), 'http://[::1]:8899')
        self.assertEqual(windows_station._titanx_origin('127.0.0.2', 8898), 'http://127.0.0.2:8898')
        self.assertIsNone(windows_station._titanx_origin('192.0.2.20', 8898))

    def test_split_web_installs_addon_without_replacing_the_station(self):
        server = Mock()
        package = {'name': 'fixture.zip'}
        with patch.object(windows_station.sys, 'frozen', True, create=True), \
                patch.object(updates, 'interactive_windows_desktop', return_value=True), \
                patch.object(updates, 'titanx_package', return_value=package, create=True) as resolve, \
                patch.object(updates, 'install_windows_titanx', create=True) as install, \
                patch.object(updates, 'install_windows') as setup:
            windows_station._LocalStationWeb(Mock()).configure_updates(server)
            install.side_effect = [updates.UpdateError('fixture download failed'), None]
            with self.assertRaises(updates.UpdateError):
                server.open_update_installer(updates.__version__, titanx=True)
            self.assertEqual(server.open_update_installer(updates.__version__, titanx=True), 'installed')
            resolve.assert_called_with(updates.__version__, 'windows')
            install.assert_called_with(package, updates.__version__)
            setup.assert_not_called()

    def test_windows_terminal_lookup_allows_cold_start_and_reports_usb_socket_errors(self):
        with patch.object(board_cases.sys, 'platform', 'win32'), \
                patch.object(board_cases, 'adb_listing', return_value='') as listing, \
                patch.object(board_cases, 'transport_identity') as probe:
            discover = Mock(side_effect=ConnectionError('ADB smart socket closed'))
            with self.assertRaisesRegex(ConnectionError, '无法读取 Windows') as failure:
                board_cases.find_transport('adb.exe', 'BOARD-A', None, usb_endpoints=discover)
            self.assertNotIsInstance(failure.exception, board_cases.AdbTransportUnavailable)
            listing.assert_called_once_with('adb.exe', timeout=board_cases.WINDOWS_ADB_START_TIMEOUT)
            discover.assert_called_once()
            probe.assert_not_called()
            discover.reset_mock()
            listing.side_effect = TimeoutExpired('adb.exe', board_cases.WINDOWS_ADB_START_TIMEOUT)
            with self.assertRaises(ConnectionError) as failure:
                board_cases.find_transport('adb.exe', 'BOARD-A', None, usb_endpoints=discover)
            self.assertNotIsInstance(failure.exception, board_cases.AdbTransportUnavailable)
            discover.assert_not_called()

    def test_reuses_verified_usb_discovery_in_one_scan_and_rejects_duplicate_board(self):
        boot = '01234567-0123-0123-0123-0123456789ab'
        identities = {'1': {'serial': 'BOARD-A', 'boot_id': boot},
                      '2': {'serial': 'BOARD-B', 'boot_id': boot}}
        endpoints = Mock(return_value=[('USB', '1'), ('USB', '2')])
        with patch.object(board_cases.sys, 'platform', 'win32'), \
                patch.object(board_cases, 'adb_listing', return_value=''), \
                patch.object(board_cases, 'transport_identity', side_effect=lambda _, endpoint, timeout: identities[endpoint]) as probe:
            scan = board_cases.AdbDiscoveryScan('adb.exe')
            binding = 'win-' + hashlib.sha256(b'BOARD-A').hexdigest()[:32]
            self.assertEqual(board_cases.find_transport('adb.exe', 'BOARD-A', None,
                usb_endpoints=endpoints, scan=scan)[:2], (binding, '1'))
            self.assertEqual(board_cases.find_transport('adb.exe', 'BOARD-B', None,
                usb_endpoints=endpoints, scan=scan)[1], '2')
            self.assertEqual(probe.call_count, 2)
            endpoints.assert_called_once()
            for identity in (identities['1'], {}):
                identities['2'] = identity
                with self.assertRaises(ConnectionError) as failure:
                    board_cases.find_transport('adb.exe', 'BOARD-A', {'usb_port': binding}, usb_endpoints=endpoints)
                self.assertNotIsInstance(failure.exception, board_cases.AdbTransportUnavailable)

    def test_starts_edge_registers_boards_and_defers_reconfiguration_until_idle(self):
        settings = {'node_id':'fixture', 'broker':'tcp://localhost:1883', 'slots':{'1': 'BOARD-A'},
                    'first_com':10, 'api_url':'https://example.test', 'api_token':'fixture', 'lab_id':1}
        with TemporaryDirectory() as directory:
            base = Path(directory)
            grants = AgentGrantStore(':memory:')
            self.addCleanup(grants.close)
            with patch.object(titanx_workbench, 'read_config', return_value=settings) as config, \
                    patch.object(titanx_windows.titanx_setup, 'applied_slots', return_value=settings['slots']), \
                    patch.object(titanx_windows, 'WindowsProcess') as process, \
                    patch.object(titanx_windows, 'enroll', return_value=True) as enroll, \
                    patch.object(titanx_windows.titanx_setup, 'inventory', return_value=[]), \
                    patch.object(titanx_windows.titanx_setup, 'idle_station',
                                 side_effect=SettingsError('busy', 409)):
                runtime = titanx_windows.TitanXRuntime(base / 'edge.exe', base, 'http://127.0.0.1:8898', grants, Mock())
                process.return_value.poll.return_value = None
                try:
                    runtime.reconcile()
                    self.assertEqual(runtime.state, 'active')
                    payload = (base / 'titanx' / 'edge.yaml').read_text(encoding='utf-8')
                    self.assertIn('    1: 10', payload)
                    process.assert_called_once()
                    enroll.assert_called_once()
                    config.return_value = dict(settings, paused_slots=['1'])
                    with self.assertRaises(SettingsError):
                        runtime.reconcile()
                    process.return_value.close.assert_not_called()
                finally:
                    runtime.stop_process()
                process.return_value.close.assert_called_once()

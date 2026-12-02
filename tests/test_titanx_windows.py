import hashlib
from pathlib import Path
from subprocess import TimeoutExpired
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import Mock, patch

from decklab_core import board_cases, titanx_windows, titanx_workbench
from decklab_core.agent_grants import AgentGrantStore
from decklab_core.web_settings import SettingsError


class WindowsTitanXTests(unittest.TestCase):
    def test_windows_terminal_lookup_allows_cold_start_and_reports_usb_socket_errors(self):
        with patch.object(board_cases.sys, 'platform', 'win32'), \
                patch.object(board_cases, 'adb_listing', return_value='') as listing, \
                patch.object(board_cases, 'transport_identity') as probe:
            discover = Mock(side_effect=ConnectionError('ADB smart socket closed'))
            with self.assertRaisesRegex(board_cases.AdbTransportUnavailable, '无法读取 Windows'):
                board_cases.find_transport('adb.exe', 'BOARD-A', None, usb_endpoints=discover)
            listing.assert_called_once_with('adb.exe', timeout=board_cases.WINDOWS_ADB_START_TIMEOUT)
            discover.assert_called_once()
            probe.assert_not_called()
            discover.reset_mock()
            listing.side_effect = TimeoutExpired('adb.exe', board_cases.WINDOWS_ADB_START_TIMEOUT)
            with self.assertRaises(board_cases.AdbTransportUnavailable):
                board_cases.find_transport('adb.exe', 'BOARD-A', None, usb_endpoints=discover)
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
            identities['2'] = identities['1']
            with self.assertRaises(board_cases.AdbTransportUnavailable):
                board_cases.find_transport('adb.exe', 'BOARD-A', {'usb_port': binding}, usb_endpoints=endpoints)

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

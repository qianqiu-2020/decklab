"""Collector integration with a real Go worker and read-only UART fixtures."""
from pathlib import Path
import json
import os
import shutil
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from decklab_core import devices, uart_native, windows_manager


@unittest.skipUnless(shutil.which('go'), 'native fixture needs the Go toolchain')
class NativeUartTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.directory = tempfile.TemporaryDirectory()
        cls.addClassCleanup(cls.directory.cleanup)
        cls.binary = Path(cls.directory.name) / 'decklab-mcp-gateway.exe'
        source = Path(__file__).resolve().parents[1] / 'native/mcp-gateway'
        subprocess.run(['go', 'build', '-trimpath', '-o', str(cls.binary), '.'], cwd=source, check=True)

    def setUp(self):
        self.worker = uart_native.UartDiscoveryWorker()
        self.addCleanup(self.worker.close)
        for setting, value in (('_worker', self.worker), ('bundled_gateway', lambda: self.binary)):
            override = patch.object(uart_native, setting, value)
            override.start()
            self.addCleanup(override.stop)

    @unittest.skipUnless(sys.platform.startswith('linux'), 'fixture uses Linux character devices')
    def test_linux_collector_uses_native_discovery_and_retains_capture_after_worker_failure(self):
        with tempfile.TemporaryDirectory() as root, patch.object(devices, 'BY_PATH', root):
            paths = Path(root)
            primary = paths / 'z-existing'
            primary.symlink_to('/dev/null')
            (paths / 'a-new-alias').symlink_to('/dev/null')
            manager = devices.Manager()
            self.addCleanup(manager.close)
            # Prefer an already selected alias even when a new alias sorts first.
            manager.devices['z-existing'] = None
            found = manager._discover()
            manager.devices.clear()
            self.assertEqual(set(found), {'z-existing'})
            dev, identity = found['z-existing']
            attachment = SimpleNamespace(dev=dev, identity=identity, by_path='z-existing')
            self.assertTrue(manager._matches(attachment))
            pid = self.worker.process.pid
            self.assertEqual(manager._discover()['a-new-alias'], (dev, identity))
            self.assertEqual(self.worker.process.pid, pid)
            with patch.object(self.worker, 'request', side_effect=uart_native.UartDiscoveryError('unavailable')):
                self.assertTrue(manager._matches(attachment))
                with self.assertRaises(uart_native.UartDiscoveryError):
                    manager.scan()
            primary.unlink()
            primary.symlink_to('/dev/zero')
            self.assertFalse(manager._matches(attachment))

    def test_windows_manager_preserves_legacy_keys_and_fingerprints(self):
        def port(name, usb_location):
            return SimpleNamespace(device=name, vid=111, pid=222, serial_number='fixture', location=usb_location,
                                   interface='调试接口 (COM12)', hwid='fixture')

        rows = [port('COM12', '1-2'), port('COM15', '1-2'), port('COM20', '2-3')]
        manager = windows_manager.WindowsManager()
        self.addCleanup(manager.close)
        with patch.object(windows_manager.list_ports, 'comports', return_value=rows):
            with patch.object(uart_native, 'bundled_gateway', return_value=None):
                baseline = manager._discover()
            native = manager._discover()
            self.assertEqual(native, baseline)
            self.assertIsNotNone(self.worker.process)
            key = 'usb-2-3-调试接口'
            attachment = SimpleNamespace(by_path=key, dev=native[key][0], identity=native[key][1])
            self.assertTrue(manager._matches(attachment))
            rows[-1].serial_number = 'replacement'
            self.assertFalse(manager._matches(attachment))

    def test_go_projection_is_shared_by_web_cli_and_remote_mcp_with_existing_scope(self):
        from decklab_core.mcp_host import MCPHost
        from test_board_links import BoardLinksTests
        from test_connection_access import api_request, protected_connection

        with tempfile.TemporaryDirectory() as base, patch('decklab_core.mcp_host.BASE', base), \
                patch.object(MCPHost, '_native_gateway', return_value=self.binary), protected_connection() as fixture, \
                MCPHost(fixture.url) as host:
            fixture.control.mcp_host = host
            board = BoardLinksTests.attach_board(fixture)
            token, _ = fixture.grant_store.issue('device', board.serial)
            with patch.object(fixture.manager.adb_discovery, 'start', side_effect=AssertionError('probe requested')), \
                    patch('decklab_core.board_links._python_links', side_effect=AssertionError('used Python capabilities')):
                status, web = api_request(fixture.url, '/api/devices', fixture.owner_token)
                self.assertEqual(status, 200, web)
                cli = subprocess.check_output([sys.executable, str(Path(__file__).resolve().parents[1] / 'decklabctl.py'),
                    '--url', fixture.url, 'devices'], env={**os.environ, 'DECKLAB_TOKEN': token}, text=True, encoding='utf-8')
                links = web['devices'][0]['links']
                self.assertEqual(json.loads(cli)['devices'][0]['links'], links)
                rpc = {'jsonrpc': '2.0', 'id': 1, 'method': 'tools/call',
                       'params': {'name': 'list_devices', 'arguments': {}}}
                headers = {'MCP-Protocol-Version': '2025-11-25', 'Accept': 'application/json, text/event-stream'}
                for credential, expected in ((token, links), (fixture.token, {'serial': links['serial']})):
                    status, reply = api_request(fixture.url, '/mcp', credential, payload=rpc, headers=headers)
                    self.assertEqual(status, 200, reply)
                    result = reply['result']['structuredContent']['devices'][0]
                    self.assertEqual(result['links'], expected)
                    self.assertEqual(result['connection_id'], fixture.device.connection_id)
                fixture.probe.assert_not_called()

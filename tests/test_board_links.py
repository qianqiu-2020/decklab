"""Shared device inventory stays read-only and scoped across Web and remote MCP."""
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import unittest
from types import SimpleNamespace
from unittest import mock

from decklab_core import board_links as inventory
from decklab_core.board_links import board_links
from decklab_core.mcp_host import MCPHost
from decklab_core.models import Board
from decklab_mcp import Adapter, Settings
from test_connection_access import api_request, protected_connection
from test_native_mcp import BINARY


class BoardLinksTests(unittest.TestCase):
    def setUp(self):
        self.manager = SimpleNamespace(
            hardware=SimpleNamespace(available=self.controls, management_targets={}),
            store=SimpleNamespace(has_conflict=lambda serial: False))
        self.device = SimpleNamespace(sessions_lock=threading.RLock(), ssh_sessions={})
        self.snapshot = {'serial': 'SAMPLE-A', 'usb_wiring': {}, 'alive': False}
        self.book = SimpleNamespace(boards={}, available=lambda serial, actor: {'supported': actor == 'web'})

    @staticmethod
    def controls(serial, actor):
        providers = {'reset': 'redfish', 'power-on': 'redfish'}
        if actor == 'web':
            providers['enter-download'] = 'serial-relay'
        return {'supported': True, 'actions': list(providers), 'providers': providers,
                'routes': {action:[provider] for action, provider in providers.items()}}

    def links(self, actor='web'):
        return board_links(self.manager, self.device, self.snapshot, actor, self.book)

    def test_usb_mode_switch_and_fixed_flash_permission(self):
        ports = self.snapshot['usb_wiring']
        ports['adb'] = {'state': 'verified', 'path': '2-3'}
        ports['flash'] = {'state': 'last_verified', 'path': '2-3'}
        self.assertEqual(self.links()['adb']['capabilities'], ['adb'])
        self.assertEqual(self.links()['fastboot']['capabilities'], [])
        ports['adb']['state'], ports['flash']['state'] = 'last_verified', 'verified'
        self.assertEqual(self.links()['adb']['capabilities'], [])
        self.assertEqual(self.links()['fastboot']['capabilities'], ['flash'])
        self.book.boards['SAMPLE-A'] = {}
        self.assertEqual(self.links('agent:test')['fastboot'],
                         {'state':'connected', 'capabilities':[], 'location':'2-3', 'configured':True, 'label':'Fastboot'})
        self.manager.store.has_conflict = lambda serial: True
        self.assertEqual(self.links()['fastboot']['state'], 'ambiguous')
        self.assertEqual(self.links()['fastboot']['capabilities'], [])

    def test_network_only_and_management_provider_capabilities(self):
        self.snapshot['info'] = {'ips': ['eth0 192.0.2.5/24'], 'sshd': 'active'}
        self.snapshot['management'] = {'provider': 'redfish', 'reachable': True}
        self.manager.hardware.management_targets['SAMPLE-A'] = object()
        self.manager.management_status = {'SAMPLE-A': {'actions':['reset']}}
        self.device.ssh_sessions = {'original':SimpleNamespace(kind='ssh', closed=False, fd=2)}
        links = self.links('agent:test')
        self.assertEqual(links['serial']['state'], 'unknown')
        self.assertEqual(links['ssh']['state'], 'connected')
        self.assertEqual(links['control'], {'state':'connected', 'capabilities':['hardware-reset'],
                                            'providers':['redfish'], 'routes':{'reset':['redfish']}, 'label':'板卡控制'})
        self.device.ssh_sessions['original'].closed = True
        self.assertEqual(self.links()['ssh']['capabilities'], [])
        self.assertIn('hardware-enter-download', self.links()['control']['capabilities'])

    @staticmethod
    def attach_board(fixture):
        device = fixture.device
        record = fixture.manager.store.bind({
            'serial': 'SAMPLE-BOARD', 'hostname': 'board-one', 'identity_status': 'confirmed',
            'serial_source': 'device-tree'}, device.by_path, device.dev)
        board = Board(record)
        fixture.manager.boards[board.serial] = board
        board.attach(device)
        return board

    def test_http_and_mcp_reuse_same_discovery_with_existing_scope(self):
        with protected_connection() as fixture:
            board = self.attach_board(fixture)
            device = fixture.device
            grant, _ = fixture.grant_store.issue('device', device.serial)
            adapter = Adapter(Settings(url=fixture.url, token=grant))
            with mock.patch.object(fixture.manager.adb_discovery, 'start', side_effect=AssertionError('scan')), \
                    mock.patch('decklab_core.flash_tasks._services', side_effect=AssertionError('executor')):
                code, web_inventory = api_request(fixture.url, '/api/devices', fixture.owner_token)
                self.assertEqual(code, 200)
                board_view, = adapter.devices()['devices']
                self.assertEqual(board_view['serial'], board.serial)
                self.assertEqual(board_view['links'], web_inventory['devices'][0]['links'])
                self.assertEqual(set(board_view['links']), {'serial','adb','fastboot','ssh','control'})
                conn_view, = adapter.devices(token=fixture.token)['devices']
                self.assertEqual(set(conn_view['links']), {'serial'})
                self.assertEqual(conn_view['connection_id'], device.connection_id)
                fixture.probe.assert_not_called()

    def test_registering_or_reading_capabilities_does_not_load_executors(self):
        result = subprocess.check_output([sys.executable, '-c',
            'import sys; from decklab_core import board_links; '
            'print(*(m for m in sys.modules if m in '
            '("decklab_core.adb_session", "decklab_core.adb_tasks", "decklab_core.flash_tasks", '
            '"decklab_core.serial_tasks")))'], cwd=Path(__file__).resolve().parents[1], text=True)
        self.assertEqual(result.strip(), '')

    def test_one_owner_per_link_and_task(self):
        extra = inventory.LinkAdapter('other', '调试口', mock.Mock(), (('serial-command', mock.Mock()),))
        with self.assertRaisesRegex(ValueError, 'duplicate board link task: serial-command'):
            inventory.LinkRegistry((*inventory.BOARD_LINK_ADAPTERS.adapters, extra))
        with self.assertRaisesRegex(ValueError, 'duplicate board link: serial'):
            inventory.LinkRegistry((*inventory.BOARD_LINK_ADAPTERS.adapters, inventory.SERIAL_ATTACHMENT))

    @unittest.skipUnless(Path(BINARY).is_file(), 'native MCP gateway not built')
    def test_mcp_opens_registered_session_and_web_reads_the_same_task(self):
        with tempfile.TemporaryDirectory() as base, mock.patch('decklab_core.mcp_host.BASE', base), \
                mock.patch.object(MCPHost, '_native_gateway', return_value=Path(BINARY)), \
                protected_connection() as fixture, MCPHost(fixture.url) as host:
            fixture.control.mcp_host = host
            board = self.attach_board(fixture)
            token, _ = fixture.grant_store.issue('device', board.serial)
            device = fixture.device
            arguments = {'kind': 'ssh-connect', 'device': device.key, 'connection_id': device.connection_id,
                         'request_id': 'fixture-open-ssh-link'}
            rpc = {'jsonrpc': '2.0', 'id': 1, 'method': 'tools/call',
                   'params': {'name': 'start_task', 'arguments': arguments}}
            headers = {'MCP-Protocol-Version': '2025-11-25', 'Accept': 'application/json, text/event-stream'}
            session = SimpleNamespace(sid='ssh-fixture', ip='192.0.2.20')
            active = inventory.BOARD_LINK_ADAPTERS.adapters
            ssh = next(link for link in active if link.key == 'ssh')
            open_session = mock.Mock(wraps=ssh.open_session)
            registered = inventory.LinkRegistry(ssh._replace(open_session=open_session) if link is ssh else link
                                                for link in active)
            with mock.patch.object(inventory, 'BOARD_LINK_ADAPTERS', registered), \
                    mock.patch.object(device, 'ssh_connect', return_value=(session, '')) as connect:
                code, result = api_request(fixture.url, '/mcp', token, payload=rpc, headers=headers)
                self.assertEqual(code, 200)
                self.assertFalse(result['result'].get('isError'), result)
                task = result['result']['structuredContent']['task']
                with fixture.manager.tasks._lock:
                    running = fixture.manager.tasks._active.get(task['id'])
                if running:
                    running[1].join(3)
                code, saved = api_request(fixture.url, '/api/task', fixture.owner_token, query={'id': task['id']})
                self.assertEqual(code, 200)
                final = saved['task']
                self.assertEqual(final['state'], 'completed', final)
                self.assertEqual(final['result']['sid'], session.sid)
                self.assertEqual(final['request_id'], arguments['request_id'])
                self.assertEqual(final['targets'][0]['connection_id'], device.connection_id)
                code, repeated = api_request(fixture.url, '/mcp', token, payload=rpc, headers=headers)
                self.assertEqual(code, 200)
                self.assertEqual(repeated['result']['structuredContent']['task']['id'], task['id'])
                open_session.assert_called_once()
                connect.assert_called_once()

    @unittest.skipUnless(Path(BINARY).is_file(), 'native MCP gateway not built')
    def test_registered_adapter_visible_in_web_and_http_mcp_only_to_board_grants(self):
        observe = mock.Mock(return_value={'state': 'connected', 'capabilities': ['ssh']})
        extra = inventory.LinkAdapter('debug_lan', '调试网口', observe)
        adapters = inventory.LinkRegistry((*inventory.BOARD_LINK_ADAPTERS.adapters, extra))
        with mock.patch.object(inventory, 'BOARD_LINK_ADAPTERS', adapters), \
                tempfile.TemporaryDirectory() as base, mock.patch('decklab_core.mcp_host.BASE', base), \
                mock.patch.object(MCPHost, '_native_gateway', return_value=Path(BINARY)), \
                protected_connection() as fixture, MCPHost(fixture.url) as host:
            fixture.control.mcp_host = host
            code, unidentified = api_request(fixture.url, '/api/devices', fixture.owner_token)
            self.assertEqual(code, 200)
            self.assertEqual(set(unidentified['devices'][0]['links']), {'serial'})
            observe.assert_not_called()
            board = self.attach_board(fixture)
            token, _ = fixture.grant_store.issue('device', board.serial)
            code, web_view = api_request(fixture.url, '/api/devices', fixture.owner_token)
            self.assertEqual(code, 200)
            expected = {'state': 'connected', 'capabilities': ['ssh'], 'label': '调试网口'}
            self.assertEqual(web_view['devices'][0]['links']['debug_lan'], expected)
            self.assertEqual(observe.call_count, 1)
            for credential, board_access in ((token, True), (fixture.token, False)):
                code, result = api_request(fixture.url, '/mcp', credential, payload={
                    'jsonrpc': '2.0', 'id': 1, 'method': 'tools/call',
                    'params': {'name': 'list_devices', 'arguments': {}}}, headers={
                        'MCP-Protocol-Version': '2025-11-25', 'Accept': 'application/json, text/event-stream'})
                self.assertEqual(code, 200)
                device, = result['result']['structuredContent']['devices']
                if board_access:
                    self.assertEqual(device['serial'], board.serial)
                    self.assertEqual(device['links']['debug_lan'], expected)
                else:
                    self.assertEqual(set(device['links']), {'serial'})
                    self.assertEqual(device['connection_id'], fixture.device.connection_id)
                self.assertEqual(observe.call_count, 2)
            fixture.probe.assert_not_called()
            fixture.send.assert_not_called()

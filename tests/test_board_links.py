"""Shared device inventory stays read-only and scoped across Web and remote MCP."""
import threading
import unittest
from types import SimpleNamespace
from unittest import mock

from decklab_core.board_links import board_links
from decklab_core.models import Board
from decklab_mcp import Adapter, Settings
from test_connection_access import api_request, protected_connection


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
        return {'supported': True, 'actions': list(providers), 'providers': providers}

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
                         {'state':'connected', 'capabilities':[], 'location':'2-3', 'configured':True})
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
        self.assertEqual(links['control'], {'state':'connected', 'capabilities':['hardware-reset'], 'providers':['redfish']})
        self.device.ssh_sessions['original'].closed = True
        self.assertEqual(self.links()['ssh']['capabilities'], [])
        self.assertIn('hardware-enter-download', self.links()['control']['capabilities'])

    def test_http_and_mcp_reuse_same_discovery_with_existing_scope(self):
        with protected_connection() as fixture:
            device = fixture.device
            record = fixture.manager.store.bind({'serial':'SAMPLE-BOARD', 'hostname':'board-one',
                'identity_status':'confirmed', 'serial_source':'device-tree'}, device.by_path, device.dev)
            board = Board(record)
            fixture.manager.boards[board.serial] = board
            board.attach(device)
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

"""Run the inventory paths with an in-memory registry wire and simulated UARTs."""
from io import BytesIO
from contextlib import ExitStack
import json
from pathlib import Path
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from decklab_core import handoff, web
from decklab_core.device import Device
from decklab_core.devices import Manager
from decklab_core.hardware import HardwareBook
from decklab_core.native_registry_owner import NativeRegistryOwner, _abandonable
from decklab_core.profiles import ProfileBook
from decklab_core.station_queries import read_station_query
from decklab_core.tasks import RegistryUnavailable, TaskContext
from decklab_mcp import Adapter


class InventoryTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        root = Path(directory.name)
        stack = ExitStack()
        self.addCleanup(stack.close)
        stack.enter_context(patch('decklab_core.uart_native.station_gateway', return_value=None))
        stack.enter_context(patch('decklab_core.flash_tasks.configured_flash_book', return_value=None))
        stack.enter_context(patch.object(web, 'BASE', str(root)))
        stack.enter_context(patch.object(web, 'LOG_ROOT', str(root)))
        stack.enter_context(patch.object(web, 'usb_serial_warnings', return_value=[]))
        stack.enter_context(patch.object(Device, 'archived_output', return_value=[]))
        self.calls = []
        self.owner = NativeRegistryOwner('fixture', SimpleNamespace(path=root / 'lock'), 17, runtime='station')
        self.owner._proc = Mock()
        self.owner.available = Mock(return_value=True)
        self.owner._station_held = self.owner._same_registry = lambda: True
        self.owner._dispatch = self.dispatch
        path = root / 'handoff.json'
        path.write_text(json.dumps(dict(version=1, boot_id='earlier', created=time.time() - 300,
                                       connections=[dict(by_path='port', dev='old', serial='A', identity=[1, 2, 3])])))
        with patch.object(handoff, '_boot_id', return_value='current'):
            saved = handoff.consume(path)
        self.manager = Manager(None, saved, profiles=ProfileBook(), hardware=HardwareBook(), registry_owner=self.owner)
        self.assertFalse(self.manager.handoff)
        self.assertTrue(path.exists())
        self.pending = self.connect('port')
        self.online = self.connect('active', self.manager.boards['C'])
        self.calls.clear()

    def connect(self, port, board=None):
        device = Device(port, 'fixture-' + port, self.manager, board=board)
        device.present = device.simulated = True
        device.identity = (4, 5, 6)
        device.thread = SimpleNamespace(is_alive=lambda: True)
        device.fd = 123
        device.health.tick = Mock()
        if board:
            board.attach(device)
        self.manager.devices[port] = device
        return device

    def dispatch(self, request, deadline):
        key = request['operation'], request.get('action')
        self.calls.append(key)
        boards = [dict(serial=s, label='board-' + s, info={}, first_seen=1, last_seen=20,
                       last_dev='previous', last_path='' if s == 'A' else 'port') for s in 'ABC']
        directory = {'snapshot': dict(boards=boards, adb_usb_paths={}), 'paths': [], 'label': '',
                     'flash_os': dict(family='', updated=0), 'record': dict(board=None, detected_at=None)}
        return dict(version=1, status=200, directory=directory, artifact_journal={'rows': []},
                    flash_observation={'targets': []}, board_usage=dict(samples=[], changed=True),
                    identity={'last_seen': 123}, terminal={'login': dict(user='', saved=False, revision=0)},
                    image_prepare={'cache': dict(blocked=True, referenced=False, directories=[], workspaces=[], digests=[])})

    def get(self, path='/api/devices', **headers):
        request = web.Handler.__new__(web.Handler)
        request.server = SimpleNamespace(manager=self.manager)
        request.path, request.headers = path, headers
        request._json = lambda status, body: (status, body)
        return request.do_GET()

    def listing(self, grant=None, compact=True):
        connection = Mock()

        def forward(method, route, headers):
            status, payload = self.get(route, **headers)
            upstream = BytesIO(json.dumps(payload).encode())
            upstream.status = status
            connection.getresponse.return_value = upstream
        connection.request.side_effect = forward

        def request(route):
            reply = read_station_query(lambda timeout: connection, route, grant)
            self.assertEqual(reply.status, 200)
            return reply.payload

        adapter = Adapter(SimpleNamespace(url='https://example.test', token='', actor='web', timeout=1),
                          client_factory=lambda *_: SimpleNamespace(request=request, serial=''))
        return adapter.devices(compact=compact)['devices']

    def test_record_loop_devices_health_and_mcp_dispatches(self):
        manager = self.manager
        manager._discover = lambda: {k: (d.dev, d.identity) for k, d in manager.devices.items()}

        def finish(_):
            manager.board_usage.worker.join(2)
            manager.stopping.set()

        manager.stopping.wait = finish
        manager.flash_executor = SimpleNamespace(root=self.owner._base, cleanup_plan=Mock())
        (manager.flash_executor.root / 'cache').mkdir()
        manager._flash_plans_lock = threading.RLock()
        manager.maintenance.last_run = time.time()
        self.online.newline = b'\n'
        self.online.visibility = Mock(active=False)
        output = 'serial=C\nboot_id=00000000-0000-0000-0000-000000000001\nmem=100 40'
        with patch('decklab_core.usb_topology.USB_DEVICES', self.owner._base), \
                patch.object(self.online.terminal, 'prompt', return_value=True), \
                patch.object(self.online, '_run_cmd_locked', return_value=(True, output)):
            manager.loop()
        self.assertFalse(manager.board_usage.worker.is_alive())
        self.assertEqual(self.online.record['last_seen'], 123)
        self.assertTrue({('board-directory', 'serial-rescue-blocked'), ('flash-observation', 'presence'),
                         ('board-directory', 'lookup'), ('board-identity', 'touch'), ('board-usage', 'list'),
                         ('board-lease', 'serial-access'), ('board-lease', 'check'), ('board-lease', 'status'),
                         ('board-usage', 'prune'), ('board-usage', 'record'), ('artifact', 'scan'), ('image-prepare', 'cache')} <= set(self.calls),
                        self.calls)
        for operation, action in self.calls:
            self.assertTrue(_abandonable(operation, action), (operation, action))
        for route in ('/api/devices', '/api/health', 'list_devices'):
            self.calls.clear()
            if route == 'list_devices':
                self.assertTrue(self.listing())
            else:
                self.assertEqual(self.get(route)[0], 200)
            if route != '/api/health':
                self.assertTrue({('board-directory', 'probe-settings'), ('board-directory', 'latest-flash-os'),
                                 ('terminal-journal', 'login-metadata'), ('board-lease', 'status')} <= set(self.calls),
                                self.calls)
            for operation, action in self.calls:
                self.assertTrue(_abandonable(operation, action), (operation, action))
        for operation, action in [('board-lease', 'renew'), ('board-identity', 'bind'),
                                  ('terminal-journal', 'save-login'), ('artifact', 'change'),
                                  ('board-usage', 'unknown'), ('board-state', 'touch')]:
            self.assertFalse(_abandonable(operation, action))

    def test_candidates_are_owner_only_and_never_adopted(self):
        for compact in (False, True):
            row, = [r for r in self.listing(compact=compact) if r['state'] == 'pending']
            candidate = row['port_candidate']
            self.assertEqual((candidate['serial'], candidate['source']), ('A', 'handoff'))
            self.assertTrue(candidate['ambiguous'])
            self.assertEqual([r['serial'] for r in candidate['others']], ['B'])
        self.assertFalse(self.pending.serial)
        self.assertFalse(any(op == 'board-identity' for op, _ in self.calls))
        for scope in ('all', 'device', 'connection'):
            grant = dict(scope=scope, revocation_generation=1, actor='shared-agent/0000000000000000',
                         serial='C', connection_id=self.pending.connection_id)
            rows = self.listing(grant, compact=False)
            self.assertTrue(rows)
            self.assertFalse(any('port_candidate' in r for r in rows))
        for headers in ({}, {'X-DeckLab-Owner': '0'}, {'X-DeckLab-Owner': '1', 'X-DeckLab-Actor': 'agent'},
                        {'X-DeckLab-Owner': '1', 'X-DeckLab-Connection': self.pending.connection_id}):
            self.assertNotIn('port_candidate', str(self.get(**headers)))
        self.assertIn('port_candidate', str(self.get(**{'X-DeckLab-Owner': '1'})))

    def test_controller_candidate_only_hides_during_probe_window(self):
        for candidate in ('', 'fixture'):
            self.pending.set_controller_candidate(candidate)
            self.assertIsNone(self.manager.port_candidate(self.pending))
            self.pending._controller_probe_until = time.monotonic() - 1
            self.assertIsNotNone(self.manager.port_candidate(self.pending))

    def test_occupied_or_armed_ports_hide_history(self):
        context = TaskContext('fixture', None)
        self.manager.tasks._active['fixture'] = (context, None)
        for connection in (self.pending.connection_id, '*'):
            context.identifying_connection = connection
            self.assertIsNone(self.manager.port_candidate(self.pending))
        context.identifying_connection = 'other'
        self.assertIsNotNone(self.manager.port_candidate(self.pending))
        with self.pending.operation_lock:
            self.assertIsNone(self.manager.port_candidate(self.pending))
        self.manager.armed_paths['port'] = time.monotonic() + 60
        self.assertIsNone(self.manager.port_candidate(self.pending))

    def test_batch_reservation_suppresses_candidates_until_worker_finishes(self):
        from decklab_core.native_batch_identify import BatchTaskStore
        tasks = self.manager.tasks
        store = BatchTaskStore(self.owner, Mock())
        store.get = Mock(return_value={})
        with patch('decklab_core.tasks.threading.Thread') as thread:
            tasks.start_owned('web', '', lambda *_: ('batch', False), store, Mock())
            thread.return_value.start.assert_called_once()
            self.assertNotIn('port_candidate', str(self.listing()))
            tasks._active.clear()
            self.assertIn('port_candidate', str(self.listing()))

    def test_one_timeout_per_inventory_and_station_wide_recovery(self):
        failed = dict(version=1, status=503, detail='board catalogue read timed out')
        with patch.object(self.owner, '_dispatch', return_value=failed) as calls:
            for retry_at in (0, None, 0):
                if retry_at is not None:
                    self.owner._retry_at = retry_at
                rows = self.get()[1]['devices']
                self.assertTrue(all(r['registry_degraded'] for r in rows))
                self.assertEqual(calls.call_count, int(retry_at is not None))
                calls.reset_mock()
        self.owner._retry_at = 0
        self.assertFalse(any(r.get('registry_degraded') for r in self.get()[1]['devices']))
        self.assertEqual(self.owner.health()['state'], 'ok')

    def test_last_row_failure_disables_every_row(self):
        for detail in ('board catalogue read timed out', '设备探测设置读取失败'):
            def fail_pending(request, deadline):
                if request.get('action') == 'probe-settings' and request.get('port') == 'port':
                    return dict(version=1, status=503, detail=detail)
                return self.dispatch(request, deadline)

            self.owner._retry_at = 0
            with patch.object(self.owner, '_dispatch', fail_pending):
                status, body = self.get()
                self.assertEqual(status, 200)
                for row in body['devices']:
                    self.assertTrue(row['registry_degraded'])
                    self.assertIsNone(row['input_owner'])
                    self.assertIsNone(row['operation'])
                    self.assertFalse(any(link['capabilities'] for link in row['links'].values()))

    def test_expired_usb_presence_is_historical_during_degradation(self):
        self.owner._slow_sequence = 1
        self.manager._flash_presence['C'] = dict(connected=True, seen=time.time() - 16,
            wiring=dict(state='verified', path='1-2', speed_mbps=480, windows_selector={}))
        with patch.object(self.online, 'simulated', False), \
                patch('decklab_core.usb_topology.serial_usb_path', return_value=''), \
                patch('decklab_core.usb_topology.usb_device', return_value={}):
            row = next(r for r in self.get()[1]['devices'] if r['serial'] == 'C')
        self.assertFalse(row['flash_connected'])
        self.assertEqual(row['usb_wiring']['flash'], dict(state='last_verified', path='1-2'))

    def test_degraded_inventory_and_health_survive_slow_or_dead_registry(self):
        with patch.object(self.owner, 'board_lease', side_effect=RegistryUnavailable()):
            rows = self.listing()
            online, = [r for r in rows if r['serial'] == 'C']
            self.assertTrue(online['registry_degraded'])
            self.assertIsNone(online['input_owner'])
        self.owner._slow_sequence = 1
        status, body = self.get('/api/health')
        self.assertEqual((status, body['registry']['state']), (200, 'degraded'))
        self.assertTrue(all(r['registry_degraded'] for r in self.listing()))
        self.owner.available.return_value = False
        self.assertEqual(self.get('/api/health')[0], 503)

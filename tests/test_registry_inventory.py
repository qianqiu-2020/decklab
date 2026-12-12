"""Run the inventory paths with an in-memory registry wire and simulated UARTs."""
from io import BytesIO
from contextlib import ExitStack, contextmanager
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
from decklab_core.tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskContext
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
        return self.listing_response(grant, compact)['devices']

    def listing_response(self, grant=None, compact=True, device=''):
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
        return adapter.devices(compact=compact, device=device)

    def test_compact_directory_preserves_only_boolean_status_across_filters(self):
        for empty in (False, True):
            if empty:
                self.manager.devices.clear()
                self.manager.boards.clear()
            for degraded in (True, False):
                self.owner._slow_sequence = 1 if degraded else None
                for scope in (None, 'all', 'device', 'connection'):
                    grant = dict(scope=scope, revocation_generation=1, actor='shared-agent/0000000000000000',
                                 serial='missing', connection_id='old') if scope else None
                    for selector in ('', 'missing'):
                        with self.subTest(empty=empty, degraded=degraded, scope=scope, selector=selector):
                            compact = self.listing_response(grant, device=selector)
                            full = self.listing_response(grant, compact=False, device=selector)
                            self.assertEqual(set(compact), {'devices', 'server_time', 'registry_degraded'})
                            self.assertIs(compact['registry_degraded'], degraded)
                            self.assertIs(full['registry_degraded'], degraded)
                            expected = 0 if empty or selector or scope in ('device', 'connection') else 4
                            self.assertEqual(len(compact['devices']), expected)
                            self.assertEqual(len(full['devices']), expected)
                            if scope:
                                self.assertFalse(any('port_candidate' in row for row in compact['devices']))

    def test_compact_directory_omits_diagnostics_and_non_boolean_status(self):
        payload = {'devices': [], 'server_time': 1, 'registry': {'timeouts': 42}}
        adapter = Adapter(SimpleNamespace(url='https://example.test', token='', actor='web', timeout=1),
                          client_factory=lambda *_: SimpleNamespace(request=lambda _: payload, serial=''))
        for value in (None, 1, 'true', {'state': 'degraded'}):
            if value is not None:
                payload['registry_degraded'] = value
            self.assertIs(adapter.devices(), payload)
            self.assertEqual(adapter.devices(compact=True), {'devices': [], 'server_time': 1})
        payload['registry_degraded'] = True
        self.assertEqual(adapter.devices(compact=True), {'devices': [], 'server_time': 1, 'registry_degraded': True})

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

    def test_scan_rechecks_handoff_after_label_and_admission_before_attach(self):
        for delay in ('label', 'admission', 'none', 'unknown'):
            with self.subTest(delay=delay), patch.object(handoff.time, 'time', return_value=1119) as wall, \
                    patch.object(handoff.time, 'monotonic', return_value=2119) as tick:
                path = self.owner._base / 'handoff.json'
                entry = dict(by_path='port', dev='fixture', serial='A', identity=[1, 2, 3],
                             terminal_snapshot={'off': 10}, terminal_geometry={'cols': 100, 'rows': 30})
                path.write_text(json.dumps(dict(version=1, created=1000, boot_id='boot', connections=[entry])))
                with patch.object(handoff, '_boot_id', return_value='boot'):
                    window = handoff.consume(path)
                self.assertTrue(window.fresh)
                manager = self.manager
                manager.devices.clear()
                manager.boards['A'].connection = None
                manager._handoff_window = window
                manager.handoff = {'port': entry}
                manager.handoff_candidates.clear()
                self.calls.clear()
                admit = self.owner._admit_call

                def expire():
                    wall.return_value, tick.return_value = 1122, 2122

                @contextmanager
                def admission(serial):
                    with admit(serial):
                        if delay == 'admission' and self.calls[-1:] == [('board-directory', 'attachment')]:
                            expire()
                        yield

                def dispatch(request, deadline):
                    self.assertNotIn('before_dispatch', request)
                    result = self.dispatch(request, deadline)
                    if request.get('action') == 'lookup':
                        result['directory']['record']['board'] = manager.boards['A'].record
                    if request.get('action') == 'attachment' and delay == 'label':
                        expire()
                    if request.get('action') == 'attach-connection':
                        if delay == 'unknown':
                            expire()
                            raise RegistryUnavailable()
                        result['identity'] = {'changed': True}
                    return result

                with patch.object(self.owner, '_dispatch', dispatch), patch.object(self.owner, '_admit_call', admission), \
                        patch.object(manager, '_discover', return_value={'port': ('fixture', (1, 2, 3))}), \
                        patch('decklab_core.terminal_state.SharedTerminal.restore', return_value=True) as restore, \
                        patch('decklab_core.devices.threading.Thread'):
                    if delay == 'unknown':
                        with self.assertRaises(RegistryOutcomeUnknown):
                            manager.scan()
                        self.assertEqual(self.calls.count(('board-identity', 'attach-connection')), 1)
                        self.assertNotIn('port', manager.devices)
                        restore.assert_not_called()
                        continue
                    manager.scan()
                device = manager.devices['port']
                fresh = delay == 'none'
                self.assertEqual(device.serial, 'A' if fresh else '')
                self.assertEqual(self.calls.count(('board-identity', 'attach-connection')), int(fresh))
                self.assertEqual(self.calls.count(('board-directory', 'attachment')), 1)
                self.assertEqual(restore.call_count, int(fresh))
                if not fresh:
                    self.assertIsNone(manager.boards['A'].connection)
                    self.assertEqual(manager.handoff_candidates['port'], {'A': 1000})
                    self.assertIsNone(device.terminal.geometry)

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

    def arm(self, device):
        device.auto_identify = True
        device.auto_identify_until = time.monotonic() + 120
        self.manager.armed_paths[device.by_path] = device.auto_identify_until

    def test_linux_and_windows_capture_survive_degraded_swap(self):
        from decklab_core import uart_native, windows_manager

        for capture, handle_type in ((Manager, uart_native.NativeUartCapture),
                                     (windows_manager.WindowsManager, uart_native.NativeComCapture)):
            with self.subTest(capture=capture), ExitStack() as stack:
                device = self.connect(capture.__name__)
                self.arm(device)
                connection = device.connection_id
                handle = Mock(spec=handle_type)
                handle.close.return_value = (True, ())
                device.fd = handle
                stack.enter_context(patch.object(self.manager, '_matches', return_value=True))
                stack.enter_context(patch.object(self.manager, '_close_reader', capture._close_reader))
                stack.enter_context(patch.object(windows_manager.list_ports, 'comports', return_value=[]))
                stack.enter_context(patch.object(uart_native, 'open_com', return_value=handle))
                stack.enter_context(patch.object(device, '_say'))
                stack.enter_context(patch.object(device.log, 'consume', side_effect=lambda b, *a, **k: b.decode()))
                stack.enter_context(patch.object(device.terminal.screen, 'feed', return_value=[]))
                write = stack.enter_context(patch.object(device, '_write'))
                identified = threading.Event()
                probe = stack.enter_context(patch.object(device, 'run_probe',
                    side_effect=lambda **kw: identified.set() or {'ok': True}))
                failed = threading.Event()
                settings = self.manager.board_registry.get_probe_settings

                def read_settings(path):
                    try:
                        return settings(path)
                    except RegistryUnavailable:
                        failed.set()
                        raise

                stack.enter_context(patch.object(self.manager.board_registry, 'get_probe_settings', read_settings))

                def frames():
                    self.owner._slow_sequence = 1
                    yield b'booting\n', True
                    yield b'board login: ', True
                    self.assertTrue(failed.wait(1))
                    self.assertEqual(device.bytes, len(b'booting\nboard login: '))
                    self.assertEqual(device.connection_id, connection)
                    self.assertTrue(device.present)
                    probe.assert_not_called()
                    write.assert_not_called()
                    self.owner._slow_sequence = None
                    until = time.monotonic() + 2
                    while device.auto_identify_started and time.monotonic() < until:
                        time.sleep(.01)
                    device._identify_retry_at = 0
                    yield b'\nboard login: ', True
                    self.assertTrue(identified.wait(1))
                    self.assertEqual(device.connection_id, connection)
                    self.assertIs(device.fd, handle)
                    device.capture_paused.set()
                    yield b'', True

                handle.receive.side_effect = frames()
                capture._capture(self.manager, device)
                probe.assert_called_once()
                self.assertTrue(device.present)
                self.assertFalse(device.stop.is_set())
                self.assertEqual(device.bytes, len(b'booting\nboard login: \nboard login: '))

    def test_terminal_reply_authorization_does_not_block_capture(self):
        device = self.pending
        entered, release = threading.Event(), threading.Event()
        workers = []

        def slow(*args):
            workers.append(threading.current_thread())
            entered.set()
            release.wait(2)
            raise RegistryUnavailable()

        with patch.object(device.log, 'consume', side_effect=lambda b, *a, **k: b.decode()), \
                patch.object(device.terminal.screen, 'feed', side_effect=[['reply'], []]), \
                patch.object(device, '_protocol_reply_locked', slow):
            try:
                device.append(b'first')
                self.assertTrue(entered.wait(1))
                self.assertIsNot(workers[0], threading.current_thread())
                device.append(b'second')
                self.assertEqual(device.bytes, 11)
            finally:
                release.set()
                for thread in workers:
                    if thread is not threading.current_thread():
                        thread.join(1)
        self.assertFalse(device._reply_running)

    def test_slow_probe_preferences_never_authorize_a_stale_connection(self):
        for change in ('manual', 'connection', 'deadline', 'disarm'):
            device = self.connect(change)
            self.arm(device)
            worker = []
            entered, release = threading.Event(), threading.Event()

            def settings(path):
                worker.append(threading.current_thread())
                entered.set()
                release.wait(2)
                return {'mode': 'manual' if change == 'manual' else 'linux', 'command': ''}

            with patch.object(self.manager.board_registry, 'get_probe_settings', settings), \
                    patch.object(device, 'run_probe') as probe:
                device._maybe_auto_identify('board login: ')
                self.assertTrue(entered.wait(1))
                self.assertIsNot(worker[0], threading.current_thread())
                if change == 'connection':
                    device.connection_id = 'new'
                elif change == 'deadline':
                    device.auto_identify_until = time.monotonic() - 1
                elif change == 'disarm':
                    self.manager.disarm(change)
                release.set()
                worker[0].join(1)
                probe.assert_not_called()
                if change == 'connection':
                    self.assertIn(change, self.manager.armed_paths)

    def test_empty_inventory_reports_local_registry_state_without_queries(self):
        self.manager.devices.clear()
        self.manager.boards.clear()

        def check(expected):
            status, body = self.get()
            self.assertEqual(status, 200)
            self.assertEqual(body['devices'], [])
            self.assertIs(body['registry_degraded'], expected)
            self.assertNotIn('registry', body)
            self.assertFalse(self.calls)

        check(False)
        self.owner._slow_sequence = 1
        check(True)
        self.owner._slow_sequence = None
        self.owner._worker_slow = True
        check(True)
        self.owner._worker_slow = False
        check(False)
        self.owner.available.return_value = False
        check(True)

    def test_loop_defers_pending_capture_log_after_mid_scan_timeout(self):
        manager = self.manager
        manager._discover = lambda: {key: (d.dev, d.identity) for key, d in manager.devices.items()}
        manager.maintenance.last_run = time.time()
        manager.artifacts_checked = time.monotonic()
        self.online.capture_event('serial-capture-started')
        list_devices = manager.all_devices
        writes = []

        def dispatch(request, deadline):
            result = self.dispatch(request, deadline)
            if request.get('action') == 'status':
                return dict(version=1, status=503, detail='board-lease timed out')
            if request.get('action') == 'capture-log':
                writes.extend(request['capture'])
                result['terminal'] = {'changed': True}
            return result

        def devices():
            result = list_devices()
            if not self.owner.health()['timeouts']:
                with self.assertRaises(RegistryUnavailable):
                    self.owner.board_lease('status', serial='C')
            return result

        with patch.object(self.owner, '_dispatch', dispatch), patch.object(manager, 'all_devices', devices), \
                patch.object(manager.board_usage, 'tick'), \
                patch.object(manager.stopping, 'wait', side_effect=lambda _: manager.stopping.set()):
            manager.loop()
            self.assertEqual(self.owner.health()['state'], 'degraded')
            self.assertFalse(writes)
            self.assertEqual(len(manager.terminal_registry._capture_pending), 1)
            self.owner._retry_at = 0
            manager.stopping.clear()
            manager.loop()
            self.assertEqual(self.owner.health()['state'], 'ok')
            self.assertTrue(manager.terminal_registry.flush_capture_events())
            self.assertEqual([row['event']['event'] for row in writes], ['serial-capture-started'])

    def test_inventory_waits_for_admission_once_and_next_listing_recovers(self):
        for gate in ('lock', 'serial'):
            with self.subTest(gate=gate), ExitStack() as stack:
                stack.enter_context(patch('decklab_core.native_registry_owner.ADMISSION_TIMEOUT', .02))
                if gate == 'lock':
                    lock = threading.Lock()
                    stack.enter_context(lock)
                    blocked = Mock(wraps=lock)
                    stack.enter_context(patch.object(self.owner, '_lock', blocked))
                    attempts = blocked.acquire
                else:
                    stack.enter_context(patch.object(self.owner, '_serial_authorization_count', 1))
                    condition = self.owner._serial_authorizations
                    attempts = stack.enter_context(patch.object(condition, 'wait_for', wraps=condition.wait_for))
                self.calls.clear()
                status, body = self.get()
                self.assertEqual(status, 200)
                self.assertTrue(body['registry_degraded'])
                self.assertTrue(all(row['registry_degraded'] for row in body['devices']))
                self.assertFalse(self.calls)
                self.assertEqual(self.owner.health()['timeouts'], 0)
                self.assertEqual(attempts.call_count, 1)
            self.assertFalse(self.get()[1]['registry_degraded'])
            self.assertTrue(self.calls)

    def test_one_timeout_per_inventory_and_station_wide_recovery(self):
        failed = dict(version=1, status=503, detail='board catalogue read timed out')
        with patch.object(self.owner, '_dispatch', return_value=failed) as calls:
            for retry_at in (0, None, 0):
                if retry_at is not None:
                    self.owner._retry_at = retry_at
                body = self.get()[1]
                self.assertIs(body['registry_degraded'], True)
                self.assertTrue(all(r['registry_degraded'] for r in body['devices']))
                self.assertEqual(calls.call_count, int(retry_at is not None))
                calls.reset_mock()
        self.owner._retry_at = 0
        recovered = self.get()[1]
        self.assertIs(recovered['registry_degraded'], False)
        self.assertFalse(any(r.get('registry_degraded') for r in recovered['devices']))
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
                self.assertIs(body['registry_degraded'], True)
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
        self.assertEqual(row['usb_wiring']['flash'], dict(state='last_verified', path='1-2', current=False))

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

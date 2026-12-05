"""Collector integration with a real Go worker and read-only UART fixtures."""
from pathlib import Path
import itertools
import json
import os
import select
import shutil
import subprocess
import sys
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from decklab_core import adb_native, devices, transport, uart_native, usb_topology, windows_manager
from decklab_core.profiles import SerialSettings
from decklab_core.tasks import TaskError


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

    @unittest.skipUnless(sys.platform.startswith('linux'), 'fixture uses Linux USB sysfs')
    def test_linux_usb_inventory_preserves_tree_and_rejects_reused_attachments(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            for name, attributes in {
                    'usb3': {'speed': '5000', 'maxchild': '7'},
                    '3-1': {'devnum': '2', 'idVendor': '1234', 'idProduct': '0123',
                            'speed': '5000', 'maxchild': '2', 'product': ' USB   hub ', 'bcdDevice': '0100'},
                    '3-1.2': {'devnum': '3', 'idVendor': '18d1', 'idProduct': 'abcd',
                              'speed': '480', 'product': 'USB data', 'bDeviceClass': '11'},
                    '3-1.2:1.0': {'bInterfaceClass': 'FF', 'bInterfaceSubClass': '42',
                                  'bInterfaceProtocol': '01'}}.items():
                (root / name).mkdir()
                for attribute, value in attributes.items():
                    (root / name / attribute).write_text(value)
            interface = root / '3-1.2:1.0'
            (interface / 'driver').symlink_to('/sys/example/cdc_ncm')
            (interface / 'net' / 'usb0').mkdir(parents=True)
            connector = root / 'port3'
            connector.mkdir()
            hub_port = root / '3-0:1.0' / 'usb3-port1'
            hub_port.mkdir(parents=True)
            (hub_port / 'connector').symlink_to(connector)
            board = SimpleNamespace(key='fixture', present=True, snapshot=lambda: {
                'key': 'fixture', 'label': 'Board', 'serial': 'BOARD', 'dev': '', 'by_path': '',
                'alive': True, 'connection_id': 'uart-1'})
            manager = SimpleNamespace(hardware=SimpleNamespace(board_tests={}), all_devices=lambda: [board],
                                      adb_usb_paths={'BOARD': '3-1.2'}, refresh_flash_presence=lambda: None)
            with patch.object(usb_topology, 'USB_DEVICES', root):
                generation = usb_topology.usb_device('3-1.2')['generation']
                board.adb_wiring = {'serial': 'BOARD', 'connection_id': 'uart-1',
                                    'path': '3-1.2', 'generation': generation}
                with patch.object(uart_native, 'bundled_gateway', return_value=None):
                    original = usb_topology.usb_tree(manager)
                with patch.object(usb_topology, '_source_linux_usb', side_effect=AssertionError('Python inventory')):
                    native = usb_topology.usb_tree(manager)
                    self.assertEqual(native, original)
                    child = native['buses'][0]['children'][0]['children'][0]
                    self.assertEqual(child['bindings'][0]['kind'], 'adb')
                    self.assertEqual(native['physical'][0]['kind'], 'dock')
                    self.assertIsNone(self.worker.process, 'USB inventory blocked the UART worker')
                    (root / '3-1.2' / 'devnum').write_text('4')
                    replaced = usb_topology.usb_tree(manager)
                    child = replaced['buses'][0]['children'][0]['children'][0]
                    self.assertEqual(child['bindings'], [])
                    self.assertEqual(replaced['recorded'][0]['state'], 'last_verified')
                    with patch.object(usb_topology, 'USB_DEVICES', root / 'missing'):
                        self.assertFalse(usb_topology.usb_tree(manager)['available'])

    def start_capture(self, directory, target):
        master, slave = os.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        port = directory / 'capture-anchor'
        port.symlink_to(os.ttyname(slave))
        for name, value in (('decklab_core.devices.BY_PATH', str(directory)),
                            ('decklab_core.device.BY_PATH', str(directory)),
                            ('decklab_core.device.LOG_ROOT', str(directory / 'logs'))):
            override = patch(name, value)
            override.start()
            self.addCleanup(override.stop)
        station = adb_native.StationAdbWorker()
        self.addCleanup(station.close)
        override = patch.object(adb_native, '_worker', station)
        override.start()
        self.addCleanup(override.stop)
        # Keep these bytes queued before the packaged path opens the tty.
        import tty
        tty.setraw(slave)
        os.write(master, target)
        manager = devices.Manager()
        self.addCleanup(manager.close)
        with patch.object(devices, 'open_serial', side_effect=AssertionError('Python capture fallback')):
            manager.scan()
            device = manager.devices[port.name]
            self.wait_until(lambda: target in device.read(0)[1])
        return manager, station, device, port, master, slave

    def wait_until(self, condition):
        deadline = time.monotonic() + 3
        while not condition():
            self.assertLess(time.monotonic(), deadline, 'native PTY collector did not advance')
            time.sleep(.01)

    @unittest.skipUnless(sys.platform.startswith('linux'), 'requires a Linux PTY')
    def test_go_reader_owns_pty_archives_bytes_and_releases_before_handoff(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        marker = b'queued before attach\r\n'
        manager, station, device, port, master, slave = self.start_capture(Path(temporary.name), marker)
        self.assertIsInstance(device.fd, adb_native.NativeUartCapture)
        self.assertIn('queued before attach', Path(device.logpath).read_text())
        handle = next(item.name for item in Path('/proc/%d/fd' % station._process.pid).iterdir()
                      if os.readlink(item) == os.ttyname(slave))
        flags = Path('/proc/%d/fdinfo/%s' % (station._process.pid, handle)).read_text().split('flags:')[1].split()[0]
        self.assertEqual(int(flags, 8) & os.O_ACCMODE, os.O_RDONLY)
        settings = transport.termios.tcgetattr(slave)
        with self.assertRaisesRegex(OSError, '占用'):
            uart_native.open_capture(str(port), device.identity, SerialSettings(9600))
        self.assertEqual(transport.termios.tcgetattr(slave), settings)
        self.assertTrue(device.send('writer-only marker\r')[0])
        self.assertTrue(select.select([master], [], [], 1)[0])
        self.assertEqual(os.read(master, 65536), b'writer-only marker\r')

        connection_id = device.connection_id
        with manager.exclusive_serial(device, lambda: None):
            self.assertIsNone(device.fd)
            reader = transport.open_serial(str(port), identity=device.identity, settings=device.serial_settings)
            os.close(reader)
        self.wait_until(lambda: device.fd is not None)
        self.assertEqual(device.connection_id, connection_id)
        os.write(master, b'capture resumed\r\n')
        self.wait_until(lambda: b'capture resumed' in device.read(0)[1])
        self.assertIn('capture resumed', Path(device.logpath).read_text())

    @unittest.skipUnless(sys.platform.startswith('linux'), 'requires a Linux PTY')
    def test_native_reader_rechecks_identity_and_fences_unconfirmed_close(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        manager, _, device, port, _, slave = self.start_capture(Path(temporary.name), b'started\r\n')
        before = transport.termios.tcgetattr(slave)
        dev, inode, rdev = device.identity
        with self.assertRaisesRegex(OSError, '重新枚举'):
            uart_native.open_capture(str(port), (dev, inode + 1, rdev), SerialSettings(9600))
        self.assertEqual(transport.termios.tcgetattr(slave), before)

        release = device.fd.close

        def missing_acknowledgement():
            released, buffered = release()
            self.assertTrue(released)
            return False, buffered

        with patch.object(device.fd, 'close', side_effect=missing_acknowledgement):
            with self.assertRaisesRegex(TaskError, 'serial release'):
                with manager.exclusive_serial(device, lambda: None):
                    self.fail('external tool received an unproven reader release')
        self.assertTrue(device.stop.is_set())
        self.assertFalse(device.snapshot()['alive'])

    @unittest.skipUnless(sys.platform.startswith('linux'), 'requires a Linux PTY')
    def test_native_capture_retires_old_reader_when_alias_moves(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        manager, station, old, port, _, slave = self.start_capture(Path(temporary.name), b'old port sample\r\n')
        replacement_input, replacement_tty = os.openpty()
        self.addCleanup(os.close, replacement_input)
        self.addCleanup(os.close, replacement_tty)
        port.unlink()
        port.symlink_to(os.ttyname(replacement_tty))

        def replacement_ready():
            manager.scan()
            current = manager.devices[port.name]
            return current is not old and current.fd is not None

        self.wait_until(replacement_ready)
        current = manager.devices[port.name]
        self.assertIsNone(old.fd)
        self.assertNotEqual(current.connection_id, old.connection_id)
        self.assertEqual(current.dev, os.ttyname(replacement_tty))
        handles = Path('/proc/%d/fd' % station._process.pid)
        self.assertNotIn(os.ttyname(slave), [os.readlink(item) for item in handles.iterdir()])
        os.write(replacement_input, b'replacement port sample\r\n')
        self.wait_until(lambda: b'replacement port sample' in current.read(0)[1])
        self.assertNotIn(b'replacement port sample', old.read(0)[1])

    def test_windows_manager_preserves_legacy_keys_and_fingerprints(self):
        def port(name, usb_location):
            return SimpleNamespace(device=name, vid=111, pid=222, serial_number='fixture', location=usb_location,
                                   interface='调试接口 (COM12)', hwid='fixture')

        rows = [port('COM12', '1-2'), port('COM15', '1-2'), port('COM20', '2-3')]
        manager = windows_manager.WindowsManager()
        self.addCleanup(manager.close)
        with patch.object(windows_manager.list_ports, 'comports', return_value=rows), \
                patch.object(uart_native, 'native_windows_snapshot', return_value=None):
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
        from decklab_core.hardware import HardwareBook
        from decklab_core.mcp_host import MCPHost
        from test_board_links import BoardLinksTests
        from test_connection_access import api_request, protected_connection
        from test_control_slots import slot, ONE, URL, TOKEN

        with tempfile.TemporaryDirectory() as base, patch('decklab_core.mcp_host.BASE', base), \
                patch.object(MCPHost, '_native_gateway', return_value=self.binary), protected_connection() as fixture, \
                MCPHost(fixture.url) as host:
            fixture.control.mcp_host = host
            board = BoardLinksTests.attach_board(fixture)
            fixture.manager.hardware = HardwareBook({
                'boards': {board.serial:{'control':{'provider':'esphome-board', 'controller_key':'controller-usb',
                                                  'controller_identity':'fixture-unit', 'slot':1, 'allow_agent':True}}},
                'home_assistant': {URL:{'secret_token':TOKEN,
                                        'slots':{ONE:dict(slot('controllerA'), serial=board.serial, allow_agent=True)}}},
            })
            token, _ = fixture.grant_store.issue('device', board.serial)
            with patch.object(fixture.manager.adb_discovery, 'start', side_effect=AssertionError('probe requested')), \
                    patch('decklab_core.board_links._python_links', side_effect=AssertionError('used Python capabilities')):
                status, web = api_request(fixture.url, '/api/devices', fixture.owner_token)
                self.assertEqual(status, 200, web)
                cli = subprocess.check_output([sys.executable, str(Path(__file__).resolve().parents[1] / 'decklabctl.py'),
                    '--url', fixture.url, 'devices'], env={**os.environ, 'DECKLAB_TOKEN': token}, text=True, encoding='utf-8')
                links = web['devices'][0]['links']
                self.assertEqual(links['control']['routes']['reset'], ['esphome-board','home-assistant'])
                self.assertNotIn(TOKEN, json.dumps(links))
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

    def test_projection_matches_existing_capabilities_across_batches_and_roles(self):
        from decklab_core.board_links import board_links_many
        from test_board_links import BoardLinksTests

        fixture = BoardLinksTests()
        fixture.setUp()
        fixture.manager.store.has_conflict = lambda serial: int(serial.rsplit('-', 1)[-1]) % 7 == 0
        observations = []
        states = ('verified', 'registered', 'last_verified', 'ambiguous', '')
        for number in range(129):
            serial = 'SAMPLE-' + str(number)
            if number % 5 == 1:
                fixture.book.boards[serial] = {}
            wiring = {'serial': {'path': '1-2'}, 'adb': {'state': states[number % 5], 'path': '2-3'},
                      'flash': {'state': states[number // 2 % 5], 'path': '3-4'}}
            snapshot = {'serial': serial if number % 19 else '', 'alive': number % 3 != 1,
                        'last_dev': 'tty-fixture' if number % 2 else '', 'usb_wiring': wiring,
                        'identity_error': 'fixture' if number % 11 == 0 else '',
                        'info': {'ips': ['eth0 192.0.2.2/24'] if number % 2 else [], 'sshd': 'active'},
                        'ssh_settings': {'saved': number % 4 == 0}}
            sessions = {'fixture': SimpleNamespace(kind='ssh', closed=False, fd=1)} if number % 13 == 0 else {}
            observations.append((SimpleNamespace(sessions_lock=threading.RLock(), ssh_sessions=sessions), snapshot))
        for actor in ('web', 'agent:fixture'):
            with patch.object(uart_native, 'bundled_gateway', return_value=None):
                expected = board_links_many(fixture.manager, observations, actor, fixture.book)
            with patch.object(self.worker, 'request', wraps=self.worker.request) as request:
                native = board_links_many(fixture.manager, observations, actor, fixture.book)
            self.assertEqual(native, expected)
            self.assertEqual([len(call.args[1]['evidence']) for call in request.call_args_list], [64, 64, 1])

    def test_native_board_identity_matches_existing_precedence_and_errors(self):
        from decklab_core.identity import select_identity
        from decklab_core.storage import IdentityError

        observed = [
            {}, {'serial': ' 0123456789ABCDEF ', 'soc_serial': '芯片-01'},
            {'serial': 'SAMPLE-01', 'uboot_version': 'U-Boot fixture', 'eeprom_serial': 'SAMPLE-EEPROM'},
            {'serial': 'SAMPLE-01', 'soc_serial': '0061020304050607', 'soc_family': 'spacemit socs', 'soc_id': 'K1-6370'},
            {'serial': 'Aİ', 'soc_serial': 'ai\u0307'},
            {'serial': 'SAMPLE-01', 'boot_marker': 'boot-8f0d2391-fc93-4ed2-bc41-6f6d4f2fef66'},
            {'serial': 'SAMPLE-01', 'eeprom_serial': 'bad\tEEPROM', 'soc_serial': '007FFFFFFFFFFFFF',
             'soc_family': 'spacemit socs', 'soc_id': 'K1-6370'},
        ]

        def outcome(fields, flags):
            try:
                return select_identity(fields, *flags)
            except IdentityError as error:
                return str(error)

        for fields in observed:
            for flags in itertools.product((False, True), repeat=5):
                with patch.object(uart_native, 'bundled_gateway', return_value=None):
                    expected = outcome(fields, flags)
                self.assertEqual(outcome(fields, flags), expected, (fields, flags))

    def test_native_identification_persists_the_original_archive_and_conflict(self):
        from decklab_core.storage import IdentityError, Store

        with tempfile.TemporaryDirectory() as root, patch('decklab_core.device.LOG_ROOT', root), \
                patch.object(devices, 'LOG_ROOT', root), \
                patch('decklab_core.identity._source_identity', side_effect=AssertionError('used Python identity')):
            registry = Path(root) / 'registry.sqlite3'
            store = Store(str(registry))
            manager = devices.Manager(store)
            try:
                one = devices.Device('port-one', '/fixture/tty-one', manager)
                one.present = True
                manager.devices[one.by_path] = one
                one.append(b'fixture console output\n')
                manager.identify(one, {'serial': 'FIRMWARE', 'eeprom_serial': 'BOARD-FIXTURE', 'hostname': 'fixture'})
                one.close_log()
                self.assertEqual(one.serial, 'BOARD-FIXTURE')
                self.assertEqual(one.record['info']['serial_source'], 'eeprom-onie')
                self.assertEqual(Path(one.stable_dir()).name, 'BOARD-FIXTURE')

                two = devices.Device('port-two', '/fixture/tty-two', manager)
                two.present = True
                manager.devices[two.by_path] = two
                with patch.object(self.worker, 'request', side_effect=uart_native.UartDiscoveryError('native unavailable')):
                    with self.assertRaises(uart_native.UartDiscoveryError):
                        manager.identify(two, {'serial': 'OTHER-BOARD'})
                self.assertIsNone(store.get('OTHER-BOARD'))
                self.assertFalse(two.serial)
                with self.assertRaisesRegex(IdentityError, '另一个串口'):
                    manager.identify(two, {'eeprom_serial': 'BOARD-FIXTURE'})
                self.assertFalse(two.serial)
                self.assertIs(manager.boards['BOARD-FIXTURE'].connection, one)
            finally:
                manager.close()
                store.close()

            restored = Store(str(registry))
            try:
                self.assertEqual(restored.get('BOARD-FIXTURE')['info']['identity_status'], 'confirmed')
                self.assertTrue(restored.has_conflict('BOARD-FIXTURE'))
                archives = (Path(root) / 'BOARD-FIXTURE').glob('*.log')
                self.assertTrue(any(b'fixture console output' in path.read_bytes() for path in archives))
            finally:
                restored.close()

    def test_native_reconciliation_does_not_replace_a_live_reader(self):
        from decklab_core.storage import Store

        with tempfile.TemporaryDirectory() as root, patch('decklab_core.device.LOG_ROOT', root), \
                patch.object(devices, 'LOG_ROOT', root), \
                patch.object(devices, '_source_attachment_plan', side_effect=AssertionError('used Python plan')), \
                patch.object(devices, '_source_archive_choice', side_effect=AssertionError('used Python archive')):
            store = Store(str(Path(root) / 'registry.sqlite3'))
            manager = devices.Manager(store)
            finished = threading.Event()
            reader = threading.Thread(target=finished.wait, daemon=True)
            try:
                port = 'fixture-host-port'
                previous = devices.Device(port, '/fixture/tty-before', manager)
                previous.identity = (2, 3, 4)
                previous.present = True
                manager.devices[port] = previous
                manager.identify(previous, {'serial': 'BOARD-OLD', 'hostname': 'fixture'})
                previous.thread = reader
                reader.start()
                candidate = {port: ('/fixture/tty-after', (2, 5, 4))}
                with patch.object(manager, '_discover', return_value=candidate), patch.object(manager, '_capture') as capture:
                    with patch.object(self.worker, 'request', side_effect=uart_native.UartDiscoveryError('native unavailable')):
                        with self.assertRaises(uart_native.UartDiscoveryError):
                            manager.scan()
                    self.assertTrue(previous.present)
                    self.assertFalse(previous.stop.is_set())
                    self.assertIs(manager.devices[port], previous)
                    manager.scan()
                    self.assertTrue(previous.stop.is_set())
                    self.assertIs(manager.devices[port], previous)
                    capture.assert_not_called()
                    finished.set()
                    reader.join(2)
                    manager.scan()
                replacement = manager.devices[port]
                replacement.thread.join(2)
                capture.assert_called_once_with(replacement)
                self.assertNotEqual(replacement.connection_id, previous.connection_id)
                self.assertEqual(replacement.serial, previous.serial)
                self.assertIs(replacement._sessions, previous._sessions)
                self.assertEqual(replacement.stable_dir(), previous.stable_dir())
            finally:
                finished.set()
                if reader.is_alive():
                    reader.join(2)
                manager.close()
                store.close()

    def test_native_archive_failure_preserves_handoff_until_attachment_is_created(self):
        from decklab_core.storage import Store

        with tempfile.TemporaryDirectory() as root, patch('decklab_core.device.LOG_ROOT', root), \
                patch.object(devices, 'LOG_ROOT', root):
            store = Store(str(Path(root) / 'registry.sqlite3'))
            key, dev, serial, identity = 'fixture-path', '/fixture/tty0', 'KNOWN-BOARD', (2, 3, 4)
            store.bind({'serial': serial}, key, dev)
            handoff = {'by_path': key, 'dev': dev, 'serial': serial, 'identity': list(identity)}
            manager = devices.Manager(store, [handoff])
            exchange = self.worker.request

            def fail_archive(binary, document):
                if document['mode'] == 'choose-attachment-archive':
                    raise uart_native.UartDiscoveryError('native archive unavailable')
                return exchange(binary, document)

            try:
                with patch.object(manager, '_discover', return_value={key: (dev, identity)}), \
                        patch.object(manager, '_capture') as capture:
                    with patch.object(self.worker, 'request', side_effect=fail_archive):
                        with self.assertRaises(uart_native.UartDiscoveryError):
                            manager.scan()
                    self.assertEqual(manager.handoff[key], handoff)
                    self.assertNotIn(key, manager.devices)
                    capture.assert_not_called()
                    manager.scan()
                self.assertEqual(manager.devices[key].serial, serial)
                self.assertFalse(manager.handoff)
            finally:
                manager.close()
                store.close()

    def test_installed_gateway_absence_cannot_fall_back_to_python(self):
        folder = Path(self.directory.name)
        (folder / 'installation.json').write_text('{}', encoding='utf-8')
        anchor = folder / 'decklab_core'
        anchor.mkdir()
        with patch.object(uart_native, 'bundled_gateway', return_value=None), \
                patch.object(uart_native, '__file__', str(anchor / 'uart_native.py')):
            with self.assertRaisesRegex(uart_native.UartDiscoveryError, '安装目录缺少'):
                uart_native.station_gateway()

    def test_native_scan_discards_a_plan_if_the_previous_reader_stops(self):
        manager = devices.Manager()
        self.addCleanup(manager.close)
        key, dev, identity = 'fixture-path', '/fixture/tty0', (2, 3, 4)
        previous = devices.Device(key, dev, manager)
        previous.identity = identity
        previous.present = True
        manager.devices[key] = previous
        exchange = self.worker.request

        def late_stop(binary, document):
            result = exchange(binary, document)
            if document['mode'] == 'reconcile-attachments':
                previous.stop.set()
            return result

        with patch.object(manager, '_discover', return_value={key: (dev, identity)}), \
                patch.object(manager, '_capture') as capture, patch.object(self.worker, 'request', side_effect=late_stop):
            manager.scan()
        self.assertIs(manager.devices[key], previous)
        self.assertTrue(previous.stop.is_set())
        capture.assert_not_called()

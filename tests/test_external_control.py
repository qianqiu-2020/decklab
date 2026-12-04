"""External driver tests use real local pipes with a controller fixture."""
from concurrent.futures import ThreadPoolExecutor
import importlib.util
import json
import os
from pathlib import Path
import select
import shutil
import sys
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from decklab_core.demo import DemoManager
from decklab_core.devices import Manager
from decklab_core.hardware import HardwareBook, helper_process
from decklab_core.serial_relay import coil_frame
from decklab_core.storage import Store
from decklab_core.task_actions import TaskActions
from decklab_core.tasks import TaskCancelled, TaskError


FIXTURE = '''
import json
from pathlib import Path
import sys
import time

path, behavior = Path(sys.argv[1]), sys.argv[2]

def emit(value):
    print(json.dumps({'jsonrpc': '2.0', **value}), flush=True)

request = json.loads(sys.stdin.readline())
assert request['method'] == 'driver.describe'
assert request['params'] == {'protocol': 1}
emit({'id': request['id'], 'result': {'id': 'fixture-driver', 'protocol': 2 if behavior == 'version' else 1,
                                     'actions': ['reset']}})
line = sys.stdin.readline()
if not line:
    raise SystemExit()
request = json.loads(line)
assert request['method'] == 'control.execute'
with path.open('a', encoding='utf-8') as log:
    print(json.dumps(request['params']), file=log)
if behavior == 'oversize':
    print('a' * 10000, flush=True)
    raise SystemExit()
if behavior == 'timeout':
    time.sleep(60)
if behavior == 'slot-gate' and request['params']['slot'] == 1:
    while not path.with_suffix('.gate').exists():
        time.sleep(.01)
if behavior == 'error':
    emit({'id': request['id'], 'error': {'code': -32000, 'message': 'fixture-private-response'}})
    raise SystemExit(1)
emit({'method': 'control.progress', 'params': {'id': request['id'], 'done': 1, 'total': 2}})
emit({'id': request['id'], 'result': {'outcome': 'acknowledged', 'receipt_id': 'fixture-controller-17'}})
'''


class ExternalControlTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.directory = Path(temporary.name)
        self.script = self.directory / 'fixture.py'
        self.record = self.directory / 'requests.jsonl'
        self.manifest = self.directory / 'driver.json'
        self.script.write_text(FIXTURE, encoding='utf-8')
        self.configure()

    def configure(self, mode='ok', **changes):
        self.manifest.write_text(json.dumps(dict({'protocol': 1, 'id': 'fixture-driver', 'actions': ['reset'],
            'platforms': ['linux', 'windows'], 'argv': [sys.executable, str(self.script), str(self.record), mode]},
            **changes)), encoding='utf-8')

    def route(self, slot=1, **changes):
        return {'control': dict({'provider': 'external', 'manifest': str(self.manifest),
            'controller': 'relay-test', 'slot': slot, 'actions': ['reset']}, **changes)}

    def board(self, book, serial='TEST-01'):
        return SimpleNamespace(serial=serial, manager=SimpleNamespace(
            hardware=book, lock=threading.RLock(), devices={}))

    def requests(self):
        if not self.record.exists():
            return []
        return [json.loads(line) for line in self.record.read_text(encoding='utf-8').splitlines()]

    def wait_for_request(self):
        deadline = time.monotonic() + 3
        while not self.requests() and time.monotonic() < deadline:
            time.sleep(.01)
        self.assertTrue(self.requests(), 'driver did not receive an execution request')

    def test_normal_shared_task_uses_bound_slot_and_replays_original_request(self):
        with patch('decklab_core.device.LOG_ROOT', str(self.directory / 'logs')), \
             patch('decklab_core.devices.LOG_ROOT', str(self.directory / 'logs')):
            store = Store(str(self.directory / 'store.sqlite3'))
            self.addCleanup(store.close)
            manager = DemoManager(store)
            self.addCleanup(manager.close)
        a = manager.resolve('demo-k1')
        b = manager.resolve('demo-k3')
        manager.hardware = HardwareBook({'boards': {a.serial: self.route(0), b.serial: self.route(2, allow_agent=True)}})
        actions = TaskActions(manager)
        for device, slot, actor in ((a, 0, 'web'), (b, 2, 'fixture-agent')):
            self.assertEqual(manager.hardware.available(device.serial, 'web')['providers'], {'reset': 'external'})
            input_args = {'kind': 'hardware-reset', 'serial': device.serial, 'connection_id': device.connection_id,
                          'request_id': 'reset-' + device.serial}
            if slot == 0:
                self.assertEqual(actions.start(input_args, device, 'fixture-agent').status, 403)
                self.assertEqual(self.requests(), [])
            task_store = manager.tasks.store
            with patch.object(task_store, 'update', wraps=task_store.update) as updates:
                response = actions.start(input_args, device, actor)
                self.assertEqual(response.status, 202, response.payload)
                task_id = response.payload['task']['id']
                deadline = time.monotonic() + 3
                task = task_store.get(task_id)
                while task['state'] in ('queued', 'running') and time.monotonic() < deadline:
                    time.sleep(.01)
                    task = task_store.get(task_id)
            self.assertTrue(any((call.kwargs.get('progress') or {}).get('total') == 2
                                for call in updates.call_args_list))
            self.assertEqual(task['state'], 'completed', task)
            self.assertEqual(task['outcome'], 'acknowledged')
            self.assertEqual(task['result']['driver_receipt_id'], 'fixture-controller-17')
            self.assertEqual(task['result']['control']['slot'], slot)
            self.assertEqual(actions.start(input_args, device, actor).payload['task']['id'], task_id)
        self.assertEqual([(item['serial'], item['slot'], item['action']) for item in self.requests()],
                         [(a.serial, 0, 'reset'), (b.serial, 2, 'reset')])

    def test_manifest_and_handshake_mismatch_do_not_send_control(self):
        for change in ({'protocol': True}, {'argv': ['relative']}, {'platforms': ['other']}, {'actions': ['flash']}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                self.configure(**change)
                HardwareBook({'boards': {'TEST-01': self.route()}})
        self.configure('version')
        book = HardwareBook({'boards': {'TEST-01': self.route()}})
        outcomes = []
        with self.assertRaisesRegex(TaskError, 'preflight failed'):
            book.command('TEST-01', 'reset', 'web').bind(self.board(book)).run(lambda: None, outcome=outcomes.append)
        self.assertEqual(outcomes, [])
        self.assertEqual(self.requests(), [])

    def test_bundled_go_transport_uses_existing_process_containment(self):
        from decklab_core.adb_native import supports_external_board_driver
        from decklab_core.native_binary import bundled_gateway

        gateway = bundled_gateway()
        if gateway is None or not supports_external_board_driver(gateway):
            self.skipTest('requires the bundled gateway with the station board driver')
        book = HardwareBook({'boards': {'TEST-01': self.route()}})
        action = book.command('TEST-01', 'reset', 'web').bind(self.board(book))
        outcomes, progress = [], []
        with patch('decklab_core.hardware.helper_process', wraps=helper_process) as launch:
            receipt = action.run(lambda: None, outcome=outcomes.append,
                                 progress=lambda done, total: progress.append((done, total)))
        launch.assert_called_once_with((str(gateway), 'station-board-driver', *action.route.driver.argv), rpc=True)
        self.assertEqual(outcomes, ['issued', 'acknowledged'])
        self.assertEqual(progress, [(1, 2)])
        self.assertEqual(receipt['driver_receipt_id'], 'fixture-controller-17')
        self.assertEqual([request['serial'] for request in self.requests()], ['TEST-01'])

    def test_improper_receipt_is_unknown_and_redacts_driver_text(self):
        for mode in ('oversize', 'error', 'timeout'):
            with self.subTest(mode=mode):
                self.configure(mode)
                book = HardwareBook({'boards': {'TEST-01': self.route(timeout=1)}})
                outcomes = []
                with self.assertRaisesRegex(TaskError, 'outcome unknown') as failure:
                    book.command('TEST-01', 'reset', 'web').bind(self.board(book)).run(lambda: None, outcome=outcomes.append)
                self.assertNotIn('fixture-private-response', str(failure.exception))
                self.assertEqual(outcomes, ['issued', 'unknown'])
        self.assertEqual(len(self.requests()), 3)

    def test_cancelling_in_flight_terminates_the_driver_and_marks_unknown(self):
        self.configure('timeout')
        book = HardwareBook({'boards': {'TEST-01': self.route(timeout=30)}})
        cancelled = threading.Event()
        outcomes = []

        def check():
            if cancelled.is_set():
                raise TaskCancelled('cancelled')

        with ThreadPoolExecutor(max_workers=1) as jobs:
            action = book.command('TEST-01', 'reset', 'web').bind(self.board(book))
            run = jobs.submit(action.run, check, outcome=outcomes.append)
            try:
                self.wait_for_request()
            finally:
                cancelled.set()
            with self.assertRaisesRegex(TaskCancelled, 'outcome unknown'):
                run.result(3)
        self.assertEqual(outcomes, ['issued', 'unknown'])
        self.assertEqual(len(self.requests()), 1)

    def test_slots_serialize_requests_to_the_same_controller(self):
        self.configure('slot-gate')
        book = HardwareBook({'boards': {'TEST-01': self.route(), 'TEST-02': self.route(2)}})
        a = book.command('TEST-01', 'reset', 'web').bind(self.board(book))
        b = book.command('TEST-02', 'reset', 'web').bind(self.board(book, 'TEST-02'))
        second_checks = 0
        waiting = threading.Event()

        def check():
            nonlocal second_checks
            second_checks += 1
            if second_checks >= 3:
                waiting.set()

        with ThreadPoolExecutor(max_workers=2) as jobs, \
                patch('decklab_core.hardware.helper_process', wraps=helper_process) as spawned:
            first = jobs.submit(a.run, lambda: None)
            try:
                self.wait_for_request()
                second = jobs.submit(b.run, check)
                self.assertTrue(waiting.wait(3), 'second slot did not wait for controller')
                self.assertEqual(spawned.call_count, 1)
            finally:
                self.record.with_suffix('.gate').touch()
            self.assertEqual(first.result(3)['slot'], 1)
            self.assertEqual(second.result(3)['slot'], 2)
        self.assertEqual([req['slot'] for req in self.requests()], [1, 2])

    def test_serial_bus_reserved_and_conflicting_bindings_rejected(self):
        with self.assertRaisesRegex(ValueError, 'already bound'):
            HardwareBook({'boards': {'TEST-01': self.route(port='COM28'), 'TEST-02': self.route(port='com28')}})
        relay = {'control': {'provider': 'serial-relay', 'port': 'COM28', 'slot': 2, 'actions': {'reset': True}}}
        with self.assertRaisesRegex(ValueError, 'already configured'):
            HardwareBook({'boards': {'TEST-01': self.route(port='COM28'), 'TEST-02': relay}})
        book = HardwareBook({'boards': {'TEST-01': self.route(port='COM28')}})
        self.assertEqual(book.control_ports(), {'COM28'})
        store = Store(str(self.directory / 'port-store.sqlite3'))
        self.addCleanup(store.close)
        manager = Manager(hardware=book, store=store)
        self.addCleanup(manager.close)
        with patch.object(manager, '_discover', return_value={'bus': ('com28', None)}):
            self.assertEqual(manager.scan(), {})
        device = self.board(book)
        device.manager.devices['terminal'] = SimpleNamespace(dev='com28', present=True, fd=None)
        with self.assertRaisesRegex(TaskError, 'terminal capture'):
            book.command('TEST-01', 'reset', 'web').bind(device).run(lambda: None)
        self.assertEqual(self.requests(), [])

    @unittest.skipUnless(sys.platform.startswith('linux') and os.environ.get('DECKLAB_TEST_MODBUS_DRIVER'),
                         'set DECKLAB_TEST_MODBUS_DRIVER to the compiled Linux binary')
    def test_installed_native_driver_keeps_task_receipt_and_sends_only_once(self):
        installed = self.directory / 'installed-driver'
        shutil.copy2(os.environ['DECKLAB_TEST_MODBUS_DRIVER'], installed)
        self.configure(id='modbus-relay', argv=[str(installed), '--controller', 'relay-test', '--unit', '3'])
        master, slave = os.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        port = os.ttyname(slave)
        with patch('decklab_core.device.LOG_ROOT', str(self.directory / 'logs')), \
             patch('decklab_core.devices.LOG_ROOT', str(self.directory / 'logs')):
            store = Store(str(self.directory / 'store.sqlite3'))
            self.addCleanup(store.close)
            manager = DemoManager(store)
            self.addCleanup(manager.close)
        first, second = manager.resolve('demo-k1'), manager.resolve('demo-k3')
        manager.hardware = HardwareBook({'boards': {
            first.serial: self.route(1, port=port), second.serial: self.route(2, port=port)}})
        actions = TaskActions(manager)

        for board, slot, acknowledged in ((first, 1, True), (second, 2, False)):
            with self.subTest(slot=slot):
                args = {'kind': 'hardware-reset', 'serial': board.serial, 'connection_id': board.connection_id,
                        'request_id': 'native-reset-' + board.serial}
                response = actions.start(args, board, 'web')
                self.assertEqual(response.status, 202, response.payload)
                task_id = response.payload['task']['id']
                frame = bytearray()
                end = time.monotonic() + 3
                while len(frame) < 8:
                    self.assertTrue(select.select([master], [], [], max(0, end - time.monotonic()))[0])
                    frame.extend(os.read(master, 8 - len(frame)))
                self.assertEqual(frame, coil_frame(3, slot, True))
                if not acknowledged:
                    frame[7] ^= 1
                os.write(master, frame[:4])
                os.write(master, frame[4:])
                end = time.monotonic() + 3
                task = manager.tasks.store.get(task_id)
                while task['state'] in ('queued', 'running') and time.monotonic() < end:
                    time.sleep(.01)
                    task = manager.tasks.store.get(task_id)
                if acknowledged:
                    self.assertEqual(task['state'], 'completed', task)
                    self.assertEqual(task['outcome'], 'acknowledged')
                    self.assertRegex(task['result']['driver_receipt_id'], r'^[a-f0-9]{32}$')
                    self.assertEqual(task['result']['control']['slot'], slot)
                else:
                    self.assertEqual(task['state'], 'failed', task)
                    self.assertEqual(task['outcome'], 'unknown', task)
                replay = actions.start(args, board, 'web')
                self.assertEqual(replay.payload['task']['id'], task_id)
                self.assertFalse(select.select([master], [], [], .05)[0], 'replay sent another command')

    @unittest.skipUnless(sys.platform.startswith('linux') and os.environ.get('DECKLAB_TEST_ESPHOME_BOARD_DRIVER'),
                         'set DECKLAB_TEST_ESPHOME_BOARD_DRIVER to the compiled Linux binary')
    def test_esphome_driver_controls_slot_zero_through_the_shared_task(self):
        installed = self.directory / 'installed-esphome-driver'
        shutil.copy2(os.environ['DECKLAB_TEST_ESPHOME_BOARD_DRIVER'], installed)
        self.configure(id='esphome-board', argv=[str(installed), '--controller', 'relay-test'])
        master, slave = os.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        with patch('decklab_core.device.LOG_ROOT', str(self.directory / 'logs')), \
             patch('decklab_core.devices.LOG_ROOT', str(self.directory / 'logs')):
            store = Store(str(self.directory / 'esphome.sqlite3'))
            self.addCleanup(store.close)
            manager = DemoManager(store)
            self.addCleanup(manager.close)
        board = manager.resolve('demo-k1')
        manager.hardware = HardwareBook({'boards': {board.serial: self.route(0, port=os.ttyname(slave))}})
        actions = TaskActions(manager)
        args = {'kind': 'hardware-reset', 'serial': board.serial, 'connection_id': board.connection_id,
                'request_id': 'esphome-reset-slot-zero'}
        response = actions.start(args, board, 'web')
        self.assertEqual(response.status, 202, response.payload)
        task_id = response.payload['task']['id']

        for expected, reply in [(b'status', b'b0=0 b1=0 b2=0 b3=0\r\n'), (b'reset 0', b'ok: reset 0\r\n')]:
            command = bytearray()
            deadline = time.monotonic() + 3
            while not command.endswith(b'\n'):
                self.assertTrue(select.select([master], [], [], max(0, deadline - time.monotonic()))[0])
                command.extend(os.read(master, 1))
            self.assertEqual(command.rstrip(b'\r\n'), expected)
            os.write(master, b'[I][safe_mode:091]: board controller ready\r\n')
            os.write(master, reply)

        deadline = time.monotonic() + 3
        task = manager.tasks.store.get(task_id)
        while task['state'] in ('queued', 'running') and time.monotonic() < deadline:
            time.sleep(.01)
            task = manager.tasks.store.get(task_id)
        self.assertEqual((task['state'], task['outcome']), ('completed', 'acknowledged'), task)
        self.assertEqual(task['result']['control']['slot'], 0)
        self.assertEqual(task['result']['control']['driver'], 'esphome-board')
        self.assertRegex(task['result']['driver_receipt_id'], r'^[a-f0-9]{32}$')
        self.assertEqual(actions.start(args, board, 'web').payload['task']['id'], task_id)
        self.assertFalse(select.select([master], [], [], .05)[0], 'replay sent another command')

    @unittest.skipUnless(sys.platform.startswith('linux') and importlib.util.find_spec('serial'),
                         'external example needs pyserial and a Linux pseudo-terminal')
    def test_installed_example_resets_the_two_configured_relay_slots(self):
        example = Path(__file__).resolve().parents[1] / 'examples' / 'modbus_control_driver.py'
        installed = self.directory / 'installed-driver.py'
        shutil.copyfile(example, installed)
        self.configure(id='modbus-relay', argv=[sys.executable, str(installed), '--controller', 'relay-test'])
        master, slave = os.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        port = os.ttyname(slave)
        book = HardwareBook({'boards': {'TEST-01': self.route(port=port), 'TEST-02': self.route(2, port=port)}})
        with ThreadPoolExecutor(max_workers=1) as jobs:
            for serial, slot in (('TEST-01', 1), ('TEST-02', 2)):
                bound = book.command(serial, 'reset', 'web').bind(self.board(book, serial))
                run = jobs.submit(bound.run, lambda: None)
                frame = bytearray()
                while len(frame) < 8:
                    self.assertTrue(select.select([master], [], [], 1)[0], 'example sent no Modbus bytes')
                    frame.extend(os.read(master, 8 - len(frame)))
                self.assertEqual(frame, coil_frame(1, slot, True))
                os.write(master, frame)
                receipt = run.result(3)
                self.assertEqual(receipt['control_result'], 'acknowledged')
                self.assertRegex(receipt['driver_receipt_id'], r'^[a-f0-9]{32}$')

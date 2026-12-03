"""Exercise the compiled station gateway using local PTYs as Modbus relays."""
import os
from pathlib import Path
import select
import shutil
import subprocess
import sys
import tempfile
import threading
import unittest
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
from unittest.mock import patch

from decklab_core import adb_native
from decklab_core.devices import Manager
from decklab_core.hardware import HardwareBook
from decklab_core.serial_relay import _port_io as LEGACY_PORT_IO, coil_frame
from decklab_core.storage import Store
from decklab_core.task_actions import TaskActions
from decklab_core.tasks import TaskCancelled, TaskError
from decklab_core.transport import open_serial
import test_serial_relay


ROOT = Path(__file__).resolve().parents[1]


@unittest.skipUnless(sys.platform.startswith('linux') and shutil.which('go'), 'needs Linux pseudo-terminals and Go')
class NativeRelayTests(test_serial_relay.SimulatedRelayTests):
    @classmethod
    def setUpClass(cls):
        directory = tempfile.TemporaryDirectory()
        cls.addClassCleanup(directory.cleanup)
        cls.gateway = Path(directory.name) / 'decklab-mcp-gateway'
        subprocess.run(['go', 'build', '-trimpath', '-o', str(cls.gateway), '.'],
                       cwd=ROOT / 'native/mcp-gateway', check=True)

    def setUp(self):
        super().setUp()
        self.worker = adb_native.StationAdbWorker()
        self.addCleanup(self.worker.close)
        stack = ExitStack()
        self.addCleanup(stack.close)
        stack.enter_context(patch.object(adb_native, '_worker', self.worker))
        stack.enter_context(patch('decklab_core.serial_relay_native.bundled_gateway', return_value=self.gateway))
        stack.enter_context(patch('decklab_core.serial_relay._port_io',
                                    side_effect=AssertionError('legacy relay was invoked')))

    def test_cancel_before_durable_issue_sends_no_bytes_and_releases_port(self):
        command = self.manager.hardware.command('A', 'power-on', 'web').bind(self.device)
        notifications = []

        def issue(value):
            notifications.append(value)
            raise TaskCancelled('fixture issuance refused')

        with self.assertRaisesRegex(TaskCancelled, 'issuance refused'):
            command.run(lambda: None, outcome=issue)
        self.assertEqual(notifications, ['issued'])
        self.assertFalse(select.select([self.master], [], [], .05)[0])
        os.close(open_serial(self.port))

    def test_late_alias_replacement_never_sends_to_either_device(self):
        second_master, second_slave = os.openpty()
        self.addCleanup(os.close, second_master)
        self.addCleanup(os.close, second_slave)
        command = self.manager.hardware.command('B', 'power-on', 'web').bind(self.device)
        notifications = []

        def route_changed(value):
            notifications.append(value)
            if value == 'issued':
                self.alias.unlink()
                self.alias.symlink_to(os.ttyname(second_slave))

        with self.assertRaisesRegex(TaskError, 'outcome unknown'):
            command.run(lambda: None, outcome=route_changed)
        self.assertEqual(notifications, ['issued', 'unknown'])
        self.assertFalse(select.select([self.master, second_master], [], [], .05)[0])

    def test_cancellation_after_send_releases_bus_without_repeating_the_frame(self):
        command = self.manager.hardware.command('A', 'power-on', 'web').bind(self.device)
        stop = threading.Event()
        notifications = []

        def check():
            if stop.is_set():
                raise TaskCancelled('fixture cancelled after sending')

        with ThreadPoolExecutor(max_workers=1) as jobs:
            future = jobs.submit(command.run, check, None, notifications.append)
            self.assertEqual(self.receive_frame(), coil_frame(1, 1, True))
            stop.set()
            with self.assertRaisesRegex(TaskCancelled, 'cancelled after sending'):
                future.result(2)
        self.assertEqual(notifications, ['issued', 'unknown'])
        os.close(open_serial(self.port))
        self.assertFalse(select.select([self.master], [], [], .05)[0])

    def test_existing_flock_prevents_a_second_reader_or_relay_write(self):
        reader = open_serial(self.port)
        self.addCleanup(os.close, reader)
        os.write(self.master, b'retained input')
        notifications = []
        with self.assertRaisesRegex(TaskError, 'no command sent'):
            self.invoke('B', notifications)
        self.assertEqual(notifications, [])
        self.assertEqual(os.read(reader, 64), b'retained input')
        self.assertFalse(select.select([self.master], [], [], .05)[0])

    def test_durable_task_issues_before_wire_bytes_and_survives_worker_exit(self):
        from termios import B19200, CSTOPB, tcgetattr

        store = Store(':memory:')
        self.addCleanup(store.close)
        store.bind({'serial': 'A', 'identity_status': 'confirmed'}, '', '', label='relay-fixture')
        book = HardwareBook({'boards': {'A': test_serial_relay.config(self.port, 65536, unit=247, timeout=3,
                                                                       serial={'baud': 19200, 'stop_bits': 2})}})
        manager = Manager(store, hardware=book)
        self.addCleanup(manager.close)
        device = manager.resolve('relay-fixture')
        actions = TaskActions(manager)
        request = {'kind': 'hardware-power-off', 'connection_id': device.connection_id,
                   'request_id': 'relay-native-fixture-01'}
        response = actions.start(request, device, 'web')
        self.assertEqual(response.status, 202, response.payload)
        task_id = response.payload['task']['id']
        frame = self.receive_frame()
        self.assertEqual(frame, coil_frame(247, 65536, False))
        current = tcgetattr(self.slave)
        self.assertEqual(current[4:6], [B19200, B19200])
        self.assertTrue(current[2] & CSTOPB)
        self.assertEqual(manager.tasks.store.get(task_id)['outcome'], 'issued')
        old_process = self.worker._process
        self.worker.close()
        with manager.tasks._lock:
            active = manager.tasks._active.get(task_id)
        if active:
            active[1].join(2)
        stored = manager.tasks.store.get(task_id)
        self.assertEqual((stored['state'], stored['outcome']), ('failed', 'unknown'), stored)
        self.assertEqual(stored['result']['control']['slot'], 65536)
        self.assertFalse(select.select([self.master], [], [], .05)[0])
        replay = actions.start(request, device, 'web')
        self.assertEqual(replay.payload['task']['id'], task_id)
        self.assertFalse(select.select([self.master], [], [], .05)[0])
        os.close(open_serial(self.port))
        self.worker.bootstrap(self.gateway)
        self.assertIsNot(self.worker._process, old_process)

    def test_worker_without_relay_capability_keeps_existing_pty_path(self):
        old = self.alias.parent / 'old-gateway'
        old.write_text('#!/usr/bin/env python3\nimport json,sys\n'
                       'print(json.dumps(dict(version=1,port=1,key="a"*64,adb_command=True)),flush=True)\n'
                       'sys.stdin.read()\n')
        old.chmod(0o700)
        # Only this fixture explicitly selects the fallback branch.
        with (patch('decklab_core.serial_relay_native.bundled_gateway', return_value=old),
              patch('decklab_core.serial_relay._port_io', LEGACY_PORT_IO),
              ThreadPoolExecutor(max_workers=1) as jobs):
            events = []
            future = jobs.submit(self.invoke, 'A', events)
            frame = self.receive_frame()
            os.write(self.master, frame)
            self.assertEqual(future.result(2)['slot'], 1)
            self.assertEqual(events, ['issued', 'acknowledged'])

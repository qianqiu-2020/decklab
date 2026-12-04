"""Run collector-owned copies on fake shell/serial boards, never hardware."""
import hashlib
from contextlib import ExitStack, contextmanager
import os
from pathlib import Path
import subprocess
import tempfile
import threading
import unittest
from unittest import mock

from board_shell_fixture import board_path, board_shell
from decklab_core.collector_runtime import station_lock, station_registry
from decklab_core.demo import DemoManager
from decklab_core.storage import Store
from decklab_core.task_actions import TaskActions
from decklab_core.tasks import TaskError


NATIVE_GATEWAY = os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY')


@unittest.skipUnless(NATIVE_GATEWAY, 'set the native gateway under test')
class NativeDownloadReceiptTests(unittest.TestCase):
    def test_sealed_download_stays_protected_until_the_original_task_commits(self):
        with ExitStack() as stack:
            root = Path(stack.enter_context(tempfile.TemporaryDirectory()))
            stack.enter_context(mock.patch.dict(os.environ, {'DECKLAB_REGISTRY_OWNER': 'go', 'DECKLAB_HARDWARE': ''}))
            for module in ('device', 'devices'):
                stack.enter_context(mock.patch(f'decklab_core.{module}.LOG_ROOT', str(root / 'logs')))
            guard = stack.enter_context(station_lock(root))
            store, owner = stack.enter_context(station_registry(guard, gateway=Path(NATIVE_GATEWAY).resolve()))
            manager = DemoManager(store, registry_owner=owner)
            stack.callback(manager.close)
            device = manager.resolve('demo-k1')
            content = b'The simulated board file\n' * 128
            device.files['/payload.bin'] = content
            actions = TaskActions(manager)
            payload = {'kind': 'file-download', 'connection_id': device.connection_id,
                       'request_id': 'fixture-download', 'path': '/payload.bin'}
            artifacts = manager.artifacts
            sealed, authorize_finish = threading.Event(), threading.Event()
            original_seal = artifacts.seal
            snapshot = {}

            def pause_after_seal(*args, **kwargs):
                artifact = original_seal(*args, **kwargs)
                snapshot.update(artifact)
                sealed.set()
                self.assertTrue(authorize_finish.wait(5), 'test did not release the original file task')
                return artifact

            with mock.patch.object(artifacts, 'seal', side_effect=pause_after_seal), \
                 mock.patch.object(owner, 'transfer_state', wraps=owner.transfer_state) as transitions:
                response = actions.start(payload, device, 'web')
                self.assertEqual(response.status, 202, response.payload)
                task_id = response.payload['task']['id']
                with manager.tasks._lock:
                    worker = manager.tasks._active[task_id][1]
                try:
                    self.assertTrue(sealed.wait(5), manager.tasks.store.get(task_id))
                    task = manager.tasks.store.get(task_id)
                    self.assertEqual((task['state'], task['outcome']), ('running', 'issued'), task)
                    self.assertEqual(snapshot['task_id'], task_id)
                    with self.assertRaisesRegex(TaskError, 'artifact is owned by an active task'):
                        artifacts.remove(snapshot['id'])
                    with self.assertRaisesRegex(TaskError, 'artifact is owned by an active task'):
                        artifacts._update(snapshot['id'], expected=snapshot, state='deleted')
                    artifacts.expire(now=snapshot['updated'] + artifacts.policy.ready_seconds + 1)
                    self.assertEqual(artifacts.get(snapshot['id'])['state'], 'available')
                finally:
                    authorize_finish.set()
                    worker.join(5)
                self.assertFalse(worker.is_alive())
                self.assertFalse(any(call.kwargs.get('outcome') == 'verified' for call in transitions.call_args_list))

            task = actions.start(payload, device, 'web').payload['task']
            self.assertEqual(task['id'], task_id)
            self.assertEqual((task['state'], task['outcome']), ('completed', 'verified'), task)
            self.assertEqual(task['result']['artifact_id'], snapshot['id'])
            self.assertEqual(task['result']['sha256'], hashlib.sha256(content).hexdigest())
            with artifacts.open(snapshot['id']) as reader:
                self.assertEqual(reader.read(), content)
            artifacts.remove(snapshot['id'])
            self.assertEqual(artifacts.get(snapshot['id'])['state'], 'deleted')


@contextmanager
def local_file_pipe(command, timeout=45, *, check):
    """A local shell runs the same remote file protocol without touching hardware."""
    check()
    with subprocess.Popen(board_shell(command), stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          stderr=subprocess.DEVNULL) as process:
        class Pipe:
            def read(self, size):
                check()
                return process.stdout.read(size)

            def write(self, data):
                check()
                process.stdin.write(data)

            def close_input(self):
                process.stdin.close()

            def finish(self):
                if process.wait(timeout=timeout):
                    raise TaskError('fixture shell failed')

        try:
            yield Pipe()
        finally:
            if process.poll() is None:
                process.kill()


class CopyTaskTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.store = Store(self.tmp.name + '/registry.sqlite3')
        self.addCleanup(self.store.close)
        with mock.patch('decklab_core.device.LOG_ROOT', self.tmp.name + '/logs'):
            self.manager = DemoManager(self.store)
        self.addCleanup(self.manager.close)
        self.source = self.manager.resolve('demo-k1')
        self.destination = self.manager.resolve('demo-k3')
        self.actions = TaskActions(self.manager)
        self.source.files['/source'] = bytes(range(256)) * 400

    def start(self, **changes):
        payload = dict(kind='file-copy', connection_id=self.source.connection_id,
                       to_key=self.destination.key, to_connection_id=self.destination.connection_id,
                       to_serial=self.destination.serial or '', path='/source', to_path='/destination',
                       client_id='page', overwrite=False)
        payload.update(changes)
        return self.actions.start(payload, self.source, 'web')

    def result(self, response, *, wait_seconds=3):
        self.assertEqual(response.status, 202, response.payload)
        task_id = response.payload['task']['id']
        with self.manager.tasks._lock:
            entry = self.manager.tasks._active.get(task_id)
        if entry:
            entry[1].join(wait_seconds)
            if entry[1].is_alive():
                self.fail(f'copy did not stop: {self.manager.tasks.store.get(task_id)}')
        return self.manager.tasks.store.get(task_id)

    def test_copy_result_persists_and_multi_board_scope_cannot_leak(self):
        task = self.result(self.start())
        self.assertEqual(task['state'], 'completed', task)
        self.assertEqual(self.destination.files['/destination'], self.source.files['/source'])
        self.assertEqual(task['result']['sha256'], hashlib.sha256(self.source.files['/source']).hexdigest())
        self.assertEqual(task['progress']['done'], len(self.source.files['/source']))
        receipt = task['progress']['transfer']
        self.assertEqual(receipt, task['result']['transfer'])
        self.assertEqual(receipt['direction'], 'copy')
        self.assertEqual(receipt['sha256'], task['result']['sha256'])
        self.assertEqual([step['phase'] for step in receipt['stages']],
                         ['checking', 'copying', 'verifying', 'completed'])
        for side, device, path in (('source', self.source, '/source'),
                                   ('destination', self.destination, '/destination')):
            endpoint = receipt[side]
            self.assertEqual((endpoint['device'], endpoint['serial'], endpoint['connection_id']),
                             (device.key, device.serial, device.connection_id))
            self.assertEqual((endpoint['path'], endpoint['channel']), (path, 'serial'))
            self.assertEqual((endpoint['state'], endpoint['bytes'], endpoint['verified_bytes']),
                             ('complete', receipt['total_bytes'], receipt['total_bytes']))
            self.assertLessEqual(endpoint['started_at'], endpoint['finished_at'])
        self.assertEqual(len(task['targets']), 2)
        self.assertEqual(self.actions.query(task['id'], serial=self.source.serial).status, 404)
        self.assertEqual([row['id'] for row in self.actions.query(target_serial=self.source.serial).payload['tasks']], [task['id']])
        self.assertEqual(self.actions.query(serial=self.source.serial, target_serial=self.source.serial).payload['tasks'], [])
        self.assertFalse(self.source.file_transfer.active)
        self.assertFalse(self.destination.file_transfer.active)
        self.assertGreater(task['result']['rate_diagnostics']['effective_kib_s'], 0)

    def test_explicit_mixed_links_copy_and_return_verified_channels(self):
        source = Path(self.tmp.name) / 'source file.txt'
        destination = Path(self.tmp.name) / "destination's file.txt"
        source_path, destination_path = board_path(source), board_path(destination)
        content = self.source.files['/source']
        source.write_bytes(content)
        opened, streams = [], []

        @contextmanager
        def shell(manager, device, actor, client_id, channel, check):
            opened.append((device, channel))
            def run(command, timeout, *, check=check):
                check()
                self.assertFalse(device.file_transfer.active)
                self.assertTrue(device.file_transfer.external)
                return subprocess.run(board_shell(command), capture_output=True,
                                      text=True, check=True, timeout=timeout).stdout

            @contextmanager
            def stream(command, timeout=45, *, check):
                streams.append(channel)
                with local_file_pipe(command, timeout, check=check) as pipe:
                    yield pipe

            run.open_stream = stream
            yield run

        # An open UART input lease from another browser must not block either
        # the SSH source or ADB destination.
        with self.source.transactions.actor_scope('web', 'uart-page'):
            self.source.transactions.claim('web')
        with mock.patch('decklab_core.transfer_shell.transfer_shell', side_effect=shell), \
             mock.patch.object(self.source, '_run_cmd_locked') as serial_source, \
             mock.patch.object(self.destination, '_run_cmd_locked') as serial_destination:
            task = self.result(self.start(path=source_path, to_path=destination_path,
                                          source_channel='ssh', destination_channel='adb'),
                               wait_seconds=30)
        self.assertEqual(task['state'], 'completed', task)
        self.assertEqual(opened, [(self.source, 'ssh'), (self.destination, 'adb')])
        self.assertEqual(streams, ['ssh', 'adb'])
        serial_source.assert_not_called()
        serial_destination.assert_not_called()
        self.assertEqual(destination.read_bytes(), content)
        self.assertEqual(task['result']['sha256'], hashlib.sha256(content).hexdigest())
        for receipt in (task['progress'], task['result']):
            self.assertEqual(receipt['source_channel'], 'ssh')
            self.assertEqual(receipt['destination_channel'], 'adb')
            self.assertEqual(receipt['transfer']['source']['channel'], 'ssh')
            self.assertEqual(receipt['transfer']['destination']['channel'], 'adb')
            self.assertEqual(receipt['transfer']['source']['path'], source_path)
            self.assertEqual(receipt['transfer']['destination']['path'], destination_path)
        self.assertFalse(self.source.file_transfer.active)
        self.assertFalse(self.destination.file_transfer.active)
        self.assertFalse(self.source.file_transfer.external)
        self.assertFalse(self.destination.file_transfer.external)

    def test_invalid_channel_is_rejected_before_execution(self):
        for channel in ('fastboot', '', None, []):
            with self.subTest(channel=channel):
                self.assertEqual(self.start(source_channel=channel).status, 400)

    def test_unavailable_explicit_link_stops_without_serial_fallback(self):
        from decklab_core.tasks import TaskError

        with mock.patch('decklab_core.transfer_shell.transfer_shell',
                        side_effect=TaskError('原 USB 调试连接不可用，未执行文件操作', 409)), \
             mock.patch.object(self.source, '_run_cmd_locked') as serial:
            task = self.result(self.start(source_channel='adb'))
        self.assertEqual(task['state'], 'failed', task)
        self.assertEqual(task['progress']['source_channel'], 'adb')
        self.assertIn('原 USB 调试连接不可用', task['error'])
        self.assertNotIn('/destination', self.destination.files)
        self.assertFalse(self.source.file_transfer.active)
        serial.assert_not_called()

    def test_unidentified_destination_is_pinned_to_its_connection_without_a_serial(self):
        self.destination.detach_identity()
        task = self.result(self.start())
        self.assertEqual(task['state'], 'completed', task)
        self.assertEqual(self.destination.files['/destination'], self.source.files['/source'])
        self.assertTrue(any(target['serial'] == '' for target in task['targets']))

    def test_empty_file_and_overwrite_policy(self):
        self.source.files['/source'] = b''
        self.destination.files['/destination'] = b'original'
        task = self.result(self.start())
        self.assertEqual(task['state'], 'failed')
        self.assertEqual(self.destination.files['/destination'], b'original')
        self.assertFalse(self.source.file_transfer.active)
        task = self.result(self.start(overwrite=True))
        self.assertEqual(task['state'], 'completed', task)
        self.assertEqual(self.destination.files['/destination'], b'')

    def test_bad_destination_and_paths_rejected_before_creating_task(self):
        for changes in ({'to_key': self.source.key}, {'to_connection_id': 'stale'},
                        {'to_serial': 'other'}, {'path': 'relative'}, {'to_path': '/tmp/\nfile'}):
            self.assertGreaterEqual(self.start(**changes).status, 400)
        self.assertEqual(self.manager.tasks.store.list(), [])

    def test_destination_input_owner_blocks_task_without_reserving_source(self):
        with self.destination.transactions.actor_scope('web', 'other-page'):
            self.destination.transactions.claim('web')
        response = self.start()
        self.assertEqual(response.status, 423)
        self.assertFalse(self.source.file_transfer.active)
        self.assertEqual(self.manager.tasks.store.list(), [])

    def test_cancel_wakes_reader_cleans_both_ports_and_keeps_other_device_available(self):
        entered = threading.Event()
        original = self.source._run_cmd_locked
        def waiting(command, timeout, ensure_shell=True):
            if 'SD_DATA=' in command:
                entered.set()
                lease = self.source.transactions._local.lease
                with self.source.cv:
                    self.source.cv.wait_for(lease.is_set, timeout=2)
                lease.check()
            return original(command, timeout, ensure_shell)
        with mock.patch.object(self.source, '_run_cmd_locked', side_effect=waiting):
            response = self.start()
            self.assertTrue(entered.wait(2))
            active = self.actions.query(response.payload['task']['id']).payload['task']
            self.assertEqual(active['progress']['phase'], 'copying')
            self.assertEqual(active['progress']['transfer']['source']['state'], 'running')
            self.assertEqual(active['progress']['transfer']['destination']['state'], 'running')
            self.manager.tasks.cancel(response.payload['task']['id'], 'web')
            task = self.result(response)
        self.assertEqual(task['state'], 'cancelled', task)
        receipt = task['progress']['transfer']
        self.assertEqual(receipt['failed_side'], 'source')
        self.assertEqual(receipt['failed_operation'], 'reading')
        self.assertEqual(receipt['source']['state'], 'cancelled')
        self.assertEqual(receipt['destination']['state'], 'stopped')
        self.assertNotIn('/destination', self.destination.files)
        self.assertFalse(any('.decklab-' in path for path in self.destination.files))
        self.assertFalse(self.source.file_transfer.active)
        self.assertFalse(self.destination.file_transfer.active)
        self.assertIsNone(self.manager.resolve('demo-offline').transactions.snapshot())

    def test_replaced_source_connection_is_not_probed_or_cleaned_and_local_reservations_retire(self):
        original = self.source.file_transfer.chunk
        def replace(*arguments, **kwargs):
            result = original(*arguments, **kwargs)
            self.source.connection_id = 'replacement-connection'
            return result
        with mock.patch.object(self.source.file_transfer, 'chunk', side_effect=replace), \
             mock.patch.object(self.source, '_run_cmd_locked', wraps=self.source._run_cmd_locked) as command:
            task = self.result(self.start())
        self.assertEqual(task['state'], 'failed')
        self.assertFalse(self.source.file_transfer.active)
        self.assertFalse(self.destination.file_transfer.active)
        self.assertFalse(any(call.args[0].startswith('rm -f') for call in command.call_args_list))
        self.assertNotIn('/destination', self.destination.files)

    def test_prefetch_and_write_overlap_and_prefetch_is_joined_after_write_failure(self):
        reading, writing = threading.Event(), threading.Event()
        read_original = self.source._run_cmd_locked
        write_original = self.destination._run_cmd_locked
        def read(command, timeout, ensure_shell=True):
            if 'SD_DATA=' in command and self.source.file_transfer.state['offset'] >= 30720:
                reading.set()
                self.assertTrue(writing.wait(2), 'reader and writer did not overlap')
            return read_original(command, timeout, ensure_shell)
        def write(command, timeout, ensure_shell=True):
            if 'base64 -d' in command:
                writing.set()
                self.assertTrue(reading.wait(2), 'no prefetch during write')
                return False, 'injected write failure'
            return write_original(command, timeout, ensure_shell)
        with mock.patch.object(self.source, '_run_cmd_locked', side_effect=read), \
             mock.patch.object(self.destination, '_run_cmd_locked', side_effect=write):
            task = self.result(self.start())
        self.assertEqual(task['state'], 'failed')
        self.assertFalse(self.source.file_transfer.active)
        self.assertFalse(self.destination.file_transfer.active)
        self.assertNotIn('/destination', self.destination.files)
        receipt = task['progress']['transfer']
        self.assertEqual((receipt['failed_side'], receipt['failed_operation']), ('destination', 'writing'))
        self.assertEqual(receipt['destination']['state'], 'failed')
        self.assertGreater(receipt['destination']['attempted_bytes'], 0)
        self.assertEqual(receipt['destination']['bytes'], 0)
        self.assertEqual(receipt['destination']['verified_bytes'], 0)
        self.assertEqual(receipt['source']['bytes'], receipt['destination']['attempted_bytes'])
        self.assertNotIn('sha256', receipt)

from contextlib import contextmanager, nullcontext
import hashlib
import os
import shlex
import socket
import struct
import subprocess
from pathlib import Path
import tempfile
import threading
import time
import unittest
from unittest.mock import Mock, patch

from decklab_core import control_server, web
from decklab_core.adb_native import NativeAdbCommand, NativeAdbTerminal
from decklab_core.adb_protocol import read_exact
from decklab_core.api_contract import ADB_STDIN_MAX_BYTES
from decklab_core.board_maintenance import maintenance_for
from decklab_core.device import Device
from decklab_core.devices import Manager
from decklab_core.httpd import BoundedThreadingTCPServer
from decklab_core.storage import Store
from decklab_core.task_actions import TaskActions
from decklab_core.transfer_shell import transfer_shell
from test_connection_access import api_request


@unittest.skipUnless(os.name == 'posix' and Path('/proc/sys/kernel/random/boot_id').exists(), 'uses a local shell fixture')
class AdbTasksTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.store = Store(self.root / 'registry.sqlite3')
        self.addCleanup(self.store.close)
        self.store.bind({'serial': 'FIXTURE-BOARD', 'serial_source': 'device-tree',
                         'identity_status': 'confirmed', 'ok': True}, 'fixture-port', '/fixture/tty')
        self.manager = Manager(self.store)
        self.addCleanup(self.manager.close)
        board = self.manager.boards['FIXTURE-BOARD']
        self.device = Device('fixture-port', '/fixture/tty', self.manager, board=board)
        board.attach(self.device)
        self.device.present = True
        self.actions = TaskActions(self.manager)
        self.mode = self.root / 'mode'
        executable = self.root / 'adb'
        executable.write_text("""#!/usr/bin/env python3
import os
from pathlib import Path
import subprocess
import sys
import time

root = Path(__file__).parent
args = sys.argv[1:]
assert os.environ['ADB_SERVER_SOCKET'] == 'tcp:5037'
if args == ['devices', '-l']:
    print('List of devices attached')
    print('duplicated device usb:2-1 transport_id:7')
    print('duplicated device usb:2-2 transport_id:9')
elif args[2:3] == ['shell'] and '-T' not in args:
    board = 'FIXTURE-BOARD' if args[1] == '9' else 'OTHER-BOARD'
    print('serial=' + board)
    print('boot_id=' + Path('/proc/sys/kernel/random/boot_id').read_text().strip())
    print('uid=1000')
else:
    assert args[:4] == ['-t', '9', 'shell', '-T']
    with (root/'commands').open('a') as record:
        record.write(args[1] + '\\n')
    mode = (root/'mode').read_text()
    if mode in ('drop', 'timeout'):
        print('partial stdout', flush=True)
        print('USB closed', file=sys.stderr, flush=True)
        if mode == 'timeout':
            time.sleep(20)
        raise SystemExit(1)
    env = dict(os.environ, TEST_BOARD='OTHER-BOARD' if mode == 'replaced' else 'FIXTURE-BOARD')
    raise SystemExit(subprocess.run(['/bin/sh', '-c', args[4]], env=env).returncode)
""")
        executable.chmod(0o700)
        for override in (patch('decklab_core.platform_tools.adb_executable', return_value=str(executable)),
                         patch('decklab_core.adb_tasks.READ_IDENTITY', 'serial=$TEST_BOARD\n')):
            override.start()
            self.addCleanup(override.stop)
        self.payload = {'kind': 'adb-command', 'serial': self.device.serial,
                        'connection_id': self.device.connection_id, 'request_id': 'fixture-request-1',
                        'command': "printf '中文\\n'; printf 'stderr' >&2; exit 7"}

    def start_task(self, **payload):
        started = self.actions.start(dict(self.payload, **payload), self.device, 'web')
        self.assertEqual(started.status, 202, started.payload)
        return started.payload['task']['id']

    def wait_task(self, task_id):
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            with self.manager.tasks._lock:
                if task_id not in self.manager.tasks._active:
                    return self.actions.query(task_id, serial=self.device.serial).payload['task']
            time.sleep(.02)
        self.fail('fixture task did not finish')

    def finish(self, mode='success', **payload):
        self.mode.write_text(mode)
        return self.wait_task(self.start_task(**payload))

    @contextmanager
    def authenticated_tasks(self):
        class Control(control_server.ControlHandler):
            auth_token = 'fixture-owner-token'
            trust_loopback = False
            agent_tokens = {}
        with BoundedThreadingTCPServer(('127.0.0.1', 0), web.Handler) as collector, \
                BoundedThreadingTCPServer(('127.0.0.1', 0), Control) as control:
            collector.manager, Control.collector_socket = self.manager, collector.server_address
            threads = [threading.Thread(target=server.serve_forever, daemon=True) for server in (collector, control)]
            for thread in threads:
                thread.start()
            def request(route, payload=None, query=None):
                return api_request('http://127.0.0.1:%d' % control.server_address[1], route,
                                   Control.auth_token, payload, query)
            try:
                yield request
            finally:
                for server in (collector, control):
                    server.shutdown()
                for thread in threads:
                    thread.join(3)

    @contextmanager
    def native_worker(self, prepare=None, *, use_default=False):
        local, peer = socket.socketpair()
        with local, peer:
            for connection in (local, peer):
                connection.setsockopt(socket.SOL_SOCKET, socket.SO_SNDBUF, 4096)
                connection.settimeout(5)
            def request(binary, operation, *, transport_id):
                if prepare is not None:
                    prepare()
                return NativeAdbTerminal(local), 6, b''
            with (patch.dict(os.environ),
                  patch('decklab_core.adb_tasks.bundled_gateway', return_value='fixture-worker'),
                  patch.object(NativeAdbCommand, 'supported_by', return_value=True),
                  patch.object(NativeAdbTerminal, '_request', side_effect=request) as connect):
                if use_default:
                    os.environ.pop('DECKLAB_NATIVE_ADB_COMMAND', None)
                else:
                    os.environ['DECKLAB_NATIVE_ADB_COMMAND'] = '1'
                yield peer
                connect.assert_called_once_with('fixture-worker', 'run-command', transport_id='9')
                self.assertFalse((self.root / 'commands').exists(), 'ADB command unexpectedly used the CLI')

    @staticmethod
    def frame(peer, channel, data=b''):
        peer.sendall(struct.pack('<BI', channel, len(data)) + data)

    def read_frame(self, peer):
        channel, length = struct.unpack('<BI', read_exact(peer, 5))
        self.assertLessEqual(length, ADB_STDIN_MAX_BYTES)
        return channel, read_exact(peer, length)

    def accept_native_command(self, peer):
        channel, command = self.read_frame(peer)
        self.assertEqual(channel, 13)
        self.frame(peer, 14)
        return command.decode()

    def test_legacy_adb_falls_back_before_sending_native_command(self):
        local, peer = socket.socketpair()
        with (local, peer, patch.dict(os.environ, DECKLAB_NATIVE_ADB_COMMAND='1'),
              patch('decklab_core.adb_tasks.bundled_gateway', return_value='fixture-worker'),
              patch.object(NativeAdbCommand, 'supported_by', return_value=True),
              patch.object(NativeAdbTerminal, '_request',
                           return_value=(NativeAdbTerminal(local), 15, b'')) as connect):
            task = self.finish()
            peer.settimeout(1)
            self.assertEqual(peer.recv(5), b'')
        connect.assert_called_once_with('fixture-worker', 'run-command', transport_id='9')
        self.assertEqual((self.root / 'commands').read_text().splitlines(), ['9'])
        receipt = task['result']['adb_receipt']
        self.assertEqual((task['outcome'], receipt['exit_code'], receipt['stderr']), ('observed', 7, 'stderr'))
        self.assertEqual(receipt['transport_engine'], 'adb-shell-cli')

    def test_failed_capability_check_does_not_fall_back(self):
        with (patch.dict(os.environ, DECKLAB_NATIVE_ADB_COMMAND='1'),
              patch('decklab_core.adb_tasks.bundled_gateway', return_value='fixture-worker'),
              patch.object(NativeAdbCommand, 'supported_by', return_value=True),
              patch.object(NativeAdbTerminal, '_request', side_effect=ConnectionError('fixture interrupted'))):
            task = self.finish()
        self.assertEqual(task['outcome'], 'not-issued')
        self.assertFalse((self.root / 'commands').exists())

    def test_default_uses_cli_if_installed_worker_lacks_command_support(self):
        with (patch.dict(os.environ),
              patch('decklab_core.adb_tasks.bundled_gateway', return_value='fixture-worker'),
              patch.object(NativeAdbCommand, 'supported_by', return_value=False) as supports,
              patch.object(NativeAdbCommand, 'prepare') as prepare):
            os.environ.pop('DECKLAB_NATIVE_ADB_COMMAND', None)
            task = self.finish()
        supports.assert_called_once_with('fixture-worker')
        prepare.assert_not_called()
        self.assertEqual(task['result']['adb_receipt']['transport_engine'], 'adb-shell-cli')
        self.assertEqual((self.root / 'commands').read_text().splitlines(), ['9'])

    def test_explicit_cli_mode_never_opens_native_worker(self):
        with (patch.dict(os.environ, DECKLAB_NATIVE_ADB_COMMAND='0'),
              patch('decklab_core.adb_tasks.bundled_gateway') as gateway):
            task = self.finish()
        gateway.assert_not_called()
        self.assertEqual(task['result']['adb_receipt']['transport_engine'], 'adb-shell-cli')
        self.assertEqual((self.root / 'commands').read_text().splitlines(), ['9'])

    def test_legacy_adb_file_channel_keeps_its_script_and_binary_pipes(self):
        self.mode.write_text('success')
        payload = b'\0\xfffile data' * 1000
        with (patch.dict(os.environ),
              patch('decklab_core.adb_tasks.bundled_gateway', return_value='fixture-worker'),
              patch('decklab_core.transfer_shell.NativeAdbFileChannel.prepare', return_value=None),
              patch.object(NativeAdbCommand, 'supported_by', return_value=True),
              patch.object(NativeAdbCommand, 'prepare',
                           side_effect=AssertionError('file transfer selected the one-shot command channel'))):
            os.environ.pop('DECKLAB_NATIVE_ADB_COMMAND', None)
            with transfer_shell(self.manager, self.device, 'web', '', 'adb', lambda: None) as run:
                self.assertEqual(run("printf 'file preflight'", 3), 'file preflight')
                with run.open_stream('cat', 3) as pipe:
                    pipe.write(payload)
                    pipe.close_input()
                    actual = bytearray()
                    while chunk := pipe.read(4096):
                        actual.extend(chunk)
                    pipe.finish()
            self.assertEqual(actual, payload)
        self.assertEqual((self.root / 'commands').read_text().splitlines(), ['9', '9'])

    def test_required_native_mode_rejects_legacy_worker_before_issuance(self):
        with (patch.dict(os.environ, DECKLAB_NATIVE_ADB_COMMAND='1'),
              patch('decklab_core.adb_tasks.bundled_gateway', return_value='fixture-worker'),
              patch.object(NativeAdbCommand, 'supported_by', return_value=False),
              patch.object(NativeAdbCommand, 'prepare') as prepare):
            task = self.finish()
        prepare.assert_not_called()
        self.assertEqual(task['outcome'], 'not-issued')
        self.assertFalse((self.root / 'commands').exists())

    def test_native_guarded_command_streams_sealed_input_and_records_bounded_output(self):
        data = bytes(range(256)) * (ADB_STDIN_MAX_BYTES // 256)
        spool = self.manager.artifacts
        serial = self.device.serial
        item = spool.create('upload', 'fixture.bin', len(data), 'web', serial)
        for offset in range(0, len(data), 65536):
            spool.append(item['id'], offset, data[offset:offset + 65536], 'web', serial)
        spool.seal(item['id'], 'web', serial)
        destination = self.root / 'received.bin'
        command = 'cat > ' + shlex.quote(str(destination)) + "; printf 'done'; printf 'warning' >&2"
        with self.native_worker(use_default=True) as peer:
            task_id = self.start_task(stdin_artifact=item['id'], command=command)
            wrapper = self.accept_native_command(peer)
            self.assertEqual(self.manager.tasks.store.get(task_id)['outcome'], 'issued')
            self.assertIn(serial, wrapper)
            self.assertIn(Path('/proc/sys/kernel/random/boot_id').read_text().strip(), wrapper)
            self.frame(peer, 1, b'A' * 32768)
            self.frame(peer, 2, b'B' * 8192)
            transferred = bytearray()
            while True:
                channel, chunk = self.read_frame(peer)
                if channel == 4:
                    self.assertEqual(chunk, b'')
                    break
                self.assertEqual(channel, 0)
                transferred.extend(chunk)
                self.assertLessEqual(len(transferred), len(data))
            completed = subprocess.run(['/bin/sh', '-c', wrapper], input=transferred, capture_output=True,
                                       env=dict(os.environ, TEST_BOARD=serial), timeout=3)
            self.frame(peer, 1, completed.stdout[:11])
            self.frame(peer, 1, completed.stdout[11:])
            self.frame(peer, 2, completed.stderr)
            self.frame(peer, 3, bytes([completed.returncode]))
            task = self.wait_task(task_id)
        self.assertEqual((task['state'], task['outcome']), ('completed', 'observed'))
        receipt = task['result']['adb_receipt']
        self.assertEqual((receipt['exit_code'], receipt['adb_exit_code']), (0, 0))
        self.assertEqual(receipt['stdout'], 'A' * 4096)
        self.assertEqual(receipt['stdout_truncated_bytes'], 32768 + len('done') - 4096)
        self.assertEqual(receipt['stderr'], 'B' * 4096)
        self.assertEqual(receipt['stderr_truncated_bytes'], 8192 + len('warning') - 4096)
        self.assertEqual(receipt['stdin_sha256'], hashlib.sha256(data).hexdigest())
        self.assertEqual(destination.read_bytes(), data)
        self.assertEqual(spool.get(item['id'], 'web', serial)['state'], 'consumed')

    def test_native_guard_rejects_replacement_without_executing(self):
        destination = self.root / 'must-not-exist'
        with self.native_worker() as peer:
            task_id = self.start_task(command='touch ' + shlex.quote(str(destination)))
            wrapper = self.accept_native_command(peer)
            self.assertEqual(self.read_frame(peer), (4, b''))
            completed = subprocess.run(['/bin/sh', '-c', wrapper], capture_output=True,
                                       env=dict(os.environ, TEST_BOARD='OTHER-BOARD'), timeout=3)
            self.frame(peer, 1, completed.stdout)
            self.frame(peer, 3, bytes([completed.returncode]))
            task = self.wait_task(task_id)
        self.assertFalse(destination.exists())
        self.assertEqual((task['state'], task['outcome']), ('failed', 'not-issued'))
        self.assertEqual(task['result']['adb_receipt']['state'], 'rejected')
        self.assertEqual(task['result']['adb_receipt']['stdout'], '')
        self.assertFalse(maintenance_for(self.manager).holds(self.device.serial))

    def test_native_lost_marker_requires_recovery_without_replay(self):
        coordinator = maintenance_for(self.manager)
        for mode, state in (('socket-loss', 'disconnected'), ('exit-only', 'unconfirmed')):
            with self.subTest(mode=mode), self.native_worker() as peer:
                task_id = self.start_task(request_id=mode)
                self.accept_native_command(peer)
                self.assertEqual(self.read_frame(peer), (4, b''))
                self.frame(peer, 1, b'partial stdout\n')
                if mode == 'socket-loss':
                    peer.close()
                else:
                    self.frame(peer, 3, b'\x7e')
                task = self.wait_task(task_id)
                self.assertEqual((task['state'], task['outcome']), ('failed', 'unknown'))
                receipt = task['result']['adb_receipt']
                self.assertEqual((receipt['state'], receipt['stdout']), (state, 'partial stdout\n'))
                self.assertIsNone(receipt['exit_code'])
                if mode == 'exit-only':
                    self.assertEqual(receipt['adb_exit_code'], 126)
                self.assertEqual([row['state'] for row in coordinator.holds(self.device.serial)], ['recovery'])
                self.assertEqual(self.actions.start(dict(self.payload, request_id='new-request'), self.device, 'web').status, 423)
                coordinator.recover_operation(task_id, 'web', task['updated'], True, 'serial fixture confirmed stop')
                replay = self.actions.start(dict(self.payload, request_id=mode), self.device, 'web')
                self.assertEqual(replay.payload['task']['id'], task_id)

    def test_native_cancel_in_prepare_never_sends_command_start(self):
        preparing, resume = threading.Event(), threading.Event()
        def block_prepare():
            preparing.set()
            if not resume.wait(4):
                raise ConnectionError('fixture did not release preparation')
        with self.native_worker(block_prepare) as peer:
            task_id = self.start_task()
            try:
                self.assertTrue(preparing.wait(3), 'native preparation did not begin')
                cancelled = self.actions.cancel(task_id, serial=self.device.serial)
                self.assertEqual(cancelled.status, 200, cancelled.payload)
            finally:
                resume.set()
            task = self.wait_task(task_id)
            self.assertEqual(peer.recv(5), b'', 'cancelled preparation issued a command')
        self.assertEqual((task['state'], task['outcome']), ('cancelled', 'not-issued'))
        self.assertFalse(maintenance_for(self.manager).holds(self.device.serial))

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY'), 'set native gateway under test')
    def test_http_cancel_before_dispatch_fence_never_creates_pending_cleanup(self):
        gateway = Path(os.environ['DECKLAB_TEST_NATIVE_GATEWAY']).resolve()
        entered, resume = threading.Event(), threading.Event()
        store = self.manager.tasks.store
        issue = store.issue
        self.mode.write_text('success')
        payload = dict(self.payload, key=self.device.key)

        def pause_at_fence(*args, **kwargs):
            entered.set()
            self.assertTrue(resume.wait(4))
            return issue(*args, **kwargs)

        with (self.authenticated_tasks() as request,
              patch.dict(os.environ, DECKLAB_NATIVE_ADB_COMMAND='0'),
              patch('decklab_core.native_binary.bundled_gateway', return_value=gateway),
              patch('decklab_core.tasks._source_issue_action', side_effect=AssertionError('source dispatch policy')),
              patch.object(store, 'issue', side_effect=pause_at_fence)):
            code, started = request('/api/task-start', payload)
            self.assertEqual(code, 202, started)
            task_id = started['task']['id']
            try:
                self.assertTrue(entered.wait(3))
                code, cancelled = request('/api/task-cancel', {'id': task_id})
                self.assertEqual(code, 200, cancelled)
                self.assertTrue(cancelled['task']['cancel_requested'])
                self.assertEqual(cancelled['task']['outcome'], 'not-issued')
            finally:
                resume.set()
            self.wait_task(task_id)
            code, found = request('/api/task', query={'id': task_id})
            self.assertEqual(code, 200, found)
            task = found['task']
            self.assertEqual((task['state'], task['outcome']), ('cancelled', 'not-issued'))
            self.assertEqual(task['result']['adb_receipt']['state'], 'cancelled')
            self.assertNotIn('cleanup_confirmed', task['result'])
            self.assertFalse(maintenance_for(self.manager).holds(self.device.serial))
            self.assertFalse((self.root / 'commands').exists())

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY'), 'set native gateway under test')
    def test_http_cancel_after_dispatch_fence_preserves_lost_receipt_without_replay(self):
        from decklab_core.adb_tasks import AdbCommand
        gateway = Path(os.environ['DECKLAB_TEST_NATIVE_GATEWAY']).resolve()
        fenced, resume = threading.Event(), threading.Event()
        spawn = AdbCommand.spawn
        self.mode.write_text('drop')
        payload = dict(self.payload, key=self.device.key)

        def pause_after_fence(*args):
            fenced.set()
            self.assertTrue(resume.wait(4))
            process = spawn(*args)
            process.wait(timeout=3)
            return process

        with (self.authenticated_tasks() as request,
              patch.dict(os.environ, DECKLAB_NATIVE_ADB_COMMAND='0'),
              patch('decklab_core.native_binary.bundled_gateway', return_value=gateway),
              patch('decklab_core.tasks._source_issue_action', side_effect=AssertionError('source dispatch policy')),
              patch.object(AdbCommand, 'spawn', staticmethod(pause_after_fence))):
            code, started = request('/api/task-start', payload)
            self.assertEqual(code, 202, started)
            task_id = started['task']['id']
            try:
                self.assertTrue(fenced.wait(3))
                code, found = request('/api/task', query={'id': task_id})
                self.assertEqual(code, 200, found)
                self.assertEqual(found['task']['outcome'], 'issued')
                self.assertIs(found['task']['result']['cleanup_confirmed'], False)
                pending = found['task']['result']['adb_receipt']
                self.assertEqual(pending['state'], 'running')
                self.assertEqual(pending['serial_window']['connection_id'], self.device.connection_id)
                self.assertFalse((self.root / 'commands').exists())
                code, cancelled = request('/api/task-cancel', {'id': task_id})
                self.assertEqual(code, 200, cancelled)
                self.assertTrue(cancelled['task']['cancel_requested'])
            finally:
                resume.set()
            self.wait_task(task_id)
            code, found = request('/api/task', query={'request_id': payload['request_id']})
            self.assertEqual(code, 200, found)
            task = found['task']
            self.assertEqual((task['id'], task['state'], task['outcome']), (task_id, 'failed', 'unknown'))
            self.assertEqual(task['result']['adb_receipt']['stdout'], 'partial stdout\n')
            coordinator = maintenance_for(self.manager)
            self.assertEqual([row['state'] for row in coordinator.holds(self.device.serial)], ['recovery'])
            code, replay = request('/api/task-start', payload)
            self.assertEqual(code, 202, replay)
            self.assertEqual((replay['task']['id'], replay['task']['outcome']), (task_id, 'unknown'))
            confirmation = {'id': task_id, 'expected_updated': task['updated'], 'process_stopped_confirmed': True,
                            'reason': 'Fixture observed the original command stop'}
            with patch('decklab_core.task_recovery._source_recovery', side_effect=AssertionError('source recovery')):
                code, recovered = request('/api/task-recovery', confirmation)
                self.assertEqual(request('/api/task-recovery', confirmation), (code, recovered))
                self.assertEqual(request('/api/task-recovery', dict(confirmation, reason='Different note'))[0], 409)
            self.assertEqual(code, 200, recovered)
            self.assertEqual(recovered['task']['outcome'], 'unknown')
            self.assertFalse(coordinator.holds(self.device.serial))
            self.assertEqual((self.root / 'commands').read_text().splitlines(), ['9'])

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY'), 'set native gateway under test')
    def test_http_connection_change_during_fence_cannot_run_on_new_generation(self):
        gateway = Path(os.environ['DECKLAB_TEST_NATIVE_GATEWAY']).resolve()
        store = self.manager.tasks.store
        issue = store.issue
        self.mode.write_text('success')
        payload = dict(self.payload, key=self.device.key)

        def replace_connection(*args, **kwargs):
            issue(*args, **kwargs)
            self.device.connection_id = 'b' * 24

        with (self.authenticated_tasks() as request,
              patch.dict(os.environ, DECKLAB_NATIVE_ADB_COMMAND='0'),
              patch('decklab_core.native_binary.bundled_gateway', return_value=gateway),
              patch.object(store, 'issue', side_effect=replace_connection)):
            code, started = request('/api/task-start', payload)
            self.assertEqual(code, 202, started)
            task_id = started['task']['id']
            self.wait_task(task_id)
            code, found = request('/api/task', query={'id': task_id})
            self.assertEqual(code, 200, found)
            task = found['task']
            receipt = task['result']['adb_receipt']
            self.assertEqual((task['state'], task['outcome'], receipt['state']), ('failed', 'not-issued', 'rejected'))
            self.assertEqual(receipt['serial_window']['connection_id'], payload['connection_id'])
            self.assertIs(task['result']['cleanup_confirmed'], True)
            self.assertFalse(maintenance_for(self.manager).holds(self.device.serial))
            self.assertFalse((self.root / 'commands').exists())

    def test_native_input_read_error_closes_command_and_preserves_artifact(self):
        spool = self.manager.artifacts
        serial = self.device.serial
        item = spool.create('upload', 'fixture.bin', 1, 'web', serial)
        spool.append(item['id'], 0, b'X', 'web', serial)
        spool.seal(item['id'], 'web', serial)
        source = Mock()
        source.read.side_effect = OSError('fixture input became unreadable')
        with self.native_worker() as peer, patch.object(spool, 'open', return_value=nullcontext(source)):
            task_id = self.start_task(stdin_artifact=item['id'], command='cat')
            self.accept_native_command(peer)
            self.assertEqual(peer.recv(5), b'', 'input read failure left the shell reading stdin')
            task = self.wait_task(task_id)
        source.read.assert_called_once()
        self.assertEqual((task['state'], task['outcome']), ('failed', 'unknown'))
        self.assertIn('无法读取 ADB 命令输入文件', task['result']['adb_receipt']['stderr'])
        self.assertEqual(spool.get(item['id'], 'web', serial)['state'], 'ready')
        self.assertEqual([row['state'] for row in maintenance_for(self.manager).holds(serial)], ['recovery'])

    def test_titanx_receipt_correlates_only_the_failed_case_round(self):
        from decklab_core.board_ownership import ownership_for

        serial = self.device.serial
        payload = {'titanx': {'job_id': '51_999', 'command_id': 'step-1',
                              'case_code': 'SAMPLE_TEST', 'round': 3}}
        denied = self.actions.start(dict(self.payload, **payload), self.device, 'web')
        self.assertEqual(denied.status, 423)
        owner = ownership_for(self.manager)
        proof = owner.claim(serial, 'web')['execution_lease']
        try:
            with owner.scope('web', proof=proof):
                task = self.finish(**payload)
            store = self.manager.tasks.store
            steps = store.titanx_case_receipts(serial, '51_999', 'sample_test', 3)
            self.assertEqual([row['id'] for row in steps], [task['id']])
            self.assertEqual(steps[0]['exit_code'], 7)
            self.assertEqual(store.titanx_case_receipts(serial, '51_999', 'OTHER', 3), [])
            self.assertEqual(store.titanx_case_receipts(serial, '51_999', 'SAMPLE_TEST', 2), [])
            self.assertEqual(store.titanx_case_receipts('OTHER', '51_999', 'SAMPLE_TEST', 3), [])
        finally:
            owner.release(serial, 'web', '', proof)

    def test_ssh_command_uses_its_own_receipt_and_requires_the_board_lease(self):
        from contextlib import nullcontext
        from decklab_core.board_ownership import ownership_for
        from decklab_core.tasks import TaskError

        payload = dict(self.payload, kind='ssh-command')
        self.assertEqual(self.actions.start(payload, self.device, 'web').status, 423)
        owner = ownership_for(self.manager)
        proof = owner.claim(self.device.serial, 'web')['execution_lease']
        try:
            with owner.scope('web', proof=proof), patch('decklab_core.adb_tasks.command_channel',
                    return_value=nullcontext(['/bin/sh', '-c'])):
                with patch.dict(os.environ, TEST_BOARD=self.device.serial):
                    task = self.finish(kind='ssh-command', ssh_login={'user':'tester','password':'fixture-secret'})
            self.assertNotIn('fixture-secret', str(task))
            receipt = task['result']['ssh_receipt']
            self.assertEqual((receipt['exit_code'], receipt['stderr']), (7, 'stderr'))
            with owner.scope('web', proof=proof), patch('decklab_core.adb_tasks.command_channel',
                    side_effect=TaskError('SSH host key unavailable', 409)):
                failed = self.finish(kind='ssh-command', request_id='ssh-failed-login')
            self.assertEqual(failed['outcome'], 'not-issued')
        finally:
            owner.release(self.device.serial, 'web', '', proof)

    def test_registered_command_rejects_cross_transport_payload_before_discovery(self):
        from decklab_core.adb_tasks import start_adb, start_ssh
        from decklab_core.tasks import TaskError

        ssh_payload = dict(self.payload, kind='ssh-command')
        with patch('decklab_core.adb_tasks.usb_identity') as discover:
            for handler, payload in ((start_adb, ssh_payload), (start_ssh, self.payload),
                                     (start_adb, dict(self.payload, ssh_login={'user': 'example', 'password': 'example'}))):
                with self.subTest(handler=handler.__name__), self.assertRaises(TaskError):
                    handler(self.manager, self.device, payload, 'web')
            discover.assert_not_called()
        self.assertEqual(self.manager.tasks.store.list(), [])

    def test_missing_adb_uses_serial_identity_for_the_ssh_task(self):
        from contextlib import nullcontext
        from decklab_core.board_ownership import ownership_for
        owner = ownership_for(self.manager)
        serial = self.device.serial
        proof = owner.claim(serial, 'web')['execution_lease']
        facts = {'boot_id': Path('/proc/sys/kernel/random/boot_id').read_text().strip(), 'host_keys': 'fixture'}
        try:
            with owner.scope('web', proof=proof), patch.dict(os.environ, TEST_BOARD=serial), \
                    patch('decklab_core.platform_tools.adb_executable', return_value=None), \
                    patch('decklab_core.adb_tasks.serial_ssh_identity', return_value=facts) as identity, \
                    patch('decklab_core.adb_tasks.command_channel', return_value=nullcontext(['/bin/sh', '-c'])) as channel:
                task = self.finish(kind='ssh-command', request_id='ssh-without-adb')
            identity.assert_called_once_with(self.device, 'web', '', self.device.connection_id)
            self.assertIsNone(channel.call_args.args[1])
            receipt = task['result']['ssh_receipt']
            self.assertEqual((receipt['exit_code'], receipt['identity_channel']), (7, 'uart'))
            self.assertEqual(receipt['stderr'], 'stderr')
        finally:
            owner.release(serial, 'web', '', proof)

    def test_sealed_input_is_streamed_to_guarded_shell_and_replay_is_idempotent(self):
        data = (b'#!/bin/sh\nprintf "hello"\n' * 4000)[:61440]
        spool = self.manager.artifacts
        serial = self.device.serial
        ready = spool.create('upload', 'case.sh', len(data), 'web', serial)
        spool.append(ready['id'], 0, data, 'web', serial)
        spool.seal(ready['id'], 'web', serial)
        destination = self.root / 'script-on-board'
        payload = {'stdin_artifact': ready['id'], 'command': 'cat > ' + shlex.quote(str(destination))}
        task = self.finish(**payload)
        self.assertEqual(task['outcome'], 'observed')
        self.assertEqual(task['result']['adb_receipt']['stdin_sha256'], hashlib.sha256(data).hexdigest())
        self.assertEqual(destination.read_bytes(), data)
        self.assertEqual(spool.get(ready['id'], 'web', serial)['state'], 'consumed')
        replay = self.actions.start(dict(self.payload, **payload), self.device, 'web')
        self.assertEqual(replay.payload['task']['id'], task['id'])
        self.assertEqual((self.root / 'commands').read_text().splitlines(), ['9'])

    def test_staged_case_command_keeps_source_and_appears_in_the_reserved_case(self):
        from decklab_core.board_ownership import ownership_for

        serial = self.device.serial
        script = '# ' + 'a' * 3000 + '\nprintf "long case"\nexit 7\n'
        data = script.encode()
        spool = self.manager.artifacts
        item = spool.create('upload', 'titanx-case-command', len(data), 'web', serial)
        spool.append(item['id'], 0, data, 'web', serial)
        spool.seal(item['id'], 'web', serial)
        owner = ownership_for(self.manager)
        proof = owner.claim(serial, 'web')['execution_lease']
        try:
            with owner.scope('web', proof=proof):
                task = self.finish(stdin_artifact=item['id'],
                    command='cmd=$(/bin/cat && printf .) || exit; exec /bin/sh -c "${cmd%.}" </dev/null')
            receipt = task['result']['adb_receipt']
            self.assertEqual((receipt['stdout'], receipt['exit_code']), ('long case', 7))
            self.assertEqual(receipt['script_preview'], script)
            scope = (receipt['reservation_id'], 'web', 0, time.time())
            rows = self.manager.tasks.store.titanx_case_receipts(serial, 'job', 'CASE', 1, reservation=scope)
            self.assertEqual([row['id'] for row in rows], [task['id']])
        finally:
            owner.release(serial, 'web', '', proof)

    def test_interactive_task_registers_closes_and_deduplicates_session(self):
        import socket
        from decklab_core.actions import DeviceActions
        from decklab_core.adb_session import AdbSession

        local, peer = socket.socketpair()
        self.addCleanup(peer.close)
        def open_fixture(session):
            self.assertEqual(session.endpoint, '9')
            session.initial = b'fixture shell ready'
            return local
        self.payload.pop('command')
        self.payload.pop('timeout', None)
        with patch.object(self.device, 'stable_dir', return_value=str(self.root)), patch.object(
                AdbSession, '_open_transport', open_fixture):
            task = self.finish(kind='adb-connect')
            self.assertEqual(task['state'], 'completed', task)
            sid = task['result']['sid']
            self.assertEqual(self.finish(kind='adb-connect')['result']['sid'], sid)
            self.assertEqual([s['kind'] for s in self.device.list_sessions()], ['adb'])
            action = DeviceActions(self.manager)
            self.assertEqual(action.execute('session-send', {'sid': sid, 'data': 'pwd\n'}, self.device).status, 200)
            self.assertEqual(peer.recv(64), b'\x00\x04\x00\x00\x00pwd\n')
            self.assertEqual(action.execute('session-close', {'sid': sid}, self.device).status, 200)
            self.assertEqual(self.device.list_sessions(), [])

    def test_remembered_port_orders_probes_but_configuration_changes_abort_dispatch(self):
        serial = self.device.serial
        self.manager.hardware.board_tests[serial] = {'usb_port': '2-1'}
        self.manager.adb_usb_paths[serial] = '2-2'
        probes = []

        def identify(executable, endpoint, timeout):
            probes.append(endpoint)
            self.manager.hardware.board_tests[serial] = {'usb_port': '2-2'}
            return {'serial': serial if endpoint == '9' else 'OTHER',
                    'boot_id': Path('/proc/sys/kernel/random/boot_id').read_text().strip()}

        with patch('decklab_core.board_cases.transport_identity', side_effect=identify):
            reply = self.actions.start(self.payload, self.device, 'web')
        self.assertEqual(probes, ['9', '7'])
        self.assertEqual(reply.status, 409)
        self.assertIn('接线配置已变化', str(reply.payload))
        self.assertFalse((self.root / 'commands').exists())

    def test_reenumeration_before_command_rejects_even_the_same_boot(self):
        self.manager.hardware.board_tests[self.device.serial] = {'usb_port': '2-2'}
        with patch('decklab_core.usb_topology.usb_device',
                   side_effect=[{'generation': n} for n in (7, 7, 8, 8)]):
            task = self.finish()
        self.assertEqual(task['outcome'], 'not-issued')
        self.assertIn('原 USB 调试连接不可用', task['error'])
        self.assertFalse((self.root / 'commands').exists())

    def test_records_remote_exit_and_serial_cursor_on_exact_usb_board(self):
        task = self.finish()
        receipt = task['result']['adb_receipt']
        self.assertEqual((task['state'], task['outcome']), ('completed', 'observed'))
        self.assertEqual((receipt['exit_code'], receipt['stdout'], receipt['stderr']), (7, '中文\n', 'stderr'))
        self.assertEqual(receipt['command'], self.payload['command'])
        self.assertEqual(receipt['transport_id'], '9')
        self.assertEqual(receipt['usb_port'], '2-2')
        self.assertEqual(receipt['serial_window'], {'connection_id': self.device.connection_id, 'start_off': 0})
        self.assertGreaterEqual(receipt['finished_at'], receipt['started_at'])
        self.assertEqual(self.actions.query(task['id'], 'other').status, 404)
        self.assertFalse(maintenance_for(self.manager).holds(self.device.serial))
        again = self.actions.start(self.payload, self.device, 'web').payload['task']
        self.assertEqual(again['id'], task['id'])
        self.assertEqual(self.actions.start(dict(self.payload, command='exit 0'), self.device, 'web').status, 409)
        self.assertEqual((self.root / 'commands').read_text().splitlines(), ['9'])

    def test_lost_receipt_retains_partial_output_and_requires_recovery_without_replay(self):
        task = self.finish('drop')
        receipt = task['result']['adb_receipt']
        self.assertEqual((task['state'], task['outcome']), ('failed', 'unknown'))
        self.assertEqual((receipt['state'], receipt['exit_code'], receipt['adb_exit_code']), ('disconnected', None, 1))
        self.assertEqual(receipt['stdout'], 'partial stdout\n')
        self.assertEqual(receipt['stderr'], 'USB closed\n')
        coordinator = maintenance_for(self.manager)
        self.assertEqual([row['state'] for row in coordinator.holds(self.device.serial)], ['recovery'])
        self.assertEqual(self.actions.start(dict(self.payload, request_id='fixture-request-2'), self.device, 'web').status, 423)
        recovered = coordinator.recover_operation(task['id'], 'web', task['updated'], True, 'serial fixture confirmed stop')
        self.assertEqual(recovered['outcome'], 'unknown')
        self.assertFalse(coordinator.holds(self.device.serial))
        self.assertEqual(self.actions.start(self.payload, self.device, 'web').payload['task']['id'], task['id'])
        self.assertEqual((self.root / 'commands').read_text().splitlines(), ['9'])

    def test_guard_rejects_replacement_before_running_and_timeout_keeps_partial_output(self):
        task = self.finish('replaced', command='printf must-not-run')
        self.assertEqual((task['state'], task['outcome']), ('failed', 'not-issued'))
        self.assertEqual(task['result']['adb_receipt']['stdout'], '')
        self.assertEqual(task['result']['adb_receipt']['state'], 'rejected')
        self.assertFalse(maintenance_for(self.manager).holds(self.device.serial))
        task = self.finish('timeout', request_id='timeout-attempt', timeout=1)
        receipt = task['result']['adb_receipt']
        self.assertEqual((receipt['state'], receipt['stdout'], receipt['exit_code']), ('timed-out', 'partial stdout\n', None))
        self.assertEqual(task['outcome'], 'unknown')

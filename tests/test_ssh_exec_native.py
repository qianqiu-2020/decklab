"""Native verified SSH running the real durable task and transfer paths on loopback."""
from contextlib import ExitStack
import os
from pathlib import Path
from queue import Queue
import shutil
import socket
import subprocess
import tempfile
import threading
import time
from unittest.mock import patch
import unittest

import paramiko

from decklab_core import adb_native
from decklab_core.binary_file_transfer import BinaryFileTransfer
from decklab_core.board_maintenance import maintenance_for
from decklab_core.board_ownership import ownership_for
from decklab_core.device import Device
from decklab_core.devices import Manager
from decklab_core.ssh_command import verified_channel
from decklab_core.storage import Store
from decklab_core.task_actions import TaskActions
from decklab_core.transfer_shell import transfer_shell


SERIAL = 'FIXTURE-SSH-BOARD'
TTY = '/fixture/virtual-tty'
BOOT_ID = Path('/proc/sys/kernel/random/boot_id')


class Peer(paramiko.ServerInterface):
    def __init__(self, allow_exec=None):
        self.allow_exec = allow_exec
        self.logins = []
        self.commands = []
        self.pending = Queue()
        self.executing = threading.Event()
        self.channel_closed = threading.Event()
        self.input_received = threading.Event()
        self.output_blocked = threading.Event()

    def get_allowed_auths(self, username):
        return 'password'

    def check_auth_password(self, username, password):
        self.logins.append(username)
        accepted = (username, password) == ('fixture', 'synthetic-fixture-secret')
        return paramiko.AUTH_SUCCESSFUL if accepted else paramiko.AUTH_FAILED

    def check_channel_request(self, kind, chanid):
        return paramiko.OPEN_SUCCEEDED if kind == 'session' else paramiko.OPEN_FAILED_ADMINISTRATIVELY_PROHIBITED

    def check_channel_exec_request(self, channel, command):
        self.commands.append(command)
        self.pending.put(command)
        self.executing.set()
        return self.allow_exec is None or self.allow_exec.wait(4)


@unittest.skipUnless(shutil.which('go') and BOOT_ID.is_file(), 'requires Go and a Linux fixture shell')
class NativeSSHExecTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        temp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(temp.cleanup)
        cls.gateway = Path(temp.name) / 'decklab-mcp-gateway'
        source = Path(__file__).resolve().parents[1] / 'native/mcp-gateway'
        subprocess.run(['go', 'build', '-trimpath', '-o', str(cls.gateway), '.'], cwd=source, check=True)
        cls.key = paramiko.RSAKey.generate(2048)

    def setUp(self):
        ctx = ExitStack()
        self.addCleanup(ctx.close)
        self.context = ctx
        self.temp = Path(ctx.enter_context(tempfile.TemporaryDirectory()))
        store = Store(self.temp / 'registry.sqlite3')
        ctx.callback(store.close)
        record = store.bind({'serial': SERIAL, 'serial_source': 'device-tree', 'identity_status': 'confirmed',
                             'ok': True, 'ips': ['eth0 192.0.2.3/24']}, 'fixture', TTY)
        self.manager = Manager(store)
        ctx.callback(self.manager.close)
        self.device = Device('fixture', TTY, self.manager, record=record, board=self.manager.boards[SERIAL])
        self.device.board.attach(self.device)
        self.device.present = True
        self.actions = TaskActions(self.manager)
        station = adb_native.StationAdbWorker()
        ctx.callback(station.close)
        ctx.enter_context(patch.object(adb_native, '_worker', station))
        ctx.enter_context(patch('decklab_core.native_binary.bundled_gateway', return_value=self.gateway))
        ctx.enter_context(patch('decklab_core.ssh_exec_native.bundled_gateway', return_value=self.gateway))
        ctx.enter_context(patch('decklab_core.ssh_command.ssh_address', return_value='127.0.0.1'))
        ctx.enter_context(patch('decklab_core.platform_tools.adb_executable', return_value=None))
        ctx.enter_context(patch('decklab_core.adb_tasks.READ_IDENTITY', 'serial=$FIXTURE_BOARD\n'))
        ctx.enter_context(patch('decklab_core.ssh_command.shutil.which',
                                side_effect=AssertionError('verified SSH unexpectedly selected legacy CLI')))
        store.bind({'serial': SERIAL, 'serial_source': 'device-tree', 'identity_status': 'confirmed',
                    'ok': True, 'ips': ['eth0 192.0.2.3/24']}, 'fixture', TTY, connection_id=self.device.connection_id)
        self.assertTrue(store.save_ssh_credentials(SERIAL, 'fixture', 'synthetic-fixture-secret',
                                                   self.device.connection_id, 0))
        self.payload = {'kind': 'ssh-command', 'key': self.device.key, 'serial': SERIAL,
                        'connection_id': self.device.connection_id, 'request_id': 'fixture-ssh-exec',
                        'command': "printf 'native stdout\\n'; printf 'native stderr\\n' >&2; exit 7"}

    def server(self, mode='success', *, known_key=None, allow_exec=None):
        listener = self.context.enter_context(socket.socket())
        listener.bind(('127.0.0.1', 0))
        listener.listen()
        listener.settimeout(5)
        self.context.enter_context(patch('decklab_core.ssh_command.SSH_PORT', listener.getsockname()[1]))
        peer = Peer(allow_exec)
        faults = Queue()

        def run():
            try:
                connection, _ = listener.accept()
                with connection, paramiko.Transport(connection) as server:
                    server.add_server_key(self.key)
                    server.start_server(server=peer)
                    while server.is_active():
                        channel = server.accept(.2)
                        if channel is None:
                            continue
                        with channel:
                            command = peer.pending.get(timeout=3)
                            if mode == 'backpressure' and command == b'fixture-backpressure':
                                channel.settimeout(.3)
                                try:
                                    for _ in range(256):
                                        channel.sendall(b'x' * 65536)
                                except socket.timeout:
                                    peer.output_blocked.set()
                                    deadline = time.monotonic() + 5
                                    while not channel.closed and server.is_active() and time.monotonic() < deadline:
                                        time.sleep(.02)
                                    if channel.closed:
                                        peer.channel_closed.set()
                                continue
                            if mode == 'early-exit':
                                channel.sendall(b'early exit\n')
                                channel.send_exit_status(0)
                                continue
                            if mode in ('drop', 'cancel'):
                                channel.sendall(b'partial stdout\n')
                                if mode == 'drop':
                                    server.close()
                                    break
                                deadline = time.monotonic() + 5
                                while not channel.closed and server.is_active() and time.monotonic() < deadline:
                                    time.sleep(.02)
                                if channel.closed or not server.is_active():
                                    peer.channel_closed.set()
                                continue
                            channel.settimeout(4)
                            supplied = bytearray()
                            while part := channel.recv(65536):
                                peer.input_received.set()
                                supplied.extend(part)
                            serial = 'OTHER-BOARD' if mode == 'replacement' else SERIAL
                            result = subprocess.run(['/bin/sh', '-c', command.decode()], input=supplied, capture_output=True,
                                                    env={**os.environ, 'FIXTURE_BOARD': serial}, timeout=4)
                            channel.sendall(result.stdout)
                            channel.sendall_stderr(result.stderr)
                            channel.send_exit_status(result.returncode)
            except (EOFError, OSError, paramiko.SSHException) as error:
                if mode not in ('wrong-key', 'drop'):
                    faults.put(error)

        thread = threading.Thread(target=run, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 7)
        boot = '01abcdef-0000-0000-0000-000000000001' if mode == 'different-boot' else BOOT_ID.read_text().strip()
        facts = {'boot_id': boot,
                 'host_keys': (known_key or self.key).get_name() + ' ' + (known_key or self.key).get_base64()}
        for path in ('decklab_core.adb_tasks.serial_ssh_identity', 'decklab_core.transfer_shell.serial_ssh_identity'):
            self.context.enter_context(patch(path, return_value=facts))
        return peer, faults

    def verified_connection(self):
        key = self.key.get_name() + ' ' + self.key.get_base64()
        credentials = ('fixture', 'synthetic-fixture-secret', True)
        return verified_channel('127.0.0.1', key, credentials, lambda: None, use_native=True)

    def submit(self):
        owner = ownership_for(self.manager)
        lease = owner.claim(SERIAL, 'web')['execution_lease']
        with owner.scope('web', proof=lease):
            started = self.actions.start(self.payload, self.device, 'web')
            self.assertEqual(started.status, 202, started.payload)
        return started.payload['task']['id'], owner, lease

    def result(self, task_id):
        deadline = time.monotonic() + 7
        while time.monotonic() < deadline:
            with self.manager.tasks._lock:
                if task_id not in self.manager.tasks._active:
                    return self.actions.query(task_id, serial=SERIAL).payload['task']
            time.sleep(.02)
        self.fail('fixture task did not finish')

    def test_task_preserves_separate_streams_and_board_exit(self):
        peer, faults = self.server()
        task_id, owner, lease = self.submit()
        task = self.result(task_id)
        self.assertEqual((task['state'], task['outcome']), ('completed', 'observed'))
        receipt = task['result']['ssh_receipt']
        self.assertEqual(receipt['transport_engine'], 'native-ssh-exec')
        self.assertEqual((receipt['exit_code'], receipt['stdout'], receipt['stderr']),
                         (7, 'native stdout\n', 'native stderr\n'))
        self.assertNotIn('synthetic-fixture-secret', str(task))
        self.assertEqual(peer.logins, ['fixture'])
        self.assertEqual(len(peer.commands), 1)
        self.assertTrue(faults.empty())
        owner.release(SERIAL, 'web', '', lease)

    def test_replacement_host_key_never_receives_password_or_exec(self):
        peer, _ = self.server('wrong-key', known_key=paramiko.RSAKey.generate(2048))
        task_id, _, _ = self.submit()
        self.assertEqual(self.result(task_id)['outcome'], 'not-issued')
        self.assertEqual(peer.logins, [])
        self.assertEqual(peer.commands, [])

    def test_same_host_key_with_replaced_board_does_not_run_payload(self):
        peer, _ = self.server('replacement')
        task_id, _, _ = self.submit()
        task = self.result(task_id)
        self.assertEqual(task['outcome'], 'not-issued')
        receipt = task['result']['ssh_receipt']
        self.assertEqual((receipt['state'], receipt['stdout']), ('rejected', ''))
        self.assertEqual(peer.logins, ['fixture'])
        self.assertEqual(len(peer.commands), 1)
        self.assertFalse(maintenance_for(self.manager).holds(SERIAL))

    def test_new_boot_with_same_board_and_host_key_does_not_run_payload(self):
        peer, _ = self.server('different-boot')
        task_id, _, _ = self.submit()
        task = self.result(task_id)
        receipt = task['result']['ssh_receipt']
        self.assertEqual((task['outcome'], receipt['state'], receipt['stdout']), ('not-issued', 'rejected', ''))
        self.assertEqual(peer.logins, ['fixture'])
        self.assertEqual(len(peer.commands), 1)
        self.assertFalse(maintenance_for(self.manager).holds(SERIAL))

    def test_missing_exit_holds_board_and_repeat_returns_original(self):
        peer, _ = self.server('drop')
        task_id, owner, lease = self.submit()
        task = self.result(task_id)
        self.assertEqual((task['state'], task['outcome']), ('failed', 'unknown'))
        receipt = task['result']['ssh_receipt']
        self.assertEqual((receipt['state'], receipt['stdout'], receipt['exit_code']), ('disconnected', 'partial stdout\n', None))
        self.assertEqual([row['state'] for row in maintenance_for(self.manager).holds(SERIAL)], ['recovery'])
        with owner.scope('web', proof=lease):
            previous = self.actions.start(self.payload, self.device, 'web')
            another = self.actions.start(dict(self.payload, request_id='another-exec'), self.device, 'web')
        self.assertEqual(previous.payload['task']['id'], task_id)
        self.assertEqual(another.status, 423)
        self.assertEqual((len(peer.logins), len(peer.commands)), (1, 1))

    def test_cancellation_closes_remote_channel_and_keeps_unknown_hold(self):
        peer, _ = self.server('cancel')
        task_id, _, _ = self.submit()
        self.assertTrue(peer.executing.wait(4))
        self.actions.cancel(task_id, actor='web', serial=SERIAL)
        task = self.result(task_id)
        self.assertEqual((task['state'], task['outcome']), ('cancelled', 'unknown'))
        self.assertTrue(peer.channel_closed.wait(3))
        self.assertEqual([row['state'] for row in maintenance_for(self.manager).holds(SERIAL)], ['recovery'])
        self.assertEqual((len(peer.logins), len(peer.commands)), (1, 1))

    def test_binary_upload_and_download_reuse_one_verified_connection(self):
        peer, faults = self.server()
        data = bytes(range(256)) * 4100
        target = self.temp / 'uploaded.bin'
        check = lambda: None
        with transfer_shell(self.manager, self.device, 'web', '', 'ssh', check) as run:
            upload = BinaryFileTransfer(run, check)
            upload.start('upload', str(target), size=len(data))
            upload.write(0, data[:1048576])
            upload.write(1048576, data[1048576:])
            upload.finish()
            download = BinaryFileTransfer(run, check)
            download.start('download', str(target))
            received = download.read(0, 1048576) + download.read(1048576, len(data) - 1048576)
            download.finish()
        self.assertEqual(received, data)
        self.assertEqual(target.read_bytes(), data)
        self.assertEqual(peer.logins, ['fixture'])
        self.assertGreaterEqual(len(peer.commands), 5)
        self.assertTrue(faults.empty())

    def test_input_sent_before_ssh_exec_acceptance_is_delivered_after_acknowledgement(self):
        allow_exec = threading.Event()
        self.addCleanup(allow_exec.set)
        peer, _ = self.server(allow_exec=allow_exec)
        data = bytes(range(256))
        with self.verified_connection() as channel:
            process = channel.spawn('cat', subprocess.PIPE)
            self.assertTrue(peer.executing.wait(3))
            process.stdin.write(data)
            process.stdin.close()
            self.assertFalse(peer.input_received.is_set())
            allow_exec.set()
            self.assertEqual(process.wait(timeout=4), 0)
            self.assertEqual(b''.join(iter(lambda: process.stdout.read1(1024), b'')), data)
        self.assertEqual(peer.commands, [b'cat'])

    def test_remote_success_with_open_input_leaves_verified_connection_reusable(self):
        peer, faults = self.server('early-exit')
        with self.verified_connection() as channel:
            for command in ('fixture-first', 'fixture-next'):
                process = channel.spawn(command, subprocess.PIPE)
                # Leave stdin alone. Receiving the exit must close the local
                # child socket and its reader without retiring the master.
                self.assertEqual(process.wait(timeout=4), 0)
                self.assertEqual(process.stdout.read1(1024), b'early exit\n')
        self.assertEqual(peer.commands, [b'fixture-first', b'fixture-next'])
        self.assertEqual(peer.logins, ['fixture'])
        self.assertTrue(faults.empty())

    def test_cancelled_backpressured_output_releases_only_the_command_channel(self):
        peer, faults = self.server('backpressure')
        with self.verified_connection() as channel:
            process = channel.spawn('fixture-backpressure', subprocess.PIPE)
            self.assertTrue(peer.output_blocked.wait(5))
            process.kill()
            self.assertEqual(process.wait(timeout=4), 255)
            self.assertFalse(process.remote_exited)
            self.assertTrue(peer.channel_closed.wait(3))
            followup = channel.spawn("printf 'cleanup probe\\n'", subprocess.DEVNULL)
            self.assertEqual(followup.wait(timeout=4), 0)
            self.assertEqual(followup.stdout.read1(1024), b'cleanup probe\n')
        self.assertEqual(peer.commands, [b'fixture-backpressure', b"printf 'cleanup probe\\n'"])
        self.assertEqual(peer.logins, ['fixture'])
        self.assertTrue(faults.empty())

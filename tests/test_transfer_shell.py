"""Exercise data-safe transport binding with local fake ADB and an SSH receiver."""
import json
from contextlib import ExitStack
import os
from pathlib import Path
from queue import Empty, Queue
import shutil
import shlex
import socket
import subprocess
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

import paramiko

from decklab_core.file_transfer import TransferError
from decklab_core.tasks import TaskCancelled, TaskError
from decklab_core.transfer_shell import transfer_shell


@unittest.skipUnless(os.name == 'posix' and Path('/proc/sys/kernel/random/boot_id').exists(),
                     'uses a local POSIX shell fixture')
class TransferShellTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.executable = self.root / 'adb'
        self.executable.write_text("""#!/usr/bin/env python3
import json
import os
from pathlib import Path
import sys

root = Path(__file__).parent
assert sys.argv[1:5] == ['-t', '7', 'shell', '-T']
assert os.environ['ADB_SERVER_SOCKET'] == 'tcp:5037'
(root / 'last-argv').write_text(json.dumps(sys.argv[1:]))
with (root / 'commands').open('a') as commands:
    commands.write(json.dumps(sys.argv[5]) + '\\n')
env = dict(os.environ, TEST_BOARD=(root / 'connected').read_text())
os.execve('/bin/sh', ['sh', '-c', sys.argv[5]], env)
""", encoding='utf-8')
        self.executable.chmod(0o700)
        (self.root / 'connected').write_text('FIXTURE')
        self.boot_id = Path('/proc/sys/kernel/random/boot_id').read_text().strip()
        self.manager = SimpleNamespace(store=Mock(has_conflict=Mock(return_value=False)),
                                       hardware=SimpleNamespace(board_tests={'FIXTURE': {'usb_port': '2-1'}}))
        self.device = SimpleNamespace(serial='FIXTURE', connection_id='original', stop=threading.Event(),
                                      present=True, board=SimpleNamespace())
        self.device.board.connection = self.device
        self.check = Mock()
        for fix in (patch('decklab_core.platform_tools.adb_executable', return_value=str(self.executable)),
                    patch('decklab_core.adb_tasks.READ_IDENTITY', 'serial=$TEST_BOARD\n')):
            fix.start()
            self.addCleanup(fix.stop)

    def link(self, channel='adb'):
        return transfer_shell(self.manager, self.device, 'web', '', channel, self.check)

    def test_adb_pins_one_transport_and_does_not_put_script_on_argv(self):
        discovery = ('2-1', '7', {'boot_id': self.boot_id})
        with patch('decklab_core.transfer_shell.find_transport', return_value=discovery) as scan, self.link() as run:
            data = 'private file text' * 2000
            self.assertEqual(run("printf '%s\\n' '" + data + "'", 4), data + '\n')
            self.assertEqual(run("printf 'second\\n'", 4), 'second\n')
            scan.assert_called_once()
            self.assertIs(scan.call_args.kwargs['manager'], self.manager)
            self.assertNotIn('private file text', ' '.join(json.loads((self.root / 'last-argv').read_text())))
            (self.root / 'connected').write_text('REPLACEMENT')
            with self.assertRaisesRegex(TaskError, '启动编号已变化'):
                run("printf 'do not run' > " + str(self.root / 'wrong-target'), 4)
        self.assertFalse((self.root / 'wrong-target').exists())

    def test_invalid_boot_and_cancelled_channel_refuse_an_operation(self):
        invalid = ('2-1', '7', {'boot_id': 'abcdabcd-0000-0000-0000-000000000001'})
        with patch('decklab_core.transfer_shell.find_transport', return_value=invalid), self.link() as run:
            with self.assertRaisesRegex(TaskError, '启动编号已变化'):
                run("printf 'do not run' > " + str(self.root / 'wrong-target'), 4)
        self.assertFalse((self.root / 'wrong-target').exists())
        discovery = ('2-1', '7', {'boot_id': self.boot_id})
        with patch('decklab_core.transfer_shell.find_transport', return_value=discovery), self.link() as run:
            self.check.side_effect = TaskCancelled('cancelled')
            with self.assertRaises(TaskCancelled):
                run("printf 'do not run' > " + str(self.root / 'wrong-target'), 4)
            # Task-owned cleanup can use its own cancellation-independent guard.
            self.assertEqual(run("printf 'cleanup\\n'", 4, check=lambda: None), 'cleanup\n')
            self.device.connection_id = 'replaced'
            with self.assertRaisesRegex(TaskError, '原板卡连接已变化'):
                run("printf 'do not run' > " + str(self.root / 'wrong-target'), 4, check=lambda: None)
        self.assertFalse((self.root / 'wrong-target').exists())

    def test_oversized_output_never_enters_a_receipt(self):
        discovery = ('2-1', '7', {'boot_id': self.boot_id})
        with patch('decklab_core.transfer_shell.find_transport', return_value=discovery), self.link() as run:
            with self.assertRaisesRegex(TransferError, '返回的数据过长'):
                run('head -c 100000 /dev/zero', 4)

    def test_binary_adb_round_trip_preserves_bytes_with_one_shell_per_direction(self):
        path = shlex.quote(str(self.root / "quoted 'file name'"))
        content = (bytes(range(256)) + b'\x1eDECKLAB-TRANSFER-binary:none\r\n') * 16384
        received = bytearray()
        discovery = ('2-1', '7', {'boot_id': self.boot_id})
        with patch('decklab_core.transfer_shell.find_transport', return_value=discovery), self.link() as run:
            with run.open_stream('cat > ' + path, timeout=4) as pipe:
                for start in range(0, len(content), 300_000):
                    pipe.write(content[start:start + 300_000])
                pipe.finish()
            with run.open_stream("printf 'size=%s\\n' " + str(len(content)) + '; cat ' + path,
                                 timeout=4) as pipe:
                pipe.close_input()
                self.assertEqual(pipe.readline(60), b'size=' + str(len(content)).encode() + b'\n')
                while data := pipe.read(97_000):
                    received.extend(data)
                pipe.finish()
        self.assertEqual(received, content)
        self.assertEqual(len((self.root / 'commands').read_text().splitlines()), 2)

    def test_binary_stream_rejects_unread_output_and_remote_error(self):
        discovery = ('2-1', '7', {'boot_id': self.boot_id})
        with patch('decklab_core.transfer_shell.find_transport', return_value=discovery), self.link() as run:
            with run.open_stream("printf 'too much'") as pipe:
                self.assertEqual(pipe.read(3), b'too')
                with self.assertRaisesRegex(TransferError, '返回多余的数据'):
                    pipe.finish()
            with run.open_stream('exit 7') as pipe:
                with self.assertRaisesRegex(TransferError, '未确认本次操作'):
                    pipe.finish()
            (self.root / 'connected').write_text('REPLACEMENT')
            with run.open_stream("printf 'do not run' > " + str(self.root / 'wrong-target')) as pipe:
                with self.assertRaisesRegex(TaskError, '启动编号已变化'):
                    pipe.finish()
        self.assertFalse((self.root / 'wrong-target').exists())

    def test_binary_wait_can_be_cancelled_without_waiting_for_remote_stdout(self):
        cancelled = threading.Event()
        discovery = ('2-1', '7', {'boot_id': self.boot_id})

        def check():
            if cancelled.is_set():
                raise TaskCancelled('cancelled')

        with patch('decklab_core.transfer_shell.find_transport', return_value=discovery), self.link() as run:
            with run.open_stream('read line', 30, check=check) as pipe:
                started = time.monotonic()
                timer = threading.Timer(.1, cancelled.set)
                timer.start()
                try:
                    with self.assertRaises(TaskCancelled):
                        pipe.read(10)
                finally:
                    timer.cancel()
                    timer.join()
            self.assertLess(time.monotonic() - started, 3)

    @unittest.skipUnless(shutil.which('ssh') and shutil.which('sshpass'), 'uses OpenSSH and sshpass')
    def test_ssh_runs_two_scripts_on_one_verified_local_connection_without_adb(self):
        self.check_verified_ssh(False)

    def test_paramiko_streams_the_script_with_the_windows_adapter(self):
        self.check_verified_ssh(True)

    def check_verified_ssh(self, windows):
        key = paramiko.RSAKey.generate(2048)
        key_text = key.get_name() + ' ' + key.get_base64()
        self.device.probe_info = {}
        self.manager.store.get_ssh_credentials.return_value = {
            'ssh_user': 'test-user', 'ssh_password': 'fixture-password'}
        requests, authenticated = Queue(), []

        class Peer(paramiko.ServerInterface):
            def check_auth_password(self, username, password):
                authenticated.append(username)
                if (username, password) == ('test-user', 'fixture-password'):
                    return paramiko.AUTH_SUCCESSFUL
                return paramiko.AUTH_FAILED

            def check_channel_request(self, kind, chanid):
                return paramiko.OPEN_SUCCEEDED if kind == 'session' else paramiko.OPEN_FAILED_ADMINISTRATIVELY_PROHIBITED

            def check_channel_exec_request(self, channel, command):
                requests.put(command)
                return True

        listener = socket.socket()
        self.addCleanup(listener.close)
        listener.bind(('127.0.0.1', 0))
        listener.listen()
        listener.settimeout(8)
        commands = []

        def receive():
            try:
                connection, _ = listener.accept()
                with connection, paramiko.Transport(connection) as transport:
                    transport.add_server_key(key)
                    transport.start_server(server=Peer())
                    for _ in range(4):
                        channel = transport.accept(5)
                        if channel is None:
                            return
                        command = requests.get(timeout=5)
                        commands.append(command)
                        with channel, channel.makefile('rb') as incoming:
                            result = subprocess.run(['/bin/sh', '-c', command],
                                                    env=dict(os.environ, TEST_BOARD='FIXTURE'),
                                                    input=incoming.read(), capture_output=True, timeout=4)
                            channel.sendall(result.stdout)
                            if result.stderr:
                                channel.sendall_stderr(result.stderr)
                            channel.send_exit_status(result.returncode)
                    transport.join(5)
            except (OSError, EOFError, paramiko.SSHException, Empty):
                return

        peer = threading.Thread(target=receive, daemon=True)
        peer.start()
        self.addCleanup(peer.join, 8)
        identity = {'boot_id': self.boot_id, 'host_keys': key_text}
        with ExitStack() as stack:
            if windows:
                fake_os = SimpleNamespace(name='nt')
                stack.enter_context(patch('decklab_core.transfer_shell.os', fake_os))
                stack.enter_context(patch('decklab_core.adb_tasks.os', fake_os))
                stack.enter_context(patch('decklab_core.ssh_command.sys', SimpleNamespace(platform='win32')))
            stack.enter_context(patch('decklab_core.platform_tools.adb_executable', return_value=None))
            read_identity = stack.enter_context(
                patch('decklab_core.transfer_shell.serial_ssh_identity', return_value=identity))
            stack.enter_context(patch('decklab_core.ssh_command.ssh_address', return_value='127.0.0.1'))
            stack.enter_context(patch('decklab_core.ssh_command.SSH_PORT', listener.getsockname()[1]))
            run = stack.enter_context(self.link('ssh'))
            self.assertEqual(run("printf 'first fixture file\\n'", 4), 'first fixture file\n')
            self.assertEqual(run("printf 'second fixture file\\n'", 4), 'second fixture file\n')
            payload = bytes(range(256)) * 1024
            path = shlex.quote(str(self.root / 'ssh-raw.bin'))
            with run.open_stream('cat > ' + path, 4) as pipe:
                pipe.write(payload)
                pipe.finish()
            with run.open_stream('cat ' + path, 4) as pipe:
                pipe.close_input()
                received = bytearray()
                while data := pipe.read(100_000):
                    received.extend(data)
                pipe.finish()
            self.assertEqual(received, payload)
        read_identity.assert_called_once_with(self.device, 'web', '', 'original')
        self.assertEqual(authenticated, ['test-user'])
        self.assertEqual(len(commands), 4)
        self.assertTrue(all(b'fixture file' not in command for command in commands))

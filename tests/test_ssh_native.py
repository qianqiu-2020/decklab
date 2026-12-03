"""Exercise the ordinary shared SSH entry through the native gateway."""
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
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import paramiko

from decklab_core import adb_native, device as device_module, ssh_native
from decklab_core.session_base import SSHAuthenticationError
from decklab_core.storage import Store


class Server(paramiko.ServerInterface):
    def __init__(self, sock, reset_during_login, keyboard):
        self.sock, self.reset_during_login = sock, reset_during_login
        self.keyboard = keyboard
        self.logins = []
        self.shell = threading.Event()
        self.window = Queue()

    def get_allowed_auths(self, username):
        return 'keyboard-interactive' if self.keyboard else 'password'

    def check_auth_password(self, username, password):
        self.logins.append(username)
        if self.reset_during_login:
            self.sock.shutdown(socket.SHUT_RDWR)
        if (username, password) == ('fixture', 'fixture-password'):
            return paramiko.AUTH_SUCCESSFUL
        return paramiko.AUTH_FAILED

    def check_auth_interactive(self, username, submethods):
        self.logins.append(username)
        if self.keyboard and username == 'fixture':
            return paramiko.InteractiveQuery('', '', ('Password:', False))
        return paramiko.AUTH_FAILED

    def check_auth_interactive_response(self, responses):
        return paramiko.AUTH_SUCCESSFUL if responses == ['fixture-password'] else paramiko.AUTH_FAILED

    def check_channel_request(self, kind, chanid):
        return paramiko.OPEN_SUCCEEDED if kind == 'session' else paramiko.OPEN_FAILED_ADMINISTRATIVELY_PROHIBITED

    def check_channel_pty_request(self, channel, term, width, height, pixelwidth, pixelheight, modes):
        self.window.put((term, width, height))
        return True

    def check_channel_window_change_request(self, channel, width, height, pixelwidth, pixelheight):
        self.window.put((None, width, height))
        return True

    def check_channel_shell_request(self, channel):
        self.shell.set()
        return True


@unittest.skipUnless(shutil.which('go'), 'native fixture needs the Go toolchain')
class NativeSshTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.directory = tempfile.TemporaryDirectory()
        cls.addClassCleanup(cls.directory.cleanup)
        cls.binary = Path(cls.directory.name) / ('gateway.exe' if os.name == 'nt' else 'gateway')
        source = Path(__file__).resolve().parents[1] / 'native/mcp-gateway'
        subprocess.run(['go', 'build', '-trimpath', '-o', str(cls.binary), '.'], cwd=source, check=True)
        cls.key = paramiko.RSAKey.generate(2048)

    def setUp(self):
        self.context = ExitStack()
        self.addCleanup(self.context.close)
        self.station = adb_native.StationAdbWorker()
        self.addCleanup(self.station.close)
        for module, attr, value in ((adb_native, '_worker', self.station), (ssh_native, '_worker', self.station),
                                    (ssh_native, 'bundled_gateway', lambda: self.binary)):
            self.context.enter_context(patch.object(module, attr, value))
        self.context.enter_context(patch.object(device_module, 'check_password_login',
                                       side_effect=AssertionError('native SSH connection retried through legacy clients')))
        self.context.enter_context(patch('decklab_core.session_base.ssh_address', return_value='127.0.0.1'))
        self.root = Path(self.context.enter_context(tempfile.TemporaryDirectory()))
        self.context.enter_context(patch.object(device_module, 'LOG_ROOT', str(self.root)))

    def server(self, *, reset_during_login=False, keyboard=False):
        listener = socket.socket()
        listener.bind(('127.0.0.1', 0))
        listener.listen()
        listener.settimeout(4)
        self.context.enter_context(patch.object(ssh_native, 'SSH_PORT', listener.getsockname()[1]))
        peers, output, ended, faults = Queue(), Queue(), threading.Event(), Queue()

        def serve():
            try:
                connection, _ = listener.accept()
                peer = Server(connection, reset_during_login, keyboard)
                peers.put(peer)
                with connection, paramiko.Transport(connection) as server:
                    server.add_server_key(self.key)
                    server.start_server(server=peer)
                    channel = server.accept(4)
                    if channel and peer.shell.wait(3):
                        channel.settimeout(4)
                        channel.sendall(b'native SSH ready\r\n')
                        channel.sendall_stderr(b'native SSH stderr\r\n')
                        submitted = channel.recv(65536)
                        output.put(submitted)
                        channel.sendall(b'received ' + submitted + b'\n')
                        while channel.recv(65536):
                            pass
            except (EOFError, OSError, paramiko.SSHException) as error:
                if not reset_during_login:
                    faults.put(error)
            finally:
                ended.set()

        thread = threading.Thread(target=serve, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 5)
        self.addCleanup(listener.close)
        return peers, output, ended, faults

    def board(self):
        store = Store(str(self.root / 'registry.sqlite3'))
        self.addCleanup(store.close)
        info = {'serial': 'SYNTH-SSH', 'serial_source': 'device-tree', 'ips': ['eth0 192.0.2.1/24']}
        record = store.bind(info, 'usb-fixture', 'fixture-tty')
        device = device_module.Device('usb-fixture', 'fixture-tty', SimpleNamespace(store=store), record=record)
        store.bind(info, 'usb-fixture', 'fixture-tty', connection_id=device.connection_id)
        return device, store

    def test_saved_login_opens_one_shared_ssh_pty_and_archives_its_stream(self):
        peers, output, ended, faults = self.server()
        device, store = self.board()
        self.assertTrue(store.save_ssh_credentials(device.serial, 'fixture', 'fixture-password', device.connection_id, 0))
        session, error = device.ssh_connect()
        self.assertIsInstance(session, ssh_native.NativeSshSession, error)
        self.addCleanup(device.close_session, session.sid)
        self.assertTrue(session.ssh_credentials_saved)
        peer = peers.get(timeout=3)
        self.assertEqual(peer.logins, ['fixture'])
        self.assertEqual(peer.window.get(timeout=3), (b'xterm-256color', 120, 32))
        self.assertTrue(session.resize(100, 30))
        self.assertEqual(peer.window.get(timeout=3), (None, 100, 30))
        self.assertTrue(session.write('hello SSH'))
        self.assertEqual(output.get(timeout=3), b'hello SSH')
        deadline = time.monotonic() + 4
        while not {'native SSH ready', 'native SSH stderr', 'received hello SSH'} <= set(
                session.read(0)[1].decode('utf-8').splitlines()):
            self.assertLess(time.monotonic(), deadline, session.snapshot())
            time.sleep(.02)
        device.close_session(session.sid)
        self.assertTrue(ended.wait(3))
        self.assertTrue(faults.empty())
        log = Path(session.logpath).read_text(encoding='utf-8')
        self.assertIn('received hello SSH', log)
        self.assertIn('native SSH stderr', log)
        self.assertNotIn('fixture-password', log)
        self.assertFalse(session.snapshot()['alive'])
        self.assertEqual(session.transport_error, '')
        self.assertEqual(store.get_ssh_credentials(device.serial)['revision'], 1)

    def test_password_denial_preserves_public_authentication_error(self):
        peers, _, ended, _ = self.server()
        device, _ = self.board()
        rejected = 'rejected-fixture-secret'
        with self.assertRaises(SSHAuthenticationError) as denial:
            device.ssh_connect(ssh_user='fixture', ssh_password=rejected)
        self.assertNotIn(rejected, str(denial.exception))
        self.assertNotIn(rejected, str(device.snapshot()))
        self.assertEqual(list(self.root.rglob('ssh-*.log')), [])
        peer = peers.get(timeout=3)
        self.assertEqual(peer.logins, ['fixture'])
        self.assertFalse(peer.shell.is_set())
        self.assertTrue(ended.wait(3))
        self.assertEqual(device.ssh_pending, 0)

    def test_single_hidden_keyboard_password_prompt_remains_supported(self):
        peers, _, ended, _ = self.server(keyboard=True)
        device, _ = self.board()
        session, error = device.ssh_connect(ssh_user='fixture', ssh_password='fixture-password')
        self.assertIsInstance(session, ssh_native.NativeSshSession, error)
        self.addCleanup(device.close_session, session.sid)
        peer = peers.get(timeout=3)
        self.assertEqual(peer.logins, ['fixture'])
        self.assertTrue(peer.shell.wait(3))
        self.assertTrue(session.ssh_credentials_saved)
        device.close_session(session.sid)
        self.assertTrue(ended.wait(3))

    def test_dropped_authentication_does_not_retry_other_credentials(self):
        peers, _, ended, _ = self.server(reset_during_login=True)
        device = device_module.Device('usb-fixture', 'fixture-tty')
        device.probe_info = {'ips': ['eth0 192.0.2.1/24']}
        session, error = device.ssh_connect()
        self.assertIsNone(session)
        self.assertIn('认证协商失败', error)
        self.assertEqual(peers.get(timeout=3).logins, ['root'])
        self.assertTrue(ended.wait(3))

    def test_identity_change_after_authentication_never_starts_shell(self):
        peers, _, ended, _ = self.server()
        device, store = self.board()
        self.assertTrue(store.save_ssh_credentials(device.serial, 'fixture', 'fixture-password', device.connection_id, 0))

        def moved(stage, *_):
            if stage == 'opening-ssh-terminal':
                device.connection_id = 'another-attachment'

        session, error = device.ssh_connect(on_stage=moved)
        self.assertIsNone(session)
        self.assertIn('重新枚举', error)
        self.assertTrue(ended.wait(3))
        peer = peers.get(timeout=3)
        self.assertEqual(peer.logins, ['fixture'])
        self.assertTrue(peer.window.empty())
        self.assertFalse(peer.shell.is_set())

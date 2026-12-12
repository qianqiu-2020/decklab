"""Windows transport contracts exercised with fake COM/SSH devices on any host."""
import socket
import tempfile
import threading
import types
import unittest
from unittest import mock
from urllib.request import urlopen
import json

import serial

from decklab_core import device as device_module
from decklab_core import adb_native, control_server, handoff, web
from decklab_core import windows_manager
from decklab_core.httpd import BoundedThreadingTCPServer
from decklab_core.profiles import SerialSettings
from decklab_core.sessions_windows import SshSession, check_password_login
from decklab_core.storage import Store
from decklab_core.agent_grants import AgentGrantStore


def port(device='COM7', location='1-4.2', serial_number='adapter-1'):
    return types.SimpleNamespace(device=device, location=location, interface='UART',
                                 vid=0x10c4, pid=0xea60, serial_number=serial_number,
                                 hwid='USB VID:PID=10C4:EA60')


class WindowsPortableTests(unittest.TestCase):
    def test_agent_grant_persists_and_revokes_on_windows_data_path(self):
        with tempfile.TemporaryDirectory() as root:
            path = root + '/agent-grants.sqlite3'
            first = AgentGrantStore(path)
            token, grant = first.issue('device', 'SN1')
            first.close()
            second = AgentGrantStore(path)
            self.assertEqual(second.lookup(token)['serial'], 'SN1')
            second.revoke(grant['id'])
            self.assertIsNone(second.lookup(token))
            second.close()

    def test_clean_windows_handoff_allows_clock_rounding(self):
        with tempfile.TemporaryDirectory() as root:
            path = root + '/handoff.json'
            connections = [{'by_path': 'usb-1', 'dev': 'COM7', 'serial': 'SN1',
                            'identity': [1, 2, 3]}]
            with mock.patch.object(handoff, '_boot_id', side_effect=['windows:100', 'windows:104', 'windows:200']), \
                    mock.patch.object(handoff.sys, 'platform', 'win32'):
                handoff.write(path, connections)
                saved = handoff.consume(path)
                self.assertTrue(saved.fresh)
                other_boot = handoff.consume(path)
                self.assertFalse(other_boot.fresh)
            for handover, expected in ((saved, {'serial': 'SN1'}), (other_boot, None)):
                manager = windows_manager.WindowsManager(handoff=handover)
                manager.board_registry = mock.Mock()
                manager.board_registry.get.return_value = {'serial': 'SN1'}
                try:
                    selected, _ = manager._attachment_archive(None, 'usb-1', None, 'COM9', (1, 2, 3), False)
                    self.assertEqual(selected, expected)
                finally:
                    manager.close()

    def test_loopback_collector_serves_shared_control_api(self):
        with tempfile.TemporaryDirectory() as root, \
                mock.patch.object(windows_manager.list_ports, 'comports', return_value=[]):
            store = Store(root + '/registry.sqlite3')
            original = web.MGR
            web.MGR = windows_manager.WindowsManager(store)
            try:
                with BoundedThreadingTCPServer(('127.0.0.1', 0), web.Handler) as collector, \
                        BoundedThreadingTCPServer(('127.0.0.1', 0), control_server.ControlHandler) as control:
                    with mock.patch.object(control_server.ControlHandler, 'collector_socket',
                                           collector.server_address), \
                            mock.patch.object(control_server.ControlHandler, 'auth_token', ''):
                        workers = [threading.Thread(target=server.serve_forever, daemon=True)
                                   for server in (collector, control)]
                        for worker in workers:
                            worker.start()
                        try:
                            url = 'http://127.0.0.1:%d' % control.server_address[1]
                            with urlopen(url + '/healthz') as response:
                                self.assertTrue(json.load(response)['ok'])
                            with urlopen(url + '/api/devices') as response:
                                self.assertEqual(json.load(response)['devices'], [])
                        finally:
                            for server in (collector, control):
                                server.shutdown()
                            for worker in workers:
                                worker.join(timeout=3)
            finally:
                web.MGR = original
                store.close()

    def test_usb_location_survives_com_renumbering(self):
        first, second = port(), port(device='COM12')
        self.assertEqual(windows_manager.port_key(first), windows_manager.port_key(second))
        self.assertEqual(windows_manager.port_identity(first), windows_manager.port_identity(second))
        with mock.patch.object(windows_manager.list_ports, 'comports', return_value=[first]):
            manager = windows_manager.WindowsManager()
            found = manager._discover()
            self.assertEqual(found['usb-1-4.2-UART'][0], 'COM7')
            device = device_module.Device('usb-1-4.2-UART', 'COM7', manager)
            device.identity = found[device.by_path][1]
            self.assertTrue(manager._matches(device))
        with mock.patch.object(windows_manager.list_ports, 'comports', return_value=[second]):
            self.assertFalse(manager._matches(device))

    def test_windows_native_default_and_legacy_discovery_during_worker_failure(self):
        from types import SimpleNamespace

        from decklab_core import uart_native

        original = port()
        device_key = windows_manager.port_key(original)
        identity = windows_manager.port_identity(original)
        device = SimpleNamespace(by_path=device_key, dev=original.device, identity=identity)
        collector = windows_manager.WindowsManager()
        self.addCleanup(collector.close)
        response = {'version': 1, 'matches': False, 'windows_enumeration': True,
                    'ports': [{'device': original.device, 'key': device_key, 'identity': list(identity)}]}
        with (mock.patch.object(uart_native.sys, 'platform', 'win32'),
              mock.patch.object(uart_native, 'station_gateway', return_value='fixture') as binary,
              mock.patch.object(uart_native._worker, 'request', return_value=response) as request,
              mock.patch.object(windows_manager.list_ports, 'comports') as legacy):
            self.assertEqual(collector._discover(), {device_key: (original.device, identity)})
            self.assertTrue(collector._matches(device))
            legacy.assert_not_called()
            request.assert_called_with(binary.return_value, {'mode': 'windows-enumerate'})
            request.return_value = dict(response, ports=[])
            self.assertEqual(collector._discover(), {})
            self.assertFalse(collector._matches(device))
            legacy.assert_not_called()
            request.return_value = dict(response, error='UART discovery unavailable', ports=[])
            with self.assertRaises(uart_native.UartDiscoveryError):
                collector._discover()
            # Fallback only verifies against fresh device identities.
            legacy.return_value = [port(serial_number='replacement')]
            self.assertFalse(collector._matches(device))
            legacy.return_value = [original]
            self.assertTrue(collector._matches(device))
            request.side_effect = [
                {'version': 1, 'matches': False, 'error': 'UART discovery unavailable', 'ports': []},
                dict(response, windows_enumeration=False),
            ]
            self.assertEqual(collector._discover(), {device_key: (original.device, identity)})
            self.assertEqual(request.call_args.args[1]['mode'], 'windows-snapshot')

    def test_com_fallback_and_unique_adapter_identity(self):
        first = port(location='', serial_number='same')
        second = port(location='', serial_number='different')
        self.assertEqual(windows_manager.port_key(first), 'COM7')
        self.assertNotEqual(windows_manager.port_identity(first), windows_manager.port_identity(second))

    def test_ambiguous_multiport_adapter_uses_com_anchors(self):
        first, second = port('COM7'), port('COM12')
        with mock.patch.object(windows_manager.list_ports, 'comports', return_value=[first, second]):
            manager = windows_manager.WindowsManager()
            self.assertEqual(set(manager._discover()), {'COM7', 'COM12'})

    def test_com_capture_and_write_share_one_handle(self):
        with tempfile.TemporaryDirectory() as root:
            manager = windows_manager.WindowsManager()
            device = device_module.Device('usb-1-4.2-UART', 'COM7', manager)
            device.identity, device.present = (1, 2, 3), True
            handle = mock.Mock()
            handle.in_waiting = 5
            def read(_):
                device.stop.set()
                return b'hello'
            handle.read.side_effect = read
            handle.write.side_effect = lambda data: len(data)
            with mock.patch.object(device_module, 'LOG_ROOT', root), \
                    mock.patch.object(manager, '_matches', return_value=True), \
                    mock.patch.object(windows_manager.serial, 'Serial', return_value=handle):
                manager._capture(device)
            self.assertIn(b'hello', device.buf)
            self.assertIsNone(device.fd)
            handle.close.assert_called_once()

    def test_windows_collector_uses_native_com_and_drains_before_releasing(self):
        with tempfile.TemporaryDirectory() as root:
            manager = windows_manager.WindowsManager()
            device = device_module.Device('usb-1-4.2-UART', 'COM7', manager)
            device.identity, device.present = (1, 2, 3), True
            handle = mock.Mock(spec=adb_native.NativeComCapture)

            def receive():
                device.stop.set()
                return b'native data\r\n', True

            handle.receive.side_effect = receive
            handle.close.return_value = (True, [b'queued at release\r\n'])
            with mock.patch.object(device_module, 'LOG_ROOT', root), \
                    mock.patch.object(manager, '_matches', return_value=True), \
                    mock.patch.object(windows_manager.uart_native, 'open_com', return_value=handle) as open_com, \
                    mock.patch.object(windows_manager.serial, 'Serial') as fallback:
                manager._capture(device)
            self.assertIn(b'native data\r\nqueued at release', device.buf)
            self.assertIsNone(device.fd)
            open_com.assert_called_once()
            handle.close.assert_called_once()
            fallback.assert_not_called()

    def test_unconfirmed_native_com_open_does_not_retry_through_pyserial(self):
        with tempfile.TemporaryDirectory() as root:
            manager = windows_manager.WindowsManager()
            device = device_module.Device('usb-1-4.2-UART', 'COM7', manager)
            device.identity, device.present = (1, 2, 3), True
            with mock.patch.object(device_module, 'LOG_ROOT', root), \
                    mock.patch.object(manager, '_matches', return_value=True), \
                    mock.patch.object(windows_manager.uart_native, 'open_com', side_effect=ConnectionError('reply lost')), \
                    mock.patch.object(windows_manager.serial, 'Serial') as fallback:
                manager._capture(device)
            self.assertFalse(device.present)
            fallback.assert_not_called()

    def test_esphome_configures_com_with_passive_modem_lines(self):
        manager = windows_manager.WindowsManager()
        device = device_module.Device('fixture-usb', 'COM7', manager)
        device.identity, device.present = (1, 2, 3), True
        controller = port()
        controller.vid, controller.pid = 0x303a, 0x1001
        handle = mock.Mock()
        handle.in_waiting = 0

        def read(_):
            device.stop.set()
            return b''

        handle.read.side_effect = read
        with mock.patch.object(manager, '_matches', return_value=True), \
                mock.patch.object(windows_manager.list_ports, 'comports', return_value=[controller]), \
                mock.patch.object(windows_manager.uart_native, 'open_com', return_value=None) as native, \
                mock.patch.object(windows_manager.serial, 'Serial', return_value=handle) as fallback:
            manager._capture(device)
        self.assertTrue(native.call_args.kwargs['passive_modem'])
        self.assertFalse(fallback.call_args.args, 'the fallback must be constructed without opening a COM port')
        self.assertFalse(handle.dtr)
        self.assertFalse(handle.rts)
        self.assertEqual(handle.port, 'COM7')
        handle.open.assert_called_once()
        handle.close.assert_called_once()

    def test_native_com_handshake_checks_identity_before_the_configuration_signal(self):
        transport = mock.Mock()
        with mock.patch.object(adb_native._worker, 'supports_com', return_value=True), \
                mock.patch.object(adb_native.NativeAdbTerminal, '_request', return_value=(transport, 6, b'')):
            with self.assertRaisesRegex(ConnectionError, '重新枚举'):
                adb_native.NativeComCapture.open('worker', port='COM7', settings=SerialSettings(), verify=lambda: False)
        transport._sock.sendall.assert_not_called()
        transport.close.assert_called_once()

        transport = mock.Mock()
        transport._read_frame.return_value = (12, b'')  # worker closed its unsupported COM handle
        with mock.patch.object(adb_native._worker, 'supports_com', return_value=True), \
                mock.patch.object(adb_native.NativeAdbTerminal, '_request', return_value=(transport, 6, b'')):
            self.assertIsNone(adb_native.NativeComCapture.open('worker', port='COM7', settings=SerialSettings(),
                                                             verify=lambda: True))
        transport._sock.sendall.assert_called_once()
        transport.close.assert_called_once()

    def test_native_writer_reports_lost_acknowledgement_without_repeating_bytes(self):
        reader, writer = mock.Mock(), mock.Mock()
        writer._read_frame.side_effect = ConnectionError('writer acknowledgement lost')
        capture = adb_native.NativeComCapture(reader, 'worker', 'a' * 64)
        with mock.patch.object(adb_native.NativeAdbTerminal, '_request', return_value=(writer, 6, b'')) as request:
            with self.assertRaisesRegex(OSError, '可能已发送部分内容'):
                capture.write(b'hello')
        request.assert_called_once_with('worker', 'write-com', timeout=5, com_session='a' * 64)
        writer._sock.sendall.assert_called_once_with(b'\x00\x05\x00\x00\x00hello')
        writer.close.assert_called_once()
        reader._sock.sendall.assert_not_called()

    def test_console_close_cancels_pending_read_and_releases_com_handle(self):
        """Closing the window must free the COM port like a normal close (CancelIoEx + CloseHandle)."""
        with tempfile.TemporaryDirectory() as root, \
                mock.patch.object(device_module, 'LOG_ROOT', root), \
                mock.patch.object(windows_manager.list_ports, 'comports', return_value=[]):
            manager = windows_manager.WindowsManager()
            record = {'serial': 'SN1', 'label': 'board-one', 'info': {},
                      'first_seen': 0, 'last_seen': 0, 'last_path': 'usb-1-4.2-UART', 'last_dev': 'COM7'}
            device = device_module.Device('usb-1-4.2-UART', 'COM7', manager, record)
            device.identity, device.present = (1, 2, 3), True
            manager.devices[device.by_path] = device
            pending, cancelled = threading.Event(), threading.Event()
            handle = mock.Mock(in_waiting=0, is_open=True)
            def read(_):
                pending.set()
                cancelled.wait(5)  # an overlapped ReadFile blocked until CancelIoEx
                return b''
            handle.read.side_effect = read
            handle.cancel_read.side_effect = cancelled.set
            with mock.patch.object(manager, '_matches', return_value=True), \
                    mock.patch.object(windows_manager.serial, 'Serial', return_value=handle):
                device.thread = threading.Thread(target=manager._capture, args=(device,), daemon=True)
                device.thread.start()
                self.assertTrue(pending.wait(2))
                self.assertEqual(manager.release_ports(2), 1)
            device.thread.join(2)
            self.assertFalse(device.thread.is_alive())
            handle.cancel_read.assert_called()
            handle.close.assert_called_once()
            self.assertIsNone(device.fd)
            self.assertTrue(manager.stopping.is_set())
            self.assertFalse(device.present)
            manager.release_ports(0)
            retained, = manager.close()
            self.assertEqual({key: retained[key] for key in ('by_path', 'dev', 'serial', 'identity')},
                             {'by_path': 'usb-1-4.2-UART', 'dev': 'COM7', 'serial': 'SN1', 'identity': [1, 2, 3]})
            self.assertEqual(manager.close(), [retained])

    def test_console_close_refuses_superseded_handoff(self):
        for changed in ('connection_id', 'identity', 'serial', 'device'):
            with self.subTest(changed=changed), tempfile.TemporaryDirectory() as root, \
                    mock.patch.object(device_module, 'LOG_ROOT', root):
                manager = windows_manager.WindowsManager()
                record = {'serial': 'SN1', 'label': 'board-one', 'info': {}, 'first_seen': 0,
                          'last_seen': 0, 'last_path': 'usb-1-4.2-UART', 'last_dev': 'COM7'}
                device = device_module.Device('usb-1-4.2-UART', 'COM7', manager, record)
                device.identity, device.present = (1, 2, 3), True
                manager.devices[device.by_path] = device
                manager.release_ports(0)
                if changed == 'device':
                    manager.devices[device.by_path] = device_module.Device(device.by_path, 'COM7', manager, record)
                elif changed == 'serial':
                    device.detach_identity()
                else:
                    setattr(device, changed, 'new-connection' if changed == 'connection_id' else (3, 2, 1))
                self.assertEqual(manager.close(), [])

    def test_stuck_reader_is_closed_directly_after_the_budget(self):
        manager = windows_manager.WindowsManager()
        device = device_module.Device('usb-1-4.2-UART', 'COM7', manager)
        device.present, device.fd = True, mock.Mock()
        device.thread = mock.Mock()
        handle = device.fd
        manager.devices[device.by_path] = device
        with mock.patch.object(device, 'close_log'):
            manager.release_ports(0)
        handle.cancel_read.assert_called_once()
        handle.close.assert_called_once()

    def test_native_com_releases_without_stealing_the_collectors_partial_frame(self):
        with tempfile.TemporaryDirectory() as root:
            manager = windows_manager.WindowsManager()
            device = device_module.Device('usb-1-4.2-UART', 'COM7', manager)
            device.identity, device.present = (1, 2, 3), True
            manager.devices[device.by_path] = device
            reading = threading.Event()
            collector, worker = socket.socketpair()
            with collector, worker:
                collector.settimeout(2)
                worker.settimeout(2)
                transport = adb_native.NativeAdbTerminal(collector)
                handle = adb_native.NativeComCapture(transport, 'worker', 'a' * 64)
                original_read = transport._read_frame

                def read_frame(**kwargs):
                    reading.set()
                    return original_read(**kwargs)

                transport._read_frame = read_frame
                header = adb_native._HEADER
                worker.sendall(header.pack(1, 7) + b'fir')
                with mock.patch.object(device_module, 'LOG_ROOT', root), \
                        mock.patch.object(manager, '_matches', return_value=True), \
                        mock.patch.object(windows_manager.uart_native, 'open_com', return_value=handle):
                    device.thread = threading.Thread(target=manager._capture, args=(device,), daemon=True)
                    device.thread.start()
                    self.assertTrue(reading.wait(2))
                    self.assertEqual(manager.release_ports(0), 0)
                    self.assertIs(device.fd, handle)
                    self.assertEqual(worker.recv(1), b'')
                    worker.sendall(b'st\r\n' + header.pack(1, 8) + b'second\r\n' + header.pack(3, 0))
                    device.thread.join(3)
                self.assertFalse(device.thread.is_alive())
                self.assertIsNone(device.fd)
                self.assertIn(b'first\r\nsecond\r\n', device.buf)
        self.assertIsNone(device.fd)

    def test_console_events_release_ports_but_ctrl_c_keeps_python_shutdown(self):
        from decklab_core import console_close_windows as close
        calls = []
        for event in (close.CTRL_CLOSE_EVENT, close.CTRL_BREAK_EVENT, close.CTRL_LOGOFF_EVENT, close.CTRL_SHUTDOWN_EVENT):
            self.assertTrue(close.release_on(event, lambda budget: calls.append(budget)))
        self.assertFalse(close.release_on(close.CTRL_C_EVENT, lambda budget: calls.append('ctrl-c')))
        self.assertEqual(calls, [close.RELEASE_BUDGET] * 4)
        stopped = threading.Event()
        self.assertTrue(close.release_on(close.CTRL_CLOSE_EVENT, lambda budget: None, stopped.set))
        self.assertTrue(stopped.wait(1))
        kernel = mock.Mock()
        kernel.SetConsoleCtrlHandler.return_value = 1
        self.assertTrue(close.install(lambda budget: None, kernel32=kernel))
        callback, add = kernel.SetConsoleCtrlHandler.call_args[0]
        self.assertEqual(add, 1)
        self.assertEqual(callback(close.CTRL_C_EVENT), 0)

    def test_quiet_com_port_removed_is_closed_for_rediscovery(self):
        manager = windows_manager.WindowsManager()
        device = device_module.Device('usb-1-4.2-UART', 'COM7', manager)
        device.identity, device.present = (1, 2, 3), True
        handle = mock.Mock(in_waiting=0, is_open=True)
        handle.read.return_value = b''
        with mock.patch.object(manager, '_matches', side_effect=[True, True, False]), \
                mock.patch.object(windows_manager.serial, 'Serial', return_value=handle), \
                mock.patch.object(device, '_say'):
            manager._capture(device)
        self.assertIsNone(device.fd)
        self.assertFalse(device.present)
        handle.close.assert_called_once()

    def test_com_write_rejects_short_write(self):
        device = device_module.Device('usb-1', 'COM7')
        device.present = True
        device.fd = mock.Mock()
        device.fd.write.return_value = 1
        with mock.patch.object(device_module.sys, 'platform', 'win32'), \
                mock.patch.object(device_module, 'SerialException', serial.SerialException, create=True):
            self.assertFalse(device._write('hello')[0])

    def test_ssh_auth_failure_is_reported_as_denied(self):
        with mock.patch('decklab_core.sessions_windows._connect',
                        side_effect=__import__('paramiko').AuthenticationException()):
            self.assertEqual(check_password_login('127.0.0.1', 'root', 'wrong'),
                             (False, True, 'SSH 认证失败'))

    def test_windows_password_fallback_uses_successful_credential_without_serial_setup(self):
        client = mock.Mock()
        with tempfile.TemporaryDirectory() as root, \
                mock.patch.object(device_module.Device, 'preload'), \
                mock.patch.object(device_module.Device, 'stable_dir', return_value=root), \
                mock.patch.object(device_module, 'check_password_login', side_effect=check_password_login), \
                mock.patch('decklab_core.sessions_windows._connect',
                           side_effect=[__import__('paramiko').AuthenticationException(), client]) as connect, \
                mock.patch.object(device_module, 'SshSession') as opening:
            device = device_module.Device('usb-1', 'COM7')
            device.probe_info = {'ips': ['eth0 192.0.2.1/24']}
            with mock.patch.object(device, 'configure_root_ssh') as provision, \
                    mock.patch.object(device, '_write') as write:
                opening.return_value.ensure.return_value = True
                session, error = device.ssh_connect()
            self.assertEqual(error, '')
            self.assertIs(session, opening.return_value)
            self.assertEqual(connect.call_args_list,
                             [mock.call('192.0.2.1', 'root', 'bianbu'),
                              mock.call('192.0.2.1', 'root', 'debian')])
            self.assertEqual(opening.call_args.kwargs, {'user': 'root', 'password': 'debian'})
            client.close.assert_called_once_with()
            provision.assert_not_called()
            write.assert_not_called()

    def test_windows_network_failure_never_tries_default_passwords(self):
        with mock.patch.object(device_module.Device, 'preload'), \
                mock.patch.object(device_module, 'check_password_login', side_effect=check_password_login), \
                mock.patch('decklab_core.sessions_windows._connect', side_effect=OSError('refused')) as connect:
            device = device_module.Device('usb-1', 'COM7')
            device.probe_info = {'ips': ['eth0 192.0.2.1/24']}
            session, error = device.ssh_connect()
        self.assertIsNone(session)
        self.assertIn('refused', error)
        connect.assert_called_once_with('192.0.2.1', 'root', 'bianbu')

    def test_windows_saved_login_survives_host_restart_and_com_renumbering(self):
        def fake_session(sid, ip, *args, **kwargs):
            return types.SimpleNamespace(sid=sid, ip=ip, terminal=None,
                                         ensure=mock.Mock(return_value=True), close=mock.Mock())
        info = {'serial': 'WINDOWS-SN1', 'serial_source': 'device-tree',
                'ips': ['eth0 192.0.2.1/24']}
        with tempfile.TemporaryDirectory() as root, \
                mock.patch.object(device_module.Device, 'preload'), \
                mock.patch.object(device_module.Device, 'stable_dir', return_value=root), \
                mock.patch.object(device_module, 'check_password_login', side_effect=check_password_login), \
                mock.patch('decklab_core.sessions_windows._connect', side_effect=lambda *args: mock.Mock()) as connect, \
                mock.patch.object(device_module, 'SshSession', side_effect=fake_session):
            path = root + '/registry.sqlite3'
            store = Store(path)
            try:
                record = store.bind(info, 'usb-1', 'COM7')
                device = device_module.Device('usb-1', 'COM7', types.SimpleNamespace(store=store), record=record)
                store.bind(info, 'usb-1', 'COM7', connection_id=device.connection_id)
                first, error = device.ssh_connect(ssh_user='ubuntu', ssh_password='windows-private-password')
                self.assertEqual(error, '')
                self.assertTrue(first.ssh_credentials_saved)
            finally:
                store.close()
            connect.reset_mock()
            store = Store(path)
            try:
                info['ips'] = ['eth0 192.0.2.99/24']
                record = store.bind(info, 'usb-3', 'COM12')
                device = device_module.Device('usb-3', 'COM12', types.SimpleNamespace(store=store), record=record)
                store.bind(info, 'usb-3', 'COM12', connection_id=device.connection_id)
                with mock.patch.object(device, 'configure_root_ssh') as provision, \
                        mock.patch.object(device, '_write') as write:
                    second, error = device.ssh_connect()
                self.assertEqual(error, '')
                self.assertTrue(second.ssh_credentials_saved)
                connect.assert_called_once_with('192.0.2.99', 'ubuntu', 'windows-private-password')
                self.assertEqual(store.get_ssh_credentials('WINDOWS-SN1')['revision'], 1)
                self.assertEqual(device.snapshot()['ssh_settings'], {'saved': True, 'user': 'ubuntu'})
                self.assertNotIn('windows-private-password', json.dumps(device.snapshot()))
                provision.assert_not_called()
                write.assert_not_called()
            finally:
                store.close()

    def test_ssh_session_byte_stream_and_log(self):
        with tempfile.TemporaryDirectory() as root:
            session = SshSession('ssh123', '127.0.0.1', 'board', root)
            session.fd = mock.Mock()
            session._append(b'root@board:~# echo ok\r\nok\r\n')
            off, data, alive = session.read(0)
            self.assertTrue(alive)
            self.assertIn(b'echo ok', data)
            self.assertEqual(off, len(data))
            self.assertTrue(session.write('ls\r'))
            session.fd.sendall.assert_called_once_with(b'ls\r')
            self.assertTrue(session.resize(100, 30))
            session.fd.resize_pty.assert_called_once_with(width=100, height=30)
            session.close()


if __name__ == '__main__':
    unittest.main()

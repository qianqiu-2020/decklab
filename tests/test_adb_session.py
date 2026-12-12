"""Exercise the USB terminal through a local smart-socket peer."""
import re
import socket
import struct
import tempfile
import threading
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock, patch

from decklab_core.adb_session import (ADBD_DIAGNOSTIC, AdbRecoveryNotIssued, AdbSession, connect, open_terminal,
                                     packet, read_exact, recover_transport, usb_endpoints)
from decklab_core.board_cases import AdbTransportUnavailable


class AdbDiagnosisTests(unittest.TestCase):
    def test_recovery_refusal_is_explicit_and_does_not_wait_for_usb(self):
        device = SimpleNamespace(console=Mock())
        device.console.run_idle_command.return_value = True, 'recovery=not-issued\n'
        boot = '12345678-1234-1234-1234-1234567890ab'
        resolve = Mock()
        with self.assertRaises(AdbRecoveryNotIssued):
            recover_transport(device, 'connection', 'fixture', boot, resolve, Mock(), Mock())
        resolve.assert_not_called()
        with patch('decklab_core.adb_session.connect', side_effect=AdbRecoveryNotIssued('fixture refusal')):
            result = open_terminal(None, device, {}, 'web', recovery_boot=boot)
        self.assertEqual(result.status, 409)
        self.assertEqual(result.payload['code'], 'adb-recovery-not-issued')

    def test_recovery_sends_one_restart_then_waits_for_the_original_boot(self):
        device = SimpleNamespace(console=Mock())
        device.console.run_idle_command.return_value = True, 'recovery=acknowledged\n'
        boot = '12345678-1234-1234-1234-1234567890ab'
        candidate = ('2-1', '7', {'boot_id': boot})
        resolve = Mock(side_effect=[AdbTransportUnavailable('offline'), candidate])
        stage = Mock()
        with patch('decklab_core.adb_session.time.sleep'):
            self.assertEqual(recover_transport(device, 'connection', 'fixture', boot, resolve, Mock(), stage), candidate)
        device.console.run_idle_command.assert_called_once()
        command = device.console.run_idle_command.call_args.args[0]
        self.assertIn(boot, command)
        self.assertEqual(command.count('restart adbd.service'), 1)
        self.assertEqual(resolve.call_count, 2)
        stage.assert_any_call('adbd-restart-acknowledged')

    def test_web_connect_reports_board_evidence_after_usb_lookup_fails(self):
        registry = SimpleNamespace(lock=threading.Lock(), sessions={}, pending=0)
        device = SimpleNamespace(serial='fixture', connection_id='connection', stop=threading.Event(),
                                 _sessions=registry, present=True, board=SimpleNamespace(),
                                 transactions=Mock(), console=Mock(), reap_sessions=Mock())
        device.board.connection = device
        manager = SimpleNamespace(store=SimpleNamespace(has_conflict=lambda serial: False),
                                  hardware=SimpleNamespace(board_tests={}))
        device.console.run_idle_command.return_value = True, 'adbd=running\ngadget=configured\nusb_event=closed\n'
        payload = {'serial': device.serial, 'connection_id': device.connection_id}
        stage = Mock()
        with patch('decklab_core.platform_tools.adb_executable', return_value='/test/adb'), \
                patch('decklab_core.adb_session.find_transport',
                      side_effect=AdbTransportUnavailable('当前板卡没有在线连接')):
            with self.assertRaisesRegex(ConnectionError, '没有在线连接。串口确认 adbd 正在运行.*连接已关闭'):
                connect(manager, device, payload, 'web', on_stage=stage)
            device.console.run_idle_command.assert_called_once_with(
                ADBD_DIAGNOSTIC, expected_connection=device.connection_id)
            self.assertEqual([call.args[0] for call in stage.call_args_list],
                             ['checking-adbd-over-serial', 'adbd-running', 'adb-gadget-configured',
                              'adb-usb-transport-closed'])
            device.console.reset_mock()
            with self.assertRaisesRegex(AdbTransportUnavailable, '当前板卡没有在线连接'):
                connect(manager, device, payload, 'agent', on_stage=stage)
            device.console.run_idle_command.assert_not_called()
            with self.assertRaisesRegex(AdbTransportUnavailable, '当前板卡没有在线连接'):
                connect(manager, device, payload, 'web', on_stage=stage, share_creator='1234567890abcdef')
            device.console.run_idle_command.assert_not_called()
        self.assertEqual(registry.pending, 0)

    def test_uncertain_identity_never_triggers_serial_diagnosis_or_restart(self):
        registry = SimpleNamespace(lock=threading.Lock(), sessions={}, pending=0)
        device = SimpleNamespace(serial='fixture', connection_id='original', stop=threading.Event(),
                                 _sessions=registry, present=True, board=SimpleNamespace(), transactions=Mock(),
                                 console=Mock(), reap_sessions=Mock())
        device.board.connection = device
        device.console.run_idle_command.return_value = True, 'recovery=not-issued\n'
        manager = SimpleNamespace(store=SimpleNamespace(has_conflict=lambda serial: False),
                                  hardware=SimpleNamespace(board_tests={'fixture': {'usb_port': '2-1'}}),
                                  adb_usb_paths={'fixture': '2-2'})
        payload = {'serial': device.serial, 'connection_id': device.connection_id}
        boot = '12345678-1234-1234-1234-1234567890ab'
        target = {'serial': device.serial, 'boot_id': boot}
        peer = dict(target, serial='peer')
        listing = '\n'.join(f'clone device usb:2-{i} transport_id:{i}' for i in (1, 2, 3))
        with patch('decklab_core.platform_tools.adb_executable', return_value='adb'), \
                patch('decklab_core.board_cases.adb_listing', return_value=listing), \
                patch('decklab_core.usb_topology.usb_device', return_value={'generation': 1}):
            for recovery in (None, boot):
                for replies in ([target, peer, {}], [{}, peer, target]):
                    with patch('decklab_core.board_cases.transport_identity', side_effect=replies):
                        with self.assertRaisesRegex(ConnectionError, '板号和启动编号'):
                            connect(manager, device, payload, 'web', recovery_boot=recovery)
                    device.console.run_idle_command.assert_not_called()
        self.assertEqual(registry.pending, 0)

    def test_agent_uses_last_verified_path_and_rejects_a_late_result(self):
        registry = SimpleNamespace(lock=threading.Lock(), sessions={}, pending=0)
        device = SimpleNamespace(serial='fixture', connection_id='first', stop=threading.Event(),
                                 _sessions=registry, present=True, board=SimpleNamespace(),
                                 transactions=Mock(), reap_sessions=Mock())
        device.board.connection = device
        manager = SimpleNamespace(store=SimpleNamespace(has_conflict=lambda serial: False),
                                  hardware=SimpleNamespace(board_tests={'fixture': {'usb_port': '2-1'}}),
                                  adb_usb_paths={'fixture': '2-9'})
        stage = Mock()

        def identify(*args):
            device.connection_id = 'second'
            return {'serial': 'fixture', 'boot_id': '12345678-1234-1234-1234-1234567890ab'}

        with patch('decklab_core.platform_tools.adb_executable', return_value='adb'), \
                patch('decklab_core.board_cases.adb_listing', return_value='A device usb:2-9 transport_id:9'), \
                patch('decklab_core.board_cases.transport_identity', side_effect=identify):
            with self.assertRaisesRegex(ConnectionError, '请重新确认'):
                connect(manager, device, {'serial': 'fixture', 'connection_id': 'first'}, 'agent', on_stage=stage)
        self.assertEqual(stage.call_args_list[0].args, ('listing-adb-usb', '2-9'))
        self.assertEqual((registry.pending, registry.sessions), (0, {}))


class AdbTerminalTests(unittest.TestCase):
    def test_shared_browser_creator_is_returned_and_recorded_in_terminal_history(self):
        with tempfile.TemporaryDirectory() as directory:
            registry = SimpleNamespace(lock=threading.Lock(), sessions={}, pending=0)
            device = SimpleNamespace(serial='fixture', key='fixture', label='Fixture', connection_id='connection',
                                     stop=threading.Event(), _sessions=registry, present=True,
                                     board=SimpleNamespace(), transactions=Mock(client_id='guest-page'),
                                     operation_lock=threading.Lock(), reap_sessions=Mock(),
                                     stable_dir=lambda: directory)
            device.board.connection = device
            store = Mock()
            store.has_conflict.return_value = False
            manager = SimpleNamespace(store=store, hardware=SimpleNamespace(board_tests={}))
            creator = '1234567890abcdef'
            payload = {'serial': device.serial, 'connection_id': device.connection_id}
            with patch('decklab_core.platform_tools.adb_executable', return_value='/test/adb'), \
                    patch('decklab_core.adb_session.find_transport',
                          return_value=('2-1', '7', {'uid': '1000', 'boot_id': 'example-boot'})), \
                    patch.object(AdbSession, 'ensure', return_value=True):
                result = open_terminal(manager, device, payload, 'web', share_creator=creator)
            self.assertEqual(result.status, 200)
            self.assertEqual(result.payload['share_creator'], creator)
            session = registry.sessions[result.payload['sid']]
            try:
                self.assertEqual(session.snapshot()['share_creator'], creator)
                store.open_session.assert_called_once_with(session.sid, 'fixture', 'web',
                                                           'USB ADB · 分享访客 abcdef', '2-1')
            finally:
                session.close()

    def test_server_without_paths_lists_only_online_usb_transports(self):
        local, peer = socket.socketpair()
        self.addCleanup(peer.close)
        records = ''.join('device {\n  state: %s\n  connection_type: %s\n  transport_id: %d\n}\n' % row
                          for row in [('DEVICE', 'USB', 3), ('DEVICE', 'USB', 7),
                                      ('DEVICE', 'SOCKET', 9), ('OFFLINE', 'USB', 13)]).encode()
        peer.sendall(b'OKAY' + ('%04x' % len(records)).encode() + records)
        with patch('socket.create_connection', return_value=local):
            self.assertEqual(usb_endpoints(), [('USB', '3'), ('USB', '7')])
        self.assertEqual(read_exact(peer, int(read_exact(peer, 4), 16)), b'host:track-devices-proto-text')

    def fixture(self, reject=False):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        board = SimpleNamespace(serial='fixture', label='Board', stable_dir=lambda: directory.name)
        session = AdbSession('adb1234', board, '2-1', '5', {'uid': '1000', 'boot_id': 'example-boot'})
        local, peer = socket.socketpair()
        peer.settimeout(3)
        self.addCleanup(peer.close)
        seen = []

        def read_service():
            return read_exact(peer, int(read_exact(peer, 4), 16)).decode()

        def server():
            seen.append(read_service())
            peer.sendall(b'OKAY')
            command = read_service()
            seen.append(command)
            peer.sendall(b'OKAY')
            if reject:
                peer.sendall(struct.pack('<BI', 3, 1) + bytes([125]))
                return
            marker = re.search(r"printf '%s' ([a-f0-9]{32})", command)[1].encode()
            for data in (marker[:4], marker[4:] + b'shell prompt'):
                peer.sendall(struct.pack('<BI', 1, len(data)) + data)

        thread = threading.Thread(target=server, daemon=True)
        thread.start()
        with patch('socket.create_connection', return_value=local):
            connected = session.ensure()
        self.addCleanup(session.close)
        thread.join(3)
        self.assertFalse(thread.is_alive())
        self.assertEqual(seen[0], 'host:transport-id:5')
        self.assertIn('shell,v2,TERM=xterm-256color,pty:', seen[1])
        self.assertIn('example-boot', seen[1])
        self.assertIn('fixture', seen[1])
        self.assertEqual(connected, not reject)
        return session, peer

    def test_multiple_shells_input_resize_output_disconnect_and_archive(self):
        first, one = self.fixture()
        second, two = self.fixture()
        for peer in (one, two):
            self.assertEqual(packet(peer), (5, b'32x120,0x0\0'))
        self.assertTrue(first.write('pwd\n'))
        self.assertEqual(packet(one), (0, b'pwd\n'))
        self.assertTrue(second.resize(70, 20))
        self.assertEqual(packet(two), (5, b'20x70,0x0\0'))
        data = b'only-first\n'
        one.sendall(struct.pack('<BI', 1, len(data)) + data + struct.pack('<BI', 3, 1) + b'\0')
        first._thread.join(3)
        self.assertTrue(first.closed)
        self.assertIn(data, first.read(0)[1])
        self.assertIn('only-first', Path(first.logpath).read_text())
        self.assertNotIn(data, second.read(0)[1])
        self.assertTrue(second.snapshot()['alive'])
        self.assertEqual(second.snapshot()['kind'], 'adb')

    def test_identity_rejection_prevents_input(self):
        session, _ = self.fixture(reject=True)
        self.assertFalse(session.write('pwd\n'))
        self.assertTrue(session.closed)

"""Exercise both capture loops with simulated handles and no physical discovery."""
from contextlib import contextmanager
import threading
import time
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from decklab_core import uart_native, windows_manager
from decklab_core.device import Device
from decklab_core.devices import Manager
from decklab_core.profiles import ProfileBook, SerialSettings
from decklab_core.storage import Store
from decklab_core.tasks import RegistryUnavailable


class CaptureRecoveryTests(unittest.TestCase):
    @contextmanager
    def reader(self, platform, profiles=None):
        manager = platform(profiles=profiles or ProfileBook())
        manager.tasks = SimpleNamespace(registry_owner=SimpleNamespace(supports_board=False))
        catalogue = manager.board_registry = Mock()
        catalogue.attachment_label.return_value = ''
        catalogue.get_probe_settings.return_value = None
        device = Device('port', 'fixture', manager)
        device.present = True
        manager.devices['port'] = device
        windows = platform is windows_manager.WindowsManager
        handle = Mock(spec=uart_native.NativeComCapture if windows else uart_native.NativeUartCapture)
        handle.close.return_value = (True, ())
        opener = 'open_com' if windows else 'open_capture'
        with (patch.object(manager, '_matches', return_value=True),
              patch.object(uart_native, opener, return_value=handle) as opened,
              patch.object(windows_manager.list_ports, 'comports', return_value=[]),
              patch('decklab_core.devices.linux_candidate', return_value=None),
              patch.object(device, '_say'),
              patch.object(device.log, 'consume', side_effect=lambda b, *a, **kw: b.decode()),
              patch.object(device.terminal.screen, 'feed', return_value=[]),
              patch.object(device, '_write', return_value=(True, '')),
              patch.object(device, '_protocol_reply', return_value=True),
              patch.object(device, 'run_probe', return_value={'ok': True})):
            yield device, handle, opened
            self.assertTrue(device.present)
            self.assertFalse(device.stop.is_set())

    def capture(self, device, handle, frames):
        connection = device.connection_id

        def receive():
            for data in frames:
                self.assertIs(device.fd, handle)
                self.assertEqual(device.connection_id, connection)
                yield data, True
            device.capture_paused.set()
            yield b'', True

        handle.receive.side_effect = receive()
        device.capture_paused.clear()
        device.manager._capture(device)

    def idle(self, device):
        until = time.monotonic() + 2
        while (device._controller_running or device._reply_running or
               device.auto_identify and device.auto_identify_started):
            if time.monotonic() >= until:
                self.fail('automatic input worker did not finish')
            time.sleep(.005)

    def arm(self, device):
        device.auto_identify = True
        device.auto_identify_until = time.monotonic() + 120
        device.manager.armed_paths[device.by_path] = device.auto_identify_until

    def test_passive_open_and_reopen_use_local_serial_profile(self):
        profiles = ProfileBook({'profiles': {'slow': {'serial': {'baud': 9600}, 'newline': 'crlf'}},
                                'ports': {'port': 'slow'}})
        for platform in (Manager, windows_manager.WindowsManager):
            with self.subTest(platform=platform), self.reader(platform, profiles) as (device, handle, opened):
                settings = device.manager.board_registry.get_probe_settings
                settings.side_effect = RegistryUnavailable('设备探测设置读取失败')
                for _ in range(2):
                    self.capture(device, handle, [b'first', b'second'])
                    self.assertEqual(device.serial_settings, SerialSettings(baud=9600))
                    self.assertEqual(device.newline, '\r\n')
                    self.assertIn(device.serial_settings, opened.call_args.args)
                settings.assert_not_called()
                self.assertEqual(device.bytes, 22)
                self.assertEqual(opened.call_count, 2)
                device.detach_identity()
                settings.assert_not_called()
                self.assertEqual(device.snapshot()['identity_error'], '设备探测设置读取失败')

    def test_corrupt_local_document_is_not_a_missing_override(self):
        with self.reader(Manager) as (device, handle, _):
            store = Store(':memory:')
            self.addCleanup(store.close)
            device.manager.board_registry = store
            with store.db:
                store.db.execute("INSERT INTO probe_settings VALUES ('port', 'null')")
            with self.assertRaises(RegistryUnavailable):
                _ = device.profile
            self.capture(device, handle, [b'boot', b'ready'])
            self.assertEqual(device.bytes, 9)

    def test_bad_settings_block_help_replies_and_armed_probe(self):
        for platform in (Manager, windows_manager.WindowsManager):
            with self.subTest(platform=platform), self.reader(platform) as (device, handle, _):
                settings = device.manager.board_registry.get_probe_settings
                settings.return_value = {'mode': 'manual'}
                device.terminal.screen.feed.return_value = ['reply']

                def frames():
                    device.set_controller_candidate('')
                    yield b'boot'
                    self.idle(device)
                    self.assertTrue(settings.called)
                    device._write.assert_not_called()
                    self.arm(device)
                    settings.return_value = {}
                    yield b'\nboard login: '
                    self.idle(device)
                    device.run_probe.assert_not_called()
                    device._protocol_reply.assert_not_called()
                    settings.return_value = {'mode': 'linux', 'command': ''}
                    device._identify_retry_at = device._reply_retry_at = 0
                    yield b'\nboard login: '
                    self.idle(device)
                    device.run_probe.assert_called_once()
                    device._protocol_reply.assert_called_once()

                self.capture(device, handle, frames())
                self.assertEqual(device.bytes, len(b'boot\nboard login: \nboard login: '))

    def test_thread_start_failure_preserves_reader_and_retries_only_fresh_input(self):
        for platform in (Manager, windows_manager.WindowsManager):
            for action in ('reply', 'controller', 'identify'):
                with (self.subTest(platform=platform, action=action),
                      self.reader(platform) as (device, handle, _),
                      patch('decklab_core.device.time', wraps=time) as clock):
                    clock.monotonic.return_value = time.monotonic()

                    def frames():
                        feed = device.terminal.screen.feed
                        if action == 'reply':
                            feed.return_value = ['obsolete']
                        elif action == 'controller':
                            device.set_controller_candidate('')
                        else:
                            self.arm(device)
                        first = b'board login: ' if action == 'identify' else b'boot'
                        with patch.object(threading.Thread, 'start', side_effect=RuntimeError('quota')) as start:
                            yield first
                            yield b'\nmore'
                            start.assert_called_once()
                            self.assertFalse(device._reply_running or device._controller_running
                                             or device.auto_identify_started or device._replies)
                            self.assertEqual(device.bytes, len(first) + 5)
                            device.manager.board_registry.get_probe_settings.assert_not_called()
                        clock.monotonic.return_value += 1.1
                        if action == 'reply':
                            feed.return_value = ['fresh']
                        if action == 'identify':
                            yield b'\nordinary output'
                            device.run_probe.assert_not_called()
                            yield b'\nboard log'
                            yield b'in: '
                        else:
                            yield b'\nready'
                        self.idle(device)
                        if action == 'reply':
                            device._protocol_reply.assert_called_once()
                            self.assertEqual(device._protocol_reply.call_args.args[0], 'fresh')
                        elif action == 'controller':
                            device._write.assert_called_once_with('help\n', controller_probe=True)
                        else:
                            device.run_probe.assert_called_once()

                    self.capture(device, handle, frames())

    def test_failed_reply_drops_queued_output_and_allows_later_dispatch(self):
        with self.reader(Manager) as (device, handle, _), patch('decklab_core.device.time', wraps=time) as clock:
            clock.monotonic.return_value = time.monotonic()
            device._protocol_reply.side_effect = [RuntimeError('fixture'), True]
            device.terminal.screen.feed.side_effect = [['failed', 'queued'], ['early'], ['fresh']]

            def frames():
                yield b'first'
                self.idle(device)
                self.assertFalse(device._replies)
                yield b'second'
                clock.monotonic.return_value += 1.1
                yield b'third'
                self.idle(device)

            self.capture(device, handle, frames())
            self.assertEqual([call.args[0] for call in device._protocol_reply.call_args_list], ['failed', 'fresh'])

    def test_pending_reply_does_not_cross_connection_or_reader_replacement(self):
        for change in ('connection', 'reader'):
            with self.subTest(change=change), self.reader(Manager) as (device, handle, _):
                entered, release = threading.Event(), threading.Event()

                def preferences(port):
                    entered.set()
                    release.wait(2)

                device.manager.board_registry.get_probe_settings.side_effect = preferences
                device.terminal.screen.feed.side_effect = [['old'], ['new']]

                def frames():
                    yield b'first'
                    try:
                        self.assertTrue(entered.wait(1))
                        if change == 'connection':
                            device.connection_id = 'changed'
                        else:
                            device.prepare_reader()
                    finally:
                        release.set()
                    self.idle(device)
                    device._protocol_reply.assert_not_called()

                self.capture(device, handle, frames())
                self.capture(device, handle, [b'second'])
                self.idle(device)
                device._protocol_reply.assert_called_once()
                self.assertEqual(device._protocol_reply.call_args.args[0], 'new')

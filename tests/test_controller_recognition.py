from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest import mock

from decklab_core.device import Device
from decklab_core.esphome_detection import linux_candidate, usb_identity, windows_candidate
from decklab_core.profiles import SerialSettings


HELP = b'reset <n> | fastboot <n> | power <n> [sec] | status\r\n'


class ControllerRecognitionTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        logs = mock.patch('decklab_core.device.LOG_ROOT', str(self.root / 'logs'))
        logs.start()
        self.addCleanup(logs.stop)
        self.device = Device('fake-port', '/dev/ttyACM0')
        self.device.fd = 123
        self.device.present = True
        self.device.serial_settings = SerialSettings()
        self.addCleanup(self.device.close_log)
        self.addCleanup(self.device.terminal.screen.close)

    def test_linux_classifies_the_nearest_usb_device(self):
        tty_class = self.root / 'class' / 'tty'
        tty = tty_class / 'ttyACM0'
        tty.mkdir(parents=True)
        hub = self.root / 'devices' / '2-1'
        device = hub / '2-1.4'
        interface = device / '2-1.4:1.0'
        interface.mkdir(parents=True)
        (tty / 'device').symlink_to(interface)
        (device / 'idVendor').write_text('303a\n')
        (device / 'idProduct').write_text('1001\n')
        (device / 'serial').write_text('A1:B2:C3:D4:E5:F6\n')
        self.assertEqual(linux_candidate('/dev/ttyACM0', tty_class), 'A1:B2:C3:D4:E5:F6')
        (device / 'serial').unlink()
        self.assertEqual(linux_candidate('/dev/ttyACM0', tty_class), '')
        (hub / 'idVendor').write_text('303a\n')
        (hub / 'idProduct').write_text('1001\n')
        (device / 'idVendor').write_text('0403\n')
        self.assertIsNone(linux_candidate('/dev/ttyACM0', tty_class))

    def test_windows_requires_a_single_matching_com_descriptor(self):
        controller = SimpleNamespace(device='COM7', vid=0x303a, pid=0x1001, serial_number=' A1:B2 ')
        other = SimpleNamespace(device='COM8', vid=0x0403, pid=0x6001, serial_number='B2')
        self.assertEqual(windows_candidate('com7', [controller, other]), 'A1:B2')
        self.assertIsNone(windows_candidate('COM8', [controller, other]))
        self.assertIsNone(windows_candidate('COM7', [controller, controller]))
        self.assertEqual(usb_identity('A1:B2'), usb_identity('a1:b2'))
        self.assertNotEqual(usb_identity('a1:b2'), usb_identity('b2:a1'))

    def test_numbered_controller_is_recognized_by_saved_usb_identity_without_writing_help(self):
        device = self.device
        identity = usb_identity('A1:B2')
        device.manager = SimpleNamespace(control_slots=SimpleNamespace(serial_controller_numbers={identity:7}))
        with mock.patch.object(device, '_write') as write:
            device.set_controller_candidate('a1:b2')
            device.probe_controller()
            write.assert_not_called()
        self.assertEqual(device.controller_role['controller_identity'], identity)
        self.assertEqual(device.label, 'ESPHome #7')

    def test_fragmented_help_promotes_only_eligible_uart_with_no_board_identity(self):
        device = self.device
        device.append(HELP)
        self.assertIsNone(device.snapshot()['controller'])
        device.console_tail = ''
        device.set_controller_candidate('A1:B2')
        key, connection = device.key, device.connection_id
        device.append(b'prefix ' + HELP)
        self.assertIsNone(device.snapshot()['controller'])
        device.append(HELP[:-1])
        self.assertIsNone(device.snapshot()['controller'])
        device.append(HELP[-1:])
        snapshot = device.snapshot()
        self.assertEqual((snapshot['key'], snapshot['connection_id']), (key, connection))
        self.assertEqual(snapshot['state'], 'online')
        self.assertEqual(snapshot['controller'], {'provider': 'esphome-board', 'slots': [0, 1, 2, 3],
                                                 'power_slots': [0], 'controller_identity': usb_identity('A1:B2')})
        self.assertEqual(snapshot['serial'], '')
        self.assertFalse(snapshot['needs_provisioning'])

    def test_active_help_never_interrupts_ownership_and_attempts_once(self):
        device = self.device
        device.set_controller_candidate('')
        with mock.patch.object(device, '_write', return_value=(False, 'partial write')) as write:
            device.operation_lock.acquire()
            try:
                device.probe_controller()
            finally:
                device.operation_lock.release()
            with device.transactions.actor_scope('agent/board'):
                owner = device.transactions.claim('agent/board')
            device.probe_controller()
            write.assert_not_called()
            with device.transactions.actor_scope('agent/board'):
                device.transactions.release(owner['id'], 'agent/board')
            device.probe_controller()
            device.probe_controller()
            device.set_controller_candidate('')
            device.probe_controller()
            write.assert_called_once_with('help\n', controller_probe=True)

    def test_active_help_skips_a_shell_or_user_input(self):
        device = self.device
        device.set_controller_candidate('A1:B2')
        with mock.patch.object(device, '_write') as write:
            device.terminal.input_pending = True
            device.probe_controller()
            device.append(b'root@fixture:~# ')
            device.terminal.input_pending = False
            device.probe_controller()
            write.assert_not_called()

    def test_silent_controller_gets_one_delayed_retry(self):
        device = self.device
        with (mock.patch('decklab_core.device.time.monotonic', return_value=100) as clock,
              mock.patch.object(device, '_write', return_value=(True, '')) as write):
            device.set_controller_candidate('A1:B2')
            device.probe_controller()
            device.probe_controller()
            write.assert_called_once_with('help\n', controller_probe=True)
            clock.return_value = 103
            device.probe_controller()
            device.probe_controller()
            self.assertEqual(write.call_count, 2)
        device.append(HELP)
        self.assertEqual(device.controller_role['provider'], 'esphome-board')

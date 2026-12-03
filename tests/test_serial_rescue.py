"""Physical UART facts and guarded helper behavior using only a fake USB tree."""
import errno
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import threading
import unittest
from unittest import mock

from decklab_core import native_serial_rescue, serial_rescue


@unittest.skipUnless(sys.platform.startswith('linux'), 'requires Linux stat and a virtual terminal node')
class GuardedSerialRescueTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix='decklab-rescue-fixture-')
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.usb = self.root / 'sys' / 'bus' / 'usb'
        self.ttys = self.root / 'sys' / 'class' / 'tty'
        self.dev = self.root / 'dev'
        self.dev.mkdir()
        self.device = self.dev / 'ttyUSB0'
        self.device.symlink_to('/dev/ptmx')
        self.tty_node = self.device.resolve(strict=True)
        self.attachment = self.dev / 'fixture-uart'
        self.attachment.symlink_to(self.device)
        self.hub = self.root / 'devices' / '3-4'
        self.adapter = self.hub / '3-4.2'
        self.interface = self.adapter / '3-4.2:1.0'
        self.interface.mkdir(parents=True)
        (self.hub / 'devnum').write_text('2\n')
        (self.adapter / 'devnum').write_text('12\n')
        self.bus = self.usb / 'devices'
        self.bus.mkdir(parents=True)
        (self.bus / self.hub.name).symlink_to(self.hub)
        (self.bus / self.adapter.name).symlink_to(self.adapter)
        for name in (self.device.name, self.tty_node.name):
            child = self.ttys / name
            child.mkdir(parents=True, exist_ok=True)
            (child / 'device').symlink_to(self.interface)
        self.driver = self.usb / 'drivers' / 'usb'
        self.driver.mkdir(parents=True)
        self.unbind = self.driver / 'unbind'
        self.bind = self.driver / 'bind'
        self.unbind.write_text('')
        self.bind.write_text('')
        # A copy of the unmodified control flow touches only path constants in
        # this tree. /dev/ptmx is only stat'ed, never opened by the helper.
        path = Path(__file__).resolve().parents[1] / 'rescue.sh'
        contents = path.read_text().replace('/sys/bus/usb', str(self.usb))
        contents = contents.replace('/sys/class/tty', str(self.ttys))
        contents = contents.replace('^/dev/tty', '^' + re.escape(str(self.dev)) + '/tty')
        self.bin = self.root / 'bin'
        self.bin.mkdir()
        contents = contents.replace('sleep 1 || exit 5', f'"{self.bin / "sleep"}" 1 || exit 5')
        self.helper = self.root / 'rescue-fixture.sh'
        self.helper.write_text(contents)
        self.change_during_delay(':')

    def change_during_delay(self, operation):
        script = self.bin / 'sleep'
        script.write_text('#!/bin/sh\n' + operation + '\n')
        script.chmod(0o755)

    def snapshot(self, expected=None):
        metadata = self.tty_node.stat()
        expected = expected if expected is not None else (metadata.st_dev, metadata.st_ino, metadata.st_rdev)
        with mock.patch.multiple(serial_rescue, TTY_DEVICES=self.ttys, USB_DEVICES=self.bus,
                                 TTY_NAME=re.compile(re.escape(str(self.tty_node)))):
            return serial_rescue.snapshot_serial_rescue(self.attachment, str(self.tty_node), expected)

    def helper_call(self, *arguments):
        return subprocess.run(['/bin/bash', self.helper, *arguments], check=False,
                              env={'PATH': str(self.bin) + ':/usr/bin:/bin'},
                              text=True, capture_output=True, timeout=4)

    def guarded_arguments(self):
        original = self.snapshot()
        port, mode, _, tty_identity, usb_identity = original.helper_arguments()
        return port, mode, str(self.device), tty_identity, usb_identity

    def test_snapshot_uses_the_usb_leaf_and_rejects_a_changed_serial_node(self):
        actual = self.snapshot()
        self.assertEqual(actual.usb_port, '3-4.2')
        self.assertEqual(actual.usb_identity, (self.adapter.stat().st_dev, self.adapter.stat().st_ino, 12))
        self.assertEqual(actual.device, str(self.tty_node))
        with self.assertRaisesRegex(OSError, '原串口已变化'):
            self.snapshot((actual.tty_identity[0], actual.tty_identity[1]+1, actual.tty_identity[2]))

    def test_snapshot_with_non_linux_host_is_unsupported(self):
        with mock.patch.object(serial_rescue.sys, 'platform', 'win32'):
            with self.assertRaises(OSError) as issue:
                self.snapshot()
        self.assertEqual(issue.exception.errno, errno.ENOTSUP)

    def test_unbound_tty_may_vanish_while_the_same_adapter_is_retained(self):
        self.change_during_delay(f'rm "{self.device}"')
        result = self.helper_call(*self.guarded_arguments())
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.unbind.read_text(), '3-4.2\n')
        self.assertEqual(self.bind.read_text(), '3-4.2\n')

    def test_stale_tty_replacement_at_original_path_is_denied_before_write(self):
        args = self.guarded_arguments()
        self.device.unlink()
        self.device.symlink_to('/dev/null')
        result = self.helper_call(*args)
        self.assertEqual(result.returncode, 4, result)
        self.assertEqual(self.unbind.read_text(), '')
        self.assertEqual(self.bind.read_text(), '')

    def test_parent_hub_is_not_the_serial_adapter(self):
        _, mode, tty, identity, _ = self.guarded_arguments()
        node = self.hub.stat()
        result = self.helper_call(self.hub.name, mode, tty, identity, f'{node.st_dev}:{node.st_ino}:2')
        self.assertEqual(result.returncode, 4, result)
        self.assertEqual(self.unbind.read_text(), '')
        self.assertEqual(self.bind.read_text(), '')

    def test_changed_usb_address_after_unbind_skips_bind(self):
        self.change_during_delay(f'printf "13\\n" > "{self.adapter / "devnum"}"')
        result = self.helper_call(*self.guarded_arguments())
        self.assertEqual(result.returncode, 5, result)
        self.assertEqual(self.unbind.read_text(), '3-4.2\n')
        self.assertEqual(self.bind.read_text(), '')

    def test_replaced_usb_object_even_with_same_address_skips_bind(self):
        self.change_during_delay(f'''mv "{self.adapter}" "{self.adapter}.old"
mkdir "{self.adapter}"
printf "12\\n" > "{self.adapter / 'devnum'}"''')
        result = self.helper_call(*self.guarded_arguments())
        self.assertEqual(result.returncode, 5, result)
        self.assertEqual(self.unbind.read_text(), '3-4.2\n')
        self.assertEqual(self.bind.read_text(), '')

    def test_failed_unbind_does_not_bind_again(self):
        args = self.guarded_arguments()
        self.unbind.unlink()
        self.unbind.mkdir()
        result = self.helper_call(*args)
        self.assertEqual(result.returncode, 1, result)
        self.assertEqual(self.bind.read_text(), '')

    def test_legacy_two_argument_call_still_rebinds(self):
        result = self.helper_call('3-4.2', 'rebind')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.unbind.read_text(), '3-4.2\n')
        self.assertEqual(self.bind.read_text(), '3-4.2\n')


@unittest.skipUnless(sys.platform.startswith('linux'), 'requires Linux helper arguments')
class NativeSerialRescueHelperTests(unittest.TestCase):
    def test_windows_returns_existing_unsupported_result_without_touching_the_helper(self):
        with mock.patch.object(native_serial_rescue.sys, 'platform', 'win32'), mock.patch.object(
                native_serial_rescue, 'run_guarded_rebind') as helper:
            reply = native_serial_rescue.start(None, {'request_id': 'rescue-test-2026'})
        self.assertEqual(reply.status, 200)
        self.assertFalse(reply.payload['recovered'])
        self.assertIn('Windows', reply.payload['note'])
        helper.assert_not_called()

    def test_cached_web_waiting_on_operation_does_not_report_success(self):
        task = {'id': '12' * 12, 'state': 'running'}
        tasks = mock.Mock()
        worker = mock.Mock()
        tasks._lock = threading.Lock()
        tasks._active = {task['id']: (None, worker)}
        tasks.store.get.return_value = task
        reply = native_serial_rescue._reply(tasks, task, False)
        self.assertEqual(reply.status, 200)
        self.assertFalse(reply.payload['ok'])
        self.assertFalse(reply.payload['recovered'])
        self.assertIn(task['id'], reply.payload['note'])
        self.assertNotIn('status', reply.payload)
        worker.join.assert_called_once_with(timeout=32)

    def test_only_guarded_full_acknowledgment_is_reported_as_rebound(self):
        target = serial_rescue.SerialRescueTarget('/dev/ttyUSB2', (8, 73, os.makedev(188, 2)),
                                                  '3-4.2', (21, 122, 9))
        cases = [
            (0, 'unbind: ok\nbind: ok\n', '', ('rebound', False)),
            (0, 'unbind: ok\n', '', ('unknown', False)),
            (4, '', 'original USB changed', ('not-issued', False)),
            (5, 'unbind: ok\n', 'original USB changed', ('unknown', False)),
            (2, '', '', ('not-issued', True)),
            (1, '', 'sudo: a password is required\n', ('not-issued', True)),
            (1, '', 'unbind failed', ('unknown', False)),
        ]
        with tempfile.NamedTemporaryFile() as helper, mock.patch.object(native_serial_rescue, 'RESCUE_BIN', helper.name), \
                mock.patch.object(native_serial_rescue.os, 'geteuid', return_value=1000):
            arguments = ['sudo', '-n', helper.name, '3-4.2', 'rebind', '/dev/ttyUSB2', '8:73:bc:2', '21:122:9']
            for code, stdout, stderr, expected in cases:
                with self.subTest(code=code, stdout=stdout, stderr=stderr), mock.patch.object(
                        native_serial_rescue.subprocess, 'run', return_value=subprocess.CompletedProcess(
                            arguments, code, stdout, stderr)) as run:
                    status, _, requires_setup = native_serial_rescue.run_guarded_rebind(target)
                    self.assertEqual((status, requires_setup), expected)
                    self.assertEqual(run.call_count, 1)
                    self.assertEqual(run.call_args.args[0], arguments)
            with mock.patch.object(native_serial_rescue.subprocess, 'run',
                                   side_effect=subprocess.TimeoutExpired(arguments, 25)) as run:
                self.assertEqual(native_serial_rescue.run_guarded_rebind(target)[0], 'unknown')
                self.assertEqual(run.call_count, 1)


if __name__ == '__main__':
    unittest.main()

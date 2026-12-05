from dataclasses import replace
from itertools import count
from pathlib import Path
import tempfile
from threading import RLock
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, call, patch

from decklab_core.device import Device
from decklab_core.esphome_control import PROVIDER, PowerKeyBusy, SerialUnavailable, actions
from decklab_core.tasks import TaskError
from decklab_core.transactions import TransactionError


STATUS = b'b0=0 b1=0 b2=0 b3=0\r\n'


class SerialControllerTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        logs = patch('decklab_core.device.LOG_ROOT', str(Path(temporary.name) / 'logs'))
        logs.start()
        self.addCleanup(logs.stop)
        # Only the protocol's wait clock advances. UART leases use the real clock.
        clock = patch('decklab_core.esphome_control.time', SimpleNamespace(monotonic=count(step=10).__next__))
        clock.start()
        self.addCleanup(clock.stop)
        self.manager = SimpleNamespace(lock=RLock(), devices={})
        self.device = Device('fixture-port', '/dev/ttyACM0', self.manager)
        self.device.fd = object()
        self.device.present = True
        self.device.controller_role = {'provider': PROVIDER, 'controller_identity': 'fixture-controller'}
        self.manager.devices[self.device.key] = self.device
        self.addCleanup(self.device.close_log)
        self.addCleanup(self.device.terminal.screen.close)
        self.fallback = SimpleNamespace(allow_agent=True, run=Mock())
        self.trace = Mock()

    def route(self, action='enter-download', slot=0, *, fallback=None):
        route = actions({'provider': PROVIDER, 'controller_key': self.device.key,
                         'controller_identity': 'fixture-controller', 'slot': slot, 'allow_agent': True})[action]
        return replace(route, fallback=fallback).bind(self.device)

    def run_route(self, route, *, actor='web'):
        return route.run(self.trace.check, outcome=self.trace.outcome, actor=actor, transport=self.trace.transport)

    def write(self, command):
        if command == 'status\n':
            self.device.append(STATUS)
        return True, ''

    def test_no_echo_or_ack_reports_written_once_for_zero_based_slots_and_power(self):
        cases = (('enter-download', 0, 'fastboot 0'), ('enter-download', 3, 'fastboot 3'),
                 ('reset', 2, 'reset 2'), ('power-on', 0, 'power 0 3'), ('power-off', 0, 'power 0 8'))
        for action, slot, uart in cases:
            with self.subTest(action=action, slot=slot), patch.object(self.device, '_write', side_effect=self.write) as write:
                self.trace.reset_mock()
                self.trace.attach_mock(write, 'write')
                # A previous controller ACK must not acknowledge a new command.
                self.device.append(f'ok: {uart}\r\n'.encode())
                self.assertEqual(self.run_route(self.route(action, slot, fallback=self.fallback)), {})
                self.assertEqual(write.call_args_list, [call('status\n'), call(uart + '\n')])
                self.assertEqual([event for event in self.trace.mock_calls if event[0] != 'check'], [
                    call.write('status\n'), call.transport('serial'), call.outcome('issued'),
                    call.write(uart + '\n'), call.outcome('written'),
                ])
        self.fallback.run.assert_not_called()

    def test_only_slot_zero_advertises_power(self):
        for slot in (1, 2, 3):
            with self.subTest(slot=slot):
                routes = actions({'provider': PROVIDER, 'controller_key': self.device.key,
                                  'controller_identity': 'fixture-controller', 'slot': slot, 'allow_agent': True})
                self.assertEqual(set(routes), {'reset', 'enter-download'})

    def test_fresh_exact_ack_promotes_the_serial_receipt(self):
        def write(command):
            if command == 'fastboot 0\n':
                self.device.append(b'ok: fastboot 0\r\n')
            return self.write(command)

        with patch.object(self.device, '_write', side_effect=write):
            self.run_route(self.route(fallback=self.fallback))
        self.assertEqual(self.trace.outcome.call_args_list, [call('issued'), call('written'), call('acknowledged')])
        self.fallback.run.assert_not_called()

    def test_power_ack_accepts_board_duration_and_rejects_other_actions(self):
        cases = (
            ('power-on', 'power 0 3', 'ok: power 0 3.0s', True),
            ('power-off', 'power 0 8', 'ok: power 0 8.0s', True),
            ('power-off', 'power 0 8', 'ok: power 0 3.0s', False),
            ('power-off', 'power 0 8', 'ok: power 1 8.0s', False),
            ('power-off', 'power 0 8', 'power 0 8', False),
        )
        for action, command, receipt, confirmed in cases:
            with self.subTest(receipt=receipt):
                def write(text):
                    if text == command + '\n':
                        self.device.append((receipt + '\r\n').encode())
                    return self.write(text)

                self.trace.reset_mock()
                with patch.object(self.device, '_write', side_effect=write) as uart:
                    self.run_route(self.route(action, fallback=self.fallback))
                self.assertEqual(uart.call_args_list, [call('status\n'), call(command + '\n')])
                expected = [call('issued'), call('written')]
                if confirmed:
                    expected.append(call('acknowledged'))
                self.assertEqual(self.trace.outcome.call_args_list, expected)
        self.fallback.run.assert_not_called()

    def test_busy_power_key_is_explicitly_rejected_without_retry_or_fallback(self):
        def write(command):
            if command == 'power 0 3\n':
                self.device.append(b'err: power key busy\r\n')
            return self.write(command)

        with patch.object(self.device, '_write', side_effect=write) as uart, self.assertRaises(PowerKeyBusy):
            self.run_route(self.route('power-on', fallback=self.fallback))
        self.assertEqual(uart.call_args_list, [call('status\n'), call('power 0 3\n')])
        self.assertEqual(self.trace.outcome.call_args_list, [call('issued'), call('written')])
        self.fallback.run.assert_not_called()

    def test_preflight_without_status_uses_only_an_explicitly_authorized_fallback(self):
        with patch.object(self.device, '_write', return_value=(True, '')) as write:
            with self.assertRaises(SerialUnavailable):
                self.run_route(self.route())
            self.fallback.allow_agent = False
            with self.assertRaises(SerialUnavailable):
                self.run_route(self.route(fallback=self.fallback), actor='agent/fixture')
            self.fallback.run.assert_not_called()
            self.trace.transport.assert_not_called()

            self.assertEqual(self.run_route(self.route(fallback=self.fallback)), {})
        self.assertEqual(write.call_args_list, [call('status\n')] * 3)
        self.trace.transport.assert_called_once_with('home-assistant')
        self.fallback.run.assert_called_once_with(self.trace.check, None, self.trace.outcome)
        self.trace.outcome.assert_not_called()

    def test_stale_identity_at_saved_usb_port_refuses_fallback(self):
        self.device.controller_role['controller_identity'] = 'different-controller'
        with patch.object(self.device, '_write') as write, self.assertRaises(TaskError) as error:
            self.run_route(self.route(fallback=self.fallback))
        self.assertEqual(error.exception.status, 409)
        write.assert_not_called()
        self.trace.transport.assert_not_called()
        self.fallback.run.assert_not_called()

    def test_identity_change_during_preflight_fences_the_action(self):
        def write(command):
            self.device.controller_role['controller_identity'] = 'different-controller'
            return self.write(command)

        with patch.object(self.device, '_write', side_effect=write) as uart, self.assertRaises(TaskError) as error:
            self.run_route(self.route(fallback=self.fallback))
        self.assertEqual(error.exception.status, 409)
        uart.assert_called_once_with('status\n')
        self.trace.transport.assert_not_called()
        self.fallback.run.assert_not_called()

    def test_reconnect_during_preflight_fences_the_action(self):
        def write(command):
            self.device.connection_id = 'next-generation'
            return self.write(command)

        with patch.object(self.device, '_write', side_effect=write) as uart, self.assertRaises(TransactionError) as error:
            self.run_route(self.route(fallback=self.fallback))
        self.assertEqual(error.exception.code, 'stale')
        uart.assert_called_once_with('status\n')
        self.trace.transport.assert_not_called()
        self.fallback.run.assert_not_called()

    def test_failed_local_action_write_never_tries_home_assistant(self):
        def write(command):
            if command == 'fastboot 0\n':
                return False, 'incomplete write'
            return self.write(command)

        with patch.object(self.device, '_write', side_effect=write) as uart, self.assertRaises(TaskError) as error:
            self.run_route(self.route(fallback=self.fallback))
        self.assertEqual(error.exception.status, 502)
        self.assertEqual(uart.call_args_list, [call('status\n'), call('fastboot 0\n')])
        self.trace.transport.assert_called_once_with('serial')
        self.trace.outcome.assert_called_once_with('issued')
        self.fallback.run.assert_not_called()

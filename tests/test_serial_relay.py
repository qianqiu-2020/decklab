"""Serial relay admission and transactions against a simulated multi-slot controller."""
import os
from pathlib import Path
import select
import sys
import tempfile
import threading
import unittest
from concurrent.futures import ThreadPoolExecutor
from types import SimpleNamespace
from unittest.mock import MagicMock, patch

from decklab_core.devices import Manager
from decklab_core.hardware import HardwareBook
from decklab_core.serial_relay import coil_frame
from decklab_core.tasks import TaskError


def config(port, slot, **values):
    return {'control': {'provider': 'serial-relay', 'port': port, 'unit': 1, 'slot': slot,
                        'actions': {'power-on': True, 'power-off': False}, **values}}


class RelayConfigTests(unittest.TestCase):
    def test_address_and_crc_match_modbus_rtu_single_coil(self):
        self.assertEqual(coil_frame(1, 1, True).hex(), '01050000ff008c3a')
        self.assertEqual(coil_frame(1, 2, False).hex(), '0105000100009c0a')

    def test_unique_slots_permissions_and_framing(self):
        board = config('COM12', 1)
        second = config('com12', 2, allow_agent=True)
        book = HardwareBook({'boards': {'A': board, 'B': second}})
        self.assertFalse(book.available('A', 'agent')['actions'])
        self.assertEqual(book.available('B', 'agent')['providers']['power-on'], 'serial-relay')
        for key, obj in [('slot', 1), ('slot', 0), ('unit', 0), ('serial', {'baud': 19200}),
                         ('actions', {'reset': 'toggle'})]:
            with self.subTest(key=key, obj=obj), self.assertRaises(ValueError):
                changed = {'control': dict(second['control'], **{key: obj})}
                HardwareBook({'boards': {'A': board, 'B': changed}})

    def test_windows_com_uses_one_pyserial_handle_for_the_configured_slot(self):
        book = HardwareBook({'boards': {'A': config('COM12', 1)}})
        device = SimpleNamespace(manager=SimpleNamespace(hardware=book, devices={}, lock=threading.RLock()))
        com = MagicMock()
        serial = MagicMock()
        serial.Serial.return_value.__enter__.return_value = com
        com.write.side_effect = len
        frame = coil_frame(1, 1, True)
        com.read.side_effect = [frame[:3], frame[3:]]
        events = []
        with (patch.dict(sys.modules, serial=serial), patch('decklab_core.serial_relay.os.name', 'nt'),
              patch('decklab_core.serial_relay_native.bundled_gateway', return_value=None)):
            result = book.command('A', 'power-on', 'web').bind(device).run(lambda: None, outcome=events.append)
        serial.Serial.assert_called_once()
        self.assertEqual(serial.Serial.call_args.args, ('COM12',))
        self.assertEqual(serial.Serial.call_args.kwargs['baudrate'], 9600)
        com.write.assert_called_once_with(frame)
        self.assertEqual(events, ['issued', 'acknowledged'])
        self.assertEqual(result['slot'], 1)


@unittest.skipUnless(sys.platform.startswith('linux'), 'Linux pseudo-terminal fixture')
class SimulatedRelayTests(unittest.TestCase):
    def setUp(self):
        self.master, self.slave = os.openpty()
        self.addCleanup(os.close, self.master)
        self.addCleanup(os.close, self.slave)
        self.port = os.ttyname(self.slave)
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.alias = Path(tmp.name) / 'control-port'
        self.alias.symlink_to(self.port)
        book = HardwareBook({'boards': {'A': config(self.port, 1, timeout=1), 'B': config(str(self.alias), 2, timeout=1)}})
        self.manager = SimpleNamespace(hardware=book, devices={}, lock=threading.RLock())
        self.device = SimpleNamespace(manager=self.manager)

    def invoke(self, board, events):
        command = self.manager.hardware.command(board, 'power-on', 'web')
        return command.bind(self.device).run(lambda: None, outcome=events.append)

    def receive_frame(self):
        data = b''
        while len(data) < 8:
            self.assertTrue(select.select([self.master], [], [], 2)[0], 'controller received no frame')
            data += os.read(self.master, 8 - len(data))
        return data

    def test_two_slots_share_one_port_even_through_an_alias(self):
        with ThreadPoolExecutor(max_workers=2) as jobs:
            events = []
            first = jobs.submit(self.invoke, 'A', events)
            frame = self.receive_frame()
            self.assertEqual(frame, coil_frame(1, 1, True))
            next_events = []
            second = jobs.submit(self.invoke, 'B', next_events)
            self.assertFalse(select.select([self.master], [], [], .15)[0])
            # The controller may send a partial receipt.
            os.write(self.master, frame[:3])
            os.write(self.master, frame[3:])
            self.assertEqual(first.result(2)['slot'], 1)
            frame = self.receive_frame()
            self.assertEqual(frame, coil_frame(1, 2, True))
            os.write(self.master, frame)
            self.assertEqual(second.result(2)['slot'], 2)
            self.assertEqual(events, ['issued', 'acknowledged'])
            self.assertEqual(next_events, events)

    def test_lost_or_incorrect_response_is_unknown_and_is_not_retried(self):
        with ThreadPoolExecutor(max_workers=1) as jobs:
            for wrong in (False, True):
                events = []
                future = jobs.submit(self.invoke, 'A', events)
                frame = self.receive_frame()
                if wrong:
                    os.write(self.master, frame[:-1] + bytes([frame[-1] ^ 1]))
                with self.assertRaisesRegex(TaskError, 'outcome unknown'):
                    future.result(2)
                self.assertEqual(events, ['issued', 'unknown'])
                self.assertFalse(select.select([self.master], [], [], .05)[0])

    def test_dedicated_port_is_ignored_by_capture_and_rejected_if_still_active(self):
        manager = Manager(hardware=self.manager.hardware)
        self.addCleanup(manager.close)
        info = os.stat(self.port)
        entries = {'alias': (str(self.alias), (info.st_dev, info.st_ino, info.st_rdev))}
        with patch.object(manager, '_discover', return_value=entries), patch.object(manager, '_capture') as capture:
            self.assertEqual(manager.scan(), {})
            capture.assert_not_called()
        self.manager.devices['board-uart'] = SimpleNamespace(present=True, fd=None, dev=str(self.alias))
        events = []
        with patch('decklab_core.serial_relay._port_io') as io, self.assertRaisesRegex(TaskError, 'terminal capture'):
            self.invoke('A', events)
        io.assert_not_called()
        self.assertEqual(events, [])

    def test_two_boards_cannot_claim_same_physical_slot_by_alias(self):
        with self.assertRaisesRegex(ValueError, 'already bound'):
            HardwareBook({'boards': {'A': config(self.port, 1), 'B': config(str(self.alias), 1)}})

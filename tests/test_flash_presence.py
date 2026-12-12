"""USB observations annotate a board without creating a live UART."""
import json
import tempfile
import time
import unittest
from unittest.mock import patch

from decklab_core.devices import Manager
from decklab_core.storage import Store
from decklab_core.usb_topology import device_wiring


class FlashPresenceTests(unittest.TestCase):
    def test_recent_usb_presence_expires_without_changing_serial_liveness(self):
        with tempfile.TemporaryDirectory() as directory:
            store = Store(':memory:')
            self.addCleanup(store.close)
            store.bind({'serial': 'USB-BOARD-123', 'serial_source': 'fastboot'}, '', '', 'usb-board')
            manager = Manager(store, artifact_dir=directory)
            self.addCleanup(manager.close)
            with store.lock, store.db:
                store.db.execute('INSERT INTO flash_targets VALUES(?,?,?,?,?,?)',
                    ('a' * 24, 'b' * 24, 'USB-BOARD-123', json.dumps({'mode': 'loader'}), time.time(), 1))
            manager.refresh_flash_presence()
            device = manager.resolve('usb-board')
            snapshot = device.snapshot()
            self.assertTrue(snapshot['flash_connected'])
            self.assertEqual(snapshot['flash_mode'], 'loader')
            self.assertEqual(snapshot['flash_mode_current'], 'loader')
            self.assertFalse(snapshot['alive'])
            self.assertEqual(snapshot['state'], 'offline')
            self.assertIsNone(device.fd)
            self.assertNotIn('a' * 24, json.dumps(snapshot))
            with store.lock, store.db:
                store.db.execute('UPDATE flash_targets SET seen=?', (time.time() - 30,))
            manager.refresh_flash_presence()
            snapshot = manager.resolve('usb-board').snapshot()
            self.assertFalse(snapshot['flash_connected'])
            self.assertGreater(snapshot['flash_last_seen'], 0)
            self.assertEqual((snapshot['flash_mode'], snapshot['flash_mode_current']), ('loader', ''))
            self.assertFalse(snapshot['alive'])

            with store.lock, store.db:
                store.db.execute('UPDATE flash_targets SET seen=?,document=?', (time.time(), json.dumps({'mode': 'bootrom'})))
            manager.refresh_flash_presence()
            self.assertEqual(manager.resolve('usb-board').snapshot()['flash_mode_current'], 'bootrom')

    def test_wiring_uses_current_enumeration_and_never_labels_another_board_at_same_port(self):
        with tempfile.TemporaryDirectory() as directory:
            store = Store(':memory:')
            self.addCleanup(store.close)
            store.bind({'serial': 'USB-BOARD-123', 'serial_source': 'fastboot'}, '', '', 'usb-board')
            manager = Manager(store, artifact_dir=directory)
            self.addCleanup(manager.close)
            selector = {'port_path': [2, 3, 4], 'usb_address': 40, 'vendor_id': 0x361c, 'product_id': 0x0001}
            document = {'mode': 'loader', 'device': selector}
            with store.lock, store.db:
                store.db.execute('INSERT INTO flash_targets VALUES(?,?,?,?,?,?)',
                    ('c' * 24, 'd' * 24, 'USB-BOARD-123', json.dumps(document), time.time(), 1))
            with patch('decklab_core.devices.sys.platform', 'linux'), \
                 patch('decklab_core.usb_topology.usb_device', return_value={
                     'generation': (1, 40, 0x361c, 0x0001), 'speed_mbps': 5000}) as usb:
                manager.refresh_flash_presence()
                device = manager.resolve('usb-board')
                row = device_wiring(manager, device, device.snapshot())['flash']
                self.assertEqual((row['state'], row['path'], row['speed_mbps']), ('verified', '2-3.4', 5000))
                self.assertTrue(row['current'])
                usb.return_value['generation'] = (2, 41, 0x361c, 0x0001)
                manager.refresh_flash_presence()
                device = manager.resolve('usb-board')
                row = device_wiring(manager, device, device.snapshot())['flash']
                self.assertEqual((row['state'], row['path']), ('last_verified', '2-3.4'))
                self.assertNotIn('speed_mbps', row)
                self.assertFalse(row['current'])
                self.assertEqual(device.snapshot()['flash_mode_current'], '')

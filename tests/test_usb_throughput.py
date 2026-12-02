from collections import defaultdict
from pathlib import Path
import struct
import sys
import unittest
from unittest.mock import Mock, patch

from decklab_core import usb_throughput


@unittest.skipUnless(sys.platform == 'linux', 'Linux usbmon')
class UsbThroughputTests(unittest.TestCase):
    def test_completion_counts_once_and_separates_directions(self):
        from tools.usb_throughput_sample import count_completion

        counts = defaultdict(lambda: [0, 0])
        header = bytearray(48)
        for event, endpoint, status, length in (
                ('S', 0x01, 0, 512), ('C', 0x01, 0, 512), ('C', 0x82, 0, 256), ('C', 0x82, -32, 1024)):
            struct.pack_into('=BBBBH', header, 8, ord(event), 3, endpoint, 7, 2)
            struct.pack_into('=iI', header, 28, status, length)
            count_completion(header, counts)
        self.assertEqual(dict(counts), {'2:7': [512, 256]})

    def test_sampling_rejects_reenumerated_ports_and_preserves_idle_rows(self):
        generations = {'2-3': (11, 7, 1, 1), '2-4': (12, 8, 1, 1), '2-5': (13, 9, 1, 1)}
        observed = generations.copy()
        def capture():
            observed['2-4'] = (99, 8, 1, 1)
            return {'seconds': 1.25, 'counts': {'2:7': [1000, 500], '2:8': [500, 0]}, 'dropped': 0}

        fs = Mock()
        fs.iterdir.return_value = list(map(Path, generations))
        with patch.object(usb_throughput.usb_topology, 'USB_DEVICES', fs), \
                patch.object(usb_throughput.usb_topology, 'usb_device',
                             side_effect=lambda path: {'generation': observed[path]}), \
                patch.object(usb_throughput, 'read_sample', side_effect=capture):
            self.assertEqual(usb_throughput.collect(), {'available': True, 'dropped': 0, 'devices': {
                '2-3': {'instance': '11:7', 'tx_bytes_per_second': 800, 'rx_bytes_per_second': 400},
                '2-5': {'instance': '13:9', 'tx_bytes_per_second': 0, 'rx_bytes_per_second': 0}}})

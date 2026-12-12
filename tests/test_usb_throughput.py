from pathlib import Path
import sys
import unittest
from unittest.mock import Mock, patch

from decklab_core import usb_throughput


@unittest.skipUnless(sys.platform == 'linux', 'Linux usbmon')
class UsbThroughputTests(unittest.TestCase):
    def test_socket_runs_the_installed_native_sampler(self):
        root = Path(__file__).resolve().parents[1]
        unit = (root / 'packaging/decklab-usb-throughput@.service').read_text().splitlines()
        self.assertEqual([line for line in unit if line.startswith('ExecStart=')],
                         ['ExecStart=/usr/lib/decklab/decklab-mcp-gateway station-usb-throughput'])
        for line in ('RuntimeMaxSec=4', 'StandardOutput=socket', 'CapabilityBoundingSet=',
                     'NoNewPrivileges=yes', 'RestrictAddressFamilies=AF_UNIX'):
            self.assertIn(line, unit)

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

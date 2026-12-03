import struct
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from decklab_core.windows_usb_topology import connection_protocol, connection_speed, flash_matches, read_inventory, usb_tree
from decklab_core.windows_usb_throughput import Sample


class WindowsUsbTopologyTests(unittest.TestCase):
    def test_negotiated_speed_and_bound_for_superspeed_plus(self):
        self.assertEqual(connection_speed(1, b''), (12, ''))
        self.assertEqual(connection_speed(2, struct.pack('<4I', 1, 16, 4, 2)), (480, ''))
        self.assertEqual(connection_speed(2, struct.pack('<4I', 1, 16, 4, 1)), (5000, ''))
        self.assertEqual(connection_speed(2, struct.pack('<4I', 1, 16, 4, 5)), (10000, '≥10 Gb/s'))

    def test_port_protocol_is_independent_of_the_connected_device(self):
        usb2 = struct.pack('<4I', 1, 16, 3, 0)
        self.assertEqual(connection_speed(1, usb2), (12, ''))
        self.assertEqual(connection_protocol(usb2), 480)
        self.assertEqual(connection_protocol(struct.pack('<4I', 1, 16, 4, 0)), 5000)
        self.assertIsNone(connection_protocol(b''))

    def test_physical_tree_associates_com_with_board_and_connector(self):
        node = {'path':'2-6', 'connector':'1-3', 'bindings':[], 'children':[], 'hub_ports':0, 'speed_mbps':12}
        device = SimpleNamespace(present=True, flash_wiring={},
                                 snapshot=lambda: {'serial':'EXAMPLE-SN', 'key':'pico', 'label':'Pico',
                                                   'alive': True, 'dev':'COM3', 'connection_id':'c1'})
        manager = SimpleNamespace(refresh_flash_presence=lambda: None, all_devices=lambda: [device])
        with patch('decklab_core.windows_usb_topology.read_inventory',
                   return_value=([{'bus':2, 'children':[node]}], {'2-6':(node,'')}, {'COM3':node}, {})), \
                patch('decklab_core.windows_usb_topology.bind_debug'):
            tree = usb_tree(manager)
        self.assertEqual(tree['platform'], 'windows')
        self.assertEqual(tree['physical'], [{'kind':'direct_serial', 'connector':'1-3', 'paths':['2-6']}])
        self.assertEqual(node['bindings'], [{'kind':'serial', 'key':'pico', 'label':'Pico', 'serial':'EXAMPLE-SN',
                                             'state':'identified', 'device':'COM3'}])

    def test_native_inventory_uses_shared_nodes_for_usb_and_com_bindings(self):
        rows = {'buses': [{'bus': 2, 'driver': 'Controller', 'hub_ports': 6}],
                'devices': [{'path': '2-6', 'serial': 'HUB', 'hub_ports': 3},
                            {'path': '2-6.1', 'serial': 'ADAPTER', 'instance': 'replacement'}],
                'serial_ports': {'COM3': '2-6.1'}, 'controllers': {'2': 'controller-id'},
                'port_protocols': {'2-6': 5000, '2-6.1': 480}}
        with patch('decklab_core.windows_usb_topology.uart_native.native_windows_usb', return_value=rows) as native, \
                patch('decklab_core.windows_usb_topology.WindowsUsb', side_effect=AssertionError('legacy inventory')):
            protocols = {}
            buses, nodes, ports, controllers = read_inventory(port_protocols=protocols)
            native.assert_called_once_with(include_protocols=True)
            child = buses[0]['children'][0]['children'][0]
            self.assertIs(ports['COM3'], child)
            self.assertIs(nodes['2-6.1'][0], child)
            self.assertEqual(nodes['2-6.1'][1], 'ADAPTER')
            self.assertEqual(child['instance'], 'replacement')
            self.assertNotIn('serial', child)
            self.assertEqual(protocols, rows['port_protocols'])
            self.assertEqual(controllers, {2: 'controller-id'})
            self.assertEqual(rows['devices'][1]['serial'], 'ADAPTER')
            rows['serial_ports']['COM3'] = '2-6.3'
            with self.assertRaises(OSError):
                read_inventory()

    def test_fastboot_selector_compares_usb_address_and_port_path(self):
        node = {'path':'2-6.1', 'device_number':17, 'usb_id':'361c:0001'}
        selector = {'port_path':[3,6,1], 'usb_address':17, 'vendor_id':0x361C, 'product_id':1, 'usb_serial':'ABC'}
        self.assertTrue(flash_matches(node, 'ABC', selector))
        self.assertFalse(flash_matches(node, 'OTHER', selector))
        self.assertFalse(flash_matches(node, 'ABC', dict(selector, usb_address=18)))

    def test_ucx_completion_counts_and_maps_the_controller_as_well_as_port(self):
        sample = Sample()
        for handle, pnp in ((1, 'PCI#FIXTURE#A'), (2, 'PCI#FIXTURE#B')):
            sample.add(3, 0, struct.pack('<Q7I', handle, *([0] * 7)) + b'\0\0\0' + pnp.encode('utf-16le') + b'\0\0')
            sample.add(5, 0, struct.pack('<3Q8I', handle, 1, handle + 10, 3, 1, 6, 0, 0, 0, 0, 0))
        event = bytearray(172)
        struct.pack_into('<QQ', event, 0, 2, 12)
        for status, direction, count in ((0, 0, 500), (0, 1, 900), (1, 0, 1000)):
            struct.pack_into('<I', event, 44, status)
            struct.pack_into('<II', event, 72, direction, count)
            sample.add(27, 1, event)
        before = {'1-6':'a', '2-6':'b', '2-7':'c'}
        pnp = {1:'PCI\\FIXTURE\\A', 2:'PCI\\FIXTURE\\B'}
        rates = sample.rates(before, before, pnp, 1)
        self.assertEqual(rates['1-6'], {'instance':'a','tx_bytes_per_second':0,'rx_bytes_per_second':0})
        self.assertEqual(rates['2-6'], {'instance':'b','tx_bytes_per_second':500,'rx_bytes_per_second':900})
        self.assertEqual(rates['2-7'], {'instance':'c','supported':False})
        self.assertNotIn('2-6', sample.rates(before, dict(before, **{'2-6':'replug'}), pnp, 1))

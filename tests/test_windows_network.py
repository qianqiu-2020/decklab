"""Active Windows IPv4 and IPv6 links remain available to local sharing and TLS."""
import ctypes as c
import ipaddress
import struct
import unittest
from unittest import mock

from decklab_core import windows_network


class WindowsAddressTests(unittest.TestCase):
    def test_multiple_addresses_skip_disconnected_and_truncated_sockaddr(self):
        buffers = []
        values = (('192.0.2.10', 0), ('2001:db8::1', 0), ('fe80::1', 7),
                  ('192.0.2.99', 0), ('192.0.2.70', 0))
        entries = (windows_network._Unicast * len(values))()
        for index, (text, scope) in enumerate(values):
            ip = ipaddress.ip_address(text)
            if ip.version == 4:
                sockaddr = struct.pack('<H', 2) + bytes(2) + ip.packed + bytes(8)
            else:
                sockaddr = struct.pack('<H', 23) + bytes(6) + ip.packed + struct.pack('<I', scope)
            buffers.append(c.create_string_buffer(sockaddr))
            entries[index].sockaddr = c.addressof(buffers[-1])
            entries[index].sockaddr_length = len(sockaddr)
            if index in (1, 2, 3):
                entries[index - 1].next = c.pointer(entries[index])
        entries[3].sockaddr_length = 4
        adapters = (windows_network._Adapter * 2)()
        for adapter in adapters:
            adapter.length = c.sizeof(windows_network._Adapter)
        adapters[0].next = c.pointer(adapters[1])
        adapters[0].unicast, adapters[1].unicast = c.pointer(entries[0]), c.pointer(entries[4])
        adapters[0].status, adapters[1].status = 1, 2
        self.assertEqual(windows_network._unicast_addresses(c.pointer(adapters[0])),
                         {'192.0.2.10', '2001:db8::1', 'fe80::1%7'})

    def test_retry_if_network_changes_then_report_empty_table(self):
        sizes = []
        def enumerate_addresses(_family, _flags, _reserved, _first, size):
            ptr = c.cast(size, c.POINTER(c.c_uint32))
            sizes.append(ptr[0])
            ptr[0] = 32768
            return 111 if len(sizes) == 1 else 232
        dll = mock.Mock()
        dll.GetAdaptersAddresses.side_effect = enumerate_addresses
        with mock.patch.object(c, 'WinDLL', return_value=dll, create=True):
            self.assertEqual(windows_network.interface_addresses(), set())
        self.assertEqual(sizes, [15360, 32768])

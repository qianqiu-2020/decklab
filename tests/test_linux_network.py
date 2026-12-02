"""Linux installs enumerate local addresses without iproute2."""
import json
from pathlib import Path
import unittest
from unittest import mock

from decklab_core import network


class LinuxNetworkTests(unittest.TestCase):
    def setUp(self):
        network._interface_addresses.cache_clear()
        self.addCleanup(network._interface_addresses.cache_clear)
        platform = mock.patch.object(network.sys, 'platform', 'linux')
        platform.start()
        self.addCleanup(platform.stop)

    def test_installed_gateway_does_not_require_ip_command(self):
        gateway = Path('/opt/example/decklab-mcp-gateway')
        with (mock.patch.object(network, 'bundled_gateway', return_value=gateway),
              mock.patch.object(network.subprocess, 'check_output', return_value=b'["192.0.2.1","2001:db8::1"]') as call):
            self.assertEqual(network.lan_hosts(), ['192.0.2.1', '2001:db8::1'])
            call.assert_called_once_with([gateway, 'interface-addresses'], timeout=2)

    def test_source_fallback_accepts_empty_objects_from_ip_show_up(self):
        snapshot = [{}, {'ifname': 'br-test', 'addr_info': [{'scope': 'global', 'local': '192.0.2.8'}]},
                    {'ifname': 'tailscale0', 'linkinfo': {'info_kind': 'tun'},
                     'addr_info': [{'scope': 'global', 'local': '2001:db8::1'}]}]
        with (mock.patch.object(network, 'bundled_gateway', return_value=None),
              mock.patch.object(network.subprocess, 'check_output', return_value=json.dumps(snapshot)) as call):
            self.assertEqual(network.lan_hosts(), ['2001:db8::1'])
            call.assert_called_once_with(['ip', '-j', '-d', 'address', 'show', 'up'], timeout=2)

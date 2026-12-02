"""Parity and end-to-end checks for the lightweight MCP transport. No board access."""
import asyncio
import json
import os
import socket
import ssl
from pathlib import Path
import tempfile
import unittest
from unittest import mock
from urllib.error import HTTPError
from urllib.request import Request, urlopen

import decklab_mcp as mcp
from decklab_core.mcp_host import MCPHost
from decklab_core.native_mcp import ToolRegistry
from test_connection_access import api_request, protected_connection


class RegistryTests(unittest.TestCase):
    def test_shared_tools_authorization_and_image_results(self):
        adapter = mcp.Adapter(mcp.Settings())
        registry = ToolRegistry(adapter)
        token = 'Bearer decklab-ag-' + 'a' * 24
        with self.assertRaises(mcp.ClientError):
            registry.call('set_log_alias', {}, token, owner=False)
        with mock.patch.object(adapter, 'visual_case_replay', return_value={'frame': '1', 'png_base64': 'YWJj'}):
            result = registry.call('get_visual_case_replay', {'run_id': 'r', 'case_id': 'c'}, token, owner=False)
            self.assertEqual(result['content'][1], {'type': 'image', 'data': 'YWJj', 'mime_type': 'image/png'})
            self.assertIn('"frame": "1"', result['content'][0]['text'])
        self.assertFalse(mcp.MCP_OWNER.get())

    @unittest.skipUnless(mcp.MCPServer, 'official reference SDK not installed')
    def test_all_schemas_descriptions_and_annotations_match_reference(self):
        settings = mcp.Settings()
        marker = mcp.MCP_OWNER.set(True)
        try:
            sdk = asyncio.run(mcp.create_server(settings).list_tools())
        finally:
            mcp.MCP_OWNER.reset(marker)
        expected = {t.name: t.model_dump(exclude_none=True, by_alias=True) for t in sdk}
        actual = ToolRegistry(mcp.Adapter(settings)).tools
        self.assertEqual({t['name']: t for t in actual}, expected)


BINARY = os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY', '')
if not BINARY:
    BINARY = str(Path(__file__).resolve().parents[1] / 'build' /
                 ('decklab-mcp-gateway.exe' if os.name == 'nt' else 'decklab-mcp-gateway'))


@unittest.skipUnless(Path(BINARY).is_file(), 'native MCP gateway not built')
class InstalledGatewayTests(unittest.TestCase):
    def test_authenticated_public_operations_and_restart(self):
        with tempfile.TemporaryDirectory() as base, mock.patch('decklab_core.mcp_host.BASE', base), \
                mock.patch.object(MCPHost, '_native_gateway', return_value=Path(BINARY)), \
                protected_connection() as fixture, MCPHost(fixture.url) as host:
            fixture.control.mcp_host = host
            self.assertTrue(host.snapshot()['mcp_enabled'], host.snapshot())
            def rpc(method, **params):
                status, response = api_request(fixture.url, '/mcp', fixture.token, payload={
                    'jsonrpc': '2.0', 'id': 1, 'method': method, 'params': params},
                    headers={'MCP-Protocol-Version': '2025-11-25',
                             'Accept': 'application/json, text/event-stream'})
                self.assertEqual(status, 200)
                return response['result']

            with self.assertRaises(HTTPError) as denied:
                with urlopen(Request('http://%s:%d/mcp' % host.target, headers={
                        'Authorization': 'Bearer ' + fixture.token, 'X-DeckLab-Mcp-Owner': '1'})):
                    pass
            self.assertEqual(denied.exception.code, 401)
            tools = {item['name'] for item in rpc('tools/list')['tools']}
            self.assertEqual(tools, set(host._bridge.server.registry.functions) - mcp.OWNER_TOOLS)
            listed = rpc('tools/call', name='list_devices', arguments={})['structuredContent']
            selected, = listed['devices']
            invalid = rpc('tools/call', name='send_input', arguments={'device': selected['key'], 'data': 42})
            self.assertTrue(invalid['isError'])
            fixture.send.assert_not_called()
            sent = rpc('tools/call', name='send_input', arguments={'device': selected['key'],
                'data': 'help', 'connection_id': selected['connection_id'], 'enter': True})
            self.assertFalse(sent.get('isError'))
            fixture.send.assert_called_once_with('help\r')
            host.process.kill()
            host.process.wait(timeout=5)
            self.assertIn('tools', rpc('tools/list'))
            fixture.send.assert_called_once_with('help\r')
            fixture.grant_store.revoke(fixture.grant['id'])
            status, _ = api_request(fixture.url, '/mcp', fixture.token,
                                    payload={'jsonrpc': '2.0', 'id': 5, 'method': 'tools/list'})
            self.assertEqual(status, 401)

    def test_https_owner_and_scoped_tool_visibility(self):
        from decklab_core.web_tls import https_listener

        with tempfile.TemporaryDirectory() as base, mock.patch('decklab_core.mcp_host.BASE', base), \
                mock.patch.object(MCPHost, '_native_gateway', return_value=Path(BINARY)), \
                protected_connection() as fixture, MCPHost(fixture.url) as host:
            fixture.control.mcp_host = host
            with socket.socket() as free:
                free.bind(('127.0.0.1', 0))
                port = free.getsockname()[1]
            with mock.patch.dict(os.environ, DECKLAB_HTTPS_PORT=str(port), DECKLAB_HTTPS_KEY='', DECKLAB_HTTPS_CERT=''), \
                    https_listener(fixture.control, base):
                trust = ssl.create_default_context(cadata=fixture.control.https_ca)
                def rpc(token, method, params):
                    data = json.dumps({'jsonrpc': '2.0', 'id': 2, 'method': method, 'params': params}).encode()
                    request = Request('https://127.0.0.1:%d/mcp' % port, data, headers={
                        'Content-Type': 'application/json', 'Authorization': 'Bearer ' + token,
                        'Accept': 'application/json, text/event-stream', 'MCP-Protocol-Version': '2025-11-25',
                        'X-DeckLab-MCP-Owner': '1'})
                    with urlopen(request, context=trust, timeout=3) as response:
                        return json.load(response)
                owner = rpc(fixture.owner_token, 'tools/list', {})['result']['tools']
                self.assertEqual({t['name'] for t in owner}, set(host._bridge.server.registry.functions))
                scoped = rpc(fixture.token, 'tools/list', {})['result']['tools']
                self.assertFalse({t['name'] for t in scoped} & mcp.OWNER_TOOLS)
                params = {'name': 'get_usb_diagnostics', 'arguments': {'view': 'topology'}}
                with mock.patch('decklab_core.usb_topology.usb_tree', return_value={'buses': []}) as sample:
                    result = rpc(fixture.owner_token, 'tools/call', params)['result']
                    self.assertEqual(result['structuredContent'], {'buses': []})
                    sample.assert_called_once()
                    self.assertIn('error', rpc(fixture.token, 'tools/call', params))
                    sample.assert_called_once()


if __name__ == '__main__':
    unittest.main()

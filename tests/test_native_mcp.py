"""Parity and end-to-end checks for the lightweight MCP transport. No board access."""
import asyncio
import base64
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
import hashlib
import json
import os
import socket
import ssl
import sys
from pathlib import Path
import tempfile
import threading
import time
import unittest
from unittest import mock
from urllib.error import HTTPError
from urllib.request import Request, urlopen

import decklab_mcp as mcp
from decklab_core.mcp_host import MCPHost
from decklab_core.native_mcp import PipeToolBridge, ToolRegistry
from test_connection_access import api_request, protected_connection


class RegistryTests(unittest.TestCase):
    def test_power_task_schema_covers_the_station_power_and_boot_actions(self):
        from decklab_core.api_contract import BOARD_POWER_ACTIONS

        registry = ToolRegistry(mcp.Adapter(mcp.Settings()))
        tool = next(item for item in registry.tools if item['name'] == 'start_task')
        properties = tool['inputSchema']['properties']
        self.assertEqual({kind for kind in properties['kind']['enum'] if kind.startswith('hardware-')},
                         {'hardware-' + action for action in BOARD_POWER_ACTIONS})
        self.assertIn('wiring_revision', properties)

    def test_mcp_owner_can_save_input_limits_for_a_custom_graphical_case(self):
        adapter = mcp.Adapter(mcp.Settings())
        registry = ToolRegistry(adapter)
        arguments = {'title': 'Menu', 'steps': 'Click once', 'assertion': 'Menu visible',
                     'case_id': 'CASE-FIXTURE', 'version': 2, 'input_limits': {'click_desktop': 1}}
        with mock.patch.object(adapter, 'client') as client:
            with self.assertRaises(mcp.ClientError):
                registry.call('save_visual_case', arguments, 'Bearer fixture-owner', owner=False)
            client.assert_not_called()
            client.return_value.request.return_value = {'ok': True}
            registry.call('save_visual_case', arguments, 'Bearer fixture-owner', owner=True)
            client.return_value.request.assert_called_once_with('/api/visual-case-definition',
                                                                 payload={'action': 'save', **arguments})

    def test_remote_desktop_tools_forward_only_fields_for_the_selected_action(self):
        adapter = mcp.Adapter(mcp.Settings())
        registry = ToolRegistry(adapter)
        token = 'decklab-ag-' + 'a' * 24
        arguments = {'device': 'fixture', 'sid': 'session', 'frame_id': 'frame', 'request_id': 'request',
                     'x': 3, 'y': 5, 'end_x': 8, 'end_y': 13, 'button': 'right',
                     'steps': -3, 'keys': ['Escape'], 'text': 'example'}
        expected = {'click': {'x': 3, 'y': 5, 'button': 'right'},
                    'drag': {'x': 3, 'y': 5, 'end_x': 8, 'end_y': 13, 'button': 'right'},
                    'scroll': {'x': 3, 'y': 5, 'steps': -3},
                    'key': {'keys': ['Escape']}, 'text': {'text': 'example'}}
        for action, fields in expected.items():
            with self.subTest(action=action), mock.patch.object(adapter, 'desktop_input',
                                                                return_value={'task': {}}) as submit:
                registry.call('desktop_input', {**arguments, 'action': action}, 'Bearer ' + token, owner=False)
                submit.assert_called_once_with(device='fixture', sid='session', frame_id='frame', request_id='request',
                                               action=action, parameters=fields, screenshot=True, token=token)

    def test_shared_tools_authorization_and_image_results(self):
        adapter = mcp.Adapter(mcp.Settings())
        registry = ToolRegistry(adapter)
        token = 'Bearer decklab-ag-' + 'a' * 24
        with self.assertRaises(mcp.ClientError):
            registry.call('set_log_alias', {}, token, owner=False)
        with mock.patch.object(adapter, 'visual_case_replay', return_value={'frame': '1', 'png_base64': 'YWJj'}):
            result = registry.call('get_visual_case_replay', {'run_id': 'r', 'case_id': 'c'}, token, owner=False)
            self.assertEqual(result['content'][1], {'type': 'image', 'data': 'YWJj', 'mimeType': 'image/png'})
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
    def test_boot_comparison_reuses_web_result_and_respects_board_scope(self):
        from test_flash_discovery_integration import automatic_flashing

        baseline = {'id': 'before', 'size': 16, 'parts': []}
        changed = {'id': 'after', 'size': 16, 'parts': []}
        gateway = Path(BINARY)
        with (
            tempfile.TemporaryDirectory() as base,
            mock.patch('decklab_core.mcp_host.BASE', base),
            automatic_flashing([('ARCHIVE-A', 'archive-a'), ('ARCHIVE-B', 'archive-b')]) as fixture,
            MCPHost(fixture.url, demo_gateway=gateway) as host,
            mock.patch('decklab_core.device.Device.boot_epochs', return_value=[baseline, changed]),
            mock.patch('decklab_core.web.read_epoch', side_effect=[b'U-Boot\nready\n', b'U-Boot\nfailed\n'] * 3) as read,
        ):
            fixture.control.mcp_host = host
            token, _ = fixture.grants.issue('device', serial='ARCHIVE-A')
            all_devices, _ = fixture.grants.issue('all')
            arguments = {'baseline_device': 'archive-a', 'baseline_boot': 'before',
                         'target_device': 'archive-a', 'target_boot': 'after'}

            def compare(credential, **changes):
                status, reply = api_request(fixture.url, '/mcp', credential, payload={
                    'jsonrpc': '2.0', 'id': 1, 'method': 'tools/call',
                    'params': {'name': 'compare_boots', 'arguments': dict(arguments, **changes)}},
                    headers={'Accept': 'application/json, text/event-stream', 'MCP-Protocol-Version': '2025-11-25'})
                self.assertEqual(status, 200, reply)
                return reply['result']

            status, web = api_request(fixture.url, '/api/boot-compare', token, query={
                'left_key': 'archive-a', 'left_serial': 'ARCHIVE-A', 'left_id': 'before',
                'right_key': 'archive-a', 'right_serial': 'ARCHIVE-A', 'right_id': 'after'})
            self.assertEqual(status, 200, web)
            self.assertEqual(compare(token)['structuredContent'], web)
            self.assertEqual(web['counts']['changed'], 1)
            read.reset_mock()
            self.assertTrue(compare(token, target_device='archive-b')['isError'])
            read.assert_not_called()
            self.assertEqual(compare(all_devices, target_device='archive-b')['structuredContent']['right']['serial'],
                             'ARCHIVE-B')

    def test_private_pipe_keeps_parallel_calls_and_their_results_separate(self):
        gateway = Path(BINARY)
        if not MCPHost._tool_pipe_supported(gateway):
            self.skipTest('installed gateway uses the legacy loopback tool adapter')
        slow_started, unblock = threading.Event(), threading.Event()

        def devices(_adapter, token=None):
            self.assertIsNotNone(token)
            return {'sequence': 2**63 - 1}

        def replay(_adapter, **_):
            slow_started.set()
            if not unblock.wait(10):
                raise TimeoutError()
            return {'frame': {'id': 'fixture-frame', 'width': 1, 'height': 1},
                    'png_base64': 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a31sAAAAASUVORK5CYII='}

        with tempfile.TemporaryDirectory() as base, mock.patch('decklab_core.mcp_host.BASE', base), \
                protected_connection() as fixture, MCPHost(fixture.url, demo_gateway=gateway) as host, \
                mock.patch.object(mcp.Adapter, 'devices', devices), mock.patch.object(mcp.Adapter, 'visual_case_replay', replay), \
                ThreadPoolExecutor(max_workers=2) as pool:
            fixture.control.mcp_host = host
            self.assertIsInstance(host._bridge, PipeToolBridge)
            self.assertTrue(host.snapshot()['mcp_enabled'], host.snapshot())

            def call_tool(name, arguments):
                status, reply = api_request(fixture.url, '/mcp', fixture.token, payload={
                    'jsonrpc': '2.0', 'id': 1, 'method': 'tools/call', 'params': {'name': name, 'arguments': arguments}},
                    headers={'Accept': 'application/json, text/event-stream', 'MCP-Protocol-Version': '2025-11-25'})
                self.assertEqual(status, 200)
                return reply['result']

            slow = pool.submit(call_tool, 'get_visual_case_replay', {
                'run_id': 'fixture-run', 'case_id': 'FIXTURE', 'frame_id': 'fixture-frame'})
            try:
                self.assertTrue(slow_started.wait(3))
                fast = pool.submit(call_tool, 'list_devices', {})
                self.assertEqual(fast.result(timeout=3)['structuredContent'], {'sequence': 2**63 - 1})
                self.assertFalse(slow.done())
            finally:
                unblock.set()
            self.assertEqual(slow.result(timeout=3)['content'][1]['mimeType'], 'image/png')

    def test_replay_image_preserves_mime_type_through_go_transport(self):
        image = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a31sAAAAASUVORK5CYII='
        frame = {'id': 'fixture-frame', 'width': 1, 'height': 1}
        result = {'run_id': 'fixture-run', 'case_id': 'FIXTURE', 'frame': frame, 'png_base64': image}
        payload = {'jsonrpc': '2.0', 'id': 1, 'method': 'tools/call', 'params': {
            'name': 'get_visual_case_replay', 'arguments': {
                'run_id': 'fixture-run', 'case_id': 'FIXTURE', 'frame_id': frame['id']}}}
        with tempfile.TemporaryDirectory() as base, mock.patch('decklab_core.mcp_host.BASE', base), \
                protected_connection() as fixture, MCPHost(fixture.url, demo_gateway=Path(BINARY)) as host, \
                mock.patch.object(mcp.Adapter, 'visual_case_replay', return_value=result):
            fixture.control.mcp_host = host
            self.assertTrue(host.snapshot()['mcp_enabled'], host.snapshot())
            status, response = api_request(fixture.url, '/mcp', fixture.token, payload=payload, headers={
                'MCP-Protocol-Version': '2025-11-25', 'Accept': 'application/json, text/event-stream'})
        self.assertEqual(status, 200)
        metadata, picture = response['result']['content']
        self.assertEqual(json.loads(metadata['text'])['frame'], frame)
        self.assertEqual(picture, {'type': 'image', 'data': image, 'mimeType': 'image/png'})

    def test_disconnected_visual_caller_can_read_only_its_original_run(self):
        from http.client import HTTPConnection
        from threading import Event
        from urllib.parse import urlsplit

        from test_flash_discovery_integration import automatic_flashing

        serial, other_serial = 'FIXTURE-VISUAL', 'FIXTURE-OTHER'
        ids = {'chat_id': '1' * 32, 'turn_id': '2' * 32}
        frame = {'id': 'fixture-frame', 'width': 1, 'height': 1}
        image = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a31sAAAAASUVORK5CYII='
        receipt = {'tool': 'click_desktop', 'ok': True, 'outcome': 'acknowledged',
                   'frame_id': frame['id'], 'id': 'fixture-click-receipt', 'input': {'x': 0, 'y': 0}}
        config = ('docker', 'fixture-image', 'fixture-model', 'https://example.test', 'fixture-model-key')
        started, finish = Event(), Event()

        def run(_config, _message, _tools, _assertion, *, on_event, on_frame, **_kwargs):
            self.assertEqual(_tools.desktop.remaining_inputs, {'click_desktop': 1})
            self.assertTrue(on_frame(frame, image))
            on_event(dict(phase='tool-end', tool='capture_desktop', step=0, ok=True,
                          replay_frame=frame['id'], frame=frame))
            on_event(dict(phase='tool-end', step=1, **receipt))
            started.set()
            self.assertTrue(finish.wait(10), 'fixture waited for continuation')
            return {'answer': 'Fixture visible', 'verdict': 'PASS', 'tools': [receipt]}

        headers = {'MCP-Protocol-Version': '2025-11-25', 'Accept': 'application/json, text/event-stream'}

        def request_payload(name, arguments):
            return {'jsonrpc': '2.0', 'id': 1, 'method': 'tools/call',
                    'params': {'name': name, 'arguments': arguments}}

        with (tempfile.TemporaryDirectory() as base,
              mock.patch('decklab_core.mcp_host.BASE', base),
              mock.patch('decklab_core.control_server.BASE', base),
              mock.patch('decklab_core.device_agent.configuration', return_value=config),
              mock.patch('decklab_core.device_agent.runtime_state', return_value='ready') as runtime,
              mock.patch('decklab_core.device_agent.DesktopTurn.open_reserved') as desktop,
              mock.patch('decklab_core.device_agent.DesktopTurn.close', return_value=True),
              mock.patch('decklab_core.device_agent.run', side_effect=run) as runner,
              automatic_flashing([(serial, 'fixture-visual'), (other_serial, 'fixture-other')]) as fixture,
              MCPHost(fixture.url, demo_gateway=Path(BINARY)) as host):
            fixture.control.mcp_host = host
            self.assertTrue(host.snapshot()['mcp_enabled'], host.snapshot())
            device = fixture.manager.resolve('fixture-visual')
            device.present, device.fd = True, 98765
            device.board.attach(device)
            token, grant = fixture.grants.issue('device', serial)
            same_board, _ = fixture.grants.issue('device', serial)
            other_board, _ = fixture.grants.issue('device', other_serial)
            all_boards, _ = fixture.grants.issue('all')

            def call(name, *, caller=token, error=False, **arguments):
                status, reply = api_request(fixture.url, '/mcp', caller, headers=headers,
                                            payload=request_payload(name, arguments))
                self.assertEqual(status, 200)
                result = reply['result']
                self.assertEqual(result.get('isError', False), error, result)
                return result['content']

            def read(**kwargs):
                metadata, = call('get_board_visual_test', **ids, **kwargs)
                return json.loads(metadata['text'])

            try:
                self.assertEqual(api_request(fixture.url, '/api/board-visual-test', token, query=ids)[0], 404)
                call('claim_board', device=device.key)
                arguments = dict(device=device.key, connection_id=device.connection_id,
                                 message='Inspect the fixture', assertion='Fixture is visible', desktop='interact',
                                 chat_id=ids['chat_id'], request_id=ids['turn_id'],
                                 input_limits={'click_desktop': 1})
                call('run_board_visual_test', error=True, **dict(arguments, input_limits={'click_desktop': 0}))
                lost = HTTPConnection(urlsplit(fixture.url).netloc, timeout=5)
                try:
                    lost.request('POST', '/mcp', json.dumps(request_payload('run_board_visual_test', arguments)),
                                 headers={**headers, 'Authorization': 'Bearer ' + token,
                                          'Content-Type': 'application/json'})
                    self.assertTrue(started.wait(5), 'the original invocation reached the visual runner')
                finally:
                    lost.close()
                live = read()
                self.assertEqual(live['serial'], serial)
                self.assertEqual(live['turn']['state'], 'running')
                self.assertEqual(live['turn']['events'][-1]['frame_id'], frame['id'])
                self.assertEqual(live['turn']['events'][-1]['id'], receipt['id'])
                self.assertEqual(live['frames'], {frame['id']: frame})
                self.assertNotIn(token, json.dumps(live))
                self.assertNotIn(config[-1], json.dumps(live))
                self.assertNotIn(grant['actor'], json.dumps(live))
                for denied in (same_board, other_board, all_boards):
                    content = call('get_board_visual_test', caller=denied, error=True, frame_id=frame['id'], **ids)
                    self.assertTrue(all(item['type'] == 'text' and image not in item['text'] for item in content))
                self.assertEqual(api_request(fixture.url, '/api/board-visual-test', fixture.token, query=ids)[0], 403)
                call('get_board_visual_test', error=True, frame_id='missing-frame', **ids)
                finish.set()
                deadline = time.monotonic() + 5
                archived = read()['turn']
                while archived['state'] == 'running' and time.monotonic() < deadline:
                    time.sleep(.05)
                    archived = read()['turn']
                self.assertEqual((archived['state'], archived['verdict']), ('completed', 'PASS'))
                self.assertTrue(archived['desktop_cleanup_confirmed'])

                call('run_board_visual_test', error=True, **arguments)
                runtime.return_value = 'preparing'
                call('run_board_visual_test', error=True, **dict(arguments, assertion='Conflicting assertion'))
                unavailable_turn = '3' * 32
                response, = call('run_board_visual_test', **dict(arguments, request_id=unavailable_turn))
                self.assertEqual(json.loads(response['text'])['runtime_error'], 'preparing')
                unavailable, = call('get_board_visual_test', chat_id=ids['chat_id'], turn_id=unavailable_turn)
                self.assertEqual(json.loads(unavailable['text'])['turn']['verdict'], 'INCONCLUSIVE')
                runner.assert_called_once()
                desktop.assert_called_once()
                call('release_board', device=device.key)
                device.present = False
                with mock.patch.object(fixture.control.RequestHandlerClass, 'agent_socket',
                                       str(Path(base) / 'agent-stopped.sock')):
                    self.assertEqual(read()['turn'], archived)
                    metadata, picture = call('get_board_visual_test', frame_id=frame['id'], **ids)
                self.assertEqual(json.loads(metadata['text'])['frame'], frame)
                self.assertEqual(picture, {'type': 'image', 'data': image, 'mimeType': 'image/png'})
                fixture.grants.revoke(grant['id'])
                self.assertEqual(api_request(fixture.url, '/api/board-visual-test', token, query=ids)[0], 401)
            finally:
                finish.set()
                device.fd, device.present = None, False

    def test_visual_test_returns_full_size_before_and_after_images(self):
        from struct import pack
        import zlib

        from decklab_core.device_agent import SCREEN_LIMIT
        from test_flash_discovery_integration import automatic_flashing

        width, height = 1400, 1120

        def chunk(kind, data):
            return pack('>I', len(data)) + kind + data + pack('>I', zlib.crc32(kind + data))

        def screenshot(frame_id, color):
            scanline = b'\0' + color * width
            png = (b'\x89PNG\r\n\x1a\n'
                   + chunk(b'IHDR', pack('>IIBBBBB', width, height, 8, 2, 0, 0, 0))
                   + chunk(b'IDAT', zlib.compress(scanline * height, level=0))
                   + chunk(b'IEND', b''))
            return {'frame': {'id': frame_id, 'width': width, 'height': height},
                    'png_base64': base64.b64encode(png).decode('ascii')}, hashlib.sha256(png).digest()

        before, before_hash = screenshot('before', b'\x9c\x1d\x57')
        after, after_hash = screenshot('after', b'\x18\x42\xce')
        self.assertLessEqual(len(before['png_base64']), SCREEN_LIMIT)
        self.assertLessEqual(len(after['png_base64']), SCREEN_LIMIT)
        self.assertGreater(len(before['png_base64']) + len(after['png_base64']), 8 << 20)
        receipt = {'tool': 'click_desktop', 'ok': True, 'outcome': 'acknowledged',
                   'frame_id': 'before', 'id': 'fixture-click-receipt', 'input': {'x': 340, 'y': 220}}

        def run(_config, _message, tools, _assertion, **_callbacks):
            tools.desktop.screenshot = before
            tools.desktop.retain_before_input()
            tools.desktop.screenshot = after
            return {'answer': 'Fixture visible', 'verdict': 'PASS', 'tools': [receipt]}

        serial = 'FIXTURE-VISUAL'
        with (tempfile.TemporaryDirectory() as base,
              mock.patch('decklab_core.mcp_host.BASE', base),
              mock.patch('decklab_core.control_server.BASE', base),
              mock.patch('decklab_core.device_agent.configuration', return_value=('fixture',) * 5),
              mock.patch('decklab_core.device_agent.runtime_state', return_value='ready'),
              mock.patch('decklab_core.device_agent.DesktopTurn.open_reserved'),
              mock.patch('decklab_core.device_agent.DesktopTurn.close', return_value=True),
              mock.patch('decklab_core.device_agent.run', side_effect=run) as runner,
              automatic_flashing([(serial, 'fixture-visual')]) as fixture,
              MCPHost(fixture.url, demo_gateway=Path(BINARY)) as host):
            fixture.control.mcp_host = host
            self.assertTrue(host.snapshot()['mcp_enabled'], host.snapshot())
            device = fixture.manager.resolve('fixture-visual')
            device.present, device.fd = True, 98765
            device.board.attach(device)
            token, _ = fixture.grants.issue('device', serial)

            def call(name, **arguments):
                status, reply = api_request(fixture.url, '/mcp', token, payload={
                    'jsonrpc': '2.0', 'id': 1, 'method': 'tools/call',
                    'params': {'name': name, 'arguments': arguments}}, headers={
                    'MCP-Protocol-Version': '2025-11-25', 'Accept': 'application/json, text/event-stream'})
                self.assertEqual(status, 200)
                result = reply['result']
                if result.get('isError'):
                    self.fail(result['content'][0]['text'][:200])
                return result

            try:
                call('claim_board', device=device.key)
                try:
                    result = call('run_board_visual_test', device=device.key, connection_id=device.connection_id,
                                  message='Inspect the fixture', assertion='Fixture is visible', desktop='interact',
                                  include_screenshot=True)
                    runner.assert_called_once()
                finally:
                    call('release_board', device=device.key)
            finally:
                device.fd, device.present = None, False

        data = result['structuredContent']
        self.assertEqual(data['verdict'], 'PASS')
        self.assertTrue(data['desktop_cleanup_confirmed'])
        self.assertEqual(data['tools'], [receipt])
        self.assertEqual(json.loads(result['content'][0]['text']), data)
        observation, = data['screenshots_before_input']
        for output, original, digest in ((observation, before, before_hash), (data['screenshot'], after, after_hash)):
            self.assertEqual(output['frame'], original['frame'])
            self.assertEqual(hashlib.sha256(base64.b64decode(output['png_base64'])).digest(), digest)

    @unittest.skipUnless(sys.platform == 'linux' and hasattr(os, 'pidfd_open'),
                         'the production registry fixture needs Linux pidfd support')
    def test_remote_file_transfers_preserve_channels_grants_and_registry_receipts(self):
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.device import Device
        from decklab_core.tasks import TaskError
        from decklabctl import Client, ClientError
        from test_flash_discovery_integration import automatic_flashing

        gateway = Path(BINARY)
        contents = b'fixture file contents\x00'
        checksum = hashlib.sha256(contents).hexdigest()
        observations = []

        @contextmanager
        def open_registry(base):
            with mock.patch.dict(os.environ, DECKLAB_REGISTRY_OWNER='go'), \
                    station_lock(base) as guard, station_registry(guard, gateway=gateway) as registry:
                yield registry

        class BoardPort:
            def __init__(self, device, channel):
                self.device, self.channel = device, channel
                self.written = bytearray()

            def call(self, action, **payload):
                if action == 'start':
                    self.path, self.direction = payload['path'], payload['direction']
                    observations.append((self.device.key, self.channel, self.direction, self.path))
                    if self.path == '/tmp/unavailable':
                        raise TaskError('fixture channel unavailable', 409)
                    return dict(id='fixture-transfer', size=len(contents), chunk_size=8, sha256=checksum)
                if action != 'finish':
                    raise AssertionError(action)
                if self.direction == 'upload' and self.written != contents:
                    raise AssertionError('unexpected received contents')
                return dict(size=len(contents), path=self.path, sha256=checksum)

            def write(self, transfer, offset, data):
                self.written.extend(data)
                return {'offset': offset + len(data)}

            def read(self, transfer, offset, size):
                return contents[offset:offset + size]

            def cleanup(self, transfer):
                pass

            def close(self):
                pass

        def port(channel):
            def open_port(manager, device, *args):
                return BoardPort(device, channel)
            return open_port

        original_post = Client.post
        def lost_reply(client, route, **payload):
            result = original_post(client, route, **payload)
            if route == '/api/task-start' and payload.get('request_id') == 'fixture-download-lost':
                raise ClientError('fixture transport closed after server accepted task')
            return result

        original_request = Client.request
        def legacy_contract(client, route, *args, **kwargs):
            result = original_request(client, route, *args, **kwargs)
            if route == '/api/capabilities':
                result.pop('file_transfer', None)
            return result

        with tempfile.TemporaryDirectory() as base, mock.patch('decklab_core.mcp_host.BASE', base), \
                mock.patch.object(MCPHost, '_native_gateway', return_value=gateway), \
                mock.patch('decklab_core.board_links.file_transfer_port', side_effect=port), \
                automatic_flashing([('FIXTURE-A', 'board-a'), ('FIXTURE-B', 'board-b')],
                                   open_registry=open_registry) as f, MCPHost(f.url) as host:
            f.control.mcp_host = host
            self.assertTrue(host.snapshot()['mcp_enabled'], host.snapshot())
            self.assertTrue(f.manager.tasks.registry_owner.supports_transfer)
            a, b = [f.manager.resolve(key) for key in ('board-a', 'board-b')]
            for device in (a, b):
                device.present = True
                device.board.attach(device)
                f.manager.board_registry.attach_connection(device.serial, device.connection_id)
            uart = Device('fixture-uart-port', 'FIXTURE-UART', f.manager)
            uart.present, uart.fd = True, 98765
            f.manager.devices[uart.by_path] = uart
            all_token, _ = f.grants.issue('all')
            board_token, _ = f.grants.issue('device', serial=a.serial)
            uart_token, _ = f.grants.issue('connection', key=uart.key, connection_id=uart.connection_id)

            def rpc(token, method, **params):
                status, response = api_request(f.url, '/mcp', token, payload={
                    'jsonrpc': '2.0', 'id': 1, 'method': method, 'params': params},
                    headers={'MCP-Protocol-Version': '2025-11-25',
                             'Accept': 'application/json, text/event-stream'})
                self.assertEqual(status, 200, response)
                return response['result']

            def tool(token, tool_name, **args):
                called = rpc(token, 'tools/call', name=tool_name, arguments=args)
                self.assertFalse(called.get('isError'), called)
                return called['structuredContent']

            def wait_for_task(token, task_id):
                deadline = time.monotonic() + 5
                while time.monotonic() < deadline:
                    task = tool(token, 'get_task', task_id=task_id)['task']
                    if task['state'] in ('completed', 'failed', 'cancelled'):
                        return task
                    time.sleep(.02)
                self.fail('file transfer task did not finish')

            try:
                for token in (all_token, board_token, uart_token):
                    tools = {item['name']: item['inputSchema'] for item in rpc(token, 'tools/list')['tools']}
                    for name in ('upload_file', 'download_file'):
                        self.assertEqual(tools[name]['properties']['channel']['enum'], ['serial', 'adb', 'ssh'])
                    self.assertEqual(tools['copy_file']['properties']['destination_channel']['enum'], ['serial', 'adb', 'ssh'])

                scope = {'device': a.key, 'connection_id': a.connection_id}
                args = dict(scope, path='/tmp/legacy', channel='ssh', request_id='fixture-old-station')
                with mock.patch.object(Client, 'request', legacy_contract):
                    unsupported = rpc(board_token, 'tools/call', name='download_file', arguments=args)
                self.assertIn('unsupported-contract', unsupported['content'][0]['text'])
                self.assertTrue(unsupported.get('isError'), unsupported)
                self.assertEqual(observations, [])

                staged = tool(board_token, 'create_file_artifact', **scope, name='file.bin', size=len(contents))['artifact']
                tool(board_token, 'append_artifact', artifact_id=staged['id'], offset=0,
                     data_b64=base64.b64encode(contents).decode())
                tool(board_token, 'seal_artifact', artifact_id=staged['id'])
                upload = tool(board_token, 'upload_file', **scope, path='/tmp/uploaded', channel='adb',
                              artifact_id=staged['id'], request_id='fixture-upload')['task']
                upload = wait_for_task(board_token, upload['id'])
                self.assertEqual((upload['state'], upload['outcome'], upload['result']['channel']),
                                 ('completed', 'verified', 'adb'))

                with mock.patch.object(Client, 'post', lost_reply):
                    download = tool(board_token, 'download_file', **scope, path='/tmp/downloaded', channel='ssh',
                                    request_id='fixture-download-lost')['task']
                download = wait_for_task(board_token, download['id'])
                self.assertEqual(download['result']['sha256'], checksum)
                self.assertEqual(tool(board_token, 'get_task', request_id='fixture-download-lost')['task']['id'], download['id'])
                status, web_receipt = api_request(f.url, '/api/task', f.token, query={'id': download['id']})
                self.assertEqual(status, 200, web_receipt)
                self.assertEqual(web_receipt['task']['result']['transfer'], download['result']['transfer'])
                artifact = tool(board_token, 'get_artifact', device=a.key, artifact_id=download['result']['artifact_id'])
                with urlopen(Request(f.url + artifact['download_path'],
                                     headers={'Authorization': 'Bearer ' + board_token}), timeout=5) as response:
                    self.assertEqual(response.read(), contents)
                self.assertEqual([row for row in observations if row[3] == '/tmp/downloaded'],
                                 [(a.key, 'ssh', 'download', '/tmp/downloaded')])

                copy_args = dict(scope, path='/tmp/from-a', to_device=b.key, to_connection_id=b.connection_id,
                                 to_path='/tmp/to-b', source_channel='ssh', destination_channel='adb',
                                 request_id='fixture-copy')
                denied = rpc(board_token, 'tools/call', name='copy_file', arguments=copy_args)
                self.assertTrue(denied.get('isError'), denied)
                copied = wait_for_task(all_token, tool(all_token, 'copy_file', **copy_args)['task']['id'])
                self.assertEqual((copied['result']['source_channel'], copied['result']['destination_channel']), ('ssh', 'adb'))
                self.assertIn(copied['id'], {task['id'] for task in tool(all_token, 'list_tasks', device=b.key,
                                                                      category='file-transfer')['tasks']})

                connection_scope = {'device': uart.key, 'connection_id': uart.connection_id, 'path': '/tmp/serial'}
                args = dict(connection_scope, request_id='fixture-connection-transfer')
                for channel in ('adb', 'ssh'):
                    denied = rpc(uart_token, 'tools/call', name='download_file', arguments=dict(args, channel=channel))
                    self.assertTrue(denied.get('isError'), denied)
                serial = wait_for_task(uart_token, tool(uart_token, 'download_file', **args)['task']['id'])
                self.assertEqual(serial['result']['channel'], 'serial')

                rejected = wait_for_task(board_token, tool(board_token, 'download_file', **scope, path='/tmp/unavailable',
                                                         channel='adb', request_id='fixture-channel-error')['task']['id'])
                self.assertEqual(rejected['state'], 'failed')
                self.assertEqual([row for row in observations if row[3] == '/tmp/unavailable'],
                                 [(a.key, 'adb', 'download', '/tmp/unavailable')])
            finally:
                uart.fd, uart.present = None, False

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
            self.assertEqual(tools, set(host._bridge.registry.functions) - mcp.OWNER_TOOLS)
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
                self.assertEqual({t['name'] for t in owner}, set(host._bridge.registry.functions))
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

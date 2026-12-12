"""MCP uses the existing HTTP boundary, tested without collectors or real ports."""
import asyncio
import base64
from contextlib import redirect_stderr
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import io
import os
from pathlib import Path
import socket
import subprocess
import sys
import threading
import time
import unittest
from unittest import mock
from urllib.error import HTTPError
from urllib.parse import parse_qs, urlsplit
from urllib.request import urlopen

import decklab_mcp
from decklabctl import ClientError
from decklab_mcp import Adapter, Settings

SDK = decklab_mcp.MCPServer is not None
ROOT = Path(__file__).resolve().parents[1]
TOKEN_A = 'decklab-ag-' + 'A' * 32
TOKEN_B = 'decklab-ag-' + 'B' * 32
OWNER = 'fixture-owner-secret'


class FakeAPI(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        self.handle_api()

    def do_POST(self):
        self.handle_api()

    def handle_api(self):
        token = self.headers.get('Authorization', '').removeprefix('Bearer ')
        path = urlsplit(self.path)
        query = {k: v[-1] for k, v in parse_qs(path.query).items()}
        payload = json.loads(self.rfile.read(int(self.headers['Content-Length']))) if self.command == 'POST' else query
        self.server.calls.append((token, path.path, payload))
        if token not in self.server.active:
            return self.reply(401, {'error': 'invalid grant', 'code': 'unauthorized'})
        if path.path == '/api/access':
            return self.reply(200, {
                'version': 'fixture', 'package_version': '1.19.142', 'web_component_version': '1.19.143',
                'open_access': False, 'share_enabled': token == OWNER,
                'usb_topology_enabled': token == OWNER,
                'grant_scope': {TOKEN_A: 'connection', TOKEN_B: 'device'}.get(token),
                'local_origin': 'http://127.0.0.1:8898', 'lan_hosts': ['192.0.2.7'],
            })
        if path.path == '/api/usb-topology' and token == OWNER:
            return self.reply(200, {'ok': True, 'buses': []})
        if path.path == '/api/capabilities':
            from decklab_core.actions import capabilities
            return self.reply(200, capabilities().payload)
        if path.path == '/api/task' and payload.get('request_id'):
            return self.reply(200, {'task': {'id': 'original-task', 'request_id': payload['request_id'],
                                           'state': 'running', 'outcome': 'issued'}})
        key = 'raw-A' if token == TOKEN_A else 'board-B'
        cid = self.server.connection_a if token == TOKEN_A else 'connection-B'
        if path.path == '/api/devices':
            return self.reply(200, {'devices': [{'key': key, 'label': key, 'serial': None if token == TOKEN_A else 'SNB',
                                                'connection_id': cid, 'online': True, 'alive': True,
                                                'by_path': 'PORT-A' if token == TOKEN_A else 'PORT-B',
                                                'port_alias': 'A3' if token == TOKEN_A else 'B1',
                                                'port_addressable': True, 'flash_mode': 'loader',
                                                'flash_mode_current': ''}]})
        if path.path == '/api/visual-case-run' and payload.get('serial') == 'SNB':
            return self.reply(200, {'runs': [], 'next': ''})
        if path.path == '/api/flash-stream' and payload.get('target_id'):
            return self.reply(202, {'task': {'id': 'retry-id', 'request_id': payload['request_id']}})
        if payload.get('key') != key:
            return self.reply(403, {'error': 'scope mismatch', 'code': 'forbidden'})
        if payload.get('connection_id') and payload['connection_id'] != cid:
            return self.reply(409, {'error': 'connection changed', 'code': 'stale'})
        if path.path == '/api/session':
            data = b'BusyBox ready\r\n# '
            return self.reply(200, {'key': key, 'sid': payload['sid'], 'off': len(data),
                                   'data_b64': base64.b64encode(data).decode(), 'alive': True})
        if path.path == '/api/session-send':
            return self.reply(200, {'ok': True, 'key': key, 'written': len(payload['data'])})
        if path.path == '/api/session-close':
            if payload['sid'] == 'adb2':
                return self.reply(403, {'error': 'other controller', 'code': 'forbidden'})
            if payload['sid'] == 'ssh3':
                return self.reply(503, {'error': 'archive close unavailable', 'code': 'registry-unavailable'})
            return self.reply(200, {'ok': True})
        if path.path == '/api/boot-log':
            data = 'boot line\nsecond\n'.encode()
            return self.reply(200, {'id': payload['id'], 'data': data.decode(),
                                   'data_b64': base64.b64encode(data).decode(), 'size': len(data)})
        if path.path == '/api/board-usage-history':
            return self.reply(200, {'start': 0, 'end': 10, 'usage': {'source': 'ssh', 'trend': [
                [1, 20, 40, 60], [2, 21, 41, 61], [3, 22, 42, 62, {'X100': 24}]]}})
        if path.path == '/api/task-start':
            return self.reply(200, {'task': {'id': 'task1', 'state': 'running', 'kind': payload['kind'],
                'request_id': payload.get('request_id'), 'outcome': 'issued',
                'targets': [{'serial': payload.get('serial', ''), 'connection_id': cid}]}})
        if path.path in ('/api/task', '/api/task-cancel'):
            return self.reply(200, {'task': {'id': payload.get('id', 'original-task'),
                'request_id': payload.get('request_id'),
                'state': 'cancelled' if self.command == 'POST' else 'running'}})
        self.reply(200, {'ok': True, 'key': key, 'tasks': [], 'files': [], 'boots': []})

    def reply(self, status, value):
        data = json.dumps(value).encode()
        self.send_response(status)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(data)))
        self.end_headers()
        self.wfile.write(data)


class APICase(unittest.TestCase):
    def setUp(self):
        self.api = ThreadingHTTPServer(('127.0.0.1', 0), FakeAPI)
        self.api.active = {TOKEN_A, TOKEN_B}
        self.api.calls = []
        self.api.connection_a = 'connection-A'
        self.worker = threading.Thread(target=self.api.serve_forever, daemon=True)
        self.worker.start()
        self.url = 'http://127.0.0.1:%d' % self.api.server_port
        self.adapter = Adapter(Settings(self.url, TOKEN_A))

    def tearDown(self):
        self.api.shutdown()
        self.api.server_close()
        self.worker.join(timeout=2)


class AdapterTests(APICase):
    def test_assistant_routes_preserve_caller_connection_and_visual_lease(self):
        adapter = Adapter(Settings(self.url, TOKEN_B))
        adapter.diagnose_board('board-B', 'connection-B', 'inspect', share_serial=True)
        self.assertEqual(self.api.calls[-1], (TOKEN_B, '/api/board-agent', {
            'key': 'board-B', 'serial': 'SNB', 'connection_id': 'connection-B', 'actor': 'decklab-mcp',
            'message': 'inspect', 'share_serial': True}))
        with self.assertRaisesRegex(ClientError, 'execution lease'):
            adapter.run_board_visual_test('board-B', 'connection-B', 'inspect', 'Ready', 'observe')
        proof = {'id': '0' * 32, 'generation': 1, 'token': '0' * 64}
        with adapter.execution_scope(proof):
            adapter.run_board_visual_test('board-B', 'connection-B', 'inspect', 'Ready', 'observe')
        token, route, body = self.api.calls[-1]
        self.assertEqual((token, route), (TOKEN_B, '/api/board-visual-test'))
        self.assertEqual(body['execution_lease'], proof)
        self.assertEqual(body['connection_id'], 'connection-B')
        self.assertEqual(body['desktop'], 'observe')
        self.assertNotIn('initial_setup', body)
        with adapter.execution_scope(proof):
            adapter.run_board_visual_test('board-B', 'connection-B', 'inspect setup', 'Ready', 'observe',
                                          initial_setup=True)
        self.assertIs(self.api.calls[-1][2]['initial_setup'], True)
        with adapter.execution_scope(proof):
            adapter.run_board_visual_test('board-B', 'connection-B', 'open menu', 'Menu is visible', 'interact',
                                          input_limits={'click_desktop': 1})
        self.assertEqual(self.api.calls[-1][2]['input_limits'], {'click_desktop': 1})
        with self.assertRaisesRegex(ClientError, 'connection changed'):
            adapter.diagnose_board('board-B', 'connection-old', 'inspect')

    def test_capabilities_never_selects_or_touches_a_device(self):
        result = self.adapter.capabilities()
        self.assertEqual(result['contract']['name'], 'decklab-execution')
        self.assertEqual(result['scope']['authorization'], 'not-a-grant')
        self.assertEqual([(path, payload) for _, path, payload in self.api.calls],
                         [('/api/capabilities', {})])

    def test_workbench_access_returns_versions_and_permissions_without_private_addresses(self):
        result = self.adapter.station.workbench_access(token=TOKEN_A)
        self.assertEqual(result, {
            'version': 'fixture', 'package_version': '1.19.142', 'web_component_version': '1.19.143',
            'grant_scope': 'connection',
            'grant_expires': None, 'fleet_allocation_id': None,
            'workbench_actions': {'web_sharing': False, 'usb_topology': False},
        })
        self.assertEqual(self.api.calls, [(TOKEN_A, '/api/access', {})])

    def test_read_terminal_wait_keeps_original_connection_and_cursor(self):
        with self.assertRaisesRegex(ClientError, 'original connection_id'):
            self.adapter.read('raw-A', offset=1, wait_seconds=2)
        self.assertFalse(self.api.calls)
        view = self.adapter.read('raw-A', offset=1, mode='page', connection_id='connection-A', wait_seconds=2)
        self.assertEqual(view['data'], 'usyBox ready\r\n# ')
        token, route, query = self.api.calls[-1]
        self.assertEqual((token, route), (TOKEN_A, '/api/session'))
        self.assertEqual({name: query[name] for name in ('off', 'connection_id', 'wait_seconds', 'window')},
                         {'off': '1', 'connection_id': 'connection-A', 'wait_seconds': '2', 'window': 'page'})

    def test_close_terminal_sessions_preserves_original_attachment_and_each_receipt(self):
        with self.assertRaisesRegex(ClientError, 'ADB or SSH'):
            self.adapter.close_terminal_sessions('raw-A', 'connection-A', ['ssh1', 'serial'])
        self.assertEqual(self.api.calls, [])
        result = self.adapter.close_terminal_sessions(
            'raw-A', 'connection-A', ['ssh1', 'adb2', 'ssh1', 'ssh3', 'adb4'])
        self.assertEqual(result['connection_id'], 'connection-A')
        self.assertEqual([(row['sid'], row['outcome']) for row in result['sessions']],
                         [('ssh1', 'closed'), ('adb2', 'rejected'), ('ssh3', 'unknown'), ('adb4', 'not-issued')])
        self.assertEqual(result['sessions'][1]['http_status'], 403)
        self.assertEqual(result['sessions'][2]['code'], 'registry-unavailable')
        issued = [(token, payload['sid'], payload['connection_id']) for token, path, payload in self.api.calls
                  if path == '/api/session-close']
        self.assertEqual(issued, [(TOKEN_A, sid, 'connection-A') for sid in ('ssh1', 'adb2', 'ssh3')])

    def test_execution_lease_only_reaches_its_invocation_and_is_not_returned(self):
        proof = {'id': 'lease-A', 'generation': 1, 'token': 'private-proof-A'}
        with self.adapter.execution_scope(proof):
            result = self.adapter.send('raw-A', 'help', connection_id='connection-A')
        self.assertEqual(self.api.calls[-1][2]['execution_lease'], proof)
        self.assertNotIn(proof['token'], json.dumps(result))
        self.adapter.send('raw-A', 'next', connection_id='connection-A')
        self.assertNotIn('execution_lease', self.api.calls[-1][2])
        calls = len(self.api.calls)
        with self.assertRaises(ClientError):
            with self.adapter.execution_scope(dict(proof, generation=True)):
                self.adapter.send('raw-A', 'invalid', connection_id='connection-A')
        self.assertEqual(len(self.api.calls), calls)

    def test_concurrent_invocations_do_not_share_execution_lease_secrets(self):
        barrier, failures = threading.Barrier(2), []
        def send(token, device, connection, generation):
            try:
                with self.adapter.execution_scope({'id': 'lease-' + device, 'generation': generation,
                                                   'token': 'proof-' + device}):
                    barrier.wait(timeout=2)
                    self.adapter.send(device, 'help', connection_id=connection, token=token)
            except Exception as error:
                failures.append(error)
        workers = [threading.Thread(target=send, args=values) for values in (
            (TOKEN_A, 'raw-A', 'connection-A', 1), (TOKEN_B, 'board-B', 'connection-B', 2))]
        for worker in workers:
            worker.start()
        for worker in workers:
            worker.join(timeout=3)
            self.assertFalse(worker.is_alive())
        self.assertEqual(failures, [])
        writes = {token: body for token, route, body in self.api.calls if route == '/api/session-send'}
        self.assertEqual(writes[TOKEN_A]['execution_lease']['token'], 'proof-raw-A')
        self.assertEqual(writes[TOKEN_B]['execution_lease']['token'], 'proof-board-B')
        self.assertIsNone(self.adapter.client().execution_lease)

    def test_team_case_tools_use_selected_board_and_durable_request(self):
        self.adapter.team_cases('board-B', name='apt', page=2, token=TOKEN_B)
        self.assertEqual(self.api.calls[-1][2]['name'], 'apt')
        self.adapter.team_cases('board-B', case_id=42, token=TOKEN_B)
        self.assertEqual(self.api.calls[-1][2]['view'], 'detail')
        self.adapter.team_round('board-B', 'record', 2, token=TOKEN_B)
        query = self.api.calls[-1][2]
        self.assertEqual((query['view'], query['task_id'], query['round']), ('round', 'record', '2'))
        with self.assertRaises(ClientError):
            self.adapter.run_team_case('board-B', 42, 'case-123', 'old', token=TOKEN_B)
        self.adapter.run_team_case('board-B', 42, 'case-123', 'connection-B', rounds=2, token=TOKEN_B)
        body = self.api.calls[-1][2]
        self.assertEqual((body['kind'], body['source'], body['case'], body['rounds'], body['serial'],
                          body['connection_id'], body['request_id']),
                         ('board-test', 'titanx', 42, 2, 'SNB', 'connection-B', 'case-123'))

    def test_task_request_id_is_forwarded_and_can_query_original_without_submission(self):
        self.adapter.start_task('raw-A', 'identify', connection_id='connection-A', request_id='identify-001')
        self.assertEqual(self.api.calls[-1][2]['request_id'], 'identify-001')
        before = len(self.api.calls)
        result = self.adapter.task('', request_id='identify-001')
        self.assertEqual(result['task']['request_id'], 'identify-001')
        queried = self.api.calls[before:]
        self.assertEqual(len(queried), 1)
        self.assertEqual(queried[0][1], '/api/task')
        self.assertEqual(queried[0][2]['request_id'], 'identify-001')
        with self.assertRaises(ClientError):
            self.adapter.task('', task_id='task1', request_id='identify-001')

    def test_adb_command_submits_one_durable_task_for_the_selected_board(self):
        result = self.adapter.adb_command('board-B', 'uname -a', 'adb-attempt-001', timeout=12, token=TOKEN_B)
        posts = [(token, payload) for token, route, payload in self.api.calls if route == '/api/task-start']
        self.assertEqual(len(posts), 1)
        self.assertEqual(posts[0], (TOKEN_B, {'actor': 'decklab-mcp', 'key': 'board-B',
                                             'serial': 'SNB', 'connection_id': 'connection-B',
                                             'kind': 'adb-command', 'command': 'uname -a',
                                             'request_id': 'adb-attempt-001', 'timeout': 12}))
        self.assertEqual(result['task']['request_id'], 'adb-attempt-001')

    def test_unknown_os_read_send_and_exact_connection(self):
        selected = self.adapter.devices()['devices'][0]
        self.assertIsNone(selected['serial'])
        read = self.adapter.read(selected['key'], limit=5)
        self.assertEqual(read['data'], 'y\r\n# ')
        self.assertNotIn('data_b64', read)
        self.assertGreater(read['truncated_bytes'], 0)
        with self.assertRaisesRegex(ClientError, 'require connection_id'):
            self.adapter.send('raw-A', 'help')
        self.adapter.send('raw-A', 'help', enter=True, connection_id='connection-A')
        sent = self.api.calls[-1]
        self.assertEqual(sent[1], '/api/session-send')
        self.assertEqual(sent[2]['data'], 'help\r')
        self.assertEqual(sent[2]['connection_id'], 'connection-A')
        self.api.connection_a = 'replacement'
        with self.assertRaisesRegex(ClientError, 'connection changed'):
            self.adapter.send('raw-A', 'danger', connection_id='connection-A')
        self.assertEqual(sum(p == '/api/session-send' for _, p, _ in self.api.calls), 1)

    def test_separate_clients_and_tokens_never_share_selection(self):
        a = self.adapter.client(TOKEN_A, 'raw-A')
        b = self.adapter.client(TOKEN_B, 'board-B')
        self.assertIsNot(a, b)
        self.assertEqual((a.key, a.token), ('raw-A', TOKEN_A))
        self.assertEqual((b.key, b.token), ('board-B', TOKEN_B))
        self.assertNotIn(TOKEN_A, repr(self.adapter.settings))
        with self.assertRaises(ClientError):
            self.adapter.client(TOKEN_A, 'board-B')

    def test_port_selector_adds_resolved_device_to_tool_result(self):
        from decklab_core.native_mcp import ToolRegistry
        registry = ToolRegistry(self.adapter)
        before = sum(route == '/api/devices' for _, route, _ in self.api.calls)
        result = registry.call('read_terminal', {'device': 'port:a3'}, 'Bearer ' + TOKEN_A, False)
        self.assertEqual(sum(route == '/api/devices' for _, route, _ in self.api.calls), before + 1)
        self.assertEqual(result['structuredContent']['resolved_device'],
                         {'selector': 'port:a3', 'port_alias': 'A3', 'key': 'raw-A', 'serial': '',
                          'connection_id': 'connection-A'})

    def test_one_port_selector_reused_inside_a_tool_reports_one_resolution(self):
        # get_board_stage selects the board, then selects it again to read the
        # log preview; the receipt describes the caller's one selector.
        from decklab_core.native_mcp import ToolRegistry
        registry = ToolRegistry(self.adapter)
        result = registry.call('get_board_stage', {'device': 'port:b1'}, 'Bearer ' + TOKEN_B, False)
        structured = result['structuredContent']
        self.assertEqual(structured['resolved_device']['port_alias'], 'B1')
        self.assertEqual(structured['resolved_device']['key'], 'board-B')
        self.assertNotIn('resolved_devices', structured)
        self.assertGreaterEqual(sum(route == '/api/devices' for _, route, _ in self.api.calls), 2)

    def test_unexpected_tool_failure_still_drops_port_receipts(self):
        # Only ClientError becomes a tool error; any other failure must still
        # clear the receipts collected for this call.
        from decklab_core.native_mcp import ToolRegistry
        registry = ToolRegistry(self.adapter)

        def failing_devices(token=None, **_):
            self.adapter.client(token, 'port:a3')
            raise RuntimeError('tool failed after selecting a port')

        with mock.patch.object(self.adapter, 'devices', side_effect=failing_devices):
            with self.assertRaises(Exception):
                registry.call('list_devices', {}, 'Bearer ' + TOKEN_A, False)
        self.assertIsNone(decklab_mcp.PORT_SELECTIONS.get())

    def test_port_selector_not_found_does_not_reveal_scope_layout(self):
        from decklab_core.native_mcp import ToolRegistry
        registry = ToolRegistry(self.adapter)
        for alias in ('a9', 'z9'):
            with self.subTest(alias=alias), self.assertRaises(ClientError) as raised:
                registry.call('read_terminal', {'device': 'port:' + alias}, 'Bearer ' + TOKEN_A, False)
            self.assertIn('port-not-found', str(raised.exception))
            self.assertIn('No board is currently attached to port', str(raised.exception))
            self.assertNotIn('B1', str(raised.exception))
            self.assertNotIn('PORT-B', str(raised.exception))

    def test_list_devices_filters_current_attachment_by_port_alias(self):
        self.assertEqual([row['key'] for row in self.adapter.devices(device='port:a3')['devices']], ['raw-A'])
        self.assertEqual(self.adapter.devices(device='port:A3')['devices'][0]['port_alias'], 'A3')
        self.assertEqual(self.adapter.devices(device='port:missing')['devices'], [])

    def test_empty_scan_revision_is_forwarded_without_a_preliminary_request(self):
        for action in ('discover', 'saved'):
            with mock.patch('decklabctl.Client.request') as api:
                self.adapter.control_slots(action, revision='')
                api.assert_called_once_with('/api/control-slots', payload={'action': action, 'revision': ''})

    def test_compact_device_list_includes_port_alias(self):
        row = self.adapter.devices(compact=True)['devices'][0]
        self.assertEqual((row['port_alias'], row['port_addressable']), ('A3', True))
        self.assertEqual((row['flash_mode'], row['flash_mode_current']), ('loader', ''))
        self.assertNotIn('by_path', row)
        full = self.adapter.devices()['devices'][0]
        self.assertEqual((full['by_path'], full['port_alias']), ('PORT-A', 'A3'))

    def test_command_preserves_uncertain_result_and_serializes_writes(self):
        client = self.adapter.client(TOKEN_B, 'board-B')
        with self.adapter.writing(client):
            with self.assertRaisesRegex(ClientError, 'Another MCP write'):
                self.adapter.send('board-B', 'hello', token=TOKEN_B)
        expected = {'ok': False, 'sent': True, 'completed': False, 'may_still_be_running': True}
        with mock.patch('decklab_mcp.execute', return_value=expected) as command:
            self.assertEqual(self.adapter.command('board-B', 'echo hi', token=TOKEN_B), expected)
            self.assertEqual(command.call_args.args[0].token, TOKEN_B)
        self.assertFalse(any(route == '/api/identify' for _, route, _ in self.api.calls))

    def test_boot_pagination_tasks_and_revoke(self):
        page = self.adapter.archives.boot('raw-A', 'boot1', offset=5, limit=4)
        self.assertEqual((page['data'], page['off'], page['more']), ('line', 9, True))
        self.assertNotIn('data_b64', page)
        result = self.adapter.start_task('raw-A', 'identify', connection_id='connection-A')
        self.assertEqual(result['task']['id'], 'task1')
        self.assertEqual(self.adapter.task('raw-A', 'task1', cancel=True)['task']['state'], 'cancelled')
        self.api.active.remove(TOKEN_A)
        with self.assertRaises(ClientError) as caught:
            self.adapter.devices()
        self.assertEqual(caught.exception.status, 401)

    def test_archive_and_diagnostics_tools_keep_exact_board_and_offsets(self):
        self.adapter.archives.search_boots('board-B', 'warning', offset=40, since='2026-10-01T10:00',
                                  until='2026-10-01T12:00', count=True, token=TOKEN_B)
        self.assertEqual(self.api.calls[-1], (TOKEN_B, '/api/boot-search', {
            'q':'warning', 'offset':'40', 'limit':'20', 'since':'2026-10-01T10:00', 'until':'2026-10-01T12:00',
            'count':'1', 'key':'board-B', 'serial':'SNB', 'connection_id':'connection-B'}))
        self.adapter.archives.read_archive_log('board-B', 'serial-20261001.log', 71, token=TOKEN_B)
        self.assertEqual(self.api.calls[-1][2]['view'], 'lines')
        self.assertEqual(self.api.calls[-1][2]['off'], '71')
        self.adapter.archives.archived_commands('board-B', 'history', offset=40, token=TOKEN_B)
        self.assertEqual(self.api.calls[-1][2]['offset'], '40')
        history = self.adapter.board_information.board_usage_history('board-B', 'week', offset=1, limit=1, token=TOKEN_B)
        self.assertEqual(history['samples'], [[2, 21, 41, 61]])
        self.assertEqual((history['total'], history['next_offset']), (3, 2))
        self.assertEqual(history['usage'], {'source':'ssh'})
        self.adapter.visual_cases.visual_case_runs('board-B', before='10:fixture', token=TOKEN_B)
        self.assertEqual(self.api.calls[-1], (TOKEN_B, '/api/visual-case-run', {'before':'10:fixture', 'serial':'SNB'}))

    def test_builtin_stream_retry_only_sends_original_task_scope_and_reviewed_digest(self):
        target = decklab_mcp.FlashTarget(target_id='1' * 24, target_generation='generation')
        accepted = self.adapter.confirm_stream_flash_layout(target, '2' * 24, '3' * 64, 'request-123')
        self.assertEqual(accepted['task']['id'], 'retry-id')
        self.assertEqual(self.api.calls[-1], (TOKEN_A, '/api/flash-stream', {'actor':'decklab-mcp',
            'target_id':'1' * 24, 'target_generation':'generation', 'builtin_layout_from':'2' * 24,
            'builtin_layout_sha256':'3' * 64, 'request_id':'request-123'}))
        with self.assertRaises(ClientError):
            self.adapter.confirm_stream_flash_layout(target, '2' * 24, '', 'request-123')

    def test_hardware_discovery_and_typed_control_tasks_use_authenticated_api(self):
        self.adapter.board_information.hardware('board-B', token=TOKEN_B)
        self.assertEqual(self.api.calls[-1][1], '/api/hardware')
        for kind in ('hardware-reset', 'hardware-power-on', 'hardware-power-off', 'hardware-enter-download', 'hardware-wake'):
            self.assertEqual(self.adapter.start_task('board-B', kind, token=TOKEN_B)['task']['kind'], kind)
            self.assertEqual(self.api.calls[-1][0], TOKEN_B)
        with self.assertRaises(ClientError):
            self.adapter.start_task('board-B', 'hardware-flash', token=TOKEN_B)

    def test_mcp_can_pin_the_same_wiring_revision_as_web_power_controls(self):
        revision = 'a' * 64
        accepted = self.adapter.start_task('board-B', 'hardware-wake', connection_id='connection-B',
                                           request_id='wake-original-request', wiring_revision=revision, token=TOKEN_B)
        self.assertEqual(accepted['task']['request_id'], 'wake-original-request')
        token, route, payload = self.api.calls[-1]
        self.assertEqual((token, route), (TOKEN_B, '/api/task-start'))
        self.assertEqual((payload['kind'], payload['connection_id'], payload['wiring_revision']),
                         ('hardware-wake', 'connection-B', revision))
        before = len(self.api.calls)
        with self.assertRaisesRegex(ClientError, 'wiring_revision'):
            self.adapter.start_task('board-B', 'hardware-wake', wiring_revision='malformed', token=TOKEN_B)
        self.assertEqual(len(self.api.calls), before)

    def test_bounds_and_no_serial_close(self):
        for kwargs in ({'offset': -1}, {'offset': True}, {'limit': 65537}):
            with self.assertRaises(ClientError):
                self.adapter.read('raw-A', **kwargs)
        with self.assertRaises(ClientError):
            self.adapter.command('raw-A', 'true', timeout=float('nan'))
        with self.assertRaises(ClientError):
            self.adapter.session_close('raw-A', 'serial')
        with self.assertRaises(ClientError):
            self.adapter.start_task('raw-A', 'unknown', connection_id='connection-A')


class StartupFailureTests(unittest.TestCase):
    def test_missing_transitive_dependency_is_not_hidden_by_sdk_import_guard(self):
        output = io.StringIO()
        with mock.patch.object(decklab_mcp, 'MCPServer', None), \
                mock.patch.object(decklab_mcp, 'SDK_IMPORT_ERROR', 'No module named missing_native'), \
                redirect_stderr(output):
            self.assertEqual(decklab_mcp.main([]), 2)
        self.assertIn('No module named missing_native', output.getvalue())


@unittest.skipUnless(SDK, 'optional mcp==2.3.0 SDK is not installed')
class MCPTransportTests(APICase):
    def test_python_worker_listen_finishes_with_method_not_found(self):
        import httpx2

        async def check():
            app = decklab_mcp.create_http_app(Settings(self.url))
            headers = {'Authorization': 'Bearer ' + TOKEN_A, 'Mcp-Method': 'subscriptions/listen',
                       'MCP-Protocol-Version': '2026-07-28', 'Accept': 'application/json, text/event-stream'}
            meta = {'io.modelcontextprotocol/protocolVersion': '2026-07-28',
                    'io.modelcontextprotocol/clientInfo': {'name': 'test', 'version': '1'},
                    'io.modelcontextprotocol/clientCapabilities': {}}
            body = {'jsonrpc': '2.0', 'method': 'subscriptions/listen', 'id': 1,
                    'params': {'_meta': meta, 'notifications': {'toolsListChanged': True}}}
            async with app.router.lifespan_context(app), httpx2.AsyncClient(transport=httpx2.ASGITransport(app=app)) as http:
                response = await asyncio.wait_for(http.post('http://127.0.0.1:8899/mcp', headers=headers, json=body), 1)
                self.assertLess(response.elapsed.total_seconds(), 1)
                self.assertRegex(response.text, r'"code"\s*:\s*-32601')

        asyncio.run(check())

    def test_official_http_client_legacy_initialize_and_current_protocol(self):
        from mcp_http_client import mcp_client

        async def check(mode):
            async with mcp_client(self.url, TOKEN_A, mode=mode) as client:
                if mode == 'auto':
                    self.assertFalse(client.server_capabilities.tools.list_changed)
                tools = await client.list_tools()
                names = {tool.name for tool in tools.tools}
                self.assertTrue({'get_capabilities', 'get_input_owner', 'claim_board', 'renew_board', 'release_board',
                                 'list_devices', 'read_terminal', 'send_input', 'start_task',
                                 'get_task', 'cancel_task', 'read_boot', 'hardware_actions'}.issubset(names))
                self.assertFalse(names & {'list_desktop_sessions', 'get_board_usage_history', 'list_images',
                                          'list_team_test_cases', 'get_board_visual_test', 'execute_adb_command'})
                denied = await client.call_tool('list_desktop_sessions', {'device': 'raw-A'})
                self.assertTrue(denied.is_error)
                schemas = {tool.name: tool.input_schema['properties'] for tool in tools.tools}
                self.assertTrue({'read_archive_log', 'list_archived_commands', 'close_terminal_sessions'}.issubset(names))
                self.assertTrue({'since', 'until', 'count', 'recent', 'anchor_file', 'anchor_off',
                                 'archive_connection'}.issubset(schemas['search_boots']))
                for name in ('send_input', 'start_task'):
                    self.assertIn('execution_lease', schemas[name])
                self.assertIn('request_id', schemas['start_task'])
                self.assertIn('request_id', schemas['get_task'])
                self.assertNotIn('execution_lease', schemas['get_capabilities'])
                protocol = await client.call_tool('get_capabilities', {})
                self.assertEqual(protocol.structured_content['contract']['revision'], 1)
                self.assertFalse(protocol.structured_content['scope']['cross_platform_exclusive'])
                access = await client.call_tool('get_workbench_access', {})
                self.assertEqual(access.structured_content['grant_scope'], 'connection')
                self.assertFalse(access.structured_content['workbench_actions']['web_sharing'])
                capabilities = await client.call_tool('hardware_actions', {'device': 'raw-A'})
                self.assertTrue(capabilities.structured_content['ok'])
                raw = await client.call_tool('list_devices', {})
                self.assertEqual(raw.structured_content['devices'][0]['key'], 'raw-A')
                read = await client.call_tool('read_terminal', {'device': 'raw-A'})
                self.assertIn('BusyBox', read.structured_content['data'])
                result = await client.call_tool('send_input', {'device': 'raw-A', 'data': 'help',
                    'connection_id': 'connection-A', 'enter': True})
                self.assertTrue(result.structured_content['ok'])
                started = await client.call_tool('start_task', {'device': 'raw-A', 'kind': 'identify',
                    'connection_id': 'connection-A'})
                self.assertEqual(started.structured_content['task']['id'], 'task1')
                tasks = await client.call_tool('list_tasks', {'device': 'raw-A'})
                self.assertEqual(tasks.structured_content['tasks'], [])
                task = await client.call_tool('get_task', {'device': 'raw-A', 'task_id': 'task1'})
                self.assertEqual(task.structured_content['task']['state'], 'running')
                cancelled = await client.call_tool('cancel_task', {'device': 'raw-A', 'task_id': 'task1'})
                self.assertEqual(cancelled.structured_content['task']['state'], 'cancelled')
                self.api.connection_a = 'new-generation'
                stale = await client.call_tool('send_input', {'device': 'raw-A', 'data': 'bad',
                    'connection_id': 'connection-A'})
                self.assertTrue(stale.is_error)
                self.api.connection_a = 'connection-A'
        asyncio.run(check('legacy'))
        asyncio.run(check('auto'))

    def test_http_auth_concurrent_scopes_and_revocation(self):
        from mcp import Client as MCPClient
        from mcp.client.streamable_http import streamable_http_client
        import httpx2
        with socket.socket() as handle:
            handle.bind(('127.0.0.1', 0))
            port = handle.getsockname()[1]
        endpoint = 'http://127.0.0.1:%d/mcp' % port
        # A process-wide token must never turn missing caller credentials into access.
        env = dict(os.environ, DECKLAB_URL=self.url, DECKLAB_TOKEN=TOKEN_B)
        with subprocess.Popen([sys.executable, str(ROOT / 'decklab_mcp.py'), '--transport', 'streamable-http',
                               '--port', str(port)], env=env, stdout=subprocess.DEVNULL,
                              stderr=subprocess.PIPE) as process:
            try:
                deadline = time.monotonic() + 15
                while True:
                    if process.poll() is not None:
                        self.fail('HTTP adapter exited: ' + process.stderr.read().decode())
                    try:
                        urlopen(endpoint, timeout=.3)
                    except HTTPError as error:
                        self.assertEqual(error.code, 401)
                        error.close()
                        break
                    except OSError:
                        if time.monotonic() >= deadline:
                            self.fail('HTTP adapter did not become ready')
                        time.sleep(.05)

                async def scoped(token, expected, mode, owner=False):
                    headers = {'Authorization': 'Bearer ' + token}
                    if owner:
                        # Simulate the internal marker after the outer TLS listener authenticates.
                        headers['X-DeckLab-MCP-Owner'] = '1'
                    async with httpx2.AsyncClient(headers=headers) as http:
                        transport = streamable_http_client(endpoint, http_client=http)
                        async with MCPClient(transport, mode=mode) as client:
                            tools = await client.list_tools()
                            names = {tool.name for tool in tools.tools}
                            self.assertTrue({'send_input', 'list_archived_commands'}.issubset(names))
                            self.assertEqual('list_visual_case_runs' in names, token != TOKEN_A)
                            self.assertEqual('get_board_visual_test' in names, token == TOKEN_B)
                            self.assertEqual('list_flash_targets' in names, owner)
                            if token == TOKEN_B:
                                schemas = {tool.name: tool.input_schema['properties'] for tool in tools.tools}
                                self.assertIn('discover', schemas['list_desktop_sessions'])
                                for name in ('execute_command', 'execute_adb_command', 'desktop_input',
                                             'start_flash', 'confirm_flash_selection'):
                                    self.assertIn('execution_lease', schemas[name])
                                for preview in ('preview_flash', 'preview_flash_selection'):
                                    self.assertIn('none', schemas[preview]['verify']['enum'])
                                    self.assertEqual(schemas[preview]['reset_after']['default'], False)
                            if owner:
                                boot_tool = next(tool for tool in tools.tools if tool.name == 'set_boot_priority')
                                self.assertIn('execution_lease', boot_tool.input_schema['properties'])
                            self.assertEqual(decklab_mcp.OWNER_TOOLS & names,
                                             decklab_mcp.OWNER_TOOLS if owner else set())
                            usb = await client.call_tool('get_usb_diagnostics', {'view': 'topology'})
                            self.assertEqual(bool(usb.is_error), not owner)
                            if owner:
                                self.assertEqual(usb.structured_content['buses'], [])
                            result = await client.call_tool('list_devices', {})
                            self.assertFalse(result.is_error, repr(result))
                            self.assertEqual(result.structured_content['devices'][0]['key'], expected)
                            return client

                async def concurrent():
                    self.api.active.add(OWNER)
                    for mode in ('legacy', 'auto'):
                        await asyncio.gather(scoped(TOKEN_A, 'raw-A', mode), scoped(TOKEN_B, 'board-B', mode),
                                             scoped(OWNER, 'board-B', mode, owner=True))
                    for token in (TOKEN_A, 'invalid-token'):
                        async with httpx2.AsyncClient(headers={'Authorization': 'Bearer ' + token,
                                                                 'X-DeckLab-MCP-Owner': '1'}) as http:
                            response = await http.post(endpoint, json={'jsonrpc': '2.0', 'id': 1,
                                                                      'method': 'tools/list'})
                            self.assertEqual(response.status_code, 401)
                    self.api.active.remove(TOKEN_A)
                    async with httpx2.AsyncClient(headers={'Authorization': 'Bearer ' + TOKEN_A}) as http:
                        response = await http.post(endpoint, json={'jsonrpc': '2.0', 'id': 1,
                                                                  'method': 'tools/list'})
                        self.assertEqual(response.status_code, 401)
                asyncio.run(concurrent())
            finally:
                process.terminate()
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=5)
                process.stderr.close()


if __name__ == '__main__':
    unittest.main()

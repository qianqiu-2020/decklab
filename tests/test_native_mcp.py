"""Parity and end-to-end checks for the lightweight MCP transport. No board access."""
import asyncio
import base64
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack, contextmanager
from datetime import datetime, timedelta
import hashlib
from io import BytesIO
from http.cookiejar import CookieJar
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
import re
import socket
import ssl
import sys
from pathlib import Path
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
from unittest import mock
from urllib.error import HTTPError
from urllib.parse import parse_qs, unquote, urlencode, urlsplit
from urllib.request import HTTPCookieProcessor, Request, build_opener, urlopen

import decklab_mcp as mcp
from decklab_core.mcp_host import MCPHost
from decklab_core.mcp_tools.visual_cases import VisualCaseAccess
from decklab_core.native_mcp import PipeToolBridge, ToolRegistry
from test_connection_access import api_request, protected_connection


class RegistryTests(unittest.TestCase):
    def test_maintenance_role_dispatches_saved_board_cases(self):
        from decklab_core.collaboration import allows

        maintainer = {'role': 'maintainer', 'delegate': False}
        operator = {'role': 'operator', 'delegate': False}
        route = '/api/task-start'
        request = {'kind': 'board-test', 'source': 'titanx'}
        self.assertTrue(allows(maintainer, 'POST', route, request, agent=True))
        self.assertFalse(allows(operator, 'POST', route, request, agent=True))
        self.assertFalse(allows(maintainer, 'POST', route, request, agent=False))
        self.assertFalse(allows(maintainer, 'POST', route, dict(request, source='local'), agent=True))
        self.assertTrue(allows(maintainer, 'POST', route, {'kind':'board-test', 'case':'rtc-wake'}, agent=True))
        self.assertFalse(allows(operator, 'POST', route, {'kind':'board-test', 'case':'rtc-wake'}, agent=True))
        self.assertFalse(allows(maintainer, 'POST', route, dict(request, retry={}), agent=True))

    def test_mcp_flash_options_follow_the_web_preview_and_confirmation_requests(self):
        adapter = mcp.Adapter(mcp.Settings())
        registry = ToolRegistry(adapter)
        token = 'Bearer fixture-owner'
        target = {'target_id': 'a' * 24, 'target_generation': 'b' * 24}
        receipt = {'task': {'id': 'preview', 'kind': 'flash-preview', 'state': 'running',
                            'request_id': 'preview-with-loader',
                            'flash_targets': [{'target_id': target['target_id'], 'generation': target['target_generation']}]}}
        with mock.patch.object(adapter, 'flash_api', return_value=receipt) as api:
            registry.call('preview_flash', {'target': target, 'artifact_id': 'c' * 24, 'mode': 'full',
                          'binding_revision': 1, 'loader_source': 'image',
                          'request_id': 'preview-with-loader'}, token, owner=True)
            self.assertEqual(api.call_args.args[1], '/api/flash-plan')
            self.assertEqual(api.call_args.args[2]['loader_source'], 'image')
            receipt['task']['flash_targets'][0]['generation'] = 'f' * 24
            with self.assertRaisesRegex(mcp.ClientError, 'does not match the submitted USB attachment'):
                adapter.preview_flash(mcp.FlashTarget(**target), 'c' * 24, 'full', 1,
                                      request_id='preview-with-loader')

            workspace = {'target': target, 'task_id': 'd' * 24, 'layout_digest': 'e' * 64}
            registry.call('preview_flash_selection', dict(workspace, selections=[], mode='full',
                          artifact_id='c' * 24, firmware_artifact_id='f' * 24), token, owner=True)
            payload = api.call_args.args[2]
            self.assertEqual(api.call_args.args[1], '/api/flash-selection')
            self.assertEqual(payload['mode'], 'full')
            self.assertEqual(payload['firmware_artifact_id'], 'f' * 24)
            registry.call('confirm_flash_selection', dict(workspace, plan_id='1' * 24,
                          request_id='confirm-workspace', retain_backup=True), token, owner=True)
            self.assertTrue(api.call_args.args[2]['retain_backup'])

            registry.call('start_flash', {'target': target, 'plan_id': '2' * 24, 'binding_revision': 1,
                          'request_id': 'confirm-ordinary', 'temporary_snapshot': True}, token, owner=True)
            self.assertEqual(api.call_args.args[1], '/api/task-start')
            self.assertTrue(api.call_args.args[2]['temporary_snapshot'])

    def test_titanx_initialization_with_lost_response_is_not_retried(self):
        from decklab_core.mcp_tools.titanx import TitanXAccess

        factory = mock.Mock()
        request = factory.return_value.request
        request.side_effect = mcp.ClientError('connection interrupted')
        with self.assertRaisesRegex(mcp.ClientError, 'Read get_titanx_station') as error:
            TitanXAccess(factory).initialize({'api_token': 'fixture-secret'}, token='fixture-owner')
        self.assertEqual(error.exception.code, 'titanx-change-unconfirmed')
        self.assertNotIn('fixture-secret', str(error.exception))
        request.assert_called_once()

    def test_unconfirmed_device_assistant_reply_points_to_the_original_turn(self):
        adapter = mcp.Adapter(mcp.Settings())
        chat, turn = 'a' * 32, 'b' * 32
        with mock.patch.object(adapter, 'client') as factory:
            api = factory.return_value.request
            api.side_effect = mcp.ClientError('connection interrupted')
            with self.assertRaisesRegex(mcp.ClientError, f'{chat}.*{turn}.*read_device_agent_turn') as error:
                adapter.send_device_agent_message(chat, turn, 'Inspect the station')
            self.assertEqual(error.exception.code, 'device-agent-turn-unconfirmed')
            api.assert_called_once()
            self.assertEqual(api.call_args.kwargs['payload']['request_id'], turn)

    def test_visual_launch_lookup_rejects_same_id_with_different_inputs(self):
        access = mcp.Adapter(mcp.Settings()).visual_cases
        run_id, connection = 'a' * 32, 'fixture-connection'
        proof = {'id': 'fixture-lease', 'generation': 1, 'token': 'fixture-proof'}
        original = {'run_id': run_id, 'board': {'serial': 'FIXTURE', 'key': 'fixture', 'connection_id': connection},
                    'revision': 'fixture-revision', 'stage': 'desktop', 'case_id': 'SCREEN', 'camera_test_card': False,
                    'external_lease': {'id': proof['id'], 'generation': proof['generation']}}
        with mock.patch.object(access, 'client') as factory, mock.patch.object(access, 'visual_case_run') as read:
            client = factory.return_value
            client.serial, client.key, client.token = 'FIXTURE', 'fixture', 'fixture-token'
            client.execution_lease = proof
            client.request.side_effect = mcp.ClientError('receipt lost')
            for result in (original, dict(original, case_id='OTHER'), dict(original, external_lease=None),
                           dict(original, board=dict(original['board'], connection_id='different-attachment'))):
                with self.subTest(result=result):
                    read.return_value = result
                    args = ('fixture', connection, run_id, original['revision'], 'desktop', 'SCREEN')
                    if result == original:
                        self.assertEqual(access.start_visual_case_run(*args), original)
                    else:
                        with self.assertRaisesRegex(mcp.ClientError, f'Graphical run {run_id}'):
                            access.start_visual_case_run(*args)
                    read.assert_called_once_with(run_id, token=client.token)
                    client.request.assert_called_once()
                    read.reset_mock()
                    client.request.reset_mock()

    def test_serial_reconnect_recovers_only_the_original_attachment_receipt(self):
        adapter = mcp.Adapter(mcp.Settings())
        with mock.patch.object(adapter, 'client') as new_client:
            client = new_client.return_value
            client.token, client.serial = 'fixture-owner', 'FIXTURE-A'
            arguments = ('board-a', 'connection-a', 'reconnect-fixture', True)
            response = {'task': {'id': 'task-a', 'kind': 'serial-rescue', 'state': 'running',
                                 'request_id': 'reconnect-fixture',
                                 'targets': [{'connection_id': 'connection-a'}]}}
            client.request.return_value = {'features': {}}
            with self.assertRaisesRegex(mcp.ClientError, 'durable serial reconnect'):
                adapter.reconnect_serial(*arguments)
            client.post.assert_not_called()
            client.request.return_value = {'features': {'serial_reconnect_task': True}}
            client.post.side_effect = mcp.ClientError('connection interrupted')
            client.task_by_request.return_value = response
            self.assertEqual(adapter.reconnect_serial(*arguments), response)
            client.post.assert_called_once_with('/api/rescue', serial='FIXTURE-A', connection_id='connection-a',
                                               mode='rebind', request_id='reconnect-fixture')
            client.task_by_request.assert_called_once_with('reconnect-fixture')
            for target in ([{'connection_id': 'connection-b'}], None):
                response['task']['targets'] = target
                with self.assertRaises(mcp.SubmissionUnconfirmed) as error:
                    adapter.reconnect_serial(*arguments)
                self.assertEqual(error.exception.request_id, 'reconnect-fixture')
            self.assertEqual(client.post.call_count, 3)

    def test_adb_tool_describes_lease_and_original_task_lookup(self):
        registry = ToolRegistry(mcp.Adapter(mcp.Settings()))
        descriptions = {tool['name']: tool['description'] for tool in registry.tools}
        text = descriptions['execute_adb_command']
        for step in ('claim_board', 'request_id', 'get_task', 'release_board'):
            self.assertIn(step, text)
        self.assertIn('execute_adb_command', descriptions['claim_board'])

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
        with mock.patch.object(adapter.visual_cases, 'client') as client:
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
                                               action=action, parameters=fields, screenshot=True, token=token, control_id='')

    def test_gateway_dispatch_checks_advertised_types_and_rejects_unknown_arguments(self):
        adapter = mcp.Adapter(mcp.Settings())
        registry = ToolRegistry(adapter)
        name, authorization = 'desktop_input', 'Bearer decklab-ag-' + 'a' * 24
        args = {'device': 'fixture', 'sid': 'session', 'frame_id': 'frame', 'request_id': 'request',
                'action': 'click', 'x': 1, 'y': 2}
        self.assertIs(registry.schemas[name]['additionalProperties'], False)
        with mock.patch.object(adapter, 'desktop_input', return_value={'task': {}}) as submit:
            for extra in ({'x': True}, {'x': 1.5}, {'keys': [5]}, {'action': 'invalid'}, {'actor': 'web'}):
                result = registry.invoke({'name': name, 'arguments': dict(args, **extra)}, authorization, False)
                self.assertTrue(result['isError'], result)
                self.assertEqual(result['content'][0]['text'], 'Invalid tool arguments')
            submit.assert_not_called()
            registry.call(name, dict(args, x=1.0), authorization, False)
            self.assertIs(type(submit.call_args.kwargs['parameters']['x']), int)

    def test_shared_tools_authorization_and_image_results(self):
        adapter = mcp.Adapter(mcp.Settings())
        registry = ToolRegistry(adapter)
        token = 'Bearer decklab-ag-' + 'a' * 24
        with self.assertRaises(mcp.ClientError):
            registry.call('set_log_alias', {}, token, owner=False)
        with mock.patch.object(adapter.visual_cases, 'visual_case_replay', return_value={'frame': '1', 'png_base64': 'YWJj'}):
            result = registry.call('get_visual_case_replay', {'run_id': 'r', 'case_id': 'c'}, token, owner=False)
            self.assertEqual(result['content'][1], {'type': 'image', 'data': 'YWJj', 'mimeType': 'image/png'})
            self.assertIn('"frame": "1"', result['content'][0]['text'])
        self.assertFalse(mcp.MCP_OWNER.get())

    def test_image_table_selection_reconciles_only_the_original_workspace_after_lost_response(self):
        adapter = mcp.Adapter(mcp.Settings())
        artifact_id, request_id = 'a' * 24, 'image-table-loss-fixture'
        with mock.patch.object(adapter, 'client') as make_client:
            client = make_client.return_value
            client.token = 'fixture-token'
            client.request.side_effect = mcp.ClientError('disconnected')
            reply = {'task': {'id': 'original-task', 'kind': 'image-prepare', 'state': 'running',
                               'request_id': request_id, 'targets': [{'connection_id': 'image-workspace:' + artifact_id}]}}
            client.task_by_request.return_value = reply
            table_args = (artifact_id, 'partition_universal.json', artifact_id, 'partition_alternate.json', request_id)
            self.assertEqual(adapter.select_image_partition_table(*table_args), reply)
            client.request.assert_called_once()
            client.task_by_request.assert_called_once_with(request_id)
            reply['task']['targets'][0]['connection_id'] = 'image-prepare:' + artifact_id
            with self.assertRaises(mcp.SubmissionUnconfirmed):
                adapter.select_image_partition_table(*table_args)
            self.assertEqual(client.request.call_count, 2)

    def test_workspace_edit_queries_exact_inputs_after_lost_response(self):
        adapter = mcp.Adapter(mcp.Settings())
        args = {'artifact_id': 'a' * 24, 'revision': 'revision', 'request_id': 'image-edit-loss-fixture',
                'action': 'save', 'path': 'fastboot.yaml', 'text': 'fixture text'}
        receipt = {'task': {'id': 'original-task', 'kind': 'image-prepare', 'state': 'running',
                            'request_id': args['request_id'],
                            'targets': [{'connection_id': 'image-workspace:' + args['artifact_id']}]}}
        with mock.patch.object(adapter, 'client') as factory:
            client = factory.return_value
            client.token = 'fixture-token'
            client.negotiate.return_value = {'features': {'image_workspace_edit_lookup': True}}
            client.request.side_effect = [mcp.ClientError('disconnected'), receipt]
            self.assertEqual(adapter.edit_image_workspace(**args), receipt)
            sent, lookup = (call.kwargs for call in client.request.call_args_list)
            self.assertEqual(lookup, {**sent, 'payload': {**sent['payload'], 'lookup_only': True}})
            client.task_by_request.assert_not_called()
            client.request.reset_mock()
            client.negotiate.return_value = {'features': {}}
            with self.assertRaisesRegex(mcp.ClientError, 'does not support'):
                adapter.edit_image_workspace(**args)
            client.request.assert_not_called()

    def test_control_slot_identification_recovers_only_the_original_task(self):
        adapter = mcp.Adapter(mcp.Settings())
        receipt = {'task': {'id': 'original-slot-task', 'request_id': 'slot-fixture-1',
                            'kind': 'hardware-enter-download', 'state': 'running', 'outcome': 'issued',
                            'targets': [{'connection_id': 'pending-link'}]}}
        args = {'key': 'pending-tty', 'connection_id': 'pending-link', 'revision': 'wire-rev',
                'controller_key': 'controller-tty', 'controller_connection_id': 'controller-link',
                'slot': 0, 'request_id': 'slot-fixture-1'}
        with mock.patch.object(adapter, 'client') as factory:
            client = factory.return_value
            client.request.side_effect = mcp.ClientError('disconnected')
            client.task_by_request.return_value = receipt
            self.assertEqual(adapter.identify_control_slot(**args), receipt)
            client.request.assert_called_once_with('/api/control-slots', payload={**args, 'action': 'identify-serial-slot'})
            client.task_by_request.assert_called_once_with('slot-fixture-1')

            client.task_by_request.return_value = {'task': {**receipt['task'], 'kind': 'hardware-reset'}}
            with self.assertRaises(mcp.SubmissionUnconfirmed):
                adapter.identify_control_slot(**args)
            self.assertEqual(client.request.call_count, 2)

            client.task_by_request.return_value = {'task': {**receipt['task'], 'targets': [{'connection_id': 'other'}]}}
            with self.assertRaises(mcp.SubmissionUnconfirmed):
                adapter.identify_control_slot(**args)

            client.task_by_request.reset_mock()
            client.request.side_effect = mcp.ClientError('stale connection', status=409)
            with self.assertRaisesRegex(mcp.ClientError, 'stale connection'):
                adapter.identify_control_slot(**args)
            client.task_by_request.assert_not_called()

    BATCH_TASK = {'id': 'batch-task', 'request_id': 'batch-fixture-1', 'kind': 'hardware-enter-download',
                  'state': 'running', 'targets': [{'serial': '', 'connection_id': 'batch-task'}]}
    BATCH_LIST = {'revision': 'wire-rev', 'controllers': [
        {'origin': 'http://ha.example.test:8123', 'id': 'ctrl-example', 'credential_saved': True},
        {'origin': 'http://ha.example.test:8123', 'id': 'ctrl-other', 'credential_saved': True}]}
    BATCH_SCAN = {'revision': 'wire-rev', 'scan': 'scan-example', 'slots': [
        {'key': 'ctrl-example/0', 'present': True}, {'key': 'ctrl-example/2', 'present': True},
        {'key': 'ctrl-example/3', 'present': False}]}

    def test_batch_identification_scans_the_saved_controller_and_submits_its_slot_keys(self):
        adapter = mcp.Adapter(mcp.Settings())
        receipt = {'task': self.BATCH_TASK}
        with mock.patch.object(adapter, 'client') as factory:
            client = factory.return_value
            client.task_by_request.side_effect = mcp.ClientError('no such task', status=404)
            client.request.side_effect = [self.BATCH_LIST, self.BATCH_SCAN, receipt]
            result = adapter.identify_control_batch('ctrl-example', [2, 0], 'batch-fixture-1', allow_agent=True)
            self.assertEqual(result, {'task': self.BATCH_TASK, 'slots': []})
            self.assertEqual([call.args[0] for call in client.request.call_args_list],
                             ['/api/control-slots', '/api/control-slots', '/api/identify-batch'])
            listed, scanned, started = (call.kwargs['payload'] for call in client.request.call_args_list)
            self.assertEqual(listed, {'action': 'list'})
            self.assertEqual(scanned, {'action': 'discover', 'origin': 'http://ha.example.test:8123',
                                       'controller': 'ctrl-example', 'revision': 'wire-rev'})
            self.assertEqual(started, {'scan': 'scan-example', 'slots': ['ctrl-example/0', 'ctrl-example/2'],
                                       'revision': 'wire-rev', 'allow_agent': True, 'restore_os': False,
                                       'request_id': 'batch-fixture-1'})

    def test_single_slot_batch_uses_only_the_scanned_key_without_a_uart(self):
        adapter = mcp.Adapter(mcp.Settings())
        with mock.patch.object(adapter, 'client') as factory:
            client = factory.return_value
            client.task_by_request.side_effect = mcp.ClientError('missing', status=404)
            client.request.side_effect = [self.BATCH_LIST, self.BATCH_SCAN, {'task': self.BATCH_TASK}]
            adapter.identify_control_batch('ctrl-example', [0], 'batch-fixture-1', allow_agent=False)
            self.assertEqual(client.request.call_args, mock.call('/api/identify-batch', payload={
                'scan': 'scan-example', 'revision': 'wire-rev', 'request_id': 'batch-fixture-1',
                'slots': ['ctrl-example/0'], 'allow_agent': False, 'restore_os': False}))

    def test_batch_identification_optional_restore_and_detail_fields(self):
        adapter = mcp.Adapter(mcp.Settings())
        rows = [{'slot': 0, 'status': 'bound', 'restore': {'verified': True, 'verification': 'linux'}},
                {'slot': 2, 'status': 'failed', 'message': 'slot unavailable'}]
        with mock.patch.object(adapter, 'client') as factory:
            client = factory.return_value
            client.task_by_request.side_effect = mcp.ClientError('no such task', status=404)
            client.request.side_effect = [self.BATCH_LIST, self.BATCH_SCAN,
                                          {'task': dict(self.BATCH_TASK, result={'slots': rows})}]
            result = adapter.identify_control_batch('ctrl-example', [0, 2], 'batch-fixture-1', restore_os=True)
            self.assertIs(client.request.call_args.kwargs['payload']['restore_os'], True)
            self.assertEqual(result['slots'], rows)

    def test_batch_identification_returns_an_existing_task_without_a_new_scan(self):
        adapter = mcp.Adapter(mcp.Settings())
        receipt = {'slot': 0, 'controller': 'ctrl-example', 'status': 'bound', 'serial': 'SN-EXAMPLE-1',
                   'port_alias': 'A3', 'port': 'PORT_A', 'usb': {'target_id': 'a' * 24, 'endpoint': '1-2'},
                   'slot_binding': {'state': 'saved', 'revision': 'wire-rev-2'},
                   'diagnosis': {'code': 'ok'}, 'identity': {'serial': 'SN-EXAMPLE-1'},
                   'timing': {'started_at_ms': 1}}
        task = dict(self.BATCH_TASK, state='completed', result={'slots': [receipt]})
        with mock.patch.object(adapter, 'client') as factory:
            client = factory.return_value
            client.task_by_request.return_value = {'task': task}
            result = adapter.identify_control_batch('ctrl-example', [0], 'batch-fixture-1')
            client.request.assert_not_called()
        self.assertEqual(result['slots'], [{key: receipt[key] for key in (
            'slot', 'status', 'serial', 'port_alias', 'port', 'usb', 'slot_binding', 'diagnosis')}])
        self.assertEqual(mcp.batch_slot_rows({'result': {'slots': 'invalid'}}), [])
        self.assertEqual(mcp.batch_slot_rows({}), [])

    def test_batch_identification_rejects_invalid_arguments_before_any_request(self):
        adapter = mcp.Adapter(mcp.Settings())
        with mock.patch.object(adapter, 'client') as factory:
            for controller, slots in (('ctrl-example', []), ('ctrl-example', [0, 0]), ('ctrl-example', [4]),
                                      ('ctrl-example', [0, 1, 2, 3, 0]), ('ctrl-example', ['0']),
                                      ('ctrl-example', [True]), ('ctrl/0', [0]), ('', [0])):
                with self.subTest(controller=controller, slots=slots):
                    with self.assertRaises(mcp.ClientError):
                        adapter.identify_control_batch(controller, slots, 'batch-fixture-1')
            with self.assertRaises(mcp.ClientError):
                adapter.identify_control_batch('ctrl-example', [0], 'short')
            with self.assertRaises(mcp.ClientError):
                adapter.identify_control_batch('ctrl-example', [0], 'batch-fixture-1', allow_agent='yes')
            with self.assertRaisesRegex(mcp.ClientError, 'restore_os must be a boolean'):
                adapter.identify_control_batch('ctrl-example', [0], 'batch-fixture-1', restore_os=1)
            factory.assert_not_called()

    def test_batch_identification_requires_a_saved_controller_and_live_slots(self):
        adapter = mcp.Adapter(mcp.Settings())
        unsaved = {'revision': 'wire-rev', 'controllers': [
            {'origin': 'http://ha.example.test:8123', 'id': 'ctrl-example', 'credential_saved': False}]}
        for responses, slots in (([unsaved], [0]), ([{'revision': 'wire-rev', 'controllers': []}], [0]),
                                 ([self.BATCH_LIST, self.BATCH_SCAN], [3]),
                                 ([self.BATCH_LIST, self.BATCH_SCAN], [1]),
                                 ([self.BATCH_LIST, dict(self.BATCH_SCAN, scan='')], [0])):
            with self.subTest(slots=slots, responses=len(responses)), mock.patch.object(adapter, 'client') as factory:
                client = factory.return_value
                client.task_by_request.side_effect = mcp.ClientError('no such task', status=404)
                client.request.side_effect = responses
                with self.assertRaises(mcp.ClientError) as refused:
                    adapter.identify_control_batch('ctrl-example', slots, 'batch-fixture-1')
                self.assertEqual(refused.exception.status, 409)
                self.assertNotIn('/api/identify-batch', [call.args[0] for call in client.request.call_args_list])

    def test_batch_identification_recovers_only_the_original_batch_task(self):
        adapter = mcp.Adapter(mcp.Settings())
        receipt = {'task': self.BATCH_TASK}
        with mock.patch.object(adapter, 'client') as factory:
            client = factory.return_value
            client.task_by_request.side_effect = [mcp.ClientError('no such task', status=404), receipt]
            client.request.side_effect = [self.BATCH_LIST, self.BATCH_SCAN, mcp.ClientError('disconnected')]
            self.assertEqual(adapter.identify_control_batch('ctrl-example', [0], 'batch-fixture-1'),
                             {'task': self.BATCH_TASK, 'slots': []})

            other = {'task': dict(self.BATCH_TASK, targets=[{'serial': '', 'connection_id': 'pending-link'}])}
            client.task_by_request.side_effect = [mcp.ClientError('no such task', status=404), other]
            client.request.side_effect = [self.BATCH_LIST, self.BATCH_SCAN, mcp.ClientError('disconnected')]
            with self.assertRaises(mcp.SubmissionUnconfirmed):
                adapter.identify_control_batch('ctrl-example', [0], 'batch-fixture-1')

            # A request ID used by another operation is never taken as this batch.
            client.task_by_request.side_effect = None
            client.task_by_request.return_value = {'task': dict(self.BATCH_TASK, kind='hardware-reset')}
            client.request.reset_mock()
            with self.assertRaisesRegex(mcp.ClientError, 'does not match'):
                adapter.identify_control_batch('ctrl-example', [0], 'batch-fixture-1')
            client.request.assert_not_called()

            client.task_by_request.side_effect = mcp.ClientError('no such task', status=404)
            client.request.side_effect = [self.BATCH_LIST, self.BATCH_SCAN,
                                          mcp.ClientError('result is too large', status=413)]
            with self.assertRaises(mcp.ClientError) as refused:
                adapter.identify_control_batch('ctrl-example', [0], 'batch-fixture-1')
            self.assertEqual(refused.exception.status, 413)

    def test_batch_identification_tool_is_owner_only(self):
        adapter = mcp.Adapter(mcp.Settings())
        registry = ToolRegistry(adapter)
        name = 'identify_boards_at_control_slots'
        self.assertIn(name, mcp.OWNER_TOOLS)
        catalog = registry.catalog()
        self.assertIn(name, catalog['ownerTools'])
        schema = next(tool for tool in catalog['tools'] if tool['name'] == name)['inputSchema']
        self.assertEqual(set(schema['properties']), {'controller', 'slots', 'request_id', 'allow_agent', 'restore_os'})
        self.assertIs(schema['properties']['restore_os']['default'], False)
        self.assertEqual(set(schema['required']), {'controller', 'slots', 'request_id'})
        for scope, excluded in catalog['toolExclusions'].items():
            if ':' in scope:
                with self.subTest(scope=scope):
                    self.assertIn(name, excluded)
        arguments = {'controller': 'ctrl-example', 'slots': [0], 'request_id': 'batch-fixture-1'}
        with mock.patch.object(adapter, 'identify_control_batch', return_value={'task': {}}) as start:
            with self.assertRaisesRegex(mcp.ClientError, 'unavailable'):
                registry.call(name, arguments, 'Bearer fixture-grant', owner=False)
            start.assert_not_called()
            registry.call(name, arguments, 'Bearer fixture-owner', owner=True)
            start.assert_called_once_with(controller='ctrl-example', slots=[0], request_id='batch-fixture-1',
                                          allow_agent=True, restore_os=False, token=mock.ANY)

    def test_power_task_requires_matching_board_and_attachment_in_recovered_receipt(self):
        adapter = mcp.Adapter(mcp.Settings())
        request_id = 'reset-fixture-1'
        target = {'serial': 'FIXTURE-A', 'connection_id': 'live-connection'}
        task = {'id': 'original-power-task', 'request_id': request_id, 'kind': 'hardware-reset',
                'state': 'running', 'targets': [target]}
        with mock.patch.object(adapter, 'client') as factory:
            client = factory.return_value
            client.token = 'fixture-token'
            client.serial = target['serial']
            client.connection_id = target['connection_id']
            client.submit_task.return_value = {'task': task}
            args = {'device': 'board-a', 'kind': 'hardware-reset', 'connection_id': 'live-connection',
                    'request_id': request_id, 'wiring_revision': ''}
            self.assertEqual(adapter.start_task(**args), {'task': task})
            client.submit_task.assert_called_once_with('hardware-reset', request_id,
                connection_id=target['connection_id'], wiring_revision='')
            for wrong_target in ({**target, 'serial': 'FIXTURE-B'}, {**target, 'connection_id': 'old-connection'}):
                with self.subTest(target=wrong_target):
                    client.submit_task.return_value = {'task': {**task, 'targets': [wrong_target]}}
                    with self.assertRaisesRegex(mcp.SubmissionUnconfirmed, 'reviewed attachment'):
                        adapter.start_task(**args)
            client.post.assert_not_called()

    def test_fastboot_sequence_uses_one_post_and_checks_the_recovered_attachment_and_revision(self):
        adapter = mcp.Adapter(mcp.Settings())
        target = mcp.FlashTarget(target_id='a' * 24, target_generation='b' * 24)
        revision = 'c' * 64
        receipt = {'task': {'id': 'original-sequence', 'request_id': 'fixture-sequence', 'state': 'running',
                            'outcome': 'issued', 'flash': {'operation': 'fastboot-sequence',
                                'fastboot_sequence': {'revision': revision}},
                            'flash_targets': [{'target_id': target.target_id, 'generation': target.target_generation}]}}
        with mock.patch.object(adapter, 'client') as factory:
            client = factory.return_value
            client.token = 'fixture-owner'
            client.request.side_effect = mcp.ClientError('disconnected')
            client.get.return_value = receipt
            self.assertEqual(adapter.run_fastboot_sequence(target, 'd' * 24, revision, 'fixture-sequence'), receipt)
            client.request.assert_called_once_with('/api/flash-target', payload={
                'action': 'sequence-run', 'id': 'd' * 24, 'revision': revision, 'request_id': 'fixture-sequence',
                'target_id': target.target_id, 'target_generation': target.target_generation})
            client.get.assert_called_once_with('/api/task', request_id='fixture-sequence', target_id=target.target_id)

            task = receipt['task']
            for mismatch in ({'flash_targets': [{'target_id': target.target_id, 'generation': 'e' * 24}]},
                             {'flash': {**task['flash'], 'fastboot_sequence': {'revision': 'e' * 64}}}):
                with self.subTest(mismatch=mismatch):
                    client.request.reset_mock()
                    client.get.return_value = {'task': {**task, **mismatch}}
                    with self.assertRaises(mcp.SubmissionUnconfirmed):
                        adapter.run_fastboot_sequence(target, 'd' * 24, revision, 'fixture-sequence')
                    client.request.assert_called_once()

    def test_eeprom_recovers_a_lost_write_reply_only_for_the_reviewed_read_and_value(self):
        adapter = mcp.Adapter(mcp.Settings())
        target = mcp.FlashTarget(target_id='a' * 24, target_generation='b' * 24)
        read_id = 'c' * 24
        task = {'id': 'original-eeprom-task', 'request_id': 'fixture-eeprom', 'state': 'completed',
                'outcome': 'verified', 'flash': {'operation': 'eeprom-save', 'read_id': read_id,
                                                'field': 'mac', 'after': '02:01:02:0a:0b:0c'},
                'flash_targets': [{'target_id': target.target_id, 'generation': target.target_generation}]}
        with mock.patch.object(adapter, 'client') as factory:
            client = factory.return_value
            client.token = 'fixture-owner'
            client.request.side_effect = mcp.ClientError('request timeout', status=408)
            client.get.return_value = {'task': task}
            arguments = (target, read_id, 'mac', '02:01:02:0A:0B:0C', 'fixture-eeprom')
            self.assertEqual(adapter.save_board_eeprom(*arguments), {'task': task})
            client.get.assert_called_once_with('/api/task', request_id='fixture-eeprom', target_id=target.target_id)
            client.request.assert_called_once()

            for mismatch in ({'read_id': 'd' * 24}, {'after': '02:01:02:00:00:00'}, {'operation': 'eeprom-read'}):
                with self.subTest(mismatch=mismatch):
                    client.request.reset_mock()
                    client.get.return_value = {'task': {**task, 'flash': {**task['flash'], **mismatch}}}
                    with self.assertRaises(mcp.SubmissionUnconfirmed):
                        adapter.save_board_eeprom(*arguments)
                    client.request.assert_called_once()

    @unittest.skipUnless(mcp.MCPServer, 'official reference SDK not installed')
    def test_all_schemas_descriptions_and_annotations_match_reference(self):
        def schema_contract(value, *, native):
            contract = {key: child for key, child in value.items() if key != 'title'}
            if 'properties' in contract:
                # The reference generator can omit the restriction. The native
                # gateway requires it on named arguments and nested objects.
                if native:
                    self.assertIs(contract.get('additionalProperties'), False)
                else:
                    contract.setdefault('additionalProperties', False)
            for key in ('properties', '$defs'):
                if key in contract:
                    contract[key] = {name: schema_contract(schema, native=native)
                                     for name, schema in contract[key].items()}
            for key in ('items', 'additionalProperties'):
                if isinstance(contract.get(key), dict):
                    contract[key] = schema_contract(contract[key], native=native)
            if 'anyOf' in contract:
                contract['anyOf'] = [schema_contract(choice, native=native) for choice in contract['anyOf']]
            return contract

        settings = mcp.Settings()
        marker = mcp.MCP_OWNER.set(True)
        try:
            sdk = asyncio.run(mcp.create_server(settings).list_tools())
        finally:
            mcp.MCP_OWNER.reset(marker)
        expected = {t.name: t.model_dump(exclude_none=True, by_alias=True) for t in sdk}
        actual = {t['name']: t for t in ToolRegistry(mcp.Adapter(settings)).tools
                  if t['name'] not in mcp.TOOL_EXCLUSIONS_BY_SCOPE['owner']}
        self.assertEqual(actual.keys(), expected.keys())
        for name, tool in actual.items():
            with self.subTest(tool=name):
                reference = expected[name]
                reference['description'] = reference['description'].strip()
                for field in ('inputSchema', 'outputSchema'):
                    if field in tool:
                        tool[field] = schema_contract(tool[field], native=True)
                    if field in reference:
                        reference[field] = schema_contract(reference[field], native=False)
                self.assertEqual(tool, reference)


class BoundDownloadFixture(unittest.TestCase):
    VERIFY = 'verify_control_slot'
    USB = 'enter_bound_board_download'
    SCAN = dict(scan='example-scan', revision='example-revision', slot='ctrl-example/0')
    SERIAL = 'EXAMPLE-A'
    TARGET = dict(serial=SERIAL, target_id='a' * 24, target_generation='b' * 24)
    REQUEST = 'example-request'
    ID = 'c' * 24

    def call(self, name, **fields):
        args = dict(self.SCAN if name == self.VERIFY else {'serial': self.SERIAL}, request_id=self.REQUEST)
        return self.registry.call(name, {**args, **fields}, 'Bearer fixture-owner', owner=True)['structuredContent']

    def task(self, name, completed=False):
        verify = name == self.VERIFY
        flash = dict(request_id=self.REQUEST, attempt_id=self.REQUEST)
        target = dict(serial='' if verify else self.SERIAL, connection_id='e' * 24 if verify else '')
        task = dict(id=self.ID, request_id=self.REQUEST, kind='hardware-enter-download', actor='web',
                    client_id=self.client_id, targets=[target], state='running', outcome='issued', flash=flash,
                    result=None, error='')
        if verify:
            flash['slot_control'] = dict(slot_digest='d' * 64, prior_serial=self.SERIAL, controller='Controller',
                                         slot_number=0, verify=True, any_uart=True)
        else:
            flash.update(usb_only=True, resolve_flash_target=True)
            task['board_targets'] = [self.SERIAL]
        if completed:
            data = dict(flash_target=self.TARGET.copy(), control_result='acknowledged')
            task.update(state='completed', outcome='observed', board_targets=[self.SERIAL], result=data,
                        flash_targets=[dict(target_id='a' * 24, generation='b' * 24)])
            usb = dict(target_id='a' * 24, target_generation='b' * 24, endpoint='1.2')
            if verify:
                flash['slot_evidence'] = dict(reader='f' * 24, usb=usb)
                data.update(verified_by='usb-serial', serial=self.SERIAL, flash_usb='1.2', identity_task_id='f' * 24,
                            control=dict(provider='home-assistant', controller='Controller', slot=0, acknowledged=True),
                            diagnosis=dict(mode='verify', code='ok'))
            else:
                flash['control_download'] = dict(candidate=usb, usb_only=True, published=True, known_port='1.2')
                data.update(action='enter-download', usb_only=True, known_port='1.2',
                            serial_evidence=dict(serial=self.SERIAL, target_generation='b' * 24, verified=True, source='eeprom'))
        return task


class BoundDownloadTests(BoundDownloadFixture):
    def setUp(self):
        adapter = mcp.Adapter(mcp.Settings())
        self.registry = ToolRegistry(adapter)
        self.client_id = adapter.client('fixture-owner').client_id
        self.calls = []
        self.responses = [dict(scan=self.SCAN['scan'], revision=self.SCAN['revision'], slots=[
            dict(key=self.SCAN['slot'], present=True, name='Controller', serial=self.SERIAL, slot_digest='d' * 64)])]

        def respond(request, timeout):
            url = urlsplit(request.full_url)
            self.assertEqual(request.get_header('Authorization'), 'Bearer fixture-owner')
            self.assertEqual(request.get_header('X-decklab-client-id'), self.client_id)
            self.assertGreater(timeout, 0)
            self.calls.append((url.path, json.loads(request.data) if request.data else parse_qs(url.query), timeout))
            response = self.responses.pop(0)
            if isinstance(response, BaseException):
                raise response
            status = response.pop('_status', 202 if response.get('mode') == 'usb-only' else 200)
            body = BytesIO(json.dumps(response).encode())
            body.status = status
            return body

        for patcher in (mock.patch('decklabctl.urlopen', side_effect=respond),
                        mock.patch.object(mcp, 'build_opener', return_value=SimpleNamespace(open=respond))):
            patcher.start()
            self.addCleanup(patcher.stop)
        self.registry.call('scan_home_assistant_slots', dict(origin='https://example.test', controller='ctrl-example',
                                                           revision=''), 'Bearer fixture-owner', owner=True)
        self.calls.clear()

    def test_owner_catalog_and_dispatch(self):
        catalog = self.registry.catalog()
        for name, required in [(self.VERIFY, set(self.SCAN)), (self.USB, {'serial'})]:
            tool = next(t for t in catalog['tools'] if t['name'] == name)
            self.assertIn(name, catalog['ownerTools'])
            self.assertEqual(set(tool['inputSchema']['required']), required | {'request_id'})
            self.assertEqual(set(tool['inputSchema']['properties']), required | {'request_id', 'wait_seconds'})
            self.assertEqual(tool['inputSchema']['properties']['wait_seconds']['default'], 45)
            self.assertTrue(tool['annotations']['destructiveHint'])
            self.assertFalse(tool['annotations']['idempotentHint'])
            for scope, excluded in catalog['toolExclusions'].items():
                if ':' in scope:
                    self.assertIn(name, excluded)
            with self.assertRaisesRegex(mcp.ClientError, 'unavailable'):
                self.registry.call(name, {}, 'Bearer fixture-grant', owner=False)
            for overrides in [dict(request_id='bad'), dict(wait_seconds=61), dict(wait_seconds=-1),
                              dict(scan='other') if name == self.VERIFY else dict(serial='port:example')]:
                with self.assertRaises(mcp.ClientError):
                    self.call(name, **overrides)
        self.assertEqual(self.calls, [])

    def test_verify_submission_and_uart_retarget(self):
        final = self.task(self.VERIFY, True)
        final['flash']['slot_evidence']['uart_connection_id'] = '1' * 24
        final['targets'][0].update(connection_id='1' * 24, resolved_serial=self.SERIAL)
        final['result'].update(verified_by='uart-echo', uart_connection_id='1' * 24)
        self.responses.extend([dict(task=self.task(self.VERIFY)), dict(task=final)])
        reply = self.call(self.VERIFY)
        self.assertTrue(reply['ok'] and reply['entered'])
        self.assertEqual(reply['verified_by'], 'uart-echo')
        self.assertEqual(reply['diagnosis']['code'], 'ok')
        self.assertEqual(self.calls[0][:2], ('/api/control-slots', dict(self.SCAN, action='verify-slot',
                                                                     request_id=self.REQUEST, actor='web')))
        self.assertEqual(self.calls[1][:2], ('/api/task', {'id': [self.ID]}))

    def test_recovery_by_original_request_only(self):
        for name in (self.USB, self.VERIFY):
            self.calls.clear()
            self.responses.extend([OSError('lost'), dict(task=self.task(name, True))])
            query = dict(request_id=[self.REQUEST], lookup_actor=['web'])
            if name == self.USB:
                query['serial'] = [self.SERIAL]
                self.responses.append(dict(capabilities=dict(self.TARGET, board_serial=self.SERIAL, present=True)))
            reply = self.call(name)
            self.assertTrue(reply['ok'], reply)
            self.assertEqual(reply['flash_target'], self.TARGET)
            self.assertEqual(self.calls[1][:2], ('/api/task', query))
            self.assertEqual(len(self.calls), 3 if name == self.USB else 2)
            if name == self.USB:
                self.assertEqual(self.calls[2][:2], ('/api/flash-capabilities', {k: [v] for k, v in self.TARGET.items()}))

    def test_console_requires_original_serial_and_does_not_reset(self):
        console = dict(ok=True, available=True, mode='console', serial=self.SERIAL)
        self.responses.append(console)
        reply = self.call(self.USB)
        self.assertTrue(reply['ok'])
        self.assertFalse(reply['entered'] or reply['started'])
        self.assertEqual(reply['board_state_after'], 'unchanged')
        self.assertEqual(self.calls[0][:2], ('/api/usb-download-resolve',
                                            dict(serial=self.SERIAL, actor='web', request_id=self.REQUEST)))
        for changes in [dict(serial='other'), dict(task={}), dict(mode='other'), dict(available=False), dict(_status=202)]:
            self.responses.append(dict(console, **changes))
            self.assertTrue(self.call(self.USB)['unknown'])
        self.assertEqual(len(self.calls), 6)

    def test_http_failures_remain_structured_and_never_resubmit(self):
        for name, status, extra in [(self.VERIFY, 423, {}), (self.VERIFY, 423, dict(blocking_task_id=self.ID)),
                                    (self.USB, 409, dict(reason='missing', code='usb-download-no-known-port')),
                                    (self.USB, 409, dict(reason='multiple', code='usb-download-multiple-ports')),
                                    (self.USB, 409, dict(reason='legacy'))]:
            self.calls.clear()
            failure = dict(error='denied', **extra)
            self.responses.append(HTTPError('', status, '', {}, BytesIO(json.dumps(failure).encode())))
            reply = self.call(name)
            self.assertFalse(reply['ok'] or reply['unknown'])
            self.assertEqual(reply['status'], status)
            for field in ('error', 'reason', 'code', 'blocking_task_id'):
                self.assertEqual(reply.get(field), failure.get(field))
            self.assertEqual(len(self.calls), 1)
        self.responses.append(dict(ok=False, reason='legacy', error='rejected', blocking_task_id=self.ID))
        reply = self.call(self.USB)
        self.assertFalse(reply['unknown'])
        self.assertEqual((reply['reason'], reply['blocking_task_id']), ('legacy', self.ID))
        for status in (408, 503):
            self.calls.clear()
            self.responses.extend([HTTPError('', status, '', {}, BytesIO(b'{}')),
                                   HTTPError('', 404, '', {}, BytesIO(b'{}'))])
            reply = self.call(self.USB)
            self.assertTrue(reply['unknown'])
            self.assertNotIn('task_id', reply)
            self.assertEqual([path for path, _, _ in self.calls], ['/api/usb-download-resolve', '/api/task'])

    def test_wrong_receipts_stop_before_another_poll(self):
        for name in (self.USB, self.VERIFY):
            for field, value in [('id', '2' * 24), ('request_id', 'other'), ('actor', 'agent'), ('kind', 'hardware-reset'),
                                 ('client_id', 'another'), ('board_targets', ['other']), ('targets', []),
                                 ('flash', {}), ('result', {'action': 'reset'})]:
                with self.subTest(name=name, field=field):
                    self.calls.clear()
                    initial = self.task(name)
                    wrong = dict(initial, **{field: value})
                    accepted = dict(task=initial)
                    if name == self.USB:
                        accepted.update(ok=True, available=True, mode='usb-only')
                    self.responses.extend([accepted, dict(task=wrong)])
                    with mock.patch.object(mcp.time, 'sleep'):
                        reply = self.call(name)
                    self.assertTrue(reply['unknown'])
                    self.assertFalse(reply['ok'])
                    self.assertEqual(reply['task_id'], self.ID)
                    self.assertEqual(len(self.calls), 2)
        for name in (self.VERIFY, self.USB):
            task = self.task(name)
            task['flash']['attempt_id'] = 'another-request'
            self.responses.extend([OSError('lost'), dict(task=task)])
            self.assertTrue(self.call(name)['unknown'])
        for field, value in [('slot_digest', 'x'), ('slot_number', 1), ('prior_serial', 'other'),
                             ('controller', 'other'), ('verify', False), ('any_uart', False)]:
            task = self.task(self.VERIFY)
            task['flash']['slot_control'][field] = value
            self.responses.extend([OSError('lost'), dict(task=task)])
            reply = self.call(self.VERIFY)
            self.assertTrue(reply['unknown'])
            self.assertNotIn('task_id', reply)

    def test_failed_verification_preserves_diagnosis_and_never_guesses_a_target(self):
        task = self.task(self.VERIFY)
        diagnosis = dict(mode='verify', code='serial-mismatch')
        task.update(state='failed', outcome='acknowledged', error='mismatch', result=dict(diagnosis=diagnosis))
        self.responses.append(dict(task=task))
        reply = self.call(self.VERIFY)
        self.assertEqual((reply['error'], reply['diagnosis']), ('mismatch', diagnosis))
        self.assertFalse(reply['ok'] or reply['unknown'])
        self.assertIsNone(reply['flash_target'])

    def test_completed_needs_real_evidence_and_current_usb(self):
        for name, changes in [(self.VERIFY, dict(serial='')), (self.VERIFY, dict(verified_by='')),
                              (self.VERIFY, dict(verified_by='uart-echo')), (self.VERIFY, dict(flash_usb='other')),
                              (self.USB, dict(flash_target=dict(self.TARGET, serial='other'))),
                              (self.USB, dict(flash_target=dict(self.TARGET, target_generation=''))),
                              (self.USB, dict(flash_target=None))]:
            task = self.task(name, True)
            task['result'].update(changes)
            self.responses.append(dict(task=task) if name == self.VERIFY else
                                  dict(task=task, mode='usb-only', ok=True, available=True))
            reply = self.call(name)
            self.assertFalse(reply['ok'])
            self.assertEqual(reply['board_state_after'], 'unknown')
            self.assertIsNone(reply['flash_target'])
        for changes in [dict(present=False), dict(board_serial='other'), dict(target_generation='f' * 24),
                        dict(target_id='f' * 24), dict(serial='other')]:
            latest = dict(self.TARGET, board_serial=self.SERIAL, present=True)
            self.responses.extend([dict(task=self.task(self.USB, True), mode='usb-only', ok=True, available=True),
                                   dict(latest, **changes)])
            self.assertFalse(self.call(self.USB)['ok'])

    def test_accepted_unknown_and_timeout_are_not_success(self):
        task = self.task(self.USB)
        self.responses.append(dict(ok=True, mode='usb-only', available=True, task=task))
        reply = self.call(self.USB, wait_seconds=0)
        self.assertFalse(reply['ok'] or reply['entered'])
        self.assertIn('get_task', reply['hint'])
        task.update(state='failed', outcome='unknown', error='controller', result=dict(download_error='reader'))
        self.responses.append(dict(ok=True, mode='usb-only', available=True, task=task))
        reply = self.call(self.USB)
        self.assertTrue(reply['unknown'])
        self.assertEqual((reply['error'], reply['download_error']), ('controller', 'reader'))
        self.calls.clear()
        self.responses.extend([dict(task=self.task(self.VERIFY)), dict(task=self.task(self.VERIFY, True))])
        with mock.patch.object(mcp.time, 'sleep'), mock.patch.object(mcp.time, 'monotonic',
                side_effect=[0, 0, 0, 1, 1, 1.5, 2.1, 2.1, 2.1]):
            reply = self.call(self.VERIFY, wait_seconds=2)
        self.assertFalse(reply['ok'])
        self.assertTrue(reply['timed_out'])
        self.assertEqual([timeout for _, _, timeout in self.calls], [2, 0.5])


class BoundDownloadDeadlineTests(BoundDownloadFixture):
    def setUp(self):
        local = mock.patch.dict(os.environ, NO_PROXY='127.0.0.1', no_proxy='127.0.0.1')
        local.start()
        self.addCleanup(local.stop)
        self.calls = []
        self.replies = []
        self.stop = threading.Event()
        case = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_POST(self):
                self.do_GET()

            def do_GET(self):
                url = urlsplit(self.path)
                data = self.rfile.read(int(self.headers.get('Content-Length', 0)))
                args = json.loads(data) if data else parse_qs(url.query)
                case.calls.append((self.command, url.path, args, self.headers.get('X-DeckLab-Client-Id')))
                if not case.replies:
                    return
                response = case.replies.pop(0)
                if response is None:  # Drop the reply after reading the complete POST.
                    return
                if isinstance(response, bytes):
                    try:
                        self.connection.sendall(response)
                        for _ in range(40):
                            if case.stop.wait(.03):
                                break
                            self.connection.sendall(b' ')
                    except OSError:
                        pass
                    return
                status = response.pop('_status', 202 if response.get('mode') == 'usb-only' else 200)
                body = json.dumps(response).encode()
                self.send_response(status)
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)

        server = HTTPServer(('127.0.0.1', 0), Handler)
        self.server = server
        self.addCleanup(server.server_close)
        worker = threading.Thread(target=server.serve_forever, args=(.01,))
        worker.start()
        self.addCleanup(worker.join)
        self.addCleanup(server.shutdown)
        self.addCleanup(self.stop.set)
        self.adapter = mcp.Adapter(mcp.Settings(url='http://127.0.0.1:%d' % server.server_port))
        self.client_id = self.adapter.client('fixture-owner').client_id
        self.registry = ToolRegistry(self.adapter)
        self.replies.append(dict(scan=self.SCAN['scan'], revision=self.SCAN['revision'], slots=[
            dict(key=self.SCAN['slot'], present=True, name='Controller', serial=self.SERIAL, slot_digest='d' * 64)]))
        self.registry.call('scan_home_assistant_slots', dict(origin='https://example.test', controller='ctrl-example',
                                                           revision=''), 'Bearer fixture-owner', owner=True)
        self.calls.clear()

    def test_lock_wait_expires_before_dispatch(self):
        lock = self.adapter._lock_guard
        lock.acquire()
        release = threading.Timer(.8, lock.release)
        release.start()
        try:
            with mock.patch.object(mcp, 'WAIT_CALL_BUDGET_SECONDS', .15):
                reply = self.call(self.VERIFY)
        finally:
            release.join()
        self.assertEqual(self.calls, [])
        self.assertTrue(reply['timed_out'])
        self.assertFalse(reply['unknown'] or reply['started'])
        self.assertGreaterEqual(reply['elapsed_s'], .13)
        self.assertLess(reply['elapsed_s'], .6)

    def test_client_setup_uses_the_same_deadline(self):
        original = self.adapter.client

        def delayed(token):
            time.sleep(.2)
            return original(token)

        with mock.patch.object(self.adapter, 'client', delayed), mock.patch.object(mcp, 'WAIT_CALL_BUDGET_SECONDS', .1):
            reply = self.call(self.USB, wait_seconds=0)
        self.assertEqual(self.calls, [])
        self.assertTrue(reply['timed_out'])
        self.assertFalse(reply['unknown'] or reply['started'])
        self.assertGreaterEqual(reply['elapsed_s'], .19)

    def test_expired_connect_does_not_send(self):
        import http.client
        connect = http.client.HTTPConnection.connect

        def late(connection):
            connect(connection)
            time.sleep(.25)

        with mock.patch.object(http.client.HTTPConnection, 'connect', late), \
                mock.patch.object(mcp, 'WAIT_CALL_BUDGET_SECONDS', .15):
            reply = self.call(self.USB)
        self.assertEqual(self.calls, [])
        self.assertTrue(reply['timed_out'])
        self.assertFalse(reply['unknown'] or reply['started'])

    def test_tls_handshake_must_finish_before_dispatch(self):
        import http.client
        from decklab_core.web_tls import local_certificate

        with tempfile.TemporaryDirectory() as folder:
            pem, ca = local_certificate(Path(folder), {'127.0.0.1'})
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            context.load_cert_chain(pem)
            trust = ssl.create_default_context(cadata=ca)
        accept = self.server.get_request
        connect = http.client.HTTPSConnection.connect
        handshakes = []

        def secure():
            sock, addr = accept()
            return context.wrap_socket(sock, server_side=True), addr

        def delayed(connection):
            connect(connection)
            handshakes.append(True)
            time.sleep(.3)

        self.server.get_request = secure
        self.adapter.settings = mcp.Settings(url='https://127.0.0.1:%d' % self.server.server_port)
        self.replies.append(dict(ok=True, available=True, mode='console', serial=self.SERIAL))
        create = socket.create_connection
        wrap = trust.wrap_socket
        budgets = []

        def slow_tcp(*args, **kwargs):
            time.sleep(.15)
            return create(*args, **kwargs)

        def handshake(sock, **kwargs):
            budgets.append(sock.gettimeout())
            return wrap(sock, **kwargs)

        with mock.patch.object(ssl, '_create_default_https_context', return_value=trust):
            with mock.patch.object(socket, 'create_connection', slow_tcp), mock.patch.object(trust, 'wrap_socket', handshake):
                self.assertTrue(self.call(self.USB, wait_seconds=2)['ok'])
            self.assertEqual(len(budgets), 1)
            self.assertLess(budgets[0], 1.9)
            self.calls.clear()
            with mock.patch.object(http.client.HTTPSConnection, 'connect', delayed), \
                    mock.patch.object(mcp, 'WAIT_CALL_BUDGET_SECONDS', .2):
                reply = self.call(self.USB, request_id='late-https')
        self.assertEqual(handshakes, [True])
        self.assertEqual(self.calls, [])
        self.assertTrue(reply['timed_out'])
        self.assertFalse(reply['unknown'] or reply['started'])

    def test_header_and_body_drips_cannot_extend_budget(self):
        for prefix in (b'HTTP/1.1 200 OK\r\nX-Slow: ',
                       b'HTTP/1.1 200 OK\r\nContent-Length: 80\r\n\r\n{'):
            with self.subTest(prefix=prefix), mock.patch.object(mcp, 'WAIT_CALL_BUDGET_SECONDS', .2):
                self.calls.clear()
                self.replies.append(prefix)
                start = time.monotonic()
                reply = self.call(self.USB)
                self.assertLess(time.monotonic() - start, .75)
                self.assertTrue(reply['timed_out'] and reply['unknown'])
                self.assertFalse(reply['ok'])
                self.assertEqual([row[0] for row in self.calls], ['POST'])

    def test_explicit_http_denial_never_looks_up_or_retries(self):
        self.replies.append(dict(_status=423, error='busy', code='input-owned', blocking_task_id=self.ID))
        reply = self.call(self.USB)
        self.assertEqual([row[0] for row in self.calls], ['POST'])
        self.assertEqual((reply['status'], reply['code'], reply['blocking_task_id']), (423, 'input-owned', self.ID))
        self.assertFalse(reply['ok'] or reply['unknown'] or reply['started'])

    def test_slow_poll_keeps_the_accepted_task_and_stops(self):
        self.replies.extend([dict(task=self.task(self.VERIFY)),
                             b'HTTP/1.1 200 OK\r\nContent-Length: 80\r\n\r\n{'])
        with mock.patch.object(mcp, 'WAIT_CALL_BUDGET_SECONDS', .45):
            reply = self.call(self.VERIFY)
        self.assertEqual([row[0] for row in self.calls], ['POST', 'GET'])
        self.assertEqual(reply['task_id'], self.ID)
        self.assertTrue(reply['timed_out'] and reply['unknown'])
        self.assertFalse(reply['ok'])
        self.assertLess(reply['elapsed_s'], .95)

    def test_normal_and_lost_reply_never_repeat_submission(self):
        for name in (self.VERIFY, self.USB):
            for lost in (False, True):
                with self.subTest(name=name, lost=lost):
                    self.calls.clear()
                    initial = dict(task=self.task(name))
                    if name == self.USB:
                        initial.update(mode='usb-only', available=True, ok=True)
                    if lost:
                        self.replies.append(None)
                    self.replies.extend([initial, dict(task=self.task(name, True))])
                    if name == self.USB:
                        self.replies.append(dict(self.TARGET, board_serial=self.SERIAL, present=True))
                    reply = self.call(name, wait_seconds=3)
                    self.assertTrue(reply['ok'] and reply['entered'], reply)
                    self.assertEqual(reply['task_id'], self.ID)
                    self.assertEqual([row[0] for row in self.calls], ['POST'] + ['GET'] * (1 + lost + (name == self.USB)))
                    self.assertTrue(all(row[3] == self.client_id for row in self.calls))
                    self.assertEqual(self.calls[0][2]['request_id'], self.REQUEST)
                    scope = dict(serial=[self.SERIAL]) if name == self.USB else {}
                    if lost:
                        self.assertEqual(self.calls[1][1:3], ('/api/task', dict(scope, request_id=[self.REQUEST],
                                                                               lookup_actor=['web'])))
                    self.assertEqual(self.calls[1 + lost][1:3], ('/api/task', dict(scope, id=[self.ID])))


BINARY = os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY', '')
if not BINARY:
    BINARY = str(Path(__file__).resolve().parents[1] / 'build' /
                 ('decklab-mcp-gateway.exe' if os.name == 'nt' else 'decklab-mcp-gateway'))


@unittest.skipUnless(Path(BINARY).is_file(), 'native MCP gateway not built')
class InstalledGatewayTests(unittest.TestCase):
    def test_adb_wiring_uses_the_web_attachment_and_device_scope(self):
        from test_flash_discovery_integration import automatic_flashing

        serial = 'WIRING-FIXTURE'
        with self.https_owner_gateway(automatic_flashing([(serial, 'wiring-board')])) as (fixture, _, rpc, _):
            device = fixture.manager.resolve('wiring-board')
            device.present = True
            device.board.attach(device)
            connection = device.connection_id
            scope = {'key': device.key, 'serial': serial, 'connection_id': connection}
            grant, _ = fixture.grants.issue('device', serial)
            maintainer, _ = fixture.grants.issue('device', serial, role='maintainer')
            attachment_grant, _ = fixture.grants.issue('connection', key=device.key, connection_id=connection)
            expected = {'serial': serial, 'connection_id': connection, 'usb_port': '2-3.1', 'boot_id': 'fixture-boot'}

            def verify(token, connection_id=connection):
                return rpc(token, 'tools/call', {'name': 'verify_adb_wiring', 'arguments': {
                    'device': device.key, 'connection_id': connection_id}})

            with mock.patch('decklab_core.board_cases.platform_tools.adb_executable', return_value='fixture-adb'), \
                    mock.patch('decklab_core.usb_topology.usb_device', return_value={
                        'generation': 'fixture-usb', 'speed_mbps': 5000}), \
                    mock.patch('decklab_core.board_cases.find_transport',
                               return_value=(expected['usb_port'], 'fixture-adb-transport',
                                             dict(expected, usb_generation='fixture-usb'))) as binding:
                status, web = api_request(fixture.url, '/api/hardware', fixture.token,
                                          query={**scope, 'adb_binding': '1'})
                self.assertEqual((status, web['adb_binding']), (200, expected))
                self.assertEqual(verify(fixture.token)['result']['structuredContent'], web)
                self.assertEqual(verify(grant)['result']['structuredContent'], web)
                self.assertEqual(verify(maintainer)['result']['structuredContent'], web)
                self.assertIn('error', verify(attachment_grant))
                self.assertTrue(verify(fixture.token, 'previous-connection')['result']['isError'])
                self.assertTrue(verify(maintainer, 'previous-connection')['result']['isError'])
                self.assertEqual(binding.call_count, 4)
                self.assertEqual(device.adb_wiring['path'], expected['usb_port'])
                self.assertEqual(device.adb_wiring['generation'], 'fixture-usb')
                self.assertEqual(fixture.manager.adb_usb_paths[serial], expected['usb_port'])
            with mock.patch('decklab_core.board_cases.adb_binding', return_value={
                    **expected, 'connection_id': 'different-connection'}):
                self.assertTrue(verify(grant)['result']['isError'])

    def test_terminal_pages_preserve_bytes_and_reject_a_replaced_attachment(self):
        with self.https_owner_gateway() as (fixture, _, rpc, _):
            device = fixture.device
            contents = '控制台'.encode() + b'\xff\x00\x1b[0m'
            with device.cv:
                device.history_loaded = True
                device.base = 10
                device.buf[:] = contents
            connection = device.connection_id

            def read(**arguments):
                return rpc(fixture.token, 'tools/call', {'name': 'read_terminal', 'arguments': {
                    'device': device.key, 'connection_id': connection, 'limit': 4, **arguments}})['result']

            _, web = api_request(fixture.url, '/api/session', fixture.token, query={
                'key': device.key, 'connection_id': connection, 'off': 1, 'window': 'page', 'max_bytes': 4,
                'include_owner': 1})
            first = read(mode='page', offset=1)['structuredContent']
            self.assertEqual(first, web)
            self.assertIsNone(first['input_owner'])
            self.assertEqual((first['start_off'], first['off'], first['gap'], first['head_off']),
                             (10, 14, True, 10 + len(contents)))
            assembled, page = base64.b64decode(first['data_b64']), first
            while page['more']:
                previous = page['off']
                page = read(mode='page', offset=previous)['structuredContent']
                self.assertEqual((page['start_off'], page['gap']), (previous, False))
                self.assertGreater(page['off'], previous)
                assembled += base64.b64decode(page['data_b64'])
            self.assertEqual(assembled, contents)
            tail = read()['structuredContent']
            self.assertEqual(tail['data'].encode(), contents[-4:])
            self.assertEqual(tail['truncated_bytes'], len(contents) - 4)
            self.assertNotIn('data_b64', tail)
            self.assertTrue(read(connection_id='previous-attachment')['isError'])
            fixture.send.assert_not_called()

    def test_command_serial_reuses_web_capture_and_rejects_other_task_owners(self):
        from test_flash_discovery_integration import automatic_flashing

        boards = [('SERIAL-A', 'board-a'), ('SERIAL-B', 'board-b')]
        with self.https_owner_gateway(automatic_flashing(boards)) as (fixture, _, rpc, _):
            serial, key = boards[0]
            device = fixture.manager.resolve(key)
            device.board.attach(device)
            connection = device.connection_id
            grant, details = fixture.grants.issue('device', serial)
            other, _ = fixture.grants.issue('device', boards[1][0])
            attachment, _ = fixture.grants.issue('connection', key=key, connection_id=connection)
            with device.cv:
                device.history_loaded = True
                device.base = 10
                device.buf[:] = b'captured output\xff'
            store = fixture.manager.tasks.store
            targets = [{'serial': serial, 'connection_id': connection}]
            receipt = {'adb_receipt': {'serial_window': {'start_off': 8, 'connection_id': connection}}}
            task = store.create('adb-command', details['actor'], '', targets)
            owner_task = store.create('adb-command', 'web', '', targets)
            for task_id in (task, owner_task):
                store.update(task_id, result=receipt)

            def read(token, **changes):
                return rpc(token, 'tools/call', {'name': 'read_command_serial', 'arguments': {
                    'device': key, 'task_id': task, 'limit': 8, **changes}})['result']

            with mock.patch.object(device, 'present', True), mock.patch.object(device, 'fd', 98765):
                status, web = api_request(fixture.url, '/api/session', fixture.token, query={
                    'key': key, 'serial': serial, 'connection_id': connection, 'sid': 'serial', 'window': 'page',
                    'off': 8, 'wait': 0, 'max_bytes': 8})
                self.assertEqual(status, 200, web)
                result = read(grant)['structuredContent']
                self.assertEqual(result, {**web, 'task_id': task, 'connection_id': connection, 'command_start_off': 8})
                self.assertEqual((result['task_id'], result['connection_id'], result['command_start_off'],
                                  result['gap']), (task, connection, 8, True))
                next_page = read(fixture.token, offset=result['off'],
                                 connection_id=result['connection_id'])['structuredContent']
                self.assertEqual(base64.b64decode(result['data_b64']) + base64.b64decode(next_page['data_b64']),
                                 b'captured output\xff')
                self.assertFalse(next_page['more'])
                self.assertTrue(read(grant, task_id=owner_task)['isError'])
                self.assertTrue(read(other)['isError'])
                self.assertTrue(read(attachment)['isError'])
                self.assertTrue(read(fixture.token, device=boards[1][1])['isError'])
                self.assertTrue(read(grant, offset=7, connection_id=connection)['isError'])
                self.assertTrue(read(grant, offset=result['off'])['isError'])
                with mock.patch.object(device, 'connection_id', 'replacement-serial'):
                    self.assertTrue(read(fixture.token)['isError'])

    def test_terminal_screen_matches_web_for_owner_and_attachment_grant(self):
        from decklab_core.terminal_backend import SharedTerminal

        with self.https_owner_gateway() as (fixture, _, rpc, _):
            device = fixture.device
            connection = device.connection_id

            def read(token, connection_id=connection):
                return rpc(token, 'tools/call', {'name': 'read_terminal_screen', 'arguments': {
                    'device': device.key, 'connection_id': connection_id}})['result']

            terminal = SharedTerminal('serial')
            terminal.state = {'off': 8, 'revision': 1, 'geometry': {'cols': 80, 'rows': 24},
                              'data': base64.b64encode(b'current screen').decode('ascii'),
                              'pending': '', 'adapter_state': {}}
            with mock.patch.object(device.terminal, 'screen', terminal):
                status, web = api_request(fixture.url, '/api/session', fixture.owner_token, query={
                    'key': device.key, 'connection_id': connection, 'screen': '1'})
                self.assertEqual(status, 200)
                for token in (fixture.owner_token, fixture.token):
                    result = read(token)['structuredContent']
                    self.assertTrue(result['available'])
                    self.assertEqual(result['off'], web['off'])
                    self.assertEqual(result['terminal_snapshot'], {
                        key: web['terminal_snapshot'][key] for key in ('data', 'pending', 'geometry')})
                    self.assertEqual(result['input_owner'], web['input_owner'])
                    self.assertTrue(read(token, 'previous-attachment')['isError'])
            self.assertFalse(read(fixture.token)['structuredContent']['available'])
            fixture.send.assert_not_called()

    def test_flash_history_tool_filters_the_same_records_as_web(self):
        from decklab_core.flash_store import FlashStore
        from test_flash_discovery_integration import automatic_flashing

        known = [('FIXTURE-BOARD', 'board-a'), ('FIXTURE-OTHER', 'board-b')]
        with self.https_owner_gateway(automatic_flashing(known)) as (fixture, _, rpc, _):
            store = fixture.manager.tasks.store
            target, generation = 'a' * 24, 'b' * 24
            offline = store.create('flash', 'web', '', [{'serial': '', 'connection_id': 'original-usb'}])
            ram = store.create('ram-boot', 'web', '', [{'serial': 'FIXTURE-BOARD', 'connection_id': 'original-uart'}])
            store.create('identify', 'web', '', [{'serial': 'FIXTURE-BOARD', 'connection_id': 'original-uart'}])
            with fixture.store.lock, fixture.store.db:
                fixture.store.db.execute(
                    "INSERT INTO flash_targets(id,generation,document,seen,present) VALUES(?,?,'{}',0,0)",
                    (target, generation))
                fixture.store.db.execute('INSERT INTO task_flash_targets VALUES(?,?,?)', (offline, target, generation))

            def records(token=fixture.token, **extra):
                arguments = {'name': 'list_tasks', 'arguments': {'category': 'flashing', **extra}}
                reply = rpc(token, 'tools/call', arguments)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            query = {'category': 'flashing', 'limit': 1, 'offset': 0}
            status, web = api_request(fixture.url, '/api/tasks', fixture.token, query=query)
            self.assertEqual(status, 200, web)
            self.assertEqual(records(limit=1), web)
            self.assertEqual([task['id'] for task in web['tasks']], [ram])
            self.assertEqual([task['id'] for task in records(device='board-a', connection_id='original-uart')['tasks']], [ram])
            self.assertEqual(records(device='board-a', connection_id='other-uart')['tasks'], [])
            self.assertEqual([task['id'] for task in records(target_id=target)['tasks']], [offline])
            self.assertEqual(records(target_id='c' * 24)['tasks'], [])
            scoped, grant = fixture.grants.issue('device', serial='FIXTURE-BOARD')
            self.assertEqual(records(scoped, target_id=target)['tasks'], [])

            flash = FlashStore(fixture.store)
            flash.initialize_details(offline, {'operation': 'flash'})
            for index in range(101):
                flash.append_event(offline, {'event': 'command', 'command': f'fixture {index}'})

            def events(task_id, token=fixture.token, **extra):
                return rpc(token, 'tools/call', {'name': 'get_flash_events',
                    'arguments': {'task_id': task_id, **extra}})['result']

            status, web_page = api_request(fixture.url, '/api/flash-events', fixture.token, query={'id': offline})
            self.assertEqual(status, 200, web_page)
            self.assertEqual(events(offline)['structuredContent'], web_page)
            self.assertEqual(events(offline, target={'target_id': target, 'target_generation': generation})
                             ['structuredContent'], web_page)
            self.assertTrue(web_page['has_more'])
            last = events(offline, after=web_page['next_after'])['structuredContent']
            self.assertEqual([row['cursor'] for row in last['events']], [101])
            self.assertFalse(last['has_more'])
            self.assertTrue(events(offline, scoped)['isError'])

            flash.initialize_details(ram, {'operation': 'ram-boot'})
            flash.append_event(ram, {'event': 'command', 'command': 'fixture RAM boot', 'status': 'OKAY'})
            status, ram_page = api_request(fixture.url, '/api/flash-events', fixture.token, query={'id': ram, 'after': 0})
            self.assertEqual(status, 200, ram_page)
            self.assertEqual(events(ram)['structuredContent'], ram_page)
            self.assertEqual([(row['command'], row['status']) for row in ram_page['events']],
                             [('fixture RAM boot', 'OKAY')])

            stream = store.create('flash', 'web', '', [{'serial': 'FIXTURE-BOARD', 'connection_id': 'original-uart'}])
            flash.initialize_details(stream, {'operation': 'stream'})
            flash.append_event(stream, {'event': 'progress', 'phase': 'streaming-image', 'done': 2048, 'total': 4096})
            status, stream_page = api_request(fixture.url, '/api/flash-events', fixture.token, query={'id': stream})
            self.assertEqual(status, 200, stream_page)
            self.assertEqual(events(stream)['structuredContent'], stream_page)
            self.assertEqual([(row['done'], row['total']) for row in stream_page['events']], [(2048, 4096)])

            own, wrong = (store.create('flash', grant['actor'], '', [{'serial': serial, 'connection_id': 'previous'}])
                          for serial in ('FIXTURE-BOARD', 'FIXTURE-OTHER'))
            for task_id in (own, wrong):
                flash.initialize_details(task_id, {'operation': 'flash'})
                flash.append_event(task_id, {'event': 'command', 'command': 'scoped command'})
            self.assertEqual(events(own, scoped)['structuredContent']['events'][0]['command'], 'scoped command')
            self.assertTrue(events(wrong, scoped)['isError'])

    @unittest.skipUnless(sys.platform == 'linux' and hasattr(os, 'pidfd_open'),
                         'the production registry fixture needs Linux pidfd support')
    def test_mcp_resolves_download_target_from_the_same_native_control_task_as_web(self):
        self._check_download_target_resolution('owner')

    @unittest.skipUnless(sys.platform == 'linux' and hasattr(os, 'pidfd_open'),
                         'the production registry fixture needs Linux pidfd support')
    def test_fleet_maintainers_can_resolve_the_authorized_download_target(self):
        for purpose in ('web', 'mcp'):
            with self.subTest(purpose=purpose):
                self._check_download_target_resolution(purpose)

    def _check_download_target_resolution(self, purpose):
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.device import Device
        from decklab_core.fleet_maintenance import COOKIE, Ticket
        from decklab_core.hardware import HardwareBook
        from decklabctl import Client, ClientError
        from test_flash_discovery_integration import automatic_flashing, usb_candidate

        @contextmanager
        def open_registry(base):
            with mock.patch.dict(os.environ, DECKLAB_REGISTRY_OWNER='go'), station_lock(base) as guard, \
                    station_registry(guard, gateway=Path(BINARY)) as registry:
                yield registry

        serial, label = 'FIXTURE-DOWNLOAD', 'board-download'
        station = automatic_flashing([(serial, label)], open_registry=open_registry)
        with self.https_owner_gateway(station) as (fixture, _, rpc, _):
            manager = fixture.manager
            manager.agent_grants = manager.tasks.agent_grants = fixture.grants
            device = Device('fixture-uart', 'fixture-uart-path', manager)
            device.present = True
            device.board = manager.boards[serial]
            device.board.attach(device)
            manager.devices[device.by_path] = device
            manager.board_registry.attach_connection(serial, device.connection_id)
            manager.hardware = HardwareBook({'boards': {serial: {'enter-download': {
                'argv': [sys.executable, '-c', 'pass'], 'allow_agent': True,
            }}}})
            fixture.executor.candidates = [usb_candidate(port=(1, 5), serial='UNRELATED', strong=True)]
            candidate = usb_candidate(serial=serial, strong=True)
            candidate.update(mode='loader', serial_source='eeprom')
            candidate['identity']['eeprom-serial'] = serial
            scoped, _ = fixture.grants.issue('device', serial=serial)
            attachment = {'serial': serial, 'connection_id': device.connection_id, 'usb_port': '1-4',
                          'usb_generation': 'source-usb'}
            request_id = 'fixture-original-usb-transition'
            start = {'device': device.key, 'connection_id': device.connection_id, 'kind': 'hardware-enter-download',
                     'request_id': request_id, 'wiring_revision': '', 'resolve_flash_target': True}
            token, actor = fixture.token, 'web'
            if purpose != 'owner':
                ticket = Ticket('fixture-node', serial, serial, device.connection_id, 'fixture-project',
                                purpose, purpose + '-control-nonce', int(time.time()) + 90)
                token, grant = fixture.grants.issue('device', serial, ttl=300, role='maintainer', fleet=ticket)
                actor = grant['actor']
                fixture.control.fleet_node = SimpleNamespace(maintenance_allowed=lambda node, board:
                    (node, board) == ('fixture-node', serial))

            def call(name, token=fixture.token, **args):
                return rpc(token, 'tools/call', {'name': name, 'arguments': args})['result']

            address = f'https://127.0.0.1:{fixture.control.https_port}'
            tls = ssl.create_default_context(cadata=fixture.control.https_ca)

            def browser(route, payload=None):
                data = json.dumps(payload).encode() if payload is not None else None
                req = Request(address + route, data, headers={'Origin': address,
                    'Content-Type': 'application/json', 'Cookie': COOKIE + '=' + token})
                with urlopen(req, context=tls, timeout=4) as reply:
                    return json.load(reply)

            def power(argv, timeout, check, cleanup_failed, outcome):
                check()
                outcome('issued')
                fixture.executor.candidates.append(candidate)
                outcome('acknowledged')
                return {'exit_code': 0}

            post = Client.post

            def lose_response(client, route, **payload):
                result = post(client, route, **payload)
                if route == '/api/task-start' and payload.get('request_id') == request_id:
                    raise ClientError('response disappeared after admission')
                return result

            ask = Client.request

            def old_contract(client, route, *args, **kwargs):
                response = ask(client, route, *args, **kwargs)
                if route == '/api/capabilities':
                    response['flashing'].pop('download_target_resolution_field')
                return response

            with mock.patch('decklab_core.native_control_download.adb_binding', return_value=attachment), \
                    mock.patch('decklab_core.native_control_download.usb_device', return_value={'generation': 'source-usb'}), \
                    mock.patch('decklab_core.native_control_download.download_ports', return_value=[[1, 4]]), \
                    mock.patch('decklab_core.hardware.run_command', side_effect=power) as sent:
                self.assertTrue(call('start_task', **dict(start, kind='hardware-power-off'))['isError'])
                self.assertTrue(call('start_task', scoped, **start)['isError'])
                if purpose != 'owner':
                    operator, _ = fixture.grants.issue('device', serial, role='operator')
                    other, _ = fixture.grants.issue('device', 'ANOTHER-BOARD', role='maintainer')
                    self.assertTrue(call('start_task', operator, **start)['isError'])
                    self.assertTrue(call('start_task', other, **start)['isError'])
                    status, claim = api_request(fixture.url, '/api/input-claim', operator,
                        payload={'key': device.key, 'scope': 'board', 'ttl': 60})
                    self.assertEqual(status, 200, claim)
                    if purpose == 'mcp':
                        denied = call('start_task', token, **start)
                        self.assertTrue(denied['isError'], denied)
                    else:
                        fields = {key: value for key, value in start.items() if key != 'device'}
                        with self.assertRaises(HTTPError) as blocked:
                            browser('/api/task-start', dict(fields, key=device.key, serial=serial))
                        self.assertEqual(blocked.exception.code, 423)
                    status, released = api_request(fixture.url, '/api/input-release', operator,
                        payload={'key': device.key, 'scope': 'board', 'execution_lease': claim['execution_lease']})
                    self.assertEqual(status, 200, released)
                else:
                    with mock.patch.object(Client, 'request', old_contract):
                        unsupported = call('start_task', **start)
                        self.assertIn('unsupported-contract', unsupported['content'][0]['text'])
                sent.assert_not_called()
                if purpose == 'web':
                    caps = browser('/api/flash-capabilities?' + urlencode({'key': device.key, 'serial': serial}))
                    self.assertTrue(caps['controlled_download_supported'], caps)
                    fields = {key: value for key, value in start.items() if key != 'device'}
                    task_id = browser('/api/task-start', dict(fields, key=device.key, serial=serial))['task']['id']
                else:
                    with mock.patch.object(Client, 'post', lose_response):
                        submitted = call('start_task', token, **start)
                    self.assertFalse(submitted.get('isError'), submitted)
                    task_id = submitted['structuredContent']['task']['id']
                deadline = time.monotonic() + 5
                while time.monotonic() < deadline:
                    task = (browser('/api/task?request_id=' + request_id)['task'] if purpose == 'web' else
                            call('get_task', token, request_id=request_id)['structuredContent']['task'])
                    if task['state'] not in ('queued', 'running'):
                        break
                    time.sleep(.02)
                self.assertEqual(task['state'], 'completed', task)
                self.assertEqual(task['id'], task_id)
                self.assertEqual(task['actor'], actor)
                self.assertEqual(task['outcome'], 'observed', task)
                status, web = api_request(fixture.url, '/api/task', fixture.token, query={'id': task_id})
                self.assertEqual(status, 200, web)
                self.assertEqual(task, web['task'])
                target = task['result']['flash_target']
                self.assertEqual(target['serial'], serial)
                record = manager.flash_discovery.get(target['target_id'], target['target_generation'])
                self.assertEqual(record['document']['device']['port_path'], [1, 4])
                selector = {key: target[key] for key in ('target_id', 'target_generation')}
                capabilities = call('flash_capabilities', target=selector)
                self.assertEqual(capabilities['structuredContent']['board_serial'], serial)
                if purpose == 'web':
                    self.assertEqual(browser('/api/flash-capabilities?' + urlencode(selector))['board_serial'], serial)
                elif purpose == 'mcp':
                    caps = call('flash_capabilities', token, target=selector)['structuredContent']
                    self.assertEqual(caps['board_serial'], serial)
                self.assertTrue(call('flash_capabilities', target=dict(selector, target_generation='stale'))['isError'])
                self.assertFalse(fixture.executor.executions)
                sent.assert_called_once()

    def test_reboot_to_bootrom_skips_firmware_that_enumerates_before_the_reset_takes_effect(self):
        # Acceptance task dcaec3fe...: SPL finished DDR training after the
        # controller acknowledged the reset and enumerated before BootROM ran.
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.device import Device
        from decklab_core.hardware import HardwareBook
        from test_flash_discovery_integration import automatic_flashing, usb_candidate

        @contextmanager
        def open_registry(base):
            with mock.patch.dict(os.environ, DECKLAB_REGISTRY_OWNER='go'), station_lock(base) as guard, \
                    station_registry(guard, gateway=Path(BINARY)) as registry:
                yield registry

        serial = 'FIXTURE-SPL-HANG'
        station = automatic_flashing([(serial, 'board-spl-hang')], open_registry=open_registry)
        with self.https_owner_gateway(station) as (fixture, _, rpc, _):
            manager = fixture.manager
            device = Device('fixture-uart', 'fixture-uart-path', manager)
            device.present = True
            device.board = manager.boards[serial]
            device.board.attach(device)
            manager.devices[device.by_path] = device
            manager.board_registry.attach_connection(serial, device.connection_id)
            manager.hardware = HardwareBook({'boards': {serial: {'enter-download': {
                'argv': [sys.executable, '-c', 'pass'], 'allow_agent': True,
            }}}})
            spl = usb_candidate()
            spl.update(mode='loader', chip='spacemit,k3')
            spl['device']['usb_address'] = 6
            loader = usb_candidate(serial=serial, strong=True)
            loader.update(mode='loader', serial_source='eeprom')
            loader['identity']['eeprom-serial'] = serial
            executor = fixture.executor
            executor.candidates = [usb_candidate(port=(1, 5), serial='UNRELATED', strong=True)]
            discover = executor.discover
            probed = []

            def reset_lands_after_spl_answered(argv, probe=False, device=None, check=lambda: None, link_token=None):
                result = discover(argv, probe=probe, device=device, check=check, link_token=link_token)
                if probe and device is not None:
                    probed.append(device.get('usb_address'))
                    if device.get('usb_address') == 6:
                        executor.candidates = [value for value in executor.candidates if value is not spl] + [loader]
                return result

            executor.discover = reset_lands_after_spl_answered

            def power(argv, timeout, check, cleanup_failed, outcome):
                check()
                outcome('issued')
                executor.candidates.append(spl)
                outcome('acknowledged')
                return {'exit_code': 0}

            attachment = {'serial': serial, 'connection_id': device.connection_id, 'usb_port': '1-4',
                          'usb_generation': 'source-usb'}
            with mock.patch('decklab_core.native_control_download.adb_binding', return_value=attachment), \
                    mock.patch('decklab_core.native_control_download.usb_device', return_value={'generation': 'source-usb'}), \
                    mock.patch('decklab_core.native_control_download.download_ports', return_value=[[1, 4]]), \
                    mock.patch('decklab_core.hardware.run_command', side_effect=power) as sent:
                reply = rpc(fixture.token, 'tools/call', {'name': 'reboot_to_bootrom', 'arguments': {
                    'device': device.key, 'request_id': 'fixture-spl-hang-reentry', 'wait_seconds': 30}})['result']
            self.assertFalse(reply.get('isError'), reply)
            result = reply['structuredContent']
            self.assertTrue(result['ok'], result)
            self.assertEqual((result['state'], result['outcome'], result['timed_out']), ('completed', 'observed', False))
            self.assertEqual(result['flash_target']['serial'], serial)
            self.assertEqual(probed, [6, 7], 'the SPL enumeration was released and the next one verified')
            sent.assert_called_once()
            status, receipt = api_request(fixture.url, '/api/task', fixture.token, query={'id': result['task_id']})
            self.assertEqual(status, 200, receipt)
            download = receipt['task']['flash']['control_download']
            self.assertTrue(download['published'])
            self.assertEqual(download['candidate']['target_generation'], result['flash_target']['target_generation'])
            self.assertIn(download['candidate']['target_id'], [row['target_id'] for row in download['baseline']],
                          'the discarded SPL generation joins the baseline')
            record = manager.flash_discovery.get(result['flash_target']['target_id'],
                                                 result['flash_target']['target_generation'])
            self.assertEqual(record['document']['device']['usb_address'], 7)

    def test_boot_search_pages_and_counts_the_original_results_while_the_log_grows(self):
        with self.https_owner_gateway() as (fixture, _, rpc, _):
            now = datetime.now().replace(microsecond=0)
            root = Path(fixture.device.stable_dir())
            root.mkdir(parents=True, exist_ok=True)
            log = root / ('serial-' + now.strftime('%Y%m%d') + '.log')

            def line(seconds, label):
                stamp = (now - timedelta(seconds=seconds)).isoformat(sep=' ')
                return f'{stamp}  match {label}\n'

            def search(**arguments):
                reply = rpc(fixture.token, 'tools/call', {'name': 'search_boots', 'arguments': {
                    'device': fixture.device.key, 'query': 'match', 'limit': 2, **arguments}})
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            boot = (now - timedelta(seconds=50)).isoformat(sep=' ') + '  U-Boot 2026.01\n'
            log.write_text(boot + ''.join(line(seconds, str(seconds)) for seconds in (40, 30, 20, 10)),
                           encoding='utf-8')
            first = search(recent=True)
            self.assertEqual([row['excerpt'].split()[-1] for row in first['results']], ['10', '20'])
            self.assertNotIn('total', first)
            newest = first['results'][0]
            self.assertEqual(first['anchor'], {'file': newest['file'], 'file_off': newest['file_off']})
            with log.open('a', encoding='utf-8') as output:
                output.write(line(5, 'new'))

            continuation = dict(first['bounds'], anchor_file=newest['file'], anchor_off=newest['file_off'])
            self.assertEqual(search()['results'][0]['excerpt'].split()[-1], 'new')
            page = search(offset=first['next_offset'], **continuation)
            self.assertEqual([row['excerpt'].split()[-1] for row in page['results']], ['30', '40'])
            self.assertEqual(search(count=True, **continuation)['total'], 4)

    def test_archive_tools_use_the_same_capture_selection_and_access_rules_as_web(self):
        with self.https_owner_gateway() as (fixture, _, rpc, _):
            device = fixture.device
            old_capture = 'a' * 24
            root = Path(device.stable_dir())
            old_root = root.with_name(old_capture)
            old_root.mkdir(parents=True)
            root.mkdir(exist_ok=True)
            file = 'serial-20261001.log'
            (old_root / file).write_text('2026-10-01 09:59:00  U-Boot 2026.01\n'
                                       '2026-10-01 10:00:00  saved output\n', encoding='utf-8')

            def tool(name, token=fixture.owner_token, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': {
                    'device': device.key, 'archive_connection': old_capture, **arguments}})['result']

            status, web = api_request(fixture.url, '/api/boot-search', fixture.owner_token, query={
                'key': device.key, 'archive_connection': old_capture, 'q': 'saved'})
            self.assertEqual(status, 200, web)
            self.assertEqual(tool('search_boots', query='saved')['structuredContent'], web)
            match, = web['results']
            self.assertEqual(tool('list_logs')['structuredContent']['archive_connection'], old_capture)
            self.assertIn('saved output', tool('read_boot', boot_id=match['id'])['structuredContent']['data'])
            page = tool('read_archive_log', file=file, offset=match['file_off'])['structuredContent']
            self.assertIn('saved output', json.dumps(page))
            status, preview = api_request(fixture.url, '/api/boot-log', fixture.owner_token, query={
                'key': device.key, 'archive_connection': old_capture, 'id': match['id'],
                'view': 'preview', 'file': file, 'off': match['file_off'], 'complete': 'auto'})
            self.assertEqual(status, 200, preview)
            result = tool('read_log_preview', boot_id=match['id'], complete_small=True,
                          cursor={'file': file, 'off': match['file_off']})['structuredContent']
            self.assertEqual(result, preview)
            self.assertTrue(result['complete'])
            self.assertEqual(tool('list_archived_commands')['structuredContent']['commands'], [])
            for name, args in [('list_logs', {}), ('search_boots', {'query': 'saved'}),
                               ('read_boot', {'boot_id': match['id']}), ('read_archive_log', {'file': file}),
                               ('read_log_preview', {'boot_id': match['id']}),
                               ('list_archived_commands', {})]:
                self.assertTrue(tool(name, fixture.token, **args)['isError'])
            fixture.send.assert_not_called()

    def test_recent_log_line_sharing_and_recorded_commands_use_web_results(self):
        from test_archive_connections import NAME, write_capture

        with self.https_owner_gateway() as (fixture, _, rpc, _):
            device = fixture.device
            original_connection_token = fixture.token
            device.record = fixture.manager.store.bind({'serial': 'FIXTURE-BOARD', 'serial_source': 'device-tree'},
                                                       device.by_path, device.dev, 'fixture-board')
            device.board.attach(device)
            fixture.manager.boards[device.serial] = device.board
            token, _ = fixture.grant_store.issue('device', device.serial)
            root = Path(device.stable_dir())
            write_capture(root.parent, root.name, 'share this exact line')
            logfile = root / NAME
            device.logpath = str(logfile)
            fixture.manager.store.record_session_input(device.serial, 'serial', 'web', ['uname -a'])

            def tool(name, authorization=token, **extra):
                return rpc(authorization, 'tools/call', {'name': name, 'arguments': {'device': device.key, **extra}})

            def result(name, **extra):
                reply = tool(name, **extra)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            for name, route, query in (
                ('read_live_log_preview', '/api/log', {'view': 'live'}),
                ('list_recorded_commands', '/api/commands', {}),
            ):
                status, web = api_request(fixture.url, route, token, query={'key': device.key, **query})
                self.assertEqual(status, 200, web)
                self.assertEqual(result(name), web)
            self.assertEqual(result('list_recorded_commands')['commands'][0]['command'], 'uname -a')
            live = result('read_live_log_preview')
            shared, = [row for row in live['lines'] if 'share this exact line' in row['text']]
            with logfile.open('ab') as stream:
                stream.write(b'more rows\n' * 160)
            self.assertNotIn(shared, result('read_live_log_preview')['lines'])
            location = result('create_log_line_link', file=live['file'], offset=shared['off'])['path']
            self.assertEqual(parse_qs(urlsplit(location).fragment), {
                'device': [device.serial], 'log': [live['file']], 'at': [str(shared['off'])],
            })
            self.assertIn(shared['text'], json.dumps(result('read_archive_log', file=live['file'], offset=shared['off'])))

            entries = rpc(original_connection_token, 'tools/list', {})['result']['tools']
            self.assertNotIn('read_live_log_preview', {entry['name'] for entry in entries})
            self.assertIn('error', tool('read_live_log_preview', original_connection_token))
            fixture.send.assert_not_called()

    def test_log_preview_reuses_web_cursors_and_follows_appended_output(self):
        from test_archive_connections import NAME, write_capture

        with self.https_owner_gateway() as (fixture, _, rpc, _):
            device = fixture.device
            root = Path(device.stable_dir())
            write_capture(root.parent, device.connection_id, '串口输出 000')
            log = root / NAME
            with log.open('a', encoding='utf-8') as output:
                for index in range(1, 300):
                    output.write(f'2026-11-16 10:00:02  串口输出 {index:03d}\n')

            def call(**arguments):
                return rpc(fixture.token, 'tools/call', {'name': 'read_log_preview', 'arguments': {
                    'device': device.key, 'file': NAME, **arguments}})['result']

            def preview(cursor=None):
                status, web = api_request(fixture.url, '/api/log', fixture.token, query={
                    'key': device.key, 'file': NAME, 'view': 'preview', **(cursor or {})})
                self.assertEqual(status, 200, web)
                self.assertEqual(call(cursor=cursor)['structuredContent'], web)
                return web

            first = preview()
            second = preview(first['next'])
            self.assertEqual(second['range']['start'], first['range']['end'])
            self.assertEqual(preview(second['previous']), first)
            target = second['lines'][8]
            self.assertEqual(preview({'seek': target['off'] + 25})['lines'][0], target)
            tail = preview({'tail': 1})
            self.assertIn('串口输出 299', tail['lines'][-1]['text'])
            with log.open('a', encoding='utf-8') as output:
                output.write('2026-11-16 10:00:03  新输出\n')
            appended, = preview({'after': tail['range']['end']})['lines']
            self.assertEqual(appended['off'], tail['range']['end'])
            self.assertIn('新输出', appended['text'])
            self.assertTrue(call(cursor={'tail': 1, 'seek': 0})['isError'])
            self.assertTrue(call(cursor={'file': 'another.log', 'off': 0})['isError'])
            self.assertTrue(call(boot_id='also-requested')['isError'])
            fixture.send.assert_not_called()

    def test_serial_diagnostics_match_web_with_board_and_task_scope(self):
        from test_flash_discovery_integration import automatic_flashing

        serial, key = 'FIXTURE-DIAGNOSTICS-A', 'diagnostics-a'
        previous = 'previous-uart'
        known = [(serial, key), ('FIXTURE-DIAGNOSTICS-B', 'diagnostics-b')]
        with self.https_owner_gateway(automatic_flashing(known)) as (fixture, _, rpc, base), \
                mock.patch('decklab_core.device.LOG_ROOT', base), tempfile.TemporaryFile() as port:
            device = fixture.manager.resolve(key)
            device.board.attach(device)
            connection = device.connection_id
            grant, details = fixture.grants.issue('device', serial)
            other, _ = fixture.grants.issue('device', known[1][0])
            attachment, _ = fixture.grants.issue('connection', key=key, connection_id=connection)
            old_event = {'at': 10, 'connection_id': previous, 'event': 'serial-archive-write-failed', 'received': 31}
            current_event = {'at': 12, 'connection_id': connection, 'event': 'serial-capture-started', 'received': 0}
            fixture.store.event(serial, 'collector', old_event['event'], json.dumps(old_event))
            with device.capture_lock:
                device.capture_events.extend([old_event, current_event])

            def tool(name, token=fixture.token, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': {
                    'device': key, **arguments}})['result']

            activity = '/api/activity'
            scope = {'key': key, 'serial': serial, 'connection_id': connection, 'capture': 1}
            name = 'get_serial_capture_events'
            with mock.patch.object(device, 'present', True), mock.patch.object(device, 'fd', port.fileno()):
                code, web = api_request(fixture.url, activity, fixture.token, query=scope)
                self.assertEqual((code, web['capture_events']), (200, [current_event, old_event]))
                self.assertEqual(tool(name, grant, connection_id=connection)['structuredContent'], web)
                self.assertEqual(tool(name, attachment)['structuredContent']['capture_events'], [current_event])
                devices = rpc(attachment, 'tools/call', {'name': 'list_devices', 'arguments': {}})
                self.assertEqual(devices['result']['structuredContent']['devices'][0]['capture_events'], [current_event])
                self.assertTrue(tool(name, grant, connection_id=previous)['isError'])
                self.assertEqual(api_request(fixture.url, activity, grant, query={
                    **scope, 'connection_id': previous})[0], 404)

                store = fixture.manager.tasks.store
                target = [{'serial': serial, 'connection_id': previous}]
                task = store.create('serial-command', details['actor'], '', target)
                owner_task = store.create('serial-command', 'web', '', target)
                start = time.mktime((2026, 10, 1, 12, 0, 0, 0, 0, -1))
                with fixture.store.lock, fixture.store.db:
                    fixture.store.db.executemany("UPDATE tasks SET state='completed',created=?,updated=? WHERE id=?",
                                                 [(start, start + 20, item) for item in (task, owner_task)])
                (Path(device.stable_dir()) / 'serial-20261001.log').write_text(
                    '2026-10-01 11:59:58  before\n2026-10-01 12:00:11  serial evidence\n'
                    '2026-10-01 12:00:21  after\n', encoding='utf-8')
                code, excerpt = api_request(fixture.url, '/api/logs', fixture.token,
                                            query={'key': key, 'serial': serial, 'task_window': task})
                self.assertEqual((code, excerpt['data']), (200, '2026-10-01 12:00:11  serial evidence\n'))
                name = 'read_task_serial_log'
                self.assertEqual(tool(name, grant, task_id=task)['structuredContent'], excerpt)
                self.assertTrue(tool(name, grant, task_id=owner_task)['isError'])
                self.assertTrue(tool(name, other, task_id=task)['isError'])
                self.assertTrue(tool(name, attachment, task_id=task)['isError'])
                self.assertTrue(tool(name, device=known[1][1], task_id=task)['isError'])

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
        slow_started, unblock = threading.Event(), threading.Event()

        def devices(_adapter, token=None, **_):
            self.assertIsNotNone(token)
            return {'sequence': 2**63 - 1}

        def replay(_access, **_):
            slow_started.set()
            if not unblock.wait(10):
                raise TimeoutError()
            return {'frame': {'id': 'fixture-frame', 'width': 1, 'height': 1},
                    'png_base64': 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a31sAAAAASUVORK5CYII='}

        with tempfile.TemporaryDirectory() as base, mock.patch('decklab_core.mcp_host.BASE', base), \
                protected_connection() as fixture, MCPHost(fixture.url, demo_gateway=gateway) as host, \
                mock.patch.object(mcp.Adapter, 'devices', devices), mock.patch.object(VisualCaseAccess, 'visual_case_replay', replay), \
                ThreadPoolExecutor(max_workers=2) as pool:
            fixture.control.mcp_host = host
            self.assertIsInstance(host._bridge, PipeToolBridge)
            self.assertTrue(host.snapshot()['mcp_enabled'], host.snapshot())
            token, _ = fixture.grant_store.issue('device', 'REPLAY-FIXTURE')

            def call_tool(name, arguments):
                status, reply = api_request(fixture.url, '/mcp', token, payload={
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
                mock.patch.object(VisualCaseAccess, 'visual_case_replay', return_value=result):
            fixture.control.mcp_host = host
            self.assertTrue(host.snapshot()['mcp_enabled'], host.snapshot())
            token, _ = fixture.grant_store.issue('device', 'REPLAY-FIXTURE')
            status, response = api_request(fixture.url, '/mcp', token, payload=payload, headers={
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
                for denied in (same_board, other_board):
                    content = call('get_board_visual_test', caller=denied, error=True, frame_id=frame['id'], **ids)
                    self.assertTrue(all(item['type'] == 'text' and image not in item['text'] for item in content))
                status, denied = api_request(fixture.url, '/mcp', all_boards, headers=headers, payload=
                    request_payload('get_board_visual_test', dict(ids, frame_id=frame['id'])))
                self.assertEqual(status, 200)
                self.assertIn('error', denied)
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

        station = automatic_flashing([('FIXTURE-A', 'board-a'), ('FIXTURE-B', 'board-b')], open_registry=open_registry)
        with mock.patch('decklab_core.board_links.file_transfer_port', side_effect=port), \
                self.https_owner_gateway(station) as (f, host, remote, _):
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
                return remote(token, method, params)['result']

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
                    if token == all_token:
                        self.assertEqual(tools['copy_file']['properties']['destination_channel']['enum'],
                                         ['serial', 'adb', 'ssh'])
                    else:
                        self.assertNotIn('copy_file', tools)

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
                artifact_id = artifact['artifact']['id']
                page = tool(board_token, 'read_download_artifact', artifact_id=artifact_id, limit=7)
                self.assertEqual((page['offset'], page['next_offset'], page['more']), (0, 7, True))
                self.assertEqual(page['sha256'], checksum)
                tail = tool(board_token, 'read_download_artifact', device=a.key, artifact_id=artifact_id,
                            offset=page['next_offset'])
                self.assertEqual((tail['size'], tail['next_offset'], tail['more']),
                                 (len(contents), len(contents), False))
                self.assertEqual(base64.b64decode(page['data_b64']) + base64.b64decode(tail['data_b64']), contents)
                eof = tool(board_token, 'read_download_artifact', artifact_id=artifact_id, offset=len(contents))
                self.assertEqual((eof['data_b64'], eof['more']), ('', False))
                args = {'artifact_id': artifact_id}
                for credential, arguments in ((all_token, args),
                                              (board_token, {**args, 'offset': len(contents) + 1}),
                                              (board_token, {**args, 'limit': 65537}),
                                              (board_token, {'artifact_id': staged['id']})):
                    denied = rpc(credential, 'tools/call', name='read_download_artifact', arguments=arguments)
                    self.assertTrue(denied.get('isError'), denied)
                self.assertEqual([row for row in observations if row[3] == '/tmp/downloaded'],
                                 [(a.key, 'ssh', 'download', '/tmp/downloaded')])

                copy_args = dict(scope, path='/tmp/from-a', to_device=b.key, to_connection_id=b.connection_id,
                                 to_path='/tmp/to-b', source_channel='ssh', destination_channel='adb',
                                 request_id='fixture-copy')
                denied = remote(board_token, 'tools/call', {'name': 'copy_file', 'arguments': copy_args})
                self.assertIn('error', denied)
                copied = wait_for_task(all_token, tool(all_token, 'copy_file', **copy_args)['task']['id'])
                self.assertEqual((copied['result']['source_channel'], copied['result']['destination_channel']), ('ssh', 'adb'))
                self.assertIn(copied['id'], {task['id'] for task in tool(all_token, 'list_tasks', device=b.key,
                                                                      category='file-transfer')['tasks']})

                web_request_id = 'fixture-web-transfer'
                status, web_copy = api_request(f.url, '/api/task-start', f.token, {
                    'kind': 'file-copy', 'key': a.key, 'serial': a.serial, 'connection_id': a.connection_id,
                    'path': '/tmp/from-web', 'to_path': '/tmp/web-target', 'to_key': b.key, 'to_serial': b.serial,
                    'to_connection_id': b.connection_id, 'source_channel': 'ssh', 'destination_channel': 'adb',
                    'request_id': web_request_id,
                })
                self.assertEqual(status, 202, web_copy)
                status, original = api_request(f.url, '/api/task', f.token, query={'request_id': web_request_id})
                self.assertEqual(status, 200, original)
                lookup = tool(f.token, 'get_task', request_id=web_request_id)['task']
                self.assertEqual(lookup['id'], web_copy['task']['id'])
                self.assertEqual(lookup['targets'], original['task']['targets'])
                self.assertEqual({target['connection_id'] for target in lookup['targets']},
                                 {a.connection_id, b.connection_id})
                isolated = rpc(all_token, 'tools/call', name='get_task', arguments={'request_id': web_request_id})
                self.assertTrue(isolated.get('isError'), isolated)
                finished = wait_for_task(f.token, lookup['id'])
                self.assertEqual((finished['state'], finished['result']['sha256']), ('completed', checksum))
                self.assertEqual([row for row in observations if row[3] == '/tmp/web-target'],
                                 [(b.key, 'adb', 'upload', '/tmp/web-target')])

                connection_scope = {'device': uart.key, 'connection_id': uart.connection_id, 'path': '/tmp/serial'}
                args = dict(connection_scope, request_id='fixture-connection-transfer')
                for channel in ('adb', 'ssh'):
                    denied = rpc(uart_token, 'tools/call', name='download_file', arguments=dict(args, channel=channel))
                    self.assertTrue(denied.get('isError'), denied)
                serial = wait_for_task(uart_token, tool(uart_token, 'download_file', **args)['task']['id'])
                self.assertEqual(serial['result']['channel'], 'serial')
                history = {'category': 'file-transfer', 'connection_id': uart.connection_id}
                status, web_history = api_request(f.url, '/api/tasks', f.token, query=history)
                self.assertEqual(status, 200, web_history)
                self.assertEqual([item['id'] for item in web_history['tasks']], [serial['id']])
                self.assertEqual(tool(f.token, 'list_tasks', device=uart.key, category='file-transfer'), web_history)
                self.assertEqual(tool(uart_token, 'list_tasks', device=uart.key, **history), web_history)
                wrong_capture = rpc(uart_token, 'tools/call', name='list_tasks', arguments={
                    'device': uart.key, **history, 'connection_id': a.connection_id})
                self.assertTrue(wrong_capture.get('isError'), wrong_capture)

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
            self.assertEqual(tools, set(host._bridge.registry.functions) - mcp.OWNER_TOOLS
                             - mcp.tool_exclusions('connection'))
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

    @contextmanager
    def https_owner_gateway(self, station=None, *, direct_queries=False):
        from decklab_core.control_server import station_mcp_host
        from decklab_core.web_tls import https_listener

        with tempfile.TemporaryDirectory() as base, mock.patch('decklab_core.mcp_host.BASE', base), \
                mock.patch.object(MCPHost, '_native_gateway', return_value=Path(BINARY)), \
                (station if station is not None else protected_connection()) as fixture, \
                (station_mcp_host(fixture.control) if direct_queries else MCPHost(fixture.url)) as host:
            fixture.control.mcp_host = host
            with socket.socket() as free:
                free.bind(('127.0.0.1', 0))
                port = free.getsockname()[1]
            with mock.patch.dict(os.environ, DECKLAB_HTTPS_PORT=str(port), DECKLAB_HTTPS_KEY='', DECKLAB_HTTPS_CERT=''), \
                    https_listener(fixture.control, base):
                trust = ssl.create_default_context(cadata=fixture.control.https_ca)
                def rpc(token, method, params, *, version='2025-11-25', timeout=3):
                    data = json.dumps({'jsonrpc': '2.0', 'id': 2, 'method': method, 'params': params}).encode()
                    request = Request('https://127.0.0.1:%d/mcp' % port, data, headers={
                        'Content-Type': 'application/json', 'Authorization': 'Bearer ' + token,
                        'Accept': 'application/json, text/event-stream', 'MCP-Protocol-Version': version,
                        **({'Mcp-Method': method} if version == '2026-07-28' else {}),
                        'X-DeckLab-MCP-Owner': '1'})
                    with urlopen(request, context=trust, timeout=timeout) as response:
                        return json.load(response)
                yield fixture, host, rpc, base

    def test_fixed_catalog_and_repeated_listens_over_https(self):
        with self.https_owner_gateway() as (fixture, host, rpc, base):
            info = {'name': 'test', 'version': '1'}
            version = '2026-07-28'
            meta = {'io.modelcontextprotocol/protocolVersion': version, 'io.modelcontextprotocol/clientInfo': info,
                    'io.modelcontextprotocol/clientCapabilities': {}}
            init = rpc(fixture.owner_token, 'initialize', {'protocolVersion': '2025-11-25',
                       'clientInfo': info, 'capabilities': {}}, timeout=1)
            self.assertEqual(init['result']['capabilities']['tools'], {})
            self.assertEqual(init['result']['capabilities']['logging'], {})
            for _ in range(6):
                discovered = rpc(fixture.token, 'server/discover', {'_meta': meta}, version=version, timeout=1)
                caps = discovered['result']['capabilities']
                self.assertEqual(caps['logging'], {})
                if caps['tools'].get('listChanged'):
                    rpc(fixture.token, 'subscriptions/listen', {'_meta': meta}, version=version, timeout=1)
                self.assertEqual(caps['tools'], {})
                self.assertTrue(rpc(fixture.token, 'tools/list', {})['result']['tools'])
            log = Path(base) / 'mcp-worker.log'
            self.assertNotIn('listen-rejected', log.read_text())
            for _ in range(20):
                start = time.monotonic()
                reply = rpc(fixture.token, 'subscriptions/listen', {'_meta': meta, 'notifications': {
                    'toolsListChanged': True}}, version=version, timeout=1)
                self.assertLess(time.monotonic() - start, 1)
                self.assertEqual(reply['error']['code'], -32601)
            self.assertTrue(rpc(fixture.token, 'tools/list', {})['result']['tools'])
            listed = rpc(fixture.token, 'tools/call', {'name': 'list_devices', 'arguments': {}})
            self.assertTrue(listed['result']['structuredContent']['devices'])
            self.assertIn('listen-rejected method=subscriptions/listen caller=' + fixture.grant['id'][:8], log.read_text())
            self.assertNotIn(fixture.token, log.read_text())
            for _ in range(16):
                self.assertTrue(host.requests.acquire(False))
                self.addCleanup(host.requests.release)

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY'), 'requires the registry slice')
    def test_go_download_shares_one_native_receipt_with_web(self):
        from contextlib import nullcontext
        from decklab_core.hardware import HardwareBook
        from test_native_flash_calibration import NativeFlashCalibrationTests, SERIAL

        entity = 'button.board_2_fastboot_mode'
        slot = dict(serial=SERIAL, name='Fixture', area='', allow_agent=False, entities={'enter-download': entity})
        network = {'https://controller.example.test': {'secret_token': 'dummy', 'slots': {'fixture/2': slot}}}
        calls = []

        def controller(url, token, path, data):
            if path == '/api/states/' + entity:
                return {'entity_id': entity, 'state': 'idle'}
            self.assertEqual((path, data), ('/api/services/button/press', {'entity_id': entity}))
            calls.append(path)
            fixture.executor.candidates[0]['device']['usb_address'] += 1
            return []

        station = NativeFlashCalibrationTests().station()
        with self.https_owner_gateway(station, direct_queries=True) as (fixture, host, rpc, _), \
                mock.patch('decklab_core.ha_slots.inventory', return_value={'fixture/2': slot}), \
                mock.patch('decklab_core.ha_slots.home_assistant_session', side_effect=lambda *_: nullcontext()), \
                mock.patch('decklab_core.ha_slots.request', side_effect=controller), \
                mock.patch.object(host._bridge.registry, 'invoke', return_value={}) as old:
            fixture.manager.hardware = HardwareBook({'home_assistant': network, 'boards': {}})
            arguments = dict(serial=SERIAL, request_id='download-request-1')
            response = rpc(fixture.token, 'tools/call', {'name': 'enter_bound_board_download',
                                                          'arguments': arguments}, timeout=20)['result']
            old.assert_not_called()
            result = response['structuredContent']
            self.assertTrue(result['ok'] and result['entered'], result)
            status, reply = api_request(fixture.url, '/api/task', fixture.token, query={
                'request_id': arguments['request_id'], 'lookup_actor': 'web', 'serial': SERIAL})
            self.assertEqual(status, 200, reply)
            self.assertEqual(result['task_id'], reply['task']['id'])
            self.assertEqual(reply['task']['client_id'], mcp.mcp_client_id(fixture.token))
            evidence = reply['task']['result']['serial_evidence']
            self.assertTrue(evidence['verified'])
            self.assertEqual((evidence['serial'], evidence['source']), (SERIAL, 'eeprom'))
            self.assertEqual(evidence['target_generation'], result['flash_target']['target_generation'])
            for query in ({'task_id': result['task_id']}, {'request_id': arguments['request_id']}):
                response = rpc(fixture.token, 'tools/call', {'name': 'get_task', 'arguments': query})
                self.assertEqual(response['result']['structuredContent']['task'], reply['task'])
            response = rpc(fixture.token, 'tools/call', {'name': 'list_tasks', 'arguments': {}})
            tasks = response['result']['structuredContent']['tasks']
            self.assertEqual([t['id'] for t in tasks].count(result['task_id']), 1)
            old.assert_not_called()
            self.assertEqual(calls, ['/api/services/button/press'])

    def test_go_download_uses_authenticated_web_routes_and_recovers_lost_post_once(self):
        # Exercise the actual Go gateway, HTTPS and Web authorization. Only the
        # collector's API responses are simulated. No controller is attached.
        from urllib.parse import parse_qs, urlsplit
        model = BoundDownloadFixture()
        responses, calls = [], []

        def api(request):
            url = urlsplit(request.path)
            args = json.loads(request.rfile.read(int(request.headers['Content-Length']))) \
                if request.command == 'POST' else parse_qs(url.query)
            calls.append((url.path, args, request.headers.get('X-DeckLab-Client-Id')))
            if not responses:
                return request._json(500, {'error': 'unexpected API call'})
            status, data = responses.pop(0)
            if not status:
                request.close_connection = True
                return
            return request._json(status, data)

        with self.https_owner_gateway(direct_queries=True) as (fixture, host, rpc, _), \
                mock.patch.object(fixture.control.RequestHandlerClass, '_proxy', api), \
                mock.patch.object(host._bridge.registry, 'invoke', return_value={}) as old:
            model.client_id = mcp.Adapter(mcp.Settings()).client(fixture.owner_token).client_id

            def invoke(name, **args):
                result = rpc(fixture.owner_token, 'tools/call', {'name': name, 'arguments': args})['result']
                self.assertFalse(result.get('isError'), result)
                self.assertEqual(json.loads(result['content'][0]['text']), result['structuredContent'])
                return result['structuredContent']

            responses.append((200, {'slots': []}))
            self.assertEqual(invoke('list_control_slots'), {'slots': []})
            self.assertEqual(calls.pop(), ('/api/control-slots', dict(action='list', serial='', actor='web'),
                                           model.client_id))
            responses.append((200, dict(scan=model.SCAN['scan'], revision=model.SCAN['revision'], slots=[
                dict(key=model.SCAN['slot'], present=True, name='Controller', serial=model.SERIAL, slot_digest='d' * 64)])))
            invoke('scan_home_assistant_slots', origin='https://example.test', controller='ctrl-example', revision='')
            self.assertEqual(calls.pop()[1]['action'], 'discover')
            for name in (model.USB, model.VERIFY):
                args = dict(model.SCAN if name == model.VERIFY else {'serial': model.SERIAL}, request_id=model.REQUEST)
                final = model.task(name, True)
                response = dict(task=final)
                if name == model.USB:
                    response.update(ok=True, available=True, mode='usb-only')
                for lost in (False, True):
                    calls.clear()
                    if lost:
                        responses.extend([(0, None), (200, dict(task=final))])
                    else:
                        responses.append((202 if name == model.USB else 200, response))
                    if name == model.USB:
                        responses.append((200, dict(model.TARGET, present=True, board_serial=model.SERIAL)))
                    result = invoke(name, **args)
                    self.assertTrue(result['entered'] and result['ok'], result)
                    self.assertEqual(result['flash_target'], model.TARGET)
                    self.assertEqual(calls[0][0], '/api/control-slots' if name == model.VERIFY
                                     else '/api/usb-download-resolve')
                    self.assertEqual(calls[0][1]['actor'], 'web')
                    self.assertTrue(all(caller == model.client_id for _, _, caller in calls))
                    self.assertEqual(sum('actor' in fields for _, fields, _ in calls), 1)
                    if lost:
                        self.assertEqual(calls[1][0], '/api/task')
                        self.assertEqual(calls[1][1]['request_id'], [model.REQUEST])
                        self.assertEqual(calls[1][1]['lookup_actor'], ['web'])
                    self.assertFalse(responses)
                final['client_id'] = 'another-caller'
                responses.append((202 if name == model.USB else 200, response))
                calls.clear()
                reply = invoke(name, **args)
                self.assertTrue(reply['unknown'])
                self.assertFalse(reply['entered'])
                self.assertEqual(len(calls), 1)
                responses.append((423, dict(error='busy', reason='reserved', blocking_task_id=model.ID)))
                reply = invoke(name, **args)
                self.assertEqual((reply['blocking_task_id'], reply['status']), (model.ID, 423))
                self.assertFalse(reply['unknown'] or reply['started'])
            old.assert_not_called()

    def test_go_station_directory_matches_adapter_without_legacy_dispatch(self):
        with self.https_owner_gateway(direct_queries=True) as (fixture, host, rpc, _):
            bridge = host._bridge
            directory = {'server_time': 10, 'registry_degraded': True, 'devices': [
                {'key': 'a', 'connection_id': 'current', 'serial': 'A', 'by_path': 'one', 'alive': True,
                 'port_alias': 'Straße', 'links': {'serial': {'state': 'ok', 'detail': 'other'}},
                 'serial_evidence': {'offset': 2**54 + 1}, 'port_addressable': False},
                {'key': 'b', 'connection_id': 'past', 'by_path': 'two', 'alive': False, 'port_alias': 'Straße'}]}
            auth = 'Bearer ' + fixture.owner_token
            reader = mock.Mock(return_value=SimpleNamespace(payload=directory, status=200))
            reference = mcp.Adapter(mcp.Settings(url=fixture.url))
            with mock.patch.object(bridge, 'station_reader', reader), \
                    mock.patch.object(bridge.registry, 'invoke', return_value={}) as old, \
                    mock.patch.object(reference, 'client') as client:
                client.return_value.request.return_value = directory
                for compact in (False, True):
                    for device in ('', 'A', 'past', 'a', 'PoRt:STRASSE ', 'port:', 'unknown'):
                        options = dict(device=device, compact=compact)
                        response = rpc(fixture.owner_token, 'tools/call',
                                       {'name': 'list_devices', 'arguments': options})['result']
                        expected = reference.devices(**options)
                        self.assertEqual(response['structuredContent'], expected)
                        self.assertEqual(json.loads(response['content'][0]['text']), expected)
                        reader.assert_called_with('/api/devices', fixture.owner_token, True)
                reader.return_value = SimpleNamespace(status=403, payload={'error': 'revoked', 'code': 'forbidden'})
                failed = rpc(fixture.owner_token, 'tools/call', {'name': 'get_capabilities', 'arguments': {}})['result']
                self.assertTrue(failed['isError'])
                self.assertEqual(failed['content'][0]['text'], 'forbidden: revoked')
                self.assertTrue(bridge._station_query({'payload': '/api/task', 'authorization': auth,
                                                       'owner': True})['isError'])
                self.assertEqual(reader.call_count, 15)
                old.assert_not_called()

    def test_native_station_queries_skip_own_web_proxy_but_use_its_grant_scope(self):
        from decklab_core.control_server import ControlHandler
        from decklab_core.device import Device

        with self.https_owner_gateway(direct_queries=True) as (fixture, host, rpc, _):
            second = Device('other-usb-fixture', 'FAKE-COM8', fixture.manager)
            second.fd, second.present = 98764, True
            fixture.manager.devices[second.by_path] = second
            fixture.device.append(b'local fixture serial output\r\n')
            handler = fixture.control.RequestHandlerClass
            expected = {}
            for name, route in (('list_devices', '/api/devices'), ('get_capabilities', '/api/capabilities')):
                for token in (fixture.token, fixture.owner_token):
                    status, result = api_request(fixture.url, route, token)
                    self.assertEqual(status, 200, result)
                    expected[name, token] = result
            self.assertEqual({item['key'] for item in expected['list_devices', fixture.token]['devices']},
                             {fixture.device.key})
            self.assertEqual({item['key'] for item in expected['list_devices', fixture.owner_token]['devices']},
                             {fixture.device.key, second.key})
            expected['list_devices', fixture.token].pop('server_time')
            expected['list_devices', fixture.owner_token].pop('server_time')

            def exclude_station_queries(request):
                if urlsplit(request.path).path in ('/api/devices', '/api/capabilities'):
                    return request._json(500, {'error': 'unexpected Web round trip'})
                return ControlHandler._proxy(request)

            with mock.patch.object(handler, '_proxy', exclude_station_queries):
                for (name, token), api in expected.items():
                    reply = rpc(token, 'tools/call', {'name': name, 'arguments': {}})['result']
                    result = reply['structuredContent']
                    if name == 'list_devices':
                        result.pop('server_time')
                    self.assertEqual(result, api)
                terminal = rpc(fixture.token, 'tools/call', {'name': 'read_terminal',
                    'arguments': {'device': fixture.device.key}})['result']['structuredContent']
                self.assertIn('local fixture serial output', terminal['data'])
                fixture.grant_store.revoke(fixture.grant['id'])
                # A previously admitted MCP request must recheck its token at dispatch.
                with self.assertRaisesRegex(mcp.ClientError, '^unauthorized:'):
                    host._bridge.registry.call('list_devices', {}, 'Bearer ' + fixture.token, owner=False)
                with self.assertRaisesRegex(mcp.ClientError, '^unauthorized:'):
                    host._bridge.registry.call('list_devices', {}, 'Bearer fixture-stale-owner', owner=True)

    def test_https_owner_and_scoped_tool_visibility(self):
        with self.https_owner_gateway() as (fixture, host, rpc, _):
            def names(token):
                return {tool['name'] for tool in rpc(token, 'tools/list', {})['result']['tools']}

            owner = names(fixture.owner_token)
            self.assertEqual(owner, set(host._bridge.registry.functions) - {
                'diagnose_board', 'run_board_visual_test', 'get_board_visual_test'})
            connection = names(fixture.token)
            board, _ = fixture.grant_store.issue('device', 'CATALOG-FIXTURE')
            all_boards, _ = fixture.grant_store.issue('all')
            board_names, all_names = names(board), names(all_boards)
            maintainer, _ = fixture.grant_store.issue('all', role='maintainer')
            maintained = names(maintainer)
            self.assertEqual(len(maintained), 88)
            self.assertEqual(len(owner), 185)
            for name, args in [('verify_control_slot', BoundDownloadTests.SCAN),
                               ('enter_bound_board_download', {'serial': BoundDownloadTests.SERIAL})]:
                self.assertIn(name, owner)
                self.assertNotIn(name, maintained)
                params = dict(name=name, arguments=dict(args, request_id='example-download'))
                for token in (fixture.token, board, all_boards, maintainer):
                    self.assertIn('error', rpc(token, 'tools/call', params))
            # Exercise both complete owner routes, with only the collector hardware mocked.
            from decklab_core.request_client import request_client_id
            from decklab_core.tasks import TaskError
            callers = []

            def slots(payload):
                callers.append((payload['actor'], request_client_id(payload)))
                if payload['action'] == 'discover':
                    return dict(scan='example-scan', revision='example-revision', slots=[
                        dict(key='ctrl-example/0', name='Example', slot_digest='d' * 64, serial='A', present=True)])
                self.assertEqual(payload['action'], 'verify-slot')
                raise TaskError('busy', 423, blocking_task_id=BoundDownloadTests.ID)

            def resolve(manager, payload):
                callers.append((payload['actor'], request_client_id(payload)))
                raise TaskError('missing', 409, code='usb-download-no-known-port')

            def owner_call(name, **args):
                return rpc(fixture.owner_token, 'tools/call', dict(name=name, arguments=args))['result']['structuredContent']

            with mock.patch.object(fixture.manager.control_slots, 'execute', side_effect=slots), \
                    mock.patch('decklab_core.native_usb_download.available', return_value=True), \
                    mock.patch('decklab_core.native_usb_download.resolve', side_effect=resolve):
                owner_call('scan_home_assistant_slots', origin='https://example.test', controller='ctrl-example',
                           revision='')
                verify = owner_call('verify_control_slot', **BoundDownloadTests.SCAN, request_id='verify-owner')
                self.assertEqual((verify['status'], verify['blocking_task_id']), (423, BoundDownloadTests.ID))
                usb = owner_call('enter_bound_board_download', serial='A', request_id='download-owner')
                self.assertEqual((usb['status'], usb['code'], usb['reason']), (409, 'usb-download-no-known-port', 'missing'))
            self.assertEqual(callers, [('web', callers[0][1])] * 3)
            self.assertRegex(callers[0][1], r'^mcpc-[0-9a-f]{16}$')
            for scope in (connection, board_names, all_names):
                self.assertFalse(scope & mcp.OWNER_TOOLS)
                self.assertTrue({'list_devices', 'read_terminal', 'get_workbench_access'} <= scope)
            self.assertFalse(connection & {'list_desktop_sessions', 'get_board_usage_history', 'list_images',
                                           'list_flash_targets', 'copy_file', 'list_visual_cases'})
            self.assertTrue({'list_desktop_sessions', 'get_board_usage_history', 'list_visual_cases',
                             'get_board_visual_test'} <= board_names)
            self.assertFalse(board_names & {'list_flash_targets', 'copy_file'})
            self.assertTrue({'list_flash_targets', 'copy_file', 'list_desktop_sessions'} <= all_names)
            self.assertFalse(all_names & {'list_visual_cases', 'get_board_visual_test'})
            self.assertIn('error', rpc(fixture.token, 'tools/call', {
                'name': 'list_desktop_sessions', 'arguments': {'device': fixture.device.key}}))
            params = {'name': 'get_usb_diagnostics', 'arguments': {'view': 'topology'}}
            with mock.patch('decklab_core.usb_topology.usb_tree', return_value={'buses': []}) as sample:
                result = rpc(fixture.owner_token, 'tools/call', params)['result']
                self.assertEqual(result['structuredContent'], {'buses': []})
                sample.assert_called_once()
                self.assertIn('error', rpc(fixture.token, 'tools/call', params))
                sample.assert_called_once()

    def test_https_delegated_agent_catalog_and_dispatch_use_collaborator_role(self):
        with self.https_owner_gateway() as (fixture, _, rpc, _):
            store = fixture.grant_store
            _, member = store.invite_collaborator('Operator', 'operator', True, 3600)
            reader, _ = store.issue('all', issuer=member['id'], role='observer')
            operator, _ = store.issue('all', issuer=member['id'])
            maintainer, _ = store.issue('all', role='maintainer')

            def advertised(token):
                return {item['name'] for item in rpc(token, 'tools/list', {})['result']['tools']}

            def call(token, name):
                return rpc(token, 'tools/call', {'name': name, 'arguments': {'device': fixture.device.key}})

            self.assertIn('read_terminal', advertised(reader))
            self.assertNotIn('send_input', advertised(reader))
            self.assertIn('error', call(reader, 'send_input'))
            self.assertIn('send_input', advertised(operator))
            self.assertNotIn('boot_ram', advertised(operator))
            self.assertIn('error', call(operator, 'boot_ram'))
            self.assertIn('boot_ram', advertised(maintainer))
            self.assertNotIn('create_agent_grant', advertised(maintainer))

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_GO_CENTER'), 'Go resource center not built')
    def test_center_maintenance_tickets_grant_only_one_board_on_https_web_and_native_mcp(self):
        import subprocess
        from decklab_core.control_server import collector_connection
        from decklab_core.fleet_maintenance import COOKIE, verify_ticket
        from decklab_core.fleet_node import FleetNode
        from decklab_core.fleet_node_execution import StationExecutor
        from decklab_core.device import Device
        from decklab_core.session_base import SessionBase
        from decklab_core.web_tls import local_certificate

        class Terminal(SessionBase):
            def _dispose_transport(self, fd):
                pass

        with self.https_owner_gateway(direct_queries=True) as (fixture, _, _, directory), ExitStack() as cleanup:
            base = Path(directory)
            serial = 'FLEET-MAINT-01'
            record = fixture.manager.store.bind({'serial': serial, 'serial_source': 'device-tree',
                'identity_status': 'confirmed'}, fixture.device.by_path, fixture.device.dev, 'fixture-board')
            fixture.device.record = record
            fixture.device.probe_info = record['info']
            fixture.device.board.attach(fixture.device)
            fixture.manager.boards[serial] = fixture.device.board
            other = Device('other-fleet-usb', 'FAKE-COM8', fixture.manager)
            other.record = fixture.manager.store.bind({'serial':'FLEET-OTHER-01', 'serial_source':'device-tree',
                'identity_status':'confirmed'}, other.by_path, other.dev, 'other-board')
            other.probe_info = other.record['info']
            other.fd, other.present = 98764, True
            other.board.attach(other)
            fixture.manager.devices[other.by_path] = other
            fixture.manager.boards[other.serial] = other.board
            cleanup.callback(setattr, other, 'fd', None)
            port = fixture.control.https_port
            station_origin = f'https://station.example.test:{port}'
            station_transport = f'https://127.0.0.1:{port}'
            cleanup.enter_context(mock.patch('decklab_core.control_server.PUBLIC_ORIGIN', station_origin))
            tls = ssl.create_default_context(cadata=fixture.control.https_ca)
            self.assertEqual(fixture.device.snapshot()['info']['identity_status'], 'confirmed')

            db = base / 'fleet-center.sqlite'
            signer = base / 'maintenance-key.pem'
            subprocess.run(['openssl', 'genpkey', '-algorithm', 'ED25519', '-out', str(signer)], check=True)
            cert, root = local_certificate(base / 'center-ca', {'127.0.0.1'})
            with socket.socket() as free:
                free.bind(('127.0.0.1', 0))
                center_port = free.getsockname()[1]
            center_address = f'https://127.0.0.1:{center_port}'
            center = [os.environ['DECKLAB_TEST_GO_CENTER'], '--db', str(db)]
            project = subprocess.check_output(center + ['project-token', 'fixture-project'], text=True).strip()
            invite = subprocess.check_output(center + ['invite', 'fixture-project'], text=True).strip()
            process = subprocess.Popen(center + ['serve', '--port', str(center_port),
                '--cert', str(cert), '--key', str(cert), '--public-origin', center_address,
                '--maintenance-signing-key', str(signer)])
            def stop_center():
                process.terminate()
                process.wait(timeout=10)
            cleanup.callback(stop_center)
            root_pem = ssl.DER_cert_to_PEM_cert(root)
            trust = ssl.create_default_context(cadata=root_pem)

            def request(base_url, route, context, *, payload=None, headers=None):
                data = None if payload is None else json.dumps(payload).encode()
                req = Request(base_url + route, data, headers={'Content-Type': 'application/json', **(headers or {})})
                try:
                    with urlopen(req, context=context, timeout=4) as reply:
                        return reply.status, json.load(reply), reply.headers
                except HTTPError as reply:
                    return reply.code, json.load(reply), reply.headers

            for _ in range(75):
                try:
                    if request(center_address, '/healthz', trust)[0] == 200:
                        break
                except OSError:
                    pass
                if process.poll() is not None:
                    self.fail('Go center exited before listening')
                time.sleep(.05)
            else:
                self.fail('Go center did not listen')
            node = FleetNode(base, lambda timeout: collector_connection(
                fixture.control.RequestHandlerClass.collector_socket, timeout=timeout),
                maintenance_origin=lambda: station_origin)
            cleanup.callback(node.close)
            node.start = lambda: node
            node._defaults = (center_address, root_pem)
            fixture.control.fleet_node = node
            state = node.enroll(center_address, invite, 'Fixture workstation')
            subprocess.run(center + ['station-certificate-addresses', state['node_id'], 'station.example.test'],
                           check=True, stdout=subprocess.DEVNULL)
            node.configure(paused=False, share_all=False, shared_serials=[serial],
                           maintenance_serials=[serial], revision=state['revision'])
            node.sync()

            def ticket(purpose):
                status, value, _ = request(center_address, '/api/fleet/maintenance-tickets', trust,
                    headers={'Authorization': 'Bearer ' + project},
                    payload={'node_id': state['node_id'], 'resource_id': serial, 'purpose': purpose})
                self.assertEqual(status, 200, value)
                self.assertEqual(value['station_origin'], station_origin)
                return value['ticket']

            station_host = {'Host': urlsplit(station_origin).netloc}
            def exchange(value, purpose):
                return request(station_transport, '/fleet-maintenance', tls,
                    headers={**station_host, 'Origin': station_origin},
                    payload={'ticket': value, 'purpose': purpose})

            browser_ticket = ticket('web')
            self.assertEqual(exchange(browser_ticket, 'mcp')[0], 403)
            version, claims, signature = browser_ticket.split('.')
            forged = f'{version}.{claims}.{"A" if signature[0] != "A" else "B"}{signature[1:]}'
            self.assertEqual(exchange(forged, 'web')[0], 403)
            expires = json.loads(base64.urlsafe_b64decode(claims + '=' * (-len(claims) % 4)))['expires']
            with mock.patch('decklab_core.fleet_node.verify_ticket',
                            side_effect=lambda *args: verify_ticket(*args, now=expires)):
                self.assertEqual(exchange(browser_ticket, 'web')[0], 403)
            with mock.patch.object(StationExecutor, 'devices', return_value={serial: {'connection_id': 'replaced'}}):
                self.assertEqual(exchange(browser_ticket, 'web')[0], 409)
            status, browser, headers = exchange(browser_ticket, 'web')
            self.assertEqual(status, 200, browser)
            self.assertEqual(browser['url'], '/#device=' + serial)
            self.assertNotIn('token', browser)
            cookie = headers['Set-Cookie']
            for attribute in (COOKIE + '=', 'Secure', 'HttpOnly', 'SameSite=Strict'):
                self.assertIn(attribute, cookie)
            browser_headers = {**station_host, 'Cookie': cookie.split(';', 1)[0]}
            _, access, _ = request(station_transport, '/api/access', tls, headers=browser_headers)
            self.assertTrue(access['maintenance_browser_session'])
            self.assertEqual(access['grant_scope'], 'device')
            self.assertEqual(access['grant_role'], 'maintainer')
            self.assertFalse(access['settings_enabled'])
            self.assertEqual(request(station_transport, '/api/settings', tls, headers=browser_headers)[0], 403)
            status, devices, _ = request(station_transport, '/api/devices', tls, headers=browser_headers)
            self.assertEqual(status, 200, devices)
            self.assertEqual([device['serial'] for device in devices['devices']], [serial])
            self.assertEqual(exchange(browser_ticket, 'web')[0], 403)

            agent_ticket = ticket('mcp')
            status, agent, _ = exchange(agent_ticket, 'mcp')
            self.assertEqual(status, 200, agent)
            self.assertEqual(agent['url'], station_origin + '/mcp')
            mcp_headers = {**station_host, 'Authorization': 'Bearer ' + agent['token'],
                           'Accept': 'application/json, text/event-stream', 'MCP-Protocol-Version': '2025-11-25'}
            def mcp_call(method, params):
                return request(station_transport, '/mcp', tls, headers=mcp_headers,
                               payload={'jsonrpc':'2.0', 'id':10, 'method':method, 'params':params})
            status, catalog, _ = mcp_call('tools/list', {})
            self.assertEqual(status, 200, catalog)
            tools = {item['name'] for item in catalog['result']['tools']}
            self.assertTrue({'list_devices', 'boot_ram', 'list_flash_targets', 'run_fastboot_sequence',
                             'prepare_stream_flash', 'confirm_prepared_stream_flash', 'inspect_flash_disks',
                             'set_boot_priority', 'manage_terminal_input', 'watch_desktop', 'verify_adb_wiring',
                             'quick_open_desktop', 'get_desktop_login_stage',
                             'read_desktop_clipboard', 'write_desktop_clipboard',
                             'rename_device', 'set_log_alias',
                             'list_team_test_cases', 'get_team_test_case', 'get_team_test_round', 'run_team_test_case'} <= tools)
            self.assertFalse({'create_agent_grant', 'copy_file'} & tools)
            status, devices, _ = mcp_call('tools/call', {'name':'list_devices', 'arguments':{}})
            self.assertEqual(status, 200, devices)
            self.assertEqual([item['serial'] for item in devices['result']['structuredContent']['devices']], [serial])
            def watch_board(device):
                return mcp_call('tools/call', {'name':'watch_desktop',
                    'arguments':{'device':device.key, 'connection_id':device.connection_id}})[1]['result']

            preview_query = urlencode({'key':fixture.device.key, 'connection_id':fixture.device.connection_id})
            status, preview, _ = request(station_transport, '/api/desktop/preview?' + preview_query, tls, headers=browser_headers)
            self.assertEqual(status, 200, preview)
            self.assertEqual(json.loads(watch_board(fixture.device)['content'][0]['text']), preview)
            self.assertTrue(watch_board(other)['isError'])
            _, agent_access, _ = request(station_transport, '/api/access', tls, headers=mcp_headers)
            agent_actor, browser_actor = agent_access['grant_actor'], access['grant_actor']
            self.assertNotEqual(agent_actor, browser_actor)
            browser_post = {**browser_headers, 'Origin': station_origin}
            self.check_center_maintenance_desktop(fixture, request, station_transport, tls, mcp_call,
                                                  browser_post, agent_actor, browser_actor, other)
            original = {'key': fixture.device.key, 'serial': serial, 'connection_id': fixture.device.connection_id,
                        'client_id': 'original-browser-fixture', 'actor': 'web'}
            post = mcp.Client.post

            def run_handoff(**args):
                return mcp_call('tools/call', {'name':'manage_terminal_input', 'arguments':args})[1]['result']

            def handoff_web(route, payload, headers=browser_post):
                return request(station_transport, route, tls, headers=headers, payload=payload)[:2]

            for sid in ('serial', 'adb123', 'ssh123'):
                with self.subTest(sid=sid):
                    if sid == 'serial':
                        status, owner = api_request(fixture.url, '/api/input-claim', fixture.owner_token, payload=original)
                        self.assertEqual(status, 200, owner)
                        claim_route, release_route = '/api/input-claim', '/api/input-release'
                        observed = owner['input_owner']['id']

                        def claim_fields(revision):
                            return {'takeover':True, 'expected_owner':revision}

                        def release_fields(revision):
                            return {'id':revision}

                        def controller(result):
                            owner = result['input_owner']
                            return owner, owner['id']
                    else:
                        terminal = Terminal(sid, '127.0.0.1', 'fixture', base)
                        terminal.kind, terminal.fd = sid[:3], object()
                        terminal.append_marker('shared maintenance terminal')
                        self.assertTrue(terminal.takeover('web', original['client_id'], 0))
                        fixture.device.ssh_sessions[sid] = terminal
                        cleanup.callback(terminal.close)
                        claim_route, release_route = '/api/session-takeover', '/api/session-release'
                        observed = terminal.terminal.metadata()['control_revision']

                        def claim_fields(revision):
                            return {'sid':sid, 'control_revision':revision}

                        release_fields = claim_fields

                        def controller(result):
                            state = result['terminal_state']
                            return state['controller'], state['control_revision']

                    def lose_claim_response(client, route, **fields):
                        result = post(client, route, **fields)
                        if route == claim_route:
                            writes.append(route)
                            raise mcp.ClientError('fixture lost the claim response')
                        return result

                    writes = []
                    scope = {'device': fixture.device.key, 'connection_id': fixture.device.connection_id, 'sid': sid}
                    with mock.patch.object(mcp.Client, 'post', lose_claim_response):
                        claimed = run_handoff(**scope, action='claim', observed=observed)['structuredContent']
                    self.assertEqual(writes, [claim_route])
                    self.assertEqual(claimed['confirmation'], 'observed')
                    owner, revision = controller(claimed)
                    self.assertEqual((owner['actor'], owner['client_id']), (agent_actor, ''))

                    browser_scope = {key:original[key] for key in ('key', 'connection_id')}
                    refused, _ = handoff_web(release_route, {**browser_scope, **release_fields(revision)})
                    self.assertIn(refused, (403, 409))
                    self.assertTrue(run_handoff(**scope, action='release', observed=observed)['isError'])
                    returned = run_handoff(**scope, action='release', observed=revision)['structuredContent']
                    owner, revision = controller(returned)
                    self.assertEqual((owner['actor'], owner['client_id']), ('web', original['client_id']))

                    claim = {**browser_scope, **claim_fields(revision)}
                    self.assertEqual(handoff_web(claim_route, claim, browser_headers)[0], 403)
                    self.assertEqual(handoff_web(claim_route, {**claim, 'key':other.key,
                                     'connection_id':other.connection_id})[0], 404)
                    status, claimed = handoff_web(claim_route, claim)
                    self.assertEqual(status, 200, claimed)
                    owner, revision = controller(claimed)
                    self.assertEqual((owner['actor'], owner['client_id']), (browser_actor, ''))
                    if sid != 'serial':
                        query = urlencode({**browser_scope, 'sid':sid, 'off':0, 'wait':0})
                        status, read, _ = request(station_transport, '/api/session?' + query, tls, headers=browser_headers)
                        self.assertEqual(status, 200, read)
                        self.assertTrue(read['terminal_writable'])
                    status, returned = handoff_web(release_route, {**browser_scope, **release_fields(revision)})
                    self.assertEqual(status, 200, returned)
                    owner, revision = controller(returned)
                    self.assertEqual((owner['actor'], owner['client_id']), ('web', original['client_id']))
                    if sid == 'serial':
                        status, released = api_request(fixture.url, release_route, fixture.owner_token,
                                                       payload={**original, **release_fields(revision)})
                        self.assertEqual(status, 200, released)

            audited = {(event['actor'], event['action']) for event in fixture.manager.store.events(serial)}
            expected_actions = ('input-claim', 'input-release', 'session-takeover', 'session-release')
            self.assertTrue({(actor, action) for actor in (agent_actor, browser_actor)
                             for action in expected_actions} <= audited, audited)
            self.check_center_visual_runner(fixture, base, serial, other, node, mcp_call,
                                            request, station_transport, tls, browser_post, agent['token'])
            self.check_center_board_metadata(fixture, other, mcp_call, handoff_web, agent_actor, browser_actor)
            self.assertEqual(exchange(agent_ticket, 'mcp')[0], 403)
            node.configure(paused=False, share_all=False, shared_serials=[serial],
                           maintenance_serials=[], revision=node.snapshot()['revision'])
            self.assertEqual(mcp_call('tools/list', {})[0], 401)
            self.assertEqual(request(station_transport, '/api/devices', tls, headers=browser_headers)[0], 401)

    def check_center_board_metadata(self, fixture, other, mcp_call, web, agent_actor, browser_actor):
        device = fixture.device
        scope = {'key':device.key, 'serial':device.serial, 'connection_id':device.connection_id}
        label_route, alias_route = '/api/label', '/api/log-alias'
        self.assertEqual(web(label_route, dict(scope, key=other.key, label='Wrong'))[0], 404)
        self.assertEqual(web(label_route, dict(scope, connection_id='stale-fixture', label='Wrong'))[0], 404)
        self.assertEqual(web(label_route, {'key':device.key, 'serial':device.serial, 'label':'Wrong'})[0], 400)
        status, renamed = web(label_route, dict(scope, label='Browser-fixture-label', actor='web'))
        self.assertEqual(status, 200, renamed)
        self.assertEqual(renamed['serial'], scope['serial'])

        def tool(tool_name, **arguments):
            return mcp_call('tools/call', {'name':tool_name, 'arguments':arguments})[1]['result']

        label = tool('rename_device', device=device.key, connection_id=scope['connection_id'],
                     label='MCP-fixture-label')['structuredContent']
        self.assertEqual(label['serial'], scope['serial'])
        self.assertEqual(device.label, 'MCP-fixture-label')
        self.assertEqual(device.connection_id, scope['connection_id'])
        self.assertTrue(tool('rename_device', device=other.key, connection_id=other.connection_id,
                             label='Wrong')['isError'])
        name = 'fixture-serial.log'
        with mock.patch.object(device, 'log_files', return_value=[{'name':name, 'kind':'serial'}]):
            scope['key'] = device.key
            self.assertEqual(web(alias_route, dict(scope, key=other.key, kind='file', name=name, alias='Wrong'))[0], 404)
            self.assertEqual(web(alias_route, dict(scope, kind='file', name='missing.log', alias='Wrong'))[0], 404)
            self.assertEqual(web(alias_route, dict(scope, kind='file', name=name, alias='Browser archive'))[1]['alias'],
                             'Browser archive')
            self.assertEqual(tool('set_log_alias', device=device.key, kind='file', name=name,
                                  alias='MCP archive')['structuredContent']['alias'], 'MCP archive')
            self.assertTrue(tool('set_log_alias', device=other.key, kind='file', name=name, alias='Wrong')['isError'])
        self.assertEqual(fixture.manager.store.log_aliases(scope['serial']), {('file',name):'MCP archive'})
        recorded = {(item['actor'],item['action']) for item in fixture.manager.store.events(scope['serial'])}
        self.assertTrue({(actor, action) for actor in (agent_actor,browser_actor)
                         for action in ('board-label-changed','log-alias-changed')} <= recorded, recorded)

    def check_center_visual_runner(self, fixture, base, serial, other, node, mcp_call,
                                   request, station, tls, browser, agent_token):
        from contextlib import closing
        from decklab_core.control_server import AgentExecutionHandler, UnixHTTPConnection
        from decklab_core.httpd import BoundedThreadingUnixServer
        from decklab_core.visual_login import save_account
        from decklab_core.visual_suites import visual_suites
        from test_visual_suites import write_desktop_catalogue

        def tool(name, **arguments):
            status, data, _ = mcp_call('tools/call', {'name':name, 'arguments':arguments})
            self.assertEqual(status, 200, data)
            return data['result']

        def web(path, payload=None, query=None):
            return request(station, path + ('?' + urlencode(query) if query else ''), tls, headers=browser, payload=payload)[:2]

        class Runner(AgentExecutionHandler):
            grant_store = fixture.grant_store
            collector_socket = fixture.control.RequestHandlerClass.collector_socket

        socket_path = str(base / 'agent.sock')
        run_path, replay_path = '/api/visual-case-run', '/api/visual-case-replay'
        browser_token = browser['Cookie'].split('=', 1)[1]
        case, frame = 'SCREEN', {'id':'original-frame', 'width':1, 'height':1}
        png = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a31sAAAAASUVORK5CYII='
        traced, done = threading.Event(), threading.Event()

        def graphical_case(config, message, tools, assertion, *, on_frame, on_event):
            self.assertTrue(on_frame(frame, png))
            on_event({'tool':'capture_desktop', 'phase':'tool-end', 'step':0, 'ok':True,
                      'frame':frame, 'replay_frame':frame['id']})
            on_event({'tool':'click_desktop', 'phase':'tool-end', 'step':1, 'ok':True, 'id':'fixture-click',
                      'frame_id':frame['id'], 'input':{'x':0, 'y':0}})
            traced.set()
            self.assertTrue(done.wait(5))
            tools.check_grant()
            tools.desktop.screenshot = {'frame':frame, 'png_base64':png}
            return {'verdict':'PASS', 'answer':'Visible'}

        with ExitStack() as cleanup:
            write_desktop_catalogue(base)
            suite = visual_suites(str(base))
            runner = cleanup.enter_context(BoundedThreadingUnixServer(socket_path, Runner))
            worker = threading.Thread(target=runner.serve_forever, daemon=True)
            worker.start()
            cleanup.callback(worker.join, 2)
            cleanup.callback(runner.shutdown)
            for patched in (
                mock.patch('decklab_core.control_server.BASE', str(base)),
                mock.patch.object(fixture.control.RequestHandlerClass, 'agent_socket', socket_path),
                mock.patch('decklab_core.device_agent.configuration', return_value=('fixture', '', 'fixture-model', '', '')),
                mock.patch('decklab_core.visual_suites.runtime_state', return_value='ready'),
                mock.patch('decklab_core.visual_suites.check_visual_model'),
                mock.patch('decklab_core.visual_suites.DesktopTurn.open_reserved'),
                mock.patch('decklab_core.visual_suites.DesktopTurn.close', return_value=True),
                mock.patch('decklab_core.visual_suites.run', side_effect=graphical_case),
            ):
                cleanup.enter_context(patched)

            def stop_runs():
                done.set()
                for _ in range(100):
                    with suite.lock:
                        if not suite.active:
                            return
                    time.sleep(.02)
                self.fail('the graphical test is still active')

            cleanup.callback(stop_runs)

            def private_catalog(headers):
                with closing(UnixHTTPConnection(socket_path, timeout=3)) as link:
                    link.request('GET', '/api/visual-case-catalog', headers=headers)
                    return link.getresponse().status

            self.assertEqual(private_catalog({'Authorization':'Bearer ' + browser_token}), 403)
            self.assertEqual(private_catalog({'X-DeckLab-Runner-Fleet-Web':agent_token}), 403)
            status, catalog = web('/api/visual-case-catalog')
            self.assertEqual(status, 200, catalog)
            self.assertFalse(catalog['can_edit'])
            self.assertEqual(catalog, tool('list_visual_cases')['structuredContent'])
            self.assertEqual(web('/api/visual-case-definition', {'action':'draft'})[0], 403)
            scope = {'key':fixture.device.key, 'connection_id':fixture.device.connection_id}
            other_scope = {'key':other.key, 'connection_id':other.connection_id}
            case_intent = {'revision':catalog['revision'], 'stage':'desktop', 'case_id':case}
            save_account(base, serial, {'username':'testuser', 'password':'fixture-only-password', 'allow_mcp':True})
            account = {'password_saved':True, 'allow_mcp':True, 'can_edit':False}
            self.assertEqual(web('/api/visual-login-account', query=scope), (200, account))
            self.assertEqual(tool('get_visual_login_account', device=scope['key'],
                                  connection_id=scope['connection_id'])['structuredContent'], account)
            self.assertEqual(web('/api/visual-login-account', payload=scope)[0], 403)
            self.assertEqual(web('/api/visual-login-account', query=other_scope)[0], 409)
            self.assertEqual(web(run_path, {**case_intent, **other_scope, 'run_id':'4' * 32})[0], 409)

            for start in ('web', 'mcp'):
                traced.clear()
                done.clear()
                run_id = ('5' if start == 'web' else '6') * 32
                payload = {**case_intent, 'run_id':run_id}
                if start == 'web':
                    status, started = web(run_path, {**payload, **scope})
                    self.assertEqual(status, 202, started)
                else:
                    started = tool('start_visual_case_run', **payload, device=scope['key'],
                                   connection_id=scope['connection_id'])['structuredContent']
                self.assertEqual(started['board']['serial'], serial)
                self.assertTrue(traced.wait(4), suite.status(run_id, 'web'))
                self.assertEqual(web(run_path, query={'run_id':run_id})[1]['state'], 'running')
                self.assertEqual(tool('get_visual_case_run', run_id=run_id)['structuredContent']['state'], 'running')
                replay = {'run_id':run_id, 'case_id':case}
                status, live = web(replay_path, query=replay)
                self.assertEqual(status, 200, live)
                self.assertEqual(live['steps'][1]['id'], 'fixture-click')
                self.assertEqual(json.loads(tool('get_visual_case_replay', **replay)['content'][0]['text']), live)
                stop_runs()
                status, result = web(run_path, query={'run_id':run_id})
                self.assertEqual(status, 200, result)
                self.assertEqual((result['state'], result['results'][0]['verdict']), ('completed', 'PASS'), result)
                self.assertEqual(tool('get_visual_case_run', run_id=run_id)['structuredContent'], result)
                screenshot = web(replay_path, query={**replay, 'frame_id':frame['id']})[1]
                self.assertEqual(screenshot['png_base64'], png)

            unrelated, record = '7' * 32, suite._read(run_id, 'web')[1]
            record.update(run_id=unrelated, board={'serial':other.serial})
            directory = suite.root / unrelated
            directory.mkdir()
            suite._write(directory, record)
            self.assertEqual(web(run_path, query={'serial':other.serial})[0], 403)
            self.assertEqual(web(run_path, query={'run_id':unrelated})[0], 404)
            self.assertEqual(web(replay_path, query={'run_id':unrelated, 'case_id':case})[0], 404)
            self.assertTrue(tool('get_visual_case_run', run_id=unrelated)['isError'])
            history = tool('list_visual_case_runs', device=scope['key'])['structuredContent']['runs']
            self.assertEqual({item['run_id'] for item in history}, {'5' * 32, '6' * 32})
            run_id = '8' * 32
            traced.clear()
            done.clear()
            status, started = web(run_path, {**case_intent, **scope, 'run_id':run_id})
            self.assertEqual(status, 202, started)
            self.assertTrue(traced.wait(4), suite.status(run_id, 'web'))
            # The private runner must re-read policy before the next device action, even mid-run.
            policy = node.snapshot()
            node.configure(paused=False, share_all=False, shared_serials=[serial], maintenance_serials=[],
                           revision=policy['revision'])
            self.assertEqual(private_catalog({'Authorization':'Bearer ' + agent_token}), 403)
            stop_runs()
            interrupted = suite.status(run_id, 'web')
            self.assertEqual(interrupted['state'], 'failed', interrupted)
            self.assertIn('授权已撤销或过期', interrupted['error'])
            self.assertTrue(interrupted['lease_released'], interrupted)
            node.configure(paused=False, share_all=False, shared_serials=[serial], maintenance_serials=[serial],
                           revision=node.snapshot()['revision'])

    def check_center_maintenance_desktop(self, fixture, request, station_url, tls, mcp_call,
                                         browser_headers, agent_actor, browser_actor, other):
        from decklab_core.desktop import DesktopBook, DesktopSessions
        from test_desktop import Screen

        device = fixture.device
        secret = 'fixture-maintenance-desktop-secret'
        config = dict(provider='helper', argv=[sys.executable], display='fixture', display_kind='virtual',
                      allow_agent=False)
        target = {'key':device.key, 'connection_id':device.connection_id}
        arguments = {'device':device.key, 'connection_id':device.connection_id}
        screen = Screen()
        clipboard = 'fixture clipboard text'
        screen.capabilities = mock.Mock(return_value={'clipboard': {'read':True, 'encoding':'utf-8'}})
        screen.clipboard_read = mock.Mock(return_value={'ok':True, 'available':True, 'encoding':'utf-8', 'text':clipboard})
        desktop = DesktopSessions(fixture.manager, DesktopBook({'boards':{device.serial:config}}),
                                  provider_factory=lambda _: screen)

        def web(action, payload):
            status, result, _ = request(station_url, '/api/desktop/' + action, tls,
                                        headers=browser_headers, payload=payload)
            self.assertNotIn(secret, json.dumps(result))
            return status, result

        def tool(name, arguments):
            _, reply, _ = mcp_call('tools/call', {'name':name, 'arguments':arguments})
            self.assertNotIn(secret, json.dumps(reply))
            return reply['result']

        def success(name, arguments):
            result = tool(name, arguments)
            self.assertFalse(result.get('isError'), result)
            return result['structuredContent']

        transient = dict(config, provider='rdp', secret_url='rdp+ntlm-password://fixture:' + secret + '@example.test')
        with mock.patch.object(fixture.manager, 'desktop', desktop), \
                mock.patch.object(desktop.setup, 'quick_eligible', return_value=True), \
                mock.patch.object(desktop.setup, 'quick_config', return_value=(transient, 'initial')) as quick:
            try:
                self.assertEqual(web('quick-open', target)[0], 404)
                self.assertTrue(tool('quick_open_desktop', arguments)['isError'])
                config['allow_agent'] = True
                status, availability, _ = request(station_url, '/api/desktop/sessions?' + urlencode(target), tls,
                                                  headers=browser_headers)
                self.assertEqual(status, 200, availability)
                self.assertTrue(availability['quick_connect'])
                self.assertNotIn('setup', availability)
                self.assertTrue(tool('quick_open_desktop', dict(arguments, device=other.key,
                                     connection_id=other.connection_id))['isError'])
                self.assertEqual(web('quick-open', dict(target, key=other.key, connection_id=other.connection_id))[0], 404)
                self.assertTrue(tool('quick_open_desktop', dict(arguments, connection_id='stale'))['isError'])
                quick.assert_not_called()

                opened = success('quick_open_desktop', arguments)['session']
                self.assertEqual(opened['actor'], agent_actor)
                self.assertEqual(opened['connection_id'], device.connection_id)
                self.assertEqual(success('list_desktop_sessions', {'device':device.key})['owned_session'], opened)
                stage = {'sid':opened['id']}
                captured = tool('capture_desktop', {'device':device.key, **stage})
                frame_id = json.loads(captured['content'][0]['text'])['frame']['id']
                self.assertEqual(success('read_desktop_clipboard', dict(arguments, **stage, frame_id=frame_id))['text'], clipboard)
                self.assertEqual(web('clipboard', dict(target, **stage, frame_id=frame_id, action='read'))[0], 404)
                self.assertEqual(web('login-stage', dict(target, **stage))[0], 404)
                quick.return_value = (None, 'login')
                self.assertEqual(success('get_desktop_login_stage', dict(arguments, **stage))['login_stage'], 'login')
                quick.assert_called_with(device, config, stage_only=True, actor=agent_actor)
                self.assertTrue(success('close_desktop', {'device':device.key, **stage})['ok'])

                quick.return_value = (transient, 'initial')
                status, opened = web('quick-open', target)
                self.assertEqual(status, 200, opened)
                session = opened['session']
                self.assertEqual(session['actor'], browser_actor)
                stage = {'sid':session['id']}
                status, frame, _ = request(station_url, '/api/desktop/frame?' + urlencode(dict(target, **stage)), tls,
                                           headers=browser_headers)
                self.assertEqual(status, 200, frame)
                frame_id = frame['frame']['id']
                status, result = web('clipboard', dict(target, **stage, frame_id=frame_id, action='read'))
                self.assertEqual(status, 200, result)
                self.assertEqual(result['text'], clipboard)
                self.assertTrue(tool('read_desktop_clipboard', dict(arguments, **stage, frame_id=frame_id))['isError'])
                self.assertTrue(tool('get_desktop_login_stage', dict(arguments, **stage))['isError'])
                quick.return_value = (None, 'login')
                self.assertEqual(web('login-stage', dict(target, **stage)), (200, {'key':device.key, 'login_stage':'login'}))
                self.assertEqual(web('close', dict(target, **stage))[0], 200)
            finally:
                desktop.close_actor()

    def test_mcp_confirms_the_archive_offer_from_a_web_identify_task(self):
        with self.https_owner_gateway() as (fixture, _, rpc, _):
            device, token = fixture.device, fixture.owner_token
            connection, serial = device.connection_id, 'ARCHIVE-FIXTURE'
            offer = {'nonce': 'one-use-fixture', 'serial': serial, 'connection_id': connection}
            fixture.probe.side_effect = [
                {'ok': False, 'error': 'archive needs review', 'code': 'identity-confirmation-required',
                 'identity_confirmation': offer}, {'ok': True, 'serial': serial, 'identified': True},
            ]
            code, started = api_request(fixture.url, '/api/task-start', token, payload={
                'key': device.key, 'connection_id': connection, 'kind': 'identify', 'request_id': 'web-identify-fixture'})
            self.assertEqual(code, 202, started)
            original = started['task']['id']

            def result(name, args, credential=token):
                return rpc(credential, 'tools/call', {'name': name, 'arguments': args})

            def wait_for_task(**subject):
                for _ in range(80):
                    task = result('get_task', subject)['result']['structuredContent']['task']
                    if task['state'] not in ('running', 'queued'):
                        return task
                    time.sleep(.025)
                self.fail('Identify task did not settle')

            self.assertEqual(wait_for_task(task_id=original)['result']['identity_confirmation'], offer)
            args = {'device': device.key, 'connection_id': connection, 'task_id': original, 'serial': serial,
                    'request_id': 'confirm-archive-fixture', 'confirmed': True, 'reason': 'Operator checked the board label'}
            name = 'confirm_device_archive_association'
            self.assertIn('error', result(name, args, fixture.token))
            for ignored in ({'confirmed': False}, {'serial': 'ANOTHER-ARCHIVE'}, {'connection_id': 'different-uart'}):
                self.assertTrue(result(name, dict(args, **ignored))['result']['isError'])
            fixture.probe.assert_called_once()
            confirmed = result(name, args)['result']['structuredContent']['task']
            self.assertNotEqual(confirmed['id'], original)
            self.assertEqual(wait_for_task(request_id=args['request_id'])['result']['serial'], serial)
            self.assertEqual(fixture.probe.call_args.kwargs['association'], {
                'nonce': offer['nonce'], 'serial': serial, 'reason': args['reason']})
            self.assertEqual(fixture.probe.call_count, 2)

    def test_titanx_tools_share_web_assignments_revision_and_saved_credentials(self):
        from decklab_core import titanx_setup as setup, updates
        from decklab_core.web_settings import WebSettings

        route = '/api/settings'
        config = {'node_id': 'fixture-node', 'lab_id': 3, 'first_com': 7, 'slots': {'1': 'FIXTURE-A'},
                  'project': 'K1', 'broker': 'tcp://mqtt.example.test:1883', 'username': 'fixture-user',
                  'password': 'fixture-mqtt-password',
                  'api_url': 'https://platform.example.test', 'api_token': 'fixture-platform-token'}
        inventory = [{'serial': serial, 'online': True, 'busy': False} for serial in ('FIXTURE-A', 'FIXTURE-B')]
        boards = [{'nodeId': 9, 'code': 'fixture-node:1', 'remoteComserver': 100, 'remoteCom': 7, 'state': 'idle'}]
        labs = [{'id': 3, 'name': 'Fixture lab'}]
        upstream = {'/deviceNamespace/list': labs, '/deviceBoard/unregistered': [],
                    '/deviceNode/listVO': [{'id': 9, 'originNodeId': config['node_id'], 'deviceBoards': boards}]}

        with self.https_owner_gateway() as (fixture, _, rpc, base), ExitStack() as patches:
            file = Path(base) / 'titanx.json'
            settings = WebSettings(Path(base) / 'settings.json', {})
            fixture.control.titanx_runtime = SimpleNamespace(state='active')
            for target in (
                mock.patch.object(setup.worker, 'config_path', return_value=file),
                mock.patch.object(setup.worker, 'gui_config_path', return_value=file),
                mock.patch.object(setup, 'inventory', return_value=inventory),
                mock.patch.object(setup, 'available', return_value=True),
                mock.patch.object(fixture.control.RequestHandlerClass, 'settings', settings),
                mock.patch('decklab_core.config.BASE', base),
                mock.patch.object(updates, 'station_profile', return_value=True),
                mock.patch.object(updates, 'desktop_installed', return_value=False),
            ):
                patches.enter_context(target)

            def platform_request(client, path, body):
                self.assertEqual(client.token, config['api_token'])
                return upstream[path]

            read_upstream = patches.enter_context(mock.patch.object(setup.TeamCases, 'request', autospec=True,
                                                                     side_effect=platform_request))

            def tool(name, token=fixture.owner_token, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': arguments})

            def success(name, **arguments):
                reply = tool(name, **arguments)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            def web(**values):
                return api_request(fixture.url, route, fixture.owner_token, values)

            self.assertEqual(success('get_titanx_station'), web(action='titanx-status')[1])
            self.assertTrue(tool('list_titanx_labs')['result']['isError'])
            self.assertTrue(tool('list_titanx_labs', api_url=config['api_url'])['result']['isError'])
            credentials = {key: config[key] for key in ('api_url', 'api_token')}
            self.assertIn('error', tool('list_titanx_labs', token=fixture.token, **credentials))
            self.assertIn('error', tool('initialize_titanx_station', token=fixture.token, **config))
            read_upstream.assert_not_called()
            self.assertEqual(success('list_titanx_labs', **credentials), web(action='titanx-labs', **credentials)[1])
            bad_config = dict(config, slots={'1': 'UNKNOWN-BOARD'})
            self.assertTrue(tool('initialize_titanx_station', **bad_config)['result']['isError'])
            self.assertFalse(file.exists())
            initialized = success('initialize_titanx_station', **config)
            self.assertEqual(initialized['slots'], config['slots'])
            self.assertNotIn(config['password'], json.dumps(initialized))
            self.assertNotIn(config['api_token'], json.dumps(initialized))
            self.assertTrue(tool('initialize_titanx_station', **dict(config, first_com=12))['result']['isError'])
            original = success('get_titanx_station')
            self.assertEqual(original, web(action='titanx-status')[1])
            self.assertEqual(success('list_titanx_labs'), {'labs': labs})
            self.assertEqual(web(action='titanx-labs', use_saved=True, api_token='different')[0], 400)
            self.assertEqual(success('get_desktop_component'),
                             api_request(fixture.url, '/api/components/desktop', fixture.owner_token, query={'status': 1})[1])
            self.assertNotIn(config['password'], json.dumps(original))
            self.assertNotIn(config['api_token'], json.dumps(original))
            self.assertEqual(original['next_slot'], 2)
            add = dict(revision=original['revision'], node_id=config['node_id'], lab_id=3, slot=2, com=8,
                       serial='FIXTURE-B', project='K3')
            self.assertIn('error', tool('add_titanx_board', token=fixture.token, **add))
            boards[0]['state'] = 'busy'
            self.assertTrue(tool('add_titanx_board', **add)['result']['isError'])
            boards[0]['state'] = 'idle'
            after_add = success('add_titanx_board', **add)
            self.assertEqual(after_add['slots'], {'1': 'FIXTURE-A', '2': 'FIXTURE-B'})
            self.assertTrue(tool('add_titanx_board', **add)['result']['isError'])

            paused = success('set_titanx_board_participation', revision=after_add['revision'],
                             slot=2, serial='FIXTURE-B', operation='pause')
            self.assertEqual(paused['paused_slots'], ['2'])
            self.assertEqual(web(action='titanx-status')[1]['paused_slots'], ['2'])
            resumed = web(action='titanx-maintain', revision=paused['revision'],
                          slot=2, serial='FIXTURE-B', operation='resume')[1]
            self.assertEqual(resumed['paused_slots'], [])
            saved = success('configure_titanx_station', revision=resumed['revision'], accept_dispatch=True)
            self.assertIs(saved['connection']['accept_dispatch'], True)
            self.assertEqual(setup.worker.read_config()['api_token'], config['api_token'])
            self.assertEqual(setup.worker.read_config()['password'], config['password'])
            new_password = 'fixture-replacement-password'
            rotated = success('configure_titanx_station', revision=saved['revision'], password=new_password)
            self.assertNotIn(new_password, json.dumps(rotated))
            self.assertEqual(setup.worker.read_config()['password'], new_password)
            self.assertEqual(success('retry_titanx_registration', revision=rotated['revision'])['slots'], after_add['slots'])
            fixture.probe.assert_not_called()

            fixture.control.open_update_installer = mock.Mock()
            receipt = fixture.control.update_install_status = mock.Mock(return_value={
                'component': 'titanx', 'version': updates.__version__, 'state': 'installing', 'updated': 100,
            })
            with mock.patch.object(setup, 'available', return_value=False), mock.patch.object(
                    fixture.control.RequestHandlerClass, '_titanx_component_pending', return_value=True):
                local = web(action='titanx-status')[1]['component']
                remote = success('get_titanx_station')['component']
                self.assertTrue(local['local_install'])
                self.assertEqual((local['state'], local['updated']), ('installing', 100))
                self.assertEqual(remote, dict(local, local_install=False))
                receipt.return_value.update(state='failed', updated=200, exit_code=1, error='local installer detail')
                local = web(action='titanx-status')[1]['component']
                remote = success('get_titanx_station')['component']
                self.assertEqual(local.pop('error'), 'local installer detail')
                self.assertEqual(remote, dict(local, local_install=False))
                self.assertEqual((remote['state'], remote['exit_code'], remote['updated']), ('failed', 1, 200))
                with mock.patch.object(fixture.control.RequestHandlerClass, '_local_package_install_available', return_value=False):
                    self.assertEqual(web(action='titanx-status')[1]['component'], remote)
                receipt.return_value.update(component='desktop')
                self.assertNotIn('state', success('get_titanx_station')['component'])
                fixture.control.open_update_installer.assert_not_called()

    def test_board_usage_pages_share_one_web_range_while_new_samples_arrive(self):
        from test_flash_discovery_integration import automatic_flashing

        serial, key = 'FIXTURE-USAGE', 'usage-board'
        station = automatic_flashing([(serial, key)])
        with self.https_owner_gateway(station) as (fixture, _, rpc, _):
            sampler = fixture.manager.board_usage
            now = time.time()
            times = [now - 180, now - 120, now - 60]
            for index, timestamp in enumerate(times, 1):
                sampler.record(serial, {'sampled_at': timestamp, 'cpu': index})
            grant, _ = fixture.grants.issue('device', serial)

            def page(**arguments):
                reply = rpc(grant, 'tools/call', {'name': 'get_board_usage_history', 'arguments': {
                    'device': key, 'window': 'week', 'limit': 2, **arguments}})['result']
                self.assertIn('structuredContent', reply)
                return reply['structuredContent']

            first = page()
            self.assertEqual([sample[0] for sample in first['samples']], [times[2], times[1]])
            self.assertEqual(first['next_offset'], 2)
            new_sample = time.time()
            sampler.record(serial, {'sampled_at': new_sample, 'cpu': 4})
            self.assertEqual(page()['samples'][0][0], new_sample)

            end = first['end']
            second = page(end=end, offset=first['next_offset'])
            self.assertIsNone(second['next_offset'])
            self.assertEqual(second['usage'], first['usage'])
            self.assertEqual(second['start'], first['start'])
            status, web = api_request(fixture.url, '/api/board-usage-history', fixture.token,
                                      query={'key': key, 'serial': serial, 'range': 'week', 'end': end})
            self.assertEqual(status, 200)
            self.assertEqual(web['end'], end)
            self.assertEqual(first['samples'] + second['samples'], web['usage']['trend'][::-1])

    def test_visual_case_input_policy_is_shared_between_web_and_streamable_http(self):
        from decklab_core.agent_tool_catalog import tool_catalog
        from test_visual_suites import write_desktop_catalogue

        definition = '/api/visual-case-definition'
        catalogue = '/api/visual-case-catalog'
        fields = {'title': 'Fixture desktop', 'steps': 'Check the menu', 'assertion': 'Menu is visible'}
        passive_tools = {'capture_desktop', 'report_test_result'}
        with self.https_owner_gateway() as (fixture, _, rpc, base), \
                mock.patch('decklab_core.control_server.BASE', base):
            write_desktop_catalogue(base)

            def save(**values):
                return rpc(fixture.owner_token, 'tools/call', {
                    'name': 'save_visual_case', 'arguments': {**fields, **values}})['result']

            status, created = api_request(fixture.url, definition, fixture.owner_token, {'action': 'save', **fields})
            self.assertEqual(status, 200)
            self.assertEqual(save(title='Separate MCP case')['structuredContent']['desktop'], 'observe')
            self.assertEqual(set(tool_catalog(created['desktop'], test=True, input_limits=created['input_limits'])),
                             passive_tools)
            case_id = created['id']
            update = {'case_id': case_id, 'version': created['version']}
            self.assertTrue(save(**update, desktop='observe', input_limits={'click_desktop': 1})['isError'])
            result = save(**update, desktop='interact', input_limits={'click_desktop': 2})
            self.assertFalse(result.get('isError', False), result)
            limited = result['structuredContent']
            self.assertEqual(set(tool_catalog(limited['desktop'], test=True, input_limits=limited['input_limits'])),
                             passive_tools | {'click_desktop'})
            self.assertTrue(save(**update, desktop='interact')['isError'])
            renamed = save(case_id=case_id, version=limited['version'], title='Renamed fixture')['structuredContent']
            self.assertEqual(renamed['input_limits'], {'click_desktop': 2})
            status, data = api_request(fixture.url, catalogue, fixture.owner_token)
            self.assertEqual(status, 200)
            self.assertEqual(next(row for row in data['cases'] if row['id'] == case_id), renamed)
            result = save(case_id=case_id, version=renamed['version'], desktop='observe')
            self.assertEqual(result['structuredContent']['desktop'], 'observe')
            self.assertIsNone(result['structuredContent']['input_limits'])

    def test_visual_login_account_management_shares_web_state_without_returning_the_password(self):
        from decklabctl import Client, ClientError
        from decklab_core.visual_login import load_account
        from test_flash_discovery_integration import automatic_flashing

        serial, key = 'LOGIN-FIXTURE', 'login-board'
        path = '/api/visual-login-account'
        station = automatic_flashing([(serial, key)])
        with self.https_owner_gateway(station) as (fixture, _, rpc, base), \
                mock.patch('decklab_core.control_server.BASE', base), ExitStack() as cleanup:
            device = fixture.manager.resolve(key)
            port = cleanup.enter_context(tempfile.TemporaryFile())
            cleanup.enter_context(mock.patch.object(device, 'fd', port.fileno()))
            cleanup.enter_context(mock.patch.object(device, 'present', True))
            device.board.attach(device)
            scope = {'key': key, 'connection_id': device.connection_id}
            arguments = {'device': key, 'connection_id': device.connection_id}
            password, replacement, final_password = ('fixture-only-password', 'rotation-fixture', 'last-fixture')
            grant, _ = fixture.grants.issue('device', serial)

            def tool(name, token=fixture.token, **fields):
                return rpc(token, 'tools/call', {'name': name, 'arguments': dict(arguments, **fields)})

            read, save, change, remove = ('get_visual_login_account', 'save_visual_login_account',
                                          'set_visual_login_access', 'remove_visual_login_account')
            owner_tools = {row['name']: row for row in rpc(fixture.token, 'tools/list', {})['result']['tools']}
            scoped_tools = {row['name'] for row in rpc(grant, 'tools/list', {})['result']['tools']}
            for name in (read, change, remove):
                self.assertNotIn('password', owner_tools[name]['inputSchema']['properties'])
                self.assertNotIn(name, scoped_tools)
            self.assertIn('password', owner_tools[save]['inputSchema']['required'])
            self.assertNotIn(save, scoped_tools)
            self.assertIn('error', tool(read, token=grant))
            empty = tool(read)['result']['structuredContent']
            self.assertEqual(empty, {'username': '', 'password_saved': False, 'allow_mcp': False, 'revision': ''})
            fields = dict(username='fixture_user', password=password, allow_mcp=False, expected_revision=empty['revision'])
            self.assertIn('error', tool(save, token=grant, **fields))
            self.assertEqual(api_request(fixture.url, '/mcp', fixture.token, {
                'jsonrpc': '2.0', 'method': 'tools/call', 'id': 1,
                'params': {'name': save, 'arguments': {**arguments, **fields}},
            })[0], 401)
            self.assertTrue(tool(save, **dict(fields, connection_id='replaced-connection'))['result']['isError'])
            self.assertIsNone(load_account(base, serial))
            result = tool(save, **fields)['result']
            web = result['structuredContent']
            self.assertNotIn(password, json.dumps(result))
            self.assertEqual((web['username'], web['password_saved'], web['allow_mcp']), ('fixture_user', True, False))
            self.assertRegex(web['revision'], r'^[a-f0-9]{64}$')
            self.assertEqual(api_request(fixture.url, path, fixture.token, query=scope), (200, web))

            self.assertTrue(tool(change, username='other_user', allow_mcp=True)['result']['isError'])
            self.assertTrue(tool(change, username=web['username'], allow_mcp=True,
                                 connection_id='replaced-connection')['result']['isError'])
            result = tool(change, username=web['username'], allow_mcp=True)['result']
            self.assertNotIn(password, json.dumps(result))
            enabled = result['structuredContent']
            self.assertEqual(dict(enabled, revision=web['revision']), dict(web, allow_mcp=True))
            self.assertNotEqual(enabled['revision'], web['revision'])
            self.assertEqual(api_request(fixture.url, path, fixture.token, query=scope),
                             (200, enabled))
            self.assertEqual(load_account(base, serial)['password'], password)

            rotate = dict(fields, expected_revision=enabled['revision'], password=replacement, allow_mcp=True)
            rotated = tool(save, **rotate)['result']
            self.assertNotIn(replacement, json.dumps(rotated))
            self.assertTrue(tool(save, **rotate)['result']['isError'])
            self.assertEqual(api_request(fixture.url, path, fixture.token,
                                         dict(scope, action='save', **rotate))[0], 409)
            self.assertEqual(load_account(base, serial)['password'], replacement)

            writes = []
            request = Client.request

            def lose_reply(client, route, *args, **kwargs):
                reply = request(client, route, *args, **kwargs)
                if route == path and kwargs.get('payload'):
                    writes.append(route)
                    raise ClientError('reply timed out')
                return reply

            with mock.patch.object(Client, 'request', lose_reply):
                unconfirmed = tool(save, **dict(rotate, username='new_user', password=final_password,
                                               expected_revision=rotated['structuredContent']['revision']))['result']
            self.assertTrue(unconfirmed['isError'])
            self.assertIn('visual-login-change-unconfirmed', json.dumps(unconfirmed))
            self.assertNotIn(final_password, json.dumps(unconfirmed))
            self.assertEqual(writes, [path])
            self.assertEqual(load_account(base, serial)['password'], final_password)
            self.assertTrue(tool(remove, username=web['username'])['result']['isError'])
            self.assertEqual(load_account(base, serial)['username'], 'new_user')
            removed = tool(remove, username='new_user')['result']['structuredContent']
            self.assertEqual(removed, empty)
            self.assertEqual(api_request(fixture.url, path, fixture.token, query=scope), (200, removed))

    def test_device_assistant_endpoint_uses_web_guard_and_saved_credential(self):
        from decklabctl import Client, ClientError

        original = 'https://model.example.test/v1/chat/completions'
        changed = 'https://model.example.test/v2/chat/completions'
        final = 'https://model.example.test/v3/chat/completions'
        secret = 'fixture-model-key'
        route = '/api/device-agent/config'
        with self.https_owner_gateway() as (fixture, _, rpc, base):
            path = Path(base) / 'agent.json'
            with mock.patch('decklab_core.device_agent.settings_path', return_value=path), \
                    mock.patch('decklab_core.device_agent.configuration', return_value=None), \
                    mock.patch('decklab_core.device_agent.runtime_state', return_value='ready'):
                status, saved = api_request(fixture.url, route, fixture.owner_token,
                                            payload={'url': original, 'key': secret})
                self.assertEqual((status, saved['url'], saved['model_url_guard']), (200, original, True))
                arguments = {'url': changed, 'expected_url': original}

                def set_endpoint(token=fixture.owner_token, **extra):
                    return rpc(token, 'tools/call', {'name': 'configure_device_agent_model_endpoint',
                                                   'arguments': {**arguments, **extra}})

                self.assertIn('error', set_endpoint(fixture.token))
                self.assertTrue(set_endpoint(url='https://other.example.test')['result']['isError'])
                self.assertEqual(json.loads(path.read_bytes()), {'url': original, 'key': secret,
                                                                  'revision': saved['config_revision']})
                result = set_endpoint()['result']['structuredContent']
                self.assertNotIn(secret, json.dumps(result))
                self.assertEqual(result['url'], changed)
                self.assertEqual(api_request(fixture.url, '/api/device-agent', fixture.owner_token), (200, result))
                self.assertIn('model-endpoint-changed', set_endpoint(url=final)['result']['content'][0]['text'])
                self.assertEqual(api_request(fixture.url, route, fixture.owner_token,
                                             payload={'url': final, 'expected_url': original})[0], 409)
                self.assertEqual(json.loads(path.read_bytes()), {'url': changed, 'key': secret,
                                                                  'revision': result['config_revision']})
                attempts = []
                request = Client.request

                def lose_reply(client, requested_route, *args, **kwargs):
                    reply = request(client, requested_route, *args, **kwargs)
                    if requested_route == route:
                        attempts.append(kwargs['payload'])
                        raise ClientError('reply timed out')
                    return reply

                with mock.patch.object(Client, 'request', lose_reply):
                    recovered = set_endpoint(url=final, expected_url=changed)['result']['structuredContent']
                self.assertEqual(attempts, [{'url': final, 'expected_url': changed}])
                self.assertEqual(recovered['url'], final)
                self.assertEqual(json.loads(path.read_bytes()), {'url': final, 'key': secret,
                                                                  'revision': recovered['config_revision']})

                def race_web():
                    return api_request(fixture.url, route, fixture.owner_token,
                                       payload={'url': original, 'expected_url': final})

                with ThreadPoolExecutor(max_workers=2) as clients:
                    web_request = clients.submit(race_web)
                    mcp_request = clients.submit(set_endpoint, url=changed, expected_url=final)
                    web_status, _ = web_request.result()
                    mcp_result = mcp_request.result()['result']
                self.assertIn(web_status, (200, 409))
                self.assertEqual(bool(mcp_result.get('isError')), web_status == 200)
                current = json.loads(path.read_bytes())
                self.assertEqual(current['url'], original if web_status == 200 else changed)
                self.assertEqual(current['key'], secret)

    def test_board_control_plugin_market_is_shared_with_owner_mcp(self):
        route = '/api/plugins/board-control'
        fixture_plugin = {'id': 'modbus-driver', 'state': 'installing'}
        with self.https_owner_gateway() as (fixture, _, rpc, _), \
                mock.patch('decklab_core.driver_components.install', return_value=fixture_plugin) as install:
            def tool(token, name, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': arguments})

            self.assertIn('error', tool(fixture.token, 'list_board_control_plugins'))
            self.assertIn('error', tool(fixture.token, 'install_board_control_plugin', plugin_id='modbus-driver'))
            install.assert_not_called()
            observed = tool(fixture.owner_token, 'list_board_control_plugins')['result']['structuredContent']
            self.assertEqual(observed, api_request(fixture.url, route, fixture.owner_token)[1])
            accepted = tool(fixture.owner_token, 'install_board_control_plugin', plugin_id='modbus-driver')
            self.assertEqual(accepted['result']['structuredContent'], fixture_plugin)
            self.assertEqual(install.call_args.args[1], 'modbus-driver')

    def test_device_assistant_model_key_setup_and_rotation_share_the_web_revision(self):
        from decklabctl import Client, ClientError

        route = '/api/device-agent/config'
        status_route = '/api/device-agent'
        provider = 'https://provider.example.test/v1/chat/completions'
        first, second, third = 'fixture-key-1', 'fixture-key-2', 'fixture-key-3'
        with self.https_owner_gateway() as (fixture, _, rpc, base), \
                mock.patch.dict(os.environ, DECKLAB_DEVICE_AGENT_KEY=''), \
                mock.patch('decklab_core.device_agent.settings_path', return_value=Path(base) / 'agent.json'), \
                mock.patch('decklab_core.device_agent.configuration', return_value=None), \
                mock.patch('decklab_core.device_agent.runtime_state', return_value='ready'):
            def web_status():
                return api_request(fixture.url, status_route, fixture.owner_token)[1]

            def configure(snapshot, key, token=fixture.owner_token, **fields):
                return rpc(token, 'tools/call', {'name': 'configure_device_agent_model_endpoint', 'arguments': {
                    'url': provider, 'key': key, 'expected_url': snapshot['url'],
                    'expected_revision': snapshot['config_revision'], **fields}})

            original = web_status()
            self.assertFalse(original['configured'])
            self.assertIn('error', configure(original, first, token=fixture.token))
            self.assertTrue(configure(original, first, expected_revision=None)['result']['isError'])
            self.assertEqual(web_status(), original)
            initialized = configure(original, first)['result']['structuredContent']
            self.assertEqual(initialized, web_status())
            self.assertEqual(initialized['url'], provider)
            self.assertNotIn(first, json.dumps(initialized))

            request = Client.request
            writes = []

            def lose_reply(client, path, *args, **kwargs):
                reply = request(client, path, *args, **kwargs)
                if path == route:
                    writes.append(kwargs['payload']['request_id'])
                    raise ClientError('reply timed out')
                return reply

            with mock.patch.object(Client, 'request', lose_reply):
                rotated = configure(initialized, second)['result']['structuredContent']
            self.assertEqual(writes, [rotated['config_revision']])
            self.assertEqual(rotated, web_status())
            self.assertNotIn(second, json.dumps(rotated))
            self.assertTrue(configure(initialized, third)['result']['isError'],
                            'a newer key at the same URL is still a competing save')

            web_request = 'a' * 32

            def lose_reply_after_another_save(client, path, *args, **kwargs):
                reply = request(client, path, *args, **kwargs)
                if path == route:
                    code, _ = api_request(fixture.url, route, fixture.owner_token, payload={
                        'url': provider, 'key': first, 'expected_revision': reply['config_revision'],
                        'request_id': web_request})
                    self.assertEqual(code, 200)
                    raise ClientError('reply timed out')
                return reply

            with mock.patch.object(Client, 'request', lose_reply_after_another_save):
                result = configure(rotated, third)['result']
            self.assertTrue(result['isError'])
            self.assertIn('model-endpoint-unconfirmed', result['content'][0]['text'])
            self.assertNotIn(third, json.dumps(result))
            self.assertEqual(web_status()['config_revision'], web_request)
            self.assertEqual(json.loads((Path(base) / 'agent.json').read_bytes())['key'], first)

    def test_device_assistant_message_uses_the_web_turn_and_checks_replayed_permissions(self):
        chat, turn = 'b' * 32, 'c' * 32
        started, finish = threading.Event(), threading.Event()
        model_key = 'fixture-model-key'
        model_url = 'https://model.example.test/v1/chat/completions'

        def model(config, message, tools, _assertion, *, history, on_event, on_frame, on_output):
            self.assertEqual(message, 'Check the connection')
            self.assertEqual(tools.key, selected.key)
            self.assertFalse(history)
            on_event({'tool': 'device_status', 'phase': 'tool-end', 'ok': True})
            on_output('Reading device status')
            started.set()
            self.assertTrue(finish.wait(5))
            return {'answer': 'The connection is available', 'tools': []}

        with self.https_owner_gateway() as (fixture, _, rpc, base), \
                mock.patch('decklab_core.control_server.BASE', base), \
                mock.patch('decklab_core.device_agent.configuration', return_value=('', '', '', model_url, model_key)), \
                mock.patch('decklab_core.device_agent.model_settings', return_value=(model_url, model_key)), \
                mock.patch('decklab_core.device_agent.model_settings_record',
                           return_value=(model_url, model_key, 'a' * 32)), \
                mock.patch('decklab_core.device_agent.runtime_state', return_value='ready') as runtime, \
                mock.patch('decklab_core.device_agent.check_visual_model') as check_model, \
                mock.patch('decklab_core.device_agent.run', side_effect=model) as agent, \
                ThreadPoolExecutor(max_workers=1) as pool:
            selected = fixture.device
            arguments = {'chat_id': chat, 'request_id': turn, 'message': 'Check the connection',
                         'device': selected.key, 'connection_id': selected.connection_id}

            def tool(name, params, token=fixture.owner_token):
                return rpc(token, 'tools/call', {'name': name, 'arguments': params})

            send = 'send_device_agent_message'
            self.assertIn('error', tool(send, arguments, token=fixture.token))
            status = tool('get_device_agent_runtime', {})['result']['structuredContent']
            self.assertTrue(status['available'])
            self.assertNotIn(model_key, json.dumps(status))
            self.assertEqual(tool('retry_device_agent_runtime', {})['result']['structuredContent'], status)
            self.assertTrue(runtime.call_args.args[1])
            self.assertIn('error', tool('check_device_agent_model', {}, token=fixture.token))
            tested = tool('check_device_agent_model', {})['result']['structuredContent']
            self.assertTrue(tested['ready'])
            self.assertNotIn(model_key, json.dumps(tested))
            self.assertEqual(api_request(fixture.url, '/api/device-agent/check', fixture.owner_token, payload={}),
                             (200, tested))
            self.assertEqual(check_model.call_count, 2)
            reply = pool.submit(tool, send, arguments)
            try:
                self.assertTrue(started.wait(3))
                scope = {'chat_id': chat, 'turn_id': turn}
                read = tool('read_device_agent_turn', scope)['result']['structuredContent']
                web = api_request(fixture.url, '/api/device-agent/chats', fixture.owner_token, query=scope)
                self.assertEqual(web, (200, read))
                self.assertEqual(read['turn']['state'], 'running')
                self.assertEqual(read['turn']['answer'], 'Reading device status')
                self.assertEqual(read['turn']['events'][0]['tool'], 'device_status')
                replay = tool(send, arguments)['result']['structuredContent']
                self.assertEqual(replay['turn']['id'], turn)
                self.assertTrue(tool(send, dict(arguments, share_serial=True))['result']['isError'])
            finally:
                finish.set()
            result = reply.result(timeout=3)['result']['structuredContent']
            self.assertEqual((result['chat_id'], result['turn_id']), (chat, turn))
            self.assertEqual(result['answer'], 'The connection is available')
            archive = api_request(fixture.url, '/api/device-agent/chats', fixture.owner_token, query={'chat_id': chat})[1]
            self.assertEqual(archive['turns'][0]['answer'], result['answer'])
            self.assertEqual(archive['turns'][0]['state'], 'completed')
            agent.assert_called_once()
            fixture.send.assert_not_called()

    def test_team_test_groups_share_the_web_catalogue_and_owner_scope(self):
        from decklab_core.team_cases import TeamCases

        route = '/api/team-test-cases'
        with self.https_owner_gateway() as (fixture, _, rpc, _), \
                mock.patch.object(TeamCases, 'configured', return_value=TeamCases('https://example.test', 'fixture')), \
                mock.patch.object(TeamCases, 'request') as request:
            groups = [{'id': 4, 'groupName': 'Resume checks'}]
            members = [
                {'caseGroupId': 4, 'caseId': 7, 'caseName': 'Wake', 'caseCode': 'Q7',
                 'executeOrder': 1, 'times': 12},
                {'caseGroupId': 4, 'caseId': 3, 'caseName': 'Sleep', 'caseCode': 'Q3',
                 'executeOrder': 2, 'times': 8},
            ]
            request.side_effect = lambda path, body=None: groups if path == '/caseGroup/list' else members
            for tool, arguments, query in (
                ('list_team_test_groups', {}, {'view': 'groups'}),
                ('list_team_test_group_members', {'group_id': 4}, {'view': 'members', 'id': 4}),
            ):
                with self.subTest(tool=tool):
                    status, web = api_request(fixture.url, route, fixture.owner_token, query=query)
                    self.assertEqual(status, 200)
                    params = {'name': tool, 'arguments': arguments}
                    result = rpc(fixture.owner_token, 'tools/call', params)['result']['structuredContent']
                    self.assertEqual(result, web)
                    upstream_calls = request.call_count
                    self.assertIn('error', rpc(fixture.token, 'tools/call', params))
                    self.assertEqual(request.call_count, upstream_calls)
                    if 'members' in result:
                        self.assertEqual([(row['id'], row['order'], row['times']) for row in result['members']],
                                         [(7, 1, 12), (3, 2, 8)])

    def test_team_case_browsing_matches_web_with_and_without_an_attached_board(self):
        from decklab_core.team_cases import TeamCases

        route = '/api/team-test-cases'
        case = {'id': 7, 'caseName': 'Wake', 'caseCode': 'Q7', 'isAutomated': True,
                'isAutomationCompleted': True, 'reviewStatus': 2}
        upstream = {'/caseInfo/page': {'list': [case], 'total': 1}, '/caseInfo/7': case,
                    '/caseInfo/caseStep?caseId=7': [{'caseId': 7, 'stepInfo': 'wake', 'expectedResult': 'ready'}]}
        with self.https_owner_gateway() as (fixture, _, rpc, _), \
                mock.patch.object(TeamCases, 'configured', return_value=TeamCases('https://example.test', 'fixture')), \
                mock.patch.object(TeamCases, 'request', side_effect=lambda path, body=None: upstream[path]) as request, \
                mock.patch('decklab_core.team_run.board_mapping', return_value={'device_id': 'fixture'}):
            device = fixture.device
            pending = rpc(fixture.owner_token, 'tools/call', {'name': 'list_team_test_cases',
                'arguments': {'device': device.key, 'connection_id': device.connection_id}})['result']['structuredContent']
            self.assertEqual(pending['cases'][0]['id'], 7)
            device.record = fixture.manager.store.bind({'serial': 'TEST-CATALOGUE', 'serial_source': 'device-tree'},
                                                       device.by_path, device.dev, 'catalogue-board')
            device.board.attach(device)
            fixture.manager.boards[device.serial] = device.board
            grant, _ = fixture.grant_store.issue('device', device.serial)
            maintainer, _ = fixture.grant_store.issue('device', device.serial, role='maintainer')
            all_boards, _ = fixture.grant_store.issue('all')

            def rpc_call(token, name, args):
                return rpc(token, 'tools/call', {'name': name, 'arguments': args})

            for name, args, query in (
                ('list_team_test_cases', {'name': 'Wake', 'page': 1}, {'view': 'cases', 'name': 'Wake', 'page': 1}),
                ('get_team_test_case', {'case_id': 7}, {'view': 'detail', 'id': 7}),
            ):
                with self.subTest(tool=name):
                    # The catalogue remains available while there is no connected board to select.
                    device.present = False
                    status, web = api_request(fixture.url, route, fixture.owner_token, query=query)
                    self.assertEqual(status, 200)
                    result = rpc_call(fixture.owner_token, name, args)
                    self.assertEqual(result.get('result', {}).get('structuredContent'), web, result)
                    calls = request.call_count
                    for token in (grant, all_boards, maintainer):
                        denied = rpc_call(token, name, args)
                        self.assertTrue('error' in denied or denied.get('result', {}).get('isError'), denied)
                    self.assertEqual(request.call_count, calls)

                    device.present = True
                    scope = {'key': device.key, 'serial': device.serial, 'connection_id': device.connection_id}
                    status, web = api_request(fixture.url, route, grant, query={**query, **scope})
                    self.assertEqual(status, 200)
                    self.assertTrue(web['mapped'])
                    for token in (grant, maintainer):
                        result = rpc_call(token, name, {**args, 'device': device.key, 'connection_id': device.connection_id})
                        self.assertEqual(result.get('result', {}).get('structuredContent'), web, result)
                    calls = request.call_count
                    stale = {'connection_id': 'x' * 24}
                    self.assertEqual(api_request(fixture.url, route, fixture.owner_token,
                                                 query={**query, **scope, **stale})[0], 409)
                    for token in (fixture.owner_token, grant, maintainer):
                        rejected = rpc_call(token, name, {**args, 'device': device.key, **stale})
                        self.assertTrue(rejected.get('result', {}).get('isError'), rejected)
                    self.assertEqual(request.call_count, calls)
            fixture.send.assert_not_called()

    @unittest.skipUnless(sys.platform == 'linux' and hasattr(os, 'pidfd_open'),
                         'the production registry fixture needs Linux pidfd support')
    def test_visual_run_retains_supplied_lease_and_replays_same_live_evidence(self):
        from decklab_core.agent_grants import attach_agent_grants
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.visual_suites import visual_suites
        from decklabctl import Client, ClientError
        from test_flash_discovery_integration import automatic_flashing
        from test_visual_suites import write_desktop_catalogue

        @contextmanager
        def open_registry(base):
            with mock.patch.dict(os.environ, DECKLAB_REGISTRY_OWNER='go'), station_lock(base) as guard, \
                    station_registry(guard, gateway=Path(BINARY)) as registry:
                yield registry

        serial, run_id = 'VISUAL-FIXTURE', 'd' * 32
        traced, finish, worker_entered, worker_exited = (threading.Event() for _ in range(4))
        frame = {'id': 'original-frame', 'width': 1, 'height': 1}
        png = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a31sAAAAASUVORK5CYII='
        submissions = []
        request = Client.request

        def lose_visual_reply(client, route, payload=None, **kwargs):
            result = request(client, route, payload=payload, **kwargs)
            if payload and route == '/api/visual-case-run':
                submissions.append(result['run_id'])
                raise ClientError('fixture lost the accepted visual run response')
            return result

        def graphical_case(config, message, tools, assertion, *, on_frame, on_event):
            self.assertTrue(on_frame(frame, png))
            on_event({'tool': 'capture_desktop', 'phase': 'tool-end', 'step': 0, 'ok': True,
                      'frame': frame, 'replay_frame': frame['id']})
            on_event({'tool': 'click_desktop', 'phase': 'tool-end', 'step': 1, 'ok': True,
                      'id': 'fixture-click', 'frame_id': frame['id'], 'input': {'x': 0, 'y': 0}})
            traced.set()
            self.assertTrue(finish.wait(6))
            tools.desktop.screenshot = {'frame': frame, 'png_base64': png}
            return {'verdict': 'PASS', 'answer': 'Visible'}

        station = automatic_flashing([(serial, 'graphical-board')], open_registry=open_registry)
        with self.https_owner_gateway(station) as (fixture, _, rpc, base), ExitStack() as cleanup:
            write_desktop_catalogue(base)
            attach_agent_grants(fixture.manager, fixture.grants)
            suite = visual_suites(base)
            execute = suite._execute

            def observe_worker(*args):
                worker_entered.set()
                try:
                    execute(*args)
                finally:
                    worker_exited.set()

            def finish_worker():
                finish.set()
                if worker_entered.is_set():
                    self.assertTrue(worker_exited.wait(5))

            device = fixture.manager.resolve('graphical-board')
            port = cleanup.enter_context(tempfile.TemporaryFile())
            cleanup.enter_context(mock.patch.object(device, 'fd', port.fileno()))
            device.present = True
            device.board.attach(device)
            fixture.manager.board_registry.attach_connection(serial, device.connection_id)
            scoped = {'key': device.key, 'serial': serial, 'connection_id': device.connection_id}
            grant, _ = fixture.grants.issue('device', serial)
            other_board, _ = fixture.grants.issue('device', 'UNRELATED-FIXTURE')
            for patched in (
                mock.patch('decklab_core.control_server.BASE', base),
                mock.patch('decklab_core.device_agent.configuration',
                           return_value=('docker', 'fixture-image', 'fixture-model', 'https://example.test', 'fixture-key')),
                mock.patch('decklab_core.visual_suites.runtime_state', return_value='ready'),
                mock.patch('decklab_core.visual_suites.check_visual_model'),
                mock.patch('decklab_core.visual_suites.DesktopTurn.open_reserved'),
                mock.patch('decklab_core.visual_suites.DesktopTurn.close', return_value=True),
                mock.patch('decklab_core.visual_suites.run', side_effect=graphical_case),
                mock.patch.object(suite, '_execute', side_effect=observe_worker),
            ):
                cleanup.enter_context(patched)
            cleanup.callback(finish_worker)

            def tool(name, token=grant, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': arguments})

            def success(name, **arguments):
                reply = tool(name, **arguments)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            status, reserved = api_request(fixture.url, '/api/input-claim', grant,
                                           payload={**scoped, 'scope': 'board', 'ttl': 300})
            self.assertEqual(status, 200, reserved)
            proof = reserved['execution_lease']
            catalog = success('list_visual_cases')
            args = {'device': device.key, 'connection_id': device.connection_id, 'run_id': run_id,
                    'stage': 'desktop', 'revision': catalog['revision'], 'case_id': 'SCREEN'}
            with mock.patch.object(Client, 'request', lose_visual_reply):
                accepted = success('start_visual_case_run', **args, execution_lease=proof)
            self.assertEqual(accepted['run_id'], run_id)
            self.assertEqual(accepted['external_lease'], {key: proof[key] for key in ('id', 'generation')})
            self.assertNotIn(proof['token'], json.dumps(accepted))
            self.assertEqual(submissions, [run_id])
            self.assertTrue(traced.wait(3))
            replay = {'run_id': run_id, 'case_id': 'SCREEN'}
            route = '/api/visual-case-replay'
            code, web_live = api_request(fixture.url, route, fixture.token, query=replay)
            self.assertEqual(code, 200, web_live)
            mcp_live = tool('get_visual_case_replay', **replay)['result']['content']
            self.assertEqual(json.loads(mcp_live[0]['text']), web_live)
            self.assertEqual((web_live['run_state'], web_live['steps'][1]['id']), ('running', 'fixture-click'))
            self.assertTrue(tool('get_visual_case_replay', token=other_board, **replay)['result']['isError'])
            with mock.patch.object(fixture.control.RequestHandlerClass, 'agent_socket', str(Path(base) / 'stopped.sock')):
                self.assertEqual(api_request(fixture.url, route, fixture.token, query=replay)[0], 503)
                self.assertEqual(api_request(fixture.url, route, other_board, query=replay)[0], 404)
            finish.set()
            for _ in range(80):
                result = success('get_visual_case_run', run_id=run_id)
                if result['state'] != 'running':
                    break
                time.sleep(.025)
            self.assertEqual((result['state'], result['results'][0]['verdict']), ('completed', 'PASS'), result)
            self.assertTrue(result['lease_reusable'])
            screenshot = tool('get_visual_case_replay', **replay, frame_id=frame['id'])['result']['content']
            self.assertEqual(screenshot[1], {'type': 'image', 'mimeType': 'image/png', 'data': png})
            self.assertEqual(json.loads(screenshot[0]['text'])['frame'], frame)
            recorded = {**replay, 'frame_id': result['results'][0]['screenshot']['id'], 'recorded': True}
            with mock.patch.object(fixture.control.RequestHandlerClass, 'agent_socket', str(Path(base) / 'stopped.sock')):
                self.assertEqual(success('get_visual_case_run', run_id=run_id), result)
                code, web_archive = api_request(fixture.url, route, fixture.token, query=replay)
                self.assertEqual(code, 200, web_archive)
                self.assertEqual(web_archive['run_state'], 'completed')
                self.assertEqual(web_archive['steps'][1], web_live['steps'][1])
                remote = tool('get_visual_case_replay', **replay)['result']['content']
                self.assertEqual(json.loads(remote[0]['text']), web_archive)
                selected = tool('get_visual_case_replay', **recorded)['result']['content']
                self.assertEqual(selected, screenshot)
                self.assertTrue(tool('get_visual_case_replay', token=other_board, **recorded)['result']['isError'])
                image_url = fixture.url + route + '?' + urlencode({**recorded, 'recorded': '1', 'format': 'png'})
                with urlopen(Request(image_url, headers={'Authorization': 'Bearer ' + fixture.token}), timeout=5) as image:
                    self.assertEqual(image.headers.get_content_type(), 'image/png')
                    self.assertEqual(image.read(), base64.b64decode(selected[1]['data']))
                self.assertEqual(tool('get_visual_case_replay', **replay, recorded=True)['result']['content'], selected)

                legacy = suite._read(run_id, 'web')[1]
                legacy['results'][0]['screenshot'] = True
                legacy['results'][0]['input_observations'] = [{'image': 'SCREEN-before-1.png'}]
                directory = suite.root / run_id
                (directory / 'SCREEN-before-1.png').write_bytes(base64.b64decode(png))
                suite._write(directory, legacy)
                code, archive_with_old_images = api_request(fixture.url, route, fixture.token, query=replay)
                self.assertEqual(code, 200)
                self.assertEqual(archive_with_old_images['steps'][1], web_archive['steps'][1])
                for index in (None, 1):
                    with self.subTest(before_input=index):
                        options = {} if index is None else {'before_input': index}
                        picture = tool('get_visual_case_replay', **replay, recorded=True, **options)['result']['content']
                        self.assertEqual(picture[1], selected[1])
                        self.assertEqual(json.loads(picture[0]['text'])['frame'], {})
                        query = {**replay, 'recorded': '1', 'format': 'png'}
                        if index is not None:
                            query['before'] = index
                        url = fixture.url + route + '?' + urlencode(query)
                        with urlopen(Request(url, headers={'Authorization': 'Bearer ' + fixture.token}), timeout=5) as image:
                            self.assertEqual(image.read(), base64.b64decode(picture[1]['data']))
                        denied = tool('get_visual_case_replay', token=other_board, **replay, recorded=True, **options)
                        self.assertTrue(denied['result']['isError'])
                wrong = tool('get_visual_case_replay', **recorded, before_input=1)
                self.assertTrue(wrong['result']['isError'])
                self.assertEqual(api_request(fixture.url, route, fixture.token,
                                             query={**replay, 'recorded': '1', 'before': 2})[0], 404)
            code, current = api_request(fixture.url, '/api/input-owner', grant, query={**scoped, 'scope': 'board'})
            self.assertEqual((code, current['input_owner']['id']), (200, proof['id']))
            code, _ = api_request(fixture.url, '/api/input-release', grant,
                                  payload={**scoped, 'scope': 'board', 'execution_lease': proof})
            self.assertEqual(code, 200)

    @unittest.skipUnless(sys.platform == 'linux' and hasattr(os, 'pidfd_open'),
                         'the production registry fixture needs Linux pidfd support')
    def test_team_test_retry_shares_verified_failure_and_task_with_web(self):
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.fleet_maintenance import COOKIE, Ticket
        from decklab_core.team_cases import TeamCases
        from decklabctl import Client, ClientError
        from test_flash_discovery_integration import automatic_flashing

        serial = 'RETRY-FIXTURE'
        reference = {'plan_id': '15', 'job_id': 'job-old', 'record_id': '801'}
        origin = {**reference, 'round': 3, 'case_id': 5}
        old_round = {'id': 801, 'jobId': 'job-old', 'taskId': 15, 'taskCaseId': 41,
                     'index': 3, 'status': -1, 'decklabUrl': 'https://decklab.example.test/#device=' + serial}
        board = {'code': 'fixture', 'deviceId': 'edge:0', 'serial': 'usb:2-1',
                 'state': 'idle', 'project': 'K3', 'decklabSerial': serial, 'decklabSlot': 0}
        plan = {}
        dispatches = []

        def platform_response(path, body=None):
            if path == '/taskInfo/saveOrUpdate':
                dispatches.append(body)
                plan.update(body['taskInfo'], id=23, status=0)
                return {'id': 23}
            if path == '/taskInfo/start?taskId=23':
                plan['status'] = 2
                return None
            responses = {
                '/caseInfo/page': {'list': [{'id': 5, 'caseName': 'Resume', 'caseCode': 'R',
                                            'isAutomated': True, 'isAutomationCompleted': True, 'reviewStatus': 2}],
                                   'total': 1},
                '/task/record/job/job-old': [old_round], '/taskInfo/15': {'id': 15, 'status': 2},
                '/taskInfo/taskCase/list/15': [{'id': 41, 'caseId': 5}],
                '/caseInfo/5': {'id': 5, 'caseName': 'Resume', 'caseCode': 'R',
                                'isAutomated': True, 'isAutomationCompleted': True, 'reviewStatus': 2},
                '/caseInfo/caseStep?caseId=5': [], '/deviceBoard/listVO': {'list': [board], 'total': 1},
                '/userInfo/detail': {'id': 1}, '/taskInfo/23': plan,
                '/taskInfo/taskDevice/list/23': [{'deviceId': 'fixture'}],
                '/taskInfo/taskCase/list/23': [{'id': 42, 'caseId': 5, 'times': 1}],
                '/taskInfo/listJob/page': {'total': 1, 'list': [{'taskId': 23, 'deviceId': 'fixture', 'id': 'job-new'}]},
                '/task/record/job/job-new': [{'jobId': 'job-new', 'taskCaseId': 42, 'index': 1, 'status': 1}],
                '/deviceLog/testJobLog': [{'jobId': 'job-new', 'caseOnlyId': 42, 'round': 1, 'log': 'fixture round output'}],
            }
            return responses[path]

        @contextmanager
        def open_registry(base):
            with mock.patch.dict(os.environ, DECKLAB_REGISTRY_OWNER='go'), station_lock(base) as guard, \
                    station_registry(guard, gateway=Path(BINARY)) as registry:
                yield registry

        real_post = Client.post

        def lose_receipt(client, route, **payload):
            response = real_post(client, route, **payload)
            if route == '/api/task-start':
                raise ClientError('fixture transport closed after task admission')
            return response

        station = automatic_flashing([(serial, 'retry-board')], open_registry=open_registry)
        with self.https_owner_gateway(station) as (fixture, _, rpc, _):
            owner = fixture.token
            grant, _ = fixture.grants.issue('all')
            device = fixture.manager.resolve('retry-board')
            device.present = True
            device.board.attach(device)
            fixture.manager.board_registry.attach_connection(serial, device.connection_id)
            base = {'device': device.key, 'connection_id': device.connection_id, **reference}
            web_scope = {'key': device.key, 'serial': serial, 'connection_id': device.connection_id}

            def tool(name, args, token=owner):
                return rpc(token, 'tools/call', {'name': name, 'arguments': args})

            def success(name, args):
                reply = tool(name, args)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            mapped = {'code': 'fixture', 'device_id': 'edge:0'}
            binding = {'usb_port': '2-1', 'serial': serial, 'connection_id': device.connection_id}
            platform = TeamCases('https://platform.example.test', 'fixture')
            with mock.patch.object(TeamCases, 'configured', return_value=platform), \
                    mock.patch.object(platform, 'request', side_effect=platform_response), \
                    mock.patch('decklab_core.team_run.board_mapping', return_value=mapped), \
                    mock.patch('decklab_core.team_run.adb_binding', return_value=binding):
                status, web = api_request(fixture.url, '/api/team-test-cases', owner,
                                          query={**web_scope, 'view': 'retry', **reference})
                self.assertEqual(status, 200, web)
                self.assertEqual(success('inspect_team_test_failure', base), web)
                self.assertEqual(web['retry_of'], origin)
                run = {**base, 'case_id': 5, 'request_id': 'fixture-team-retry-01'}
                self.assertIn('error', tool('inspect_team_test_failure', base, grant))
                self.assertIn('error', tool('retry_team_test_case', run, grant))
                for invalid in (dict(run, case_id=7), dict(run, connection_id='older-connection')):
                    reply = tool('retry_team_test_case', invalid)
                    self.assertTrue(reply['result']['isError'], reply)
                self.assertEqual(dispatches, [])
                with mock.patch.object(Client, 'post', lose_receipt):
                    task_id = success('retry_team_test_case', run)['task']['id']

                status, replay = api_request(fixture.url, '/api/task-start', owner, payload={
                    **web_scope, 'kind': 'board-test', 'source': 'titanx', 'case': 5, 'rounds': 1,
                    'retry': reference, 'request_id': run['request_id']})
                self.assertEqual(status, 202, replay)
                self.assertEqual(replay['task']['id'], task_id)
                for _ in range(100):
                    status, observed = api_request(fixture.url, '/api/task', owner, query={'id': task_id})
                    self.assertEqual(status, 200, observed)
                    task = observed['task']
                    if task['state'] not in ('queued', 'running'):
                        break
                    time.sleep(.025)
                self.assertEqual(task['state'], 'completed', task)
                self.assertEqual(task['result']['retry_of'], origin)
                self.assertEqual(task['result']['platform_task_id'], 23)
                self.assertEqual(success('get_task', {'request_id': run['request_id']})['task']['id'], task_id)
                status, evidence = api_request(fixture.url, '/api/team-test-cases', owner,
                                               query={**web_scope, 'view': 'round', 'task_id': task_id, 'round': 1})
                self.assertEqual(status, 200, evidence)
                self.assertEqual(evidence['round']['round'], 1)
                self.assertEqual(evidence['logs'], ['fixture round output'])
                round_query = {'device': device.key, 'task_id': task_id, 'round_number': 1}
                self.assertEqual(success('get_team_test_round', round_query), evidence)
                missing = tool('get_team_test_round', {**round_query, 'round_number': 2})
                self.assertTrue(missing['result']['isError'], missing)
                self.assertEqual(len(dispatches), 1)

                maintainer, _ = fixture.grants.issue('device', serial, role='maintainer')
                submitted = tool('run_team_test_case', {
                    'device': device.key, 'connection_id': device.connection_id, 'case_id': 5,
                    'request_id': 'fixture-team-maintainer-01'}, maintainer)
                self.assertIn('structuredContent', submitted.get('result', {}), submitted)
                scoped_task = submitted['result']['structuredContent']['task']['id']
                for _ in range(100):
                    status, observed = api_request(fixture.url, '/api/task', maintainer,
                                                   query={'id': scoped_task, 'key': device.key})
                    self.assertEqual(status, 200, observed)
                    current = observed['task']
                    if current['state'] not in ('queued', 'running'):
                        break
                    time.sleep(.025)
                self.assertEqual(current['state'], 'completed', current)
                scoped_round = tool('get_team_test_round', {**round_query, 'task_id': scoped_task}, maintainer)
                self.assertEqual(scoped_round['result']['structuredContent']['logs'], ['fixture round output'])
                self.assertTrue(tool('get_team_test_round', round_query, maintainer)['result']['isError'])
                self.assertEqual(len(dispatches), 2)

                ticket = Ticket('fixture-node', serial, serial, device.connection_id, 'fixture-project',
                                'web', 'team-maintenance-nonce', int(time.time()) + 90)
                browser_token, _ = fixture.grants.issue('device', serial, ttl=300, role='maintainer', fleet=ticket)
                fixture.control.fleet_node = SimpleNamespace(maintenance_allowed=lambda node, board:
                    (node, board) == ('fixture-node', serial))
                address = f'https://127.0.0.1:{fixture.control.https_port}'
                tls = ssl.create_default_context(cadata=fixture.control.https_ca)

                def browser(route, *, query=None, payload=None):
                    url = address + route + ('?' + urlencode(query) if query else '')
                    data = json.dumps(payload).encode() if payload is not None else None
                    req = Request(url, data, headers={'Origin': address, 'Content-Type': 'application/json',
                                                     'Cookie': COOKIE + '=' + browser_token})
                    try:
                        with urlopen(req, context=tls, timeout=4) as reply:
                            return reply.status, json.load(reply)
                    except HTTPError as error:
                        with error:
                            return error.code, json.load(error)

                cases = {**web_scope, 'view': 'cases', 'name': 'Resume', 'page': 1}
                self.assertEqual(browser('/api/team-test-cases', query=cases)[1]['cases'][0]['name'], 'Resume')
                self.assertEqual(browser('/api/team-test-cases', query={**cases, 'connection_id': 'stale'})[0], 409)
                self.assertEqual(browser('/api/team-test-cases', query={**cases, 'view': 'groups'})[0], 403)
                self.assertEqual(browser('/api/board-test-cases')[0], 403)
                status, opened = browser('/api/task-start', payload={**web_scope, 'kind': 'board-test',
                    'source': 'titanx', 'case': 5, 'rounds': 1, 'request_id': 'fixture-team-browser-01'})
                self.assertEqual(status, 202, opened)
                browser_task = opened['task']['id']
                for _ in range(100):
                    status, observed = browser('/api/task', query={**web_scope, 'id': browser_task})
                    self.assertEqual(status, 200, observed)
                    if observed['task']['state'] not in ('queued', 'running'):
                        break
                    time.sleep(.025)
                self.assertEqual(observed['task']['state'], 'completed', observed)
                status, evidence = browser('/api/team-test-cases',
                    query={**web_scope, 'view': 'round', 'task_id': browser_task, 'round': 1})
                self.assertEqual((status, evidence.get('logs')), (200, ['fixture round output']))
                self.assertEqual(len(dispatches), 3)

    def test_local_cases_share_definitions_and_run_receipts_with_web(self):
        from io import BytesIO
        from decklab_core.models import Board
        from decklab_core.transfer_artifacts import TransferArtifacts

        with self.https_owner_gateway() as (fixture, _, rpc, base):
            device = fixture.device
            record = fixture.manager.store.bind({'serial': 'CASE-FIXTURE', 'identity_status': 'confirmed',
                                                 'serial_source': 'device-tree'}, device.by_path, device.dev)
            board = Board(record)
            fixture.manager.boards[board.serial] = board
            board.attach(device)
            fixture.manager.artifacts = TransferArtifacts(fixture.manager.store, Path(base) / 'board-case-downloads')
            grant, _ = fixture.grant_store.issue('all')
            route = '/api/board-test-cases'

            def tool(tool_name, token=fixture.owner_token, **arguments):
                return rpc(token, 'tools/call', {'name': tool_name, 'arguments': arguments})

            def success(tool_name, **arguments):
                reply = tool(tool_name, **arguments)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            def failure(reply, message):
                self.assertTrue(reply.get('error') or reply['result'].get('isError'), reply)
                self.assertIn(message, json.dumps(reply, ensure_ascii=False))

            draft = {'name': 'Fixture case', 'commands': [{'command': 'printf ready', 'expected': 'ready'}],
                     'timeout': 5}
            code, saved = api_request(fixture.url, route, fixture.owner_token, payload=draft)
            self.assertEqual(code, 200, saved)
            original = saved['case']
            self.assertIn(original, success('list_local_test_cases')['cases'])
            self.assertIn('error', tool('list_local_test_cases', token=grant))
            self.assertIn('error', tool('save_local_test_case', token=grant, **draft))
            updated = success('save_local_test_case', **{**draft, 'name': 'Updated fixture case'},
                              case_id=original['id'], revision=original['revision'])['case']
            self.assertIn(updated, api_request(fixture.url, route, fixture.owner_token)[1]['cases'])
            failure(tool('delete_local_test_case', case_id=original['id'], revision=original['revision']), '409')

            run = {'device': device.key, 'connection_id': device.connection_id, 'case_id': updated['id'],
                   'case_revision': updated['revision'], 'request_id': 'test-local-case-run-01', 'rounds': 2}
            wiring = {'usb_port': '1-2', 'uart': device.dev, 'cases': ['rtc-wake']}
            raw = b'older round\r\nrecent round\r\n'
            archived = {'round': 1, 'status': 'passed', 'serial_offset': 0, 'serial_size': len(b'older round\r\n'),
                        'commands': [{'index': 1, 'status': 'passed', 'expected_matched': True, 'stdout': 'ready'}]}
            recent = {'round': 2, 'status': 'passed', 'serial_offset': archived['serial_size'],
                      'serial_size': len(b'recent round\r\n')}

            def observe_case(operation, context):
                context.check()
                def archive(name, content):
                    with BytesIO(content) as stream:
                        stream.seek(len(content))
                        return operation.artifact(context, name, stream)

                report = b''.join(json.dumps(row).encode() + b'\n' for row in (archived, recent))
                return {'case': operation.case, 'case_revision': operation.custom['revision'],
                        'completed_rounds': operation.rounds, 'recent_rounds': [recent],
                        'report_artifact_id': archive('fixture-rounds.jsonl', report),
                        'serial_artifact_id': archive('fixture-serial.log', raw)}

            with mock.patch('decklab_core.board_cases.platform_tools.adb_executable', return_value='fixture-adb'), \
                    mock.patch('decklab_core.board_cases.resolve_connection', return_value=wiring), \
                    mock.patch('decklab_core.board_cases.BoardCase.run', autospec=True, side_effect=observe_case) as execute:
                availability = success('list_local_test_cases', device=device.key)
                self.assertEqual(availability['test_cases'], ['rtc-wake'])
                self.assertEqual(availability['test_case_connection']['usb_port'], '1-2')
                self.assertIn('error', tool('run_local_test_case', token=grant, **run))
                failure(tool('run_local_test_case', **dict(run, connection_id='stale-connection')), 'changed')
                failure(tool('run_local_test_case', **dict(run, case_revision=original['revision'])), '409')
                execute.assert_not_called()
                task_id = success('run_local_test_case', **run)['task']['id']
                self.assertEqual(success('run_local_test_case', **run)['task']['id'], task_id)
                for _ in range(100):
                    code, response = api_request(fixture.url, '/api/task?id=' + task_id, fixture.owner_token)
                    self.assertEqual(code, 200, response)
                    task = response['task']
                    if task['state'] not in ('queued', 'running'):
                        break
                    time.sleep(.025)
                self.assertEqual(task['state'], 'completed', task)
                self.assertEqual(task['result']['case_revision'], updated['revision'])
                self.assertEqual(task['result']['completed_rounds'], 2)
                execute.assert_called_once()

            result = success('delete_local_test_case', case_id=updated['id'], revision=updated['revision'])
            self.assertEqual(result['deleted']['id'], updated['id'])
            self.assertNotIn(updated, api_request(fixture.url, route, fixture.owner_token)[1]['cases'])
            self.assertEqual(success('get_task', task_id=task_id)['task']['id'], task_id)
            query = {'view': 'round', 'key': device.key, 'serial': board.serial, 'task_id': task_id}
            args = {'device': device.key, 'task_id': task_id}
            for row in (archived, recent):
                number = row['round']
                status, web = api_request(fixture.url, route, fixture.owner_token, query={**query, 'round': number})
                self.assertEqual(status, 200, web)
                self.assertEqual(success('get_local_test_round', **args, round_number=number), web)
                self.assertEqual(web['round']['round'], number)
                if number == 1:
                    self.assertEqual(web['round']['command_results'], [
                        {'index': 1, 'status': 'passed', 'expected_matched': True}])
                    self.assertNotIn('commands', web['round'])
                serial_artifact = web['serial_artifact']
                size, offset = serial_artifact['size'], serial_artifact['offset']
                self.assertEqual((size, offset), (row['serial_size'], row['serial_offset']))
                serial_page = success('read_download_artifact', device=device.key,
                    artifact_id=serial_artifact['artifact_id'], offset=offset, limit=size)
                self.assertEqual(base64.b64decode(serial_page['data_b64']), raw[offset:offset + size])
                self.assertEqual(serial_page['sha256'], serial_artifact['sha256'])
            failure(tool('get_local_test_round', **args, round_number=3), '404')
            failure(tool('get_local_test_round', **args, round_number=0), '400')
            self.assertIn('error', tool('get_local_test_round', token=grant, **args, round_number=1))
            self.assertEqual(api_request(fixture.url, route, fixture.owner_token,
                query={**query, 'serial': 'NOT-THE-BOARD', 'round': 1})[0], 404)

    def test_single_board_maintainer_runs_a_saved_case_and_reads_its_own_rounds(self):
        from io import BytesIO

        serial = 'LOCAL-CASE-BOARD'
        station = self.native_flash_station([(serial, 'case-board'), ('OTHER-CASE-BOARD', 'another-board')])
        with self.https_owner_gateway(station) as (fixture, _, rpc, _):
            device = fixture.manager.resolve('case-board')
            device.present = True
            device.board.attach(device)
            fixture.manager.board_registry.attach_connection(serial, device.connection_id)
            target = {'key':device.key, 'serial':serial, 'connection_id':device.connection_id}
            route = '/api/board-test-cases'
            maintainer, grant = fixture.grants.issue('device', serial=serial, role='maintainer')
            another, _ = fixture.grants.issue('device', serial=serial, role='maintainer')
            operator, _ = fixture.grants.issue('device', serial=serial, role='operator')
            raw = b'fixture round output\r\n'
            step = {'round':1, 'status':'passed', 'serial_offset':0, 'serial_size':len(raw)}

            def call(name, token=maintainer, **arguments):
                return rpc(token, 'tools/call', {'name':name, 'arguments':arguments})

            def success(name, **arguments):
                reply = call(name, **arguments)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            def observe_case(operation, context):
                context.check()
                self.assertEqual(operation.actor, grant['actor'])
                dispatch = dict(case=operation.case, case_revision=operation.custom['revision'], in_flight=1,
                    service=f'decklab-case-{context.id}-1',
                    adb_receipt={'command':'echo verified', 'round':1, 'usb_port':operation.row['usb_port'],
                                 'state':'running', 'transport_id':'17',
                                 'serial_window':{'connection_id':operation.connection, 'start_off':0}})
                context.issued(dispatch)
                dispatch['adb_receipt']['state'] = 'exited'
                context.store.observed_case_step(context.id, dispatch)
                context.store.finish_case_cleanup(context.id)

                def archive(name, content):
                    with BytesIO(content) as stream:
                        stream.seek(len(content))
                        return operation.artifact(context, name, stream)

                return dict(case=operation.case, case_revision=operation.custom['revision'], completed_rounds=1,
                            report_artifact_id=archive('rounds.jsonl', json.dumps(step).encode() + b'\n'),
                            serial_artifact_id=archive('serial.log', raw))

            status, body = api_request(fixture.url, route, fixture.token,
                                       payload={'name':'Scoped fixture', 'script':'echo verified', 'timeout':5})
            self.assertEqual(status, 200, body)
            case = body['case']
            args = {'device':device.key, 'connection_id':device.connection_id, 'case_id':case['id'],
                    'case_revision':case['revision'], 'request_id':'maintainer-local-case', 'rounds':1}
            wiring = {'usb_port':'1-2', 'uart':'fixture-tty', 'cases':['rtc-wake']}
            with mock.patch('decklab_core.board_cases.platform_tools.adb_executable', return_value='fixture-adb'), \
                    mock.patch('decklab_core.board_cases.resolve_connection', return_value=wiring), \
                    mock.patch('decklab_core.board_cases.BoardCase.run', autospec=True, side_effect=observe_case) as execute:
                status, listed = api_request(fixture.url, route, maintainer, query=target)
                self.assertEqual(status, 200, listed)
                self.assertEqual(success('list_local_test_cases', device=device.key), listed)
                definition = next(row for row in listed['cases'] if row['id'] == case['id'])
                self.assertEqual(definition['revision'], case['revision'])
                self.assertNotIn('script', definition)
                self.assertNotIn('commands', definition)
                self.assertEqual(api_request(fixture.url, route, operator, query=target)[0], 403)
                self.assertNotEqual(api_request(fixture.url, route, maintainer,
                    query=dict(target, key='another-board'))[0], 200)
                self.assertIn('error', call('run_local_test_case', token=operator, **args))
                self.assertTrue(call('run_local_test_case', **dict(args, connection_id='old'))['result']['isError'])
                execute.assert_not_called()

                task = success('run_local_test_case', **args)['task']
                self.assertEqual(task['actor'], grant['actor'])
                status, replay = api_request(fixture.url, '/api/task-start', maintainer, payload={**target,
                    'kind':'board-test', 'case':case['id'], 'case_revision':case['revision'],
                    'request_id':args['request_id'], 'rounds':1})
                self.assertEqual(status, 202, replay)
                self.assertEqual(replay['task']['id'], task['id'])
                for _ in range(100):
                    task = success('get_task', task_id=task['id'])['task']
                    if task['state'] not in ('queued', 'running'):
                        break
                    time.sleep(.025)
                self.assertEqual(task['state'], 'completed', task)
                execute.assert_called_once()

            query = dict(target, view='round', task_id=task['id'], round=1)
            status, evidence = api_request(fixture.url, route, maintainer, query=query)
            self.assertEqual(status, 200, evidence)
            self.assertEqual(success('get_local_test_round', device=device.key, task_id=task['id'],
                                     round_number=1), evidence)
            self.assertEqual(evidence['round'], step)
            artifact = evidence['serial_artifact']
            page = success('read_download_artifact', device=device.key,
                           artifact_id=artifact['artifact_id'], limit=artifact['size'])
            self.assertEqual(base64.b64decode(page['data_b64']), raw)
            self.assertEqual(api_request(fixture.url, route, another, query=query)[0], 404)
            self.assertTrue(call('get_local_test_round', token=another, device=device.key,
                                 task_id=task['id'], round_number=1)['result']['isError'])

    def test_device_preferences_share_preview_and_revision_with_web(self):
        with self.https_owner_gateway() as (fixture, _, rpc, _):
            grant, _ = fixture.grant_store.issue('all')
            route = '/api/device-preferences'

            def tool(name, token=fixture.owner_token, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': arguments})

            def success(name, **arguments):
                reply = tool(name, **arguments)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            status, before = api_request(fixture.url, route, fixture.owner_token)
            self.assertEqual(status, 200, before)
            self.assertEqual(success('get_device_preferences'), before)
            self.assertIn('error', tool('get_device_preferences', token=grant))
            port = fixture.device.by_path
            patch = {'revision': before['revision'],
                     'configuration': {'version': 1, 'ports': {port: {'label': 'pico-serial-fixture'}}}}
            preview = success('change_device_preferences', action='preview', **patch)
            self.assertTrue(preview['preview'])
            self.assertEqual(api_request(fixture.url, route, fixture.owner_token)[1], before)
            self.assertIn('error', tool('change_device_preferences', token=grant, action='save', **patch))
            saved = success('change_device_preferences', action='save', **patch)
            _, readback = api_request(fixture.url, route, fixture.owner_token)
            self.assertEqual(readback['revision'], saved['revision'])
            self.assertEqual(readback['configuration'], preview['configuration'])
            self.assertEqual(fixture.device.label, 'pico-serial-fixture')
            stale = tool('change_device_preferences', action='save', **patch)
            self.assertTrue(stale.get('error') or stale['result'].get('isError'), stale)
            self.assertIn('409', json.dumps(stale))
            fixture.send.assert_not_called()
            fixture.probe.assert_not_called()

    def test_owner_device_maintenance_matches_the_web_and_rejects_unconfirmed_actions(self):
        with self.https_owner_gateway() as (fixture, _, rpc, _):
            device = fixture.device
            target = {'device': device.key, 'connection_id': device.connection_id}

            def tool(name, token=fixture.owner_token, **args):
                return rpc(token, 'tools/call', {'name': name, 'arguments': args})

            def payload(reply):
                self.assertIn('structuredContent', reply['result'], reply)
                return reply['result']['structuredContent']

            for name in ('get_station_diagnostics', 'rename_device', 'prepare_device_replacement', 'reconnect_serial'):
                self.assertIn('error', tool(name, token=fixture.token))

            fixture.control.https_status = {
                'state': 'failed', 'port': 8444, 'phase': 'certificate', 'error': 'private certificate detail',
            }
            management = [('fixture-rack-asset', 'redfish', {'reachable': False, 'checked_at': 123,
                          'error': 'Redfish processor is absent; asset identity could not be verified'})]
            with mock.patch.object(fixture.manager, 'management_diagnostics', return_value=management):
                report = payload(tool('get_station_diagnostics'))
                status, web_report = api_request(fixture.url, '/api/diagnostics', fixture.owner_token)
            self.assertEqual(status, 200, web_report)
            for name in ('version', 'boards', 'retention', 'management'):
                self.assertEqual(report[name], web_report[name])
            self.assertEqual(report['management'][0]['state'], 'processor-absent')
            self.assertNotIn('fixture-rack-asset', json.dumps(report))
            status, web_health = api_request(fixture.url, '/healthz', fixture.owner_token)
            self.assertEqual(status, 200, web_health)
            self.assertEqual(report['web'], {
                'version': web_health['version'], 'backend_transport': web_health['backend_transport'],
                'listeners': {'http_port': web_health['listeners']['http_port'],
                              'https': {'state': 'failed', 'port': 8444, 'phase': 'certificate'}},
            })
            status, collector = api_request(fixture.url, '/api/health', fixture.owner_token)
            self.assertEqual(status, 200, collector)
            for name in ('version', 'online', 'pending', 'offline', 'logging_ok'):
                self.assertEqual(report['collector_health'][name], collector[name])
            self.assertEqual(report['read_errors'], {})
            self.assertNotIn(device.key, json.dumps(report))

            stale = tool('rename_device', **dict(target, connection_id='stale-connection'), label='wrong')
            self.assertTrue(stale['result']['isError'], stale)
            self.assertEqual(payload(tool('rename_device', **target, label='renamed-fixture'))['device_key'], device.key)
            _, listing = api_request(fixture.url, '/api/devices', fixture.owner_token)
            self.assertEqual(listing['devices'][0]['label'], 'renamed-fixture')
            self.assertEqual(listing['devices'][0]['connection_id'], device.connection_id)

            with mock.patch.object(fixture.manager, 'prepare_switch') as swap, mock.patch(
                    'decklab_core.actions.try_rescue') as rescue:
                denied = tool('prepare_device_replacement', **target, confirmed=False)
                self.assertTrue(denied['result']['isError'], denied)
                unsupported = tool('reconnect_serial', **target, request_id='reconnect-fixture', confirmed=True)
                self.assertIn('unsupported-contract', json.dumps(unsupported))
                swap.assert_not_called()
                rescue.assert_not_called()
            fixture.send.assert_not_called()

    def test_station_diagnostics_keep_web_status_when_the_collector_is_unavailable(self):
        with self.https_owner_gateway() as (fixture, _, rpc, _):
            handler = fixture.control.RequestHandlerClass
            original_get = handler.do_GET

            def collector_unavailable(request):
                if urlsplit(request.path).path in ('/api/health', '/api/diagnostics'):
                    return request._json(502, {'error': 'private backend detail'})
                return original_get(request)

            with mock.patch.object(handler, 'do_GET', collector_unavailable):
                response = rpc(fixture.owner_token, 'tools/call',
                               {'name': 'get_station_diagnostics', 'arguments': {}})
                report = response['result']['structuredContent']
                self.assertEqual(report['web']['backend_transport'], 'local')
                self.assertTrue(report['web']['version'])
                self.assertEqual(report['collector_health'], {})
                self.assertEqual(report['read_errors'], {
                    'collector': {'http_status': 502}, 'summary': {'http_status': 502},
                })
                self.assertNotIn('private backend detail', json.dumps(response))

    def test_desktop_component_can_resolve_the_same_package_as_the_web(self):
        package = {'name': 'desktop-fixture.deb', 'url': 'https://example.test/desktop-fixture.deb',
                   'sha256': 'b' * 64}
        with self.https_owner_gateway() as (fixture, _, rpc, _), \
                mock.patch('decklab_core.updates.station_profile', return_value=True), \
                mock.patch('decklab_core.updates.desktop_installed', return_value=False), \
                mock.patch('decklab_core.updates.desktop_package', return_value=package) as resolve, \
                mock.patch.object(fixture.control.RequestHandlerClass, '_local_package_install_available', return_value=True):
            def component(token=fixture.owner_token, **arguments):
                return rpc(token, 'tools/call', {'name': 'get_desktop_component', 'arguments': arguments})

            self.assertIn('error', component(fixture.token, include_package=True))
            status = component()['result']['structuredContent']
            self.assertTrue(status['needed'])
            self.assertNotIn('package', status)
            resolve.assert_not_called()
            _, web = api_request(fixture.url, '/api/components/desktop', fixture.owner_token)
            self.assertTrue(web['local_install'])
            self.assertEqual(web['package'], package)
            actual = component(include_package=True)['result']['structuredContent']
            self.assertEqual(actual, dict(web, local_install=False))

    def test_hardware_actions_read_the_web_control_routes_for_the_selected_attachment(self):
        from test_flash_discovery_integration import automatic_flashing

        station = automatic_flashing([('CONTROL-FIXTURE', 'control-board')])
        with self.https_owner_gateway(station) as (fixture, _, rpc, _):
            device = fixture.manager.resolve('control-board')
            device.present = True
            device.board.attach(device)
            wiring = {'name': 'Fixture controller', 'number': 0, 'revision': 'a' * 64}
            capabilities = {'supported': True, 'actions': ['power-on'],
                            'providers': {'power-on': 'esphome-board'},
                            'routes': {'power-on': ['esphome-board', 'home-assistant']}}
            target = {'device': device.key, 'connection_id': device.connection_id}
            handler = fixture.control.RequestHandlerClass
            original_get = handler.do_GET
            hardware_queries = []

            def record_hardware(request):
                if urlsplit(request.path).path == '/api/hardware':
                    hardware_queries.append(request.path)
                return original_get(request)

            def hardware(arguments):
                return rpc(fixture.token, 'tools/call', {'name': 'hardware_actions', 'arguments': arguments})

            with mock.patch.object(handler, 'do_GET', record_hardware), \
                    mock.patch.object(fixture.manager.hardware, 'available', return_value=capabilities), \
                    mock.patch.object(fixture.manager.hardware, 'wiring', return_value=wiring):
                status, web = api_request(fixture.url, '/api/hardware', fixture.token, query={
                    'key': device.key, 'serial': device.serial, 'connection_id': device.connection_id,
                })
                self.assertEqual(status, 200, web)
                response = hardware(target)
                self.assertIn('structuredContent', response['result'], response)
                actual = response['result']['structuredContent']
                self.assertEqual(actual, dict(web, connection_id=device.connection_id))
                self.assertEqual(len(hardware_queries), 2)
                stale = hardware(dict(target, connection_id='previous-attachment'))
                self.assertTrue(stale['result']['isError'], stale)
                self.assertIn('stale', json.dumps(stale))
                self.assertEqual(len(hardware_queries), 2)

    def test_share_tools_use_the_same_grants_and_links_as_web(self):
        with self.https_owner_gateway() as (fixture, _, rpc, _):
            route = '/api/agent-grants'
            device = fixture.device

            def tool(name, token=fixture.owner_token, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': arguments})

            def success(name, **arguments):
                reply = tool(name, **arguments)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            def web_grants():
                status, result = api_request(fixture.url, route, fixture.owner_token)
                self.assertEqual(status, 200, result)
                return result

            original = web_grants()
            self.assertEqual(success('list_agent_grants'), original)
            self.assertIn('error', tool('list_agent_grants', token=fixture.token))
            self.assertIn('error', tool('create_agent_grant', token=fixture.token, scope='all'))
            self.assertIn('error', tool('create_web_share_link', token=fixture.token))
            self.assertIn('error', tool('revoke_agent_grant', token=fixture.token, grant_id=fixture.grant['id']))
            self.assertTrue(success('get_workbench_access')['workbench_actions']['web_sharing'])
            restricted = success('get_workbench_access', token=fixture.token)
            self.assertFalse(restricted['workbench_actions']['web_sharing'])
            with mock.patch('decklab_core.control_server.installation_version', return_value='1.19.142'):
                status, website = api_request(fixture.url, '/api/access', fixture.token)
                self.assertEqual(status, 200, website)
                access = success('get_workbench_access', token=fixture.token)
                self.assertEqual(access['package_version'], website['package_version'])
                self.assertEqual(access['web_component_version'], website['web_component_version'])
                self.assertNotIn('local_origin', access)
            with mock.patch.object(fixture.control.RequestHandlerClass, 'auth_token', ''):
                status, website = api_request(fixture.url, '/api/access', fixture.token)
                self.assertEqual(status, 200, website)
                self.assertTrue(website['open_access'])
                self.assertFalse(website['share_enabled'])
                public = success('get_workbench_access', token=fixture.token)
                self.assertTrue(public['workbench_actions']['web_sharing'])
            stale = tool('create_agent_grant', scope='connection', device=device.key, connection_id='old-connection')
            self.assertTrue(stale.get('error') or stale['result'].get('isError'), stale)
            self.assertEqual(web_grants(), original)

            issued = success('create_agent_grant', scope='connection', device=device.key,
                             connection_id=device.connection_id)
            grant_id = issued['grant']['id']
            self.assertEqual(issued['grant']['connection_id'], device.connection_id)
            listed = web_grants()
            self.assertEqual(success('list_agent_grants'), listed)
            self.assertIn(grant_id, {row['id'] for row in listed['grants']})
            self.assertNotIn(issued['token'], json.dumps(listed))
            self.assertEqual(api_request(fixture.url, '/api/devices', issued['token'])[0], 200)

            revoked = success('revoke_agent_grant', grant_id=grant_id)
            self.assertEqual(revoked['id'], grant_id)
            self.assertIn('sessions_closed', revoked)
            self.assertEqual(api_request(fixture.url, '/api/devices', issued['token'])[0], 401)
            self.assertTrue(next(row for row in web_grants()['grants'] if row['id'] == grant_id)['revoked'])

            link = success('create_web_share_link', device=device.key)
            target = urlsplit(link['path'])
            self.assertEqual(unquote(target.fragment), 'device=' + device.key)
            self.assertGreater(link['expires_in'], 0)
            browser = build_opener(HTTPCookieProcessor(CookieJar()))
            with browser.open(fixture.url + target.path, timeout=3) as page:
                self.assertEqual(page.status, 200)
            with browser.open(fixture.url + '/api/devices', timeout=3) as response:
                self.assertIn(device.key, {board['key'] for board in json.load(response)['devices']})
            fixture.send.assert_not_called()
            fixture.probe.assert_not_called()

    def test_log_line_link_uses_the_archived_byte_position_and_connection_scope(self):
        from test_archive_connections import NAME, OLD, write_capture

        with self.https_owner_gateway() as (fixture, _, rpc, _):
            device = fixture.device
            root = Path(device.stable_dir()).parent
            data = write_capture(root, device.connection_id, 'share this line')
            write_capture(root, OLD, 'other connection')
            offset = data.index(b'\n') + 1

            def link(token, **extra):
                args = {'device': device.key, 'file': NAME, 'offset': offset, **extra}
                return rpc(token, 'tools/call', {'name': 'create_log_line_link', 'arguments': args})['result']

            path = link(fixture.token)['structuredContent']['path']
            self.assertEqual(parse_qs(urlsplit(path).fragment), {
                'device': [device.key], 'log': [NAME], 'at': [str(offset)], 'connection': [device.connection_id]})
            self.assertTrue(link(fixture.token, offset=offset + 1)['isError'])
            self.assertTrue(link(fixture.token, archive_connection=OLD)['isError'])
            _, catalog = api_request(fixture.url, '/api/logs', fixture.owner_token,
                                     query={'key': device.key, 'archive_connection': OLD})
            boot = catalog['boots'][0]['id']
            path = link(fixture.owner_token, archive_connection=OLD, boot_id=boot)['structuredContent']['path']
            self.assertEqual(parse_qs(urlsplit(path).fragment), {
                'device': [device.key], 'log': [NAME], 'at': [str(offset)], 'connection': [OLD], 'boot': [boot]})

    def test_mcp_log_download_returns_the_same_file_as_the_web_archive(self):
        from test_archive_connections import NAME, OLD, write_capture

        with self.https_owner_gateway() as (fixture, _, rpc, _):
            device = fixture.device
            root = Path(device.stable_dir()).parent
            current = write_capture(root, device.connection_id, '串口原始日志')
            earlier = write_capture(root, OLD, 'earlier capture')

            def lookup(token, **extra):
                arguments = {'device': device.key, 'file': NAME, **extra}
                return rpc(token, 'tools/call', {'name': 'get_log_download', 'arguments': arguments})['result']

            def download(path, token):
                with urlopen(Request(fixture.url + path, headers={'Authorization': 'Bearer ' + token}),
                             timeout=5) as response:
                    self.assertIn('attachment', response.headers['Content-Disposition'])
                    return response.read()

            item = lookup(fixture.token)['structuredContent']
            expected_path = '/api/log?' + urlencode({'key': device.key, 'file': NAME,
                                                       'connection_id': device.connection_id, 'download': 1})
            self.assertEqual(item['size'], len(current))
            self.assertEqual(download(item['download_path'], fixture.token), download(expected_path, fixture.token))
            self.assertEqual(download(item['download_path'], fixture.token), current)
            self.assertTrue(lookup(fixture.token, archive_connection=OLD)['isError'])
            self.assertTrue(lookup(fixture.token, file='../' + NAME)['isError'])
            older = lookup(fixture.owner_token, archive_connection=OLD)['structuredContent']
            self.assertEqual(download(older['download_path'], fixture.owner_token), earlier)
            with self.assertRaises(HTTPError) as denied:
                download(older['download_path'], fixture.token)
            self.assertEqual(denied.exception.code, 403)
            denied.exception.close()

    def test_probe_settings_share_the_web_connection_check_and_saved_command(self):
        with self.https_owner_gateway() as (fixture, _, rpc, _):
            device = fixture.device
            query = {'key': device.key, 'connection_id': device.connection_id}
            args = {'device': device.key, 'connection_id': device.connection_id}
            route = '/api/probe-settings'

            def tool(name, token=fixture.owner_token, **extra):
                return rpc(token, 'tools/call', {'name': name, 'arguments': {**args, **extra}})

            status, original = api_request(fixture.url, route, fixture.owner_token, query=query)
            self.assertEqual(status, 200, original)
            self.assertEqual(tool('get_probe_settings')['result']['structuredContent'], original)
            patch = {'mode': 'custom', 'command': "printf 'fixture-host\\n'"}
            stale = tool('set_probe_settings', connection_id='old-connection', **patch)
            self.assertTrue(stale.get('error') or stale['result'].get('isError'), stale)
            self.assertIn('error', tool('set_probe_settings', token=fixture.token, **patch))
            self.assertEqual(api_request(fixture.url, route, fixture.owner_token, query=query), (200, original))

            saved = tool('set_probe_settings', **patch)['result']
            self.assertIn('structuredContent', saved)
            status, current = api_request(fixture.url, route, fixture.owner_token, query=query)
            self.assertEqual(status, 200, current)
            self.assertEqual({key: current[key] for key in patch}, patch)
            fixture.send.assert_not_called()
            fixture.probe.assert_not_called()

    def test_station_settings_use_the_web_revision_and_redaction(self):
        from decklab_core.web_settings import WebSettings

        with self.https_owner_gateway() as (fixture, _, rpc, base):
            settings = WebSettings(Path(base) / 'settings.json', {'DECKLAB_AUTH_TOKEN': fixture.owner_token})
            fixture.control.activate_settings = mock.Mock(return_value={'state': 'applying'})
            route = '/api/settings'

            def tool(name, token=fixture.owner_token, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': arguments})

            def success(name, **arguments):
                reply = tool(name, **arguments)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            def rejected(name, **arguments):
                reply = tool(name, **arguments)
                self.assertTrue(reply.get('error') or reply.get('result', {}).get('isError'), reply)

            with mock.patch.object(fixture.control.RequestHandlerClass, 'settings', settings), \
                    mock.patch('decklab_core.flash_runner.executor_capabilities', return_value=set()):
                status, original = api_request(fixture.url, route, fixture.owner_token)
                self.assertEqual(status, 200, original)
                self.assertEqual(success('get_station_settings'), original)
                self.assertNotIn(fixture.owner_token, json.dumps(original))
                self.assertEqual(original['configuration']['environment']['AUTH_TOKEN'], {'$redacted': True})
                self.assertTrue(original['restart_available'])

                export_name = 'export_station_settings'
                for token, expected in ((fixture.owner_token, True), (fixture.token, False)):
                    advertised = rpc(token, 'tools/list', {})['result']['tools']
                    entry = next((entry for entry in advertised if entry['name'] == export_name), None)
                    self.assertEqual(entry is not None, expected)
                    if entry:
                        self.assertNotIn('include_secrets', entry['inputSchema']['properties'])
                rejected(export_name, token=fixture.token)
                rejected(export_name, target='backend')
                status, exported = api_request(fixture.url, route, fixture.owner_token,
                                               payload={'action': 'export', 'include_secrets': False})
                self.assertEqual(status, 200, exported)
                pack = {'format': 'decklab-settings', 'version': 1, 'configuration': exported['configuration']}
                self.assertEqual(success(export_name), pack)
                status, preferences = api_request(fixture.url, '/api/device-preferences', fixture.owner_token)
                self.assertEqual(status, 200, preferences)
                with_preferences = success(export_name, include_preferences=True)
                self.assertEqual(with_preferences, {**pack, 'preferences': preferences['configuration']})
                self.assertNotIn(fixture.owner_token, json.dumps(with_preferences))
                self.assertEqual(success('preview_station_settings', revision=original['revision'],
                                         configuration=pack['configuration'])['changes'], [])
                self.assertEqual(success('change_device_preferences', action='preview',
                                         revision=preferences['revision'],
                                         configuration=with_preferences['preferences'])['changes'], [])

                patch = {'revision': original['revision'], 'configuration': {'version': 1, 'environment': {
                    'LOG_RETENTION_DAYS': '14', 'AUTH_TOKEN': {'$redacted': True}}}}
                rejected('get_station_settings', token=fixture.token)
                rejected('get_station_settings', target='backend')
                rejected('save_station_settings', token=fixture.token, **patch)
                rejected('activate_station_settings', token=fixture.token, revision=original['revision'])
                preview = success('preview_station_settings', **patch)
                self.assertEqual(preview['changes'], ['LOG_RETENTION_DAYS'])
                self.assertTrue(preview['preview'])
                self.assertEqual(success('get_station_settings'), original)
                fixture.control.activate_settings.assert_not_called()

                saved = success('save_station_settings', **patch)
                status, current = api_request(fixture.url, route, fixture.owner_token)
                self.assertEqual(status, 200, current)
                self.assertEqual(current['revision'], saved['revision'])
                self.assertEqual(current['configuration']['environment']['LOG_RETENTION_DAYS'], '14')
                self.assertEqual(settings.snapshot(secrets=True)['configuration']['environment']['AUTH_TOKEN'],
                                 fixture.owner_token)
                rejected('save_station_settings', **patch)
                rejected('activate_station_settings', revision=original['revision'])
                fixture.control.activate_settings.assert_not_called()
                self.assertEqual(success('activate_station_settings', revision=saved['revision'])['state'], 'applying')
                fixture.control.activate_settings.assert_called_once_with(saved['revision'])

    def test_update_check_uses_the_same_channel_and_package_as_web(self):
        fixture_update = {'platform': 'linux', 'current': '1.19.135', 'latest': '1.19.136',
                          'package': {'name': 'decklab_1.19.136_amd64.deb', 'sha256': '1' * 64},
                          'channel': 'community', 'release_notes': 'Fixture release notes'}
        with self.https_owner_gateway() as (fixture, _, rpc, _), \
                mock.patch('decklab_core.updates.check_update', side_effect=lambda: fixture_update.copy()) as check:
            fixture.control.open_update_installer = mock.Mock()
            arguments = {'name': 'check_station_update', 'arguments': {}}
            self.assertIn('error', rpc(fixture.token, 'tools/call', arguments))
            check.assert_not_called()
            status, web = api_request(fixture.url, '/api/update-check', fixture.owner_token)
            self.assertEqual(status, 200, web)
            self.assertTrue(web['local_install'])
            reply = rpc(fixture.owner_token, 'tools/call', arguments)
            self.assertEqual(reply['result']['structuredContent'], dict(web, local_install=False))
            fixture.control.open_update_installer.assert_not_called()
            self.assertEqual(check.call_count, 2)

    def test_update_status_matches_owner_http_and_does_not_check_the_release_channel(self):
        with self.https_owner_gateway() as (fixture, _, rpc, _), \
                mock.patch('decklab_core.updates.check_update', side_effect=AssertionError('network access')), \
                mock.patch('decklab_core.updates.platform_name', return_value='windows'), \
                mock.patch('decklab_core.updates.station_profile', return_value=True), \
                mock.patch('decklab_core.updates.desktop_installed', return_value=False), \
                mock.patch('decklab_core.updates.titanx_installed', return_value=True), \
                mock.patch('decklab_core.updates.packaged_update_base', return_value='https://releases.example.test'):
            handler = fixture.control.RequestHandlerClass
            handler.web_assets_enabled = True
            handler.web_runtime_supported = True
            handler.web_assets = SimpleNamespace(version='1.19.136', digest='a' * 64)
            fixture.control.windows_web_update_status = mock.Mock(return_value='ready')
            fixture.control.web_rollback_offer = mock.Mock(return_value={'version': '1.19.135', 'token': 'b' * 64})
            fixture.control.open_web_rollback = mock.Mock()
            fixture.control.open_update_installer = mock.Mock()
            receipt = fixture.control.update_install_status = mock.Mock(return_value={
                'state': 'installed', 'version': '1.19.136', 'component': 'web', 'updated': 101.5,
            })
            arguments = {'name': 'get_station_update_status', 'arguments': {}}
            all_token, _ = fixture.grant_store.issue('all')
            for token in (fixture.token, all_token):
                tools = rpc(token, 'tools/list', {})['result']['tools']
                self.assertNotIn(arguments['name'], {tool['name'] for tool in tools})
                self.assertIn('error', rpc(token, 'tools/call', arguments))
            receipt.assert_not_called()
            status, web = api_request(fixture.url, '/api/update-status', fixture.owner_token)
            self.assertEqual(status, 200, web)
            self.assertEqual(web['update_install_status'], receipt.return_value)
            self.assertEqual(web['web_rollback_version'], '1.19.135')
            self.assertEqual(web['local_web_actions'], {
                'install_package': True, 'update_web': True, 'rollback_web': True,
                'install_desktop': True, 'install_titanx': False,
            })
            self.assertNotIn('b' * 64, json.dumps(web))
            reply = rpc(fixture.owner_token, 'tools/call', arguments)
            self.assertEqual(reply['result']['structuredContent'], web)
            fixture.control.windows_web_update_status.return_value = 'single-process'
            status = rpc(fixture.owner_token, 'tools/call', arguments)['result']['structuredContent']
            self.assertEqual(status['web_update_status'], 'single-process')
            self.assertIsNone(status['web_rollback_version'])
            self.assertFalse(status['local_web_actions']['update_web'])
            self.assertFalse(status['local_web_actions']['rollback_web'])
            fixture.control.web_update_only = True
            status = rpc(fixture.owner_token, 'tools/call', arguments)['result']['structuredContent']
            self.assertFalse(status['local_web_actions']['install_package'])
            self.assertFalse(status['local_web_actions']['install_desktop'])
            self.assertFalse(status['local_web_actions']['install_titanx'])
            self.assertEqual(fixture.control.web_rollback_offer.call_count, 2)
            fixture.control.open_update_installer.assert_not_called()
            fixture.control.open_web_rollback.assert_not_called()

    def test_agent_archive_reads_original_frame_without_the_execution_process(self):
        from decklab_core.device_agent_chats import chat_store

        with self.https_owner_gateway() as (fixture, _, rpc, base), \
                mock.patch('decklab_core.control_server.BASE', base), \
                mock.patch.object(fixture.control.RequestHandlerClass, 'agent_socket', Path(base) / 'stopped.sock'):
            archive = chat_store(base)
            chat_id, turn_id, other = '1' * 32, '2' * 32, '3' * 32
            frame = {'id': 'saved-frame'}
            png = ('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8'
                   '/x8AAwMCAO+aWZ0AAAAASUVORK5CYII=')
            archive.begin(chat_id, turn_id, 'web', 'Fixture target', 'fixture', 'Inspect adapter')
            self.assertTrue(archive.save_frame(turn_id, frame, png))
            archive.event(turn_id, {'tool': 'capture_desktop', 'phase': 'tool-end', 'replay_frame': frame['id']})
            archive.finish(turn_id, {'answer': 'Captured'}, 200)

            def tool(name, token=fixture.owner_token, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': arguments})

            route = '/api/device-agent/chats'
            status, entries = api_request(fixture.url, route, fixture.owner_token,
                                          query={'q': 'fixture target', 'source': 'web'})
            self.assertEqual(status, 200, entries)
            self.assertEqual(tool('list_device_agent_chats', query='fixture target',
                                  source='web')['result']['structuredContent'], entries)
            status, detail = api_request(fixture.url, route, fixture.owner_token, query={'chat_id': chat_id})
            self.assertEqual(status, 200, detail)
            self.assertEqual(tool('read_device_agent_chat', chat_id=chat_id)['result']['structuredContent'], detail)
            self.assertEqual(detail['turns'][0]['events'][0]['replay_frame'], frame['id'])
            self.assertIn('error', tool('list_device_agent_chats', token=fixture.token))
            self.assertIn('error', tool('read_device_agent_chat', token=fixture.token, chat_id=chat_id))

            args = {'chat_id': chat_id, 'turn_id': turn_id, 'frame_id': frame['id']}
            self.assertIn('error', tool('get_device_agent_frame', token=fixture.token, **args))
            self.assertTrue(tool('get_device_agent_frame', **{**args, 'chat_id': other})['result']['isError'])
            content = tool('get_device_agent_frame', **args)['result']['content']
            self.assertEqual(json.loads(content[0]['text']), args)
            url = fixture.url + f'/api/device-agent/frame?chat_id={chat_id}&turn_id={turn_id}&frame_id={frame["id"]}'
            request = Request(url, headers={'Authorization': 'Bearer ' + fixture.owner_token})
            with urlopen(request, timeout=3) as response:
                self.assertEqual(response.headers.get_content_type(), 'image/png')
                self.assertEqual(response.read(), base64.b64decode(content[1]['data']))
            self.assertEqual(content[1], {'type': 'image', 'mimeType': 'image/png', 'data': png})

    def test_graphical_chat_turn_includes_suite_state_and_original_frames(self):
        from decklab_core.device_agent_chats import chat_store
        from decklab_core.visual_suites import visual_suites

        with self.https_owner_gateway() as (fixture, _, rpc, base), \
                mock.patch('decklab_core.control_server.BASE', base), \
                mock.patch.object(fixture.control.RequestHandlerClass, 'agent_socket', Path(base) / 'stopped.sock'):
            run_id, first, second = '4' * 32, '5' * 32, '6' * 32
            before = {'id': 'before-input', 'width': 1, 'height': 1}
            final = {'id': 'final-frame', 'width': 1, 'height': 1}
            png = ('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8'
                   '/x8AAwMCAO+aWZ0AAAAASUVORK5CYII=')
            chats, suite = chat_store(base), visual_suites(base)
            chats.begin(run_id, first, 'visual', 'Fixture target', 'FIXTURE', 'Open the settings window')
            chats.event(first, {'tool': 'click_desktop', 'phase': 'tool-end', 'ok': True,
                                'id': 'click-receipt', 'frame_id': before['id'], 'input': {'x': 0, 'y': 0}})
            chats.finish(first, {'answer': 'Settings opened', 'verdict': 'PASS'}, 200)
            chats.begin(run_id, second, 'visual', 'Fixture target', 'FIXTURE', 'Check another screen')
            chats.partial_answer(second, 'Looking at the screen')
            directory = suite.root / run_id
            directory.mkdir(parents=True)
            (directory / 'SCREEN-before-1.png').write_bytes(base64.b64decode(png))
            run = {'state': 'running', 'results': [{'id': 'SCREEN', 'turn_id': first, 'screenshot': final,
                   'input_observations': [{'image': 'SCREEN-before-1.png', 'frame': before}]}]}
            suite._write(directory, run)

            def tool(name, token=fixture.owner_token, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': arguments})

            def turn(turn_id):
                arguments = {'chat_id': run_id, 'turn_id': turn_id}
                status, web = api_request(fixture.url, '/api/device-agent/chats', fixture.owner_token, query=arguments)
                self.assertEqual(status, 200, web)
                self.assertEqual(tool('read_device_agent_turn', **arguments)['result']['structuredContent'], web)
                return web

            live = turn(second)
            self.assertEqual(live['visual_run_state'], 'running')
            self.assertEqual(live['turn']['state'], 'running')
            suite._write(directory, {**run, 'state': 'interrupted'})
            interrupted = turn(second)
            self.assertEqual(interrupted['visual_run_state'], 'interrupted')
            self.assertEqual(interrupted['turn']['state'], 'interrupted')
            self.assertEqual(interrupted['turn']['answer'], 'Looking at the screen')

            finished = turn(first)['turn']
            self.assertEqual(finished['state'], 'completed')
            self.assertEqual(finished['verdict'], 'PASS')
            self.assertEqual(finished['recorded_frames'], {before['id']: before, final['id']: final})
            step = finished['events'][0]
            self.assertEqual((step['id'], step['frame_id'], step['input']),
                             ('click-receipt', before['id'], {'x': 0, 'y': 0}))
            chat = tool('read_device_agent_chat', chat_id=run_id)['result']['structuredContent']
            self.assertEqual({row['id']: row for row in chat['turns']},
                             {first: finished, second: interrupted['turn']})
            self.assertEqual(chat['visual_run_state'], 'interrupted')
            original = tool('get_device_agent_frame', chat_id=run_id, turn_id=first,
                            frame_id=before['id'])['result']['content'][1]
            self.assertEqual(original['data'], png)
            self.assertIn('error', tool('read_device_agent_turn', token=fixture.token, chat_id=run_id, turn_id=first))

    def test_fleet_owner_tools_share_web_state_and_center_allocations(self):
        from http.client import HTTPConnection
        from decklab_core.fleet_node import FleetNode
        from decklab_core.models import Board
        from tools.fleet_ci_acceptance import Client, until
        from tools.test_fleet_station import build_center_fixture, center, center_command

        with self.https_owner_gateway() as (fixture, _, rpc, base), ExitStack() as cleanup:
            cleanup.enter_context(mock.patch('decklab_core.fleet_node.deployment_center', return_value=('', None)))
            device = fixture.device
            serial = 'FLEET-MCP-FIXTURE'
            record = fixture.manager.store.bind({'serial': serial, 'identity_status': 'confirmed',
                                                 'serial_source': 'device-tree'}, device.by_path, device.dev)
            board = Board(record)
            fixture.manager.boards[serial] = board
            board.attach(device)
            device.probe_info = dict(record['info'])
            device.history_loaded = True
            path = Path(base) / 'fleet-center.sqlite3'
            binary = build_center_fixture(Path(base) / 'center-runtime')
            project_token = center_command(binary, path, 'project-token', 'fixture-team')
            invite = center_command(binary, path, 'invite', 'fixture-team')
            port = cleanup.enter_context(center(path, binary=binary))
            origin = f'http://127.0.0.1:{port}'
            registry = Client(origin, project_token, allow_loopback=True)
            collector_address = fixture.control.RequestHandlerClass.collector_socket
            local = FleetNode(Path(base) / 'station',
                             lambda timeout: HTTPConnection(*collector_address, timeout=timeout), interval=.05)
            cleanup.callback(local.close)
            fixture.control.fleet_node = local
            grant, _ = fixture.grant_store.issue('all')

            def web(payload=None):
                status, result = api_request(fixture.url, '/api/fleet-node', fixture.owner_token,
                                             payload=payload, headers={'Origin': fixture.url})
                self.assertEqual(status, 200, result)
                return result

            def call(tool_name, token=fixture.owner_token, **kwargs):
                return rpc(token, 'tools/call', {'name': tool_name, 'arguments': kwargs})

            def tool(tool_name, **kwargs):
                result = call(tool_name, **kwargs)['result']
                self.assertNotIn(invite, json.dumps(result))
                self.assertNotIn('token', result.get('structuredContent', {}))
                return result['structuredContent']

            def sync(revision):
                return until(lambda: tool('get_fleet_station'), lambda state: state['synced_revision'] == revision,
                             'sharing revision acknowledged by the center', 6, .05)

            def state(aid):
                return registry.tool('get_allocation', allocation_id=aid)['allocation']['state']

            def release(aid):
                registry.tool('release_allocation', allocation_id=aid, request_id='release-' + aid)
                until(lambda: state(aid), lambda value: value == 'released', 'original allocation released', 6, .05)

            self.assertEqual(tool('get_fleet_station'), web())
            details = {'center_url': origin, 'name': 'Fixture workstation',
                       'registration_code': invite}
            self.assertIn('error', call('enroll_fleet_station', token=grant, **details))
            self.assertIn('error', call('get_fleet_station', token=grant))
            self.assertFalse(web()['enrolled'])
            enrolled = tool('enroll_fleet_station', **details)
            self.assertEqual(sync(enrolled['revision'])['node_id'], web()['node_id'])
            self.assertEqual(registry.tool('list_resources')['resources'], [])

            sharing = {'paused': False, 'share_all': False, 'shared_serials': [serial]}
            self.assertIn('error', call('configure_fleet_sharing', token=grant,
                                        revision=enrolled['revision'], **sharing))
            selected = tool('configure_fleet_sharing', revision=enrolled['revision'], **sharing)
            self.assertEqual(sync(selected['revision'])['shared_serials'], web()['shared_serials'])
            resource, = registry.tool('list_resources')['resources']
            self.assertEqual(resource['serial'], serial)
            self.assertTrue(resource['available'])
            first = registry.tool('request_allocation', request_id='initial-ci-case', capabilities=['serial'])['allocation']['id']
            until(lambda: state(first), lambda value: value == 'active', 'first allocation active', 6, .05)

            paused = web({'action': 'configure', **sharing, 'revision': selected['revision'], 'paused': True})
            self.assertTrue(sync(paused['revision'])['paused'])
            self.assertEqual(state(first), 'active')
            stale = call('configure_fleet_sharing', revision=selected['revision'], **sharing)['result']
            self.assertTrue(stale['isError'])
            self.assertIn('409', json.dumps(stale))
            refused = call('unenroll_fleet_station', revision=paused['revision'])['result']
            self.assertTrue(refused['isError'])
            self.assertIn('409', json.dumps(refused))
            self.assertEqual(state(first), 'active')
            queued = registry.tool('request_allocation', request_id='after-pause', capabilities=['serial'])['allocation']
            self.assertEqual(queued['state'], 'queued')
            release(first)
            self.assertEqual(state(queued['id']), 'queued')

            resumed = tool('configure_fleet_sharing', revision=paused['revision'], **sharing)
            self.assertFalse(sync(resumed['revision'])['paused'])
            until(lambda: state(queued['id']), lambda value: value == 'active', 'allocation resumed', 6, .05)
            release(queued['id'])
            self.assertIn('error', call('unenroll_fleet_station', token=grant, revision=resumed['revision']))
            left = tool('unenroll_fleet_station', revision=resumed['revision'])
            # GET adds the listener's certificate status to the registration snapshot.
            self.assertNotIn('certificate_status', left)
            self.assertEqual({**left, 'certificate_status': None}, web())
            self.assertFalse(left['enrolled'])
            retired, = registry.tool('list_nodes')['nodes']
            self.assertEqual(retired['id'], enrolled['node_id'])
            self.assertTrue(retired['revoked'])
            self.assertEqual(registry.tool('list_resources')['resources'], [])
            fixture.send.assert_not_called()
            fixture.probe.assert_not_called()

    @unittest.skipUnless(sys.platform == 'linux' and hasattr(os, 'pidfd_open'),
                         'the production registry fixture needs Linux pidfd support')
    def test_desktop_clipboard_matches_the_session_and_persists_only_the_write_receipt(self):
        from decklab_core.agent_grants import attach_agent_grants
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.desktop import DesktopBook, DesktopSessions
        from decklabctl import Client, ClientError
        from test_desktop import Screen
        from test_flash_discovery_integration import automatic_flashing

        @contextmanager
        def open_registry(base):
            with mock.patch.dict(os.environ, DECKLAB_REGISTRY_OWNER='go'), station_lock(base) as guard, \
                    station_registry(guard, gateway=Path(BINARY)) as registry:
                yield registry

        serial = 'CLIPBOARD-FIXTURE'
        initial, edited = 'clipboard fixture text', 'clipboard fixture replacement'
        screen = Screen()
        screen.capabilities = mock.Mock(return_value={
            'clipboard': {'read': True, 'write': True, 'encoding': 'utf-8', 'discrete_write': True},
        })
        screen.clipboard_read = mock.Mock(return_value={
            'ok': True, 'available': True, 'encoding': 'utf-8', 'text': initial,
            'private': 'provider-only fixture state',
        })
        screen.clipboard_write = mock.Mock(return_value={'ok': True})
        station = automatic_flashing([(serial, 'graphics')], open_registry=open_registry)
        with self.https_owner_gateway(station) as (fixture, _, rpc, _):
            attach_agent_grants(fixture.manager, fixture.grants)
            device = fixture.manager.resolve('graphics')
            device.present = True
            device.board.attach(device)
            fixture.manager.board_registry.attach_connection(serial, device.connection_id)
            self.assertTrue(fixture.manager.tasks.registry_owner.supports_desktop_clipboard)
            config = {'provider': 'helper', 'argv': [sys.executable], 'allow_agent': True,
                      'display': 'fixture monitor', 'display_kind': 'virtual'}
            fixture.manager.desktop = DesktopSessions(fixture.manager, DesktopBook({'boards': {serial: config}}),
                                                      provider_factory=lambda _: screen)
            target = {'device': device.key, 'control_id': 'a' * 32}

            def call(name, arguments, token=fixture.token):
                return rpc(token, 'tools/call', {'name': name, 'arguments': arguments})

            def result(name, arguments, token=fixture.token):
                reply = call(name, arguments, token)
                self.assertIn('structuredContent', reply['result'], reply)
                return reply['result']['structuredContent']

            opened = result('open_desktop', target)
            self.assertEqual(opened['session']['clipboard'], {'read': True, 'write': True, 'encoding': 'utf-8'})
            frame = call('capture_desktop', dict(target, sid=opened['session']['id']))
            observed = json.loads(frame['result']['content'][0]['text'])
            args = dict(target, sid=opened['session']['id'], frame_id=observed['frame']['id'],
                        connection_id=device.connection_id)
            grant, _ = fixture.grants.issue('device', serial)
            scoped = rpc(grant, 'tools/list', {})['result']['tools']
            for name in ('read_desktop_clipboard', 'write_desktop_clipboard'):
                self.assertNotIn(name, {tool['name'] for tool in scoped})
                self.assertIn('error', call(name, args, token=grant))
            route = '/api/desktop/clipboard'
            scoped_api_args = {'key': device.key, 'serial': serial, 'connection_id': device.connection_id,
                               'sid': args['sid'], 'frame_id': args['frame_id'], 'action': 'read'}
            self.assertEqual(api_request(fixture.url, route, grant, scoped_api_args)[0], 403)
            self.assertEqual(api_request(fixture.url, route, fixture.token, scoped_api_args,
                                         headers={'Content-Type': 'text/plain'})[0], 400)
            self.assertEqual(api_request(fixture.url, route, fixture.token, scoped_api_args,
                                         headers={'Sec-Fetch-Site': 'cross-site'})[0], 403)
            for wrong in ({'control_id': 'b' * 32}, {'connection_id': 'old-attachment'}, {'frame_id': 'unobserved'}):
                denied = call('read_desktop_clipboard', dict(args, **wrong))
                self.assertTrue(denied['result']['isError'], denied)
            with mock.patch.dict(fixture.manager.desktop.sessions[args['sid']], live_channel=object()):
                denied = call('read_desktop_clipboard', args)
                self.assertIn('HTTP 423', json.dumps(denied))
            screen.clipboard_read.assert_not_called()
            read = result('read_desktop_clipboard', args)
            self.assertEqual(read['text'], initial)
            self.assertTrue(read['available'])
            self.assertNotIn('private', read)
            screen.clipboard_read.assert_called_once()

            write = dict(args, request_id='clipboard-original-request', text=edited)
            original_request = Client.request

            def drop_reply(client, path, payload=None, **options):
                response = original_request(client, path, payload=payload, **options)
                if path == route and payload and payload.get('action') == 'write':
                    raise ClientError('fixture dropped clipboard acknowledgement')
                return response

            with mock.patch.object(Client, 'request', drop_reply):
                receipt = result('write_desktop_clipboard', write)['task']
            self.assertEqual(receipt['state'], 'completed')
            self.assertEqual(receipt['outcome'], 'acknowledged')
            self.assertEqual(receipt['result']['action'], 'clipboard')
            self.assertEqual(receipt['result']['application_result'], 'clipboard-only')
            self.assertEqual(receipt['result']['session_id'], args['sid'])
            self.assertNotIn(edited, json.dumps(receipt))
            self.assertEqual(result('write_desktop_clipboard', write)['task']['id'], receipt['id'])
            conflict = call('write_desktop_clipboard', dict(write, text='different clipboard fixture'))
            self.assertTrue(conflict['result']['isError'], conflict)
            screen.clipboard_write.assert_called_once_with(edited)
            self.assertEqual(screen.inputs, [])
            activity = result('get_activity', {'device': target['device']})
            audit = json.dumps(activity, ensure_ascii=False)
            self.assertIn('desktop-clipboard-read', audit)
            self.assertNotIn(initial, audit)
            self.assertNotIn(edited, audit)

            maintainer, _ = fixture.grants.issue('device', serial, role='maintainer')
            other_maintainer, _ = fixture.grants.issue('device', serial, role='maintainer')
            tools = {tool['name'] for tool in rpc(maintainer, 'tools/list', {})['result']['tools']}
            self.assertTrue({'read_desktop_clipboard', 'write_desktop_clipboard'} <= tools)
            own_args = {key: value for key, value in args.items() if key != 'control_id'}
            self.assertTrue(call('read_desktop_clipboard', own_args, maintainer)['result']['isError'])
            result('close_desktop', dict(target, sid=args['sid']))

            shared_target = {'device': device.key}
            shared = result('open_desktop', shared_target, maintainer)['session']
            self.assertEqual(shared['clipboard'], {'read': True, 'write': True, 'encoding': 'utf-8'})
            captured = call('capture_desktop', dict(shared_target, sid=shared['id']), maintainer)
            shared_frame = json.loads(captured['result']['content'][0]['text'])['frame']['id']
            own_args.update(sid=shared['id'], frame_id=shared_frame)
            self.assertTrue(call('read_desktop_clipboard', own_args, other_maintainer)['result']['isError'])
            self.assertTrue(call('read_desktop_clipboard', dict(own_args, frame_id='stale'), maintainer)['result']['isError'])
            self.assertEqual(result('read_desktop_clipboard', own_args, maintainer)['text'], initial)
            scoped_api_args.update(sid=shared['id'], frame_id=shared_frame)
            self.assertEqual(api_request(fixture.url, route, maintainer, scoped_api_args)[0], 200)
            self.assertEqual(api_request(fixture.url, route, other_maintainer, scoped_api_args)[0], 404)
            self.assertEqual(api_request(fixture.url, route, maintainer, scoped_api_args,
                                         headers={'Sec-Fetch-Site': 'cross-site'})[0], 403)

            shared_write = dict(own_args, request_id='clipboard-maintainer-request', text=edited)
            with mock.patch.object(Client, 'request', drop_reply):
                shared_receipt = result('write_desktop_clipboard', shared_write, maintainer)['task']
            self.assertEqual(shared_receipt['state'], 'completed')
            self.assertNotIn(edited, json.dumps(shared_receipt))
            self.assertEqual(result('write_desktop_clipboard', shared_write, maintainer)['task']['id'],
                             shared_receipt['id'])
            self.assertEqual(screen.clipboard_write.call_count, 2)
            result('close_desktop', dict(shared_target, sid=shared['id']), maintainer)

    def test_mcp_observes_the_existing_web_desktop_without_taking_control(self):
        from test_desktop import png, setup
        from test_flash_discovery_integration import automatic_flashing

        @contextmanager
        def station():
            with automatic_flashing([('GRAPHICS-SN', 'graphics'), ('OTHER-GRAPHICS-SN', 'graphics-other')]) as fixture:
                fixture.screen, _, _ = setup(fixture)
                fixture.device = fixture.manager.resolve('graphics')
                fixture.device.present = True
                fixture.device.board.attach(fixture.device)
                yield fixture

        with self.https_owner_gateway(station()) as (fixture, _, rpc, _):
            device = fixture.device
            target = {'key': device.key, 'serial': device.serial, 'connection_id': device.connection_id}
            arguments = {'device': device.key, 'connection_id': device.connection_id}

            def watch(token=fixture.token, **changes):
                return rpc(token, 'tools/call', {'name': 'watch_desktop', 'arguments': dict(arguments, **changes)})

            def web(route, query=None, payload=None):
                status, result = api_request(fixture.url, '/api/desktop/' + route, fixture.token,
                                             query=query, payload=payload)
                self.assertEqual(status, 200, result)
                return result

            def check(expected, pixels=None):
                preview = web('preview', query=target)
                self.assertEqual(preview.pop('png_base64', None), pixels)
                self.assertEqual(preview['state'], expected)
                for token in (fixture.token, maintainer):
                    result = watch(token)['result']
                    self.assertFalse(result.get('isError'), result)
                    content = result['content']
                    self.assertEqual(json.loads(content[0]['text']), preview)
                    self.assertEqual(content[1:], [{'type': 'image', 'data': pixels, 'mimeType': 'image/png'}] if pixels else [])

            grant, _ = fixture.grants.issue('device', serial=device.serial)
            scoped = rpc(grant, 'tools/list', {})['result']['tools']
            self.assertNotIn('watch_desktop', {tool['name'] for tool in scoped})
            self.assertIn('error', watch(grant))
            maintainer, _ = fixture.grants.issue('device', serial=device.serial, role='maintainer')
            allowed = rpc(maintainer, 'tools/list', {})['result']['tools']
            self.assertIn('watch_desktop', {tool['name'] for tool in allowed})
            self.assertTrue(watch(connection_id='replaced')['result']['isError'])
            self.assertTrue(watch(maintainer, connection_id='replaced')['result']['isError'])
            other = fixture.manager.resolve('graphics-other')
            self.assertTrue(watch(maintainer, device=other.key, connection_id=other.connection_id)['result']['isError'])
            check('waiting')
            self.assertFalse(fixture.manager.desktop.sessions)

            browser = {**target, 'client_id': 'browser-fixture'}
            sid = web('open', payload=browser)['session']['id']
            session = fixture.manager.desktop.sessions[sid]
            with session['lock']:
                check('busy')
            check('watching', base64.b64encode(png()).decode())
            self.assertEqual(session['client_id'], browser['client_id'])
            self.assertFalse(session['frames'])
            self.assertFalse(fixture.screen.inputs)
            self.assertIsNone(session['ownership'])
            web('close', payload={**browser, 'sid': sid})
            check('waiting')

    def test_mcp_quick_open_uses_web_setup_and_owns_the_session_lifecycle(self):
        from test_desktop_setup import SetupTests

        @contextmanager
        def station():
            with SetupTests().setup() as (fixture, device, _, screen):
                device.present = True
                device.board.attach(device)
                fixture.device, fixture.screen = device, screen
                yield fixture

        with self.https_owner_gateway(station()) as (fixture, _, rpc, _):
            device, desktop = fixture.device, fixture.manager.desktop
            secret = 'fixture-transient-rdp-credential'
            config = dict(provider='rdp', display='desktop', display_kind='virtual',
                          secret_url='rdp+ntlm-password://test:' + secret + '@board.example.test:3390')
            grant, _ = fixture.grants.issue('device', serial=device.serial)
            identity = {'device': device.key, 'connection_id': device.connection_id, 'control_id': 'a' * 32}
            actor = {key: identity[key] for key in ('device', 'control_id')}

            def tool(name, arguments, token=fixture.token):
                reply = rpc(token, 'tools/call', {'name': name, 'arguments': arguments})
                self.assertNotIn(secret, json.dumps(reply))
                return reply

            def success(name, arguments):
                result = tool(name, arguments)['result']
                self.assertFalse(result.get('isError'), result)
                return result.get('structuredContent', result['content'])

            def denied(name, arguments):
                reply = tool(name, arguments)
                self.assertTrue(reply.get('error') or reply['result'].get('isError'), reply)

            with mock.patch.object(desktop.setup, 'quick_config', return_value=(config, 'initial')) as quick:
                for name in ('quick_open_desktop', 'get_desktop_login_stage'):
                    self.assertIn('error', tool(name, identity, token=grant))
                denied('quick_open_desktop', {**identity, 'connection_id': 'replaced'})
                self.assertEqual(quick.call_count, 0)
                opened = success('quick_open_desktop', identity)
                self.assertEqual(opened['session']['login_stage'], 'initial')
                owner_session = {**actor, 'sid': opened['session']['id']}
                other_viewer = {**owner_session, 'control_id': 'b' * 32}
                self.assertEqual(success('list_desktop_sessions', actor)['owned_session'], opened['session'])
                self.assertIsNone(success('list_desktop_sessions', {**actor, 'control_id': 'b' * 32})['owned_session'])
                self.assertNotIn(device.serial, desktop.book.boards)

                public = desktop.public
                with mock.patch.object(desktop, 'public', side_effect=lambda session, **options: {
                        key: value for key, value in public(session, **options).items() if key != 'connection_id'}):
                    recovered = success('list_desktop_sessions', actor)
                    self.assertIsNone(recovered['owned_session'])
                    self.assertEqual(recovered['unverified_session']['id'], owner_session['sid'])
                    stranger = success('list_desktop_sessions', {**actor, 'control_id': 'b' * 32})
                    self.assertNotIn('unverified_session', stranger)

                stage = {**identity, 'sid': owner_session['sid']}
                denied('get_desktop_login_stage', {**stage, 'control_id': 'b' * 32})
                denied('close_desktop', other_viewer)
                quick.return_value = None, 'login'
                self.assertEqual(success('get_desktop_login_stage', stage)['login_stage'], 'login')
                quick.assert_called_with(device, None, stage_only=True)
                frame = json.loads(success('capture_desktop', owner_session)[0]['text'])['frame']['id']
                click = dict(frame_id=frame, action='click', x=1, y=2, screenshot=False)
                failed = success('desktop_input', {**other_viewer, **click, 'request_id': 'wrong-controller'})
                self.assertEqual(json.loads(failed[0]['text'])['task']['outcome'], 'not-issued')
                result = success('desktop_input', {**owner_session, **click, 'request_id': 'setup-input'})
                self.assertEqual(json.loads(result[0]['text'])['task']['outcome'], 'acknowledged')
                self.assertEqual(fixture.screen.inputs, [{'action': 'click', 'x': 1, 'y': 2, 'button': 'left'}])
                original_connection = device.connection_id
                device.connection_id = 'replacement-connection'
                try:
                    self.assertIsNone(success('list_desktop_sessions', actor)['owned_session'])
                    denied('quick_open_desktop', identity)
                    quick.return_value = config, 'initial'
                    denied('quick_open_desktop', {**identity, 'connection_id': device.connection_id})
                finally:
                    device.connection_id = original_connection
                self.assertTrue(success('close_desktop', owner_session)['ok'])
                self.assertIsNone(success('list_desktop_sessions', actor)['owned_session'])

                quick.return_value = None, 'no-user'
                self.assertTrue(success('quick_open_desktop', identity)['manual'])
                denied('quick_open_desktop', {**identity, 'system_login': True})
                quick.assert_called_with(device, None, actor='web', system_login=True)

    def test_mcp_can_disconnect_the_exact_web_desktop_after_confirmation(self):
        from decklabctl import Client, ClientError
        from test_desktop import setup
        from test_flash_discovery_integration import automatic_flashing

        @contextmanager
        def station():
            with automatic_flashing([('GRAPHICS-SN', 'graphics')]) as fixture:
                setup(fixture)
                fixture.device = fixture.manager.resolve('graphics')
                fixture.device.present = True
                fixture.device.board.attach(fixture.device)
                yield fixture

        with self.https_owner_gateway(station()) as (fixture, _, rpc, _):
            device = fixture.device
            desktop = fixture.manager.desktop
            browser = {'key': device.key, 'serial': device.serial, 'client_id': 'browser-fixture'}
            status, opened = api_request(fixture.url, '/api/desktop/open', fixture.token, payload=browser)
            self.assertEqual(status, 200, opened)
            sid = opened['session']['id']
            args = {'device': device.key, 'connection_id': device.connection_id, 'sid': sid,
                    'control_id': 'c' * 32, 'confirmed': True}
            grant, _ = fixture.grants.issue('device', serial=device.serial)
            name = 'disconnect_previous_desktop'

            def call(token=fixture.token, **changes):
                return rpc(token, 'tools/call', {'name': name, 'arguments': dict(args, **changes)})

            tools = rpc(grant, 'tools/list', {})['result']['tools']
            self.assertNotIn(name, {entry['name'] for entry in tools})
            self.assertIn('error', call(grant))
            for extra in ({'confirmed': False}, {'connection_id': 'replacement'}, {'sid': 'desktop-different'}):
                self.assertTrue(call(**extra)['result']['isError'])
                self.assertIn(sid, desktop.sessions)

            original_request = Client.request

            def drop_reply(client, path, payload=None, **kwargs):
                reply = original_request(client, path, payload=payload, **kwargs)
                if path == '/api/desktop/close' and payload and payload.get('takeover'):
                    raise ClientError('fixture dropped desktop acknowledgement')
                return reply

            with mock.patch.object(Client, 'request', drop_reply):
                unknown = call()['result']
            self.assertTrue(unknown['isError'], unknown)
            self.assertIn('desktop-close-unconfirmed', unknown['content'][0]['text'])
            self.assertIn(sid, unknown['content'][0]['text'])
            self.assertNotIn(sid, desktop.sessions)

            status, opened = api_request(fixture.url, '/api/desktop/open', fixture.token, payload=browser)
            self.assertEqual(status, 200, opened)
            current_sid = opened['session']['id']
            self.assertTrue(call()['result']['isError'])
            self.assertIn(current_sid, desktop.sessions)
            receipt = call(sid=current_sid)['result']['structuredContent']
            self.assertEqual(receipt, {'ok': True, 'sid': current_sid, 'connection_id': device.connection_id})
            self.assertEqual(desktop.sessions, {})
            activity = rpc(fixture.token, 'tools/call', {'name': 'get_activity', 'arguments': {'device': device.key}})
            events = activity['result']['structuredContent']['events']
            self.assertEqual({event['detail'] for event in events if event['action'] == 'desktop-disconnect-previous'},
                             {sid, current_sid})

    def test_confirm_task_recovery_owner_uses_original_receipt_after_lost_response(self):
        from decklab_core.board_maintenance import maintenance_for
        from test_flash_discovery_integration import automatic_flashing

        serial = 'RECOVERY-FIXTURE'
        with self.https_owner_gateway(automatic_flashing([(serial, 'recovery')])) as (fixture, _, rpc, _):
            device = fixture.manager.resolve('recovery')
            tasks = fixture.manager.tasks.store
            task_id = tasks.create('hardware-reset', 'fixture-platform', '',
                                   [{'serial': serial, 'connection_id': device.connection_id}])
            tasks.retain_cleanup_failure(task_id, serial)
            tasks.update(task_id, state='failed', outcome='unknown', error='helper not reaped')
            initial = tasks.get(task_id)
            self.assertTrue(maintenance_for(fixture.manager).holds(serial))
            args = {'task_id': task_id, 'expected_updated': initial['updated'], 'process_stopped_confirmed': True,
                    'reason': 'operator checked the original fixture process'}
            grant, _ = fixture.grants.issue('device', serial=serial)
            visible = rpc(grant, 'tools/list', {})['result']['tools']
            self.assertNotIn('confirm_task_recovery', {tool['name'] for tool in visible})

            def recover(token=fixture.token, **changes):
                return rpc(token, 'tools/call', {'name': 'confirm_task_recovery', 'arguments': {**args, **changes}})

            posts = []
            original_post = mcp.Client.post

            def lose_recovery_reply(client, route, **payload):
                response = original_post(client, route, **payload)
                if route == '/api/task-recovery':
                    posts.append(payload)
                    raise mcp.ClientError('fixture response lost')
                return response

            with mock.patch.object(mcp.Client, 'post', lose_recovery_reply):
                self.assertIn('error', recover(grant))
                self.assertTrue(recover(process_stopped_confirmed=False)['result']['isError'])
                changed = recover(expected_updated=initial['updated'] - 1)
                self.assertTrue(changed['result']['isError'])
                self.assertFalse(posts)
                receipt = recover()['result']['structuredContent']['task']
                self.assertEqual(receipt, tasks.get(task_id))
                self.assertEqual((receipt['state'], receipt['outcome']), ('failed', 'unknown'))
                proof = receipt['result']['recovery_confirmation']
                self.assertEqual((proof['reason'], proof['previous_updated']), (args['reason'], initial['updated']))
                self.assertTrue(proof['confirmed_stopped'])
                self.assertIs(receipt['result']['cleanup_confirmed'], False)
                self.assertEqual(maintenance_for(fixture.manager).holds(serial), [])
                self.assertEqual(recover()['result']['structuredContent']['task'], receipt)
                self.assertTrue(recover(reason='different confirmation')['result']['isError'])
                self.assertEqual(len(posts), 1)

    def test_mcp_skips_readback_of_original_web_flash_and_recovers_lost_reply(self):
        from test_flash_discovery_integration import FlashDiscoveryHTTPIntegrationTests, automatic_flashing, usb_candidate

        web = FlashDiscoveryHTTPIntegrationTests()
        serial = 'VERIFY-FIXTURE-42'
        with self.https_owner_gateway(automatic_flashing([(serial, 'verify-board')])) as (fixture, _, rpc, _):
            verifying = threading.Event()
            fixture.executor.candidates = [usb_candidate(serial=serial, strong=True)]
            fixture.executor.supports_skip_verification = True

            def execute(binding, plan, on_event, check, skip_verification, **identity):
                fixture.executor.started.set()
                while not fixture.executor.release.wait(.02):
                    check()
                on_event({'event': 'progress', 'phase': 'verifying-system', 'done': 1, 'total': 32})
                verifying.set()
                deadline = time.monotonic() + 4
                while not skip_verification():
                    check()
                    if time.monotonic() >= deadline:
                        raise AssertionError('skip was not observed by the original executor')
                    time.sleep(.01)
                return {'ok': True, 'write_result': 'completed', 'verify_result': 'skipped', 'boot_result': 'not-requested'}

            fixture.executor.execute = mock.Mock(side_effect=execute)
            target = web.probe(fixture, web.discover(fixture)[0])['target']
            scope = web.scope(target)
            plan = web.plan(fixture, target, web.image(fixture, target))
            status, response = web.request(fixture, '/api/task-start', {
                **scope, 'kind': 'flash', 'plan_id': plan['id'], 'binding_revision': 1, 'request_id': 'fixture-original-flash',
            })
            self.assertEqual(status, 202, response)
            task_id = response['task']['id']
            self.assertTrue(fixture.executor.started.wait(2))
            grant, _ = fixture.grants.issue('all')
            args = {'target': scope, 'task_id': task_id, 'confirm_skip': True}

            def skip(token=fixture.token, **changes):
                return rpc(token, 'tools/call', {'name': 'skip_flash_verification', 'arguments': {**args, **changes}})

            self.assertIn('error', skip(grant))
            maintainer, _ = fixture.grants.issue('device', target['serial'], role='maintainer')
            tools = rpc(maintainer, 'tools/list', {})['result']['tools']
            self.assertIn('skip_flash_verification', {tool['name'] for tool in tools})
            self.assertTrue(skip(maintainer)['result']['isError'])
            self.assertTrue(skip(confirm_skip=False)['result']['isError'])
            self.assertTrue(skip()['result']['isError'], 'writing cannot skip readback')
            fixture.executor.release.set()
            self.assertTrue(verifying.wait(2))
            wrong = {**scope, 'target_generation': 'fixture-replaced-attachment'}
            self.assertTrue(skip(target=wrong)['result']['isError'])

            request, submitted = mcp.Client.request, []

            def lose_response(client, route, *positional, **kwargs):
                result = request(client, route, *positional, **kwargs)
                if route == '/api/flash-selection':
                    submitted.append(kwargs['payload'])
                    raise mcp.ClientError('fixture gateway timeout', status=408)
                return result

            with mock.patch.object(mcp.Client, 'request', lose_response):
                observed = skip()
                result = observed['result']
                self.assertIn('structuredContent', result, observed)
                self.assertEqual(result['structuredContent']['task']['id'], task_id)
                self.assertTrue(result['structuredContent']['task']['flash']['verify_skip_requested'])
                self.assertEqual(submitted, [{**scope, 'id': task_id, 'action': 'skip-verification', 'actor': 'web'}])

            final = web.terminal(fixture, task_id)
            self.assertEqual((final['state'], final['result']['verify_result']), ('completed', 'skipped'))
            self.assertFalse(final['cancel_requested'])
            fixture.executor.execute.assert_called_once()

    def test_confirm_flash_recovery_recovers_original_usb_receipt_after_lost_reply(self):
        from decklab_core.board_maintenance import maintenance_for
        from decklab_core.flash_runner import FlashRunnerError
        from test_flash_discovery_integration import FlashDiscoveryHTTPIntegrationTests, automatic_flashing

        web = FlashDiscoveryHTTPIntegrationTests()
        with self.https_owner_gateway(automatic_flashing()) as (fixture, _, rpc, _):
            target = web.probe(fixture, web.discover(fixture)[0])['target']
            scope = web.scope(target)
            image = web.image(fixture, target)
            plan = web.plan(fixture, target, image)
            fixture.executor.failure = FlashRunnerError('simulated cleanup unknown', cleanup_confirmed=False)
            status, response = web.request(fixture, '/api/task-start', {**scope, 'kind': 'flash',
                'plan_id': plan['id'], 'binding_revision': 1, 'request_id': 'fixture-mcp-flash-recovery'})
            self.assertEqual(status, 202, response)
            task = web.terminal(fixture, response['task']['id'])
            self.assertTrue(task['flash']['recovery_required'])
            fixture.executor.candidates = []
            maintenance = maintenance_for(fixture.manager)
            self.assertTrue(maintenance.target_holds(target['target_id']))
            args = {'target': scope, 'task_id': task['id'], 'attempt_id': task['flash']['attempt_id'],
                    'confirm_stopped': True, 'reason': 'operator checked the original fixture process'}
            grant, _ = fixture.grants.issue('all')

            def recover(token=fixture.token, **changes):
                return rpc(token, 'tools/call', {'name': 'confirm_flash_recovery', 'arguments': {**args, **changes}})

            posts = []
            request = mcp.Client.request

            def lose_reply(client, route, *positional, **kwargs):
                result = request(client, route, *positional, **kwargs)
                if route == '/api/flash-recovery':
                    posts.append(kwargs['payload'])
                    raise mcp.ClientError('fixture reply lost')
                return result

            with mock.patch.object(mcp.Client, 'request', lose_reply):
                self.assertIn('error', recover(grant))
                for changes in ({'confirm_stopped': False}, {'attempt_id': 'wrong-attempt'},
                                {'target': {**scope, 'target_generation': 'wrong-generation'}}):
                    self.assertTrue(recover(**changes)['result']['isError'], changes)
                self.assertFalse(posts)
                reply = recover()
                record = reply['result']['structuredContent']['task']
                self.assertEqual((record['state'], record['outcome'], record['flash']['write_result']),
                                 (task['state'], task['outcome'], task['flash']['write_result']))
                self.assertFalse(record['flash']['recovery_required'])
                self.assertEqual(record['flash']['recovery_confirmation']['attempt_id'], args['attempt_id'])
                self.assertEqual(recover()['result']['structuredContent']['task'], record)
                self.assertTrue(recover(reason='different confirmation')['result']['isError'])
                self.assertEqual(len(posts), 1)
            self.assertEqual(maintenance.target_holds(target['target_id']), [])

    def test_confirm_task_recovery_releases_a_hold_managed_by_the_go_registry(self):
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.storage import Store
        from decklab_core.tasks import TaskStore
        from test_flash_discovery_integration import automatic_flashing

        serial, actor = 'RECOVERY-FIXTURE', 'fixture-platform'
        initial = {}

        @contextmanager
        def open_registry(base):
            store = Store(base / 'registry.sqlite3')
            try:
                tasks = TaskStore(store)
                task_id = tasks.create('serial-command', actor, '', [{'serial': serial, 'connection_id': 'c' * 24}])
                tasks.retain_cleanup_failure(task_id, serial)
                tasks.update(task_id, state='failed', outcome='unknown', error='helper not reaped')
                initial.update(tasks.get(task_id))
            finally:
                store.close()
            with mock.patch.dict(os.environ, DECKLAB_REGISTRY_OWNER='go'), station_lock(base) as guard, \
                    station_registry(guard, gateway=Path(BINARY)) as registry:
                yield registry

        station = automatic_flashing([(serial, 'recovery')], open_registry=open_registry)
        with self.https_owner_gateway(station) as (fixture, _, rpc, _):
            owner = fixture.manager.tasks.registry_owner
            self.assertFalse(owner.actor_stopped(actor))
            reply = rpc(fixture.token, 'tools/call', {'name': 'confirm_task_recovery', 'arguments': {
                'task_id': initial['id'], 'expected_updated': initial['updated'], 'process_stopped_confirmed': True,
                'reason': 'operator checked the original fixture process',
            }})
            self.assertIn('structuredContent', reply['result'], reply)
            record = reply['result']['structuredContent']['task']
            self.assertEqual((record['state'], record['outcome']), ('failed', 'unknown'))
            self.assertIs(record['result']['cleanup_confirmed'], False)
            self.assertTrue(record['result']['recovery_confirmation']['confirmed_stopped'])
            self.assertTrue(owner.actor_stopped(actor))

    def test_desktop_configuration_shares_web_discovery_revision_and_active_session_checks(self):
        from test_desktop_setup import SetupTests

        @contextmanager
        def station():
            with SetupTests().setup() as (fixture, device, _, _):
                device.present = True
                device.board.attach(device)
                fixture.device = device
                yield fixture

        with self.https_owner_gateway(station()) as (fixture, _, rpc, _):
            device = fixture.device
            grant, _ = fixture.grants.issue('device', serial=device.serial)
            web_target = {'key': device.key, 'serial': device.serial}
            query = '?key=' + device.key + '&serial=' + device.serial
            credentials = 'fixture-desktop-password'

            def web(route, payload=None):
                status, result = api_request(fixture.url, route, fixture.token, payload=payload)
                self.assertEqual(status, 200, result)
                return result

            def tool(name, token=fixture.token, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': arguments})

            def success(name, **arguments):
                reply = tool(name, **arguments)
                self.assertNotIn(credentials, json.dumps(reply))
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            def rejected(reply, status):
                self.assertTrue(reply.get('error') or reply['result'].get('isError'), reply)
                self.assertIn(str(status), json.dumps(reply))
                self.assertNotIn(credentials, json.dumps(reply))

            endpoint = {'provider': 'vnc', 'host': 'board.example.test', 'port': 5905}
            target = {'device': device.key}
            with mock.patch('decklab_core.desktop_setup.probe', return_value=endpoint) as probe:
                self.assertIn('error', tool('discover_desktop_endpoint', token=grant, **target, **endpoint))
                probe.assert_not_called()
                found, = success('discover_desktop_endpoint', **target, **endpoint)['candidates']
                probe.assert_called_once_with(endpoint['host'], endpoint['port'], endpoint['provider'])

            setup = web('/api/desktop/sessions' + query)['setup']
            options = {**target, **endpoint, 'transport': 'network', 'allow_agent': True,
                       'revision': setup['revision'], 'password': credentials, 'candidate_id': found['id']}
            self.assertIn('error', tool('configure_desktop', token=grant, **options))
            self.assertEqual(web('/api/desktop/sessions' + query)['setup'], setup)
            saved = success('configure_desktop', **options)['setup']
            self.assertEqual(web('/api/desktop/sessions' + query)['setup'], saved)
            self.assertTrue(saved['connection']['password_saved'])
            self.assertEqual(saved['connection']['host'], endpoint['host'])
            rejected(tool('configure_desktop', **options), 409)
            sid = web('/api/desktop/open', web_target)['session']['id']
            usb = {**target, 'provider': 'rdp', 'transport': 'usb',
                   'allow_agent': False, 'revision': saved['revision']}
            rejected(tool('configure_desktop', **usb), 423)
            web('/api/desktop/close', {**web_target, 'sid': sid})
            switched = success('configure_desktop', **usb)['setup']
            self.assertEqual(web('/api/desktop/sessions' + query)['setup'], switched)
            self.assertEqual(switched['connection']['transport'], 'usb')
            self.assertFalse(switched['connection'].get('password_saved'))

    @staticmethod
    def native_flash_station(known=None):
        from decklab_core.collector_runtime import station_lock, station_registry
        from test_flash_discovery_integration import automatic_flashing

        @contextmanager
        def open_registry(base):
            with mock.patch.dict(os.environ, DECKLAB_REGISTRY_OWNER='go'), station_lock(base) as guard, \
                    station_registry(guard, gateway=Path(BINARY)) as registry:
                yield registry

        return automatic_flashing(known, open_registry=open_registry)

    def test_image_preparation_recovery_reads_the_original_web_receipt(self):
        from decklab_core.flash_runner import FlashRunnerError
        from test_flash_integration import FlashHTTPIntegrationTests

        web = FlashHTTPIntegrationTests()
        tool = 'confirm_image_preparation_recovery'
        route = '/api/image-prepare'
        with self.https_owner_gateway(self.native_flash_station()) as (fixture, _, rpc, _):
            fixture.executor.supports_image_preparation = True
            fixture.executor.prepare_image = mock.Mock(side_effect=FlashRunnerError(
                'original test process cleanup unconfirmed', cleanup_confirmed=False))
            image = web.image(fixture, serial='')
            with mock.patch('decklab_core.flash_discovery.executor_command', return_value=('test-executor',)):
                status, started = web.request(fixture, route, {'id': image['id'], 'request_id': 'mcp-image-recovery'})
                self.assertEqual(status, 202, started)
                original = web.terminal(fixture, started['task']['id'])
            self.assertTrue(original['flash']['recovery_required'])
            self.assertEqual(fixture.manager.artifacts.get(image['id'])['state'], 'claimed')
            args = {'task_id': original['id'], 'attempt_id': original['flash']['attempt_id'],
                    'confirm_stopped': True, 'reason': 'operator checked that the original process stopped'}
            grant, _ = fixture.grants.issue('all')

            def recover(token=fixture.token, **changes):
                return rpc(token, 'tools/call', {'name': tool, 'arguments': dict(args, **changes)})

            posts = []
            request = mcp.Client.request

            def lose_reply(client, path, payload=None, **options):
                result = request(client, path, payload=payload, **options)
                if path == route and payload and payload.get('action') == 'recover':
                    posts.append(payload)
                    raise mcp.ClientError('fixture lost the reply after confirming recovery')
                return result

            with mock.patch.object(mcp.Client, 'request', lose_reply):
                self.assertNotIn(tool, {item['name'] for item in rpc(grant, 'tools/list', {})['result']['tools']})
                self.assertIn('error', recover(grant))
                self.assertTrue(recover(attempt_id='wrong-attempt')['result']['isError'])
                self.assertTrue(recover(confirm_stopped=False)['result']['isError'])
                self.assertEqual(posts, [])
                reply = recover()
                self.assertIn('structuredContent', reply['result'], reply)
                final = reply['result']['structuredContent']['task']
                self.assertEqual(final, web.terminal(fixture, original['id']))
                self.assertEqual((final['state'], final['outcome']), (original['state'], original['outcome']))
                self.assertFalse(final['flash']['recovery_required'])
                self.assertEqual(final['flash']['recovery_confirmation']['reason'], args['reason'])
                self.assertEqual(recover()['result']['structuredContent']['task'], final)
                self.assertTrue(recover(reason='unrelated confirmation')['result']['isError'])
                self.assertEqual(posts, [dict(args, action='recover')])
            self.assertEqual(fixture.manager.artifacts.get(image['id'])['state'], 'ready')
            fixture.executor.prepare_image.assert_called_once()

    def test_controller_image_download_recovers_exact_web_receipt_and_shares_cache(self):
        from http.server import ThreadingHTTPServer
        from decklabctl import Client, ClientError
        from test_image_download import DATA, ImageHandler

        route = '/api/image-download'
        submitted = []
        upstream = []
        original_request = Client.request

        class ImageSource(ImageHandler):
            def do_GET(self):
                upstream.append(self.path)
                super().do_GET()

        def lose_submission(client, path, payload=None, **kwargs):
            result = original_request(client, path, payload=payload, **kwargs)
            if path == route and not payload.get('lookup_only'):
                submitted.append(payload['request_id'])
                raise ClientError('fixture lost download receipt after acceptance')
            return result

        with self.https_owner_gateway(self.native_flash_station()) as (fixture, _, rpc, _), \
                ThreadingHTTPServer(('127.0.0.1', 0), ImageSource) as origin, ExitStack() as cleanup:
            worker = threading.Thread(target=origin.serve_forever, daemon=True)
            worker.start()
            cleanup.callback(worker.join, 3)
            cleanup.callback(origin.shutdown)
            address = (socket.AF_INET, socket.SOCK_STREAM, socket.IPPROTO_TCP, origin.server_address)
            cleanup.enter_context(mock.patch('decklab_core.image_download._addresses', return_value=[address]))
            grant, _ = fixture.grants.issue('all')
            intent = {'url': 'http://images.example.test/opensbi.itb?fixture=signed', 'name': 'opensbi.itb',
                      'request_id': 'owner-controller-download', 'sha256': hashlib.sha256(DATA).hexdigest()}

            def tool(tool_name, token=fixture.token, **arguments):
                return rpc(token, 'tools/call', {'name': tool_name, 'arguments': arguments})

            def success(tool_name, **arguments):
                reply = tool(tool_name, **arguments)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            self.assertIn('error', tool('download_controller_image', token=grant, **intent))
            status, _ = api_request(fixture.url, route, fixture.token, payload={**intent, 'lookup_only': True})
            self.assertEqual(status, 404)
            missing = tool('download_controller_image', lookup_only=True, **intent)
            self.assertTrue(missing['result']['isError'])
            self.assertIn('404', json.dumps(missing))
            self.assertEqual(upstream, [])
            with mock.patch.object(Client, 'request', lose_submission):
                initial = success('download_controller_image', **intent)
            task_id = initial['task']['id']
            code, stored = api_request(fixture.url, route, fixture.token, payload={**intent, 'lookup_only': True})
            self.assertEqual((code, stored['task']['id']), (200, task_id))
            with mock.patch.object(Client, 'request', lose_submission):
                looked_up = success('download_controller_image', lookup_only=True, **intent)
            self.assertEqual((looked_up['request_id'], looked_up['task']['id']), (intent['request_id'], task_id))
            for changes in ({'name': 'another.itb'}, {'sha256': 'a' * 64}, {'url': intent['url'] + 'a'}):
                code, _ = api_request(fixture.url, route, fixture.token, payload={**intent, **changes, 'lookup_only': True})
                self.assertEqual(code, 409)
                mismatch = tool('download_controller_image', lookup_only=True, **{**intent, **changes})
                self.assertTrue(mismatch['result']['isError'])
                self.assertIn('409', json.dumps(mismatch))
            code, _ = api_request(fixture.url, route, grant, payload={**intent, 'lookup_only': True})
            self.assertEqual(code, 403)
            for _ in range(100):
                status, observed = api_request(fixture.url, '/api/task', fixture.token, query={'id': task_id})
                self.assertEqual(status, 200, observed)
                task = observed['task']
                if task['state'] not in ('running', 'queued'):
                    break
                time.sleep(.025)
            self.assertEqual(task['state'], 'completed', task)
            artifact = task['result']['artifact']
            self.assertEqual(artifact['sha256'], intent['sha256'])
            self.assertNotIn('fixture=signed', json.dumps(task))

            alias = dict(intent, request_id='owner-cached-download')
            with mock.patch.object(Client, 'request', lose_submission):
                reused = success('download_controller_image', **alias)
            self.assertEqual((reused['task']['id'], reused['request_id']), (task_id, alias['request_id']))
            found = success('get_task', request_id=alias['request_id'])['task']
            self.assertEqual((found['id'], found['request_id']), (task_id, alias['request_id']))
            self.assertEqual(submitted, [intent['request_id'], alias['request_id']])
            self.assertEqual(upstream, ['/opensbi.itb?fixture=signed'])
            code, web_history = api_request(fixture.url, '/api/image-library', fixture.token, query={'history': '1'})
            self.assertEqual(code, 200)
            self.assertEqual(success('list_downloaded_images', history=True), web_history)
            self.assertIn(artifact['id'], {item['id'] for item in success('list_downloaded_images')['artifacts']})

    def test_board_maintainer_image_workspace_uses_owned_artifacts_and_durable_tasks(self):
        from decklab_core.flash_runner import LocalFlashExecutor
        from decklab_core.image_workspaces import ImageWorkspaces
        from test_image_workspaces import WorkspaceTests

        serial = 'WORKSPACE-BOARD'
        route = '/api/image-workspace'
        station = self.native_flash_station([(serial, 'workspace-board'), ('OTHER-BOARD', 'other-board')])
        with self.https_owner_gateway(station) as (fixture, _, rpc, base):
            runner = LocalFlashExecutor(Path(fixture.manager.artifacts.root).parent / 'flashing')
            runner.supports_image_preparation = False
            fixture.manager.flash_executor = runner
            workspace = ImageWorkspaces(fixture.manager)
            token, grant = fixture.grants.issue('device', serial, role='maintainer')
            another, _ = fixture.grants.issue('device', serial, role='maintainer')
            cross_board, _ = fixture.grants.issue('device', 'OTHER-BOARD', role='maintainer')
            observer, _ = fixture.grants.issue('device', serial, role='observer')
            directory = WorkspaceTests().directory(base)
            image = workspace.register(str(directory), actor=grant['actor'], serial=serial)['artifact']
            private = workspace.register(str(directory))['artifact']

            def web(payload, credential=token):
                return api_request(fixture.url, route, credential, payload=payload)

            def tool(tool_name, **arguments):
                reply = rpc(token, 'tools/call', {'name': tool_name, 'arguments': arguments})
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            def finished(task_id):
                for _ in range(120):
                    task = tool('get_task', task_id=task_id)['task']
                    if task['state'] not in ('queued', 'running'):
                        self.assertEqual(task['state'], 'completed', task)
                        return task
                    time.sleep(.025)
                self.fail('board image workspace task did not finish')

            listing = {'action': 'list', 'id': image['id']}
            self.assertEqual(web(listing, another)[0], 404)
            self.assertEqual(web(listing, cross_board)[0], 404)
            self.assertEqual(web(listing, observer)[0], 403)
            self.assertEqual(web({**listing, 'id': private['id']})[0], 404)
            self.assertEqual(web({'action': 'directories', 'directory': base})[0], 403)
            tools = {item['name'] for item in rpc(token, 'tools/list', {})['result']['tools']}
            self.assertTrue({'list_image_workspace', 'read_image_workspace_text', 'stage_image_workspace_file',
                             'edit_image_workspace', 'prepare_cached_image', 'select_image_partition_table'} <= tools)
            self.assertFalse({'list_controller_image_sources', 'import_controller_image'} & tools)
            code, listed = web(listing)
            self.assertEqual(code, 200, listed)
            self.assertEqual(listed, tool('list_image_workspace', artifact_id=image['id']))
            self.assertFalse(listed['directory'])

            original = directory.joinpath('fastboot.yaml').read_text()
            edit = {'action': 'save', 'id': image['id'], 'revision': listed['revision'], 'path': 'fastboot.yaml',
                    'text': original + '\n# maintainer edit\n', 'request_id': 'maintainer-workspace-edit'}
            self.assertEqual(web(dict(edit, revision='stale'))[0], 409)
            code, response = web(edit)
            self.assertEqual(code, 202, response)
            task_id = response['task']['id']
            self.assertEqual(web(dict(edit, lookup_only=True))[1]['task']['id'], task_id)
            self.assertEqual(web(dict(edit, lookup_only=True, text='other edit'))[0], 409)
            revised = finished(task_id)['result']['artifact']
            self.assertEqual((revised['actor'], revised['serial']), (grant['actor'], serial))
            revised_list = tool('list_image_workspace', artifact_id=revised['id'])
            self.assertEqual(tool('read_image_workspace_text', artifact_id=revised['id'],
                                  revision=revised_list['revision'], path='fastboot.yaml')['text'], edit['text'])
            self.assertEqual(directory.joinpath('fastboot.yaml').read_text(), original)
            self.assertEqual(web(dict(listing, id=revised['id']), another)[0], 404)

            upload = tool('stage_image_workspace_file', name='rootfs.ext4', size=3)['artifact']
            tool('append_artifact', artifact_id=upload['id'], offset=0, data_b64='bmV3')
            tool('seal_artifact', artifact_id=upload['id'])
            replaced_task = tool('edit_image_workspace', artifact_id=revised['id'], revision=revised_list['revision'],
                                 action='replace', path='rootfs.ext4', replacement_id=upload['id'],
                                 request_id='maintainer-workspace-replace')['task']
            replaced = finished(replaced_task['id'])['result']['artifact']
            replaced_root = workspace.locate(replaced['id'], grant['actor'], serial)[2]
            self.assertEqual(replaced_root.joinpath('rootfs.ext4').read_bytes(), b'new')
            self.assertEqual(directory.joinpath('rootfs.ext4').read_bytes(), b'fixture root filesystem')

    def test_controller_image_import_shares_web_tasks_and_recovers_a_lost_reply(self):
        from zipfile import ZipFile
        from decklab_core.flash_runner import LocalFlashExecutor
        from test_image_workspaces import WorkspaceTests

        route = '/api/image-workspace'
        with self.https_owner_gateway(self.native_flash_station()) as (fixture, _, rpc, base):
            runner = LocalFlashExecutor(Path(fixture.manager.artifacts.root).parent / 'flashing')
            runner.supports_image_preparation = False
            fixture.manager.flash_executor = runner
            directory = WorkspaceTests().directory(base)
            archive = Path(base) / 'system.zip'
            with ZipFile(archive, 'w') as package:
                for file in directory.iterdir():
                    package.write(file, file.name)
            grant, _ = fixture.grants.issue('all')

            def tool(tool_name, token=fixture.token, **arguments):
                return rpc(token, 'tools/call', {'name': tool_name, 'arguments': arguments})

            def success(tool_name, **arguments):
                result = tool(tool_name, **arguments)['result']
                self.assertFalse(result.get('isError'), result)
                return result['structuredContent']

            def finished(task_id, state='completed'):
                for _ in range(100):
                    code, reply = api_request(fixture.url, '/api/task', fixture.token, query={'id': task_id})
                    self.assertEqual(code, 200, reply)
                    task = reply['task']
                    if task['state'] not in ('queued', 'running'):
                        self.assertEqual(task['state'], state, task)
                        return task
                    time.sleep(.025)
                self.fail('controller import did not complete')

            web_listing = api_request(fixture.url, route, fixture.token,
                                      payload={'action': 'directories', 'directory': base})[1]
            self.assertEqual(success('list_controller_image_sources', directory=base), web_listing)
            for name in ('list_controller_image_sources', 'import_controller_image', 'list_image_workspace'):
                self.assertIn('error', tool(name, token=grant))

            args = {'path': str(directory), 'request_id': 'mcp-controller-directory'}
            requests = []
            original = mcp.Client.request

            def lose_import_reply(client, path, **kwargs):
                reply = original(client, path, **kwargs)
                if path == route:
                    action = kwargs['payload']['action']
                    requests.append(action)
                    if action in ('import', 'import-archive'):
                        raise mcp.ClientError('connection reset after submission')
                return reply

            with mock.patch.object(mcp.Client, 'request', lose_import_reply):
                listing_task = success('import_controller_image', **args)['task']
            self.assertEqual(requests, ['import', 'import-status'])
            image = finished(listing_task['id'])['result']['artifact']
            self.assertTrue(image['directory'])
            workspace = success('list_image_workspace', artifact_id=image['id'])
            self.assertEqual(workspace, api_request(fixture.url, route, fixture.token,
                                                   payload={'action': 'list', 'id': image['id']})[1])
            self.assertEqual({row['name'] for row in workspace['files']}, {file.name for file in directory.iterdir()})
            self.assertEqual(success('get_task', request_id=args['request_id'])['task']['id'], listing_task['id'])

            source = {'artifact_id': image['id'], 'revision': workspace['revision'], 'path': 'fastboot.yaml'}
            original_text = (directory / source['path']).read_text()
            self.assertEqual(success('read_image_workspace_text', **source)['text'], original_text)
            for name in ('read_image_workspace_text', 'stage_image_workspace_file', 'edit_image_workspace'):
                self.assertIn('error', tool(name, token=grant))

            task = success('edit_image_workspace', artifact_id=image['id'], revision=workspace['revision'],
                           action='fork', request_id='mcp-image-fork')['task']
            forked = finished(task['id'])['result']['artifact']
            self.assertNotEqual(forked['id'], image['id'])
            forked_revision = success('list_image_workspace', artifact_id=forked['id'])['revision']
            edit = {**source, 'artifact_id': forked['id'], 'revision': forked_revision, 'action': 'save',
                    'request_id': 'mcp-image-edit', 'text': original_text + '\n# edited\n'}
            edit_task = success('edit_image_workspace', **edit)['task']
            payload = {key: value for key, value in edit.items() if key != 'artifact_id'}
            payload.update(id=forked['id'], lookup_only=True)
            code, lookup = api_request(fixture.url, route, fixture.token, payload=payload)
            self.assertEqual((code, lookup['task']['id']), (200, edit_task['id']))
            for changes in ({'text': 'different edit'}, {'request_id': 'unsubmitted-edit'}):
                code, _ = api_request(fixture.url, route, fixture.token, payload={**payload, **changes})
                self.assertIn(code, (404, 409))
            edited = finished(edit_task['id'])['result']['artifact']
            edited_source = dict(source, artifact_id=edited['id'],
                                 revision=success('list_image_workspace', artifact_id=edited['id'])['revision'])
            self.assertEqual(success('read_image_workspace_text', **edited_source)['text'], edit['text'])
            self.assertEqual(success('read_image_workspace_text', **source)['text'], original_text)

            replacement = success('stage_image_workspace_file', name='rootfs.ext4', size=3)['artifact']['id']
            success('append_artifact', artifact_id=replacement, offset=0, data_b64='bmV3')
            success('seal_artifact', artifact_id=replacement)
            task = success('edit_image_workspace', **dict(edited_source, path='rootfs.ext4'), action='replace',
                           request_id='mcp-image-replace', replacement_id=replacement)['task']
            replaced = finished(task['id'])['result']['artifact']
            replaced_root = Path(success('list_image_workspace', artifact_id=replaced['id'])['directory'])
            self.assertEqual((replaced_root / 'rootfs.ext4').read_bytes(), b'new')
            self.assertEqual((directory / 'rootfs.ext4').read_bytes(), b'fixture root filesystem')

            moved = directory.rename(directory.with_name('moved'))
            code, web_replay = api_request(fixture.url, route, fixture.token, payload={'action': 'import', **args})
            self.assertEqual((code, web_replay['task']['id']), (202, listing_task['id']))
            rejected = tool('import_controller_image', **dict(args, path=str(archive)))
            self.assertIn('409', json.dumps(rejected))

            code, web_archive = api_request(fixture.url, route, fixture.token, payload={
                'action': 'import-archive', 'path': str(archive), 'request_id': 'web-controller-archive'})
            self.assertEqual(code, 202, web_archive)
            archive_task = finished(web_archive['task']['id'])
            strict = {'path':str(archive), 'request_id':'web-controller-archive', 'archive_only':True}
            requests.clear()
            with mock.patch.object(mcp.Client, 'request', lose_import_reply):
                self.assertEqual(success('import_controller_image', **strict)['task']['id'], archive_task['id'])
            self.assertEqual(requests, ['import-archive', 'import-status'])
            self.assertEqual(archive_task['result']['artifact']['sha256'], hashlib.sha256(archive.read_bytes()).hexdigest())
            self.assertIn('409', json.dumps(tool('import_controller_image', **dict(strict, archive_only=False))))
            self.assertIn('409', json.dumps(tool('import_controller_image', **dict(args, archive_only=True))))
            strict_directory = tool('import_controller_image', path=str(moved), archive_only=True,
                                    request_id='reject-controller-directory-for-memory-boot')
            self.assertIn('400', json.dumps(strict_directory))

            artifacts = fixture.manager.artifacts
            writing = threading.Event()
            resume = threading.Event()
            staged = []
            append = artifacts.append

            def pause_append(artifact_id, *args, **kwargs):
                staged.append(artifact_id)
                writing.set()
                if not resume.wait(5):
                    raise AssertionError('directory import cancellation was not tested')
                return append(artifact_id, *args, **kwargs)

            with mock.patch.object(artifacts, 'append', side_effect=pause_append):
                task_id = success('import_controller_image', path=str(moved),
                                  request_id='mcp-cancel-controller-directory')['task']['id']
                try:
                    self.assertTrue(writing.wait(3))
                    status, reply = api_request(fixture.url, '/api/task-cancel', fixture.token, payload={'id': task_id})
                    self.assertEqual(status, 200, reply)
                finally:
                    resume.set()
                finished(task_id, 'cancelled')
            artifact_id, = staged
            self.assertEqual(artifacts.get(artifact_id)['state'], 'failed')
            for suffix in ('.part', '.bin', '.directory.json'):
                self.assertFalse(artifacts._path(artifact_id, suffix).exists())

    def test_image_partition_table_uses_prepared_catalogue_and_preserves_original(self):
        from decklab_core.flash_runner import LocalFlashExecutor
        from decklab_core.image_tables import describe
        from decklab_core.image_workspaces import ImageWorkspaces, members, origin_path
        from test_image_workspaces import WorkspaceTests

        with self.https_owner_gateway(self.native_flash_station()) as (fixture, _, rpc, base):
            root = WorkspaceTests().directory(base)
            default, alternate = 'partition_universal.json', 'partition_alternate.json'
            original = (root / default).read_bytes()
            replacement = original.replace(b'1M', b'2M')
            (root / alternate).write_bytes(replacement)
            runner = LocalFlashExecutor(Path(fixture.manager.artifacts.root).parent / 'flashing')
            runner.supports_image_preparation = False
            fixture.manager.flash_executor = runner
            service = ImageWorkspaces(fixture.manager)
            original_image = service.register(str(root))['artifact']['id']
            grant, _ = fixture.grants.issue('all')
            serial = 'TABLE-FIXTURE-BOARD'
            maintainer, scope = fixture.grants.issue('device', serial, role='maintainer')
            scoped_image = service.register(str(root), actor=scope['actor'], serial=serial)['artifact']['id']

            def prepare(argv, artifact, on_event, check):
                check()
                runner.image_workspace(artifact).mkdir(parents=True, exist_ok=True)
                source = json.loads(origin_path(Path(artifact['path'])).read_bytes())
                rendered_root, files = members(source['directory'])
                for member in files:
                    member['sha256'] = hashlib.sha256((rendered_root / member['name']).read_bytes()).hexdigest()
                result = {'root_path': str(rendered_root), 'files': files, 'catalogue': [
                    {'name': name, 'format': 'gpt', 'selected': name == default,
                     'partitions': [{'name': 'rootfs', 'payload': 'rootfs.ext4', 'available': True}]}
                    for name in (default, alternate)]}
                describe(result)
                return result

            def tool(name, token=fixture.token, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': arguments})

            def success(name, **arguments):
                reply = tool(name, **arguments)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            def await_task(task_id):
                for _ in range(100):
                    code, result = api_request(fixture.url, '/api/task?id=' + task_id, fixture.token)
                    self.assertEqual(code, 200, result)
                    task = result['task']
                    if task['state'] not in ('queued', 'running'):
                        break
                    time.sleep(.025)
                self.assertEqual(task['state'], 'completed', task)
                return task

            runner.supports_image_preparation = True
            with mock.patch.object(runner, 'prepare_image', side_effect=prepare), \
                    mock.patch('decklab_core.flash_discovery.executor_command', return_value=('fixture-executor',)):
                args = {'artifact_id': original_image, 'request_id': 'mcp-prepare-archive-fixture'}
                self.assertIn('error', tool('prepare_cached_image', token=grant, **args))
                prepared = await_task(success('prepare_cached_image', **args)['task']['id'])
                catalogue = prepared['result']['preparation']['catalogue']
                self.assertEqual({item['name'] for item in catalogue}, {default, alternate})
                self.assertNotIn(str(root), json.dumps(catalogue))
                selection = {'artifact_id': original_image, 'source_artifact_id': original_image,
                             'destination': default, 'table': alternate, 'request_id': 'mcp-select-table-fixture'}
                self.assertIn('error', tool('select_image_partition_table', token=grant, **selection))
                revised_id = success('select_image_partition_table', **selection)['task']['id']
                revised = await_task(revised_id)
                self.assertEqual(success('select_image_partition_table', **selection)['task']['id'], revised_id)
                stale = tool('select_image_partition_table', **dict(selection, table=default))
                self.assertTrue(stale.get('error') or stale['result'].get('isError'), stale)
                self.assertIn('409', json.dumps(stale))
                self.assertEqual(success('get_task', request_id=selection['request_id'])['task']['id'], revised_id)

                scoped_prepare = success('prepare_cached_image', token=maintainer, artifact_id=scoped_image,
                                          request_id='maintainer-prepare-table')['task']
                self.assertEqual(await_task(scoped_prepare['id'])['result']['artifact']['serial'], serial)
                scoped_selection = dict(selection, artifact_id=scoped_image, source_artifact_id=scoped_image,
                                        request_id='maintainer-select-table')
                rejected = tool('select_image_partition_table', token=maintainer,
                                **dict(scoped_selection, source_artifact_id=original_image))
                self.assertTrue(rejected['result']['isError'])
                scoped_task = success('select_image_partition_table', token=maintainer, **scoped_selection)['task']
                scoped_result = await_task(scoped_task['id'])['result']['artifact']
                self.assertEqual((scoped_result['actor'], scoped_result['serial']), (scope['actor'], serial))
                scoped_root = service.locate(scoped_result['id'], scope['actor'], serial)[2]
                self.assertEqual((scoped_root / default).read_bytes(), replacement)

            revised_image = revised['result']['artifact']['id']
            self.assertNotEqual(revised_image, original_image)
            revised_root = service.locate(revised_image)[2]
            self.assertEqual((revised_root / default).read_bytes(), replacement)
            self.assertEqual((root / default).read_bytes(), original)

    def test_ordinary_flash_previews_use_the_same_go_task_and_firmware_choices_as_web(self):
        from decklabctl import Client, ClientError
        from decklab_core.agent_grants import attach_agent_grants
        from decklab_core.flash_runner import LocalFlashExecutor
        from test_flash_bundle import BundleHTTPTests
        from test_native_flash_calibration import NativeFlashCalibrationTests, SCOPE

        station = NativeFlashCalibrationTests().station()
        with self.https_owner_gateway(station) as (fixture, _, rpc, _):
            attach_agent_grants(fixture.manager, fixture.grants)
            BundleHTTPTests().setup(fixture)
            workspace_root = fixture.manager.artifacts.root.parent / 'flashing'
            fixture.executor.image_workspace = LocalFlashExecutor(workspace_root).image_workspace
            target = {key: SCOPE[key] for key in ('target_id', 'target_generation')}
            fixture.executor.candidates[0]['modes'] = ['full', 'partitions']
            status, probed = api_request(fixture.url, '/api/flash-target', fixture.token, payload=target)
            self.assertEqual(status, 200, probed)
            target['target_generation'] = probed['target']['target_generation']

            def artifact(name, data, actor='web', serial=''):
                artifacts = fixture.manager.artifacts
                row = artifacts.create('upload', name, len(data), actor, serial)
                artifacts.append(row['id'], 0, data, actor, serial or None)
                return artifacts.seal(row['id'], actor, serial or None)['id']

            image = artifact('Debian-13-GNOME-K3.tar.gz', b'system')
            firmware = artifact('Debian-13-Firmware-K3.tar.gz', b'firmware')

            def tool(name, token=fixture.token, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': arguments})

            def success(name, **arguments):
                reply = tool(name, **arguments)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            def terminal(request_id, token=fixture.token):
                for _ in range(100):
                    task = success('get_task', token=token, request_id=request_id)['task']
                    if task['state'] not in ('queued', 'running'):
                        self.assertEqual(task['state'], 'completed', task)
                        return task
                    time.sleep(.025)
                self.fail('the original preview did not finish')

            capabilities = success('flash_capabilities', target=target)
            self.assertTrue(capabilities['supported'], capabilities)
            fields = {'artifact_id': image, 'mode': 'full', 'verify': 'none', 'target_storage': 'scsi:0',
                      'binding_revision': capabilities['binding_revision']}
            paired = {**fields, 'firmware_artifact_id': firmware, 'request_id': 'web-preview-paired-firmware'}
            grant, _ = fixture.grants.issue('all')
            rejected = tool('preview_flash', token=grant, target=target, **paired)
            self.assertTrue(rejected.get('error') or rejected.get('result', {}).get('isError'), rejected)
            self.assertEqual(fixture.executor.plans, [])

            status, web = api_request(fixture.url, '/api/flash-plan', fixture.token,
                                      payload={**target, **paired, 'selections': [],
                                               'serial': SCOPE['serial'], 'reset_after': False})
            self.assertEqual(status, 202, web)
            task = terminal(paired['request_id'])
            self.assertEqual(task['id'], web['task']['id'])
            self.assertEqual(task['result']['plan']['firmware_artifact_id'], firmware)
            self.assertEqual([item['id'] for item in task['result']['plan']['components']], [firmware, image])

            embedded = {**fields, 'firmware_table': 'partition_4M.json', 'request_id': 'mcp-preview-embedded-nor'}
            original_request = Client.request
            submissions = []

            def lose_response(client, route, payload=None, *args, **kwargs):
                reply = original_request(client, route, payload, *args, **kwargs)
                if route == '/api/flash-plan' and payload and payload.get('request_id') == embedded['request_id']:
                    submissions.append(reply['task']['id'])
                    raise ClientError('fixture lost preview response')
                return reply

            with mock.patch.object(Client, 'request', new=lose_response):
                reply = tool('preview_flash', target=target, **embedded)
            self.assertTrue(reply.get('error') or reply.get('result', {}).get('isError'), reply)
            self.assertIn(embedded['request_id'], json.dumps(reply))
            task = terminal(embedded['request_id'])
            self.assertEqual(submissions, [task['id']])
            self.assertEqual(success('preview_flash', target=target, **embedded)['task']['id'], task['id'])
            self.assertEqual(task['result']['plan']['firmware_table'], embedded['firmware_table'])
            status, web = api_request(fixture.url, '/api/task', fixture.token,
                                      query={'request_id': embedded['request_id']})
            self.assertEqual(status, 200, web)
            self.assertEqual(web['task']['result']['plan'], task['result']['plan'])
            self.assertEqual(len(fixture.executor.plans), 4)
            self.assertEqual(fixture.executor.executions, [])

            plan = task['result']['plan']
            write = success('start_flash', target=target, plan_id=plan['id'],
                            binding_revision=plan['binding_revision'], request_id='mcp-confirm-reviewed-preview')
            completed = terminal('mcp-confirm-reviewed-preview')
            self.assertEqual(completed['id'], write['task']['id'])
            self.assertEqual([item[0]['artifact']['id'] for item in fixture.executor.executions], [image, image])
            self.assertEqual(completed['result']['verify_result'], 'verified')

            maintainer, grant_row = fixture.grants.issue('device', SCOPE['serial'], role='maintainer')
            other, _ = fixture.grants.issue('device', SCOPE['serial'], role='maintainer')
            operator, _ = fixture.grants.issue('device', SCOPE['serial'], role='operator')
            wrong_board, _ = fixture.grants.issue('device', 'OTHER-FIXTURE', role='maintainer')
            source = artifact('Debian-13-GNOME-K3.tar.gz', b'delegated-system', grant_row['actor'], SCOPE['serial'])
            for token in (operator, wrong_board):
                rejected = tool('preview_flash', token=token, target=target, **dict(fields, artifact_id=source,
                    request_id='unauthorized-maintainer-preview'))
                self.assertTrue(rejected.get('error') or rejected.get('result', {}).get('isError'), rejected)
            capabilities = success('flash_capabilities', token=maintainer, target=target)
            self.assertTrue(capabilities['supported'])
            self.assertEqual({row['id'] for row in capabilities['artifacts']}, {source})
            device = fixture.manager.resolve('calibration-fixture')
            device.present = True
            device.board.attach(device)
            fixture.manager.board_registry.attach_connection(device.serial, device.connection_id)
            code, claim = api_request(fixture.url, '/api/input-claim', maintainer,
                payload={'key':device.key, 'scope':'board', 'ttl':300})
            self.assertEqual(code, 200, claim)
            proof = claim['execution_lease']
            request_id = 'scoped-maintainer-preview'
            preview = success('preview_flash', token=maintainer, target=target, execution_lease=proof,
                              **dict(fields, artifact_id=source, request_id=request_id))['task']
            prepared = terminal(request_id, maintainer)
            self.assertEqual(preview['id'], prepared['id'])
            self.assertEqual(prepared['actor'], grant_row['actor'])
            plan = prepared['result']['plan']
            start = {'target':target, 'plan_id':plan['id'], 'binding_revision':plan['binding_revision'],
                     'request_id':'scoped-maintainer-write'}
            denied = tool('start_flash', token=other, **start)
            self.assertTrue(denied.get('error') or denied.get('result', {}).get('isError'), denied)
            self.assertIn('ordinary flash task, plan or attachment changed', json.dumps(denied))
            self.assertEqual(len(fixture.executor.executions), 2)
            accepted = success('start_flash', token=maintainer, execution_lease=proof, **start)['task']
            completed = terminal(start['request_id'], maintainer)
            self.assertEqual(completed['id'], accepted['id'])
            self.assertEqual(completed['actor'], grant_row['actor'])
            self.assertEqual(completed['result']['write_result'], 'completed')

    def test_mcp_read_storage_can_use_the_web_temporary_nor_snapshot(self):
        from test_native_flash_calibration import NativeFlashCalibrationTests, SCOPE
        from test_nor_workspace import WorkspaceExecutor

        with self.https_owner_gateway(NativeFlashCalibrationTests().station()) as (fixture, _, rpc, _):
            executor = WorkspaceExecutor(fixture.manager.artifacts.root.parent)
            executor.candidates = fixture.executor.candidates
            executor.features = fixture.executor.features
            fixture.executor = fixture.manager.flash_executor = executor
            target = {key: SCOPE[key] for key in ('target_id', 'target_generation')}

            def tool(name, **arguments):
                reply = rpc(fixture.token, 'tools/call', {'name': name, 'arguments': arguments})
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            def wait(request_id, expected):
                for _ in range(100):
                    task = tool('get_task', request_id=request_id)['task']
                    if task['progress'].get('phase') == expected or task['state'] == expected:
                        return task
                    if task['state'] not in ('queued', 'running'):
                        break
                    time.sleep(.025)
                self.fail(f'Expected the original task to reach {expected}: {task}')

            caps = tool('flash_capabilities', target=target)
            self.assertTrue(caps['nor_workspace_supported'], caps)
            args = {'target': target, 'binding_revision': caps['binding_revision'],
                    'request_id': 'mcp-temporary-nor-workspace', 'read_system': False, 'temporary_snapshot': True}
            started = tool('read_device_storage', **args)['task']
            ready = wait(args['request_id'], 'awaiting-selection')
            self.assertTrue(ready['flash']['temporary_snapshot'], ready)
            self.assertEqual(started['id'], ready['id'])
            self.assertEqual(tool('read_device_storage', **args)['task']['id'], ready['id'])
            status, browser = api_request(fixture.url, '/api/task', fixture.token, query={'id': ready['id']})
            self.assertEqual(status, 200, browser)
            self.assertEqual(browser['task']['flash']['nor_before'], ready['flash']['nor_before'])

            artifact_id = ready['flash']['nor_before']['artifact']['id']
            artifacts = fixture.manager.artifacts
            artifacts.expire()
            self.assertEqual(artifacts.get(artifact_id, 'web')['state'], 'available')
            tool('cancel_task', task_id=ready['id'])
            wait(args['request_id'], 'cancelled')
            artifacts.expire()
            self.assertEqual(artifacts.get(artifact_id, 'web')['state'], 'expired')
            self.assertEqual(len(executor.snapshots), 1)
            self.assertEqual(executor.executions, [])

    def test_fleet_maintainers_can_use_their_own_partition_workspaces(self):
        self._check_fleet_partition_workspace(failed=False)

    def test_fleet_maintainers_can_recover_only_their_original_usb_attempt(self):
        self._check_fleet_partition_workspace(failed=True)

    def test_fleet_maintainers_can_stop_only_their_own_flash_readback(self):
        self._check_fleet_partition_workspace(failed=False, skip_readback=True)

    def _check_fleet_partition_workspace(self, *, failed, skip_readback=False):
        from decklab_core.fleet_maintenance import COOKIE, Ticket
        from decklab_core.flash_runner import FlashRunnerError
        from test_native_flash_calibration import NativeFlashCalibrationTests, SERIAL, SCOPE
        from test_nor_workspace import WorkspaceExecutor

        with self.https_owner_gateway(NativeFlashCalibrationTests().station()) as (fixture, _, rpc, _):
            executor = WorkspaceExecutor(fixture.manager.artifacts.root.parent)
            executor.candidates = fixture.executor.candidates
            executor.features = fixture.executor.features
            fixture.executor = fixture.manager.flash_executor = executor
            target = {key: SCOPE[key] for key in ('target_id', 'target_generation')}
            fixture.control.fleet_node = SimpleNamespace(maintenance_allowed=lambda node, serial:
                (node, serial) == ('fixture-node', SERIAL))

            def grant(purpose):
                ticket = Ticket('fixture-node', SERIAL, SERIAL, 'fixture-connection', 'fixture-project',
                                purpose, purpose + '-nonce', int(time.time()) + 90)
                return fixture.grants.issue('device', SERIAL, ttl=300, role='maintainer', fleet=ticket)

            agent, identity = grant('mcp')
            browser, browser_identity = grant('web')
            other, _ = fixture.grants.issue('device', SERIAL, role='maintainer')
            wrong_board, _ = fixture.grants.issue('device', 'OTHER-FIXTURE', role='maintainer')
            operator, _ = fixture.grants.issue('device', SERIAL, role='operator')

            def call(name, /, token=agent, **args):
                return rpc(token, 'tools/call', {'name': name, 'arguments': args})

            def accepted(name, /, **args):
                result = call(name, **args)
                self.assertIn('structuredContent', result.get('result', {}), result)
                return result['result']['structuredContent']

            def denied(name, token, /, **args):
                result = call(name, token=token, **args)
                self.assertTrue(result.get('error') or result.get('result', {}).get('isError'), result)

            def wait(fetch, phase, state=''):
                for _ in range(120):
                    task = fetch()
                    if task['progress'].get('phase') == phase or state and task['state'] == state:
                        return task
                    if task['state'] not in ('queued', 'running'):
                        break
                    time.sleep(.025)
                self.fail(f'Original USB workspace did not reach {phase or state}: {task}')

            args = dict(target=target, binding_revision=1, request_id='fleet-partition-workspace', read_system=False)
            self.assertTrue(accepted('flash_capabilities', target=target)['nor_workspace_supported'])
            for denied_token in (operator, wrong_board):
                denied('read_device_storage', denied_token, **args)
            pending = accepted('read_device_storage', **args)['task']
            fetch = lambda: accepted('get_task', request_id=args['request_id'])['task']
            ready = wait(fetch, 'awaiting-selection')
            self.assertEqual((ready['id'], ready['actor']), (pending['id'], identity['actor']))
            file_data = b'simulated workspace update'
            artifact = accepted('create_flash_artifact', target=target, task_id=ready['id'],
                                name='opensbi.itb', size=len(file_data))['artifact']['id']
            accepted('append_artifact', artifact_id=artifact, offset=0, data_b64=base64.b64encode(file_data).decode())
            accepted('seal_artifact', artifact_id=artifact)
            selection = dict(target=target, task_id=ready['id'], layout_digest=ready['flash']['inspection']['layout_digest'])
            preview = accepted('preview_flash_selection', **selection,
                               selections=[dict(storage='active', partition='opensbi', artifact_id=artifact)])
            self.assertFalse(preview['plan']['write_layout'])
            confirm = dict(selection, request_id='fleet-confirm-partition', plan_id=preview['plan']['id'])
            denied('confirm_flash_selection', other, **confirm)
            denied('confirm_flash_selection', agent, **dict(confirm, target=dict(target, target_generation='c' * 24)))
            self.assertEqual(executor.executions, [])
            if failed:
                executor.failure = FlashRunnerError('fixture writer exit could not be confirmed', cleanup_confirmed=False)
            if skip_readback:
                execute = executor.execute
                executor.supports_skip_verification = True

                def wait_for_skip(binding, plan, on_event, check, skip_verification, **options):
                    verified = execute(binding, plan, on_event, check, **options)
                    on_event({'event':'progress', 'phase':'verifying-nor', 'done':1, 'total':100})
                    deadline = time.monotonic() + 8
                    while not skip_verification():
                        check()
                        if time.monotonic() >= deadline:
                            raise AssertionError('original task did not receive a skip request')
                        time.sleep(.025)
                    return dict(verified, verify_result='skipped')

                executor.execute = wait_for_skip
            self.assertEqual(accepted('confirm_flash_selection', **confirm)['task']['id'], ready['id'])
            if skip_readback:
                verifying = wait(fetch, 'verifying-nor')
                skip = dict(target=target, task_id=verifying['id'], confirm_skip=True)
                for credential in (other, operator, wrong_board, fixture.token):
                    denied('skip_flash_verification', credential, **skip)
                denied('skip_flash_verification', agent, **dict(skip, confirm_skip=False))
                self.assertTrue(accepted('skip_flash_verification', **skip)['task']['flash']['verify_skip_requested'])
            terminal = wait(fetch, '', 'failed' if failed else 'completed')
            if failed:
                self.assertTrue(terminal['flash']['recovery_required'])
                recover = dict(target=target, task_id=terminal['id'], attempt_id=terminal['flash']['attempt_id'],
                               confirm_stopped=True, reason='Reviewed the original fixture process exit')
                for denied_token in (wrong_board, operator, other):
                    denied('confirm_flash_recovery', denied_token, **recover)
                denied('confirm_flash_recovery', agent, **dict(recover, confirm_stopped=False))
                denied('confirm_flash_recovery', agent, **dict(recover, target=dict(target, target_generation='c' * 24)))
                self.assertTrue(fetch()['flash']['recovery_required'])
                request, posts = mcp.Client.request, []

                def lose_response(client, route, *positional, **kwargs):
                    result = request(client, route, *positional, **kwargs)
                    if route == '/api/flash-recovery':
                        posts.append(kwargs['payload'])
                        raise mcp.ClientError('simulated lost response after recovery')
                    return result

                with mock.patch.object(mcp.Client, 'request', lose_response):
                    recovered_reply = call('confirm_flash_recovery', **recover)['result']
                    current = fetch()['flash']
                    self.assertIn('structuredContent', recovered_reply, (recovered_reply, len(posts),
                        current.get('recovery_required'), current.get('recovery_confirmation')))
                    recovered = recovered_reply['structuredContent']['task']
                    self.assertEqual(accepted('confirm_flash_recovery', **recover)['task'], recovered)
                self.assertEqual(len(posts), 1)
                self.assertFalse(recovered['flash']['recovery_required'])
                self.assertEqual(recovered['flash']['recovery_confirmation']['actor'], identity['actor'])
                self.assertEqual(recovered['result']['write_result'], terminal['result']['write_result'])
            else:
                self.assertEqual(terminal['flash']['verify_result'], 'skipped' if skip_readback else 'verified')
            self.assertEqual(accepted('confirm_flash_selection', **confirm)['task']['id'], ready['id'])
            self.assertEqual(len(executor.executions), 1)

            address = f'https://127.0.0.1:{fixture.control.https_port}'
            tls = ssl.create_default_context(cadata=fixture.control.https_ca)

            def web(route, payload=None):
                data = json.dumps(payload).encode() if payload is not None else None
                request = Request(address + route, data, headers={'Origin': address,
                    'Content-Type': 'application/json', 'Cookie': COOKIE + '=' + browser})
                with urlopen(request, context=tls, timeout=4) as reply:
                    return json.load(reply)

            caps = web('/api/flash-capabilities?' + urlencode(target))
            self.assertTrue(caps['nor_workspace_supported'])
            if failed:
                original_snapshot = executor.snapshot

                def interrupted_snapshot(*args, **kwargs):
                    original_snapshot(*args, **kwargs)
                    raise FlashRunnerError('fixture snapshot exit could not be confirmed', cleanup_confirmed=False)

                executor.snapshot = interrupted_snapshot
            web_task = web('/api/task-start', dict(target, kind='nor-backup', binding_revision=1,
                request_id='browser-partition-workspace', read_system=False))['task']
            status_path = '/api/task?id=' + web_task['id']
            if failed:
                web_ready = wait(lambda: web(status_path)['task'], '', 'failed')
                released = web('/api/flash-recovery', dict(target, id=web_ready['id'],
                    attempt_id=web_ready['flash']['attempt_id'], confirm_stopped=True,
                    reason='Reviewed the original fixture snapshot process exit'))['task']
                self.assertEqual(released['flash']['recovery_confirmation']['actor'], browser_identity['actor'])
                self.assertFalse(released['flash']['recovery_required'])
            else:
                web_ready = wait(lambda: web(status_path)['task'], 'awaiting-selection')
                web('/api/task-cancel', {'id': web_ready['id']})
                wait(lambda: web(status_path)['task'], '', 'cancelled')
            self.assertEqual(web_ready['actor'], browser_identity['actor'])
            self.assertEqual(len(executor.snapshots), 2)
            self.assertEqual(len(executor.executions), 1)

    def test_streaming_flash_confirms_only_the_recorded_native_bootrom_preparation(self):
        self._check_streaming_flash_preparation(maintainer=False)

    def test_board_maintainer_can_prepare_and_confirm_only_its_own_streaming_flash(self):
        self._check_streaming_flash_preparation(maintainer=True)

    def _check_streaming_flash_preparation(self, *, maintainer):
        from decklabctl import Client, ClientError
        from test_native_flash_calibration import NativeFlashCalibrationTests, SERIAL, SCOPE

        station = NativeFlashCalibrationTests().station(bootrom=True)
        with self.https_owner_gateway(station) as (fixture, _, rpc, _), \
                mock.patch('decklab_core.flash_loaders.installed_for', return_value=True):
            fixture.executor.supports_nor_snapshot = True
            target = {key: SCOPE[key] for key in ('target_id', 'target_generation')}
            token, actor = fixture.token, 'web'
            if maintainer:
                token, board_grant = fixture.grants.issue('device', serial=SERIAL, role='maintainer')
                actor = board_grant['actor']
            selected_token = token

            def tool(name, token=selected_token, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': arguments})

            def success(name, **arguments):
                reply = tool(name, **arguments)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            def terminal(request_id):
                for _ in range(100):
                    task = success('get_task', request_id=request_id)['task']
                    if task['state'] not in ('queued', 'running'):
                        self.assertEqual(task['state'], 'completed', task)
                        return task
                    time.sleep(.025)
                self.fail('the original stream task did not finish')

            capabilities = success('flash_capabilities', target=target)
            self.assertIs(capabilities.get('stream_prepare_only'), True, capabilities)
            options = {'target': target, 'url': 'https://images.example.test/Debian-K3.tar.gz',
                       'system_storage': 'nvme:0', 'binding_revision': capabilities['binding_revision'],
                       'request_id': 'mcp-stream-prepare-fixture', 'reset_after': False}
            grant, _ = fixture.grants.issue('all')
            self.assertIn('error', tool('prepare_stream_flash', token=grant, **options))
            if maintainer:
                other_board, _ = fixture.grants.issue('device', serial='OTHER-MAINTENANCE-BOARD', role='maintainer')
                reply = tool('prepare_stream_flash', token=other_board, **options)
                self.assertTrue(reply.get('error') or reply.get('result', {}).get('isError'), reply)
            original = success('prepare_stream_flash', **options)['task']
            self.assertEqual(original['actor'], actor)
            task = terminal(options['request_id'])
            self.assertEqual(task['id'], original['id'])
            status, browser = api_request(fixture.url, '/api/task', fixture.token, query={'id': task['id']})
            self.assertEqual(status, 200, browser)
            self.assertEqual(browser['task']['result'], task['result'])
            self.assertEqual(task['result']['write_result'], 'not-started')
            self.assertEqual(fixture.executor.streams, [])

            prepared = task['result']['stream_preparation']
            new_target = dict(target, target_generation=prepared['target_generation'])
            self.assertNotEqual(new_target, target)
            confirm = {'task_id': task['id'], 'request_id': 'mcp-stream-confirm-fixture'}
            wrong = tool('confirm_prepared_stream_flash', target=target, **confirm)
            self.assertTrue(wrong.get('error') or wrong.get('result', {}).get('isError'), wrong)
            if maintainer:
                other_user, _ = fixture.grants.issue('device', serial=SERIAL, role='maintainer')
                for credential in (fixture.token, other_user):
                    status, rejected = api_request(fixture.url, '/api/flash-stream', credential, payload={
                        **new_target, 'prepared_stream_from': task['id'], 'url': options['url'],
                        'sha256': '', 'system_storage': 'nvme:0', 'media': ['system'], 'reset_after': False,
                        'memory_budget': prepared['memory_budget'], 'verify_archive': False,
                        'request_id': 'mcp-wrong-actor-confirm-fixture'})
                    self.assertIn(status, (403, 409), rejected)
            self.assertEqual(fixture.executor.streams, [])
            original_request = Client.request
            submissions = []

            def lose_response(client, route, payload=None, *args, **kwargs):
                reply = original_request(client, route, payload, *args, **kwargs)
                if route == '/api/flash-stream' and payload and payload.get('request_id') == confirm['request_id']:
                    submissions.append(reply['task']['id'])
                    raise ClientError('fixture lost write response')
                return reply

            with mock.patch.object(Client, 'request', new=lose_response):
                uncertain = tool('confirm_prepared_stream_flash', target=new_target, **confirm)
            self.assertTrue(uncertain.get('error') or uncertain.get('result', {}).get('isError'), uncertain)
            self.assertIn(confirm['request_id'], json.dumps(uncertain))
            completed = terminal(confirm['request_id'])
            self.assertEqual(completed['actor'], actor)
            self.assertEqual(submissions, [completed['id']])
            self.assertEqual(success('confirm_prepared_stream_flash', target=new_target, **confirm)['task']['id'],
                             completed['id'])
            writes, = fixture.executor.streams
            self.assertEqual(writes['source_url'], options['url'])
            self.assertEqual(writes['system_storage'], options['system_storage'])
            self.assertFalse(writes['reset_after'])
            self.assertEqual(writes.get('restrict_source', False), maintainer)

    def test_fastboot_sequence_round_trips_between_web_and_mcp_with_one_executor_call(self):
        from decklab_core.flash_runner import LocalFlashExecutor, flash_features
        from test_native_fastboot_sequence import FAKE_HELPER

        with self.https_owner_gateway(self.native_flash_station()) as (fixture, _, rpc, base):
            root = Path(base)
            helper = root / 'fastboot_fixture.py'
            helper.write_text(FAKE_HELPER, encoding='utf-8')
            helper.with_suffix('.release').touch()
            fixture.manager.flash_discovery_argv = (sys.executable, str(helper))
            fixture.executor.features = lambda argv: {**flash_features(()), 'custom_fastboot_sequence': True}
            executor = mock.Mock(wraps=LocalFlashExecutor(root / 'flashing').fastboot_sequence)
            fixture.executor.fastboot_sequence = executor
            grant, _ = fixture.grants.issue('all')

            def tool(tool_name, token=fixture.token, **arguments):
                return rpc(token, 'tools/call', {'name': tool_name, 'arguments': arguments})

            def success(tool_name, **arguments):
                reply = tool(tool_name, **arguments)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            status, web = api_request(fixture.url, '/api/flash-target', fixture.token, payload={
                'action': 'sequence-save', 'name': 'Check loader', 'script': 'getvar:version-IC'},
                headers={'X-DeckLab-Client-Id': 'browser-tab'})
            self.assertEqual(status, 200, web)
            original, = success('list_fastboot_sequences')['presets']
            self.assertEqual(original, web['preset'])
            for fields, status in (({}, 200), ({'unknown': True}, 400)):
                code, listing = api_request(fixture.url, '/api/flash-target', fixture.token,
                    payload={'action': 'sequence-list', **fields}, headers={'X-DeckLab-Client-Id': 'browser-tab'})
                self.assertEqual(code, status, listing)
                if status == 200:
                    self.assertEqual(listing['presets'], [original])
            payload = b'mcp fixture loader'
            status, upload = api_request(fixture.url, '/api/image-workspace', fixture.token, payload={
                'action':'stage', 'name':'loader.itb', 'size':len(payload)})
            self.assertEqual(status, 200, upload)
            file_id = upload['artifact']['id']
            for route, fields in (
                    ('/api/artifact-append', {'offset':0, 'data_b64':base64.b64encode(payload).decode()}),
                    ('/api/artifact-seal', {})):
                self.assertEqual(api_request(fixture.url, route, fixture.token, payload={'id':file_id, **fields})[0], 200)
            arguments = {'name': original['name'], 'script': 'fastboot stage loader.itb\nfastboot continue',
                         'files':{'loader.itb':file_id},
                         'preset_id': original['id'], 'revision': original['revision']}
            updated = success('save_fastboot_sequence', **arguments)['preset']
            self.assertEqual(updated['files'], arguments['files'])
            self.assertIn('error', tool('list_fastboot_sequences', token=grant))
            target, = success('list_flash_targets')['targets']
            scope = {field: target[field] for field in ('target_id', 'target_generation')}
            run = {'target': scope, 'preset_id': updated['id'], 'revision': updated['revision'],
                   'request_id': 'mcp-sequence-fixture'}
            self.assertIn('error', tool('run_fastboot_sequence', token=grant, **run))
            stale = tool('run_fastboot_sequence', **dict(run, revision=original['revision']))
            self.assertTrue(stale.get('error') or stale['result'].get('isError'), stale)
            executor.assert_not_called()

            task = success('run_fastboot_sequence', **run)['task']
            self.assertEqual(task['flash']['fastboot_sequence']['revision'], updated['revision'])
            self.assertEqual(success('run_fastboot_sequence', **run)['task']['id'], task['id'])
            for _ in range(100):
                task = success('get_task', request_id=run['request_id'])['task']
                if task['state'] not in ('queued', 'running'):
                    break
                time.sleep(.025)
            self.assertEqual(task['state'], 'completed', task)
            self.assertEqual(task['result']['steps_completed'], 2)
            executor.assert_called_once()
            events = success('get_flash_events', target=scope, task_id=task['id'])['events']
            self.assertTrue(any(event.get('reply') == 'fixture reply' for event in events), events)
            self.assertTrue(any(event.get('artifact', {}).get('sha256') == hashlib.sha256(payload).hexdigest()
                                for event in events), events)
            self.assertEqual(success('get_flash_events', task_id=task['id'])['events'], events)
            success('delete_fastboot_sequence', preset_id=updated['id'], revision=updated['revision'])
            _, web = api_request(fixture.url, '/api/flash-target', fixture.token, payload={'action': 'sequence-list'})
            self.assertEqual(web['presets'], [])

    def test_scoped_maintainer_owns_fastboot_presets_and_runs_only_on_the_assigned_usb(self):
        from decklab_core.agent_grants import attach_agent_grants
        from decklab_core.flash_runner import LocalFlashExecutor, flash_features
        from test_native_fastboot_sequence import FAKE_HELPER
        from test_native_flash_calibration import NativeFlashCalibrationTests, SCOPE

        with self.https_owner_gateway(NativeFlashCalibrationTests().station()) as (fixture, _, rpc, base):
            attach_agent_grants(fixture.manager, fixture.grants)
            helper = Path(base) / 'fastboot_fixture.py'
            helper.write_text(FAKE_HELPER, encoding='utf-8')
            helper.with_suffix('.release').touch()
            fixture.manager.flash_discovery_argv = (sys.executable, str(helper))
            fixture.executor.features = lambda argv: {**flash_features(()), 'custom_fastboot_sequence': True}
            executor = mock.Mock(wraps=LocalFlashExecutor(Path(base) / 'flashing').fastboot_sequence)
            fixture.executor.fastboot_sequence = executor
            token, actor = fixture.grants.issue('device', SCOPE['serial'], role='maintainer')
            other, _ = fixture.grants.issue('device', SCOPE['serial'], role='maintainer')
            wrong, _ = fixture.grants.issue('device', 'OTHER-FIXTURE', role='maintainer')
            operator, _ = fixture.grants.issue('device', SCOPE['serial'], role='operator')
            target = {key: SCOPE[key] for key in ('target_id', 'target_generation')}

            def call(tool_name, credential=token, **arguments):
                return rpc(credential, 'tools/call', {'name':tool_name, 'arguments':arguments})

            def success(tool_name, credential=token, **arguments):
                result = call(tool_name, credential, **arguments)
                self.assertIn('structuredContent', result.get('result', {}), result)
                return result['result']['structuredContent']

            def reject(tool_name, credential, **arguments):
                result = call(tool_name, credential, **arguments)
                self.assertTrue(result.get('error') or result.get('result', {}).get('isError'), result)

            caps = success('flash_capabilities', target=target)
            self.assertTrue(caps['custom_fastboot_sequence'], caps)
            reject('list_fastboot_sequences', operator)
            owner = success('save_fastboot_sequence', fixture.token, name='Station preset',
                            script='fastboot getvar version-IC')['preset']
            self.assertEqual(success('list_fastboot_sequences')['presets'], [])
            blob = b'maintainer fixture'
            file_id = success('create_flash_artifact', target=target, name='loader.itb', size=len(blob))['artifact']['id']
            success('append_artifact', artifact_id=file_id, offset=0, data_b64=base64.b64encode(blob).decode())
            success('seal_artifact', artifact_id=file_id)
            preset = success('save_fastboot_sequence', name='Debug own board',
                script='fastboot stage factory/loader.itb\nfastboot getvar version-IC',
                files={'factory/loader.itb':file_id})['preset']
            self.assertEqual(success('list_fastboot_sequences')['presets'], [preset])
            self.assertEqual(success('list_fastboot_sequences', other)['presets'], [])
            self.assertEqual(success('list_fastboot_sequences', fixture.token)['presets'], [owner])
            library = '/api/image-library?group=fastboot-sequences'
            code, collection = api_request(fixture.url, library, token)
            self.assertEqual(code, 200, collection)
            self.assertEqual(collection['sequences'], [{
                'id':preset['id'], 'name':preset['name'], 'revision':preset['revision'],
                'script':preset['script'], 'files':['factory/loader.itb'], 'legacy_files':0,
            }])
            self.assertNotIn(file_id, {item['id'] for item in collection['artifacts']})
            for credential in (other, wrong):
                code, collection = api_request(fixture.url, library, credential)
                self.assertEqual(code, 200, collection)
                self.assertEqual(collection['sequences'], [])
            self.assertEqual(api_request(fixture.url, library, operator)[0], 403)
            run = dict(target=target, preset_id=preset['id'], revision=preset['revision'], request_id='maintainer-sequence-run')
            reject('delete_fastboot_sequence', other, preset_id=preset['id'], revision=preset['revision'])
            reject('run_fastboot_sequence', other, **run)
            wrong_preset = success('save_fastboot_sequence', wrong, name='Other board', script='getvar:version-IC')['preset']
            reject('run_fastboot_sequence', wrong, **dict(run, preset_id=wrong_preset['id'], revision=wrong_preset['revision']))
            executor.assert_not_called()

            device = fixture.manager.resolve('calibration-fixture')
            device.present = True
            device.board.attach(device)
            fixture.manager.board_registry.attach_connection(device.serial, device.connection_id)
            code, claim = api_request(fixture.url, '/api/input-claim', token,
                                      payload={'key':device.key, 'scope':'board', 'ttl':300})
            self.assertEqual(code, 200, claim)
            run['execution_lease'] = claim['execution_lease']
            task = success('run_fastboot_sequence', **run)['task']
            self.assertEqual(task['actor'], actor['actor'])
            self.assertEqual(success('run_fastboot_sequence', **run)['task']['id'], task['id'])
            for _ in range(100):
                task = success('get_task', task_id=task['id'])['task']
                if task['state'] not in ('queued', 'running'):
                    break
                time.sleep(.025)
            self.assertEqual(task['state'], 'completed', task)
            executor.assert_called_once()
            events = success('get_flash_events', target=target, task_id=task['id'])['events']
            self.assertTrue(any(event.get('artifact', {}).get('sha256') == hashlib.sha256(blob).hexdigest()
                                for event in events), events)
            self.assertEqual(api_request(fixture.url, '/api/input-release', token, payload={
                'key':device.key, 'scope':'board', 'execution_lease':claim['execution_lease']})[0], 200)

            def browser(role):
                share, _ = fixture.grants.invite_collaborator(role, role, False, 3600)
                headers = {'Authorization':'', 'Cookie':'decklab_share=' + share}
                return lambda payload=None, route='/api/flash-target': api_request(
                    fixture.url, route, '', payload=payload, headers=headers)

            request = {'action':'sequence-save', 'client_id':'browser-tab-1', 'name':'Browser preset', 'script':'getvar:version-IC'}
            self.assertEqual(browser('operator')(request)[0], 403)
            edit = browser('maintainer')
            status, saved = edit(request)
            self.assertEqual(status, 200, saved)
            self.assertEqual(edit({'action':'sequence-list', 'client_id':'browser-tab-1'})[1]['presets'], [saved['preset']])
            self.assertEqual([item['id'] for item in edit(route=library)[1]['sequences']], [saved['preset']['id']])
            self.assertEqual(browser('operator')(route=library)[0], 403)
            self.assertEqual(success('list_fastboot_sequences', fixture.token)['presets'], [owner])

    def test_go_boot_priority_uses_the_web_inventory_and_recovers_its_exact_receipt(self):
        self._check_go_boot_priority(maintainer=False)

    def test_board_maintainer_owns_the_inventory_and_boot_priority_receipts(self):
        self._check_go_boot_priority(maintainer=True)

    def _check_go_boot_priority(self, *, maintainer):
        from test_nor_workspace import NORWorkspaceTests, WorkspaceExecutor

        web = NORWorkspaceTests()
        with self.https_owner_gateway(self.native_flash_station()) as (fixture, _, rpc, base):
            serial = 'PRIORITY-FIXTURE'
            executor = WorkspaceExecutor(base)
            fixture.manager.flash_executor = executor
            executor._owned_workspace = executor.local._owned_workspace
            executor.supports_storage_metadata = True
            candidate = executor.candidates[0]
            candidate.update(mode='loader', serial=serial, strong_serial=True, serial_source='eeprom')
            candidate['identity'].update(serialno=serial, **{'eeprom-serial': serial})
            executor.storage_inventory = lambda *args, **kwargs: {
                'read_only': True, 'full_backup': False, 'priority_source': 'eeprom:UFS',
                'boot_priority_editable': True, 'storages': [
                    {'id': 'scsi:0', 'size': 32 << 30, 'capacity_verified': True},
                    {'id': 'nvme:0', 'size': 64 << 30, 'capacity_verified': True},
                ],
            }

            def save(binding, expected, value, check, on_event):
                check()
                self.assertEqual((binding.serial, expected, value), (serial, 'UFS', 'SSD'))
                return {'ok': True, 'priority_source': 'eeprom:SSD', 'value': value,
                        'verify_result': 'verified', 'effective': 'next-boot', 'changed': True}

            executor.set_boot_priority = mock.Mock(side_effect=save)
            device = web.probe(fixture, web.discover(fixture)[0])['target']
            scope = web.scope(device)
            token, actor = fixture.token, 'web'
            if maintainer:
                token, board_grant = fixture.grants.issue('device', serial=serial, role='maintainer')
                actor = board_grant['actor']
                inspected = rpc(token, 'tools/call', {'name': 'inspect_flash_disks', 'arguments': {
                    'target': scope, 'binding_revision': 1, 'request_id': 'fixture-boot-inventory',
                    'include_versions': True}})
                self.assertIn('structuredContent', inspected.get('result', {}), inspected)
                read = inspected['result']['structuredContent']
            else:
                status, read = web.request(fixture, '/api/task-start', {**scope, 'kind': 'nor-backup',
                    'binding_revision': 1, 'request_id': 'fixture-boot-inventory', 'read_system': True,
                    'include_versions': True, 'inventory_only': True})
                self.assertEqual(status, 202, read)
            inventory = web.terminal(fixture, read['task']['id'])
            self.assertEqual(inventory['state'], 'completed', inventory)
            self.assertEqual(inventory['actor'], actor)
            self.assertTrue(inventory['flash']['storage_inventory']['boot_priority_editable'])
            scope['target_generation'] = inventory['result']['target_generation']
            arguments = {'target': scope, 'task_id': inventory['id'], 'expected': 'UFS', 'value': 'SSD',
                         'request_id': 'fixture-boot-priority'}
            tool = {'name': 'set_boot_priority', 'arguments': arguments}
            grant, _ = fixture.grants.issue('all')
            for credential, allowed in ((token, True), (grant, False)):
                tools = rpc(credential, 'tools/list', {})['result']['tools']
                self.assertEqual(any(item['name'] == tool['name'] for item in tools), allowed)
            self.assertIn('error', rpc(grant, 'tools/call', tool))
            if maintainer:
                other, _ = fixture.grants.issue('device', serial=serial, role='maintainer')
                rejected = rpc(other, 'tools/call', tool)
                self.assertTrue(rejected.get('error') or rejected.get('result', {}).get('isError'), rejected)
            executor.set_boot_priority.assert_not_called()

            request = mcp.Client.request
            posts = []

            def lose_reply(client, route, payload=None, **options):
                reply = request(client, route, payload, **options)
                if route == '/api/flash-selection':
                    posts.append(payload)
                    raise mcp.ClientError('fixture submission reply lost')
                return reply

            with mock.patch.object(mcp.Client, 'request', lose_reply):
                result = rpc(token, 'tools/call', tool)
            self.assertIn('structuredContent', result.get('result', {}), result)
            submitted = result['result']['structuredContent']['task']
            self.assertEqual(len(posts), 1)
            finished = web.terminal(fixture, submitted['id'])
            self.assertEqual(finished['actor'], actor)
            self.assertEqual(finished['outcome'], 'verified', finished)
            self.assertEqual(finished['result']['priority_source'], 'eeprom:SSD')
            self.assertEqual(finished['result']['storage_inventory']['default_storage'], 'nvme:0')
            again = rpc(token, 'tools/call', tool)['result']['structuredContent']
            self.assertEqual(again['task']['id'], submitted['id'])
            other_value = {**tool, 'arguments': {**arguments, 'value': 'USB'}}
            self.assertTrue(rpc(token, 'tools/call', other_value)['result']['isError'])
            executor.set_boot_priority.assert_called_once()

    def test_eeprom_round_trips_between_web_and_mcp_under_the_original_physical_usb_port(self):
        from decklab_core.flash_runner import flash_features
        from test_flash_discovery_integration import usb_candidate

        with self.https_owner_gateway(self.native_flash_station()) as (fixture, _, rpc, _), \
                mock.patch('decklab_core.native_flash_identity.executor_capabilities', return_value={'eeprom_identity'}):
            fixture.executor.features = lambda argv: {**flash_features(()), 'eeprom_identity_supported': True}
            fixture.executor.candidates = [dict(usb_candidate((1, port)), mode='loader') for port in (4, 5)]
            ports = {(1, port): {'serial': 'DUPLICATE', 'mac': '02:00:00:00:00:01', 'digest': 'a' * 64}
                     for port in (4, 5)}

            def eeprom(binding, field, value, expected, check, on_event):
                check()
                contents = ports[tuple(binding.device['port_path'])]
                if field is not None:
                    self.assertEqual(expected, contents['digest'])
                    contents.update({field: value, 'digest': 'b' * 64, 'verify_result': 'verified'})
                return dict(contents)

            executor = fixture.executor.board_eeprom = mock.Mock(side_effect=eeprom)
            grant, _ = fixture.grants.issue('all')

            def tool(tool_name, token=fixture.token, **arguments):
                return rpc(token, 'tools/call', {'name': tool_name, 'arguments': arguments})

            def success(tool_name, **arguments):
                reply = tool(tool_name, **arguments)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            def completed(request_id):
                for _ in range(100):
                    task = success('get_task', request_id=request_id)['task']
                    if task['state'] not in ('queued', 'running'):
                        break
                    time.sleep(.025)
                self.assertEqual(task['state'], 'completed', task)
                return task

            first, second = sorted(success('list_flash_targets')['targets'], key=lambda row: row['usb']['port_path'])
            targets = [{key: item[key] for key in ('target_id', 'target_generation')} for item in (first, second)]
            scope = targets[1]
            read_payload = {**scope, 'action': 'eeprom-read', 'request_id': 'fixture-original-eeprom-read'}
            status, result = api_request(fixture.url, '/api/flash-target', fixture.token,
                payload=dict(read_payload, client_id='browser-tab'))
            self.assertEqual(status, 202, result)
            status, replay = api_request(fixture.url, '/api/flash-target', fixture.token,
                payload=read_payload, headers={'X-DeckLab-Client-Id': 'browser-tab'})
            self.assertEqual(status, 202, replay)
            self.assertEqual(replay['task']['id'], result['task']['id'])
            read = completed('fixture-original-eeprom-read')
            self.assertEqual(read['result']['usb']['port_path'], [1, 5])

            arguments = {'target': scope, 'read_id': read['id'], 'field': 'mac', 'value': '02:00:00:00:00:0B',
                         'request_id': 'fixture-original-eeprom-write'}
            self.assertIn('error', tool('save_board_eeprom', token=grant, **arguments))
            wrong = tool('save_board_eeprom', **dict(arguments, target=targets[0]))
            self.assertTrue(wrong.get('error') or wrong['result'].get('isError'), wrong)
            self.assertEqual(executor.call_count, 1)
            submitted = success('save_board_eeprom', **arguments)['task']
            written = completed(arguments['request_id'])
            self.assertEqual(submitted['id'], written['id'])
            self.assertEqual(written['outcome'], 'verified')
            self.assertEqual(written['result']['mac'], arguments['value'].lower())
            self.assertEqual(written['result']['serial'], read['result']['serial'])
            self.assertNotEqual(written['result']['target_generation'], scope['target_generation'])
            self.assertEqual(success('save_board_eeprom', **arguments)['task']['id'], written['id'])
            self.assertEqual(executor.call_count, 2)
            self.assertEqual(ports[(1, 4)]['mac'], read['result']['mac'])

            new_scope = dict(scope, target_generation=written['result']['target_generation'])
            success('read_board_eeprom', target=new_scope, request_id='fixture-eeprom-reread')
            reread = completed('fixture-eeprom-reread')
            self.assertEqual(reread['result']['mac'], written['result']['mac'])
            self.assertEqual(executor.call_count, 3)

    def test_board_maintainer_can_read_only_the_verified_usb_eeprom(self):
        from decklab_core.flash_runner import flash_features
        from test_flash_discovery_integration import usb_candidate

        with self.https_owner_gateway(self.native_flash_station()) as (fixture, _, rpc, _), \
                mock.patch('decklab_core.native_flash_identity.executor_capabilities', return_value={'eeprom_identity'}):
            serial = 'EEPROM-FIXTURE'
            fixture.executor.features = lambda argv: {**flash_features(()), 'eeprom_identity_supported': True}
            known = usb_candidate((1, 4), serial, strong=True)
            known.update(mode='loader', serial_source='eeprom')
            known['identity']['eeprom-serial'] = serial
            fixture.executor.candidates = [known, dict(usb_candidate((1, 5)), mode='loader')]
            raw = {'serial':serial, 'mac':'02:00:00:00:00:14', 'digest':'a' * 64}
            fixture.executor.board_eeprom = executor = mock.Mock(return_value=raw)

            def call(name, token=fixture.token, **arguments):
                return rpc(token, 'tools/call', {'name':name, 'arguments':arguments})

            def success(name, **arguments):
                result = call(name, **arguments)
                self.assertIn('structuredContent', result.get('result', {}), result)
                return result['result']['structuredContent']

            targets = sorted(success('list_flash_targets')['targets'], key=lambda row: row['usb']['port_path'])
            target, unbound = [{key: row[key] for key in ('target_id', 'target_generation')} for row in targets]
            self.assertEqual(success('probe_flash_target', target=target)['target']['serial'], serial)
            token, grant = fixture.grants.issue('device', serial=serial, role='maintainer')
            operator, _ = fixture.grants.issue('device', serial=serial, role='operator')
            other, _ = fixture.grants.issue('device', serial=serial, role='maintainer')
            caps = success('flash_capabilities', token=token, target=target)
            self.assertTrue(caps['eeprom_identity_supported'])
            self.assertFalse(caps['eeprom_identity_write_supported'])

            arguments = {'target':target, 'request_id':'verified-maintainer-eeprom'}
            self.assertIn('error', call('read_board_eeprom', token=operator, **arguments))
            self.assertTrue(call('read_board_eeprom', token=token, **dict(arguments, target=unbound))['result']['isError'])
            executor.assert_not_called()
            started = success('read_board_eeprom', token=token, **arguments)['task']
            self.assertEqual(started['actor'], grant['actor'])
            for _ in range(100):
                task = success('get_task', token=token, task_id=started['id'])['task']
                if task['state'] not in ('queued', 'running'):
                    break
                time.sleep(.025)
            self.assertEqual(task['state'], 'completed', task)
            self.assertEqual(task['result']['mac'], raw['mac'])
            self.assertEqual(success('read_board_eeprom', token=token, **arguments)['task']['id'], started['id'])
            self.assertTrue(call('get_task', token=other, task_id=started['id'])['result']['isError'])
            self.assertIn('error', call('save_board_eeprom', token=token, target=target, read_id=started['id'],
                                       field='mac', value='02:00:00:00:00:15', request_id='guard-maintainer-write'))
            executor.assert_called_once()

    def test_control_slot_edits_and_credential_rotation_share_web_state(self):
        from types import SimpleNamespace

        from decklab_core.models import Board
        from decklab_core.web_settings import WebSettings
        from test_control_slots import ONE, TOKEN, URL, slot

        with self.https_owner_gateway() as (fixture, _, rpc, base):
            slots = fixture.manager.control_slots
            slots.settings = WebSettings(Path(base) / 'wiring.json', {})
            device = fixture.device
            record = fixture.manager.store.bind({'serial': 'WIRE-FIXTURE', 'hostname': 'fixture',
                'identity_status': 'confirmed', 'serial_source': 'device-tree'}, device.by_path, device.dev)
            board = Board(record)
            fixture.manager.boards[board.serial] = board
            board.attach(device)
            controller = SimpleNamespace(connection_id='fixture-link', label='fixture controller', dev='COM7')

            def web(**payload):
                status, result = api_request(fixture.url, '/api/control-slots', fixture.owner_token, payload=payload)
                self.assertEqual(status, 200, result)
                return result

            def tool(name, token=fixture.owner_token, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': arguments})

            def success(name, **arguments):
                result = tool(name, **arguments)
                self.assertIn('structuredContent', result.get('result', {}), result)
                for credential in (TOKEN, rotated_token):
                    self.assertNotIn(credential, json.dumps(result))
                return result['result']['structuredContent']

            rotated_token = 'replacement-fixture-credential'
            scan_tool = 'scan_home_assistant_slots'
            with mock.patch.object(slots, '_serial_controllers',
                                   return_value={'fixture-controller': (controller, 'fixture-unit')}), \
                    mock.patch('decklab_core.ha_slots.inventory', return_value={ONE: slot('controllerA')}) as inventory:
                state = success('list_control_slots')
                self.assertEqual(state, web(action='list'))
                query = {'origin': URL, 'controller': 'controllerA', 'revision': state['revision']}
                self.assertIn('error', tool(scan_tool, token=fixture.token, access_token=TOKEN, **query))
                inventory.assert_not_called()
                preview = success(scan_tool, **dict(query, controller=''), access_token=TOKEN)
                self.assertEqual((preview['scan'], preview['slots']), ('', []))
                self.assertEqual([row['id'] for row in preview['controllers']], ['controllerA'])
                self.assertEqual(success('list_control_slots'), state)

                scan = success(scan_tool, **query, access_token=TOKEN)
                inventory.assert_called_with(URL, TOKEN)
                scanned = web(action='discover', token=TOKEN, **query)
                self.assertEqual(dict(scan, scan=''), dict(scanned, scan=''))
                saved = success('save_home_assistant_slots', scan=scan['scan'], revision=scan['revision'],
                                changes={ONE: {'serial': board.serial, 'allow_agent': False}})
                self.assertEqual(web(action='list')['bindings'][0]['serial'], board.serial)

                query['revision'] = saved['revision']
                staged = success(scan_tool, **query, access_token=rotated_token)
                inventory.assert_called_with(URL, rotated_token)
                saved_scan = success(scan_tool, **query, live=False)
                self.assertFalse(saved_scan['slots'][0]['present'])
                rejected = tool(scan_tool, **query, live=False, access_token=rotated_token)
                self.assertTrue(rejected.get('error') or rejected['result'].get('isError'))
                success(scan_tool, **query)
                inventory.assert_called_with(URL, TOKEN)
                saved = success('save_home_assistant_slots', scan=staged['scan'], revision=staged['revision'], changes={})
                web(action='discover', **dict(query, revision=saved['revision']))
                inventory.assert_called_with(URL, rotated_token)

                target = {'controller_key': 'fixture-controller', 'controller_connection_id': 'fixture-link'}
                success('number_serial_controller', **target, number=1, revision=saved['revision'])
                self.assertEqual(web(action='list')['serial_controllers'][0]['number'], 1)
                args = {**target, 'serial': board.serial, 'slot': 0, 'allow_agent': False}
                self.assertIn('error', tool('bind_serial_control_slot', token=fixture.token,
                                            **args, revision=saved['revision']))
                self.assertEqual(web(action='list')['serial_bindings'], [])
                bound = success('bind_serial_control_slot', **args, revision=saved['revision'])
                state = web(action='list')
                self.assertEqual(state['serial_bindings'], [{
                    'serial': board.serial, 'controller_key': 'fixture-controller', 'slot': 0,
                    'allow_agent': False, 'fallback': True}])
                stale = tool('unbind_serial_control_slot', serial=board.serial, revision=saved['revision'])
                self.assertTrue(stale.get('error') or stale['result'].get('isError'), stale)
                self.assertEqual(web(action='list'), state)
                success('unbind_serial_control_slot', serial=board.serial, revision=bound['revision'])
                state = web(action='list')
                self.assertEqual(state['serial_bindings'], [])
                self.assertEqual(state['bindings'][0]['serial'], board.serial)

    def test_shared_terminal_handoff_uses_the_browser_session_and_rejects_stale_clients(self):
        from http.client import HTTPConnection
        from decklab_core.device_agent import BoardTools
        from decklab_core.models import Board
        from decklab_core.session_base import SessionBase

        class TestShell(SessionBase):
            def _dispose_transport(self, fd):
                pass

            def _resize(self, fd):
                pass

        class ADBShell(TestShell):
            kind = 'adb'

        with self.https_owner_gateway() as (fixture, _, rpc, base), ExitStack() as cleanup:
            device = fixture.device
            record = fixture.manager.store.bind({'serial': 'TERMINAL-FIXTURE', 'hostname': 'fixture',
                'identity_status': 'confirmed', 'serial_source': 'device-tree'}, device.by_path, device.dev)
            board = Board(record)
            fixture.manager.boards[board.serial] = board
            board.attach(device)
            grant, _ = fixture.grant_store.issue('device', device.serial)
            target = {'device': device.key, 'connection_id': device.connection_id}
            browser = {'key': device.key, 'serial': device.serial, 'connection_id': device.connection_id,
                       'client_id': 'browser-fixture', 'actor': 'web'}

            def tool(name, token=fixture.owner_token, **arguments):
                return rpc(token, 'tools/call', {'name': name, 'arguments': arguments})

            def success(name, **arguments):
                reply = tool(name, **arguments)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            for saved in ('adb99', 'ssh99'):
                fixture.manager.store.open_session(saved, device.serial, 'web', 'Previous session', '')
            status, history = api_request(fixture.url, '/api/activity', fixture.owner_token, query={
                'key': device.key, 'serial': device.serial, 'connection_id': device.connection_id,
                'session_kind': 'adb', 'limit': 20})
            self.assertEqual(status, 200, history)
            self.assertEqual([session['sid'] for session in history['sessions']], ['adb99'])
            self.assertEqual(success('get_activity', **target, session_kind='adb'), history)

            for sid, session_type in (('adb123', ADBShell), ('ssh123', TestShell), ('serial', None)):
                with self.subTest(channel=sid):
                    if session_type:
                        session = session_type(sid, '127.0.0.1', 'fixture', base)
                        device.ssh_sessions[sid] = session
                        cleanup.callback(session.close)
                        session.append_marker('shared shell output')
                        session.fd = object()
                        self.assertTrue(session.takeover('web', browser['client_id'], 0))
                        claim_route = '/api/session-takeover'
                        release_route = '/api/session-release'
                    else:
                        status, original = api_request(fixture.url, '/api/input-claim', fixture.owner_token,
                                                       payload=browser)
                        self.assertEqual(status, 200, original)
                        claim_route = '/api/input-claim'
                        release_route = '/api/input-release'

                    current = success('list_terminal_sessions', device=device.key, token=grant)
                    self.assertEqual(current['connection_id'], target['connection_id'])
                    row = next(item for item in current['sessions'] if item['sid'] == sid)
                    observed = (row['terminal_state']['control_revision'] if session_type
                                else current['serial_input_owner']['id'])
                    handoff = {**target, 'sid': sid, 'control_id': 'a' * 32, 'observed': observed}
                    self.assertIn('error', tool('manage_terminal_input', token=grant, action='claim', **handoff))
                    remote_writes = []
                    post = mcp.Client.post

                    def lose_remote_reply(client, route, **fields):
                        reply = post(client, route, **fields)
                        if route == claim_route:
                            remote_writes.append(route)
                            raise mcp.ClientError('fixture lost the accepted handoff reply')
                        return reply

                    with mock.patch.object(mcp.Client, 'post', lose_remote_reply):
                        claimed = success('manage_terminal_input', action='claim', **handoff)
                    self.assertEqual(remote_writes, [claim_route])
                    self.assertEqual(claimed['confirmation'], 'observed')
                    updated = (claimed['terminal_state']['control_revision'] if session_type
                               else claimed['input_owner']['id'])
                    if session_type:
                        read = {'device': device.key, 'sid': sid}
                        peer = success('read_terminal', **read, control_id='b' * 32)
                        self.assertIn('shared shell output', peer['data'])
                        self.assertFalse(peer['terminal_writable'])
                        self.assertTrue(success('read_terminal', **read, control_id='a' * 32)['terminal_writable'])
                        page = success('read_terminal', **read, connection_id=device.connection_id,
                                       control_id='b' * 32, mode='page', limit=4)
                        self.assertTrue(page['more'])
                        self.assertEqual((page['off'], page['head_off']), (4, peer['head_off']))
                        self.assertFalse(page['terminal_writable'])
                        dimensions = {**target, 'sid': sid, 'cols': 96, 'rows': 32}
                        with mock.patch.object(session, '_resize') as resized:
                            refused = success('resize_terminal', **dimensions, control_id='b' * 32)
                            self.assertTrue(refused['skipped'])
                            resized.assert_not_called()
                            size = success('resize_terminal', **dimensions, control_id='a' * 32)
                            self.assertEqual((size['cols'], size['rows']), (96, 32))
                            resized.assert_called_once_with(session.fd)
                        with mock.patch.object(session, '_send') as send:
                            unpinned = tool('send_input', **read, control_id='a' * 32, data='missing connection')
                            self.assertTrue(unpinned.get('error') or unpinned['result'].get('isError'), unpinned)
                            refused = tool('send_input', **target, sid=sid, control_id='b' * 32, data='wrong client')
                            self.assertTrue(refused.get('error') or refused['result'].get('isError'), refused)
                            send.assert_not_called()
                            success('send_input', **target, sid=sid, control_id='a' * 32, data='owner input')
                            send.assert_called_once_with(session.fd, b'owner input')

                        def answer(fd, frame):
                            self.assertIs(fd, session.fd)
                            self.assertIn(b'printf shared-review', frame)
                            nonce = re.search(rb'[0-9a-f]{24}__', frame)[0].decode()
                            session._append(f'\r\n__SD_AGENT_B_{nonce}\r\nshared-review\r\n__SD_AGENT_E_{nonce}:3\r\n')

                        command = {**target, 'sid': sid, 'command': 'printf shared-review', 'timeout': 2}
                        with mock.patch.object(session, '_send', side_effect=answer) as written:
                            denied = success('execute_terminal_command', **command, control_id='b' * 32)
                            self.assertEqual((denied['outcome'], denied['terminal_access']), ('not-issued', 'observe'))
                            written.assert_not_called()
                            receipt = success('execute_terminal_command', **command, control_id='a' * 32)
                            self.assertEqual((receipt['sid'], receipt['outcome'], receipt['exit_code']),
                                             (sid, 'observed', 3))
                            self.assertEqual(receipt['stdout'], 'shared-review')
                            status, visible = api_request(fixture.url, '/api/session', fixture.owner_token, query={
                                **browser, 'sid': sid, 'off': receipt['start_off'], 'wait': 0})
                            self.assertEqual(status, 200, visible)
                            self.assertIn('shared-review', visible['data'])
                            written.assert_called_once()

                            request = mcp.Client.request
                            def lose_input_reply(client, route, *args, **kwargs):
                                reply = request(client, route, *args, **kwargs)
                                if route == '/api/session-send':
                                    raise mcp.ClientError('fixture lost the input response')
                                return reply

                            with mock.patch.object(mcp.Client, 'request', lose_input_reply):
                                uncertain = success('execute_terminal_command', **command, control_id='a' * 32)
                            self.assertEqual((uncertain['sid'], uncertain['outcome']), (sid, 'unknown'))
                            self.assertEqual(uncertain['start_off'], receipt['off'])
                            self.assertEqual(written.call_count, 2)
                    else:
                        peer = success('read_terminal', token=grant, **target)
                        self.assertEqual(peer['input_owner'], claimed['input_owner'])

                    stale = tool('manage_terminal_input', action='release', **handoff)
                    self.assertTrue(stale.get('error') or stale['result'].get('isError'), stale)
                    release = dict(handoff, observed=updated)
                    wrong_client = tool('manage_terminal_input', action='release', **dict(release, control_id='b' * 32))
                    self.assertTrue(wrong_client.get('error') or wrong_client['result'].get('isError'), wrong_client)
                    returned = success('manage_terminal_input', action='release', **release)
                    if session_type:
                        state = returned['terminal_state']
                        controller = state['controller']
                        skipped = success('resize_terminal', **dict(dimensions, cols=100), control_id='a' * 32)
                        self.assertEqual((skipped['skipped'], skipped['cols']), (True, 96))
                        stale_target = {**browser, 'connection_id': 'previous-attachment',
                                        'sid': sid, 'cols': 112, 'rows': 38}
                        status, _ = api_request(fixture.url, '/api/session-resize', fixture.owner_token,
                                                payload=stale_target)
                        self.assertEqual(status, 404)
                        stale_resize = tool('resize_terminal', **dict(dimensions, connection_id='previous-attachment'),
                                            control_id='a' * 32)
                        self.assertTrue(stale_resize.get('error') or stale_resize['result'].get('isError'))
                        self.assertEqual((session.cols, session.rows), (96, 32))
                        status, resized = api_request(fixture.url, '/api/session-resize', fixture.owner_token,
                                                     payload={**browser, 'sid': sid, 'cols': 108, 'rows': 36})
                        self.assertEqual((status, resized['cols'], resized['rows']), (200, 108, 36))
                    else:
                        controller = returned['input_owner']
                        page = success('read_terminal', token=grant, **target, mode='page')
                        self.assertEqual(page['input_owner'], controller)
                    self.assertEqual(controller['client_id'], browser['client_id'])

                    collector_address = fixture.control.RequestHandlerClass.collector_socket
                    assistant = BoardTools(lambda timeout: HTTPConnection(*collector_address, timeout=timeout),
                                           device.key, device.connection_id, True, serial=device.serial)
                    assistant.command_serial = assistant.terminal_serial = device.serial
                    embedded_writes = []
                    request = assistant.command_request

                    def lose_embedded_reply(route, fields, deadline, *, read=False):
                        reply = request(route, fields, deadline, read=read)
                        if route == claim_route:
                            embedded_writes.append(route)
                            raise OSError('fixture lost the accepted handoff reply')
                        return reply

                    with mock.patch.object(assistant, 'command_request', lose_embedded_reply):
                        try:
                            embedded = assistant.call('manage_terminal_input',
                                {'session_id': sid, 'action': 'claim', 'reason': 'inspect the fixture'})
                            self.assertEqual((embedded.get('confirmation'), embedded.get('terminal_access')),
                                             ('observed', 'write'), embedded)
                            self.assertEqual(embedded_writes, [claim_route])
                            if session_type:
                                observer = success('read_terminal', device=device.key, sid=sid, control_id='b' * 32)
                                self.assertIn('shared shell output', observer['data'])
                                self.assertFalse(observer['terminal_writable'])
                        finally:
                            assistant.return_borrowed_inputs()
                    current = success('list_terminal_sessions', device=device.key)
                    if session_type:
                        row = next(item for item in current['sessions'] if item['sid'] == sid)
                        state = row['terminal_state']
                        release_fields = {'sid': sid, 'control_revision': state['control_revision']}
                        self.assertEqual(state['controller']['client_id'], browser['client_id'])
                    else:
                        owner = current['serial_input_owner']
                        release_fields = {'id': owner['id']}
                        self.assertEqual(owner['client_id'], browser['client_id'])
                    status, released = api_request(fixture.url, release_route, fixture.owner_token,
                                                   payload={**browser, **release_fields})
                    self.assertEqual(status, 200, released)

    def test_adb_recovery_uses_the_original_web_task_and_owner_authorization(self):
        from decklab_core.models import Board
        from decklab_core.results import response

        with self.https_owner_gateway() as (fixture, _, rpc, _):
            device = fixture.device
            saved = fixture.manager.store.bind({'serial': 'RECOVERY-FIXTURE', 'identity_status': 'confirmed',
                                               'serial_source': 'device-tree'}, device.by_path, device.dev)
            board = Board(saved)
            fixture.manager.boards[board.serial] = board
            board.attach(device)
            grant, _ = fixture.grant_store.issue('device', device.serial)
            store = fixture.manager.tasks.store
            attachment = {'serial': device.serial, 'connection_id': device.connection_id}
            original = store.create('adb-connect', 'web', 'browser-fixture', [attachment])
            boot = '12345678-1234-1234-1234-1234567890ab'
            arguments = {'device': device.key, 'kind': 'adb-connect', 'connection_id': device.connection_id,
                         'recover_from': original, 'control_id': 'a' * 32}

            def start(token, **fields):
                return rpc(token, 'tools/call', {'name': 'start_task', 'arguments': {**arguments, **fields}})

            denied = start(fixture.owner_token)
            self.assertTrue(denied['result']['isError'])
            self.assertIn('Omit request_id', json.dumps(start(fixture.owner_token, request_id='new-request')))
            store.update(original, state='failed', progress={
                'stages': [{'phase': 'adb-usb-transport-closed', 'endpoint': boot, 'at_ms': 1}]})
            lost = []
            post = mcp.Client.post

            def lose_response(client, route, **fields):
                reply = post(client, route, **fields)
                if route == '/api/task-start':
                    lost.append(fields['request_id'])
                    raise mcp.ClientError('fixture lost the accepted response')
                return reply

            with mock.patch('decklab_core.task_actions.DeviceActions.execute',
                            return_value=response(200, {'ok': True, 'sid': 'adb123'})) as execute:
                denied = start(grant)
                self.assertIn('Owner tools require', json.dumps(denied))
                execute.assert_not_called()
                with mock.patch.object(mcp.Client, 'post', lose_response):
                    recovered = start(fixture.owner_token)
                request_id = 'adb-recovery-' + original
                self.assertEqual(lost, [request_id])
                task = recovered['result']['structuredContent']['task']
                for _ in range(100):
                    status, readback = api_request(fixture.url, '/api/task', fixture.owner_token,
                                                   query={**attachment, 'request_id': request_id})
                    self.assertEqual(status, 200, readback)
                    if readback['task']['state'] not in ('queued', 'running'):
                        break
                    time.sleep(.025)
                self.assertEqual(readback['task']['id'], task['id'])
                self.assertEqual(readback['task']['state'], 'completed', readback)
                self.assertEqual(readback['task']['result']['sid'], 'adb123')
                execute.assert_called_once()
                self.assertEqual(execute.call_args.kwargs['recovery_boot'], boot)

    def test_mcp_terminal_open_reuses_client_identity_for_input_and_close(self):
        from decklab_core.models import Board
        from decklab_core.results import response
        from decklab_core.session_base import SessionBase
        from decklab_core.terminal_backend import control_session

        class TestShell(SessionBase):
            def _dispose_transport(self, fd):
                pass

        with self.https_owner_gateway() as (fixture, _, rpc, base), ExitStack() as cleanup:
            device = fixture.device
            saved = fixture.manager.store.bind({'serial': 'OPEN-FIXTURE', 'identity_status': 'confirmed',
                                               'serial_source': 'device-tree'}, device.by_path, device.dev)
            board = Board(saved)
            fixture.manager.boards[board.serial] = board
            board.attach(device)
            target = {'device': device.key, 'connection_id': device.connection_id}
            grant, _ = fixture.grant_store.issue('device', device.serial)
            control_id = 'c' * 32
            client_id = 'mcp-' + hashlib.sha256(control_id.encode()).hexdigest()
            password = 'fixture-ssh-password'
            creds = {'ssh_user': 'fixture-user', 'ssh_password': password}
            opened = []

            def opener(kind):
                def open_shell(manager, device, payload, actor, **kwargs):
                    sid = kind.removesuffix('-connect') + '123'
                    opened.append((sid, device.transactions.client_id, actor))
                    credentials = {field: payload[field] for field in creds if field in payload}
                    self.assertEqual(credentials, creds if kind == 'ssh-connect' else {})
                    session = TestShell(sid, '192.0.2.15', 'fixture', base)
                    session.kind = kind.removesuffix('-connect')
                    session.fd = object()
                    control_session(session, actor, device.transactions.client_id)
                    device.ssh_sessions[sid] = session
                    cleanup.callback(session.close)
                    return response(200, {'ok': True, 'sid': sid, 'serial': device.serial})
                return open_shell

            def tool(name, token=fixture.owner_token, **args):
                return rpc(token, 'tools/call', {'name': name, 'arguments': args})

            def success(name, **args):
                reply = tool(name, **args)
                self.assertIn('structuredContent', reply.get('result', {}), reply)
                return reply['result']['structuredContent']

            with mock.patch('decklab_core.actions.session_opener', side_effect=lambda kind:
                            opener(kind) if kind in ('ssh-connect', 'adb-connect') else None):
                for kind in ('ssh-connect', 'adb-connect'):
                    denied = tool('start_task', token=fixture.token, kind=kind,
                                  request_id='fixture-uart-' + kind, **target)['result']
                    self.assertTrue(denied['isError'], denied)
                    self.assertIn('board-grant-required', denied['content'][0]['text'])
                parameters = {**target, 'request_id': 'fixture-ssh-connect', **creds}
                denied = tool('start_task', token=grant, kind='ssh-connect', **parameters)
                self.assertIn('Owner tools require', json.dumps(denied))
                self.assertTrue(tool('start_task', kind='adb-connect', **parameters)['result']['isError'])
                self.assertTrue(tool('start_task', kind='ssh-connect',
                                     **dict(parameters, connection_id='other-attachment'))['result']['isError'])
                self.assertEqual(opened, [])

                post = mcp.Client.post
                lost = []

                def lose_ssh_reply(client, path, **payload):
                    response = post(client, path, **payload)
                    if path == '/api/task-start' and payload['kind'] == 'ssh-connect':
                        lost.append(payload['request_id'])
                        raise mcp.ClientError('fixture lost SSH task reply')
                    return response

                for kind in ('ssh-connect', 'adb-connect'):
                    launch = {**target, 'kind': kind, 'request_id': 'fixture-' + kind, 'control_id': control_id}
                    if kind == 'ssh-connect':
                        launch.update(creds)
                        with mock.patch.object(mcp.Client, 'post', lose_ssh_reply):
                            receipt = success('start_task', **launch)
                        self.assertEqual(lost, [launch['request_id']])
                        self.assertTrue(tool('start_task', **dict(launch, ssh_password='different'))['result']['isError'])
                    else:
                        receipt = success('start_task', **launch)
                    self.assertNotIn(password, json.dumps(receipt))
                    task_id = receipt['task']['id']
                    self.assertEqual(success('start_task', **launch)['task']['id'], task_id)
                    mismatch = tool('start_task', **dict(launch, control_id='b' * 32))
                    self.assertTrue(mismatch['result']['isError'], mismatch)
                    self.assertIn('terminal-controller-mismatch', json.dumps(mismatch))
                    for _ in range(100):
                        task = success('get_task', task_id=task_id)['task']
                        if task['state'] not in ('queued', 'running'):
                            break
                        time.sleep(.025)
                    self.assertEqual(task['state'], 'completed', task)
                    self.assertEqual(task['client_id'], client_id)
                    self.assertNotIn(password, json.dumps(task))
                    sid = task['result']['sid']
                    session = device.ssh_sessions[sid]
                    session.append_marker('original terminal')
                    latest = success('read_terminal', device=device.key, sid=sid, control_id=control_id)
                    self.assertTrue(latest['terminal_writable'])
                    other = success('read_terminal', device=device.key, sid=sid, control_id='b' * 32)
                    self.assertFalse(other['terminal_writable'])
                    with mock.patch.object(session, '_send') as send:
                        success('send_input', **target, sid=sid, control_id=control_id, data='owner input')
                        send.assert_called_once_with(session.fd, b'owner input')
                    success('close_' + session.kind, **target, sid=sid, control_id=control_id)
            self.assertEqual(opened, [('ssh123', client_id, 'web'), ('adb123', client_id, 'web')])


class McpLatencyTests(unittest.TestCase):
    """Blocking waits, compact receipts and read-only stage heuristics."""

    def adapter(self):
        return mcp.Adapter(mcp.Settings())

    def test_get_task_wait_returns_early_on_change_and_times_out_cleanly(self):
        adapter = self.adapter()
        task_id = 'a' * 24
        running = {'task': {'id': task_id, 'state': 'running', 'outcome': 'issued',
                            'progress': {'phase': 'inspection-issued'}, 'updated': 1.0}}
        changed = {'task': dict(running['task'], updated=2.0)}
        with mock.patch.object(adapter, 'client') as factory:
            factory.return_value.get.side_effect = [running, changed]
            with mock.patch.object(mcp.time, 'sleep'):
                self.assertEqual(adapter.task('board-a', task_id, wait_seconds=5), changed)
            self.assertEqual(factory.return_value.get.call_count, 2)

        with mock.patch.object(adapter, 'client') as factory:
            factory.return_value.get.return_value = running
            with mock.patch.object(mcp.time, 'sleep'), \
                    mock.patch.object(mcp.time, 'monotonic', side_effect=[0, 0, 0.1, 1.1]):
                waited = adapter.task('board-a', task_id, wait_seconds=1)
            # An unchanged task reports the timeout and the call that continues the wait.
            self.assertEqual(waited['task'], running['task'])
            self.assertTrue(waited['timed_out'])
            self.assertIn("get_task(task_id='%s'" % task_id, waited['hint'])
            self.assertEqual(factory.return_value.get.call_count, 2)
        with self.assertRaises(mcp.ClientError):
            adapter.task('board-a', task_id, wait_seconds=61)

    def test_get_flash_events_wait_returns_for_new_events_or_a_finished_task(self):
        adapter = self.adapter()
        task_id = 'a' * 24
        event = {'event': 'sequence-step', 'step': 1, 'step_kind': 'command',
                 'status': 'completed', 'command': 'continue', 'reply': 'OKAY', 'step_elapsed_ms': 9}
        empty = {'events': [], 'next_after': 0}
        page = {'events': [event], 'next_after': 1}
        with mock.patch.object(adapter, 'client') as factory:
            client = factory.return_value
            client.request.side_effect = [empty, page]
            client.get.return_value = {'task': {'id': task_id, 'state': 'running'}}
            with mock.patch.object(mcp.time, 'sleep'):
                self.assertEqual(adapter.flash_events(None, task_id, wait_seconds=5), page)
            self.assertEqual(client.request.call_count, 2)

        with mock.patch.object(adapter, 'client') as factory:
            client = factory.return_value
            client.request.return_value = empty
            client.get.return_value = {'task': {'id': task_id, 'state': 'completed'}}
            self.assertEqual(adapter.flash_events(None, task_id, wait_seconds=5), empty)
            self.assertEqual(client.request.call_count, 1)

    def test_get_task_until_terminal_waits_through_intermediate_states(self):
        adapter = self.adapter()
        task_id = 'a' * 24
        acknowledged = {'task': {'id': task_id, 'state': 'running', 'outcome': 'acknowledged',
                                 'progress': {'phase': 'board-controller-acknowledged'}, 'updated': 1.0}}
        checking = {'task': dict(acknowledged['task'], progress={'phase': 'checking-usb-identity'}, updated=2.0)}
        done = {'task': dict(acknowledged['task'], state='completed', outcome='observed', updated=3.0)}
        with mock.patch.object(adapter, 'client') as factory:
            factory.return_value.get.side_effect = [acknowledged, checking, done]
            with mock.patch.object(mcp.time, 'sleep'):
                self.assertEqual(adapter.task('board-a', task_id, wait_seconds=30, until='terminal'), done)
        with mock.patch.object(adapter, 'client') as factory:
            factory.return_value.get.side_effect = [acknowledged, checking, done]
            with mock.patch.object(mcp.time, 'sleep'):
                self.assertEqual(adapter.task('board-a', task_id, wait_seconds=30), checking,
                                 'the default still returns on the first change')
        with self.assertRaises(mcp.ClientError):
            adapter.task('board-a', task_id, wait_seconds=1, until='forever')

    def test_reboot_to_bootrom_waits_for_the_terminal_receipt_and_reuses_request_id(self):
        adapter = self.adapter()
        hardware = {'connection_id': 'conn-1', 'wiring': {'revision': 'c' * 64}}
        target = {'target_id': 'b' * 24, 'target_generation': 'd' * 24, 'serial': 'SERIAL-1'}
        base = {'id': 'e' * 24, 'kind': 'hardware-enter-download', 'request_id': 'reboot-request'}
        acknowledged = {'task': dict(base, state='running', outcome='acknowledged', updated=1.0,
                                     progress={'phase': 'board-controller-acknowledged'})}
        checking = {'task': dict(acknowledged['task'], updated=2.0, progress={'phase': 'checking-usb-identity'})}
        evidence = {'source': 'board-binding', 'verified': False, 'serial': target['serial']}
        completed = {'task': dict(base, state='completed', outcome='observed', updated=3.0,
                                  result={'flash_target': target, 'serial_evidence': evidence,
                                          'control': {'observation': 'usb-identity-verified'}})}
        not_found = mcp.ClientError('task not found', status=404)

        def collector(*receipts):
            factory = mock.patch.object(adapter, 'client')
            client = factory.start().return_value
            self.addCleanup(factory.stop)
            client.task_by_request.side_effect = list(receipts)
            return client

        with mock.patch.object(adapter.board_information, 'hardware', return_value=hardware), \
                mock.patch.object(adapter, 'start_task', return_value=acknowledged) as start, \
                mock.patch.object(adapter, 'board_stage', return_value={'stage': 'bootrom'}), \
                mock.patch.object(mcp.time, 'sleep'):
            client = collector(not_found, acknowledged, checking, completed)
            reply = adapter.reboot_to_bootrom('board-a', 'reboot-request', wait_seconds=30)
            self.assertEqual(client.task_by_request.call_count, 4)
        self.assertTrue(reply['ok'], reply)
        self.assertEqual((reply['state'], reply['outcome']), ('completed', 'observed'))
        self.assertEqual(reply['flash_target'], target)
        self.assertEqual(reply['serial_evidence'], evidence)
        self.assertEqual(adapter._compact_task(completed)['result']['serial_evidence'], evidence)
        self.assertEqual(reply['stage'], 'bootrom')
        self.assertEqual((reply['error'], reply['download_error'], reply['timed_out']), ('', '', False))
        self.assertEqual(start.call_args.kwargs['kind'], 'hardware-enter-download')
        self.assertTrue(start.call_args.kwargs['resolve_flash_target'])
        self.assertEqual(start.call_args.kwargs['wiring_revision'], 'c' * 64)

        with mock.patch.object(adapter.board_information, 'hardware', return_value=hardware), \
                mock.patch.object(adapter, 'start_task') as start, \
                mock.patch.object(adapter, 'board_stage', return_value={'stage': 'bootrom'}), \
                mock.patch.object(mcp.time, 'sleep'):
            collector(checking, checking, completed)
            self.assertEqual(adapter.reboot_to_bootrom('board-a', 'reboot-request')['flash_target'], target)
            start.assert_not_called()

        with mock.patch.object(adapter.board_information, 'hardware', return_value=hardware), \
                mock.patch.object(adapter, 'start_task') as start, \
                mock.patch.object(adapter, 'board_stage', return_value={'stage': 'spl'}), \
                mock.patch.object(mcp.time, 'sleep'), \
                mock.patch.object(mcp.time, 'monotonic', side_effect=[0, 0, 0, 0, 0.5, 2, 2]):
            collector(checking, checking, checking)
            reply = adapter.reboot_to_bootrom('board-a', 'reboot-request', wait_seconds=1)
        self.assertFalse(reply['ok'])
        self.assertTrue(reply['timed_out'])
        self.assertIn('request_id', reply['error'])

        failed = {'task': {'id': 'f' * 24, 'kind': 'hardware-enter-download', 'state': 'failed',
                           'outcome': 'acknowledged', 'error': 'download controller acknowledged; '
                           'USB observation did not complete: target is held',
                           'result': {'download_error': 'target is held'}}}
        with mock.patch.object(adapter.board_information, 'hardware', return_value=hardware), \
                mock.patch.object(adapter, 'start_task', return_value=failed), \
                mock.patch.object(adapter, 'board_stage', return_value={'stage': 'unknown'}):
            collector(not_found, failed)
            reply = adapter.reboot_to_bootrom('board-a', 'reboot-failed')
        self.assertFalse(reply['ok'])
        self.assertEqual(reply['download_error'], 'target is held')
        self.assertIn('target is held', reply['error'])
        self.assertIsNone(reply['flash_target'])

    def test_run_fastboot_sequence_wait_returns_compact_steps_and_storage_writes(self):
        adapter = self.adapter()
        target = mcp.FlashTarget(target_id='a' * 24, target_generation='b' * 24)
        task_id = 'c' * 24
        receipt = {'task': {'id': task_id, 'state': 'running'}}
        script = 'fastboot stage FSBL.bin\nfastboot continue\nwait-usb 1001 k3 20'
        running = {'task': {'id': task_id, 'state': 'running', 'flash': {
            'fastboot_sequence': {'script': script}}}}
        done = {'task': {'id': task_id, 'state': 'completed', 'outcome': 'observed',
                         'result': {'steps_completed': 2}, 'flash': {
                             'fastboot_sequence': {'script': script}}}}
        first = {'events': [{'event': 'sequence-step', 'step': 1, 'step_kind': 'command',
                             'status': 'completed', 'command': 'continue', 'reply': 'OKAY',
                             'step_elapsed_ms': 9}], 'next_after': 4}
        second = {'events': [{'event': 'sequence-step', 'step': 2, 'step_kind': 'wait-usb',
                              'status': 'completed', 'expected': {'product_id': 4097,
                              'version_ic': 'k3', 'seconds': 20}, 'step_elapsed_ms': 6788}],
                  'next_after': 7}
        # The second step is only readable after the final receipt: the wait
        # must drain the remaining event pages instead of stopping at the end.
        with mock.patch.object(adapter, '_submit_usb_operation', return_value=receipt), \
                mock.patch.object(adapter, 'flash_events', side_effect=[
                    first, {'events': [], 'next_after': 4}, second, {'events': [], 'next_after': 7}]) as events, \
                mock.patch.object(adapter, 'task', side_effect=[running, done]), \
                mock.patch.object(mcp.time, 'sleep'):
            reply = adapter.run_fastboot_sequence(target, 'd' * 24, 'e' * 64,
                                                  'sequence-request', wait_seconds=10)
        self.assertEqual([call.kwargs['after'] for call in events.call_args_list], [0, 4, 4, 7])
        self.assertTrue(reply['ok'])
        self.assertEqual((reply['state'], reply['outcome']), ('completed', 'observed'))
        self.assertEqual([step['step'] for step in reply['steps']], [1, 2])
        self.assertEqual(reply['steps'][0]['command'], 'continue')
        self.assertEqual(reply['steps'][0]['elapsed_ms'], 9)
        self.assertEqual(reply['steps'][1]['operation'], 'wait-usb')
        self.assertEqual(reply['steps'][1]['expected']['version_ic'], 'k3')
        self.assertEqual(reply['storage_writes'], 'none')
        self.assertFalse(reply['timed_out'])

    def test_failed_sequence_wait_and_compact_task_keep_persisted_failure(self):
        adapter = self.adapter()
        target = mcp.FlashTarget(target_id='a' * 24, target_generation='b' * 24)
        flash = {'serial_evidence': {'source': 'board-binding', 'verified': False},
                 'write_result': 'not-started', 'storage_writes': 'none',
                 'failure': {'step': 1, 'error': 'FAIL: Variable not implemented'}}
        record = {'task': {'id': 'c' * 24, 'state': 'failed', 'outcome': 'not-issued', 'flash': flash}}
        with mock.patch.object(adapter, '_submit_usb_operation', return_value=record), \
                mock.patch.object(adapter, 'flash_events', return_value={'events': []}), \
                mock.patch.object(adapter, 'task', return_value=record):
            reply = adapter.run_fastboot_sequence(target, 'd' * 24, 'e' * 64, 'sequence-request', wait_seconds=10)
        for key, value in flash.items():
            self.assertEqual(reply[key], value)
            self.assertEqual(adapter._compact_task(record)['result'][key], value)

    def fake_clock(self):
        """A monotonic clock that only advances when the code under test waits."""
        now = [0.0]
        patches = (mock.patch.object(mcp.time, 'monotonic', side_effect=lambda: now[0]),
                   mock.patch.object(mcp.time, 'sleep', side_effect=lambda seconds: now.__setitem__(0, now[0] + seconds)))
        for patch in patches:
            patch.start()
            self.addCleanup(patch.stop)
        return now

    def test_waiting_tools_return_within_the_call_budget_with_a_continue_hint(self):
        adapter = self.adapter()
        budget = mcp.WAIT_CALL_BUDGET_SECONDS
        self.assertLess(budget + 5, 60)
        target = mcp.FlashTarget(target_id='a' * 24, target_generation='b' * 24)
        task_id = 'c' * 24
        running = {'task': {'id': task_id, 'state': 'running', 'updated': 1.0}}
        now = self.fake_clock()

        def submit(*args, **kwargs):
            now[0] += 1  # submission round trip
            return running

        def events(*args, wait_seconds=0, **kwargs):
            now[0] += wait_seconds or .05  # the collector holds the poll open
            return {'events': [], 'next_after': 0}

        # A 60 s sequence wait on a 67 s run must not reach the client's 60 s limit.
        with mock.patch.object(adapter, '_submit_usb_operation', side_effect=submit), \
                mock.patch.object(adapter, 'flash_events', side_effect=events), \
                mock.patch.object(adapter, 'task', return_value=running):
            reply = adapter.run_fastboot_sequence(target, 'd' * 24, 'e' * 64, 'sequence-request', wait_seconds=60)
        self.assertLessEqual(now[0], budget)
        self.assertLessEqual(reply['elapsed_s'], budget)
        self.assertTrue(reply['timed_out'])
        self.assertEqual(reply['state'], 'running')
        self.assertIn(f"get_task(task_id='{task_id}', until='terminal'", reply['hint'])
        self.assertNotIn('waiting', reply)

        # A run still in a wait-usb step says so: the board stays held while
        # DeckLab waits, which an Agent read as a hung task.
        wait_step = {'event': 'sequence-step', 'step': 8, 'step_kind': 'wait-usb', 'status': 'running',
                     'expected': {'product_id': 4097, 'seconds': 60, 'stages': ['uboot']}}
        pages = [{'events': [wait_step], 'next_after': 1}]

        def waiting_events(*args, wait_seconds=0, **kwargs):
            now[0] += wait_seconds or .05
            return pages.pop(0) if pages else {'events': [], 'next_after': 1}
        now[0] = 0.0
        with mock.patch.object(adapter, '_submit_usb_operation', side_effect=submit), \
                mock.patch.object(adapter, 'flash_events', side_effect=waiting_events), \
                mock.patch.object(adapter, 'task', return_value=running):
            reply = adapter.run_fastboot_sequence(target, 'd' * 24, 'e' * 64, 'sequence-request', wait_seconds=60)
        self.assertEqual({key: reply['waiting'][key] for key in ('step', 'stages', 'timeout_s')},
                         {'step': 8, 'stages': ['uboot'], 'timeout_s': 60})

        now[0] = 0.0
        with mock.patch.object(adapter, 'client') as factory:
            factory.return_value.get.return_value = running
            waited = adapter.task('board-a', task_id, wait_seconds=60, until='terminal')
        self.assertLessEqual(now[0], budget + mcp.TASK_POLL_INTERVAL)
        self.assertTrue(waited['timed_out'])
        self.assertIn("until='terminal'", waited['hint'])
        self.assertEqual(waited['task'], running['task'])
        with mock.patch.object(adapter, 'client') as factory:
            factory.return_value.get.return_value = running
            self.assertNotIn('hint', adapter.task('board-a', task_id), 'no wait, no hint')

        # reboot_to_bootrom keeps its preamble and the final stage read inside the budget.
        now[0] = 0.0
        hardware = {'connection_id': 'conn-1', 'wiring': {'revision': 'c' * 64}}

        def slow_hardware(*args, **kwargs):
            now[0] += 10
            return hardware

        acknowledged = {'task': {'id': task_id, 'kind': 'hardware-enter-download', 'state': 'running',
                                 'request_id': 'reboot-request', 'updated': 1.0}}
        with mock.patch.object(adapter.board_information, 'hardware', side_effect=slow_hardware), \
                mock.patch.object(adapter, 'board_stage', return_value={'stage': 'spl'}), \
                mock.patch.object(adapter, 'client') as factory:
            factory.return_value.task_by_request.return_value = acknowledged
            reply = adapter.reboot_to_bootrom('board-a', 'reboot-request', wait_seconds=60)
        self.assertLessEqual(now[0], budget)
        self.assertTrue(reply['timed_out'])
        self.assertIn("device='board-a', request_id='reboot-request'", reply['hint'])

        now[0] = 0.0
        with mock.patch.object(adapter, 'client') as factory:
            factory.return_value.request.return_value = {'events': []}
            factory.return_value.get.return_value = running
            adapter.flash_events(None, task_id, wait_seconds=60)
        self.assertLessEqual(now[0], budget + mcp.TASK_POLL_INTERVAL)

    def test_reboot_to_bootrom_target_is_accepted_unchanged_and_its_serial_is_checked(self):
        registry = ToolRegistry(self.adapter())
        for name in ('run_fastboot_sequence', 'probe_flash_target'):
            schema = next(tool for tool in registry.tools if tool['name'] == name)['inputSchema']
            target = schema['$defs']['FlashTarget']
            self.assertFalse(target['additionalProperties'])
            self.assertIn('serial', target['properties'], name)

        adapter = self.adapter()
        copied = {'target_id': 'a' * 24, 'target_generation': 'b' * 24, 'serial': 'SERIAL-1'}
        target = mcp.FlashTarget(**copied)
        with mock.patch.object(adapter, 'client') as factory:
            client = factory.return_value
            client.request.return_value = {'board_serial': 'SERIAL-1'}
            _, scope = adapter.flash_client(target)
        self.assertEqual(scope, {'target_id': 'a' * 24, 'target_generation': 'b' * 24})
        self.assertEqual(client.request.call_args.kwargs['query'], scope)
        for board in ('SERIAL-2', None):
            with mock.patch.object(adapter, 'client') as factory:
                factory.return_value.request.return_value = {'board_serial': board}
                with self.assertRaises(mcp.ClientError) as raised:
                    adapter.flash_client(target)
            self.assertEqual(raised.exception.code, 'usb-target-serial-mismatch')
        with mock.patch.object(adapter, 'client') as factory:
            factory.return_value.serial = 'SERIAL-1'
            factory.return_value.key = 'board-a'
            self.assertEqual(adapter.flash_client(mcp.FlashTarget(device='board-a', serial='SERIAL-1'))[1],
                             {'key': 'board-a', 'serial': 'SERIAL-1'})
            with self.assertRaises(mcp.ClientError):
                adapter.flash_client(mcp.FlashTarget(device='board-a', serial='SERIAL-2'))
        # Without serial, the existing target form makes no extra request.
        with mock.patch.object(adapter, 'client') as factory:
            adapter.flash_client(mcp.FlashTarget(target_id='a' * 24, target_generation='b' * 24))
            factory.return_value.request.assert_not_called()
        # Reading a submitted task keeps working after wait-usb moved it to a
        # new generation: the copied target's own generation no longer names
        # the board, and the task does.
        with mock.patch.object(adapter, 'client') as factory:
            factory.return_value.request.return_value = {'events': []}
            adapter.flash_events(target, 'c' * 24)
            routes = [call.args[0] for call in factory.return_value.request.call_args_list]
        self.assertEqual(routes, ['/api/flash-events'])

    def test_compact_get_task_keeps_agent_fields_and_flags_ram_only_sequences(self):
        adapter = self.adapter()
        task_id = 'a' * 24
        record = {'task': {
            'id': task_id, 'kind': 'flash-inspect', 'state': 'completed', 'outcome': 'observed',
            'error': '', 'request_id': 'sequence-request', 'updated': 12.5,
            'progress': {'phase': 'inspection-completed'},
            'result': {'flash_target': {'target_id': 'b' * 24, 'target_generation': 'c' * 24,
                                         'serial': 'SERIAL-1'},
                       'steps_completed': 2, 'control': {'observation': 'usb-identity-verified'}},
            'flash': {'fastboot_sequence': {'script': 'fastboot stage a\nfastboot continue'}}}}
        with mock.patch.object(adapter, 'client') as factory:
            factory.return_value.get.return_value = record
            compact = adapter.task('board-a', task_id, compact=True)
        self.assertEqual(compact['id'], task_id)
        self.assertEqual(compact['phase'], 'inspection-completed')
        self.assertEqual(compact['result']['steps_completed'], 2)
        self.assertEqual(compact['result']['control']['observation'], 'usb-identity-verified')
        self.assertEqual(compact['result']['storage_writes'], 'none')
        self.assertNotIn('progress', compact)

    def test_live_log_preview_tail_and_grep_filters(self):
        adapter = self.adapter()
        client = mock.Mock()
        client.get.return_value = {'file': 'serial.log', 'end': 3, 'lines': [
            {'text': 'ROM: usb download handler', 'off': 0},
            {'text': 'U-Boot SPL 2022.10-decklab-ram', 'off': 25},
            {'text': 'DDR training consume 5600ms', 'off': 55},
        ]}
        with mock.patch.object(adapter.archives, 'client', return_value=client):
            tail = adapter.archives.live_log_preview('board-a', tail_lines=2)
        self.assertEqual([row['text'] for row in tail['lines']],
                         ['U-Boot SPL 2022.10-decklab-ram', 'DDR training consume 5600ms'])
        self.assertEqual(tail['filtered']['returned'], 2)
        with mock.patch.object(adapter.archives, 'client', return_value=client):
            grepped = adapter.archives.live_log_preview('board-a', grep='SPL|ddr')
            self.assertEqual([row['off'] for row in grepped['lines']], [25, 55])
            literal = adapter.archives.live_log_preview('board-a', grep='SPL 2022.10-decklab-ram')
            self.assertEqual(len(literal['lines']), 1)
            # Patterns are literal, so a backtracking expression is just text.
            self.assertEqual(adapter.archives.live_log_preview('board-a', grep='(a+)+$')['lines'], [])
            self.assertEqual(len(adapter.archives.live_log_preview('board-a', grep='ROM|DDR', tail_lines=1)['lines']), 1)
        for bad in ({'grep': 'x' * 201}, {'grep': '||'}, {'tail_lines': 2001}):
            with self.assertRaises(mcp.ClientError):
                adapter.archives.live_log_preview('board-a', **bad)

    def test_parameter_scope_and_verification_errors_name_the_working_path(self):
        adapter = self.adapter()
        with self.assertRaisesRegex(mcp.ClientError, 'only apply to hardware-'):
            adapter.start_task('board-a', 'identify', wiring_revision='a' * 64)

        from decklab_core.flash_tasks import FlashActions
        from decklab_core.tasks import TaskError
        actions = FlashActions(SimpleNamespace(store=None))
        discovery = mock.Mock(registry_owner=None)
        discovery.probe.side_effect = TaskError('unidentified USB targets require the web owner', 403)
        with mock.patch('decklab_core.flash_tasks._discovery', return_value=discovery):
            result = actions.probe({}, actor='maintainer')
        self.assertEqual(result.status, 403)
        self.assertEqual(result.payload['code'], 'usb-target-verification-required')
        self.assertIn('reboot_to_bootrom(device, request_id)', result.payload['error'])
        self.assertIn('list_flash_targets', result.payload['error'])

    def test_get_board_stage_uses_usb_first_and_ignores_fastboot_noise(self):
        adapter = self.adapter()
        client = mock.Mock(serial='SERIAL-1')

        def stage(modes, log):
            targets = [{'serial': 'SERIAL-1', 'present': True, 'mode': mode, 'target_id': 'a' * 24,
                        'usb': {'port_path': [3, 4, 1]}} for mode in modes]
            lines = [{'text': '2026-12-10 13:38:%02d  %s' % (index % 60, text)}
                     for index, text in enumerate(log.strip('\n').split('\n'))]
            with mock.patch.object(adapter, 'client', return_value=client), \
                    mock.patch.object(adapter, 'flash_targets', return_value={'targets': targets}), \
                    mock.patch.object(adapter.archives, 'live_log_preview',
                                      return_value={'file': 'serial.log', 'lines': lines}):
                return adapter.board_stage('board-a')

        bootrom = """
sys: 0x10001200
bm:2
usb_init : enter 3296,3072
ROM: usb download handler
setup= 0x1000680 0x400000,
"""
        bootrom_getvar = bootrom + """
fastboot_handle_command: version-bootloader
WARNING: unknown variable: version-bootloader
usb_tx_bytes : start len[28]
"""
        spl = bootrom_getvar + """
fastboot_handle_command: continue
U-Boot SPL 2022.10-decklab-ram (Nov 20 2026 - 03:27:08 +0000)
LPDDR5 total size: 32 GB, data rate: 6400 MT/s
"""
        uboot = spl + """
DDR training consume 5609ms
U-Boot 2022.10-seriald-ram (Nov 20 2026 - 03:27:08 +0000)
fastboot_handle_command: getvar:version-bootloader
"""
        linux = uboot + """
Starting kernel ...
[    0.000000] Linux version 6.6.63 (builder@example.test) #1 SMP
bianbu login: """
        # BootROM answering getvar for a U-Boot variable is not U-Boot.
        result = stage(['bootrom'], bootrom_getvar)
        self.assertEqual((result['stage'], result['basis']), ('bootrom', 'usb+serial-log'))
        self.assertIn('ROM: usb download handler', result['evidence']['serial_last_marker']['text'])
        # A hung SPL leaves the old BootROM enumeration on the host.
        result = stage(['bootrom'], spl)
        self.assertEqual((result['stage'], result['basis']), ('spl', 'serial-log'))
        # The left-behind enumeration is reported as stale, not as the USB stage.
        self.assertIsNone(result['evidence']['usb_stage'])
        self.assertEqual(result['evidence']['stale_usb_stage'], 'bootrom')
        self.assertTrue(all(row['stale'] for row in result['evidence']['usb_targets']))
        current = stage(['bootrom'], bootrom_getvar)['evidence']
        self.assertEqual(current['usb_stage'], 'bootrom')
        self.assertNotIn('stale_usb_stage', current)
        self.assertNotIn('stale', current['usb_targets'][0])
        self.assertEqual(stage(['loader'], spl)['stage'], 'spl')
        self.assertEqual(stage(['loader'], uboot)['stage'], 'uboot-download')
        self.assertEqual(stage([], linux)['stage'], 'linux')
        self.assertEqual(stage([], linux)['basis'], 'serial-log')
        # Back in BootROM after Linux: the newest banner is BootROM's.
        self.assertEqual(stage(['bootrom'], linux + '\n' + bootrom_getvar)['stage'], 'bootrom')
        # Without a transition in the window, the console may be stale; USB decides.
        result = stage(['bootrom'], 'bianbu login: ')
        self.assertEqual((result['stage'], result['basis']), ('bootrom', 'usb'))
        self.assertEqual(stage(['loader'], 'fastboot_handle_command: getvar:version')['stage'], 'uboot-download')
        unknown = stage([], 'fastboot_handle_command: getvar:version-bootloader')
        self.assertEqual((unknown['stage'], unknown['basis']), ('unknown', 'none'))
        self.assertTrue(unknown['heuristic'])

    def test_storage_write_classifier_and_maintainer_permissions(self):
        from decklab_core.native_flash_sequence import sequence_storage_writes

        self.assertEqual(sequence_storage_writes('fastboot stage a\nfastboot continue'), 'none')
        self.assertEqual(sequence_storage_writes('fastboot getvar version-IC\nwait-usb 1001 k3 20'), 'none')
        self.assertEqual(sequence_storage_writes('fastboot flash boot boot.img'), 'possible')
        self.assertEqual(sequence_storage_writes('fastboot erase misc'), 'possible')
        self.assertEqual(sequence_storage_writes('fastboot oem speed:super-speed'), 'possible')
        self.assertEqual(sequence_storage_writes('fastboot frobnicate'), 'unknown')

        from decklab_core.collaboration import (MAINTAIN_TOOLS, MAINTAINER_FLASH_TOOLS,
                                                OBSERVE_TOOLS, OPERATE_TOOLS)
        self.assertIn('reboot_to_bootrom', MAINTAINER_FLASH_TOOLS)
        self.assertIn('reboot_to_bootrom', MAINTAIN_TOOLS)
        self.assertIn('get_board_stage', MAINTAIN_TOOLS)
        self.assertNotIn('reboot_to_bootrom', OBSERVE_TOOLS)
        self.assertNotIn('reboot_to_bootrom', OPERATE_TOOLS)
        self.assertNotIn('get_board_stage', OBSERVE_TOOLS)
        self.assertNotIn('get_board_stage', OPERATE_TOOLS)
        for scope in ('connection:maintainer', 'device:operator', 'all:operator'):
            self.assertIn('reboot_to_bootrom', mcp.tool_exclusions(scope), scope)
        self.assertNotIn('reboot_to_bootrom', mcp.tool_exclusions('device:maintainer'))
        self.assertNotIn('get_board_stage', mcp.tool_exclusions('device:maintainer'))
        self.assertIn('get_board_stage', mcp.IDENTIFIED_BOARD_TOOLS)
        self.assertIn('reboot_to_bootrom', mcp.IDENTIFIED_BOARD_TOOLS)

    def test_list_devices_filters_one_board_and_compacts_without_changing_the_default(self):
        adapter = self.adapter()
        rows = [{'key': 'board-a', 'serial': 'SERIAL-A', 'label': 'slot 1', 'connection_id': 'conn-a',
                 'state': 'online', 'alive': True, 'recent_output': ['x' * 2000], 'capture_events': [{}] * 50,
                 'by_path': 'usb-0:1.1', 'port_alias': 'A1', 'port_addressable': True,
                 'links': {'serial': {'state': 'ok', 'capabilities': ['read'], 'label': 'serial'}}},
                {'key': 'board-b', 'serial': 'SERIAL-B', 'connection_id': 'conn-b', 'state': 'offline'}]
        listing = {'devices': rows, 'by_path': '/dev/serial/by-path', 'server_time': 5.0}
        with mock.patch.object(adapter, 'client') as factory:
            factory.return_value.request.return_value = listing
            self.assertIs(adapter.devices(), listing)
            self.assertEqual(adapter.devices(device='SERIAL-B')['devices'], [rows[1]])
            self.assertEqual(adapter.devices(device='port:a1')['devices'], [rows[0]])
            self.assertEqual(adapter.devices(device='conn-a')['by_path'], '/dev/serial/by-path')
            compact = adapter.devices(device='board-a', compact=True)
            self.assertEqual(adapter.devices(device='missing')['devices'], [])
        self.assertEqual(compact, {'server_time': 5.0, 'devices': [{
            'key': 'board-a', 'serial': 'SERIAL-A', 'label': 'slot 1', 'connection_id': 'conn-a',
            'state': 'online', 'alive': True, 'port_alias': 'A1', 'port_addressable': True,
            'links': {'serial': 'ok'}}]})

    def test_new_tools_and_wait_arguments_are_registered(self):
        adapter = self.adapter()
        registry = ToolRegistry(adapter)
        names = {tool['name'] for tool in registry.tools}
        self.assertTrue({'reboot_to_bootrom', 'get_board_stage'} <= names)
        get_task = next(tool for tool in registry.tools if tool['name'] == 'get_task')
        self.assertIn('wait_seconds', get_task['inputSchema']['properties'])
        self.assertIn('compact', get_task['inputSchema']['properties'])
        events = next(tool for tool in registry.tools if tool['name'] == 'get_flash_events')
        self.assertIn('wait_seconds', events['inputSchema']['properties'])
        preview = next(tool for tool in registry.tools if tool['name'] == 'read_live_log_preview')
        self.assertTrue({'tail_lines', 'grep'} <= set(preview['inputSchema']['properties']))
        self.assertIn('until', get_task['inputSchema']['properties'])
        devices = next(tool for tool in registry.tools if tool['name'] == 'list_devices')
        self.assertTrue({'device', 'compact'} <= set(devices['inputSchema']['properties']))
        reboot = next(tool for tool in registry.tools if tool['name'] == 'reboot_to_bootrom')
        self.assertTrue(reboot['description'].startswith('Reset the board into USB BootROM download mode'))
        for name in ('start_task', 'run_fastboot_sequence', 'list_flash_targets', 'probe_flash_target',
                     'flash_capabilities'):
            tool = next(tool for tool in registry.tools if tool['name'] == name)
            self.assertIn('reboot_to_bootrom(device, request_id)', tool['description'], name)


if __name__ == '__main__':
    unittest.main()

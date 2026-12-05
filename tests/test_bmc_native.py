"""Exercise the built-in BMC provider through the compiled station gateway."""
import asyncio
import base64
from contextlib import ExitStack, closing
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

from decklab_core import adb_native
from decklab_core.board_control import BmcAction, control_actions
from decklab_core.board_ownership import ownership_for
from decklab_core.devices import Manager
from decklab_core.hardware import HardwareBook
from decklab_core.models import Board
from decklab_core.storage import Store
from decklab_core.task_actions import TaskActions
from decklab_core.tasks import TaskCancelled, TaskError
from decklab_core.transactions import TransactionError
from decklab_mcp import MCPServer
from test_connection_access import api_request, protected_connection
import test_board_control


ROOT = Path(__file__).resolve().parents[1]
CERTIFICATE = ROOT / 'tests/fixtures/backend-tls/certificate.pem'
LEGACY = BmcAction._legacy


@unittest.skipUnless(shutil.which('go'), 'requires the Go station gateway build')
class NativeBmcTests(test_board_control.BoardControlTests):
    @classmethod
    def setUpClass(cls):
        directory = tempfile.TemporaryDirectory()
        cls.addClassCleanup(directory.cleanup)
        cls.gateway = Path(directory.name) / ('decklab-mcp-gateway.exe' if os.name == 'nt' else 'decklab-mcp-gateway')
        subprocess.run(['go', 'build', '-trimpath', '-mod=readonly', '-modfile=registry-slice.mod',
                        '-tags', 'decklab_registry_slice', '-o', str(cls.gateway), '.'],
                       cwd=ROOT / 'native/mcp-gateway', check=True)

    def setUp(self):
        super().setUp()
        worker = self.worker = adb_native.StationAdbWorker()
        self.addCleanup(worker.close)
        stack = ExitStack()
        self.addCleanup(stack.close)
        stack.enter_context(patch.object(adb_native, '_worker', worker))
        stack.enter_context(patch('decklab_core.bmc_native.bundled_gateway', return_value=self.gateway))
        stack.enter_context(patch.object(BmcAction, '_legacy', side_effect=AssertionError('legacy BMC was invoked')))

    def action(self, origin, name='reset', **overrides):
        return control_actions(dict(self.config, url=origin, **overrides))[name]

    def test_observation_is_read_only_and_accessible_for_the_configured_board(self):
        serial = 'FIXTURE-BOARD'
        with test_board_control.bmc_fixture() as (origin, bmc), protected_connection() as fixture:
            manager = fixture.manager
            manager.hardware = HardwareBook({'boards': {serial: {
                'control': dict(self.config, url=origin)}}})
            target = manager.hardware.management_targets[serial]
            manager._poll_management_target(serial, target)
            self.assertNotIn(serial, manager.boards, 'observation must not register a board')
            observation = manager.management_status[serial]
            self.assertEqual({k: v for k, v in observation.items() if k != 'checked_at'}, {
                'provider': 'bmc', 'reachable': True, 'identity_verified': True, 'availability': 'offline'})
            basic = 'Basic ' + base64.b64encode(b'tester:private-password').decode()
            self.assertEqual(bmc['requests'], [('/api/v1/devices/name/test-board-b', None, basic)])

            board = Board(manager.board_registry.bind({'serial': serial, 'identity_status': 'confirmed'},
                                                       '', '', label='bmc-fixture'))
            manager.boards[serial] = board
            device = manager.resolve(board.label)
            snapshot = device.snapshot()
            self.assertFalse(snapshot['alive'])
            self.assertNotIn('management', snapshot, 'auth success must not feed station/fleet availability')
            self.assertEqual(snapshot['management_observation'], observation)

            scope = {'key': device.key, 'connection_id': device.connection_id}
            status, payload = api_request(fixture.url, '/api/hardware', fixture.owner_token, query=scope)
            self.assertEqual(status, 200)
            self.assertEqual(payload['management'], observation)
            self.assertEqual(payload['providers']['reset'], 'bmc')
            self.assertEqual(api_request(fixture.url, '/api/hardware', fixture.token, query=scope)[0], 404)

            token, _ = fixture.grant_store.issue('device', serial=serial)
            status, payload = api_request(fixture.url, '/api/hardware', token, query=scope)
            self.assertEqual(status, 200)
            self.assertEqual(payload['management'], observation)
            self.assertEqual(payload['actions'], [], 'read access must not enable BMC mutations')
            if MCPServer is not None:
                from mcp_http_client import mcp_client

                async def check():
                    async with mcp_client(fixture.url, token) as client:
                        result = await client.call_tool('hardware_actions', {'device': device.key})
                        self.assertFalse(result.is_error, repr(result))
                        self.assertEqual(result.structured_content['management'], observation)
                        self.assertEqual(result.structured_content['actions'], [])
                        other = await client.call_tool('hardware_actions', {'device': fixture.device.key})
                        self.assertTrue(other.is_error, repr(other))

                asyncio.run(check())
            self.assertEqual(len(bmc['requests']), 1, 'Web and MCP must read the cache')

            bmc.update(mapping=46, availability='online')
            manager._poll_management_target(serial, target)
            changed = manager.management_status[serial]
            self.assertEqual({k: v for k, v in changed.items() if k != 'checked_at'}, {
                'provider': 'bmc', 'reachable': True, 'identity_verified': False, 'availability': 'unknown'})
            self.assertEqual(bmc['requests'], [('/api/v1/devices/name/test-board-b', None, basic)] * 2)

    def test_observation_only_registers_one_verified_board_and_exposes_no_control(self):
        serial = 'FIXTURE-BOARD'
        with test_board_control.bmc_fixture() as (origin, bmc), protected_connection() as fixture:
            manager = fixture.manager
            manager.hardware = HardwareBook({'boards': {serial: {
                'control': dict(self.config, url=origin, observe_only=True, actions=[])}}})
            target = manager.hardware.management_targets[serial]
            bmc['serial'] = 'ANOTHER-BOARD'
            manager._poll_management_target(serial, target)
            self.assertNotIn(serial, manager.boards)
            self.assertFalse(manager.management_status[serial]['identity_verified'])
            self.assertEqual(manager.management_status[serial]['availability'], 'unknown')
            bmc['serial'] = serial
            manager._poll_management_target(serial, target)
            board = manager.boards[serial]
            self.assertEqual(board.record['info']['management_id'], target.resource_id)
            self.assertEqual(board.record['info']['serial_source'], 'bmc')
            self.assertEqual(board.record['info']['identity_status'], 'provisional')
            self.assertIsNone(board.connection)
            device = manager.resolve(board.label)
            scope = {'key': device.key, 'connection_id': device.connection_id}
            status, payload = api_request(fixture.url, '/api/hardware', fixture.owner_token, query=scope)
            self.assertEqual(status, 200)
            self.assertEqual(payload['actions'], [])
            self.assertEqual(payload['providers'], {})
            self.assertEqual(payload['management'], manager.management_status[serial])
            self.assertTrue(payload['management']['identity_verified'])
            self.assertEqual(payload['management']['source'], 'bmc-inventory')
            self.assertNotIn('serial_verified', payload['management'])
            self.assertEqual(api_request(fixture.url, '/api/hardware', fixture.token, query=scope)[0], 404)
            status, inventory = api_request(fixture.url, '/api/devices', fixture.owner_token)
            self.assertEqual(status, 200)
            row = next(item for item in inventory['devices'] if item['serial'] == serial)
            self.assertEqual(row['management_observation'], payload['management'])
            self.assertNotIn('management', row)
            self.assertEqual(row['links']['control']['capabilities'], [])
            self.assertNotEqual(row['links']['control']['state'], 'connected')
            _, limited = api_request(fixture.url, '/api/devices', fixture.token)
            self.assertFalse(any('management_observation' in item for item in limited['devices']))
            for claim_scope in ({}, {'scope': 'serial'}, {'scope': 'board'}):
                status, denial = api_request(fixture.url, '/api/input-claim', fixture.owner_token,
                                             {**scope, **claim_scope})
                self.assertEqual(status, 404)
                self.assertEqual(denial['code'], 'not-found')
            status, serial_input = api_request(fixture.url, '/api/input-owner', fixture.owner_token,
                                               query={**scope, 'scope': 'serial'})
            self.assertEqual(status, 200)
            self.assertIsNone(serial_input['input_owner'])
            with self.assertRaises(TransactionError) as denied:
                ownership_for(manager).claim(serial, 'web')
            self.assertEqual(denied.exception.status, 404)
            for action in self.config['actions']:
                with self.assertRaises(TaskError) as refused:
                    manager.hardware.command(serial, action, 'web')
                self.assertEqual(refused.exception.status, 404)
            if MCPServer is not None:
                from mcp_http_client import mcp_client

                token, _ = fixture.grant_store.issue('device', serial=serial)

                async def check():
                    async with mcp_client(fixture.url, token) as client:
                        own = await client.call_tool('hardware_actions', {'device': device.key})
                        self.assertFalse(own.is_error, repr(own))
                        self.assertEqual(own.structured_content['management'], payload['management'])
                        self.assertEqual(own.structured_content['actions'], [])
                        inventory = await client.call_tool('list_devices', {})
                        own_row, = inventory.structured_content['devices']
                        self.assertEqual(own_row['management_observation'], payload['management'])
                        self.assertNotIn('management', own_row)
                        other = await client.call_tool('hardware_actions', {'device': fixture.device.key})
                        self.assertTrue(other.is_error, repr(other))

                asyncio.run(check())
            manager.board_registry.mark_conflict(serial)
            manager._poll_management_target(serial, target)
            self.assertFalse(manager.management_status[serial]['identity_verified'])
            self.assertIs(manager.boards[serial], board)
            self.assertNotIn('error', device.snapshot()['management_observation'])
            basic = 'Basic ' + base64.b64encode(b'tester:private-password').decode()
            self.assertEqual(bmc['requests'], [('/api/v1/devices/name/test-board-b', None, basic)] * 3)

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'requires the station registry guard')
    def test_observation_only_persists_the_binding_through_the_go_station_registry(self):
        from decklab_core.collector_lock import CollectorLock
        from decklab_core.collector_runtime import station_registry

        serial = 'FIXTURE-BOARD'
        with test_board_control.bmc_fixture() as (origin, bmc), tempfile.TemporaryDirectory() as directory:
            hardware = HardwareBook({'boards': {serial: {
                'control': dict(self.config, url=origin, observe_only=True, actions=[])}}})
            with CollectorLock(directory, native_attachment=True) as lock, \
                    station_registry(lock, gateway=self.gateway) as (_, owner):
                manager = Manager(hardware=hardware, registry_owner=owner)
                try:
                    self.assertIsNone(manager.board_registry.get(serial))
                    target = hardware.management_targets[serial]
                    manager._poll_management_target(serial, target)
                    receipt = manager.board_registry.get(serial)
                    self.assertEqual(receipt['serial'], serial)
                    self.assertEqual(receipt['info']['management_id'], target.resource_id)
                    self.assertEqual(receipt['info']['identity_status'], 'provisional')
                    self.assertEqual(receipt['last_dev'], '')
                    self.assertEqual(receipt['last_path'], '')
                    self.assertIsNone(manager.boards[serial].connection)
                    changed = dict(receipt['info'], management_id='bmc:' + 'a' * 64)
                    self.assertEqual(manager.board_registry.register_observed_bmc(changed), receipt)
                    self.assertEqual(manager.board_registry.get(serial), receipt)
                    with self.assertRaises(TransactionError) as denied:
                        ownership_for(manager).claim(serial, 'web')
                    self.assertEqual(denied.exception.status, 404)
                    self.assertEqual(len(bmc['requests']), 1)
                    self.assertIsNone(bmc['requests'][0][1])
                finally:
                    manager.close()
            with closing(Store(Path(directory) / 'registry.sqlite3')) as reopened:
                self.assertEqual(reopened.get(serial), receipt)

    def test_custom_tls_ca_keeps_json_credentials_and_bearer_scoped_to_controller(self):
        login = {'username': 'fixture:用户', 'password': 'fixture password'}
        self.credentials.write_text(json.dumps(login))
        with test_board_control.bmc_fixture(tls=True) as (origin, state):
            with self.assertRaisesRegex(TaskError, '^BMC control preflight failed; no control request sent$'):
                self.action(origin).run(lambda: None)
            self.assertEqual(state['requests'], [])
            result = self.action(origin, ca_file=str(CERTIFICATE)).run(lambda: None)
            self.assertEqual(result['control_result'], 'acknowledged')
            self.assertNotIn('http_status', result)
            self.assertNotIn('fixture password', json.dumps(result))
            self.assertEqual(state['requests'][0], ('/api/v1/login', login, None))
            self.assertEqual([entry[2] for entry in state['requests'][1:]], ['Bearer private-token'] * 2)
        with test_board_control.bmc_fixture() as (origin, state):
            with self.assertRaisesRegex(TaskError, 'preflight failed'):
                self.action(origin, ca_file=str(self.credentials.parent / 'missing.pem')).run(lambda: None)
            self.assertEqual(state['requests'], [])

    def test_status_and_integer_receipt_are_strict_and_bounded(self):
        exact_limit = b'{"code":-0,"padding":"' + b'x' * ((1 << 20) - len(b'{"code":-0,"padding":""}')) + b'"}'
        with test_board_control.bmc_fixture() as (origin, state):
            action = self.action(origin)
            for status, body in (
                    (202, b'{"code":0}'), (204, b''), (200, b'{"code":false}'), (200, b'{"code":0.0}'),
                    (200, b'{"code":0e0}'), (200, b'{}'), (200, b'{"code":0,"code":1}'),
                    (200, exact_limit + b' ')):
                with self.subTest(status=status, prefix=body[:20]):
                    state.update(mutation_status=status, mutation_body=body)
                    state['requests'].clear()
                    outcomes = []
                    with self.assertRaisesRegex(TaskError, '^BMC control outcome unknown;'):
                        action.run(lambda: None, outcome=outcomes.append)
                    self.assertEqual(outcomes, ['issued', 'unknown'])
                    self.assertEqual(len(state['requests']), 3)
            outcomes = []
            state.update(mutation_status=200, mutation_body=exact_limit)
            action.run(lambda: None, outcome=outcomes.append)
            self.assertEqual(outcomes, ['issued', 'acknowledged'])
            for encoding in ('utf-8-sig', 'utf-16', 'utf-16-be', 'utf-32', 'utf-32-be'):
                with self.subTest(encoding=encoding):
                    state['mutation_body'] = '{"code":0}'.encode(encoding)
                    self.assertEqual(action.run(lambda: None)['control_result'], 'acknowledged')

    def test_full_mapping_and_token_boundaries(self):
        with test_board_control.bmc_fixture() as (origin, state):
            for index in (0, 65535):
                state.update(mapping=index, token='x' * 16384, board='test-board-b', usb_port='usb:1-8.3')
                state['requests'].clear()
                result = self.action(origin, module_index=index).run(lambda: None)
                self.assertEqual(result['control_result'], 'acknowledged')
                self.assertEqual(state['requests'][-1][2], 'Bearer ' + 'x' * 16384)
            action = self.action(origin, module_index=65535)
            for field, value in (('usb_port', 'usb:1-8.4'), ('board', 'different'), ('mapping', 65535.0)):
                with self.subTest(field=field):
                    old = state[field]
                    state[field] = value
                    state['requests'].clear()
                    with self.assertRaisesRegex(TaskError, 'mapping changed') as error:
                        action.run(lambda: None)
                    self.assertEqual(error.exception.status, 409)
                    self.assertEqual(len(state['requests']), 2)
                    state[field] = old
            state.update(token='x' * 16385)
            state['requests'].clear()
            with self.assertRaisesRegex(TaskError, 'preflight failed'):
                action.run(lambda: None)
            self.assertEqual(len(state['requests']), 1)

    def test_issued_callback_refusal_and_mutation_redirect_never_fan_out(self):
        with (test_board_control.bmc_fixture() as (origin, state),
              test_board_control.bmc_fixture() as (other, destination)):
            action = self.action(origin)
            outcomes = []

            def refuse(value):
                outcomes.append(value)
                raise TaskCancelled('fixture lease lost before issuance')

            with self.assertRaisesRegex(TaskCancelled, 'lease lost'):
                action.run(lambda: None, outcome=refuse)
            self.assertEqual(outcomes, ['issued'])
            self.assertEqual(len(state['requests']), 2)
            state.update(mutation_redirect=other + '/api/v1/login')
            state['requests'].clear()
            outcomes.clear()
            with self.assertRaisesRegex(TaskError, 'outcome unknown'):
                action.run(lambda: None, outcome=outcomes.append)
            self.assertEqual(len(state['requests']), 3)
            self.assertEqual(outcomes, ['issued', 'unknown'])
            self.assertEqual(destination['requests'], [])

    def test_durable_task_keeps_unknown_id_after_worker_eof_without_replay(self):
        with test_board_control.bmc_fixture() as (origin, state):
            store = Store(':memory:')
            self.addCleanup(store.close)
            store.bind({'serial': 'BMC-DEMO', 'identity_status': 'confirmed'}, '', '', label='bmc-demo')
            manager = Manager(store, hardware=HardwareBook({'boards': {'BMC-DEMO': {
                'control': dict(self.config, url=origin)}}}))
            self.addCleanup(manager.close)
            device = manager.resolve('bmc-demo')
            actions = TaskActions(manager)
            request = {'kind': 'hardware-reset', 'connection_id': device.connection_id,
                       'request_id': 'native-bmc-fixture-01'}
            observed = []

            def lose_ack():
                # Read the durable task while the mutation is already on the wire.
                observed.extend(task['outcome'] for task in manager.tasks.store.list())
                self.worker.close()

            state.update(on_mutation=lose_ack, broken=True)
            response = actions.start(request, device, 'web')
            self.assertEqual(response.status, 202, response.payload)
            task_id = response.payload['task']['id']
            with manager.tasks._lock:
                active = manager.tasks._active.get(task_id)
            if active:
                active[1].join(4)
            task = manager.tasks.store.get(task_id)
            self.assertEqual(observed, ['issued'])
            self.assertEqual((task['state'], task['outcome']), ('failed', 'unknown'), task)
            self.assertEqual(task['result']['control']['provider'], 'bmc')
            self.assertEqual(len(state['requests']), 3)
            same = actions.start(request, device, 'web')
            self.assertEqual(same.payload['task']['id'], task_id)
            self.assertEqual(len(state['requests']), 3)

    @unittest.skipUnless(os.name == 'posix', 'old worker simulator is a POSIX executable script')
    def test_old_gateway_uses_existing_protocol_before_issuance(self):
        old = self.credentials.parent / 'old-worker'
        old.write_text('#!/usr/bin/env python3\nimport json,sys\n'
                       'print(json.dumps(dict(version=1,port=1,key="a"*64,redfish_control=True)),flush=True)\n'
                       'sys.stdin.read()\n')
        old.chmod(0o700)
        with (patch('decklab_core.bmc_native.bundled_gateway', return_value=old),
              patch.object(BmcAction, '_legacy', LEGACY),
              test_board_control.bmc_fixture() as (origin, state)):
            outcomes = []
            self.action(origin).run(lambda: None, outcome=outcomes.append)
            self.assertEqual(outcomes, ['issued', 'acknowledged'])
            self.assertEqual(len(state['requests']), 3)

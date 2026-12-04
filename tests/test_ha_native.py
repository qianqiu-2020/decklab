"""Exercise HA control through the actual Go gateway and a loopback registry."""
from contextlib import ExitStack, nullcontext
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import threading
import unittest
from types import SimpleNamespace
from unittest.mock import Mock, patch

from decklab_core import adb_native
from decklab_core.adb_native import NativeAdbTerminal, _ERROR
from decklab_core.devices import Manager
from decklab_core.ha_slots import SlotAction, request
from decklab_core.hardware import HardwareBook
from decklab_core.storage import Store
from decklab_core.task_actions import TaskActions
from decklab_core.tasks import TaskCancelled, TaskError
from decklab_core.web_settings import WebSettings
from ha_fixture import (CONTROLLER, DOWNLOAD, REGISTRY_COMMANDS, RESET, SET_NUMBER, SIBLING_DOWNLOAD, SIBLING_RESET,
                        SIBLING_SLOT, SLOT, TOKEN, ha_fixture)


ROOT = Path(__file__).resolve().parents[1]
SWITCH_SERVICE = '/api/services/switch/turn_on'
BUTTON_SERVICE = '/api/services/button/press'
POWER_KEY = 'button.controllera_board_0_power_key'
POWER_DURATION = 'number.controllera_board_0_power_key_duration'


def add_power_entities(state):
    for entity, value in ((POWER_KEY, 'unknown'), (POWER_DURATION, '8.0')):
        state['entities'].append({'entity_id':entity, 'device_id':CONTROLLER, 'platform':'esphome'})
        state['states'][entity] = {'entity_id':entity, 'state':value}


@unittest.skipUnless(shutil.which('go'), 'requires the Go station gateway build')
class NativeHomeAssistantTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        directory = tempfile.TemporaryDirectory()
        cls.addClassCleanup(directory.cleanup)
        cls.gateway = Path(directory.name) / ('decklab-mcp-gateway.exe' if os.name == 'nt' else 'decklab-mcp-gateway')
        subprocess.run(['go', 'build', '-trimpath', '-o', str(cls.gateway), '.'],
                       cwd=ROOT / 'native/mcp-gateway', check=True)

    def setUp(self):
        worker = self.worker = adb_native.StationAdbWorker()
        self.addCleanup(worker.close)
        stack = ExitStack()
        self.addCleanup(stack.close)
        stack.enter_context(patch.object(adb_native, '_worker', worker))
        stack.enter_context(patch('decklab_core.ha_native.bundled_gateway', return_value=self.gateway))
        stack.enter_context(patch('decklab_core.ha_slots.request', side_effect=AssertionError('legacy HA REST path used')))

    def assert_control_requests(self, state, entity, service):
        self.assertEqual(state['requests'], [
            ('GET', '/api/states/' + entity, None, 'Bearer ' + TOKEN),
            ('POST', service, {'entity_id': entity}, 'Bearer ' + TOKEN),
        ])

    @staticmethod
    def wait_task(manager, task_id):
        with manager.tasks._lock:
            active = manager.tasks._active.get(task_id)
        if active:
            active[1].join(5)
        return manager.tasks.store.get(task_id)

    def test_slot_zero_and_sibling_select_service_by_entity_domain(self):
        with ha_fixture() as (origin, state):
            for key, action, entity, service in (
                    (SLOT, 'reset', RESET, SWITCH_SERVICE), (SLOT, 'enter-download', DOWNLOAD, BUTTON_SERVICE),
                    (SIBLING_SLOT, 'reset', SIBLING_RESET, BUTTON_SERVICE),
                    (SIBLING_SLOT, 'enter-download', SIBLING_DOWNLOAD, SWITCH_SERVICE)):
                with self.subTest(action=action, entity=entity):
                    outcomes = []
                    state['requests'].clear()
                    state['websocket_messages'].clear()
                    result = SlotAction(origin, TOKEN, key, action, entity, False).run(lambda: None, outcome=outcomes.append)
                    self.assertEqual(result, {'provider': 'home-assistant', 'control_result': 'acknowledged'})
                    self.assertEqual(outcomes, ['issued', 'acknowledged'])
                    self.assert_control_requests(state, entity, service)
                    self.assertEqual(state['websocket_messages'], [{'type': 'auth', 'access_token': TOKEN}] + [
                        {'id': index, 'type': command} for index, (command, _) in enumerate(REGISTRY_COMMANDS, 1)])

    def test_live_registry_rejects_reassigned_entity_before_rest(self):
        with ha_fixture() as (origin, state):
            action = SlotAction(origin, TOKEN, SLOT, 'reset', RESET, False)
            action.run(lambda: None)
            state['requests'].clear()
            state['websocket_messages'].clear()
            state['devices'].append({'id': 'replacement-device', 'name': 'Replacement'})
            for row in state['entities']:
                if row['entity_id'] == RESET:
                    row['device_id'] = 'replacement-device'
            with self.assertRaisesRegex(TaskError, '槽位离线或实体已变化') as error:
                action.run(lambda: None)
            self.assertEqual(error.exception.status, 409)
            self.assertEqual(state['requests'], [])
            self.assertEqual(len(state['websocket_messages']), 4)

    def test_slot_zero_timed_power_confirms_duration_before_press_on_both_transports(self):
        for legacy in (False, True):
            with self.subTest(legacy=legacy), ha_fixture() as (origin, state), ExitStack() as stack:
                add_power_entities(state)
                if legacy:
                    stack.enter_context(patch.object(self.worker, 'supports_home_assistant_timed_power', return_value=False))
                    stack.enter_context(patch('decklab_core.ha_slots.request', wraps=request))
                for action, seconds in (('wake', 1), ('power-on', 3), ('power-off', 8)):
                    state['requests'].clear()
                    outcomes = []
                    def observe(value):
                        if value == 'issued':
                            self.assertEqual(float(state['states'][POWER_DURATION]['state']), seconds)
                            self.assertFalse(any(path == BUTTON_SERVICE for _, path, _, _ in state['requests']))
                        outcomes.append(value)
                    SlotAction(origin, TOKEN, SLOT, action, '', False).run(lambda: None, outcome=observe)
                    self.assertEqual(outcomes, ['issued', 'acknowledged'])
                    self.assertEqual([record[:3] for record in state['requests']], [
                        ('GET', '/api/states/' + POWER_KEY, None),
                        ('GET', '/api/states/' + POWER_DURATION, None),
                        ('POST', SET_NUMBER, {'entity_id':POWER_DURATION, 'value':seconds}),
                        ('GET', '/api/states/' + POWER_DURATION, None),
                        ('POST', BUTTON_SERVICE, {'entity_id':POWER_KEY}),
                    ])

    def test_timed_power_requires_duration_on_the_same_controller_and_confirmation(self):
        with ha_fixture() as (origin, state):
            add_power_entities(state)
            target = SlotAction(origin, TOKEN, SLOT, 'power-on', '', False)
            state['entities'][-1]['device_id'] = 'another-controller'
            outcome = Mock()
            with self.assertRaisesRegex(TaskError, '槽位离线或实体已变化'):
                target.run(lambda: None, outcome=outcome)
            self.assertEqual(state['requests'], [])
            state['entities'][-1]['device_id'] = CONTROLLER
            state['update_numbers'] = False
            with self.assertRaises(TaskError):
                target.run(lambda: None, outcome=outcome)
            outcome.assert_not_called()
            self.assertEqual([path for method, path, _, _ in state['requests'] if method == 'POST'], [SET_NUMBER])

    def test_readable_entities_require_each_controllers_own_control_permission(self):
        with ha_fixture() as (origin, state):
            second, token_b = 'controllerB', 'fixture-controller-b-token'
            reset_b = 'button.controllerb_board_0_reset'
            state['read_tokens'].add(token_b)
            state['control_tokens'] = {RESET: 'fixture-another-control-token', reset_b: token_b}
            state['devices'].append({'id': second, 'name': 'Fixture controller B'})
            state['entities'].append({'entity_id': reset_b, 'device_id': second, 'platform': 'esphome'})
            state['states'][reset_b] = {'entity_id': reset_b, 'state': 'unknown'}
            config = {SLOT: {'serial': 'TEST-A', 'name': 'Fixture controller A', 'area': '', 'allow_agent': False,
                             'entities': {'reset': RESET}},
                      second + '/0': {'serial': 'TEST-B', 'name': 'Fixture controller B', 'area': '', 'allow_agent': False,
                                      'entities': {'reset': reset_b}}}
            book = HardwareBook({'home_assistant': {origin: {'controller_tokens': {CONTROLLER: TOKEN, second: token_b},
                                                            'slots': config}}})
            outcomes = []
            with self.assertRaisesRegex(TaskError, 'HTTP 403') as error:
                book.command('TEST-A', 'reset', 'web').run(lambda: None, outcome=outcomes.append)
            self.assertEqual(error.exception.status, 403)
            self.assertNotIn(TOKEN, str(error.exception))
            self.assertEqual(outcomes, ['issued', 'unknown'])
            self.assert_control_requests(state, RESET, SWITCH_SERVICE)
            self.assertEqual(book.command('TEST-B', 'reset', 'web').run(lambda: None)['control_result'], 'acknowledged')
            self.assertEqual(state['requests'][2:], [
                ('GET', '/api/states/' + reset_b, None, 'Bearer ' + token_b),
                ('POST', BUTTON_SERVICE, {'entity_id': reset_b}, 'Bearer ' + token_b),
            ])

    def test_native_rejects_invalid_origin_and_unbound_routes_before_network(self):
        with ha_fixture() as (origin, state):
            target = dict(origin=origin, token=TOKEN, key=SLOT, action='reset', entity=RESET)
            for changed in (dict(entity=RESET + '?extra=1'), dict(action='enter-download'),
                            dict(key=SIBLING_SLOT), dict(origin=origin + '/api')):
                with self.subTest(changed=changed):
                    transport = NativeAdbTerminal._connect(
                        self.gateway, 'home-assistant-control', timeout=2, home_assistant=target | changed)
                    try:
                        channel, _ = transport._read_frame(raise_remote_error=False)
                        self.assertEqual(channel, _ERROR)
                    finally:
                        transport.close()
            self.assertEqual(state['requests'], [])
            self.assertEqual(state['websocket_messages'], [])

    def test_state_errors_prevent_issuance(self):
        with ha_fixture() as (origin, state):
            action = SlotAction(origin, TOKEN, SLOT, 'reset', RESET, False)
            for status, body, expected, code in (
                    (200, {'entity_id': RESET, 'state': 'unavailable'}, '槽位实体不可用', 409),
                    (200, {'entity_id': DOWNLOAD, 'state': 'on'}, '槽位实体不可用', 409),
                    (200, [], '槽位实体不可用', 409),
                    (404, {}, 'Home Assistant 返回 HTTP 404', 502)):
                with self.subTest(status=status, body=body):
                    state['requests'].clear()
                    state['get_status'] = status
                    state['states'][RESET] = body
                    outcomes = []
                    with self.assertRaisesRegex(TaskError, expected) as error:
                        action.run(lambda: None, outcome=outcomes.append)
                    self.assertEqual(error.exception.status, code)
                    self.assertEqual(outcomes, [])
                    self.assertEqual(state['requests'], [('GET', '/api/states/' + RESET, None, 'Bearer ' + TOKEN)])

    def test_service_error_and_redirect_each_send_exactly_one_post(self):
        with ha_fixture() as (origin, state), ha_fixture() as (other, destination):
            action = SlotAction(origin, TOKEN, SLOT, 'enter-download', DOWNLOAD, False)
            for settings, message in (
                    ({'post_body': {}}, 'Home Assistant 回执无效'),
                    ({'post_status': 202}, 'Home Assistant 返回 HTTP 202'),
                    ({'post_redirect': other + BUTTON_SERVICE}, 'Home Assistant 返回 HTTP 307'),
                    ({'drop_ack': True}, 'Home Assistant 连接失败或回执无效')):
                with self.subTest(settings=settings):
                    state['requests'].clear()
                    state.update(post_body=[], post_status=200, post_redirect='', drop_ack=False)
                    state.update(settings)
                    outcomes = []
                    with self.assertRaisesRegex(TaskError, message + '；操作结果未知') as error:
                        action.run(lambda: None, outcome=outcomes.append)
                    self.assertNotIn(TOKEN, str(error.exception))
                    self.assertEqual(outcomes, ['issued', 'unknown'])
                    self.assert_control_requests(state, DOWNLOAD, BUTTON_SERVICE)
                    self.assertEqual(destination['requests'], [])
            state.update(post_body='[]'.encode('utf-16'), drop_ack=False)
            self.assertEqual(action.run(lambda: None)['control_result'], 'acknowledged')

    def test_refused_issuance_never_sends_post_and_received_ack_is_recorded(self):
        with ha_fixture() as (origin, state):
            action = SlotAction(origin, TOKEN, SLOT, 'reset', RESET, False)
            def refuse(value):
                self.assertEqual(value, 'issued')
                raise TaskCancelled('fixture lease refused')
            with self.assertRaisesRegex(TaskCancelled, 'lease refused'):
                action.run(lambda: None, outcome=refuse)
            self.assertEqual(state['requests'], [('GET', '/api/states/' + RESET, None, 'Bearer ' + TOKEN)])

            state['requests'].clear()
            cancelled = threading.Event()
            state['after_post'] = cancelled.set
            outcomes = []
            def check():
                if cancelled.is_set():
                    raise TaskCancelled('fixture cancellation after control issuance')
            result = action.run(check, outcome=outcomes.append)
            self.assertEqual(result['control_result'], 'acknowledged')
            self.assertEqual(outcomes, ['issued', 'acknowledged'])
            self.assert_control_requests(state, RESET, SWITCH_SERVICE)

    def test_bound_board_task_stores_issued_and_unknown_with_no_replay(self):
        with ha_fixture() as (origin, state):
            store = Store(':memory:')
            self.addCleanup(store.close)
            store.bind({'serial': 'HA-DEMO', 'identity_status': 'confirmed'}, '', '', label='ha-demo')
            manager = Manager(store, hardware=HardwareBook({'home_assistant': {origin: {
                'secret_token': TOKEN, 'slots': {SLOT: {'serial': 'HA-DEMO', 'area': 'Fixture area',
                    'name': 'Fixture controller', 'entities': {'reset': RESET}, 'allow_agent': False}}}}}))
            self.addCleanup(manager.close)
            device = manager.resolve('ha-demo')
            actions = TaskActions(manager)
            request_body = {'kind': 'hardware-reset', 'connection_id': device.connection_id,
                            'request_id': 'ha-native-fixture-01'}
            observed = []
            def lose_ack():
                observed.extend(task['outcome'] for task in manager.tasks.store.list())
                self.worker.close()
            state.update(after_post=lose_ack, drop_ack=True)
            response = actions.start(request_body, device, 'web')
            self.assertEqual(response.status, 202, response.payload)
            task_id = response.payload['task']['id']
            task = self.wait_task(manager, task_id)
            self.assertEqual(observed, ['issued'])
            self.assertEqual((task['state'], task['outcome']), ('failed', 'unknown'), task)
            self.assertEqual(task['result']['control']['provider'], 'home-assistant')
            same = actions.start(request_body, device, 'web')
            self.assertEqual(same.payload['task']['id'], task_id)
            self.assert_control_requests(state, RESET, SWITCH_SERVICE)

    def test_first_use_observes_new_usb_and_preserves_bindings(self):
        with ha_fixture() as (origin, state), tempfile.TemporaryDirectory() as directory:
            store = Store(':memory:')
            self.addCleanup(store.close)
            manager = Manager(store, hardware=HardwareBook())
            self.addCleanup(manager.close)
            slots = manager.control_slots
            slots.settings = WebSettings(Path(directory) / 'settings.json', {})
            device = SimpleNamespace(key='fixture-console', serial='', present=True,
                                     connection_id='uart-fixture', stop=threading.Event())
            manager.resolve = lambda key: device if key == device.key else None
            before = slots.execute({})['bindings']
            scan = slots.execute({'action': 'discover', 'revision': slots.execute({})['revision'],
                                  'origin': origin, 'token': TOKEN, 'controller': CONTROLLER})
            action = dict(action='identify-slot', revision=scan['revision'], scan=scan['scan'], slot=SLOT,
                          request_id='ha-native-onboarding-01', key=device.key, connection_id=device.connection_id)
            old, unrelated, attached = (
                {'target_id': name, 'target_generation': name + '-generation', 'present': True}
                for name in ('before', 'other', 'attached'))
            discovery = Mock(argv=('fixture-executor',))
            discovery.refresh.side_effect = [{'targets': [old]}, {'targets': [old, unrelated, attached]}]
            discovery.get.side_effect = [{'document': {'uart_link': {'connection_id': 'another-uart'}}},
                {'document': {'uart_link': {'connection_id': device.connection_id, 'state': 'linked'}}}]
            def probe(target_id, generation):
                if target_id == attached['target_id']:
                    device.serial = 'verified-board'
                return {'serial': device.serial}
            discovery.probe.side_effect = probe
            transactions = Mock()
            transactions.actor_scope.return_value = transactions.begin.return_value = nullcontext()
            with (patch('decklab_core.flash_tasks._discovery', return_value=discovery),
                  patch('decklab_core.control_slots.transactions_for', return_value=transactions)):
                started = slots.execute(action)['task']
                task = self.wait_task(manager, started['id'])
                self.assertEqual((task['state'], task['outcome']), ('completed', 'observed'), task)
                self.assertEqual(task['result']['serial'], 'verified-board')
                self.assertEqual(task['result']['control']['observation'], 'usb-identity-verified')
                self.assertTrue(task['result']['control']['acknowledged'])
                self.assertEqual(slots.execute(action)['task']['id'], started['id'])
            self.assertEqual([call.args[0] for call in discovery.probe.call_args_list], ['other', 'attached'])
            self.assertEqual(slots.execute({})['bindings'], before)
            self.assert_control_requests(state, DOWNLOAD, BUTTON_SERVICE)

    @unittest.skipUnless(os.name == 'posix', 'old worker simulator is a POSIX executable script')
    def test_worker_without_ha_capability_keeps_existing_rest_client(self):
        with ha_fixture() as (origin, state), tempfile.TemporaryDirectory() as directory:
            old = Path(directory) / 'old-worker'
            old.write_text('#!/usr/bin/env python3\nimport json,sys\n'
                           'print(json.dumps(dict(version=1,port=1,key="a"*64,bmc_control=True)),flush=True)\n'
                           'sys.stdin.read()\n')
            old.chmod(0o700)
            with (patch('decklab_core.ha_native.bundled_gateway', return_value=old),
                  patch('decklab_core.ha_slots.request', request)):
                SlotAction(origin, TOKEN, SLOT, 'reset', RESET, False).run(lambda: None)
            self.assert_control_requests(state, RESET, SWITCH_SERVICE)

import json
from pathlib import Path
from contextlib import nullcontext
import tempfile
import threading
import time
import unittest
from types import SimpleNamespace
from unittest.mock import Mock, patch

from decklab_core.control_slots import ControlSlots, _serial_slot_digest, _slot_digest
from decklab_core.ha_slots import SlotAction, inventory
from decklab_core.hardware import HardwareBook
from decklab_core.native_slot_control import LinkProbe, _wait_for_new_target
from decklab_core.tasks import TaskError
from decklab_core.tasks import TaskManager
from decklab_core.storage import Store
from decklab_core.web_settings import WebSettings


URL = 'http://ha.example.test'
TOKEN = 'fixture-token'
TOKEN_B = 'fixture-token-controller-b'
ONE, TWO = 'controllerA/1', 'controllerB/1'


def slot(prefix, number=1):
    entity_prefix = f'{prefix.lower()}_board_{number}'
    return {'device': prefix, 'number': number, 'name': prefix, 'area': 'desk',
            'entities': {'reset': 'switch.' + entity_prefix + '_reset',
                         'enter-download': 'button.' + entity_prefix + '_fastboot_mode'}}


class ControlSlotsTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.settings = WebSettings(Path(tmp.name)/'settings.json', {})
        self.manager = SimpleNamespace(lock=threading.RLock(), hardware=HardwareBook(), _flash_presence={},
            boards={sn: SimpleNamespace(serial=sn, label=sn) for sn in ['A','B']}, devices={},
            store=Mock(has_conflict=Mock(return_value=False)))
        self.slots = ControlSlots(self.manager)
        self.slots.settings = self.settings
        fake = patch('decklab_core.ha_slots.inventory', return_value={ONE:slot('controllerA'), TWO:slot('controllerB')})
        self.inventory = fake.start()
        self.addCleanup(fake.stop)

    def scan(self, token=TOKEN, action='discover', controller='controllerA'):
        current = self.slots.execute({})
        return self.slots.execute(dict(action=action, revision=current['revision'], origin=URL,
                                       token=token, controller=controller))

    def save(self, scan, changes):
        return self.slots.execute(dict(action='save', scan=scan['scan'], revision=scan['revision'],
                                       changes={k:{'serial':sn, 'allow_agent':True} for k,sn in changes.items()}))

    def controller(self, key='controller-usb', identity='fixture-unit', generation='fixture-connection', port='COM7'):
        device = SimpleNamespace(key=key, label='ESPHome · ' + port, dev=port, serial='', present=True, fd=object(),
                                 connection_id=generation, stop=threading.Event(),
                                 controller_role={'provider': 'esphome-board', 'controller_identity': identity})
        self.manager.devices[port] = device
        return device

    def connect_board(self, serial='A'):
        self.manager.boards[serial].connection = SimpleNamespace(present=True, dev='COM8', by_path='fixture-board',
                                                                connection_id='fixture-board-' + serial)

    def serial_payload(self, serial='A', **changes):
        return dict({'action':'save-serial', 'revision':self.slots.execute({})['revision'], 'serial':serial,
                     'controller_key':'controller-usb', 'connection_id':'fixture-connection',
                     'slot':1, 'allow_agent':False, 'fallback':False}, **changes)

    def test_saved_network_binding_can_edit_permission_without_reassigning_unseen_slot(self):
        self.save(self.scan(), {ONE:'A'})
        current = self.scan('', action='saved')
        with self.assertRaisesRegex(TaskError, '只能修改 AI 权限或解除绑定'):
            self.save(current, {ONE:'B'})
        self.slots.execute(dict(action='save', scan=current['scan'], revision=current['revision'],
                                changes={ONE:{'serial':'A', 'allow_agent':False}}))
        [binding] = self.slots.execute({'action':'list'})['bindings']
        self.assertEqual(binding['serial'], 'A')
        self.assertFalse(binding['allow_agent'])

    def test_serial_binding_uses_stable_identity_and_requires_the_current_distinct_controller(self):
        self.connect_board()
        self.connect_board('B')
        first = self.controller()
        self.controller(key='no-usb-serial', identity='', port='COM9')
        self.assertEqual(self.slots.execute({})['serial_controllers'], [
            {'key':first.key, 'label':first.label, 'port':'COM7', 'connection_id':first.connection_id,
             'slots':[0,1,2,3], 'power_slots':[0]}])
        self.slots.execute(self.serial_payload(slot=0))
        self.assertEqual(set(self.manager.hardware.available('A', 'web')['actions']),
                         {'reset','enter-download','power-on','power-off','wake'})
        self.assertEqual(self.manager.hardware.available('A', 'agent')['actions'], [])
        with self.assertRaisesRegex(TaskError, '槽位已绑定其他板卡'):
            self.slots.execute(self.serial_payload('B', slot=0))

        del self.manager.devices['COM7']
        renamed = self.controller(key='controller-moved', generation='moved-connection', port='COM11')
        self.assertEqual(self.slots.execute({})['serial_bindings'], [
            {'serial':'A', 'controller_key':renamed.key, 'slot':0, 'allow_agent':False, 'fallback':False}])
        with self.assertRaisesRegex(TaskError, '连接已变化'):
            self.slots.execute(self.serial_payload(controller_key=renamed.key, slot=0))
        duplicated = self.controller(key='duplicate-usb', generation='duplicate-connection', port='COM10')
        self.assertEqual(self.slots.execute({})['serial_controllers'], [])
        with self.assertRaisesRegex(TaskError, '身份重复'):
            self.slots.execute(self.serial_payload(controller_key=renamed.key, connection_id=renamed.connection_id))
        duplicated.controller_role['controller_identity'] = 'second-verified-device'
        self.slots.execute(self.serial_payload('B', controller_key=duplicated.key,
                                               connection_id=duplicated.connection_id, slot=0))

    def test_pending_serial_slot_uses_verified_download_task_without_system_probe(self):
        controller = self.controller()
        controller.by_path = 'COM7'
        pending = SimpleNamespace(key='pending-board', serial='', present=True, fd=object(), by_path='COM8',
            connection_id='b' * 24, stop=threading.Event(), manager=self.manager)
        self.manager.devices['COM8'] = pending
        self.manager.resolve = lambda key: next((item for item in self.manager.devices.values() if item.key == key), None)
        owner = Mock(supports_board=True)
        owner.match_board_request.return_value = None
        self.manager.tasks = SimpleNamespace(registry_owner=owner, store=Mock(request_digest=lambda _: 'a' * 64))
        payload = dict(action='identify-serial-slot', revision=self.slots.execute({})['revision'],
            controller_key=controller.key, controller_connection_id=controller.connection_id,
            connection_id=pending.connection_id, key=pending.key, slot=0, request_id='fixture-serial-slot')
        with (patch('decklab_core.serial_slot_onboarding.start_download') as admit,
              patch('decklab_core.esphome_control.BoundSerialController.run', autospec=True) as command):
            def simulate_controller(bound, check, *, outcome, transport, actor):
                self.assertEqual((bound.route.action, bound.route.slot, actor), ('enter-download', 0, 'web'))
                check()
                transport('serial')
                for value in ('issued', 'written', 'acknowledged'):
                    outcome(value)

            def run_probe(console, slot_control, client, request_id, digest, check, send, replay, *, endpoint):
                self.assertIs(console.device, pending)
                self.assertEqual(console.connection_id, pending.connection_id)
                self.assertEqual((slot_control['provider'], slot_control['slot_number']), ('esphome-board', 0))
                self.assertEqual(slot_control['slot_digest'],
                                 _serial_slot_digest({'controller_identity': 'fixture-unit', 'slot': 0}))
                outcome, transport = Mock(), Mock()
                send(check, outcome, transport)
                transport.assert_called_once_with('serial')
                self.assertEqual([call.args[0] for call in outcome.call_args_list], ['issued', 'written', 'acknowledged'])
                return {'task': {'id': 'receipt'}}

            command.side_effect = simulate_controller
            admit.side_effect = run_probe
            self.assertEqual(self.slots.execute(payload), {'task': {'id': 'receipt'}})
            with self.assertRaisesRegex(TaskError, '被控板卡'):
                self.slots.execute(dict(payload, key=controller.key, connection_id=controller.connection_id))
            self.assertEqual(command.call_count, 1)

    def test_controller_number_survives_usb_port_change_and_does_not_bind_a_board(self):
        old = self.controller()
        self.controller(key='other', identity='other-unit', generation='other-link', port='COM9')
        client = 'f2b702dd81472eed0d3d9c7bc437c004'
        command = dict(action='number-serial', controller_key=old.key, connection_id=old.connection_id,
                       number=1, client_id=client)
        before = self.settings.snapshot(secrets=True)
        self.slots.execute(dict(command, revision=before['revision']))
        self.assertEqual(self.settings.snapshot(secrets=True), before)
        self.slots.settings = WebSettings(self.settings.path, {})
        self.assertEqual(self.slots.execute({})['serial_bindings'], [])
        del self.manager.devices['COM7']
        moved = self.controller(key='controller-moved', generation='moved-link', port='COM11')
        rows = {row['key']: row for row in self.slots.execute({})['serial_controllers']}
        self.assertEqual(rows[moved.key]['number'], 1)
        current = self.slots.execute({})['revision']
        with self.assertRaisesRegex(TaskError, '另一块控制器'):
            self.slots.execute(dict(command, revision=current, controller_key='other', connection_id='other-link'))
        with self.assertRaisesRegex(TaskError, '连接已变化'):
            self.slots.execute(dict(command, revision=current, controller_key=moved.key))
        self.connect_board()
        self.slots.execute(self.serial_payload(controller_key=moved.key, connection_id=moved.connection_id,
                                               slot=0, client_id=client))
        self.assertEqual(self.slots.execute({})['serial_bindings'][0]['slot'], 0)
        self.slots.execute(dict(action='remove-serial', revision=self.slots.execute({})['revision'],
                                serial='A', client_id=client))
        self.assertEqual(self.slots.execute({})['serial_bindings'], [])

    def test_saved_network_wiring_falls_back_without_resaving_either_connection(self):
        self.connect_board()
        self.connect_board('B')
        self.controller()
        self.save(self.scan(), {ONE:'A'})
        self.slots.execute(self.serial_payload('B', slot=3, fallback=True))
        self.assertIsNone(self.manager.hardware.command('B', 'reset', 'web').fallback)
        self.slots.execute(self.serial_payload(slot=0, allow_agent=True))
        route = self.manager.hardware.command('A', 'reset', 'agent')
        self.assertEqual((route.provider, route.fallback.key), ('esphome-board', ONE))
        self.assertEqual(self.manager.hardware.available('A', 'agent')['routes']['reset'],
                         ['esphome-board', 'home-assistant'])
        self.assertEqual(self.manager.hardware.available('A', 'web')['routes']['power-on'], ['esphome-board'])
        self.assertEqual(self.manager.hardware.available('B', 'web')['routes']['reset'], ['esphome-board'])
        self.assertTrue(self.slots.execute({})['serial_bindings'][0]['fallback'])
        controller = self.manager.devices.pop('COM7')
        transport, outcome, check = Mock(), Mock(), Mock()
        with patch.object(type(route.fallback), 'run', autospec=True) as run:
            route.bind(SimpleNamespace(manager=self.manager)).run(check, outcome=outcome, transport=transport)
        transport.assert_called_once_with('home-assistant')
        run.assert_called_once_with(route.fallback, check, None, outcome)
        self.manager.devices['COM7'] = controller

        revision = self.manager.hardware.wiring('A')['revision']
        self.save(self.scan(), {ONE:''})
        self.assertIsNone(self.manager.hardware.command('A', 'reset', 'agent').fallback)
        self.assertEqual(self.manager.hardware.available('A', 'agent')['routes']['reset'], ['esphome-board'])
        self.assertNotEqual(self.manager.hardware.wiring('A')['revision'], revision)
        self.save(self.scan(), {ONE:'A'})
        self.assertEqual(self.manager.hardware.command('A', 'reset', 'agent').fallback.key, ONE)

        self.manager.boards['A'].connection = None
        self.manager.devices.clear()
        self.slots.execute({'action':'remove-serial', 'serial':'A', 'revision':self.slots.execute({})['revision']})
        self.assertEqual([row['serial'] for row in self.slots.execute({})['serial_bindings']], ['B'])
        self.assertEqual(self.manager.hardware.command('A', 'reset', 'agent').key, ONE)

    def test_moving_network_slot_requires_exact_previous_binding_and_preserves_serial_route(self):
        self.connect_board()
        self.controller()
        self.save(self.scan(), {ONE: 'A'})
        self.slots.execute(self.serial_payload(fallback=True))
        destination = self.scan(TOKEN_B, controller='controllerB')
        request = dict(action='save', scan=destination['scan'], revision=destination['revision'])
        change = {'serial': 'A', 'allow_agent': True}
        with self.assertRaisesRegex(TaskError, '仍绑定在旧的 Home Assistant 槽位'):
            self.slots.execute(dict(request, changes={TWO: change}))
        with self.assertRaisesRegex(TaskError, '原 Home Assistant 接线已变化'):
            self.slots.execute(dict(request, changes={TWO: dict(change, move_from={'origin': URL, 'key': TWO})}))
        self.assertEqual([row['key'] for row in self.slots.execute({})['bindings']], [ONE])
        self.slots.execute(dict(request, changes={TWO: dict(change, move_from={'origin': URL, 'key': ONE})}))
        inventory = self.slots.execute({})
        self.assertEqual([(row['key'], row['serial']) for row in inventory['bindings']], [(TWO, 'A')])
        self.assertEqual([(row['serial'], row['slot'], row['fallback']) for row in inventory['serial_bindings']],
                         [('A', 1, True)])
        self.assertEqual(self.manager.hardware.command('A', 'reset', 'web').fallback.key, TWO)

    def test_control_routes_exclude_network_fallback_without_agent_permission(self):
        config = {'boards': {'A': {'control': {'provider':'esphome-board', 'controller_key':'controller-usb',
                                               'controller_identity':'fixture-unit', 'slot':1, 'allow_agent':True}}},
                  'home_assistant': {URL:{'secret_token':TOKEN,
                                          'slots':{ONE:dict(slot('controllerA'), serial='A', allow_agent=False)}}}}
        book = HardwareBook(config)
        self.assertEqual(book.available('A', 'web')['routes']['reset'], ['esphome-board', 'home-assistant'])
        self.assertEqual(book.available('A', 'agent')['routes']['reset'], ['esphome-board'])

    def test_slot_zero_attaches_both_home_assistant_power_fallbacks(self):
        self.connect_board()
        self.controller()
        zero = slot('controllerA', 0)
        zero['entities'].update({'power-on': 'button.controllera_board_0_power_on',
                                 'power-off': 'button.controllera_board_0_power_off'})
        self.inventory.return_value = {'controllerA/0': zero}
        self.save(self.scan(), {'controllerA/0':'A'})
        self.slots.execute(self.serial_payload(slot=0, allow_agent=True))
        saved = self.manager.hardware.document['home_assistant'][URL]['slots']['controllerA/0']
        self.assertEqual(set(saved['entities']), {'reset', 'enter-download'})
        for action in ('power-on', 'power-off'):
            route = self.manager.hardware.command('A', action, 'agent')
            self.assertEqual(route.provider, 'esphome-board')
            self.assertEqual(route.fallback.key, 'controllerA/0')
            entity = zero['entities'][action]
            with patch('decklab_core.ha_slots.home_assistant_session', return_value=nullcontext(None)), \
                    patch('decklab_core.ha_slots.request', side_effect=[{'entity_id':entity, 'state':'off'}, []]) as request:
                route.fallback.run(lambda: None)
            self.assertEqual(request.call_args_list[-1].args[2:], ('/api/services/button/press', {'entity_id':entity}))

    def test_serial_wiring_checks_live_and_persisted_admission_and_preserves_state_on_rejection(self):
        self.controller()
        with self.assertRaisesRegex(TaskError, '先连接'):
            self.slots.execute(self.serial_payload())
        self.connect_board()
        self.save(self.scan(), {ONE:'A'})
        owner = Mock(supports_board=True)
        self.manager.tasks = SimpleNamespace(registry_owner=owner)
        owner.commit_control_wiring.side_effect = TaskError('durable hold', 423)
        request = self.serial_payload()
        with self.assertRaisesRegex(TaskError, 'durable hold'):
            self.slots.execute(request)
        self.assertEqual(self.settings.snapshot()['revision'], request['revision'])
        self.assertEqual(self.manager.hardware.command('A', 'reset', 'web').key, ONE)
        binding = {'controller_identity':'fixture-unit', 'slot':1}
        native_slots = sorted([_slot_digest(URL, ONE), _serial_slot_digest(binding)])
        self.assertEqual(owner.commit_control_wiring.call_args.args[:2], ({'A':True}, native_slots))
        owner.commit_control_wiring.side_effect = lambda targets, slots, persist: persist()
        with self.slots.using('A', 'reset', self.manager.hardware.command('A', 'reset', 'web')):
            with self.assertRaisesRegex(TaskError, '仍被任务占用'):
                self.slots.execute(request)
        self.slots.onboarding.add((URL, ONE, 'fixture-onboarding'))
        with self.assertRaisesRegex(TaskError, '正在识别新板'):
            self.slots.execute(request)
        self.slots.onboarding.clear()
        self.slots.execute(request)
        with self.assertRaisesRegex(TaskError, '已更新'):
            self.slots.execute(request)
        pending = {'boards':{'A':{'power-off':{'argv':['/bin/false']}}}}
        self.settings.save({'version':1,'documents':{'hardware':pending}}, self.slots.execute({})['revision'])
        with self.assertRaisesRegex(TaskError, '另有待应用'):
            self.slots.execute(self.serial_payload())

    def test_swap_unbinds_both_routes_and_can_restore_settings_if_rejected(self):
        self.connect_board()
        self.controller()
        self.save(self.scan(), {ONE:'A'})
        self.slots.execute(self.serial_payload(fallback=True))
        before = self.manager.hardware.document
        restore = self.slots.unbind('A', restore_on_rejection=True)
        result = self.slots.execute({})
        self.assertEqual(result['bindings'], [])
        self.assertEqual(result['serial_bindings'], [])
        restore()
        self.assertEqual(self.manager.hardware.document, before)
        self.assertEqual(self.settings.snapshot(secrets=True)['configuration']['documents']['hardware'], before)

    def test_first_use_pulses_only_selected_empty_slot_and_requires_the_current_uart(self):
        self.check_slot_identification()

    def test_native_slot_marks_stop_only_after_a_completed_unmatched_scan(self):
        discovery, console = Mock(), Mock()
        rows = [{'target_id': name, 'target_generation': 'generation', 'present': True} for name in ('one', 'two')]
        for name, scan, times in (
                ('ambiguous', {'available': True, 'targets': rows}, [1, 1]),
                ('missing', {'available': True, 'targets': []}, [1, 31]),
                ('scan unavailable', {'available': False, 'reason': 'scan unavailable'}, [1, 1])):
            with self.subTest(name=name), patch('decklab_core.native_slot_control.time.monotonic', side_effect=times):
                discovery.refresh.return_value = scan
                console.reset_mock()
                with self.assertRaises(TaskError):
                    _wait_for_new_target(discovery, console, set())
                if name == 'scan unavailable':
                    console.parent.stage.assert_not_called()
                else:
                    console.parent.stage.assert_called_once_with('slot-usb-observation-stopped')

    def test_bootrom_can_be_silent_but_loader_must_echo_on_the_original_uart(self):
        discovery, console = Mock(), Mock()
        usb = {'port_path': [2, 3], 'vendor_id': 0x361c, 'product_id': 0x1001, 'usb_address': 4}
        binding = SimpleNamespace(device=usb)
        discovery.executor.discover.return_value = {'devices': [dict(device=usb, mode='bootrom')]}
        probe = LinkProbe(discovery, console)
        links = discovery.manager.console_links
        self.assertEqual(probe(binding, Mock(), allow_bootrom=True)['mode'], 'bootrom')
        links.finish.assert_not_called()
        discovery.executor.discover.return_value = {'devices': [dict(device=usb, mode='loader', link_sent=True)]}
        links.finish.return_value = [Mock()]
        with self.assertRaisesRegex(TaskError, '未在原串口'):
            probe(binding, Mock())
        links.finish.return_value = [console.device]
        self.assertEqual(probe(binding, Mock())['mode'], 'loader')

    def test_offline_slot_can_identify_replacement_but_online_slot_is_protected(self):
        self.save(self.scan(), {ONE: 'B'})
        self.save(self.scan(TOKEN_B, controller='controllerB'), {TWO: 'A'})
        self.manager.boards['B'].connection = SimpleNamespace(dev='COM2', present=True)
        self.check_slot_identification(active_slot=ONE)

    def check_slot_identification(self, active_slot=None):
        scan = self.scan(TOKEN_B, controller='controllerB')
        before = self.slots.execute({})['bindings']
        with tempfile.TemporaryDirectory() as folder:
            store = Store(Path(folder) / 'tasks.sqlite3')
            self.addCleanup(store.close)
            self.manager.store = store
            tasks = self.manager.tasks = TaskManager(store)
            self.addCleanup(tasks.close)
            device = SimpleNamespace(key='fixture-console', serial='', present=True, connection_id='uart-fixture', stop=threading.Event())
            self.manager.resolve = lambda key: device if key == device.key else None
            action = dict(action='identify-slot', revision=scan['revision'], scan=scan['scan'], slot=TWO,
                          request_id='fixture-onboarding-1', key=device.key, connection_id=device.connection_id)
            with self.assertRaisesRegex(TaskError, '支持下载模式的槽位'):
                self.slots.execute(dict(action, slot=ONE))
            if active_slot:
                active = self.scan()
                with self.assertRaisesRegex(TaskError, '原板卡仍在线'):
                    self.slots.execute(dict(action, scan=active['scan'], slot=active_slot))
            def target(name):
                return {'target_id': name, 'target_generation': name + '-generation', 'present': True}

            old, unrelated, attached = map(target, ('before', 'other', 'attached'))
            discovery = Mock(argv=('fixture-executor',))
            discovery.refresh.side_effect = [{'targets': [old]}, {'targets': [old, unrelated, attached]}]
            discovery.get.side_effect = [{'document': {'uart_link': {'connection_id': 'another-uart'}}},
                                         {'document': {'uart_link': {'connection_id': device.connection_id, 'state': 'linked'}}}]

            def probe(target_id, generation):
                if target_id == attached['target_id']:
                    device.serial = 'verified-board'
                return {'serial': device.serial}
            discovery.probe.side_effect = probe
            transaction = Mock()
            transaction.actor_scope.return_value = transaction.begin.return_value = nullcontext()

            def trigger(check, outcome):
                check()
                outcome('issued')
                outcome('acknowledged')

            with patch('decklab_core.flash_tasks._discovery',return_value=discovery), \
                    patch('decklab_core.control_slots.transactions_for', return_value=transaction), \
                    patch('decklab_core.ha_slots.SlotAction') as actuator:
                actuator.return_value.run.side_effect = trigger
                started = self.slots.execute(action)['task']
                deadline = time.monotonic() + 3
                while time.monotonic() < deadline:
                    task = tasks.store.get(started['id'])
                    if task['state'] not in ('queued', 'running'):
                        break
                    time.sleep(.01)
                self.assertEqual(task['state'], 'completed', task)
                self.assertEqual(task['result']['serial'], 'verified-board')
                self.assertEqual(task['outcome'], 'observed')
                self.assertTrue(task['result']['control']['acknowledged'])
                self.assertEqual(task['result']['control']['observation'], 'usb-identity-verified')
                self.assertEqual(task['progress']['phase'], 'board-usb-identity-verified')
                self.assertEqual(self.slots.execute(action)['task']['id'], started['id'])
                actuator.assert_called_once_with(URL, TOKEN_B, TWO, 'enter-download',
                                                slot('controllerB')['entities']['enter-download'], False)
                actuator.return_value.run.assert_called_once()
                self.assertEqual([call.args[0] for call in discovery.probe.call_args_list], ['other', 'attached'])
                self.assertEqual(self.slots.execute({})['bindings'], before)

    def test_legacy_shared_token_still_allows_existing_bindings_and_restart(self):
        rows = {key: dict(slot(key.split('/')[0]), serial=serial, allow_agent=True)
                for key, serial in ((ONE, 'A'), (TWO, 'B'))}
        doc = {'home_assistant': {URL: {'secret_token': TOKEN, 'slots': rows}}}
        self.manager.hardware = HardwareBook(doc)
        self.settings.save({'version': 1, 'documents': {'hardware': doc}}, self.settings.snapshot()['revision'])
        first = self.scan('', controller='')
        self.slots.active_revision = first['revision']
        saved = self.save(first, {ONE:'A', TWO:'B'})
        self.assertEqual(saved['revision'], self.slots.active_revision)
        self.assertNotIn(TOKEN,json.dumps(self.settings.snapshot()))
        self.assertNotIn(TOKEN,json.dumps(self.slots.execute({})))
        with self.assertRaisesRegex(TaskError,'更新'):
            self.save(first, {ONE:'B'})
        with self.assertRaisesRegex(TaskError,'仍绑定在旧的 Home Assistant 槽位'):
            self.save(self.scan(), {ONE:'B'})
        self.assertEqual(self.manager.hardware.command('A','reset','web').key,ONE)
        self.save(self.scan('', controller=''), {ONE:'B',TWO:'A'})
        restored = HardwareBook(self.settings.effective()['documents']['hardware'])
        self.assertEqual(restored.command('A','reset','agent').key,TWO)
        self.assertEqual(restored.command('A', 'reset', 'agent').token, TOKEN)

    def test_two_scoped_tokens_at_one_origin_keep_visibility_and_control_separate(self):
        preview = self.scan(controller='')
        self.assertEqual(preview['scan'], '')
        self.assertEqual(preview['slots'], [])
        self.assertEqual([(row['id'], row['origin'], row['credential_saved']) for row in preview['controllers']],
                         [('controllerA', URL, False), ('controllerB', URL, False)])
        with self.assertRaisesRegex(TaskError, '过期'):
            self.save(preview, {TWO: 'B'})

        self.save(self.scan(), {ONE: 'A'})
        self.save(self.scan(TOKEN_B, controller='controllerB'), {TWO: 'B'})
        first = self.scan('', controller='controllerA')
        self.assertEqual([row['key'] for row in first['slots']], [ONE])
        self.assertEqual(self.inventory.call_args.args, (URL, TOKEN))
        with self.assertRaisesRegex(TaskError, '选择清单中的槽位'):
            self.save(first, {TWO: ''})
        second = self.scan('', controller='controllerB')
        self.assertEqual([row['key'] for row in second['slots']], [TWO])
        self.assertEqual(self.inventory.call_args.args, (URL, TOKEN_B))
        commands = [self.manager.hardware.command(sn, 'reset', 'web') for sn in ('A', 'B')]
        for command, token in zip(commands, (TOKEN, TOKEN_B)):
            with (patch('decklab_core.ha_native.bundled_gateway', return_value=None),
                  patch('decklab_core.ha_slots.request', side_effect=[{'entity_id': command.entity}, []]) as api):
                command.run(lambda: None)
                self.assertEqual([call.args[1] for call in api.call_args_list], [token, token])

        owner = Mock(supports_board=True)
        owner.commit_control_wiring.side_effect = lambda targets, slots, persist: persist()
        self.manager.tasks = SimpleNamespace(registry_owner=owner)
        with self.slots.using('B', 'reset', commands[1]):
            self.save(self.scan('fixture-token-a-rotated'), {})
        self.assertEqual(owner.commit_control_wiring.call_args.args[:2], ({'A': False}, [_slot_digest(URL, ONE)]))
        acquisition = self.settings.snapshot()
        cfg = acquisition['configuration']['documents']['hardware']['home_assistant'][URL]
        self.assertEqual(cfg['controller_tokens'], {'$redacted': True})
        self.assertNotIn(TOKEN_B, json.dumps(acquisition))
        self.assertNotIn(TOKEN_B, json.dumps(self.slots.execute({})))
        document = {'hardware': acquisition['configuration']['documents']['hardware']}
        self.settings.save({'version': 1, 'documents': document}, acquisition['revision'])
        restored = HardwareBook(self.settings.effective()['documents']['hardware'])
        self.assertEqual(restored.command('A', 'reset', 'web').token, 'fixture-token-a-rotated')
        self.assertEqual(restored.command('B', 'reset', 'web').token, TOKEN_B)

    def test_other_controller_credential_cannot_substitute_for_missing_one(self):
        self.save(self.scan(), {ONE: 'A'})
        with self.assertRaisesRegex(ValueError, '令牌'):
            self.scan('', controller='controllerB')
        self.inventory.return_value = {ONE: slot('controllerA')}
        with self.assertRaisesRegex(TaskError, '此令牌可读取的清单'):
            self.scan(TOKEN_B, controller='controllerB')

    def test_unbound_board_cannot_use_old_command(self):
        self.save(self.scan(), {ONE:'A'})
        cmd = self.manager.hardware.command('A','reset','web')
        with self.slots.using('A','reset',cmd):
            with self.assertRaisesRegex(TaskError,'占用'):
                self.save(self.scan(), {ONE:'B'})
            with self.assertRaisesRegex(TaskError,'执行'):
                self.slots.unbind('A')
        self.slots.unbind('A')
        self.manager.boards['B'].connection = SimpleNamespace(by_path='port', dev='COM2', present=True)
        self.manager._flash_presence['B'] = {'connected':True,'endpoint':'3.7'}
        handoff = self.slots.execute({'action':'list', 'serial':'B'})
        self.assertEqual(handoff['bindings'], [])
        self.assertEqual(handoff['boards'][0]['uart'], 'COM2')
        self.assertEqual(handoff['boards'][0]['flash_usb'], '3.7')
        self.assertEqual(self.manager.hardware.available('A','web')['actions'],[])
        with self.assertRaisesRegex(TaskError,'变化'):
            with self.slots.using('A','reset',cmd):
                self.fail('stale command entered')
        self.save(self.scan(), {ONE:'B'})
        self.assertEqual(self.manager.hardware.command('B','reset','web').key,ONE)
        self.assertFalse(self.manager.hardware.available('A','web')['actions'])

    def test_offline_unbind_and_never_reuse_token_for_another_origin(self):
        self.save(self.scan(), {ONE:'A'})
        self.inventory.reset_mock()
        review = self.scan('', 'saved')
        self.assertFalse(review['slots'][0]['present'])
        self.save(review, {ONE:''})
        self.inventory.assert_not_called()
        with self.assertRaisesRegex(ValueError,'令牌'):
            self.slots.execute(dict(action='discover', revision=self.slots.execute({})['revision'],
                                    origin='http://another.example.test'))

    def test_adopt_only_matching_legacy_commands(self):
        item = slot('controllerA')
        old = {a:{'argv':['/usr/bin/python3','-I','/opt/home_assistant_control.py',URL,'/private/token',e],
                  'allow_agent':True} for a,e in item['entities'].items()}
        old['power-off'] = {'argv':['/bin/false']}
        doc = {'boards':{'A':old}}
        self.manager.hardware = HardwareBook(doc)
        self.settings.save({'version':1,'documents':{'hardware':doc}}, self.settings.snapshot()['revision'])
        scan = self.scan()
        self.assertTrue(scan['slots'][0]['legacy'])
        self.save(scan,{ONE:'B'})
        self.assertEqual(set(self.manager.hardware.boards['A']), {'power-off'})
        self.assertEqual(set(self.manager.hardware.boards['B']), {'reset','enter-download'})

    def test_slot_service_ack_and_unknown_never_replay(self):
        self.save(self.scan(),{ONE:'A'})
        action = self.manager.hardware.command('A','enter-download','web')
        state = {'entity_id':action.entity, 'state':'unknown'}
        for reply in ([], TaskError('timed out',502)):
            with (patch('decklab_core.ha_native.bundled_gateway', return_value=None),
                  patch('decklab_core.ha_slots.request', side_effect=[state, reply]) as api):
                outcome=Mock()
                if isinstance(reply, list):
                    self.assertEqual(action.run(lambda:None,outcome=outcome)['control_result'],'acknowledged')
                else:
                    with self.assertRaisesRegex(TaskError,'结果未知'):
                        action.run(lambda:None,outcome=outcome)
                self.assertEqual(api.call_count,2)
                self.assertEqual(api.call_args.args[2:],('/api/services/button/press',{'entity_id':action.entity}))

    def test_discovery_groups_by_registry_id_and_ignores_disabled_entities(self):
        rows=[{'device_id':'abc','entity_id':e,'platform':'esphome'} for e in slot('a')['entities'].values()]
        rows += [dict(rows[0],device_id='def',entity_id='switch.b_board_1_reset'),
                 dict(rows[0],entity_id='switch.a_board_4_reset',disabled_by='user')]
        with patch('decklab_core.ha_slots.registries', return_value=([],
                [{'id':'abc','name':'Desk'},{'id':'def','name':'Desk'}],rows)):
            self.assertEqual(set(inventory(URL,TOKEN)),{'abc/1','def/1'})

    def test_zero_based_slots_use_exact_home_assistant_numbers(self):
        rows = [{'device_id': device, 'entity_id': entity, 'platform': 'esphome'}
                for device, numbers in [('abc', range(4)), ('def', range(1, 5))]
                for number in numbers for entity in slot(device, number)['entities'].values()]
        self.inventory.side_effect = inventory
        with patch('decklab_core.ha_slots.registries', return_value=([],
                [{'id':'abc','name':'Desk'}, {'id':'def','name':'Desk'}], rows)):
            first = self.scan(controller='abc')
            self.assertEqual([row['key'] for row in first['slots']],
                             ['abc/0', 'abc/1', 'abc/2', 'abc/3'])
            self.assertEqual(first['slots'][1]['serial'], '')
            self.save(first, {'abc/0': 'A', 'abc/2': 'B'})
        restored = HardwareBook(self.settings.effective()['documents']['hardware'])
        self.assertEqual(restored.wiring('A')['number'], 0)
        self.assertEqual(restored.command('A', 'enter-download', 'agent').entity,
                         'button.abc_board_0_fastboot_mode')
        self.assertEqual(restored.command('B', 'reset', 'web').entity, 'switch.abc_board_2_reset')

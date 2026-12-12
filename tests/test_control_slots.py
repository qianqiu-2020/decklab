import json
from concurrent.futures import ThreadPoolExecutor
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
# The Go owner's acknowledgement for slot identification without a preselected UART.
SLOT_ANY_UART = {'slot_any_uart': True}


def slot(prefix, number=1):
    entity_prefix = f'{prefix.lower()}_board_{number}'
    return {'device': prefix, 'number': number, 'name': prefix, 'area': 'desk',
            'entities': {'reset': 'switch.' + entity_prefix + '_reset',
                         'enter-download': 'button.' + entity_prefix + '_fastboot_mode'}}


def check_batch_retries(requests):
    """Replay the batch panel's requests with and without a concurrent binding change."""
    for request in requests:
        case = ControlSlotsTests()
        try:
            case.setUp()
            origin, key, serial = request['origin'], request['key'], request['serial']
            row = slot('A', 0)
            case.inventory.return_value = {key: row}
            for bound in ('', serial):
                slots = {key: dict(row, serial=bound, allow_agent=False)} if bound else {}
                case.save_hardware({'home_assistant': {origin: {'controller_tokens': {'A': TOKEN}, 'slots': slots}}})
                before = case.settings.snapshot()['revision']
                result = case.slots.execute(request)
                if request['expected_serial'] != bound:
                    case.assertEqual(result['reason'], 'wiring-changed')
                    case.assertEqual(case.settings.snapshot()['revision'], before)
                else:
                    case.assertEqual(result['state'], 'saved')
                    case.assertIs(case.slot_row(key)['allow_agent'], False)
        finally:
            case.doCleanups()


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

    def test_scan_returns_the_task_slot_digest_without_changing_inventory_or_revision(self):
        live = self.scan()
        self.assertEqual(live['slots'][0]['slot_digest'], _slot_digest(URL, ONE))
        self.assertNotIn('slot_digest', self.slots.scans[live['scan']].inventory[ONE])
        self.assertEqual(live['revision'], self.slots.execute({})['revision'])
        self.assertEqual(self.scan(controller='controllerB')['slots'][0]['slot_digest'], _slot_digest(URL, TWO))
        self.save(live, {ONE: 'A'})
        saved = self.scan('', action='saved')
        self.assertEqual(saved['slots'][0]['slot_digest'], _slot_digest(URL, ONE))
        self.assertNotIn('slot_digest', self.slots.execute({})['bindings'][0])

    def test_empty_scan_revision_pins_current_wiring_and_rejects_stale_saves(self):
        self.save(self.scan(), {ONE: 'A'})
        current = self.slots.execute({})['revision']
        for action in ('discover', 'saved'):
            query = dict(action=action, origin=URL, controller='controllerA')
            for fields in ({}, {'revision': ''}, {'revision': None}):
                scan = self.slots.execute(dict(query, **fields))
                self.assertEqual(scan['revision'], current)
                self.assertEqual(self.slots.scans[scan['scan']].revision, current)
            with self.assertRaisesRegex(TaskError, '接线或配置已更新') as stale:
                self.slots.execute(dict(query, revision='old'))
            self.assertEqual(stale.exception.status, 409)
        self.save(self.scan(''), {ONE: 'B'})
        with self.assertRaisesRegex(TaskError, '接线或配置已更新') as stale:
            self.save(scan, {ONE: 'A'})
        self.assertEqual(stale.exception.status, 409)
        with self.assertRaisesRegex(TaskError, '槽位清单已过期') as stale:
            self.save(dict(scan, revision=self.slots.execute({})['revision']), {ONE: 'A'})
        self.assertEqual(stale.exception.status, 409)

    def test_edits_distinguish_missing_and_stale_revisions(self):
        for action in ('save', 'save-serial', 'remove-serial', 'number-serial', 'identify-slot'):
            for fields in ({}, {'revision': ''}):
                with self.subTest(action=action, fields=fields), self.assertRaisesRegex(TaskError, '缺少接线版本') as missing:
                    self.slots.execute(dict(action=action, **fields))
                self.assertEqual(missing.exception.status, 400)
            with self.assertRaisesRegex(TaskError, '接线或配置已更新') as stale:
                self.slots.execute(dict(action=action, revision='old'))
            self.assertEqual(stale.exception.status, 409)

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

    # Item 11: identification without a preselected UART and its auto-save.

    def slot_row(self, key):
        return next(row for row in self.slots.execute({'action': 'list'})['bindings'] if row['key'] == key)

    def test_auto_save_defaults_a_new_board_to_agent_access_and_keeps_the_same_board(self):
        self.save(self.scan(), {ONE: 'A'})        # saves controllerA's token, allow_agent True
        live = slot('controllerA')
        saved = self.slots.save_identified_slot(URL, ONE, 'A', inventory=live)
        self.assertEqual(saved['state'], 'saved')
        self.assertTrue(self.slot_row(ONE)['allow_agent'], 'same board keeps its AI permission')
        self.assertEqual(self.slots.save_identified_slot(URL, ONE, 'A', inventory=live)['revision'],
                         self.settings.snapshot()['revision'], 'an unchanged slot is not written again')
        saved = self.slots.save_identified_slot(URL, ONE, 'B', inventory=live)
        self.assertEqual(saved['state'], 'saved')
        row = self.slot_row(ONE)
        self.assertEqual((row['serial'], row['allow_agent']), ('B', True), 'a new board starts with AI permission')
        # The same board keeps an explicit denial.
        scan = self.scan()
        self.slots.execute(dict(action='save', scan=scan['scan'], revision=scan['revision'],
                                changes={ONE: {'serial': 'B', 'allow_agent': False}}))
        denied_revision = self.settings.snapshot()['revision']
        saved = self.slots.save_identified_slot(URL, ONE, 'B', inventory=live)
        self.assertEqual(saved['revision'], denied_revision)
        self.assertFalse(self.slot_row(ONE)['allow_agent'], 'same board keeps an explicit denial')
        self.assertEqual(self.manager.hardware.command('B', 'reset', 'web').key, ONE)
        replacement = self.slots.save_identified_slot(URL, ONE, 'A', inventory=live)
        self.assertNotEqual(replacement['revision'], denied_revision)
        self.assertEqual(self.settings.snapshot()['revision'], replacement['revision'])
        self.assertEqual((self.slot_row(ONE)['serial'], self.slot_row(ONE)['allow_agent']), ('A', True))

    def test_auto_save_with_an_expected_revision_refuses_a_foreign_change(self):
        self.save(self.scan(), {ONE: 'A'})
        revision = self.settings.snapshot()['revision']
        document = json.loads(json.dumps(self.settings.snapshot()['configuration']['documents']['hardware']))
        document['home_assistant'][URL]['slots'][ONE]['allow_agent'] = False
        self.settings.save({'version': 1, 'documents': {'hardware': document}}, revision)
        saved = self.slots.save_identified_slot(URL, ONE, 'B', inventory=slot('controllerA'),
                                                expected_revision=revision)
        self.assertEqual((saved['state'], saved['reason']), ('identity-bound-slot-unsaved', 'wiring-changed'))
        self.assertEqual(self.slot_row(ONE)['serial'], 'A')

    def test_auto_save_retries_one_revision_conflict_then_reports_pending_save(self):
        self.save(self.scan(), {ONE: 'A'})
        live = slot('controllerA')
        real = self.settings.save
        calls = []

        def conflicting(document, revision, **options):
            calls.append(revision)
            if len(calls) <= conflicts:
                from decklab_core.web_settings import SettingsError
                raise SettingsError('配置已被修改，请重新加载后再保存', 409)
            return real(document, revision, **options)

        for conflicts, state, serial in ((1, 'saved', 'B'), (2, 'identity-bound-slot-unsaved', 'A')):
            with self.subTest(conflicts=conflicts), patch.object(self.settings, 'save', side_effect=conflicting):
                calls.clear()
                saved = self.slots.save_identified_slot(URL, ONE, serial, inventory=live)
                self.assertEqual(saved['state'], state)
                self.assertEqual(len(calls), 2, 'one retry after re-reading the snapshot')
        self.assertEqual(saved, {'state': 'identity-bound-slot-unsaved', 'reason': 'revision-conflict',
                                 'message': '身份已绑定、槽位未保存'})
        self.assertEqual(self.slot_row(ONE)['serial'], 'B', 'a failed save leaves the saved slot unchanged')

    def pair_record(self, **changes):
        row = {'slot_digest': _slot_digest(URL, ONE), 'origin': URL, 'key': ONE,
               'controller': 'controllerA', 'slot_number': 1, 'by_path': 'fixture-uart',
               'name': 'controllerA', 'area': 'desk', 'entities': slot('controllerA')['entities']}
        row.update(changes)
        return row

    def save_hardware(self, document):
        revision = self.settings.snapshot()['revision']
        self.settings.save({'version': 1, 'documents': {'hardware': document}}, revision)
        self.manager.hardware = HardwareBook(document)

    def test_pair_only_record_saves_an_empty_or_offline_slot_after_serial_login(self):
        self.save_hardware({'home_assistant': {URL: {'controller_tokens': {'controllerA': TOKEN}, 'slots': {}}}})
        saved = self.slots.close_paired_slot(self.pair_record(), 'A')
        self.assertEqual(saved['state'], 'saved')
        self.assertEqual(self.slot_row(ONE)['serial'], 'A')
        self.assertTrue(self.slot_row(ONE)['allow_agent'], 'a newly identified board enables AI access')

        # A previous board that is offline may be replaced; one still online may not.
        previous = slot('controllerA')
        self.save_hardware({'home_assistant': {URL: {'controller_tokens': {'controllerA': TOKEN}, 'slots': {
            ONE: dict(previous, serial='B', allow_agent=True)}}}})
        self.connect_board('B')
        unsaved = self.slots.close_paired_slot(self.pair_record(), 'A')
        self.assertEqual((unsaved['state'], unsaved['reason']), ('identity-bound-slot-unsaved', 'board-busy'))
        self.assertEqual(self.slot_row(ONE)['serial'], 'B')
        del self.manager.boards['B'].connection
        self.assertEqual(self.slots.close_paired_slot(self.pair_record(), 'A')['state'], 'saved')
        self.assertEqual(self.slot_row(ONE)['serial'], 'A')

    def test_pair_only_record_with_another_digest_or_no_entities_stays_manual(self):
        self.save_hardware({'home_assistant': {URL: {'controller_tokens': {'controllerA': TOKEN}, 'slots': {}}}})
        mismatched = self.pair_record(key=TWO)
        self.assertEqual(self.slots.close_paired_slot(mismatched, 'A'),
                         {'state': 'identity-bound-slot-unsaved', 'reason': 'wiring-changed',
                          'message': '身份已绑定、槽位未保存'})
        self.assertEqual(self.slots.close_paired_slot(self.pair_record(origin='', key=''), 'A'),
                         {'state': 'identity-bound-slot-unsaved', 'reason': 'wiring-changed',
                          'message': '身份已绑定、槽位未保存'}, 'a pairing without slot ownership is still reported')
        self.assertEqual(self.slots.execute({})['bindings'], [])
        missing = self.pair_record(entities={})
        self.assertEqual(self.slots.close_paired_slot(missing, 'A'),
                         {'state': 'identity-bound-slot-unsaved', 'reason': 'wiring-changed',
                          'message': '身份已绑定、槽位未保存'})
        self.assertEqual(self.slots.execute({})['bindings'], [])

    def test_auto_save_never_moves_a_board_or_stores_an_unsaved_token(self):
        self.save(self.scan(), {ONE: 'A'})
        self.assertEqual(self.slots.save_identified_slot(URL, TWO, 'A', inventory=slot('controllerB')),
                         {'state': 'identity-bound-slot-unsaved', 'reason': 'token-not-saved',
                          'message': '身份已绑定、槽位未保存'})
        self.save(self.scan(TOKEN_B, controller='controllerB'), {TWO: 'B'})
        self.assertEqual(self.slots.save_identified_slot(URL, TWO, 'A', inventory=slot('controllerB'))['reason'],
                         'bound-elsewhere')
        self.manager.boards['A'].connection = SimpleNamespace(present=True, dev='COM8')
        self.assertEqual(self.slots.save_identified_slot(URL, ONE, 'C', inventory=slot('controllerA'))['reason'],
                         'board-busy', 'the previous board is still online')
        self.assertEqual(self.slot_row(ONE)['serial'], 'A')

    def test_retry_slot_save_writes_the_failed_slot_through_the_same_save(self):
        self.save(self.scan(), {ONE: 'A'})
        retried = self.slots.execute({'action': 'retry-slot-save', 'origin': URL, 'key': ONE, 'serial': 'B'})
        self.assertEqual(retried['state'], 'saved')
        self.assertTrue(retried['ok'])
        row = self.slot_row(ONE)
        self.assertEqual((row['serial'], row['allow_agent']), ('B', True),
                         'a board new to the slot starts with AI permission')
        # A receipt that failed because the save was denied keeps reporting
        # the same reason instead of pretending the slot is saved.
        self.manager.boards['C'] = SimpleNamespace(serial='C', label='C')
        self.save(self.scan(TOKEN_B, controller='controllerB'), {TWO: 'C'})
        unsaved = self.slots.execute({'action': 'retry-slot-save', 'origin': URL, 'key': ONE, 'serial': 'C'})
        self.assertEqual((unsaved['state'], unsaved['reason']),
                         ('identity-bound-slot-unsaved', 'bound-elsewhere'))
        self.assertEqual(self.slot_row(ONE)['serial'], 'B', 'a refused retry leaves the saved slot unchanged')

    def test_retry_slot_save_reads_the_entities_of_an_empty_slot(self):
        self.save(self.scan(), {})        # saves controllerA's token, binds nothing
        self.inventory.return_value = {ONE: slot('controllerA'), TWO: slot('controllerB'),
                                       'controllerA/2': slot('controllerA', 2)}
        retried = self.slots.execute({'action': 'retry-slot-save', 'origin': URL,
                                      'key': 'controllerA/2', 'serial': 'B'})
        self.assertEqual(retried['state'], 'saved')
        row = self.slot_row('controllerA/2')
        self.assertEqual((row['serial'], row['allow_agent']), ('B', True))
        self.assertEqual(row['entities'], slot('controllerA', 2)['entities'],
                         'the repair writes the controller entities a scan would have supplied')
        # A controller that no longer lists the slot cannot supply its
        # entities; the repair says so instead of writing a half configuration.
        self.inventory.reset_mock()
        self.inventory.return_value = {ONE: slot('controllerA'), TWO: slot('controllerB')}
        with self.assertRaisesRegex(TaskError, '没有读到这个槽位的控制实体'):
            self.slots.execute({'action': 'retry-slot-save', 'origin': URL,
                                'key': 'controllerA/3', 'serial': 'B'})
        # Without a saved controller token there is nothing to read the slot
        # from, so the existing token-not-saved answer stays.
        self.inventory.reset_mock()
        self.inventory.return_value = {ONE: slot('controllerA'), TWO: slot('controllerB'),
                                       'controllerB/2': slot('controllerB', 2)}
        unsaved = self.slots.execute({'action': 'retry-slot-save', 'origin': URL,
                                      'key': 'controllerB/2', 'serial': 'B'})
        self.assertEqual((unsaved['state'], unsaved['reason']),
                         ('identity-bound-slot-unsaved', 'token-not-saved'))
        self.inventory.assert_not_called()

    def test_retry_slot_save_checks_binding_during_discovery_and_allows_independent_slots(self):
        self.save(self.scan(), {})
        request = dict(action='retry-slot-save', origin=URL, key=ONE, serial='B', expected_serial='', allow_agent=True)
        second = 'controllerA/2'
        self.inventory.return_value[second] = slot('controllerA', 2)
        self.assertEqual(self.slots.execute(dict(request, key=second, serial='A'))['state'], 'saved')
        self.assertEqual(self.slots.execute(request)['state'], 'saved')
        self.assertTrue(self.slot_row(ONE)['allow_agent'])
        self.slots.execute(dict(request, expected_serial='B', allow_agent=False))
        self.assertTrue(self.slot_row(ONE)['allow_agent'])
        self.save(self.scan(), {ONE: ''})
        scan = self.scan()

        def changed(*args):
            self.slots.execute(dict(action='save', revision=scan['revision'], scan=scan['scan'],
                                    changes={ONE: {'serial': 'B', 'allow_agent': False}}))
            return self.inventory.return_value

        self.inventory.side_effect = changed
        self.assertEqual(self.slots.execute(request)['reason'], 'wiring-changed')
        self.assertFalse(self.slot_row(ONE)['allow_agent'])

    def test_retry_slot_save_rejects_an_invalid_slot_or_request(self):
        for request in (
                {'action': 'retry-slot-save', 'origin': URL, 'key': 'controllerA/9', 'serial': 'A'},
                {'action': 'retry-slot-save', 'origin': URL, 'key': 'controllerA', 'serial': 'A'},
                {'action': 'retry-slot-save', 'origin': URL, 'key': ONE, 'serial': ''},
                {'action': 'retry-slot-save', 'origin': URL, 'key': ONE, 'serial': 'A', 'allow_agent': 1},
                {'action': 'retry-slot-save', 'origin': URL, 'key': ONE, 'serial': 'A', 'expected_serial': ''},
                {'action': 'retry-slot-save', 'origin': URL, 'key': ONE, 'serial': 'A', 'extra': True}):
            with self.subTest(request=request), self.assertRaises(TaskError) as raised:
                self.slots.execute(request)
            self.assertIn(raised.exception.status, (400,))
        with self.assertRaisesRegex(TaskError, 'Home Assistant 根地址'):
            self.slots.execute({'action': 'retry-slot-save', 'origin': 'not a url', 'key': ONE, 'serial': 'A'})

    def test_without_the_exclusive_lock_identification_still_requires_a_preselected_uart(self):
        scan = self.scan(TOKEN_B, controller='controllerB')
        request = dict(action='identify-slot', revision=scan['revision'], scan=scan['scan'], slot=TWO,
                       request_id='fixture-onboarding-2')
        # Python registry mode: no Go owner, so no exclusive USB enumeration lock.
        with self.assertRaisesRegex(TaskError, '无法独占 USB 枚举，请先选择待识别串口') as raised:
            self.slots.execute(request)
        self.assertEqual(raised.exception.status, 409)
        with self.assertRaisesRegex(TaskError, '无法独占 USB 枚举，无法复位核对槽位'):
            self.slots.execute(dict(request, action='verify-slot'))
        # A Go owner without the control-download operation (older component).
        from decklab_core import native_slot_control
        owner = SimpleNamespace(supports_board=True)
        self.manager.tasks = SimpleNamespace(registry_owner=owner)
        with self.assertRaisesRegex(TaskError, '请先选择待识别串口'):
            native_slot_control.start(self.slots, request)
        # A v1.19.184 Go owner has control-download but rejects slot_control
        # any_uart and verify; without its slot_any_uart flag the request
        # stops with the documented 409 before any reset.
        for ready in (None, {}, {'probe_link_binding': True}, {'slot_any_uart': False}):
            with self.subTest(ready=ready):
                owner = Mock(supports_board=True, ready=ready)
                self.manager.tasks = SimpleNamespace(registry_owner=owner)
                with self.assertRaisesRegex(TaskError, '请先选择待识别串口') as raised:
                    native_slot_control.start(self.slots, request)
                self.assertEqual(raised.exception.status, 409)
                with self.assertRaisesRegex(TaskError, '无法复位核对槽位'):
                    native_slot_control.start(self.slots, dict(request, action='verify-slot'), verify=True)
                owner.start_board.assert_not_called()
                owner.match_board_request.assert_not_called()
        self.assertTrue(native_slot_control.any_uart_available(
            SimpleNamespace(registry_owner=Mock(supports_board=True, ready=SLOT_ANY_UART))))

    def test_missing_slot_or_scan_is_an_invalid_request_not_a_changed_wiring(self):
        from decklab_core import native_slot_control
        self.manager.tasks = SimpleNamespace(registry_owner=Mock(supports_board=True))
        for missing in ('slot', 'scan'):
            request = dict(action='identify-slot', revision='r', scan='s', slot=TWO, request_id='fixture-request-3')
            del request[missing]
            with self.subTest(missing=missing), self.assertRaisesRegex(TaskError, '请选择槽位') as raised:
                native_slot_control.start(self.slots, request)
            self.assertEqual(raised.exception.status, 400)

    def test_verification_refuses_reset_only_unbound_and_busy_slots(self):
        from decklab_core import native_slot_control
        reset_only = {ONE: dict(slot('controllerA'), entities={'reset': 'switch.controllera_board_1_reset'}),
                      TWO: slot('controllerB')}
        self.inventory.return_value = reset_only
        self.save(self.scan(), {ONE: 'A'})
        self.save(self.scan(TOKEN_B, controller='controllerB'), {TWO: 'B'})
        tasks = self.manager.tasks = SimpleNamespace(registry_owner=Mock(supports_board=True, ready=SLOT_ANY_UART),
                                                     store=Mock(request_digest=Mock(return_value='d' * 64)))
        tasks.registry_owner.match_board_request.return_value = None

        def verify(key, controller):
            scan = self.scan(TOKEN if controller == 'controllerA' else TOKEN_B, controller=controller)
            return native_slot_control.start(self.slots, dict(
                action='verify-slot', revision=scan['revision'], scan=scan['scan'], slot=key,
                request_id='fixture-verify-1'), verify=True)

        with self.assertRaisesRegex(TaskError, '支持下载模式的槽位') as raised:
            verify(ONE, 'controllerA')
        self.assertEqual(raised.exception.status, 409)
        self.slots.in_use.add('B')
        with self.assertRaisesRegex(TaskError, '仍被控制任务占用') as raised:
            verify(TWO, 'controllerB')
        self.assertEqual(raised.exception.status, 423)
        self.assertFalse(hasattr(raised.exception, 'blocking_task_id'))
        self.slots.in_use.discard('B')
        stale = self.scan(TOKEN_B, controller='controllerB')
        self.slots.scans.pop(stale['scan'])
        with self.assertRaisesRegex(TaskError, '重新检测') as raised:
            native_slot_control.start(self.slots, dict(action='verify-slot', revision=stale['revision'],
                                                       scan=stale['scan'], slot=TWO, request_id='fixture-expired'),
                                      verify=True)
        self.assertEqual(raised.exception.status, 409)
        # A slot without a bound board has nothing to verify.
        self.inventory.return_value = {**reset_only, 'controllerB/2': slot('controllerB', 2)}
        with self.assertRaisesRegex(TaskError, '尚未绑定板卡'):
            verify('controllerB/2', 'controllerB')
        # A preselected UART is not part of a verification.
        scan = self.scan(TOKEN_B, controller='controllerB')
        with self.assertRaisesRegex(TaskError, '请求无效'):
            native_slot_control.start(self.slots, dict(action='verify-slot', revision=scan['revision'],
                                                       scan=scan['scan'], slot=TWO, request_id='fixture-verify-2',
                                                       key='k', connection_id='c'), verify=True)

    def test_local_blocker_is_a_visible_running_control_on_the_same_board(self):
        self.save(self.scan(), {ONE: 'A'})
        scan = self.scan()
        owner = Mock(supports_board=True, ready=SLOT_ANY_UART)
        owner.match_board_request.return_value = None
        self.manager.tasks = SimpleNamespace(registry_owner=owner, store=Mock(request_digest=Mock(return_value='d' * 64)))
        payload = dict(revision=scan['revision'], scan=scan['scan'], slot=ONE, request_id='fixture-busy')
        command = self.manager.hardware.command('A', 'reset', 'web')
        task_id = 'c' * 24
        task = dict(id=task_id, state='running', kind='hardware-reset', board_targets=['A'], actor='agent/fixture',
                    client_id='private-client')
        owner.query.return_value = {'task': task}
        with self.slots.using('A', 'reset', command, task_id=task_id):
            with self.assertRaises(TaskError):
                with self.slots.using('A', 'reset', command, task_id='e' * 24):
                    self.fail('second reservation succeeded')
            for action in ('identify-slot', 'verify-slot'):
                with self.assertRaises(TaskError) as raised:
                    self.slots.execute(dict(payload, action=action))
                owner.query.assert_called_with(actor='web', task_id=task_id, serial='A')
                self.assertEqual((raised.exception.status, raised.exception.blocking_task_id), (423, task_id))
                self.assertTrue(str(raised.exception).endswith(f'未发送控制请求（阻塞任务：{task_id}）'))
                self.assertNotIn('private-client', str(raised.exception))
                self.assertNotIn(task['actor'], str(raised.exception))
            owner.query.reset_mock()
            with self.assertRaises(TaskError) as denied:
                self.slots.execute(dict(payload, action='verify-slot', actor='agent/other'))
            self.assertEqual(denied.exception.status, 403)
            owner.query.assert_not_called()
            for change in (dict(id='d' * 24), dict(state='completed'), dict(board_targets=['B']),
                           dict(state='failed', outcome='unknown', result={'cleanup_confirmed': False}),
                           dict(kind='identify'), None):
                owner.query.return_value = {'task': dict(task, **(change or {}))}
                owner.query.side_effect = None if change else TaskError('task not found', 404)
                with self.assertRaises(TaskError) as raised:
                    self.slots.execute(dict(payload, action='verify-slot'))
                self.assertEqual(raised.exception.status, 423)
                self.assertFalse(hasattr(raised.exception, 'blocking_task_id'))
                self.assertNotIn(task_id, str(raised.exception))
        self.assertNotIn('A', self.slots.in_use_tasks)
        self.assertNotIn('A', self.slots.in_use)

    def test_online_identification_shows_only_a_visible_board_resource_holder(self):
        self.save(self.scan(), {ONE: 'A'})
        scan = self.scan()
        owner = Mock(supports_board=True, ready=SLOT_ANY_UART)
        owner.match_board_request.return_value = None
        self.manager.tasks = SimpleNamespace(registry_owner=owner, store=Mock(request_digest=Mock(return_value='d' * 64)))
        payload = dict(action='identify-slot', revision=scan['revision'], scan=scan['scan'], slot=ONE,
                       request_id='fixture-online')
        task_id = 'b' * 24
        active = dict(id=task_id, state='running', kind='adb-command', targets=[{'serial': 'A'}])
        holder = TaskError('board operation or recovery hold is active', 423, blocking_task_id=task_id)
        with patch.object(self.slots, '_online', return_value=True):
            for error, reply, expected in (
                    (holder, {'task': active}, task_id),
                    (holder, TaskError('task not found', 404), None),
                    (holder, {'task': dict(active, id='f' * 24)}, None),
                    (None, {'task': active}, None)):
                owner.board_lease.side_effect = error
                owner.query.side_effect = [reply]
                with self.assertRaises(TaskError) as caught:
                    self.slots.execute(payload)
                self.assertEqual(caught.exception.status, 423)
                self.assertEqual(getattr(caught.exception, 'blocking_task_id', None), expected)
                self.assertEqual(task_id in str(caught.exception), bool(expected))
                self.assertIn('未发送控制请求', str(caught.exception))
                owner.board_lease.assert_called_with('serial-access', serial='A', actor='service')
                if error:
                    owner.query.assert_called_with(actor='web', task_id=task_id, serial='A')

    def test_blocker_lookup_never_holds_device_or_slot_locks(self):
        self.save(self.scan(), {ONE: 'A'})
        scan = self.scan()
        owner = Mock(supports_board=True, ready=SLOT_ANY_UART)
        owner.match_board_request.return_value = None
        self.manager.tasks = Mock(registry_owner=owner)
        self.manager.tasks.store.request_digest.return_value = 'd' * 64
        payload = dict(action='identify-slot', revision=scan['revision'], scan=scan['scan'], slot=ONE,
                       request_id='fixture-slow-holder')
        task_id = 'b' * 24
        online = self.manager.boards['A'].connection = SimpleNamespace(present=True)
        hold, receipt = threading.Event(), threading.Event()
        resume_hold, resume_receipt = threading.Event(), threading.Event()

        def check_hold(*args, **kwargs):
            hold.set()
            resume_hold.wait(5)
            raise TaskError('board operation or recovery hold is active', 423, blocking_task_id=task_id)

        def query(**kwargs):
            receipt.set()
            resume_receipt.wait(5)
            return {'task': {'id': task_id}}

        owner.board_lease.side_effect = check_hold
        owner.query.side_effect = query
        with ThreadPoolExecutor(max_workers=1) as pool:
            refusal = pool.submit(self.slots.execute, payload)
            try:
                for event, resume in ((hold, resume_hold), (receipt, resume_receipt)):
                    self.assertTrue(event.wait(2))
                    for lock in (self.manager.lock, self.slots.lock):
                        self.assertTrue(lock.acquire(blocking=False))
                        lock.release()
                    # The reason for refusing can disappear during this lookup.
                    # Never run admission again merely to explain the refusal.
                    online.present = False
                    resume.set()
                with self.assertRaises(TaskError) as caught:
                    refusal.result(2)
            finally:
                resume_hold.set()
                resume_receipt.set()
        self.assertEqual((caught.exception.status, caught.exception.blocking_task_id), (423, task_id))
        self.manager.tasks.start_board.assert_not_called()

    def test_verification_of_an_occupied_board_reports_the_blocking_task(self):
        from decklab_core import native_slot_control
        self.save(self.scan(TOKEN_B, controller='controllerB'), {TWO: 'B'})
        self.manager.boards['B'].connection = SimpleNamespace(present=True, dev='COM9')   # online is allowed
        blocked = TaskError('board task is still active', 423)
        blocked.blocking_task_id = 'b' * 24
        tasks = self.manager.tasks = SimpleNamespace(registry_owner=Mock(supports_board=True, ready=SLOT_ANY_UART),
                                                     store=Mock(request_digest=Mock(return_value='d' * 64)))
        tasks.registry_owner.match_board_request.return_value = None
        tasks.registry_owner.query.return_value = {'task': {'id': 'b' * 24, 'state': 'running'}}
        tasks.start_board = Mock(side_effect=blocked)
        scan = self.scan(TOKEN_B, controller='controllerB')
        with patch('decklab_core.flash_tasks._discovery', return_value=Mock(argv=('fixture',))), \
                patch('decklab_core.native_slot_control.executor_capabilities', return_value={'eeprom_identity'}), \
                self.assertRaises(TaskError) as raised:
            self.slots.execute(dict(action='verify-slot', revision=scan['revision'], scan=scan['scan'], slot=TWO,
                                    request_id='fixture-verify-3'))
        self.assertEqual((raised.exception.status, raised.exception.blocking_task_id), (423, 'b' * 24))
        self.assertIn('已有任务在排队或运行，本次未发送控制请求', str(raised.exception))
        self.assertTrue(str(raised.exception).endswith('（阻塞任务：' + 'b' * 24 + '）'))
        controller = tasks.start_board.call_args.kwargs['slot_control']
        self.assertEqual((controller['prior_serial'], controller['verify'], controller['any_uart']), ('B', True, True))
        tasks.start_board.side_effect = TaskError('board operation or recovery hold is active', 423,
                                                  blocking_task_id='b' * 24)
        with patch('decklab_core.flash_tasks._discovery', return_value=Mock(argv=('fixture',))), \
                patch('decklab_core.native_slot_control.executor_capabilities', return_value={'eeprom_identity'}), \
                self.assertRaises(TaskError) as held:
            self.slots.execute(dict(action='verify-slot', revision=scan['revision'], scan=scan['scan'], slot=TWO,
                                    request_id='fixture-verify-held'))
        self.assertEqual(str(held.exception), '所需资源被任务占用或等待恢复，本次未发送控制请求（阻塞任务：' + 'b' * 24 + '）')
        tasks.start_board.side_effect = blocked
        # Unreadable or unrelated history cannot establish the blocker, even
        # when the other task looks like it needs manual recovery.
        unrelated = dict(id='e' * 24, state='failed', outcome='unknown', result={'cleanup_confirmed': False})
        for reply in (TaskError('task not found', 404), {'task': unrelated}):
            tasks.registry_owner.query.side_effect = [reply]
            with patch('decklab_core.flash_tasks._discovery', return_value=Mock(argv=('fixture',))), \
                    patch('decklab_core.native_slot_control.executor_capabilities', return_value={'eeprom_identity'}), \
                    self.assertRaises(TaskError) as hidden:
                self.slots.execute(dict(action='verify-slot', revision=scan['revision'], scan=scan['scan'], slot=TWO,
                                        request_id='fixture-verify-4'))
            self.assertEqual(hidden.exception.status, 423)
            self.assertFalse(hasattr(hidden.exception, 'blocking_task_id'))
            self.assertNotIn('b' * 24, str(hidden.exception))
            self.assertNotIn(unrelated['id'], str(hidden.exception))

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

"""Batch identification: the owner channel and the collector worker, all mocked."""
from pathlib import Path
from types import SimpleNamespace
import tempfile
import time
import unittest
from unittest.mock import Mock, patch


TASK = 'a' * 24


def _owner(directory):
    from decklab_core.native_registry_owner import NativeRegistryOwner
    owner = NativeRegistryOwner('gateway', SimpleNamespace(path=Path(directory) / 'station.lock'), 17)
    owner._proc = Mock()
    owner._runtime = 'station'
    owner._runtime_taken = True
    return owner


class IdentifyBatchChannelTests(unittest.TestCase):
    def call(self, replies, *calls):
        with tempfile.TemporaryDirectory() as directory:
            owner = _owner(directory)
            with patch.object(owner, '_attachment_loss', return_value=None), \
                    patch.object(owner, '_dispatch', side_effect=replies) as dispatch, \
                    patch.object(owner, '_fail_channel') as abort:
                results = []
                for action, params in calls:
                    try:
                        results.append(owner.identify_batch(action, **params))
                    except Exception as error:  # noqa: BLE001 - the test inspects it
                        results.append(error)
                return results, dispatch, abort

    def test_actions_reach_the_identify_batch_operation(self):
        results, dispatch, abort = self.call([
            {'version': 1, 'status': 200, 'identify_batch': {}},
            {'version': 1, 'status': 200, 'identify_batch': {'task_id': TASK, 'replayed': False}},
            {'version': 1, 'status': 200, 'identify_batch': {'proceed': True}},
            {'version': 1, 'status': 200, 'identify_batch': {'changed': True}},
            {'version': 1, 'status': 200, 'identify_batch': {'identity_conflicts': ['SN-EXAMPLE-1']}},
        ], ('match', {}), ('accept', {}), ('prepare-slot', {'task_id': TASK, 'slot': 0}),
            ('controller', {'task_id': TASK}), ('commit', {'task_id': TASK}))
        self.assertEqual(results[0], {})
        self.assertEqual(results[1], {'task_id': TASK, 'replayed': False})
        self.assertEqual(results[2], {'proceed': True})
        self.assertEqual(results[4]['identity_conflicts'], ['SN-EXAMPLE-1'])
        sent = [call.args[0] for call in dispatch.call_args_list]
        self.assertEqual({request['operation'] for request in sent}, {'identify-batch'})
        self.assertEqual([request['action'] for request in sent],
                         ['match', 'accept', 'prepare-slot', 'controller', 'commit'])
        abort.assert_not_called()

    def test_slot_diagnosis_ack_keeps_channel_open(self):
        results, _, abort = self.call([{'version': 1, 'status': 200, 'identify_batch': {'changed': True}}],
                                      ('slot-diagnosis', {'task_id': TASK, 'slot': 0, 'diagnosis': _diagnosis('ok')}))
        self.assertEqual(results, [{'changed': True}])
        abort.assert_not_called()

    def test_known_refusals_keep_the_channel_open(self):
        from decklab_core.tasks import TaskError
        results, _, abort = self.call([
            {'version': 1, 'status': 409, 'detail': 'task cancelled'},
            {'version': 1, 'status': 423, 'detail': 'station USB enumeration is in use by another identification or flash task',
             'blocking_task_id': 'b' * 24},
            {'version': 1, 'status': 429, 'detail': 'too many active tasks'},
        ], ('finish-slot', {'task_id': TASK}), ('accept', {'worker_capacity': {'active': 0, 'limit': 4}}),
            ('accept', {'worker_capacity': {'active': 4, 'limit': 4}}))
        self.assertIsInstance(results[0], TaskError)
        self.assertEqual((results[0].status, str(results[0])), (409, 'task cancelled'))
        self.assertEqual((results[1].status, results[1].blocking_task_id), (423, 'b' * 24))
        self.assertEqual(results[2].status, 429)
        abort.assert_not_called()

    def test_a_malformed_mutation_reply_closes_the_channel(self):
        from decklab_core.tasks import RegistryOutcomeUnknown
        _, _, abort = self.call([
            {'version': 1, 'status': 200, 'identify_batch': {'receipt': 'not-a-receipt'}},
        ], ('bind-slot', {'task_id': TASK}))
        abort.assert_called()
        results, _, _ = self.call([{'version': 1, 'status': 503}], ('bind-slot', {'task_id': TASK}))
        self.assertIsInstance(results[0], RegistryOutcomeUnknown)

    def test_python_registry_mode_has_no_batch_channel(self):
        from decklab_core.tasks import RegistryUnavailable
        with tempfile.TemporaryDirectory() as directory:
            owner = _owner(directory)
            owner._runtime = 'desktop'
            with self.assertRaises(RegistryUnavailable):
                owner.identify_batch('match', actor='web')


SERIAL_A, SERIAL_B, SERIAL_C = 'SN-EXAMPLE-1', 'SN-EXAMPLE-2', 'SN-EXAMPLE-3'
DIAGNOSIS_FIELDS = ('version', 'code', 'severity', 'step', 'mode', 'identity_status', 'serial', 'uart_port',
                    'usb_path', 'target_id', 'target_generation', 'checks', 'actions', 'rotation')


def _diagnosis(code):
    document = {field: '' for field in DIAGNOSIS_FIELDS}
    document.update(version=1, code=code, checks=[{}] * 8, actions=[], rotation=None)
    return document


def _console(port, serial=''):
    import threading
    return SimpleNamespace(present=True, fd=3, stop=threading.Event(), by_path=port, dev='/dev/tty' + port,
                           serial=serial, connection_id=(port.lower() * 24)[:24], simulated=False,
                           controller_role=None, operation_lock=threading.Lock(),
                           file_transfer=SimpleNamespace(active=False))


class FakeGo:
    """The Go identify-batch steps, reduced to what the worker observes."""

    def __init__(self, world):
        self.world = world
        self.calls = []
        self.supports_board = True
        self.ready = {'identify_batch': True}
        self.receipts = {}

    def identify_batch(self, action, **params):
        self.calls.append((action, params))
        world = self.world
        if action in world.refuse:
            raise world.refuse[action]
        if action == 'match':
            return {}
        if action == 'accept':
            return {'task_id': TASK, 'replayed': False}
        slot = params.get('slot')
        if action == 'prepare-slot':
            if slot in world.skip:
                receipt = {'slot': slot, 'status': 'skipped', 'code': 'prior-board-busy',
                           'blocked_by': ['task'], 'blocking_task_id': 'c' * 24}
                self.receipts[slot] = receipt
                return {'proceed': False, 'receipt': receipt}
            return {'proceed': True}
        if action == 'finish-slot':
            receipt = {'slot': slot, 'status': params['status'], 'code': params['code']}
            if params['status'] == 'probed':
                receipt['serial'] = world.serials[slot]
                receipt['uart_connection_id'] = world.echo[slot][0].connection_id
            self.receipts[slot] = receipt
            return {'receipt': receipt}
        if action == 'commit':
            probed = [r['serial'] for r in self.receipts.values() if r['status'] == 'probed']
            conflicts = sorted({serial for serial in probed if probed.count(serial) > 1})
            for receipt in self.receipts.values():
                if receipt.get('serial') in conflicts:
                    receipt.update(status='conflict', code='duplicate-serial-in-batch')
            return {'identity_conflicts': conflicts} if conflicts else {}
        if action == 'bind-slot':
            receipt = self.receipts[slot]
            if receipt['uart_connection_id'] not in params['live_console_ids']:
                receipt.update(status='failed', code='console-changed')
                return {'receipt': dict(receipt)}
            receipt.update(world.bind.get(slot, {'status': 'bound'}))
            receipt.update(identity={'serial': receipt['serial'], 'connection_id': receipt['uart_connection_id']},
                           slot_binding={'state': 'pending-save'})
            return {'receipt': dict(receipt)}
        if action == 'slot-diagnosis':
            self.receipts[slot]['diagnosis'] = params['diagnosis']
            return {'changed': True}
        if action == 'slot-binding':
            receipt = self.receipts[slot]
            receipt['slot_binding'] = params['slot_binding']
            return {'receipt': dict(receipt)}
        return {'changed': True}

    def wiring_diagnosis(self, action, evidence):
        echo = (evidence.get('echo') or {}).get('status')
        if (evidence.get('binding') or {}).get('status') == 'bound':
            result = _diagnosis('ok')
            result['checks'][-1] = {'step': 'binding', 'status': 'ok', 'code': 'binding-done'}
            result['uart_port'] = evidence['echo']['consoles'][0]['dev']
            return result
        result = _diagnosis({'none': 'uart-not-wired', 'ambiguous': 'uart-ambiguous'}.get(echo, 'unknown'))
        if echo == 'unique':
            result['checks'][-1] = {'step': 'binding', 'status': 'pending', 'code': ''}
        return result

    def params(self, name):
        return [params for action, params in self.calls if action == name]


class BatchWorld:
    def __init__(self, slots=(0, 1), *, prior=None, allow_agent=False, restore_os=False):
        import threading
        from decklab_core import native_batch_identify as batch
        self.refuse, self.skip, self.bind, self.readers, self.control = {}, set(), {}, {}, {}
        self.serials = {slot: f'SN-EXAMPLE-{slot + 1}' for slot in slots}
        self.consoles = {slot: _console(f'PORT_{chr(65 + slot)}') for slot in slots}
        self.echo = {slot: [self.consoles[slot]] for slot in slots}
        self.go = FakeGo(self)
        self.document = {'home_assistant': {}}
        self.revision = 'r' * 64
        self.reader_request = ''
        world = self
        self.settings = SimpleNamespace(snapshot=lambda **_: {'revision': world.revision})
        self.manager = SimpleNamespace(
            lock=threading.RLock(), devices={c.by_path: c for c in self.consoles.values()},
            hardware=SimpleNamespace(document=self.document), board_registry=None,
            console_links=SimpleNamespace(start=lambda *args, **kwargs: 'nonce-example', finish=self.finish_links,
                                          cancel=lambda token: None),
            bind_linked_console=Mock(), apply_batch_rotation=Mock(),
            tasks=SimpleNamespace(registry_owner=self.go, store=SimpleNamespace(
                get=lambda task_id: world.readers[task_id], request_digest=lambda document: 'd' * 64)))
        self.service = SimpleNamespace(manager=self.manager, lock=threading.RLock(), in_use=set(),
                                       settings=self.settings, save_identified_slot=Mock(side_effect=self.save))
        self.saved, self.unsaved = [], {}
        self.discovery = SimpleNamespace(manager=self.manager, argv=('executor',), executor=SimpleNamespace(
            discover=lambda argv, **params: {'devices': [{'device': params['device'], 'mode': 'loader',
                                                          'link_sent': True}]}))
        prior = prior or {}
        plans = [batch.SlotPlan(slot, f'ctl/{slot}', str(slot) * 64, prior.get(slot, ''),
                                f'button.board_{slot}_fastboot', f'button.board_{slot}_reset', {'number': slot})
                 for slot in slots]
        self.batch = batch.Batch(self.service, self.go, origin='http://ha.example.test', token='t', controller='ctl',
                                 plans=plans, allow_agent=allow_agent, restore_os=restore_os, client='client-1',
                                 document=self.document, revision=self.revision, discovery=self.discovery,
                                 capabilities=('eeprom_identity',))
        self.current = None
        self.target_scans, self.wait_before = [], []
        self.wait_failure, self.wait_boot_output, self.wait_observed = {}, {}, {}
        self.context = SimpleNamespace(id=TASK, cancelled=threading.Event())
        self.context.check = self.check

    def save(self, origin, key, serial, **options):
        if options.get('expected_revision', self.revision) != self.revision:
            return {'state': 'identity-bound-slot-unsaved', 'reason': 'wiring-changed',
                    'message': '接线清单已变化'}
        self.saved.append((key, serial, options))
        if serial in self.unsaved:
            return {'state': 'identity-bound-slot-unsaved', 'reason': self.unsaved[serial], 'message': '身份已绑定、槽位未保存'}
        # A real save moves the settings revision.
        self.revision = str(len(self.saved)) * 64
        return {'state': 'saved', 'revision': self.revision}

    def check(self):
        from decklab_core.tasks import TaskCancelled
        if self.context.cancelled.is_set():
            raise TaskCancelled('task cancelled')

    def finish_links(self, token, settle):
        return list(self.echo[self.current])

    def send(self, plan, check, outcome):
        from decklab_core.tasks import TaskError
        self.current = plan.slot
        behaviour = self.control.get(plan.slot, 'ack')
        if isinstance(behaviour, Exception):
            raise behaviour
        if behaviour == 'offline':
            from decklab_core.tasks import ControllerUnreachable
            raise ControllerUnreachable('Home Assistant 连接失败或回执无效', 502)
        outcome('issued')
        if behaviour == 'lost':
            outcome('unknown')
            raise TaskError('Home Assistant 回执无效；操作结果未知', 502)
        outcome('acknowledged')

    def run(self):
        from decklab_core import native_batch_identify as batch
        world = self

        def wait(discovery, console, before, observer=None, evidence=None, discard=None, observe=None):
            world.wait_before.append(set(before))
            slot = world.current
            for key in world.wait_observed.get(slot, ()):
                if observe is not None:
                    observe(key)
            if evidence is not None:
                evidence.boot_output([{'connection_id': device.connection_id, 'dev': device.dev,
                                       'by_path': device.by_path, 'serial': device.serial,
                                       'marker': marker, 'elapsed_ms': 100}
                                      for device, marker in world.wait_boot_output.get(slot, ())])
            if slot in world.wait_failure:
                from decklab_core.tasks import TaskError
                raise TaskError(world.wait_failure[slot], 409)
            return {'id': 't' * 24, 'generation': f'{world.current}' * 24, 'document': {'device': 'USB-EXAMPLE'}}

        class Reader:
            def __init__(self, discovery, binding, actor, link_probe=None):
                self.binding, self.link_probe = binding, link_probe
                self.generation = binding.target_generation
                self.task_id = ('r' + str(world.current)) * 12

            def call(self, action, **params):
                world.reader_request = params['request_id']

            def run(self, context):
                from decklab_core.tasks import TaskError
                try:
                    self.link_probe(self.binding, context.check)
                    self.link_probe.record_verified()
                    world.readers[self.task_id] = {'state': 'completed', 'result': {
                        'serial': world.serials[world.current], 'target_generation': self.generation,
                        'cleanup_confirmed': True}}
                except TaskError as error:
                    world.readers[self.task_id] = {'state': 'failed', 'error': str(error),
                                                   'result': {'cleanup_confirmed': True}}

        def targets(discovery):
            return world.target_scans.pop(0) if world.target_scans else []

        with patch.object(batch, 'BootOutputObserver', lambda: Mock(poll=Mock(return_value=[]))), \
                patch.object(batch, '_targets', side_effect=targets), \
                patch.object(batch, '_wait_for_new_target', side_effect=wait), \
                patch.object(batch, 'EEPROMTask', Reader), \
                patch.object(batch, '_selector', side_effect=lambda value: value), \
                patch.object(batch, '_encoded', side_effect=lambda value: value), \
                patch('decklab_core.native_slot_control._selector', side_effect=lambda value: value), \
                patch('decklab_core.devices.port_history_alias', return_value=''), \
                patch.object(batch.Batch, 'send', lambda _, plan, check, outcome: world.send(plan, check, outcome)):
            return self.batch.run(self.context)

    def wrap(self, after):
        """Run ``after(action)`` once each Go step has answered."""
        original = self.go.identify_batch

        def step(action, **params):
            reply = original(action, **params)
            after(action)
            return reply

        self.go.identify_batch = step


def acknowledge_reset(check, outcome):
    outcome('issued')
    outcome('acknowledged')


class BatchWorkerTests(unittest.TestCase):
    def test_busy_original_board_is_skipped_without_a_command(self):
        world = BatchWorld(prior={0: SERIAL_C})
        world.skip.add(0)
        world.run()
        self.assertEqual({params['slot'] for params in world.go.params('controller')}, {1})
        self.assertEqual(world.go.receipts[0]['status'], 'skipped')
        self.assertEqual(world.go.receipts[0]['blocking_task_id'], 'c' * 24)
        self.assertEqual(world.go.receipts[1]['status'], 'bound')

    def test_zero_and_several_echoes_fail_only_their_slot_with_a_diagnosis(self):
        world = BatchWorld(slots=(0, 1, 2))
        world.echo[0] = []
        world.echo[1] = [world.consoles[1], world.consoles[2]]
        world.run()
        finished = {params['slot']: params for params in world.go.params('finish-slot')}
        self.assertEqual((finished[0]['status'], finished[0]['code']), ('failed', 'uart-not-wired'))
        self.assertEqual((finished[1]['status'], finished[1]['code']), ('failed', 'uart-ambiguous'))
        self.assertEqual(finished[0]['diagnosis']['code'], 'uart-not-wired')
        self.assertEqual(finished[2]['status'], 'probed')
        self.assertEqual(world.reader_request, f'identify-usb-{TASK}-slot2')
        self.assertEqual([params['slot'] for params in world.go.params('bind-slot')], [2])
        self.assertTrue(world.batch.cleanup_confirmed)

    def test_a_target_enumerated_before_the_acknowledgement_is_discarded(self):
        # A late enumeration from the previous slot's reset must not become
        # this slot's board; only post-acknowledgement targets count.
        world = BatchWorld(slots=(0,))
        straggler = {'target_id': 's' * 24, 'target_generation': 'g' * 24}
        world.target_scans = [[], [straggler]]
        world.run()
        self.assertEqual(world.go.params('discard-candidate'), [
            {'task_id': TASK, 'actor': 'web', 'slot': 0,
             'target_id': straggler['target_id'], 'target_generation': straggler['target_generation']}])
        self.assertIn((straggler['target_id'], straggler['target_generation']), world.wait_before[0])
        self.assertEqual(world.go.receipts[0]['status'], 'bound')

    def test_a_late_board_of_an_earlier_slot_does_not_echo_for_the_next_one(self):
        # Slot 0's reset put its board into download mode, but its USB
        # enumeration was late and its console showed boot output. If slot 1
        # then reports an echo on that console, it must fail instead of
        # binding the earlier slot's board under slot 1.
        world = BatchWorld(slots=(0, 1))
        world.wait_failure[0] = '控制器已确认，但未发现新的下载设备，请核对 USB 接线'
        world.wait_boot_output[0] = [(world.consoles[0], 'spl')]
        world.echo[1] = [world.consoles[0]]
        world.run()
        finished = {params['slot']: params for params in world.go.params('finish-slot')}
        self.assertEqual(finished[0]['status'], 'failed')
        self.assertEqual((finished[1]['status'], finished[1]['code']), ('failed', 'echo-from-other-uart'))
        self.assertEqual(world.go.params('bind-slot'), [])
        world.service.save_identified_slot.assert_not_called()

    def test_output_without_a_boot_banner_does_not_take_a_console_away(self):
        # A board that is not being reset may still print, for example kernel
        # messages on a running Linux. Only a boot banner attributes a console
        # to the slot that was reset, so the later slot still binds its board.
        world = BatchWorld(slots=(0, 1))
        world.wait_failure[0] = '控制器已确认，但未发现新的下载设备，请核对 USB 接线'
        world.wait_boot_output[0] = [(world.consoles[1], '')]
        world.run()
        finished = {params['slot']: params for params in world.go.params('finish-slot')}
        self.assertEqual(finished[1]['status'], 'probed')

    def test_targets_seen_by_an_earlier_slot_are_excluded_from_the_next_wait(self):
        # A target that appeared while an earlier slot was waiting can never
        # be the next slot's own board, even if it re-enumerates.
        world = BatchWorld(slots=(0, 1))
        straggler = ('s' * 24, 'g' * 24)
        world.wait_observed[0] = [straggler]
        world.wait_failure[0] = '控制器已确认，但未发现新的下载设备，请核对 USB 接线'
        world.run()
        self.assertIn(straggler, world.wait_before[1])

    def test_pass_one_writes_no_identity(self):
        world = BatchWorld()
        order = []
        world.manager.bind_linked_console.side_effect = lambda *args, **kwargs: order.append('attach')
        world.service.save_identified_slot.side_effect = lambda *args, **kwargs: (
            order.append('save'), {'state': 'saved', 'revision': world.revision})[1]
        world.wrap(order.append)
        world.run()
        steps = [step for step in order if step not in ('update', 'controller')]
        commit = steps.index('commit')
        self.assertEqual(steps[:commit + 1], ['prepare-slot', 'finish-slot', 'prepare-slot', 'finish-slot', 'commit'])
        self.assertEqual(world.manager.bind_linked_console.call_count, 2)
        for call in world.manager.bind_linked_console.call_args_list:
            self.assertTrue(call.kwargs['registry_bound'])

    def test_archive_conflict_after_binding_stops_before_save_and_hides_local_path(self):
        from decklab_core.archive import ArchiveConflict
        from decklab_core.native_batch_identify import BatchStopped
        world = BatchWorld(slots=(0, 1))
        world.manager.bind_linked_console.side_effect = ArchiveConflict('collision in private-path')
        with self.assertRaisesRegex(BatchStopped, '串口日志归档冲突') as failure:
            world.run()
        self.assertNotIn('private-path', str(failure.exception))
        self.assertEqual(world.go.receipts[0]['slot_binding']['state'], 'pending-save')
        self.assertEqual([p['slot'] for p in world.go.params('bind-slot')], [0])
        world.service.save_identified_slot.assert_not_called()

    def test_duplicate_serials_are_neither_bound_nor_attached(self):
        world = BatchWorld(slots=(0, 1, 2))
        world.serials[1] = world.serials[0]
        world.run()
        self.assertEqual([params['slot'] for params in world.go.params('bind-slot')], [2])
        self.assertEqual(world.go.receipts[0]['status'], 'conflict')
        self.assertEqual(world.manager.bind_linked_console.call_count, 1)

    def test_diagnosis_after_immediate_save(self):
        world = BatchWorld((0,))
        world.run()
        self.assertEqual(world.go.params('finish-slot')[0]['diagnosis']['code'], 'unknown')
        diagnosis = world.go.receipts[0]['diagnosis']
        self.assertEqual(diagnosis['code'], 'ok')
        self.assertEqual(diagnosis['checks'][-1]['code'], 'binding-done')
        self.assertEqual(diagnosis['uart_port'], world.consoles[0].dev)
        actions = [action for action, _ in world.go.calls]
        self.assertLess(actions.index('bind-slot'), actions.index('slot-binding'))
        self.assertLess(actions.index('slot-binding'), actions.index('slot-diagnosis'))

    def test_diagnosis_refusal_does_not_lose_save_or_hide_journal_failure(self):
        from decklab_core.native_batch_identify import BatchStopped
        from decklab_core.tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskCancelled, TaskError
        world = BatchWorld((0,))
        world.refuse['slot-diagnosis'] = TaskError('invalid', 400)
        world.run()
        self.assertEqual(len(world.saved), 1)
        for error in (RegistryUnavailable(), RegistryOutcomeUnknown(TASK, 'identify-batch'),
                      TaskCancelled(), TaskError('revoked', code='authorization-revoked'), BatchStopped('stopped')):
            for action in ('classify', 'slot-diagnosis'):
                world = BatchWorld((0,))
                if action == 'classify':
                    world.go.wiring_diagnosis = Mock(side_effect=[_diagnosis('unknown'), error])
                else:
                    world.refuse[action] = error
                with self.assertRaises(type(error)):
                    world.run()
                self.assertEqual(len(world.saved), 1)

    def test_pass_two_refuses_a_console_that_changed(self):
        world = BatchWorld()
        world.wrap(lambda action: action == 'commit' and world.consoles[0].stop.set())
        world.run()
        bind = world.go.params('bind-slot')
        self.assertNotIn(world.consoles[0].connection_id, bind[0]['live_console_ids'])
        self.assertIn(world.consoles[1].connection_id, bind[1]['live_console_ids'])
        self.assertEqual(world.go.receipts[0]['code'], 'console-changed')
        self.assertEqual([p['slot'] for p in world.go.params('slot-diagnosis')], [1])
        world.manager.bind_linked_console.assert_called_once()

    def test_rotation_receipt_is_relayed_and_applied_locally(self):
        world = BatchWorld(slots=(0,), prior={0: SERIAL_C})
        world.consoles[0].serial = SERIAL_C
        rotation = {'checked': True, 'applied': True, 'previous_serial': SERIAL_C, 'connection_retired': True}
        world.bind[0] = {'status': 'rotated', 'rotation': rotation}
        world.run()
        bind = world.go.params('bind-slot')[0]
        self.assertEqual(len(bind['pending_connection_id']), 24)
        # Python never asserts the serial; Go takes it from the verified reader.
        self.assertNotIn('serial', bind)
        world.manager.apply_batch_rotation.assert_called_once_with(
            world.consoles[0], SERIAL_C, SERIAL_A, bind['pending_connection_id'])
        self.assertEqual(world.go.receipts[0]['rotation'], rotation)

    def test_an_identified_console_of_another_board_never_echoes_for_the_slot(self):
        world = BatchWorld(slots=(0,))
        world.consoles[0].serial = SERIAL_C
        world.run()
        self.assertEqual(world.go.params('finish-slot')[0]['code'], 'echo-from-other-uart')

    def test_wiring_change_stops_the_batch(self):
        from decklab_core.native_batch_identify import BatchStopped
        world = BatchWorld()
        world.wrap(lambda action: action == 'finish-slot' and setattr(world, 'revision', 'x' * 64))
        with self.assertRaises(BatchStopped):
            world.run()
        self.assertEqual([params['slot'] for params in world.go.params('prepare-slot')], [0])
        self.assertTrue(world.batch.cleanup_confirmed)

    def test_a_refused_issued_step_keeps_the_slot_cleanup_confirmed(self):
        # Go refused before recording "issued": no reset was sent, so the
        # slot's holds are released instead of being fenced for recovery.
        from decklab_core.tasks import TaskError
        world = BatchWorld()
        world.refuse['controller'] = TaskError('identification batch or slot state changed', 409)
        world.run()
        self.assertTrue(world.batch.cleanup_confirmed)
        self.assertEqual({params['controller_result'] for params in world.go.params('controller')}, {'issued'})
        self.assertEqual([params['status'] for params in world.go.params('finish-slot')], ['failed', 'failed'])

    def test_cancelling_before_go_records_issued_keeps_cleanup_confirmed(self):
        from decklab_core.tasks import TaskCancelled
        world = BatchWorld()
        world.refuse['controller'] = TaskCancelled('task cancelled')
        with self.assertRaises(TaskCancelled):
            world.run()
        self.assertTrue(world.batch.cleanup_confirmed)

    def test_unknown_controller_result_stops_the_batch_unconfirmed(self):
        from decklab_core.native_batch_identify import BatchStopped
        world = BatchWorld()
        world.control[0] = 'lost'
        with self.assertRaises(BatchStopped):
            world.run()
        self.assertFalse(world.batch.cleanup_confirmed)
        self.assertEqual(world.go.params('finish-slot'), [])
        self.assertEqual(len(world.go.params('prepare-slot')), 1)

    def test_oversized_diagnosis_fails_the_batch_with_413_not_truncated(self):
        # Go refuses a diagnosis over 4 KiB with 413; the worker never
        # retries with a shorter or missing diagnosis.
        from decklab_core.tasks import TaskError
        world = BatchWorld()
        world.refuse['finish-slot'] = TaskError('identification batch diagnosis is too large', 413)
        with self.assertRaises(TaskError) as stopped:
            world.run()
        self.assertEqual(stopped.exception.status, 413)
        finished = world.go.params('finish-slot')
        self.assertEqual(len(finished), 1)
        self.assertEqual(finished[0]['diagnosis']['code'], 'unknown')
        self.assertEqual(finished[0]['diagnosis']['checks'][-1]['status'], 'pending')
        self.assertEqual(len(world.go.params('prepare-slot')), 1)
        self.assertEqual(world.go.params('commit'), [])
        self.assertTrue(world.batch.cleanup_confirmed)

    def test_oversized_slot_receipt_or_result_fails_the_batch_with_413(self):
        # Go refuses a slot receipt over 2 KiB or a result over 48 KiB with
        # 413 before storing it; the console is then not attached.
        from decklab_core.tasks import TaskError
        world = BatchWorld()
        world.refuse['bind-slot'] = TaskError('identification batch result is too large', 413)
        with self.assertRaises(TaskError) as stopped:
            world.run()
        self.assertEqual(stopped.exception.status, 413)
        self.assertEqual(len(world.go.params('bind-slot')), 1)
        world.manager.bind_linked_console.assert_not_called()
        world.service.save_identified_slot.assert_not_called()

    def test_offline_controller_fails_only_its_slot(self):
        world = BatchWorld()
        world.control[0] = 'offline'
        world.run()
        finished = world.go.params('finish-slot')
        self.assertEqual((finished[0]['status'], finished[0]['code']), ('failed', 'controller-offline'))
        self.assertEqual(finished[1]['status'], 'probed')

    def test_not_sent_preserves_cause_and_sanitizes_before_classification(self):
        from decklab_core.tasks import SlotEntityUnavailable, TaskError
        for error in (SlotEntityUnavailable('槽位实体不可用', 409), TaskError('拒绝请求', 403)):
            world = BatchWorld((0,))
            world.control[0] = error
            world.go.wiring_diagnosis = Mock(return_value=_diagnosis('unknown'))
            world.run()
            result = world.go.params('finish-slot')[0]
            self.assertEqual((result['code'], result['error']), ('control-not-sent', str(error)))
            evidence = world.go.wiring_diagnosis.call_args.kwargs['evidence']
            self.assertTrue(evidence['controller']['present'])
            self.assertEqual(evidence['control']['result'], 'not-sent')
        world = BatchWorld((0,))
        world.batch._token = 'example-dummy'
        world.control[0] = TaskError('断开\nexample-dummy Bearer other-dummy ' + '板' * 200)
        world.go.wiring_diagnosis = Mock(return_value=None)
        world.run()
        message = world.go.params('finish-slot')[0]['error']
        self.assertNotIn('dummy', message)
        self.assertNotIn('\n', message)
        self.assertTrue(253 < len(message.encode()) <= 256)
        self.assertEqual(message, world.go.wiring_diagnosis.call_args.kwargs['evidence']['error'])

    def test_busy_before_send_has_no_dispatch_evidence(self):
        world = BatchWorld((0,), prior={0: SERIAL_C})
        world.service.in_use.add(SERIAL_C)
        world.run()
        result = world.go.params('finish-slot')[0]
        self.assertEqual(result['code'], 'prior-board-busy')
        self.assertNotIn('diagnosis', result)
        self.assertFalse(world.go.params('controller'))

    def test_native_failure_before_and_after_issue(self):
        from decklab_core import ha_native as native
        from decklab_core.tasks import ControllerUnreachable, SlotEntityUnavailable, TaskError
        with patch.object(native, 'bundled_gateway', side_effect=OSError()):
            with self.assertRaises(ControllerUnreachable):
                native.home_assistant_registries('https://example.test', 'dummy')
            with self.assertRaises(ControllerUnreachable), native.home_assistant_session(Mock(), Mock()):
                self.fail()
        for channel, data, kind in ((native._CONTROL_CONFLICT, b'', SlotEntityUnavailable),
                                    (native._ERROR, b'', ControllerUnreachable),
                                    (native._HTTP_STATUS, b'403', TaskError)):
            with self.assertRaises(kind) as failure:
                native._require_frame(channel, data, native._READY)
            self.assertIs(type(failure.exception), kind)
            transport = Mock()
            transport._read_frame.return_value = channel, data
            with self.assertRaises(TaskError) as failure:
                native.HomeAssistantSession(transport).execute()
            self.assertIs(type(failure.exception), TaskError)

    def test_cancel_stops_new_resets_and_reports_cleanup(self):
        from decklab_core.native_batch_identify import BatchTaskStore
        from decklab_core.tasks import TaskCancelled
        world = BatchWorld()
        world.wrap(lambda action: action == 'finish-slot' and world.context.cancelled.set())
        with self.assertRaises(TaskCancelled):
            world.run()
        self.assertEqual(len(world.go.params('prepare-slot')), 1)
        store = BatchTaskStore(world.go, world.batch)
        store.advance(TASK, 'fail', error='task cancelled\n', cancelled=True)
        self.assertEqual(world.go.params('fail')[-1],
                         {'task_id': TASK, 'actor': 'web', 'error': 'task cancelled ', 'cleanup_confirmed': True})

    def test_a_foreign_wiring_change_before_the_save_stops_the_batch(self):
        from decklab_core.native_batch_identify import BatchStopped
        world = BatchWorld()
        world.wrap(lambda action: action == 'bind-slot' and setattr(world, 'revision', 'x' * 64))
        with self.assertRaises(BatchStopped):
            world.run()
        self.assertEqual(world.saved, [])
        self.assertEqual(len(world.go.params('bind-slot')), 1)
        # The archive must name the reason instead of staying pending-save.
        self.assertEqual(world.go.params('slot-binding'), [
            {'task_id': TASK, 'actor': 'web', 'slot': 0,
             'slot_binding': {'state': 'identity-bound-slot-unsaved', 'reason': 'wiring-changed'}}])
        self.assertEqual(world.go.receipts[0]['slot_binding'],
                         {'state': 'identity-bound-slot-unsaved', 'reason': 'wiring-changed'})

    def test_each_bound_slot_is_saved_with_the_batch_task(self):
        world = BatchWorld(slots=(0, 1, 2))
        world.unsaved[world.serials[1]] = 'bound-elsewhere'
        world.run()
        self.assertEqual([(key, serial) for key, serial, _ in world.saved],
                         [('ctl/0', SERIAL_A), ('ctl/1', SERIAL_B), ('ctl/2', SERIAL_C)])
        self.assertTrue(all(options['task_id'] == TASK for _, _, options in world.saved))
        records = {params['slot']: params['slot_binding'] for params in world.go.params('slot-binding')}
        self.assertEqual(records[0], {'state': 'saved', 'revision': '1' * 64})
        self.assertEqual(records[1], {'state': 'identity-bound-slot-unsaved', 'reason': 'bound-elsewhere'})
        # The failed save did not stop the batch, and the batch's own saves
        # did not count as a wiring change.
        self.assertEqual(world.go.receipts[2]['slot_binding']['state'], 'saved')
        self.assertEqual(world.go.receipts[1]['status'], 'bound')

    def test_duplicate_serials_are_never_saved(self):
        world = BatchWorld(slots=(0, 1))
        world.serials[1] = world.serials[0]
        world.run()
        self.assertEqual(world.saved, [])
        self.assertEqual(world.go.params('slot-binding'), [])

    def test_allow_agent_kept_for_the_same_board_and_batch_choice_for_a_new_one(self):
        world = BatchWorld(slots=(0, 1), prior={0: SERIAL_A, 1: SERIAL_C})
        world.consoles[0].serial = SERIAL_A
        world.run()
        permissions = {key: options['allow_agent'] for key, _, options in world.saved}
        self.assertEqual(permissions, {'ctl/0': None, 'ctl/1': False})
        world = BatchWorld(slots=(0,), allow_agent=True)
        world.run()
        self.assertIs(world.saved[0][2]['allow_agent'], True)

    def test_a_rejected_save_record_keeps_the_batch_running(self):
        from decklab_core.tasks import TaskError
        world = BatchWorld()
        world.refuse['slot-binding'] = TaskError('identification batch or slot state changed', 409)
        world.run()
        self.assertEqual(len(world.saved), 2)
        self.assertEqual(len(world.go.params('bind-slot')), 2)

    def test_restore_os_is_off_unless_requested(self):
        world = BatchWorld()
        actions = []
        with patch('decklab_core.native_batch_identify.SlotAction') as action:
            action.side_effect = lambda *args: actions.append(args[3]) or Mock()
            world.run()
        self.assertEqual(actions, [])
        world = BatchWorld(restore_os=True)
        with patch('decklab_core.native_batch_identify.SlotAction') as action:
            action.side_effect = lambda *args: actions.append(args[3]) or Mock()
            world.run()
        self.assertEqual(actions, ['reset', 'reset'])

    def test_resets_are_spaced_and_watches_share_the_wait(self):
        import threading
        from decklab_core import native_batch_identify as batch
        world = BatchWorld((0, 1, 2), restore_os=True)
        clock = Mock()
        clock.now = 100.0
        clock.monotonic.side_effect = clock.time.side_effect = lambda: clock.now
        clock.time_ns.side_effect = lambda: int(clock.now * 1e9)
        sent = []
        for device in world.consoles.values():
            device.capture_paused = threading.Event()
            device.cv = threading.Condition()
            device.base = 0
            device.text = 'Linux version 5.0\n'
            device.now_off = lambda d=device: len(d.text)
            device._since = lambda off, d=device: d.text[off:]

        def wait(seconds):
            clock.now += seconds
            if clock.now >= 107:
                world.consoles[1].text += 'OpenSBI\nLinux version 6.1\n'

        def reset(check, outcome):
            slot = len(sent)
            world.consoles[slot].text += 'old login: '
            outcome('issued')
            sent.append(clock.now)
            outcome('acknowledged')

        with patch.object(batch, 'time', clock), patch.object(batch, 'SlotAction') as action, \
                patch.object(world.context.cancelled, 'wait', side_effect=wait):
            action.return_value.run.side_effect = reset
            world.run()
        self.assertEqual(sent, [100, 102, 104])
        self.assertEqual(clock.now, 194)
        records = world.go.params('restore-slot')
        self.assertEqual([p['slot'] for p in records], [1, 0, 2])
        linux, first, last = [p['restore'] for p in records]
        self.assertEqual((linux['verified'], linux['verification'], linux['verified_at']), (True, 'linux', 107))
        for row in (first, last):
            self.assertEqual((row['verified'], row['verification']), (False, 'timeout'))
            self.assertEqual(row['finished_at'] - row['started_at'], 90)
        progress = [p['progress'] for p in world.go.params('update')]
        self.assertTrue(any(p.get('slot') == 2 and all(row.get('restore', {}).get('verification') == 'waiting'
                                                      for row in p['slots']) for p in progress))
        self.assertEqual(len(world.saved), 3)

    def test_cancel_during_gap_or_observation_archives_pending_resets_once(self):
        from decklab_core import native_batch_identify as batch
        from decklab_core.tasks import TaskCancelled
        for gap in (0, 2):
            world = BatchWorld(restore_os=True)
            with patch.object(batch, 'RESTORE_MIN_GAP', gap), patch.object(batch, 'SlotAction') as action, \
                    patch.object(batch, 'ConsoleBootWatch') as watch, patch.object(
                        world.context.cancelled, 'wait', side_effect=lambda _: world.context.cancelled.set()):
                watch.return_value.poll.return_value = ''
                action.return_value.run.side_effect = acknowledge_reset
                with self.assertRaises(TaskCancelled):
                    world.run()
            records = world.go.params('restore-slot')
            self.assertEqual([p['slot'] for p in records], [0] if gap else [0, 1])
            self.assertEqual(action.call_count, len(records))
            for p in records:
                row = p['restore']
                self.assertEqual((row['result'], row['verification'], row['verified']), ('reset', 'cancelled', False))

    def test_watcher_failures_cannot_change_identification(self):
        from decklab_core import native_batch_identify as batch
        world = BatchWorld(restore_os=True)
        with patch.object(batch, 'RESTORE_MIN_GAP', 0), patch.object(batch, 'SlotAction') as action, \
                patch.object(batch, 'ConsoleBootWatch') as watch:
            action.return_value.run.side_effect = acknowledge_reset
            broken = Mock()
            broken.poll.side_effect = OSError()
            watch.side_effect = [ValueError(), broken]
            self.assertEqual(world.run(), {'ok': True})
        self.assertEqual(len(world.saved), 2)
        self.assertEqual([p['restore']['verification'] for p in world.go.params('restore-slot')],
                         ['not-watched', 'not-watched'])

    def test_native_reset_keeps_the_exit_or_read_failure_when_closing(self):
        from decklab_core import ha_native as native, ha_slots, native_batch_identify as batch
        for read_error, close_error in ((False, False), (False, True), (True, True)):
            with self.subTest(read_error=read_error, close_error=close_error):
                world = BatchWorld((0, 1, 2), restore_os=True)
                inventory = {p.key: {'entities': {'reset': p.reset}} for p in world.batch.plans}
                sockets = []

                def connect(*args, **kwargs):
                    if sockets:
                        sockets[-1].close.assert_called_once_with()
                    sock = Mock()
                    sock.recv.return_value = native._HEADER.pack(native._EXIT, 0)
                    if len(sockets) == 1:
                        if read_error:
                            sock.recv.side_effect = OSError('read failed')
                        if close_error:
                            sock.close.side_effect = OSError('private close details')
                    sockets.append(sock)
                    transport = native.NativeAdbTerminal(sock)
                    transport._checked_frame = Mock(return_value=(native._READY, b''))
                    return transport

                logs = self.assertLogs if close_error else self.assertNoLogs
                with patch.object(batch, 'RESTORE_MIN_GAP', 0), patch.object(ha_slots, 'inventory', return_value=inventory), \
                        patch.object(native, 'bundled_gateway', return_value='fixture'), \
                        patch.object(native.adb_native._worker, 'supports_home_assistant', return_value=True), \
                        patch.object(native.NativeAdbTerminal, '_connect', side_effect=connect), \
                        logs(native.__name__, level='WARNING') as warnings:
                    world.run()
                if close_error:
                    self.assertEqual(len(warnings.output), 1)
                    self.assertNotIn('private close details', warnings.output[0])
                self.assertEqual(len(sockets), 3)
                for sock in sockets:
                    sock.sendall.assert_called_once_with(native._HEADER.pack(native._COMMAND_START, 0))
                    sock.close.assert_called_once_with()
                self.assertEqual(len(world.saved), 3)
                rows = {p['slot']: p['restore'] for p in world.go.params('restore-slot')}
                for slot in (0, 1, 2):
                    row = rows[slot]
                    self.assertTrue(row['requested'])
                    if slot == 1 and read_error:
                        self.assertEqual(row['result'], 'failed')
                        self.assertIn('操作结果未知', row['error'])
                        self.assertNotIn('private close details', row['error'])
                    else:
                        self.assertEqual((row['result'], row['verification']), ('reset', 'not-watched'))

    def test_native_inventory_close_keeps_the_original_exception(self):
        from decklab_core import ha_native as native
        from decklab_core.tasks import TaskError
        failure = TaskError('inventory denied', 403)
        with patch.object(native, 'bundled_gateway', return_value='fixture'), \
                patch.object(native.adb_native._worker, 'supports_home_assistant_inventory', return_value=True), \
                patch.object(native.NativeAdbTerminal, '_connect') as connect, self.assertLogs(native.__name__):
            transport = connect.return_value
            transport._checked_frame.side_effect = failure
            transport.close.side_effect = OSError('close failed')
            with self.assertRaises(TaskError) as caught:
                native.home_assistant_registries('http://ha.example.test', 'fixture')
            self.assertIs(caught.exception, failure)
            transport.close.assert_called_once_with()

    def test_http_close_preserves_response_and_permission_error(self):
        from decklab_core import ha_native, ha_slots
        from decklab_core.tasks import TaskError
        for status in (200, 403):
            with self.subTest(status=status), patch.object(ha_slots, 'HTTPConnection') as factory, \
                    self.assertLogs(ha_native.__name__, level='WARNING'):
                con = factory.return_value
                response = con.getresponse.return_value
                response.status = status
                response.read.return_value = b'[]'
                con.close.side_effect = OSError('close failed')
                args = ('http://ha.example.test', 'fixture', '/api/services/button/press', {})
                if status == 200:
                    self.assertEqual(ha_slots.request(*args), [])
                else:
                    with self.assertRaisesRegex(TaskError, 'HTTP 403') as caught:
                        ha_slots.request(*args)
                    self.assertEqual(caught.exception.status, 403)
                con.request.assert_called_once()
                con.close.assert_called_once_with()

    def test_malformed_inventory_fails_only_the_unissued_reset(self):
        from contextlib import nullcontext
        from decklab_core import ha_slots, native_batch_identify as batch
        world = BatchWorld((0, 1, 2, 3), restore_os=True)
        valid = ([], [{'id': 'ctl'}], [
            {'platform': 'esphome', 'device_id': 'ctl', 'entity_id': p.reset} for p in world.batch.plans])
        sent = []

        def request(url, token, path, payload):
            if payload is None:
                return {'entity_id': path.split('/')[-1], 'state': 'unknown'}
            sent.append(payload['entity_id'])
            return []

        with patch.object(batch, 'RESTORE_MIN_GAP', 0), patch.object(ha_slots, 'request', side_effect=request), \
                patch.object(ha_slots, 'home_assistant_session', return_value=nullcontext(None)), \
                patch.object(ha_slots, 'registries', side_effect=[valid, ([{}], [], []), ([], [], [None]), valid]), \
                patch.object(batch, 'ConsoleBootWatch') as watch:
            watch.return_value.poll.return_value = 'not-watched'
            world.run()
        self.assertEqual(watch.return_value.poll.call_count, 2)
        self.assertEqual(sent, ['button.board_0_reset', 'button.board_3_reset'])
        self.assertEqual(len(world.saved), 4)
        rows = {p['slot']: p['restore'] for p in world.go.params('restore-slot')}
        self.assertEqual(rows[0]['verification'], 'not-watched')
        for slot in (1, 2):
            self.assertFalse(rows[slot]['requested'])
            self.assertEqual(rows[slot]['result'], 'failed')
            self.assertIn('清单', rows[slot]['error'])

    def test_exception_during_later_reset_preserves_previous_and_unissued_slots(self):
        from decklab_core import native_batch_identify as batch
        for after_issue in (False, True):
            world = BatchWorld((0, 1, 2), restore_os=True)
            failure = RuntimeError('unexpected stop')

            def run(check, outcome):
                if action.call_count == 1:
                    outcome('issued')
                    outcome('acknowledged')
                    return
                if after_issue:
                    outcome('issued')
                raise failure

            with patch.object(batch, 'RESTORE_MIN_GAP', 0), patch.object(batch, 'SlotAction') as action, \
                    patch.object(batch, 'ConsoleBootWatch'):
                action.return_value.run.side_effect = run
                with self.assertRaises(RuntimeError) as caught:
                    world.run()
            self.assertIs(caught.exception, failure)
            self.assertEqual(action.call_count, 2)
            self.assertEqual(len(world.saved), 3)
            first, second, last = [p['restore'] for p in world.go.params('restore-slot')]
            self.assertEqual((first['result'], first['verification'], first['verified']), ('reset', 'not-watched', False))
            self.assertEqual((second['requested'], second['result']), (after_issue, 'failed'))
            self.assertEqual((last['requested'], last['result']), (False, 'skipped'))

    def test_registry_loss_does_not_retry_or_mask_the_first_error(self):
        from decklab_core import native_batch_identify as batch
        from decklab_core.tasks import RegistryOutcomeUnknown, RegistryUnavailable
        for during_cleanup in (False, True):
            world = BatchWorld((0, 1, 2), restore_os=True)
            original = world.go.identify_batch
            primary = batch.BatchStopped('aborted') if during_cleanup else RegistryOutcomeUnknown(TASK, 'update')
            lost = False
            retries = []

            def journal(action, **params):
                nonlocal lost
                if lost:
                    retries.append(action)
                    raise RegistryUnavailable()
                if during_cleanup and action == 'restore-slot':
                    lost = True
                    raise RegistryUnavailable()
                if not during_cleanup and action == 'update':
                    rows = params['progress']['slots']
                    if sum(row.get('restore', {}).get('verification') == 'waiting' for row in rows) == 2:
                        lost = True
                        raise primary
                return original(action, **params)

            def run(check, outcome):
                if during_cleanup and action.call_count == 2:
                    raise primary
                outcome('issued')
                outcome('acknowledged')

            world.go.identify_batch = journal
            with patch.object(batch, 'RESTORE_MIN_GAP', 0), patch.object(batch, 'SlotAction') as action, \
                    patch.object(batch, 'ConsoleBootWatch'):
                action.return_value.run.side_effect = run
                with self.assertRaises(type(primary)) as caught:
                    world.run()
            self.assertIs(caught.exception, primary)
            self.assertTrue(lost)
            self.assertEqual(retries, [])
            self.assertEqual(action.call_count, 2)
            self.assertEqual(len(world.saved), 3)

    def test_observation_propagates_registry_loss_and_cancellation(self):
        from decklab_core import native_batch_identify as batch
        from decklab_core.tasks import RegistryUnavailable, TaskCancelled
        for error in (RegistryUnavailable(), TaskCancelled(), batch.BatchStopped('stopped')):
            world = BatchWorld((0,), restore_os=True)
            with patch.object(batch, 'SlotAction') as action, patch.object(batch, 'ConsoleBootWatch') as watch:
                action.return_value.run.side_effect = acknowledge_reset
                watch.return_value.poll.side_effect = error
                with self.assertRaises(type(error)):
                    world.run()
            records = world.go.params('restore-slot')
            if isinstance(error, RegistryUnavailable):
                self.assertFalse(records)
            else:
                self.assertEqual(len(records), 1)
                self.assertEqual(records[0]['restore']['verification'],
                                 'cancelled' if isinstance(error, TaskCancelled) else 'not-watched')

    def test_no_reset_success_without_acknowledgement(self):
        from decklab_core import native_batch_identify as batch
        world = BatchWorld((0,), restore_os=True)
        with patch.object(batch, 'SlotAction') as action:
            action.return_value.run.side_effect = lambda check, outcome: outcome('issued')
            world.run()
        row = world.go.params('restore-slot')[0]['restore']
        self.assertEqual((row['requested'], row['result'], row['error']), (True, 'failed', 'controller-not-acknowledged'))
        self.assertNotIn('verification', row)

    def test_restore_os_records_each_bound_slot_in_progress_and_the_result(self):
        from decklab_core.tasks import TaskError
        world = BatchWorld(restore_os=True)

        def slot_action(origin, token, key, kind, entity, allow):
            run = Mock()

            def perform(check, outcome=None):
                if key == 'ctl/1':
                    raise TaskError('槽位实体不可用', 409)
                acknowledge_reset(check, outcome)

            run.run.side_effect = perform
            return run

        with patch('decklab_core.native_batch_identify.SlotAction', side_effect=slot_action), \
                patch('decklab_core.native_batch_identify.RESTORE_MIN_GAP', 0):
            world.run()
        records = [params['restore'] for params in world.go.params('restore-slot')]
        self.assertEqual([record['result'] for record in records], ['reset', 'failed'])
        self.assertTrue(records[0]['requested'])
        self.assertFalse(records[1]['requested'])
        self.assertIn('槽位实体不可用', records[1]['error'])
        self.assertLessEqual(records[0]['finished_at'], records[1]['started_at'])
        progress = world.go.params('update')[-1]['progress']
        self.assertEqual([row['restore']['result'] for row in progress['slots']], ['reset', 'failed'])
        self.assertEqual(progress['phase'], 'restoring-board-os')

    def test_a_restore_cancelled_before_the_command_is_not_requested(self):
        # The cancel lands on SlotAction's own last check, after the batch
        # started preparing the reset but before the service call. No reset
        # was sent, so the archived record must not claim one.
        from decklab_core.tasks import TaskCancelled
        world = BatchWorld(restore_os=True)

        def slot_action(origin, token, key, kind, entity, allow):
            run = Mock()

            def perform(check, outcome=None):
                world.context.cancelled.set()
                check()

            run.run.side_effect = perform
            return run

        with patch('decklab_core.native_batch_identify.SlotAction', side_effect=slot_action):
            with self.assertRaises(TaskCancelled):
                world.run()
        record = world.go.params('restore-slot')[0]['restore']
        self.assertEqual((record['result'], record['requested']), ('cancelled', False))
        self.assertEqual(record['error'], 'task cancelled')

    def test_progress_uses_only_go_stage_names(self):
        from decklab_core.native_batch_identify import PHASES
        world = BatchWorld()
        world.run()
        documents = [params['progress'] for params in world.go.params('update')]
        self.assertTrue(documents)
        for document in documents:
            self.assertLessEqual(set(document), {'phase', 'done', 'total', 'slot', 'stages', 'slots'})
            self.assertTrue(all(step['phase'] in PHASES for step in document['stages']))
        self.assertEqual(documents[-1]['slots'][0]['status'], 'bound')


class BatchStartTests(unittest.TestCase):
    def slots(self, owner):
        import threading
        from decklab_core.control_slots import SlotScan
        manager = SimpleNamespace(lock=threading.RLock(), hardware=SimpleNamespace(document={'home_assistant': {}}),
                                  tasks=SimpleNamespace(registry_owner=owner, store=SimpleNamespace(
                                      request_digest=lambda document: 'd' * 64, get=lambda task_id: {'id': task_id})))
        inventory = {f'ctl/{n}': {'number': n, 'name': 'ctl', 'entities': {
            'enter-download': f'button.board_{n}_fastboot', 'reset': f'button.board_{n}_reset'}} for n in (0, 1, 4)}
        scan = SlotScan(time.monotonic() + 60, 'r' * 64, 'http://ha.example.test', 'ctl', 't', False, inventory, {})
        settings = SimpleNamespace(snapshot=lambda **_: {'revision': 'r' * 64, 'configuration': {
            'documents': {'hardware': {'home_assistant': {}}}}})
        return SimpleNamespace(manager=manager, lock=threading.RLock(), scans={'scan-1': scan}, settings=settings,
                               in_use=set())

    def start(self, owner, **payload):
        from decklab_core import native_batch_identify as batch
        request = {'action': 'identify-batch', 'scan': 'scan-1', 'slots': ['ctl/1', 'ctl/0'], 'revision': 'r' * 64,
                   'request_id': 'batch-example-1', 'client_id': 'client-1'}
        request.update(payload)
        slots = self.slots(owner)
        accepted = []

        def start_owned(actor, client, accept, store, run, worker_name=''):
            accepted.append(accept(0, 4, False))
            return {'id': accepted[0][0]}

        slots.manager.tasks.start_owned = start_owned
        discovery = SimpleNamespace(argv=('executor',))
        with patch('decklab_core.flash_tasks._discovery', return_value=discovery), \
                patch.object(batch, 'executor_capabilities', return_value=('eeprom_identity',)):
            return batch.start(slots, request), accepted

    def test_python_registry_mode_refuses_with_409(self):
        from decklab_core.control_slots import ControlSlots
        from decklab_core.native_batch_identify import BATCH_UNAVAILABLE, start
        from decklab_core.tasks import TaskError
        service = ControlSlots(SimpleNamespace(tasks=SimpleNamespace(registry_owner=None)))
        service.settings = Mock()
        with self.assertRaises(TaskError) as refused:
            start(service, {'action': 'identify-batch', 'slots': ['ctl/0']})
        self.assertEqual((refused.exception.status, str(refused.exception)), (409, BATCH_UNAVAILABLE))

    def test_control_slots_has_no_second_batch_entry_point(self):
        # /api/control-slots must not start a batch: that would skip the
        # owner headers and the RegistryUnavailable mapping of the one route.
        import threading
        from decklab_core.control_slots import ControlSlots
        from decklab_core.tasks import TaskError
        manager = SimpleNamespace(tasks=SimpleNamespace(registry_owner=None), lock=threading.RLock(),
                                  boards={}, devices={}, hardware=SimpleNamespace(document={}))
        service = ControlSlots(manager)
        service.settings = SimpleNamespace(snapshot=lambda **_: {
            'revision': 'r' * 64, 'configuration': {'documents': {'hardware': {}}}}, serial_controller_numbers=lambda: {})
        with self.assertRaises(TaskError) as refused:
            service.execute({'action': 'identify-batch', 'slots': ['ctl/0'], 'revision': 'r' * 64})
        self.assertEqual(str(refused.exception), '未知接线操作')

    def test_accept_sends_the_fixed_slot_list_with_restore_os_off(self):
        world = BatchWorld()
        reply, accepted = self.start(world.go)
        self.assertEqual(reply, {'task': {'id': TASK}})
        params = world.go.params('accept')[0]
        self.assertEqual(params['controller'], 'ctl')
        self.assertEqual([slot['slot'] for slot in params['slots']], [0, 1])
        self.assertIs(params['restore_os'], False)
        self.assertIs(params['allow_agent'], True)
        self.assertEqual(params['worker_capacity'], {'active': 0, 'limit': 4, 'closing': False})
        self.assertNotIn('token', params)

    def test_invalid_slot_lists_are_refused_before_accept(self):
        from decklab_core.tasks import TaskError
        world = BatchWorld()
        for slots in ([], ['ctl/0', 'ctl/0'], ['ctl/0', 'other/1'], ['ctl/4'], ['ctl/0'] * 5):
            with self.assertRaises(TaskError):
                self.start(world.go, slots=slots)
        with self.assertRaises(TaskError) as stale:
            self.start(world.go, revision='x' * 64)
        self.assertEqual(stale.exception.status, 409)
        self.assertEqual(world.go.params('accept'), [])


if __name__ == '__main__':
    unittest.main()

import json
import re
import threading
import unittest
from contextlib import nullcontext
from types import SimpleNamespace
from unittest.mock import Mock, PropertyMock, patch

import decklab_mcp
from decklab_core import boot_stage
from decklab_core.esphome_control import PROVIDER
from decklab_core.native_slot_control import SlotConsole, _wait_for_new_target, start_download
from decklab_core.storage import IdentityError
from decklab_core.tasks import TaskError
from decklab_core.wiring_diagnosis import (
    BootOutputObserver, WiringEvidence, boot_marker, classify, echo_status, identity_status, record_diagnosis,
    valid_diagnosis,
)

USB = {'port_path': [2, 3], 'vendor_id': 0x361c, 'product_id': 0x1001, 'usb_address': 4}
STEPS = ('controller', 'control', 'boot-output', 'usb', 'loader', 'echo', 'identity', 'binding')


def diagnosis(code='ok', **fields):
    document = {
        'version': 1, 'code': code, 'severity': 'ok' if code == 'ok' else 'error', 'step': '', 'mode': 'identity',
        'identity_status': 'confirmed', 'serial': 'SN-EXAMPLE-1', 'uart_port': 'PORT_A', 'usb_path': '2-3',
        'target_id': 'target-new', 'target_generation': 'generation-new',
        'checks': [{'step': step, 'status': 'ok', 'code': ''} for step in STEPS], 'actions': [], 'rotation': None,
    }
    document.update(fields)
    return document


class FakeDevice:
    """Device buffer accessors only; the observer must not touch anything else."""

    def __init__(self, by_path, connection_id='uart-a', serial='', **attributes):
        self.by_path, self.dev, self.connection_id, self.serial = by_path, '/dev/PORT_' + by_path, connection_id, serial
        self.present, self.fd, self.simulated, self.controller_role = True, 3, False, None
        self.stop = threading.Event()
        self.operation_lock = threading.Lock()
        self.file_transfer = SimpleNamespace(active=False)
        self.base, self.buf, self.bytes = 0, bytearray(), 0
        self.__dict__.update(attributes)

    def receive(self, text):
        data = text.encode()
        self.buf += data
        self.bytes += len(data)

    def now_off(self):
        return self.base + len(self.buf)

    def _since(self, base):
        return bytes(self.buf[max(base - self.base, 0):]).decode('utf-8', 'replace')


class FakeTime:
    def __init__(self, start=100.0):
        self.now = start

    def monotonic(self):
        return self.now

    def wait(self, seconds):
        self.now += seconds
        return False


def manager_with(*devices):
    return SimpleNamespace(lock=threading.Lock(), devices={device.by_path: device for device in devices})


class BootStageTests(unittest.TestCase):
    def test_collector_copy_equals_the_mcp_copy(self):
        # decklab_mcp.py ships in Web-only updates against older collectors,
        # so it keeps its own copy instead of importing boot_stage.
        self.assertEqual(boot_stage.BOARD_STAGE_NOISE.pattern, decklab_mcp._BOARD_STAGE_NOISE.pattern)
        self.assertEqual(boot_stage.BOARD_STAGE_NOISE.flags, decklab_mcp._BOARD_STAGE_NOISE.flags)
        self.assertEqual([(stage, pattern.pattern, pattern.flags) for stage, pattern in boot_stage.BOARD_STAGE_MARKERS],
                         [(stage, pattern.pattern, pattern.flags) for stage, pattern in decklab_mcp._BOARD_STAGE_MARKERS])
        with open(decklab_mcp.__file__, encoding='utf-8') as handle:
            source = handle.read()
        self.assertIsNone(re.search(r'^\s*(?:from|import)\s+\S*boot_stage', source, re.M))

    def test_get_board_stage_classifications_are_pinned(self):
        markers = decklab_mcp.Adapter._board_stage_markers
        decide = decklab_mcp.Adapter._board_stage_decision
        lines = ['2026-01-01 00:00:00 ROM: usb download handler', 'fastboot_handle_command getvar:version-bootloader',
                 'unknown variable version-bootloader']
        self.assertEqual([row['stage'] for row in markers(lines)], ['bootrom'])
        self.assertEqual(decide(None, markers(lines)), ('bootrom', 'serial-log'))
        self.assertEqual(decide('bootrom', markers(lines)), ('bootrom', 'usb+serial-log'))
        booted = markers(lines + ['U-Boot SPL 2022.10', '[    1.234] Linux version 6.6.0'])
        self.assertEqual([row['stage'] for row in booted], ['bootrom', 'spl', 'linux'])
        self.assertEqual(decide('bootrom', booted), ('linux', 'serial-log'))
        self.assertEqual(decide('loader', []), ('uboot-download', 'usb'))
        self.assertEqual(decide(None, []), ('unknown', 'none'))

    def test_boot_marker_uses_the_same_noise_filter(self):
        self.assertEqual(boot_marker('getvar version: U-Boot 2022.10\n'), '')
        self.assertEqual(boot_marker('noise\n\x00 U-Boot 2022.10 (Jan 01)\n'), 'uboot-download')
        self.assertEqual(boot_marker('DDR training consume 10ms\n'), 'spl')
        self.assertEqual(boot_marker('board login: '), 'linux')


class ObserverTests(unittest.TestCase):
    def test_only_new_received_bytes_on_physical_non_controller_ports_count(self):
        own, other = FakeDevice('a', 'uart-a'), FakeDevice('b', 'uart-b')
        controller = FakeDevice('c', 'uart-c', controller_role={'provider': PROVIDER})
        simulated = FakeDevice('d', 'uart-d', simulated=True)
        closed = FakeDevice('e', 'uart-e', fd=None)
        other.receive('U-Boot 2022.10 before the reset\n')
        manager = manager_with(own, other, controller, simulated, closed)
        observer = BootOutputObserver()
        observer.begin(manager)
        self.assertEqual([port['port']['connection_id'] for port in observer.ports], ['uart-a', 'uart-b'])
        self.assertEqual(observer.poll(manager), [])
        for device in (controller, simulated):
            device.receive('U-Boot 2022.10\n')
        # Collector status lines are not received bytes: buf and bytes stay.
        self.assertEqual(observer.poll(manager), [])
        own.receive('U-Bo')
        rows = observer.poll(manager)
        self.assertEqual([(row['connection_id'], row['marker']) for row in rows], [('uart-a', '')])
        other.receive('ot SPL noise\nU-Boot SPL 2022.10\n')
        own.receive('ot 2022.10\n')
        rows = observer.poll(manager)
        self.assertEqual([(row['connection_id'], row['marker']) for row in rows],
                         [('uart-a', 'uboot-download'), ('uart-b', 'spl')])
        self.assertNotIn('text', rows[0])
        self.assertNotIn('U-Boot', json.dumps(rows))

    def test_reconnected_or_replaced_port_is_ignored(self):
        device, replaced = FakeDevice('a', 'uart-a'), FakeDevice('b', 'uart-b')
        manager = manager_with(device, replaced)
        observer = BootOutputObserver()
        observer.begin(manager)
        device.connection_id = 'uart-a-reconnected'
        device.receive('U-Boot 2022.10\n')
        manager.devices['b'] = FakeDevice('b', 'uart-b')
        manager.devices['b'].receive('U-Boot 2022.10\n')
        self.assertEqual(observer.poll(manager), [])
        observer.stop()
        self.assertEqual(observer.poll(manager), [])

    def test_excluded_connection_is_not_watched(self):
        manager = manager_with(FakeDevice('a', 'uart-a'), FakeDevice('b', 'uart-b'))
        observer = BootOutputObserver()
        observer.begin(manager, exclude_connections=('uart-b',))
        self.assertEqual([port['port']['connection_id'] for port in observer.ports], ['uart-a'])


class EvidenceTests(unittest.TestCase):
    def test_identity_status_mapping(self):
        def reader(serial=None, state='completed', error=''):
            return {'state': state, 'error': error, 'result': {'serial': serial} if serial is not None else {}}

        self.assertEqual(identity_status(reader('SN-EXAMPLE-1')), ('confirmed', ''))
        self.assertEqual(identity_status(reader('')), ('empty', ''))
        self.assertEqual(identity_status(reader()), ('empty', ''))
        self.assertEqual(identity_status(reader('0123456789ABCDEF')), ('placeholder', ''))
        registry = SimpleNamespace(has_conflict=lambda serial: serial == 'SN-EXAMPLE-1')
        self.assertEqual(identity_status(reader('SN-EXAMPLE-1'), registry=registry), ('conflict', ''))
        targets = [{'target_id': 'other', 'serial': 'SN-EXAMPLE-2'}]
        self.assertEqual(identity_status(reader('SN-EXAMPLE-2'), target_id='mine', targets=targets), ('conflict', ''))
        self.assertEqual(identity_status(reader('SN-EXAMPLE-2'), target_id='other', targets=targets), ('confirmed', ''))
        self.assertEqual(identity_status(reader('SN-EXAMPLE-1'), expected_serial='SN-EXAMPLE-2'), ('mismatch', ''))
        failed = reader(state='failed', error='ambiguous EEPROM bus')
        self.assertEqual(identity_status(failed), ('unreadable', 'i2c-bus-ambiguous'))
        self.assertEqual(identity_status(reader(state='failed', error='RAM boot EEPROM identity differs')),
                         ('mismatch', ''))
        self.assertEqual(identity_status(reader(state='failed', error='other')), ('not-read', ''))
        self.assertEqual(identity_status(reader(state='failed', error='other'), link_verified=True), ('unreadable', ''))
        self.assertEqual(identity_status(None), ('not-read', ''))

    def test_echo_status(self):
        own, other = object(), object()
        self.assertEqual(echo_status([], own), 'none')
        self.assertEqual(echo_status([own], own), 'unique')
        self.assertEqual(echo_status([other], own), 'other')
        self.assertEqual(echo_status([own, other], own), 'ambiguous')

    def test_evidence_is_trimmed_and_holds_no_console_text(self):
        evidence = WiringEvidence('identity')
        device = FakeDevice('x' * 4000, 'uart-a')
        evidence.uart(device, 'uart-a')
        evidence.control({'acknowledged': True}, issued=True)
        evidence.boot_output([dict(connection_id=f'uart-{index}', dev='/dev/PORT_A', by_path='p' * 4000,
                                   serial='', marker='spl', elapsed_ms=10) for index in range(8)])
        document = evidence.encoded()
        self.assertIsNotNone(document)
        self.assertLessEqual(len(json.dumps(document, ensure_ascii=False).encode()), 15 * 1024)
        self.assertEqual(document['control'], {'result': 'acknowledged', 'serial_written': False})
        evidence.control({}, issued=False)
        self.assertEqual(evidence.document['control']['result'], 'not-sent')
        evidence.error('bad\x1b[31m\nline')
        self.assertEqual(evidence.document['error'], 'bad[31mline')

    def test_classify_is_best_effort(self):
        evidence = WiringEvidence('identity')
        self.assertIsNone(classify(SimpleNamespace(supports_board=False), evidence))
        self.assertIsNone(classify(SimpleNamespace(supports_board=True), evidence))
        failing = SimpleNamespace(supports_board=True, wiring_diagnosis=Mock(side_effect=TaskError('down', 503)))
        self.assertIsNone(classify(failing, evidence))
        for reply in (None, {'code': 'ok'}, diagnosis(code='new-code'), dict(diagnosis(), extra=1),
                      diagnosis(checks=[]), diagnosis(serial='x' * 5000)):
            with self.subTest(reply=str(reply)[:40]):
                owner = SimpleNamespace(supports_board=True, wiring_diagnosis=Mock(return_value=reply))
                self.assertIsNone(classify(owner, evidence))
        owner = SimpleNamespace(supports_board=True, wiring_diagnosis=Mock(return_value=diagnosis()))
        self.assertEqual(classify(owner, evidence)['code'], 'ok')
        owner.wiring_diagnosis.assert_called_once_with('classify', evidence={'version': 1, 'mode': 'identity'})
        self.assertTrue(valid_diagnosis(diagnosis()))

    def test_record_diagnosis_updates_the_result_and_never_raises(self):
        context = SimpleNamespace(id='task-1', store=Mock())
        owner = SimpleNamespace(supports_board=True, wiring_diagnosis=Mock(return_value=diagnosis('no-new-usb')))
        receipt = {'provider': 'home-assistant', 'acknowledged': True, 'observation': 'not-checked'}
        self.assertEqual(record_diagnosis(context, owner, WiringEvidence(), receipt)['code'], 'no-new-usb')
        context.store.update.assert_called_once_with('task-1', result={
            'control': receipt, 'control_result': 'acknowledged', 'diagnosis': diagnosis('no-new-usb')})
        context.store.update.side_effect = TaskError('rejected', 409)
        self.assertIsNone(record_diagnosis(context, owner, WiringEvidence(), receipt))
        context.store.update.reset_mock()
        self.assertIsNone(record_diagnosis(context, SimpleNamespace(supports_board=False), WiringEvidence(), receipt))
        context.store.update.assert_not_called()


class WaitTests(unittest.TestCase):
    def setUp(self):
        self.clock = FakeTime()
        for module in ('native_slot_control', 'native_control_download'):
            patcher = patch(f'decklab_core.{module}.time', self.clock)
            patcher.start()
            self.addCleanup(patcher.stop)
        self.console = Mock()
        self.console.parent.cancelled.wait.side_effect = self.clock.wait
        self.discovery = Mock()
        self.discovery.get.side_effect = lambda target_id, generation: {'id': target_id, 'generation': generation}

    def scans(self, *rows):
        scans = list(rows)

        def refresh():
            targets = scans.pop(0) if len(scans) > 1 else scans[0]
            return {'available': True, 'targets': [{'target_id': name, 'target_generation': name + '-gen',
                                                    'present': True, 'mode': 'bootrom', 'usb': {'port_path': [2, 3]}}
                                                   for name in targets]}
        self.discovery.refresh.side_effect = refresh

    def test_rejected_pre_ack_candidate_is_discarded_and_the_wait_continues(self):
        self.scans(['stale'], [], ['fresh'])
        evidence = WiringEvidence()
        before = set()
        self.assertEqual(_wait_for_new_target(self.discovery, self.console, before, evidence=evidence),
                         {'id': 'fresh', 'generation': 'fresh-gen'})
        self.assertIn(('stale', 'stale-gen'), before)
        self.assertEqual([(row['target_id'], row['appeared_before_ack'], row['rejected'])
                          for row in evidence.document['new_usb']],
                         [('stale', True, 'vanished-before-reset'), ('fresh', False, '')])
        self.console.parent.stage.assert_not_called()

    def test_pre_ack_candidate_that_stays_is_accepted_after_settling(self):
        self.scans(['early'])
        started = self.clock.now
        self.assertEqual(_wait_for_new_target(self.discovery, self.console, set())['id'], 'early')
        self.assertGreaterEqual(self.clock.now - started, 1.5)

    def test_two_new_targets_are_ambiguous_and_one_timeout_is_no_new_usb(self):
        self.scans(['one', 'two'])
        evidence = WiringEvidence()
        with self.assertRaisesRegex(TaskError, '多个新下载设备'):
            _wait_for_new_target(self.discovery, self.console, set(), evidence=evidence)
        self.assertEqual(len(evidence.document['new_usb']), 2)
        self.console.parent.stage.assert_called_once_with('slot-usb-observation-stopped')
        self.console.reset_mock()
        self.console.parent.cancelled.wait.side_effect = self.clock.wait
        self.scans(['old'])
        started = self.clock.now
        with self.assertRaisesRegex(TaskError, '未发现新的下载设备'):
            _wait_for_new_target(self.discovery, self.console, {('old', 'old-gen')}, evidence=evidence)
        self.assertEqual(evidence.document['new_usb'], [])
        self.assertGreaterEqual(self.clock.now - started, 30)
        self.assertLess(self.clock.now - started, 31)
        self.console.parent.stage.assert_called_once_with('slot-usb-observation-stopped')


class FakeReader:
    """EEPROMTask stand-in: runs the link probe, then stores one reader receipt."""
    serial = 'SN-EXAMPLE-1'

    def __init__(self, store):
        self.store = store

    def __call__(self, discovery, binding, actor, link_probe=None):
        self.binding, self.probe = binding, link_probe
        self.task_id, self.generation = 'reader-task', binding.target_generation
        return self

    def call(self, action, **params):
        pass

    def run(self, context):
        receipt = {'state': 'completed', 'result': {'serial': self.serial, 'target_generation': self.generation}}
        try:
            self.probe(self.binding, Mock())
        except TaskError as error:
            receipt = {'state': 'failed', 'error': str(error), 'result': {}}
        self.store.readers[self.task_id] = receipt


class StartDownloadTests(unittest.TestCase):
    def run_identification(self, *, serial='SN-EXAMPLE-1', echo=None, owner_reply=None, link_sent=True,
                           bind_error=None):
        clock = FakeTime()
        device = FakeDevice('a', 'uart-a')
        other = FakeDevice('b', 'uart-b', serial='SN-EXAMPLE-2')
        manager = manager_with(device, other)
        manager.board_registry = None
        manager.bind_linked_console = Mock(side_effect=bind_error)
        owner = SimpleNamespace(supports_board=True, wiring_diagnosis=Mock(return_value=owner_reply or diagnosis()))
        updates = []
        store = SimpleNamespace(readers={}, request_digest=lambda value: 'digest',
                                update=lambda task_id, **fields: updates.append(fields))
        store.get = lambda task_id: store.readers[task_id]
        context = SimpleNamespace(id='slot-task', store=store, stage=Mock(), check=lambda: None, issued=Mock(),
                                  mark_outcome=Mock(), cancelled=SimpleNamespace(wait=clock.wait))
        outcome = {}

        def start_board(kind, actor, client, serial_, run, **options):
            try:
                outcome['result'] = run(context)
            except (TaskError, IdentityError) as error:
                outcome['error'] = error
            return {'id': context.id}
        manager.tasks = SimpleNamespace(registry_owner=owner, store=store, start_board=start_board)
        attached = []
        discovery = Mock(argv=('fixture-executor',))
        discovery.refresh.side_effect = lambda: {'available': True, 'targets': [
            {'target_id': 'target-new', 'target_generation': 'generation-new', 'present': True, 'mode': 'bootrom',
             'usb': {'port_path': [2, 3]}}] if attached else []}
        discovery.get.return_value = {'id': 'target-new', 'generation': 'generation-new', 'document': {'device': USB}}
        discovery.executor.discover.return_value = {'devices': [dict(device=USB, mode='loader', link_sent=link_sent)]}
        discovery.manager.console_links.finish.return_value = [other] if echo == 'other' else [device]

        def send(check, report, transport):
            check()
            report('issued')
            attached.append(True)
            device.receive('U-Boot SPL 2022.10\n')
            report('acknowledged')

        transaction = Mock()
        transaction.actor_scope.return_value = transaction.task_scope.return_value = nullcontext()
        transaction.begin.return_value = nullcontext(Mock())
        reader = FakeReader(store)
        reader.serial = serial
        console = SlotConsole(manager, device, 'uart-a', device.stop)
        controller = {'controller': 'controllerA', 'slot_number': 1, 'slot_digest': 'digest', 'prior_serial': ''}
        with patch('decklab_core.flash_tasks._discovery', return_value=discovery), \
                patch('decklab_core.native_slot_control.transactions_for', return_value=transaction), \
                patch('decklab_core.native_slot_control.executor_capabilities', return_value={'eeprom_identity'}), \
                patch('decklab_core.native_slot_control.EEPROMTask', reader), \
                patch('decklab_core.native_slot_control.time', clock), \
                patch('decklab_core.native_control_download.time', clock):
            start_download(console, controller, 'client-1', 'request-1', 'digest', lambda: None, send, lambda: None)
        evidence = owner.wiring_diagnosis.call_args.kwargs['evidence'] if owner.wiring_diagnosis.called else None
        return SimpleNamespace(outcome=outcome, manager=manager, device=device, other=other, updates=updates,
                               evidence=evidence)

    def test_success_binds_and_returns_the_diagnosis(self):
        run = self.run_identification()
        self.assertEqual(run.outcome['result'], {'ok': True, 'action': 'enter-download', 'control': run.updates[-1]['result']['control'],
                                                 'control_result': 'acknowledged', 'diagnosis': diagnosis()})
        run.manager.bind_linked_console.assert_called_once_with(run.device, 'SN-EXAMPLE-1', 'uart-a', slot_task='slot-task')
        self.assertEqual(run.updates[-1]['result']['diagnosis'], diagnosis())
        self.assertEqual(run.updates[-1]['result']['control_result'], 'acknowledged')
        evidence = run.evidence
        self.assertEqual(evidence['binding'], {'status': 'requested'})
        self.assertEqual(evidence['identity']['status'], 'confirmed')
        self.assertEqual(evidence['echo']['status'], 'unique')
        self.assertEqual([(row['connection_id'], row['marker']) for row in evidence['boot_output']], [('uart-a', 'spl')])
        self.assertEqual(evidence['new_usb'][0]['endpoint'], '2-3')
        self.assertNotIn('U-Boot', json.dumps(evidence))
        self.assertNotIn('link_token', json.dumps(evidence))

    def test_echo_from_another_identified_uart_does_not_bind(self):
        run = self.run_identification(echo='other', owner_reply=diagnosis('echo-from-other-uart'))
        self.assertRegex(str(run.outcome['error']), '回显来自另一根已识别的串口')
        run.manager.bind_linked_console.assert_not_called()
        self.assertEqual(run.evidence['echo']['status'], 'other')
        self.assertEqual(run.evidence['echo']['consoles'][0]['serial'], 'SN-EXAMPLE-2')
        self.assertEqual(run.updates[-1]['result']['diagnosis']['code'], 'echo-from-other-uart')

    def test_empty_placeholder_or_conflicting_serial_never_binds(self):
        for serial, status in (('', 'empty'), ('0123456789ABCDEF', 'placeholder')):
            with self.subTest(status=status):
                run = self.run_identification(serial=serial)
                self.assertIn('error', run.outcome)
                run.manager.bind_linked_console.assert_not_called()
                self.assertEqual(run.evidence['identity']['status'], status)
                self.assertNotIn('binding', run.evidence)
        with self.subTest(status='conflict'), \
                patch('decklab_core.native_slot_control.identity_status', return_value=('conflict', '')):
            run = self.run_identification()
            self.assertRegex(str(run.outcome['error']), '冲突')
            run.manager.bind_linked_console.assert_not_called()

    def test_link_nonce_not_sent_never_reports_a_ready_loader(self):
        run = self.run_identification(link_sent=False, owner_reply=diagnosis('loader-unavailable'))
        self.assertIn('error', run.outcome)
        run.manager.bind_linked_console.assert_not_called()
        self.assertEqual(run.evidence['loader']['prepared'], False)
        self.assertEqual(run.evidence['loader']['reason'], 'prepare-failed')
        self.assertEqual(run.evidence['echo']['sent'], False)
        self.assertEqual(run.evidence['echo']['status'], 'not-sent')

    def test_bind_identity_error_is_recorded_as_a_failed_binding(self):
        # A concurrent identification can claim the serial after the
        # identity check; the receipt must not keep binding=requested.
        run = self.run_identification(bind_error=IdentityError('该板已有另一个在线串口，未自动绑定'),
                                      owner_reply=diagnosis('unknown'))
        self.assertIsInstance(run.outcome['error'], IdentityError)
        run.manager.bind_linked_console.assert_called_once()
        self.assertEqual(run.evidence['binding'], {'status': 'failed'})
        self.assertIn('另一个在线串口', run.evidence['error'])
        self.assertEqual(run.updates[-1]['result']['diagnosis']['code'], 'unknown')

    def test_missing_go_owner_keeps_the_identification_without_diagnosis(self):
        run = self.run_identification(owner_reply={'unexpected': True})
        self.assertNotIn('diagnosis', run.outcome['result'])
        run.manager.bind_linked_console.assert_called_once()
        self.assertFalse(any('diagnosis' in update.get('result', {}) for update in run.updates))


class NativeOwnerTests(unittest.TestCase):
    def test_wrapper_is_read_only_and_checks_the_reply_shape(self):
        from decklab_core.native_registry_owner import NativeRegistryOwner
        from decklab_core.tasks import RegistryUnavailable
        owner = object.__new__(NativeRegistryOwner)
        owner._runtime_taken = True
        with patch.object(NativeRegistryOwner, 'supports_board', new_callable=PropertyMock, return_value=True), \
                patch.object(NativeRegistryOwner, '_call', return_value={'diagnosis': diagnosis()}) as call:
            self.assertEqual(owner.wiring_diagnosis('classify', evidence={'version': 1}), diagnosis())
            call.assert_called_once_with('wiring-diagnosis', {'evidence': {'version': 1}, 'action': 'classify'})
            call.return_value = {}
            with self.assertRaises(RegistryUnavailable):
                owner.wiring_diagnosis('classify', evidence={})
        with patch.object(NativeRegistryOwner, 'supports_board', new_callable=PropertyMock, return_value=False):
            with self.assertRaises(RegistryUnavailable):
                owner.wiring_diagnosis('classify', evidence={})


if __name__ == '__main__':
    unittest.main()

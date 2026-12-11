"""Pair-only slot identification without a board EEPROM."""
import threading
import unittest
from contextlib import nullcontext
from types import SimpleNamespace
from unittest.mock import Mock, patch

from decklab_core.native_slot_control import EchoConsole, pair_slot_control_available, start_download
from decklab_core.storage import IdentityError
from decklab_core.tasks import TaskError

URL = 'http://ha.example.test'
USB = {'port_path': [2, 3], 'vendor_id': 0x361c, 'product_id': 0x1001, 'usb_address': 4}
ORIGIN_KEY = 'controllerA/1'
STEPS = ('controller', 'control', 'boot-output', 'usb', 'loader', 'echo', 'identity', 'binding')


def diagnosis(code):
    return {'version': 1, 'code': code, 'severity': 'error' if code not in ('ok', 'ready') else 'ok',
            'step': '', 'mode': 'pair-only', 'identity_status': 'not-read', 'serial': '', 'uart_port': '',
            'usb_path': '', 'target_id': '', 'target_generation': '',
            'checks': [{'step': step, 'status': 'ok', 'code': ''} for step in STEPS],
            'actions': [], 'rotation': None}


def slot_inventory():
    return {'device': 'controllerA', 'number': 1, 'name': 'Controller A', 'area': 'desk',
            'entities': {'reset': 'switch.ctrl_board_1_reset',
                         'enter-download': 'button.ctrl_board_1_fastboot_mode'}}


class FakeDevice:
    def __init__(self, by_path, connection_id='uart-a', serial=''):
        self.by_path, self.dev, self.connection_id, self.serial = by_path, '/dev/PORT_' + by_path, connection_id, serial
        self.present, self.fd, self.simulated, self.controller_role = True, 3, False, None
        self.stop = threading.Event()
        self.operation_lock = threading.Lock()
        self.file_transfer = SimpleNamespace(active=False)
        self.base, self.buf, self.bytes = 0, bytearray(), 0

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


class PairAvailabilityTests(unittest.TestCase):
    def test_only_a_go_owner_that_advertises_pair_slot_control_may_pair(self):
        for owner, want in (
                (SimpleNamespace(supports_board=True, ready={'pair_slot_control': True},
                                 board_identity=Mock()), True),
                (SimpleNamespace(supports_board=True, ready={}, board_identity=Mock()), False),
                (SimpleNamespace(supports_board=True, ready={'pair_slot_control': True}), False),
                (SimpleNamespace(supports_board=False, ready={'pair_slot_control': True},
                                 board_identity=Mock()), False)):
            with self.subTest(want=want):
                self.assertEqual(pair_slot_control_available(SimpleNamespace(registry_owner=owner)), want)
        self.assertFalse(pair_slot_control_available(SimpleNamespace()))


class PairOnlyStartDownloadTests(unittest.TestCase):
    def run_slot(self, *, echo=('target',), ready=None, saving=False):
        clock = FakeTime()
        target, other = FakeDevice('a', 'uart-a'), FakeDevice('b', 'uart-b')
        devices = {'target': target, 'other': other}
        manager = manager_with(target, other)
        updates = []
        store = SimpleNamespace(readers={}, request_digest=lambda value: 'digest',
                                update=lambda task_id, **fields: updates.append(fields))
        store.get = lambda task_id: store.readers[task_id]
        context = SimpleNamespace(id='slot-task', store=store, stage=Mock(), check=lambda: None,
                                  issued=Mock(), mark_outcome=Mock(),
                                  cancelled=SimpleNamespace(wait=clock.wait))
        outcome = {}

        def start_board(kind, actor, client, serial_, run, **options):
            outcome['options'] = options
            try:
                outcome['result'] = run(context)
            except (TaskError, IdentityError) as error:
                outcome['error'] = error
            return {'id': context.id}

        owner = SimpleNamespace(supports_board=True,
                                ready={'pair_slot_control': True} if ready is None else ready,
                                board_identity=Mock(return_value={'changed': True}),
                                wiring_diagnosis=Mock(side_effect=lambda action, evidence: diagnosis(
                                    'uart-not-wired' if evidence.get('echo', {}).get('status') == 'none' else
                                    'uart-ambiguous' if evidence.get('echo', {}).get('status') == 'ambiguous'
                                    else 'unknown')))
        registry = Mock()
        registry.pair_slot_control = Mock(return_value={'changed': True})
        manager.tasks = SimpleNamespace(registry_owner=owner, store=store, start_board=start_board)
        manager.board_registry = registry
        manager.bind_linked_console = Mock()
        attached = []
        discovery = Mock(argv=('fixture-executor',))
        discovery.manager = manager
        discovery.refresh.side_effect = lambda: {'available': True, 'targets': [
            {'target_id': 'target-new', 'target_generation': 'generation-new', 'present': True,
             'mode': 'bootrom', 'usb': {'port_path': [2, 3]}}] if attached else []}
        discovery.get.return_value = {'id': 'target-new', 'generation': 'generation-new',
                                      'document': {'device': USB, 'endpoint': '2.3'}}
        discovery.executor.discover.return_value = {'devices': [dict(device=USB, mode='bootrom', link_sent=True)]}
        manager.console_links = Mock()
        manager.console_links.finish.return_value = [devices[name] for name in echo]

        def send(check, report, transport):
            check()
            report('issued')
            attached.append(True)
            report('acknowledged')

        transaction = Mock()
        transaction.actor_scope.return_value = transaction.task_scope.return_value = nullcontext()
        transaction.begin.return_value = nullcontext(Mock())
        console = EchoConsole(manager, '')
        controller = {'controller': 'controllerA', 'slot_number': 1, 'slot_digest': 'digest', 'prior_serial': '',
                      'any_uart': True}
        slots = Mock()
        saving_doc = None
        if saving:
            # The shape start_slot() hands to start_download: inventory is the
            # scanned slot entry, not a slot-keyed mapping.
            saving_doc = {'origin': URL, 'key': ORIGIN_KEY,
                          'inventory': slot_inventory(), 'slots': slots}
        with patch('decklab_core.flash_tasks._discovery', return_value=discovery), \
                patch('decklab_core.native_slot_control.transactions_for', return_value=transaction), \
                patch('decklab_core.native_slot_control.executor_capabilities', return_value={'ram_boot'}), \
                patch('decklab_core.native_slot_control.EEPROMTask') as reader, \
                patch('decklab_core.native_slot_control.time', clock):
            try:
                start_download(console, controller, 'client-1', 'request-1', 'digest',
                               lambda: None, send, lambda: None, connection='k' * 24, saving=saving_doc)
            except TaskError as error:
                outcome['start_error'] = error
        return SimpleNamespace(outcome=outcome, manager=manager, registry=registry, owner=owner,
                               reader=reader, updates=updates, slots=slots)

    def test_unique_echo_records_the_pairing_without_reading_the_board(self):
        run = self.run_slot(saving=True)
        result = run.outcome['result']
        self.assertEqual(result['serial'], '')
        self.assertEqual(result['paired']['connection_id'], 'uart-a')
        self.assertEqual(result['paired']['usb_endpoint'], '2.3')
        self.assertEqual(result['paired']['target_generation'], 'generation-new')
        run.reader.assert_not_called()
        run.manager.bind_linked_console.assert_not_called()
        run.manager.board_registry.pair_slot_control.assert_called_once()
        pair = run.manager.board_registry.pair_slot_control.call_args.args[0]
        self.assertEqual(pair['target_id'], 'target-new')
        self.assertEqual(pair['target_generation'], 'generation-new')
        self.assertEqual(pair['endpoint'], '2.3')
        self.assertEqual(pair['origin'], URL)
        self.assertEqual(pair['slot_key'], ORIGIN_KEY)
        self.assertEqual(pair['entities']['enter-download'], 'button.ctrl_board_1_fastboot_mode')
        evidence = pair['evidence']
        self.assertEqual(evidence['mode'], 'pair-only')
        self.assertTrue(evidence['any_uart'])
        self.assertEqual(evidence['new_usb'][0]['endpoint'], '2.3')
        self.assertEqual(evidence['new_usb'][0]['endpoint'], pair['endpoint'],
                         'the Go owner compares the evidence path with the target document')
        self.assertEqual(evidence['echo']['status'], 'unique')
        self.assertEqual(evidence['identity']['status'], 'pending')
        self.assertEqual(evidence['binding'], {'status': 'requested'})
        self.assertEqual(evidence['identity']['serial'], '')
        self.assertEqual(run.manager.board_registry.pair_slot_control.call_args.kwargs,
                         {'path': 'a', 'dev': '/dev/PORT_a', 'connection_id': 'uart-a', 'task_id': 'slot-task'})

    def test_zero_or_multiple_echoes_never_pair(self):
        for echo, status in (((), 'none'), (('target', 'other'), 'ambiguous')):
            with self.subTest(status=status):
                run = self.run_slot(echo=echo)
                self.assertIn('error', run.outcome)
                run.manager.board_registry.pair_slot_control.assert_not_called()
                run.reader.assert_not_called()
                run.manager.bind_linked_console.assert_not_called()
                self.assertEqual(run.updates[-1]['result']['diagnosis']['code'],
                                 'uart-not-wired' if status == 'none' else 'uart-ambiguous')

    def test_missing_owner_flag_refuses_before_any_reset(self):
        run = self.run_slot(ready={})
        error = run.outcome['start_error']
        self.assertEqual(error.status, 409)
        self.assertIn('不支持只配对识别', str(error))
        self.assertNotIn('options', run.outcome)
        self.assertNotIn('result', run.outcome)

    def test_reset_verification_still_requires_eeprom_identity(self):
        manager = manager_with()
        manager.tasks = SimpleNamespace(registry_owner=SimpleNamespace(
            supports_board=True, ready={'pair_slot_control': True}), store=Mock())
        discovery = Mock(argv=('fixture-executor',))
        with patch('decklab_core.flash_tasks._discovery', return_value=discovery), \
                patch('decklab_core.native_slot_control.executor_capabilities', return_value={'ram_boot'}):
            with self.assertRaises(TaskError) as raised:
                start_download(EchoConsole(manager, 'SN-EXAMPLE-1'),
                               {'controller': 'controllerA', 'slot_number': 1, 'slot_digest': 'digest',
                                'prior_serial': 'SN-EXAMPLE-1', 'any_uart': True, 'verify': True},
                               'client-1', 'request-1', 'digest', lambda: None, Mock(), Mock(),
                               connection='k' * 24)
        self.assertEqual(raised.exception.status, 409)
        self.assertIn('复位核对', str(raised.exception))


class PairEvidenceTests(unittest.TestCase):
    def test_evidence_endpoint_uses_the_flash_document_dot_format(self):
        from decklab_core.native_slot_control import _endpoint
        self.assertEqual(_endpoint({'usb': {'port_path': [1, 2, 3]}}), '1.2.3')
        self.assertEqual(_endpoint({'usb': {'port_path': [2, 3]}}), '2.3')
        self.assertEqual(_endpoint({}), '')

    def test_pair_only_evidence_keeps_a_pending_identity(self):
        from decklab_core.wiring_diagnosis import WiringEvidence
        evidence = WiringEvidence('pair-only', any_uart=True)
        self.assertEqual(evidence.document['mode'], 'pair-only')
        self.assertTrue(evidence.document['any_uart'])
        evidence.identity('pending')
        self.assertEqual(evidence.document['identity']['status'], 'pending')
        self.assertNotIn('loader', evidence.document)


if __name__ == '__main__':
    unittest.main()

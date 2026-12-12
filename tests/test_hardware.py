"""Configured helper processes use only local fixtures, never real hardware."""
import json
import io
import os
from pathlib import Path
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

from decklab_core.hardware import HardwareBook
from decklab_core.tasks import TaskCancelled, TaskError
from decklab_core.demo import DemoManager
from decklab_core.storage import Store
from decklab_core.task_actions import TaskActions


class HardwareConfigTests(unittest.TestCase):
    @unittest.skipUnless(sys.platform.startswith('linux'), 'requires Linux USB port links')
    def test_download_ports_uses_only_the_kernel_verified_usb_peer(self):
        from decklab_core.flash_discovery import download_ports

        with tempfile.TemporaryDirectory() as directory:
            tree = Path(directory)
            for source, peer, port, expected in (
                    ('4-0:1.0/usb4-port1', '3-0:1.0/usb3-port2', '4-1', [[4, 1], [3, 2]]),
                    ('5-3.5:1.0/5-3.5-port1', '6-2.7:1.0/6-2.7-port4', '5-3.5.1',
                     [[5, 3, 5, 1], [6, 2, 7, 4]])):
                with self.subTest(port=port):
                    origin, companion = tree / source, tree / peer
                    origin.mkdir(parents=True)
                    companion.mkdir(parents=True)
                    (origin / 'peer').symlink_to(companion)
                    self.assertEqual(download_ports(port, tree), expected[:1])
                    (companion / 'peer').symlink_to(origin)
                    self.assertEqual(download_ports(port, tree), expected)

    def test_disabled_default_and_invalid_configuration(self):
        with self.assertRaises(TaskError):
            HardwareBook().command('SN', 'reset', 'web')
        for values in ({'argv': ['relative']}, {'argv': [sys.executable], 'timeout': True},
                       {'argv': [sys.executable], 'timeout': 0},
                       {'argv': [sys.executable], 'allow_agent': 1},
                       {'argv': [sys.executable, '{serial.__class__}']},
                       {'argv': [sys.executable, '{serial!r}']},
                       {'argv': [sys.executable, '{unknown}']},
                       {'argv': [sys.executable, '\x00']},
                       {'argv': [sys.executable], 'shell': True}):
            with self.subTest(values=values), self.assertRaises(ValueError):
                HardwareBook({'boards': {'SN': {'reset': values}}})
        for document in ({'ports': {}}, {'boards': {'': {}}}, {'boards': {'SN': {'unknown': {}}}}):
            with self.assertRaises(ValueError):
                HardwareBook(document)

    def test_download_ports_rejects_invalid_native_replies(self):
        from decklab_core.flash_discovery import download_ports

        for reply in ([[3, 2]], [[4, 1], [3, 256]], [[4, 1], [4, 1]],
                      [[4, 1], [3, True]], [[4, 1], [3, 2], [2, 1]]):
            with self.subTest(reply=reply), \
                    mock.patch('decklab_core.flash_discovery.native_linux_download_ports', return_value=reply), \
                    self.assertRaises(TaskError) as error:
                download_ports('4-1')
            self.assertEqual(error.exception.status, 502)

    def test_download_ports_never_turns_windows_usb_identity_into_libusb_address(self):
        from decklab_core.flash_discovery import download_ports

        with mock.patch('decklab_core.flash_discovery.native_linux_download_ports') as native:
            self.assertEqual(download_ports('win-' + 'cafe' * 8), [])
            for malformed in ('win-' + 'x' * 32, '1-256', '65536-1', '1-2.0', '1-2?'):
                with self.subTest(malformed=malformed), self.assertRaises(TaskError) as error:
                    download_ports(malformed)
                self.assertEqual(error.exception.status, 409)
            native.assert_not_called()

    def test_agent_policy_and_literal_argument_expansion(self):
        book = HardwareBook({'boards': {'SN': {'reset': {'argv': [sys.executable, '{serial}', '{device}', '{port}']}}}})
        with self.assertRaises(TaskError) as failure:
            book.command('SN', 'reset', 'agent')
        self.assertEqual(failure.exception.status, 403)
        device = mock.Mock(serial='SN', dev='tty; touch /tmp/unwanted', by_path='usb$(id)')
        command = book.boards['SN']['reset']
        self.assertEqual(command.expand(device), [sys.executable, 'SN', device.dev, device.by_path])

    def test_environment_file_limits_and_duplicate_fields(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'hardware.json'
            with mock.patch.dict(os.environ, DECKLAB_HARDWARE=str(path)):
                for raw in ('{"boards":{},"boards":{}}', ' ' * 65537):
                    path.write_text(raw)
                    with self.assertRaises(ValueError):
                        HardwareBook.from_env()
                path.write_text('{"boards":{}}', encoding='utf-8-sig')
                self.assertEqual(HardwareBook.from_env().boards, {})


@unittest.skipUnless(os.name in ('posix', 'nt'), 'requires a supported process-tree adapter')
class HardwareTaskTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        for module in ('device', 'devices'):
            patch = mock.patch('decklab_core.' + module + '.LOG_ROOT', str(self.root / 'logs'))
            patch.start(); self.addCleanup(patch.stop)
        self.store = Store(str(self.root / 'registry.sqlite3'))
        self.addCleanup(self.store.close)
        self.manager = DemoManager(self.store)
        self.addCleanup(self.manager.close)
        self.device = self.manager.resolve('demo-k1')
        self.actions = TaskActions(self.manager)

    def configure(self, code, allow_agent=False, timeout=60):
        helper = self.root / 'helper.py'
        helper.write_text(code)
        self.manager.hardware = HardwareBook({'boards': {self.device.serial: {'reset': {
            'argv': [sys.executable, str(helper), '{serial}', '{device}', '{port}'],
            'allow_agent': allow_agent, 'timeout': timeout}}}})

    def start(self, actor='web', **extra):
        return self.actions.start(dict(kind='hardware-reset', connection_id=self.device.connection_id, **extra),
                                  self.device, actor)

    def finish(self, response):
        self.assertEqual(response.status, 202, response.payload)
        task_id = response.payload['task']['id']
        with self.manager.tasks._lock:
            active = self.manager.tasks._active.get(task_id)
        if active:
            active[1].join(3)
            self.assertFalse(active[1].is_alive(), 'fixture helper did not stop')
        return self.manager.tasks.store.get(task_id)

    def ready(self):
        marker = self.root / 'ready'
        deadline = time.monotonic() + 2
        while not marker.exists() and time.monotonic() < deadline:
            time.sleep(0.01)
        self.assertTrue(marker.exists())

    def test_new_control_provider_executes_with_board_scope_and_original_task_receipt(self):
        from decklab_core.board_control import CONTROL_PROVIDERS
        from decklab_core.hardware import HardwareCommand

        class FixtureCommand(HardwareCommand):
            provider = 'fixture-controller'

        recorded = self.root / 'controller-input'
        helper = self.root / 'controller.py'
        helper.write_text("import sys\nwith open(sys.argv[1], 'a') as log:\n"
                          "    print(sys.argv[2], sys.argv[3], file=log)\n")

        def configure(values):
            return {'reset': FixtureCommand((sys.executable, str(helper), str(recorded),
                                             '{serial}', str(values['slot'])))}

        serial = self.device.serial
        control = {'provider': 'fixture-controller', 'slot': 3}
        with mock.patch.dict(CONTROL_PROVIDERS, {'fixture-controller': configure}):
            self.manager.hardware = HardwareBook({'boards': {serial: {'control': control}}})
            self.assertEqual(self.manager.hardware.available(serial, 'web')['providers'],
                             {'reset': 'fixture-controller'})
            self.assertEqual(self.manager.hardware.available(serial, 'fixture-agent')['actions'], [])
            denied = self.start('fixture-agent')
            self.assertEqual(denied.status, 403, denied.payload)
            self.assertFalse(recorded.exists())
            task = self.finish(self.start(serial=serial, request_id='fixture-controller-reset'))

        repeated = self.start(serial=serial, request_id='fixture-controller-reset')
        self.assertEqual(repeated.payload['task']['id'], task['id'])
        saved = self.actions.query(actor='web', request_id='fixture-controller-reset',
                                   serial=serial, connection_id=self.device.connection_id)
        self.assertEqual(saved.status, 200, saved.payload)
        self.assertEqual(saved.payload['task']['result']['control'], {
            'provider': 'fixture-controller', 'observation': 'not-checked', 'acknowledged': True})
        self.assertEqual(saved.payload['task']['outcome'], 'acknowledged')
        self.assertEqual(recorded.read_text().splitlines(), [f'{serial} 3'])
        self.assertEqual(self.actions.query(task['id'], serial='other-board').status, 404)

    def test_registered_relay_uses_existing_task_authorization_and_audit(self):
        from contextlib import contextmanager
        from decklab_core.serial_relay import coil_frame
        cfg = {'provider': 'serial-relay', 'port': 'COM254', 'unit': 1, 'slot': 2, 'actions': {'reset': True}}
        self.manager.hardware = HardwareBook({'boards': {self.device.serial: {'control': cfg}}})
        expected = coil_frame(1, 2, True)
        frames = []
        @contextmanager
        def simulated_port(*args):
            def write(data):
                frames.append(data)
                return len(data)
            yield write, lambda count: expected

        # This fixture supplies the Python serial transport. A cached native
        # worker would bypass it and try to open the fictitious port.
        with (mock.patch('decklab_core.serial_relay_native.bundled_gateway', return_value=None),
              mock.patch('decklab_core.serial_relay._port_io', simulated_port)):
            self.assertIn(self.start('fixture-agent').status, (403, 423))
            self.assertEqual(frames, [])
            task = self.finish(self.start())
        self.assertEqual(task['state'], 'completed', task)
        self.assertEqual(task['outcome'], 'acknowledged')
        self.assertEqual(task['result']['control']['provider'], 'serial-relay')
        self.assertEqual(task['result']['control']['slot'], 2)
        self.assertEqual(frames, [expected])
        self.assertEqual([row['action'] for row in self.store.events(self.device.serial)][:2],
                         ['hardware-complete', 'hardware-start'])

    def test_stale_web_wiring_confirmation_cannot_start_a_task(self):
        self.configure('pass')
        result = self.start(wiring_revision='previous-slot')
        self.assertEqual(result.status, 409)
        self.assertIn('接线已更新', result.payload['error'])
        self.assertFalse(self.manager.tasks._active)

    def test_enter_download_can_resolve_only_the_new_usb_connection_of_the_leased_board(self):
        from decklab_core.board_ownership import ownership_for
        from test_flash_discovery_integration import FakeDiscoveryExecutor, usb_candidate

        serial = self.device.serial
        actor = 'fixture-agent'
        command = {'argv': [sys.executable, '-c', 'pass'], 'allow_agent': True}
        self.manager.hardware = HardwareBook({'boards': {serial: {'enter-download': command, 'reset': command}}})
        executor = self.manager.flash_executor = FakeDiscoveryExecutor()
        self.manager.flash_discovery_argv = (sys.executable,)
        executor.candidates = [usb_candidate(port=(1, 5), serial='BOARD-OTHER', strong=True)]
        payload = {'kind': 'hardware-enter-download', 'connection_id': self.device.connection_id,
                   'request_id': 'fixture-enter-download', 'resolve_flash_target': True}
        self.assertEqual(self.actions.start(payload, self.device, actor).status, 423)
        ownership = ownership_for(self.manager)
        claim = ownership.claim(serial, actor, ttl=90)

        def control(argv, timeout, check, cleanup_failed, outcome=None):
            check()
            outcome('issued')
            executor.candidates.append(usb_candidate(serial=usb_serial, strong=True))
            outcome('acknowledged')
            return {'exit_code': 0, 'duration_ms': 1}

        binding = {'serial': serial, 'connection_id': self.device.connection_id, 'usb_port': '1-4', 'usb_generation': 1}
        with ownership.scope(actor, proof=claim['execution_lease']), \
                mock.patch('decklab_core.hardware.usb_device', return_value={'generation': 1}), \
                mock.patch('decklab_core.board_cases.adb_binding', return_value=binding), \
                mock.patch('decklab_core.hardware.run_command', side_effect=control) as sent:
            usb_serial = 'WRONG-BOARD-42'
            failed = self.finish(self.actions.start(payload, self.device, actor))
            self.assertEqual(failed['state'], 'failed', failed)
            self.assertEqual(failed['outcome'], 'unknown')
            self.assertEqual(failed['result']['control_result'], 'acknowledged')
            self.assertIn('未返回与原板一致', failed['error'])
            self.assertNotIn('flash_target', failed['result'])
            self.assertIsNone(self.store.get(usb_serial))
            executor.candidates.pop()

            usb_serial = serial
            payload['request_id'] = 'fixture-enter-new-download'
            complete = self.finish(self.actions.start(payload, self.device, actor))
            self.assertEqual(complete['state'], 'completed', complete)
            self.assertEqual(complete['outcome'], 'observed')
            proof = complete['result']['serial_evidence']
            self.assertEqual((proof['source'], proof['verified']), ('fastboot-serialno', True))
            verified = complete['result']['flash_target']
            self.assertNotIn('serial_evidence', verified)
            self.assertEqual(proof['target_generation'], verified['target_generation'])
            self.assertEqual(verified['serial'], serial)
            self.assertEqual(self.manager.flash_discovery.current_for_board(serial), verified)
            self.assertEqual(self.finish(self.actions.start(payload, self.device, actor))['id'], complete['id'])
            self.assertEqual(sent.call_count, 2)
        self.assertEqual([call['device']['port_path'] for call in executor.discoveries if call['probe']], [[1, 4], [1, 4]])
        self.assertFalse(executor.executions)

    def test_enter_download_with_windows_binding_uses_fresh_usb_and_matching_console(self):
        from types import SimpleNamespace
        from decklab_core.board_ownership import ownership_for
        from test_flash_discovery_integration import FakeDiscoveryExecutor, usb_candidate

        serial, actor = self.device.serial, 'fixture-agent'
        command = {'argv': [sys.executable, '-c', 'pass'], 'allow_agent': True}
        self.manager.hardware = HardwareBook({'boards': {serial: {'enter-download': command}}})
        executor = self.manager.flash_executor = FakeDiscoveryExecutor()
        self.manager.flash_discovery_argv = (sys.executable,)
        executor.candidates = [usb_candidate(port=(1, 5), serial='BOARD-PRESENT-42', strong=True)]
        links = self.manager.console_links = mock.Mock()
        links.start.return_value = 'fixture-echo'
        ownership = ownership_for(self.manager)
        lease = ownership.claim(serial, actor, ttl=90)['execution_lease']
        binding = {'serial': serial, 'connection_id': self.device.connection_id, 'usb_port': 'win-' + 'cafe' * 8}

        def control(argv, timeout, check, cleanup_failed, outcome=None):
            check()
            outcome('issued')
            candidate = usb_candidate(port=(3, 1), serial=serial, strong=True)
            candidate['link_sent'] = True
            executor.candidates.append(candidate)
            outcome('acknowledged')
            return {'exit_code': 0, 'duration_ms': 1}

        clock = SimpleNamespace(monotonic=mock.Mock(side_effect=[0, 0]), time=time.time)
        with ownership.scope(actor, proof=lease), \
                mock.patch('decklab_core.board_cases.adb_binding', return_value=binding), \
                mock.patch('decklab_core.hardware.run_command', side_effect=control) as sent, \
                mock.patch('decklab_core.flash_discovery.time', clock):
            payload = {'kind': 'hardware-enter-download', 'connection_id': self.device.connection_id,
                       'request_id': 'fixture-win-download', 'resolve_flash_target': True}
            links.finish.return_value = [SimpleNamespace(serial=serial, connection_id='other', by_path='uart')]
            failed = self.finish(self.actions.start(payload, self.device, actor))
            self.assertEqual(failed['state'], 'failed', failed)
            self.assertIn('串口连接已变化', failed['error'])
            self.assertNotIn('flash_target', failed['result'])
            self.assertIsNone(self.manager.flash_discovery.current_for_board(serial))
            self.assertFalse(executor.executions)
            executor.candidates.pop()

            links.finish.return_value[0].connection_id = self.device.connection_id
            payload['request_id'] = 'fixture-win-download-new'
            result = self.finish(self.actions.start(payload, self.device, actor))
            self.assertEqual(result['state'], 'completed', result)
            self.assertEqual(result['outcome'], 'observed')
            self.assertEqual(result['result']['flash_target']['serial'], serial)
            self.assertEqual(sent.call_count, 2)
        self.assertEqual([entry['device']['port_path'] for entry in executor.discoveries if entry['probe']],
                         [[3, 1], [3, 1]])
        self.assertFalse(executor.executions)

    def test_exclusive_command_uses_handoff_inside_task_lease(self):
        from contextlib import contextmanager
        self.configure('pass')
        self.manager.hardware = HardwareBook({'boards': {self.device.serial: {'reset': {
            'argv': [sys.executable, '-c', 'pass'], 'exclusive_serial': True}}}})
        phases = []
        @contextmanager
        def handoff(device, check):
            check()
            self.assertIs(device, self.device)
            self.assertIsNotNone(device.transactions._active)
            phases.append('released')
            yield {'resume': True}
            phases.append('resumed')
        def run(argv, timeout, check, cleanup_failed, outcome=None):
            check()
            self.assertEqual(phases, ['released'])
            self.assertTrue(callable(cleanup_failed))
            phases.append('cleaned')
            if outcome is not None:
                outcome('issued')
                outcome('acknowledged')
            return {'exit_code': 0, 'duration_ms': 1}
        with mock.patch.object(self.manager, 'exclusive_serial', side_effect=handoff), \
                mock.patch('decklab_core.hardware.run_command', side_effect=run):
            task = self.finish(self.start())
        self.assertEqual(phases, ['released', 'cleaned', 'resumed'])
        self.assertEqual(task['state'], 'completed')

    def test_configured_helper_audits_without_persisting_command_or_output(self):
        output = self.root / 'args.json'
        self.configure('import json,sys\nfrom pathlib import Path\nPath(%r).write_text(json.dumps(sys.argv[1:]))\n'
                       'print("a secret helper output")\n' % str(output), allow_agent=True)
        self.device.dev = 'literal; do not execute'
        task = self.finish(self.start('agent'))
        self.assertEqual(task['state'], 'completed', task)
        self.assertEqual(task['outcome'], 'acknowledged')
        self.assertEqual(task['result']['control'], {'provider': 'command', 'observation': 'not-checked', 'acknowledged': True})
        self.assertEqual([step['phase'] for step in task['progress']['stages']],
                         ['checking-board-control-target', 'preparing-board-controller', 'sending-board-control',
                          'board-controller-acknowledged', 'board-control-finished'])
        self.assertEqual(json.loads(output.read_text()), [self.device.serial, self.device.dev, self.device.by_path])
        self.assertEqual(task['result']['action'], 'reset')
        self.assertNotIn('secret', json.dumps(task))
        self.assertNotIn('helper.py', json.dumps(task))
        self.assertEqual([row['action'] for row in self.store.events(self.device.serial)][:2],
                         ['hardware-complete', 'hardware-start'])
        self.assertFalse(self.device.stop.is_set())
        self.assertIsNone(self.device.transactions.snapshot())

    def test_hardware_discovery_is_actor_scoped_and_never_executes(self):
        from decklab_core import web
        self.configure('raise AssertionError("must not execute")')
        for actor, expected in [('web', ['reset']), ('agent', [])]:
            handler = web.Handler.__new__(web.Handler)
            handler.path = '/api/hardware?key=demo-k1&serial=DEMO-001'
            handler.headers = {'X-DeckLab-Actor': actor}
            handler.wfile = io.BytesIO()
            handler.send_response = mock.Mock(); handler.send_header = mock.Mock(); handler.end_headers = mock.Mock()
            with mock.patch.object(web, 'MGR', self.manager):
                handler.do_GET()
            self.assertEqual(json.loads(handler.wfile.getvalue())['actions'], expected)
            self.assertEqual(handler.send_response.call_args.args, (200,))
        self.assertEqual(self.manager.tasks.store.list(), [])

    def test_unconfigured_agent_or_client_command_is_rejected_without_execution(self):
        self.assertEqual(self.start().status, 404)
        self.configure('raise AssertionError("must not execute")')
        self.assertEqual(self.start('agent').status, 403)
        self.assertEqual(self.start(argv=[sys.executable]).status, 400)
        self.assertEqual(self.manager.tasks.store.list(), [])

    def test_nonzero_and_timeout_fail_release_the_lease_and_keep_capture(self):
        for code, timeout in [('raise SystemExit(7)', 60), ('import time; time.sleep(60)', 1)]:
            self.configure(code, timeout=timeout)
            task = self.finish(self.start())
            self.assertEqual(task['state'], 'failed', task)
            self.assertEqual(task['outcome'], 'unknown')
            self.assertIn('partial', task['error'])
            self.assertIsNone(self.device.transactions.snapshot())
            self.assertFalse(self.device.stop.is_set())

    def test_request_id_replay_returns_original_hardware_task_without_second_process(self):
        counter = self.root / 'counter'
        self.configure('from pathlib import Path\np=Path(%r)\np.write_text(p.read_text()+"x" if p.exists() else "x")\n' % str(counter))
        first = self.finish(self.start(request_id='hardware-replay-001'))
        repeated = self.start(request_id='hardware-replay-001')
        self.assertEqual(repeated.status, 202, repeated.payload)
        self.assertEqual(repeated.payload['task']['id'], first['id'])
        self.assertEqual(first['outcome'], 'acknowledged')
        self.assertEqual(counter.read_text(), 'x')
        self.assertEqual(len(self.manager.tasks.store.list()), 1)
        changed = self.start(request_id='hardware-replay-001', serial='changed')
        self.assertEqual(changed.status, 409)
        self.assertEqual(counter.read_text(), 'x')

    def test_unconfirmed_process_cleanup_retains_recovery_after_worker_exits(self):
        self.configure('pass')
        process = mock.Mock(returncode=0)
        process.poll.return_value = 0
        process.close.side_effect = OSError('process stop not confirmed')
        with mock.patch('decklab_core.hardware.helper_process', return_value=process):
            task = self.finish(self.start('web', request_id='failed-cleanup-001'))
        self.assertEqual(task['state'], 'failed')
        self.assertEqual(task['outcome'], 'unknown')
        self.assertFalse(task['result']['cleanup_confirmed'])
        self.assertFalse(self.manager.tasks.actor_stopped('web'))
        hold = self.store.db.execute('SELECT * FROM flash_resource_holds WHERE resource=?',
                                     ('board:' + self.device.serial,)).fetchone()
        self.assertEqual((hold['task_id'], hold['state']), (task['id'], 'recovery'))
        self.assertEqual(self.start().status, 423)

    def test_cancelled_helper_cleans_up_without_disabling_another_board(self):
        self.configure('import time\nfrom pathlib import Path\nPath(%r).touch()\ntime.sleep(60)' % str(self.root / 'ready'))
        response = self.start(); self.ready()
        self.manager.tasks.cancel(response.payload['task']['id'], 'web')
        task = self.finish(response)
        self.assertEqual(task['state'], 'cancelled', task)
        self.assertIsNone(self.device.transactions.snapshot())
        self.assertFalse(self.manager.resolve('demo-k3').stop.is_set())

    def test_connection_change_stops_running_helper(self):
        self.configure('import time\nfrom pathlib import Path\nPath(%r).touch()\ntime.sleep(60)' % str(self.root / 'ready'))
        response = self.start(); self.ready()
        self.device.connection_id = 'replacement'
        task = self.finish(response)
        self.assertEqual(task['state'], 'failed', task)
        self.assertRegex(task['error'], 'changed|变化')

    def test_identified_offline_board_can_run_fixed_power_command(self):
        offline = self.manager.resolve('demo-offline')
        offline.stop.set()
        self.manager.hardware = HardwareBook({'boards': {offline.serial: {'power-on': {
            'argv': [sys.executable, '-c', 'pass']}}}})
        response = self.actions.start({'kind': 'hardware-power-on',
            'connection_id': offline.connection_id}, offline, 'web')
        task = self.finish(response)
        self.assertEqual(task['state'], 'completed', task)

    def test_bmc_provider_uses_existing_durable_task_and_offline_board_lease(self):
        from test_board_control import bmc_fixture
        offline = self.manager.resolve('demo-offline')
        offline.stop.set()
        credentials = self.root / 'bmc.json'
        credentials.write_text(json.dumps({'username': 'tester', 'password': 'private-password'}))
        credentials.chmod(0o600)
        with bmc_fixture() as (origin, state):
            self.manager.hardware = HardwareBook({'boards': {offline.serial: {'control': {
                'provider': 'bmc', 'url': origin, 'board': 'test-board-b', 'module_index': 47,
                'usb_port': '1-8.3', 'credentials_file': str(credentials), 'actions': ['reset']}}}})
            with mock.patch.object(self.manager, 'exclusive_serial', side_effect=AssertionError('no reader handoff')):
                task = self.finish(self.actions.start({'kind': 'hardware-reset',
                    'connection_id': offline.connection_id}, offline, 'web'))
            self.assertEqual(task['state'], 'completed', task)
            self.assertEqual(task['result']['control_result'], 'acknowledged')
            self.assertEqual(len(state['requests']), 3)
            self.assertNotIn('private', json.dumps(task))
            self.assertIsNone(offline.transactions.snapshot())

    def test_unknown_target_and_missing_attachment_are_rejected(self):
        self.configure('pass')
        self.device.dev = ''
        self.assertEqual(self.start().status, 409)
        self.device.record = None
        self.assertEqual(self.start().status, 409)

    def test_console_operation_cancel_stops_hardware_task(self):
        self.configure('import time\nfrom pathlib import Path\nPath(%r).touch()\ntime.sleep(60)' % str(self.root / 'ready'))
        response = self.start(); self.ready()
        lease = self.device.transactions.snapshot()
        self.device.transactions.cancel(lease['id'], 'web')
        self.assertEqual(self.finish(response)['state'], 'cancelled')

    def test_other_actor_input_ownership_blocks_configured_helper(self):
        self.configure('raise AssertionError("must not execute")', allow_agent=True)
        self.device.transactions.claim('other-agent')
        response = self.start('agent')
        self.assertEqual(response.status, 423)
        self.assertEqual(self.manager.tasks.store.list(), [])

    def test_active_file_transfer_is_preserved_and_prevents_helper_execution(self):
        marker = self.root / 'must-not-exist'
        self.configure('from pathlib import Path\nPath(%r).touch()' % str(marker))
        transfer = self.device.file_transfer.start('upload', '/tmp/reserved', self.device.connection_id, size=0)
        try:
            task = self.finish(self.start())
            self.assertEqual(task['state'], 'failed')
            self.assertTrue(self.device.file_transfer.active)
            self.assertFalse(marker.exists())
        finally:
            self.device.file_transfer.abort(transfer['id'], self.device.connection_id)

    @unittest.skipUnless(sys.platform == 'linux', 'process-state assertion uses Linux /proc')
    def test_timeout_terminates_descendants_in_the_owned_process_group(self):
        pid_file = self.root / 'child.pid'
        code = ('import subprocess,sys,time\nfrom pathlib import Path\n'
                'child=subprocess.Popen([sys.executable,"-c","import time; time.sleep(60)"])\n'
                'Path(%r).write_text(str(child.pid))\ntime.sleep(60)' % str(pid_file))
        self.configure(code, timeout=1)
        task = self.finish(self.start())
        self.assertEqual(task['state'], 'failed', task)
        state = Path('/proc') / pid_file.read_text() / 'stat'
        deadline = time.monotonic() + 1
        while state.exists() and state.read_text().split()[2] != 'Z' and time.monotonic() < deadline:
            time.sleep(0.01)
        self.assertTrue(not state.exists() or state.read_text().split()[2] == 'Z')

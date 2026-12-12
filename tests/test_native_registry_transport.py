"""Exercise the Python registry pipe against a controlled child process."""
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
from pathlib import Path
import subprocess
import sys
import tempfile
from textwrap import dedent
import threading
from time import monotonic, sleep, time
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from decklab_core.collector_runtime import monitor_registry
from decklab_core.native_registry_owner import NativeRegistryOwner
from decklab_core.tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskError


PEER = '''
import json
import sys


def read():
    return json.loads(sys.stdin.buffer.readline())


def write(message):
    print(json.dumps(message), flush=True)


def reply(request, **fields):
    write(dict(version=1, status=200, sequence=request['sequence'], **fields))


request = read()
assert request['operation'] == 'prepare'
metadata = {name: request[name] for name in ('version', 'epoch', 'application_id', 'schema', 'runtime')}
metadata.update(guarded=True, sqlite='fixture', sqlite_source_id='fixture')
write(dict(metadata, status='prepared'))
assert read() == dict(version=metadata['version'], operation='activate', epoch=metadata['epoch'])
if sys.argv[1] != 'legacy':
    metadata['terminal_audit_parallel'] = True
if sys.argv[1] == 'parallel-prepare':
    metadata['terminal_audit_prepare_parallel'] = True
write(dict(metadata, status='ready', recovered=0))
'''


class NativeRegistryTransportTests(unittest.TestCase):
    @contextmanager
    def owner(self, program, *, parallel=True, parallel_prepare=False, schema=17, clean_exit=True):
        with tempfile.TemporaryDirectory(prefix='decklab-registry-pipe-') as directory:
            root = Path(directory)
            (root / 'registry.sqlite3').touch()
            station = SimpleNamespace(path=root / 'collector.lock', file=None, native_attachment=True)
            owner = NativeRegistryOwner(sys.executable, station, schema, runtime='production')
            capability = 'parallel' if parallel else 'legacy'
            if parallel_prepare:
                capability = 'parallel-prepare'
            with subprocess.Popen([sys.executable, '-B', '-u', '-c', PEER + dedent(program), capability],
                                  stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as peer:
                guard = Mock()
                guard.start_worker.return_value = (peer, {})
                try:
                    with patch.object(owner, '_guard_adapter', return_value=guard), \
                            patch.object(owner, '_station_held', return_value=True), owner:
                        owner.claim_task_runtime()
                        yield owner
                    if clean_exit:
                        self.assertEqual(peer.returncode, 0)
                finally:
                    if peer.poll() is None:
                        peer.kill()

    @staticmethod
    def record(owner, serial, sid='serial', ticket='fixture-ticket'):
        return owner.terminal_audit('record', serial=serial, sid=sid, actor='test',
                                    commands=['id'], audit_key=ticket)

    @staticmethod
    def authorize(owner, serial):
        return owner.board_lease('serial-write-access', serial=serial)

    def test_serial_authorizations_pipeline_without_crossing_an_ordinary_callback(self):
        program = '''
            first, second = read(), read()
            allowed, denied = sorted((first, second), key=lambda request: request['serial'])
            assert first['sequence'] == 1 and second['sequence'] == 2
            assert {request['action'] for request in (first, second)} == {'serial-write-access'}
            assert allowed['serial'] == 'BOARD-A' and denied['serial'] == 'BOARD-B'
            write(dict(version=1, status=423, sequence=denied['sequence'],
                       detail='board execution is owned by another client'))
            audit = read()
            assert audit['sequence'] == 3 and audit['operation'] == 'terminal-audit-record'
            reply(audit, terminal_audit={'audit_key': 'during-authorization'})
            reply(allowed, input_owner=None)
            ordinary = read()
            assert ordinary['sequence'] == 4 and ordinary['action'] == 'prepare'
            reply(ordinary, terminal_audit={'audit_key': 'ordinary'})
            audit = read()
            assert audit['sequence'] == 5 and audit['operation'] == 'terminal-audit-record'
            reply(audit, terminal_audit={'audit_key': 'during-callback'})
            last = read()
            assert last['sequence'] == 6 and last['action'] == 'serial-write-access'
            reply(last, input_owner=None)
            assert sys.stdin.buffer.read() == b''
        '''
        draining = threading.Event()
        consuming = threading.Event()
        release_callback = threading.Event()

        def consume(reply):
            consuming.set()
            if not release_callback.wait(5):
                raise TimeoutError('Ordinary callback was not released')
            return reply['terminal_audit']

        with self.owner(program) as owner, ThreadPoolExecutor(max_workers=4) as threads:
            wait_for = owner._serial_authorizations.wait_for

            def observed_wait(predicate, timeout):
                if not predicate():
                    draining.set()
                return wait_for(predicate, timeout)

            first = threads.submit(self.authorize, owner, 'BOARD-A')
            denied = threads.submit(self.authorize, owner, 'BOARD-B')
            with self.assertRaisesRegex(TaskError, 'owned by another client'):
                denied.result(timeout=5)
            self.assertFalse(first.done())
            with patch.object(owner._serial_authorizations, 'wait_for', side_effect=observed_wait):
                ordinary = threads.submit(owner._call, 'terminal-audit', {'action': 'prepare'}, consume=consume)
                self.assertTrue(draining.wait(5))
                self.assertEqual(self.record(owner, 'BOARD-C'), {'audit_key': 'during-authorization'})
                self.assertEqual(first.result(timeout=5), {'input_owner': None})
                try:
                    self.assertTrue(consuming.wait(5))
                    last = threads.submit(self.authorize, owner, 'BOARD-D')
                    self.assertEqual(self.record(owner, 'BOARD-C'), {'audit_key': 'during-callback'})
                    self.assertFalse(last.done())
                finally:
                    release_callback.set()
                self.assertEqual(ordinary.result(timeout=5), {'audit_key': 'ordinary'})
                self.assertEqual(last.result(timeout=5), {'input_owner': None})

    def test_malformed_serial_authorization_fails_other_pending_writes_closed(self):
        program = '''
            first, second = read(), read()
            reply(first, execution_lease='invalid')
            reply(second, input_owner=None)
            sys.stdin.buffer.read()
        '''
        with self.owner(program, clean_exit=False) as owner, ThreadPoolExecutor(max_workers=2) as threads:
            first = threads.submit(self.authorize, owner, 'BOARD-A')
            second = threads.submit(self.authorize, owner, 'BOARD-B')
            for future in (first, second):
                with self.assertRaises(RegistryUnavailable):
                    future.result(timeout=5)
            self.assertEqual(owner.loss_reason(), 'invalid-serial-authorization-reply')
            self.assertFalse(owner.available())

    def test_serial_authorization_window_rejects_local_saturation_without_dispatch(self):
        program = '''
            first = read()
            assert first['sequence'] == 1 and first['serial'] == 'BOARD-A'
            audit = read()
            assert audit['sequence'] == 2 and audit['operation'] == 'terminal-audit-record'
            reply(first, input_owner=None)
            reply(audit, terminal_audit={'audit_key': 'drained'})
            last = read()
            assert last['sequence'] == 3 and last['serial'] == 'BOARD-C'
            reply(last, input_owner=None)
            assert sys.stdin.buffer.read() == b''
        '''
        admission = threading.Event()
        with self.owner(program) as owner, ThreadPoolExecutor(max_workers=1) as threads:
            dispatch = owner._dispatch

            def observed_dispatch(request, deadline):
                if request.get('serial') == 'BOARD-A':
                    admission.set()
                return dispatch(request, deadline)

            with (patch.object(owner, '_dispatch', side_effect=observed_dispatch),
                  patch('decklab_core.native_registry_owner.MAX_PARALLEL_SERIAL_AUTHORIZATIONS', 1),
                  patch('decklab_core.native_registry_owner.ADMISSION_TIMEOUT', .1)):
                first = threads.submit(self.authorize, owner, 'BOARD-A')
                self.assertTrue(admission.wait(5))
                with self.assertRaises(RegistryUnavailable):
                    self.authorize(owner, 'BOARD-B')
                self.assertEqual(owner._sequence, 1)
                self.assertTrue(owner.available())
                self.assertEqual(self.record(owner, 'BOARD-D'), {'audit_key': 'drained'})
                self.assertEqual(first.result(timeout=5), {'input_owner': None})
                self.assertEqual(self.authorize(owner, 'BOARD-C'), {'input_owner': None})

    def test_audits_and_ordinary_request_receive_their_replies_out_of_order(self):
        program = '''
            audit = []
            for sequence in range(1, 4):
                request = read()
                assert request['sequence'] == sequence
                if request['operation'] == 'terminal-audit-record':
                    assert request['sid'] == 'serial' and request['audit_key'] == 'fixture-ticket'
                    audit.append(request)
                else:
                    assert request['operation'] == 'terminal-audit' and request['action'] == 'prepare'
                    ordinary = request
            early, late = audit
            reply(late, terminal_audit={'audit_key': late['serial']})
            reply(ordinary, terminal_audit={'audit_key': late['serial']})
            release = read()
            assert release['sequence'] == 4 and release['action'] == 'commands'
            reply(early, terminal_audit={'audit_key': early['serial']})
            reply(release, terminal_audit={'audit_key': '', 'commands': []})
            assert sys.stdin.buffer.read() == b''
        '''
        with ThreadPoolExecutor(max_workers=2) as threads, self.owner(program) as owner:
            pending = {serial: threads.submit(self.record, owner, serial) for serial in ('BOARD-A', 'BOARD-B')}
            late = owner.terminal_audit('prepare', serial='BOARD-C')['audit_key']
            early = next(serial for serial in pending if serial != late)
            self.assertEqual(pending[late].result(timeout=5), {'audit_key': late})
            self.assertFalse(pending[early].done())
            self.assertEqual(owner.terminal_audit('commands', serial='BOARD-C', limit=1),
                             {'audit_key': '', 'commands': []})
            self.assertEqual(pending[early].result(timeout=5), {'audit_key': early})

    def test_incompatible_records_keep_legacy_operation(self):
        program = '''
            request = read()
            assert request['sequence'] == 1 and request['action'] == 'record'
            assert request['operation'] == 'terminal-audit'
            reply(request, terminal_audit={'audit_key': ''})
            assert sys.stdin.buffer.read() == b''
        '''
        cases = ((17, False, 'serial', 'fixture-ticket'), (16, True, 'serial', 'fixture-ticket'),
                 (17, True, 'adb', 'fixture-ticket'), (17, True, 'ssh', 'fixture-ticket'),
                 (17, True, 'serial', ''))
        for schema, parallel, sid, ticket in cases:
            with self.subTest(schema=schema, parallel=parallel, sid=sid, ticket=bool(ticket)), \
                    self.owner(program, parallel=parallel, schema=schema) as owner:
                self.assertEqual(self.record(owner, 'BOARD-A', sid, ticket), {'audit_key': ''})

    def test_audit_preparations_pipeline_and_report_denial_before_input(self):
        program = '''
            early, late = sorted((read(), read()), key=lambda request: request['serial'])
            assert early['operation'] == late['operation'] == 'terminal-audit-prepare'
            assert early['serial'] == 'BOARD-A' and late['serial'] == 'BOARD-B'
            write(dict(version=1, status=503, sequence=late['sequence'], detail='audit unavailable'))
            query = read()
            assert query['operation'] == 'terminal-audit' and query['action'] == 'commands'
            reply(query, terminal_audit={'audit_key': '', 'commands': []})
            reply(early, terminal_audit={'audit_key': 'BOARD-A-ticket'})
            assert sys.stdin.buffer.read() == b''
        '''
        with self.owner(program, parallel_prepare=True) as owner, ThreadPoolExecutor(max_workers=1) as pool:
            pending = pool.submit(owner.terminal_audit, 'prepare', serial='BOARD-A')
            with self.assertRaises(RegistryUnavailable):
                owner.terminal_audit('prepare', serial='BOARD-B')
            self.assertFalse(pending.done())
            self.assertEqual(owner.terminal_audit('commands', serial='BOARD-B'),
                             {'audit_key': '', 'commands': []})
            self.assertEqual(pending.result(timeout=5), {'audit_key': 'BOARD-A-ticket'})

    def test_bad_or_lost_reply_fails_all_pending_audits_without_replay(self):
        program = '''
            for sequence in (1, 2):
                request = read()
                assert request['sequence'] == sequence and request['operation'] == 'terminal-audit-record'
        '''
        replies = (('print("private-invalid-reply-body", flush=True)\n', 'invalid-reply-json'),
                   ('', 'reply-pipe-closed'))
        for bad_reply, expected in replies:
            with self.subTest(malformed=bool(bad_reply)), ThreadPoolExecutor(max_workers=2) as threads, \
                    self.owner(dedent(program) + bad_reply, clean_exit=False) as owner:
                pending = [threads.submit(self.record, owner, serial) for serial in ('BOARD-A', 'BOARD-B')]
                for future in pending:
                    with self.assertRaises(RegistryOutcomeUnknown) as failure:
                        future.result(timeout=5)
                    self.assertEqual(failure.exception.operation, 'terminal-audit')
                self.assertFalse(owner.available())
                self.assertEqual(owner.loss_reason().partition(' (worker exit')[0], expected)
                with self.assertRaises(RegistryOutcomeUnknown):
                    self.record(owner, 'BOARD-A')
                self.assertEqual(owner._sequence, 2)

    def test_registry_timeout_reports_operation_without_echoing_input(self):
        program = '''
            request = read()
            assert request['sequence'] == 1 and request['operation'].startswith('terminal-audit')
            sys.stdin.buffer.read()
        '''
        for parallel, operation in ((True, 'terminal-audit-record'), (False, 'terminal-audit')):
            with self.subTest(parallel=parallel), self.owner(program, parallel=parallel, clean_exit=False) as owner, \
                    patch('decklab_core.native_registry_owner.TIMEOUT', .2):
                with self.assertRaises(RegistryOutcomeUnknown):
                    self.record(owner, 'BOARD-A')
                self.assertEqual(owner.loss_reason(), f'reply-timeout ({operation})')
                self.assertFalse(owner.available())

    def test_slow_reads_and_periodic_updates_discard_late_replies_without_replay(self):
        program = '''
            import time
            request = read()
            time.sleep(.16)
            reply(request, directory={'wrong': True})
            next_request = read()
            assert next_request['sequence'] == 2
            reply(request, directory={'duplicate': True})
            reply(next_request, directory={'paths': []})
            sys.stdin.buffer.read()
        '''
        for operation, action in [('board-lease', 'status'), ('board-identity', 'touch'),
                                  ('board-usage', 'record'), ('board-usage', 'prune'),
                                  ('terminal-journal', 'login-metadata'), ('flash-observation', 'presence'),
                                  ('flash-observation', 'download-ports')]:
            with self.subTest(operation=operation, action=action), self.owner(program) as owner, \
                    patch('decklab_core.native_registry_owner.TIMEOUT', .05):
                stopped = threading.Event()
                with monitor_registry(owner, stopped.set):
                    with self.assertRaises(RegistryUnavailable):
                        owner._call(operation, {'action': action})
                    self.assertEqual(owner.health()['last_timeout']['action'], action)
                    self.assertEqual(owner.health()['state'], 'degraded')
                    for _ in range(10):
                        with self.assertRaisesRegex(RegistryUnavailable, '注册库响应慢'):
                            owner.board_directory('lookup', serial='BOARD-A')
                    self.assertEqual(owner._sequence, 1)
                    until = monotonic() + 2
                    while owner.health()['state'] == 'degraded' and monotonic() < until:
                        sleep(.01)
                    self.assertTrue(owner.available())
                    self.assertEqual(owner.board_directory('serial-rescue-blocked'), {'paths': []})
                    self.assertFalse(stopped.is_set())
                    self.assertEqual(owner.health()['timeouts'], 1)

    def test_mutation_timeout_and_future_sequence_still_stop_owner(self):
        for action in ('claim', 'renew', 'release'):
            with self.subTest(action=action), self.owner('read(); sys.stdin.buffer.read()', clean_exit=False) as owner, \
                    patch('decklab_core.native_registry_owner.TIMEOUT', .05):
                with self.assertRaises(RegistryOutcomeUnknown):
                    owner.board_lease(action)
                self.assertFalse(owner.available())
        with self.owner('read(); write(dict(sequence=2))', clean_exit=False) as owner:
            with self.assertRaises(RegistryUnavailable):
                owner.board_directory('snapshot')
            self.assertIn('unexpected-reply-sequence', owner.loss_reason())

    def test_worker_exit_discards_untrusted_stderr(self):
        program = '''
            read()
            print('x' * 100000, file=sys.stderr)
            print('fixture' + chr(7) + 'failure', file=sys.stderr)
            sys.exit(68)
        '''
        with self.owner(program, clean_exit=False) as owner:
            with self.assertRaises(RegistryUnavailable):
                owner.board_directory('snapshot')
            self.assertNotIn('fixture', owner.loss_reason())
            self.assertIn('database-connection-lost', owner.loss_reason())
            self.assertNotIn('fixture', str(owner.health()))

    def test_startup_failure_reports_only_phase_budget_and_safe_reason(self):
        for phase, marker in [('prepare', 'metadata ='), ('activate', 'if sys.argv')]:
            program = PEER.split(marker)[0] + "print('private fixture', file=sys.stderr)\nsys.exit(67)\n"
            with patch(__name__ + '.PEER', program), patch('decklab_core.native_registry_owner._journal') as log, \
                    self.assertRaises(RegistryUnavailable) as failure:
                with self.owner('', clean_exit=False):
                    self.fail('unexpected startup success')
            self.assertRegex(str(failure.exception), phase + '.*30s.*worker exit 67.*worker-deadline')
            self.assertNotIn('private fixture', str(failure.exception))
            log.assert_called_once_with(str(failure.exception))

    def test_blocked_log_does_not_block_wire_health_or_shutdown(self):
        from decklab_core import native_registry_owner as registry
        entered, release = threading.Event(), threading.Event()

        def block(_):
            entered.set()
            release.wait(4)

        program = "import time; request = read(); time.sleep(.2); reply(request); sys.stdin.buffer.read()"
        with patch.object(sys, 'stderr', Mock(write=block)), patch.object(registry, 'TIMEOUT', .05):
            try:
                with self.owner(program) as owner:
                    with self.assertRaises(RegistryUnavailable):
                        owner.board_directory('snapshot')
                    self.assertTrue(entered.wait(1))
                    self.assertEqual(owner.health()['state'], 'degraded')
                    for _ in range(100):
                        registry._journal('fixture')
                    until = monotonic() + 1
                    while owner.health()['state'] != 'ok' and monotonic() < until:
                        sleep(.01)
                    self.assertEqual(owner.health()['state'], 'ok')
                stopped = threading.Event()
                with self.owner(program, clean_exit=False) as owner, \
                        self.assertRaisesRegex(RuntimeError, 'reply-timeout'), monitor_registry(owner, stopped.set):
                    start = monotonic()
                    with self.assertRaises(RegistryOutcomeUnknown):
                        owner.board_lease('claim')
                    self.assertFalse(owner.available())
                    self.assertEqual(owner.health()['timeouts'], 1)
                    self.assertLess(monotonic() - start, .5)
                    self.assertTrue(stopped.wait(1))
            finally:
                release.set()
                registry._messages.join()

    def test_startup_stages_have_independent_thirty_second_budgets(self):
        original = NativeRegistryOwner._dispatch
        budgets = []

        def observe(owner, request, deadline):
            budgets.append((request['operation'], round(deadline - monotonic(), 1)))
            result = original(owner, request, deadline)
            sleep(.1)
            return result

        with patch.object(NativeRegistryOwner, '_dispatch', observe), self.owner('sys.stdin.buffer.read()'):
            self.assertEqual(budgets, [('prepare', 30), ('activate', 30)])

    def test_worker_exit_after_reply_eof_keeps_the_safe_failure_reason(self):
        program = '''
            import os
            import time

            assert read()['operation'] == 'board-directory'
            os.close(sys.stdout.fileno())
            time.sleep(.03)
            sys.exit(68)
        '''
        with self.owner(program, clean_exit=False) as owner:
            with self.assertRaises(RegistryUnavailable):
                owner.board_directory('lookup', serial='BOARD-A')
            self.assertEqual(owner.loss_reason(), 'reply-pipe-closed (worker exit 68, database-connection-lost)')

    def test_worker_deadline_reports_download_action_without_request_data(self):
        program = '''
            request = read()
            assert request['operation'] == 'control-download' and request['action'] == 'candidate'
            sys.exit(67)
        '''
        with self.owner(program, clean_exit=False) as owner:
            with self.assertRaises(RegistryOutcomeUnknown) as failed:
                owner.control_download('candidate', task_id='abcdef123456abcdef123456', actor='web',
                                       proof={'token': 'must-not-appear'})
            self.assertEqual(failed.exception.task_id, 'abcdef123456abcdef123456')
            self.assertEqual(owner.loss_reason(), 'reply-pipe-closed (pending: control-download/candidate) '
                                                  '(worker exit 67, worker-deadline)')

    def test_capture_log_waits_for_read_recovery_and_is_sent_once(self):
        from decklab_core.native_terminal_journal import NativeTerminalJournal

        program = """
            import time
            request = read()
            assert request['action'] == 'status'
            time.sleep(.25)
            reply(request)
            request = read()
            assert request['sequence'] == 2 and request['action'] == 'capture-log'
            assert len(request['capture']) == 1
            reply(request, terminal={'changed': True})
            assert sys.stdin.buffer.read() == b''
        """
        with self.owner(program) as owner, patch('decklab_core.native_registry_owner.TIMEOUT', .07):
            journal = NativeTerminalJournal(owner)
            journal.queue_capture_event('A', {'event': 'serial-capture-started'})
            waiting = threading.Event()
            admit = owner._admit_call

            def observe(*args):
                waiting.set()
                return admit(*args)

            with ThreadPoolExecutor(max_workers=1) as pool:
                # The flush has passed the initial health check but cannot
                # enter until the read has timed out and released admission.
                with owner._lock:
                    with patch.object(owner, '_admit_call', observe):
                        pending = pool.submit(journal.flush_capture_events)
                        self.assertTrue(waiting.wait(1))
                    with self.assertRaises(RegistryUnavailable):
                        owner.board_lease('status', serial='A')
                self.assertFalse(pending.result(timeout=1))
            with patch.object(owner, '_admit_call', side_effect=AssertionError('unexpected admission')):
                self.assertFalse(journal.flush_capture_events())
            self.assertEqual(len(journal._capture_pending), 1)
            self.assertEqual(owner._sequence, 1)
            self.assertTrue(owner.available())
            until = monotonic() + 2
            while owner.health()['state'] == 'degraded' and monotonic() < until:
                sleep(.01)
            self.assertTrue(journal.flush_capture_events())
            self.assertTrue(journal.flush_capture_events())
            self.assertFalse(journal._capture_pending)
            self.assertEqual(owner._sequence, 2)

    def test_dispatched_capture_log_timeout_stops_owner(self):
        with self.owner('read(); sys.stdin.buffer.read()', clean_exit=False) as owner, \
                patch('decklab_core.native_registry_owner.TIMEOUT', .05):
            with self.assertRaises(RegistryOutcomeUnknown):
                owner.terminal_journal('capture-log', mutates=True, capture=[{}])
            self.assertFalse(owner.available())
            self.assertEqual(owner._sequence, 1)

    def test_degraded_background_write_scope(self):
        from decklab_core.native_registry_owner import _abandonable, _background_write
        for operation, action, fields in (
                ('terminal-journal', 'capture-log', {}), ('flash-observation', 'snapshot', {}),
                ('board-identity', 'attach-connection', {}), ('board-identity', 'record-adb-path', {}),
                ('board-identity', 'register-observed-bmc', {}),
                ('board-identity', 'bind', dict(info={'serial_source': 'redfish'}, path='')),
                ('artifact', 'change', dict(change={'state': 'expired'}))):
            self.assertTrue(_background_write(operation, dict(fields, action=action)))
            self.assertFalse(_abandonable(operation, action))
        for operation, action in [('board-identity', 'bind'), ('terminal-journal', 'close'),
                                  ('board-lease', 'claim'), ('artifact', 'change')]:
            self.assertFalse(_background_write(operation, dict(action=action)))

    def test_degraded_discovery_never_dispatches_snapshot(self):
        from decklab_core.flash_discovery import FlashDiscovery
        with self.owner('read(); sys.stdin.buffer.read()') as owner, \
                patch('decklab_core.native_registry_owner.TIMEOUT', .05):
            manager = SimpleNamespace(store=None, tasks=SimpleNamespace(registry_owner=owner))
            executor = Mock()
            discovery = FlashDiscovery(manager, executor, argv=['fixture'])

            def slow(*args, **kwargs):
                with self.assertRaises(RegistryUnavailable):
                    owner.board_directory('snapshot')
                return {'devices': []}

            executor.discover.side_effect = slow
            for _ in range(2):
                with self.assertRaises(RegistryUnavailable) as failure:
                    discovery.refresh()
                self.assertNotIsInstance(failure.exception, RegistryOutcomeUnknown)
                self.assertEqual(owner._sequence, 1)
                self.assertTrue(owner.available())
            executor.discover.assert_called_once()
        with self.owner('read(); sys.stdin.buffer.read()', clean_exit=False) as owner, \
                patch('decklab_core.native_registry_owner.TIMEOUT', .05):
            with self.assertRaises(RegistryOutcomeUnknown):
                owner.flash_observation('snapshot', observed=[])
            self.assertFalse(owner.available())

    def test_download_ports_has_a_bounded_read_only_response(self):
        program = """
            for ports in [[], [[1, 2, 3]], [[1, 2], [2, 3]], [[1, True]], [[1, 0]], [[1, 256]], [[1]], [[1, 2]] * 3]:
                request = read()
                assert request['operation'] == 'flash-observation' and request['action'] == 'download-ports'
                assert request['board_serial'] == 'board' and request['live_scan'] is True
                reply(request, flash_observation={'download_ports': ports})
            sys.stdin.buffer.read()
        """
        with self.owner(program) as owner:
            def routes():
                return owner.flash_observation('download-ports', board_serial='board', live_scan=True)

            for expected in ([], [[1, 2, 3]], [[1, 2], [2, 3]]):
                self.assertEqual(routes(), expected)
            for _ in range(5):
                with self.assertRaises(RegistryUnavailable):
                    routes()
            self.assertTrue(owner.available())

    def test_flash_observation_read_timeout_keeps_the_owner_available(self):
        program = '''
            request = read()
            assert request['operation'] == 'flash-observation' and request['action'] == 'presence'
            write(dict(version=1, sequence=request['sequence'], status=503, detail='USB flash target read timed out'))
            request = read()
            assert request['operation'] == 'flash-observation' and request['action'] == 'presence'
            reply(request, flash_observation={'targets': []})
        '''
        with self.owner(program) as owner:
            with self.assertRaisesRegex(TaskError, 'USB flash target read timed out') as timed_out:
                owner.flash_observation('presence')
            self.assertEqual(timed_out.exception.status, 503)
            self.assertTrue(owner.available())
            with self.assertRaises(RegistryUnavailable):
                owner.flash_observation('presence')
            owner._retry_at = 0
            self.assertEqual(owner.flash_observation('presence'), [])

    def test_flash_cache_reference_timeout_skips_cleanup_and_keeps_owner_available(self):
        from decklab_core.native_image_cache import _snapshot

        program = '''
            request = read()
            assert request['operation'] == 'image-prepare' and request['action'] == 'cache'
            write(dict(version=1, sequence=request['sequence'], status=503, detail='flash cache reference read timed out'))
            request = read()
            assert request['operation'] == 'flash-observation' and request['action'] == 'presence'
            reply(request, flash_observation={'targets': []})
        '''
        with self.owner(program) as owner:
            with self.assertRaisesRegex(TaskError, 'flash cache reference read timed out') as timed_out:
                _snapshot(owner, consume=lambda _: self.fail('cleanup ran without a reference snapshot'))
            self.assertEqual(timed_out.exception.status, 503)
            self.assertTrue(owner.available())
            with self.assertRaises(RegistryUnavailable):
                owner.flash_observation('presence')
            owner._retry_at = 0
            self.assertEqual(owner.flash_observation('presence'), [])

    def test_oversized_flash_preview_is_rejected_before_sending(self):
        program = '''
            request = read()
            assert request['operation'] == 'board-directory' and request['sequence'] == 1
            reply(request, directory={'record': {'detected_at': None}})
            assert sys.stdin.buffer.read() == b''
        '''
        with self.owner(program) as owner:
            with self.assertRaises(TaskError) as rejected:
                owner.flash_preview('accept', manifest='x' * (3 << 20))
            self.assertEqual(rejected.exception.status, 400)
            self.assertEqual(owner.board_directory('lookup', serial='BOARD-A'), {'record': {'detected_at': None}})

    def test_query_timeout_updates_health_and_recovers(self):
        program = """
            request = read()
            write(dict(version=1, sequence=1, status=503, detail='task receipt read timed out'))
            reply(read(), tasks=[])
            sys.stdin.buffer.read()
        """
        with self.owner(program) as owner:
            with self.assertRaises(RegistryUnavailable):
                owner.query(actor='web')
            self.assertEqual(owner.health()['last_timeout']['operation'], 'query')
            self.assertEqual(owner.health()['state'], 'degraded')
            owner._retry_at = 0
            self.assertEqual(owner.query(actor='web')['tasks'], [])
            self.assertEqual(owner.health()['state'], 'ok')

    def test_board_directory_retryable_reply_does_not_stop_owner(self):
        program = '''
            first = read()
            assert first['operation'] == 'board-directory' and first['sequence'] == 1
            write(dict(version=1, sequence=1, status=503, detail='board catalogue read timed out'))
            second = read()
            assert second['operation'] == 'board-directory' and second['sequence'] == 2
            reply(second, directory={'record': {'detected_at': None}})
            assert sys.stdin.buffer.read() == b''
        '''
        with self.owner(program) as owner:
            with self.assertRaises(RegistryUnavailable):
                owner.board_directory('lookup', serial='BOARD-A')
            self.assertTrue(owner.available())
            self.assertEqual(owner.health()['state'], 'degraded')
            self.assertEqual(owner.health()['last_timeout']['action'], 'lookup')
            with self.assertRaises(RegistryUnavailable):
                owner.board_directory('lookup', serial='BOARD-A')
            owner._retry_at = 0
            self.assertEqual(owner.board_directory('lookup', serial='BOARD-A'), {'record': {'detected_at': None}})
            self.assertEqual(owner.health()['state'], 'ok')

    def test_registry_queue_wait_does_not_spend_the_worker_reply_budget(self):
        program = '''
            import time

            for sequence in (1, 2):
                request = read()
                assert request['sequence'] == sequence
                time.sleep(.15)
                reply(request, terminal_audit={'audit_key': str(sequence)})
            assert sys.stdin.buffer.read() == b''
        '''
        calls = (
            ('_lock', lambda owner: owner.terminal_audit('prepare', serial='BOARD-A')),
            ('_audit_slots', lambda owner: self.record(owner, 'BOARD-A')),
        )
        for field, request in calls:
            with self.subTest(admission=field), ThreadPoolExecutor(max_workers=1) as threads, \
                    self.owner(program) as owner:
                gate = threading.Lock()
                waiting = threading.Event()
                clock_offset = 0

                def acquire(*, timeout):
                    waiting.set()
                    return gate.acquire(timeout=timeout)

                gate_proxy = SimpleNamespace(acquire=acquire, release=gate.release)
                clock = SimpleNamespace(time=time, monotonic=lambda: monotonic() + clock_offset)
                with (patch.object(owner, field, gate_proxy),
                      patch('decklab_core.native_registry_owner.ADMISSION_TIMEOUT', 2),
                      patch('decklab_core.native_registry_owner.TIMEOUT', 2),
                      patch('decklab_core.native_registry_owner.time', clock)):
                    with gate:
                        initial = threads.submit(request, owner)
                        self.assertTrue(waiting.wait(1))
                        # Represent a caller getting its turn just before the queue limit.
                        clock_offset = 1.95
                    self.assertEqual(initial.result(timeout=3), {'audit_key': '1'})
                    self.assertTrue(owner.available())
                    self.assertEqual(request(owner), {'audit_key': '2'})
                self.assertEqual(owner._sequence, 2)

    def test_registry_admission_timeout_does_not_dispatch_or_stop_owner(self):
        program = '''
            request = read()
            assert request['sequence'] == 1 and request['action'] == 'commands'
            reply(request, terminal_audit={'audit_key': '', 'commands': []})
            assert sys.stdin.buffer.read() == b''
        '''
        for field, request, failure in (
                ('_lock', lambda owner: owner.terminal_audit('prepare', serial='BOARD-A'), RegistryUnavailable),
                ('_audit_slots', lambda owner: self.record(owner, 'BOARD-A'), RegistryOutcomeUnknown)):
            with self.subTest(admission=field), self.owner(program) as owner:
                gate = threading.Lock()
                with (patch.object(owner, field, gate), gate,
                      patch('decklab_core.native_registry_owner.ADMISSION_TIMEOUT', .05)):
                    with self.assertRaises(failure) as observed:
                        request(owner)
                    self.assertIs(type(observed.exception), failure)
                    self.assertEqual(owner._sequence, 0)
                    self.assertTrue(owner.available())
                self.assertEqual(owner.terminal_audit('commands', serial='BOARD-A', limit=1),
                                 {'audit_key': '', 'commands': []})

    def test_monitor_preserves_reason_before_shutdown(self):
        program = '''
            sys.stdin.buffer.read()
        '''
        stopped = threading.Event()
        with self.owner(program, clean_exit=False) as owner:
            with self.assertRaisesRegex(RuntimeError, r'Registry state: worker-exited \(worker exit -?\d+\)'):
                with monitor_registry(owner, stopped.set):
                    owner._proc.terminate()
                    owner._proc.wait(timeout=5)
                    self.assertTrue(stopped.wait(timeout=5))

    def test_active_owner_distinguishes_missing_lock_from_changed_database(self):
        with self.owner("assert sys.stdin.buffer.read() == b''\n") as owner:
            for method, reason in (('_station_held', 'collector-lock-changed'),
                                   ('_same_registry', 'registry-identity-changed')):
                with self.subTest(method=method), patch.object(owner, method, return_value=False):
                    self.assertFalse(owner.available())
                    self.assertEqual(owner.loss_reason(), reason)

    def test_close_accepts_audit_reply_sent_after_request_pipe_eof(self):
        program = '''
            audit = None
            ordinary = None
            for _ in range(2):
                request = read()
                if request['operation'] == 'terminal-audit-record':
                    audit = request
                else:
                    assert request['operation'] == 'terminal-audit' and request['action'] == 'prepare'
                    ordinary = request
            assert audit and ordinary
            reply(ordinary, terminal_audit={'audit_key': 'fixture-ticket'})
            assert sys.stdin.buffer.read() == b''
            reply(audit, terminal_audit={'audit_key': ''})
        '''
        with ThreadPoolExecutor(max_workers=1) as threads, self.owner(program) as owner:
            audit = threads.submit(self.record, owner, 'BOARD-A')
            owner.terminal_audit('prepare', serial='BOARD-B')
            owner.close()
            self.assertEqual(audit.result(timeout=5), {'audit_key': ''})

    def test_conflict_detail_reaches_the_caller_instead_of_a_generic_sentence(self):
        """A conflict the registry wrote must reach the browser verbatim."""
        program = '''
            first = read()
            assert first['operation'] == 'claim' and first['sequence'] == 1
            write(dict(version=1, sequence=1, status=409,
                       detail='URL flash task, source or USB attachment changed'))
            second = read()
            write(dict(version=1, sequence=second['sequence'], status=409, detail='/var/lib/decklab/private'))
            third = read()
            write(dict(version=1, sequence=third['sequence'], status=409, detail='bad\\nline'))
            assert sys.stdin.buffer.read() == b''
        '''
        with self.owner(program) as owner:
            with self.assertRaises(TaskError) as changed:
                owner.transition('claim', 'a' * 24, '')
            self.assertEqual((changed.exception.status, str(changed.exception)),
                             (409, 'URL flash task, source or USB attachment changed'))
            with self.assertRaises(TaskError) as path:
                owner.transition('claim', 'a' * 24, '')
            self.assertEqual(str(path.exception), 'task request conflict')
            with self.assertRaises(TaskError) as control:
                owner.transition('claim', 'a' * 24, '')
            self.assertEqual(str(control.exception), 'task request conflict')
            self.assertTrue(owner.available())

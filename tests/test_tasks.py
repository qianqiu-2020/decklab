"""Durable tasks use real temporary SQLite and controlled workers, never boards."""
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import hashlib
import json
import os
import sqlite3
import threading
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from decklab_core.collector_lock import CollectorLock
from decklab_core.device import Device
from decklab_core.devices import Manager
from decklab_core.storage import Store
from decklab_core.tasks import TaskCancelled, TaskContext, TaskError, TaskManager, TaskStore

TARGET = {'serial': 'SN-ONE', 'connection_id': 'connection-one'}


class TaskTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.path = str(Path(self.tmp.name) / 'registry.sqlite3')
        self.store = Store(self.path)
        self.addCleanup(self.store.close)
        self.tasks = TaskManager(self.store, max_active=1)
        self.addCleanup(self.tasks.close)

    def wait(self, event):
        self.assertTrue(event.wait(2), 'controlled worker did not respond')

    def test_close_stops_all_workers_when_registry_cannot_record_cancellation(self):
        self.tasks.max_active = 2
        ready = [threading.Event() for _ in range(2)]
        hooks = [threading.Event() for _ in range(2)]
        contexts = [None, None]
        flags_at_hook = []
        release = threading.Event()
        self.addCleanup(release.set)

        def record_cancel(index):
            flags_at_hook.append(tuple(context.cancelled.is_set() for context in contexts))
            hooks[index].set()

        def run(context, index):
            context.issued({'receipt': str(index)})
            contexts[index] = context
            context.on_cancel(lambda: record_cancel(index))
            ready[index].set()
            release.wait(5)
            context.check()

        task_ids = []
        for index in range(2):
            task = self.tasks.start('ssh-command', 'web', '', [TARGET],
                                    lambda context, index=index: run(context, index), tracks_outcome=True)
            task_ids.append(task['id'])
            self.wait(ready[index])
        with self.store.lock, self.store.db:
            self.store.db.execute('INSERT INTO flash_resource_holds VALUES(?,?,?,?)',
                                  ('board:' + TARGET['serial'], task_ids[0], 'active', 0))

        def unavailable(*args, **kwargs):
            raise sqlite3.OperationalError('fixture registry unavailable')

        with patch.object(self.tasks.store, 'request_cancel', side_effect=unavailable), \
                patch.object(self.tasks.store, 'advance', side_effect=unavailable), \
                patch('threading.excepthook'), ThreadPoolExecutor(1) as closing:
            stopped = closing.submit(self.tasks.close)
            try:
                for hook in hooks:
                    self.wait(hook)
                self.assertEqual(flags_at_hook, [(True, True), (True, True)])
                self.assertFalse(stopped.done())
                with self.assertRaises(TaskError) as stopping:
                    self.tasks.start('identify', 'web', '', [TARGET], lambda _: None)
                self.assertEqual(stopping.exception.status, 503)
            finally:
                release.set()
            self.assertTrue(stopped.result(2))

        reopened = Store(self.path)
        try:
            recovered = TaskStore(reopened)
            self.assertEqual(recovered.recover(), 2)
            for index, task_id in enumerate(task_ids):
                task = recovered.get(task_id)
                self.assertEqual((task['state'], task['outcome']), ('interrupted', 'unknown'))
                self.assertEqual(task['result'], {'receipt': str(index)})
            self.assertEqual(reopened.db.execute('SELECT task_id,state FROM flash_resource_holds').fetchone()[:],
                             (task_ids[0], 'recovery'))
        finally:
            reopened.close()

    def test_manager_holds_collector_lock_until_workers_stop_even_if_desktop_close_fails(self):
        for desktop_error in (None, RuntimeError('fixture desktop shutdown failed')):
            with self.subTest(desktop_error=desktop_error):
                manager = Manager.__new__(Manager)
                manager.tasks = TaskManager(self.store)
                manager.stopping = threading.Event()
                manager.desktop = Mock()
                manager.desktop.close_actor.side_effect = desktop_error
                manager.scan_lock, manager.lock = threading.Lock(), threading.RLock()
                manager.boards, manager.devices = {}, {}
                ready, cancelled, join_started, release = (threading.Event() for _ in range(4))
                self.addCleanup(release.set)

                def run(context):
                    context.on_cancel(cancelled.set)
                    ready.set()
                    release.wait(5)
                    context.check()

                def close_manager():
                    with CollectorLock(self.tmp.name):
                        return manager.close()

                close_tasks = manager.tasks.close

                def drain_tasks(*args, **kwargs):
                    join_started.set()
                    return close_tasks(*args, **kwargs)

                task = manager.tasks.start('identify', 'web', '', [TARGET], run)
                self.wait(ready)
                with patch.object(manager.tasks, 'close', side_effect=drain_tasks) as drain, \
                        ThreadPoolExecutor(1) as closing:
                    stopped = closing.submit(close_manager)
                    try:
                        self.wait(cancelled)
                        self.wait(join_started)
                        drain.assert_called_once_with(timeout=None)
                        with self.assertRaisesRegex(RuntimeError, 'another collector already owns'):
                            with CollectorLock(self.tmp.name):
                                self.fail('collector lock released while task was still running')
                        self.assertFalse(stopped.done())
                    finally:
                        release.set()
                    if desktop_error is None:
                        self.assertEqual(stopped.result(2), [])
                    else:
                        with self.assertRaisesRegex(RuntimeError, 'fixture desktop shutdown failed'):
                            stopped.result(2)
                with CollectorLock(self.tmp.name):
                    self.assertEqual(manager.tasks.store.get(task['id'])['state'], 'cancelled')

    def test_desktop_close_failure_drains_serial_reader_before_unlocking_collector(self):
        manager = Manager.__new__(Manager)
        manager.tasks = None
        manager.stopping = threading.Event()
        failure = OSError('fixture desktop shutdown failed')
        manager.desktop = Mock()
        manager.desktop.close_actor.side_effect = failure
        manager.scan_lock, manager.lock = threading.Lock(), threading.RLock()
        manager.boards = {}
        stop, exiting, release, exited = (threading.Event() for _ in range(4))

        def capture():
            stop.wait()
            exiting.set()
            release.wait()
            exited.set()

        reader = threading.Thread(target=capture, daemon=True)
        screen = Mock()
        close_log = Mock(side_effect=lambda: self.assertTrue(exited.is_set()))
        class CaptureDevice(SimpleNamespace):
            stop_capture = Device.stop_capture

        transactions = Mock()
        manager.devices = {'fixture': CaptureDevice(thread=reader, stop=stop, present=False,
            ssh_sessions={}, close_log=close_log, terminal=SimpleNamespace(screen=screen), transactions=transactions)}

        def close_manager():
            with CollectorLock(self.tmp.name):
                manager.close()

        reader.start()
        with patch.object(reader, 'join', wraps=reader.join) as join, ThreadPoolExecutor(1) as closing:
            stopped = closing.submit(close_manager)
            try:
                self.wait(exiting)
                with self.assertRaisesRegex(RuntimeError, 'another collector already owns'):
                    with CollectorLock(self.tmp.name):
                        self.fail('collector lock released while serial capture was still running')
                self.assertFalse(stopped.done())
            finally:
                stop.set()
                release.set()
            with self.assertRaises(OSError) as propagated:
                stopped.result(2)
            self.assertIs(propagated.exception, failure)
            join.assert_called_once_with()
        with CollectorLock(self.tmp.name):
            self.assertFalse(reader.is_alive())
            transactions.interrupt_guarded_write.assert_called_once_with()
            close_log.assert_called_once_with()
            screen.close.assert_called_once_with()

    def test_private_request_digest_deduplicates_before_capacity_and_survives_reopen(self):
        document = {'kind': 'ssh-connect', 'connection_id': 'one', 'ssh_password': 'low-entropy-secret'}
        digest = self.tasks.store.request_digest(document)
        ready, release = threading.Event(), threading.Event()
        calls = []
        def run(context):
            calls.append(context.id)
            ready.set(); release.wait(2)
            return {'ok': True}
        task = self.tasks.start('ssh-connect', 'agent', '', [TARGET], run,
                                request_id='ssh-request-001', input_digest=digest)
        self.wait(ready)
        same = self.tasks.start('ssh-connect', 'agent', '', [TARGET], run,
                                request_id='ssh-request-001', input_digest=digest)
        self.assertEqual(same['id'], task['id'])
        changed = self.tasks.store.request_digest(dict(document, ssh_password='different-secret'))
        with self.assertRaises(TaskError) as failure:
            self.tasks.start('ssh-connect', 'agent', '', [TARGET], run,
                             request_id='ssh-request-001', input_digest=changed)
        self.assertEqual(failure.exception.status, 409)
        self.assertEqual(calls, [task['id']])
        release.set(); self.assertTrue(self.tasks.close())
        reopened = Store(self.path)
        try:
            history = TaskStore(reopened)
            self.assertEqual(history.request_digest(document), digest)
            self.assertEqual(history.find_request('agent', 'ssh-request-001', digest), task['id'])
            self.assertIsNone(history.find_request('other', 'ssh-request-001'))
            self.assertEqual(history.get(task['id'])['request_id'], 'ssh-request-001')
            private = '\n'.join(reopened.db.iterdump())
            for secret in ('low-entropy-secret', 'different-secret', hashlib.sha256(b'low-entropy-secret').hexdigest()):
                self.assertNotIn(secret, private)
            self.assertNotIn('input_digest', json.dumps(history.get(task['id'])))
        finally:
            reopened.close()

    def test_missing_or_public_request_key_fails_closed_without_replacement(self):
        digest = self.tasks.store.request_digest({'ssh_password': 'private'})
        self.tasks.store.create('ssh-connect', 'agent', '', [TARGET], 'private-key-request', digest)
        key = Path(self.tmp.name) / '.task-request-hmac.key'
        original = key.read_bytes()
        if os.name == 'posix':
            self.assertEqual(key.stat().st_mode & 0o777, 0o600)
            key.chmod(0o644)
            reopened = Store(self.path)
            try:
                with self.assertRaises(TaskError):
                    TaskStore(reopened).request_digest({'ssh_password': 'private'})
                self.assertEqual(key.read_bytes(), original)
            finally:
                reopened.close()
            key.chmod(0o600)
        key.unlink()
        reopened = Store(self.path)
        try:
            with self.assertRaises(TaskError) as failure:
                TaskStore(reopened).request_digest({'ssh_password': 'private'})
            self.assertEqual(failure.exception.status, 503)
            self.assertFalse(key.exists())
        finally:
            reopened.close()

    def test_concurrent_request_key_initialization_publishes_one_complete_key(self):
        barrier = threading.Barrier(2)
        values, failures = [], []
        def initialize():
            connection = Store(self.path)
            try:
                barrier.wait(2)
                values.append(TaskStore(connection).request_digest({'ssh_password': 'private'}))
            except Exception as error:
                failures.append(error)
            finally:
                connection.close()
        workers = [threading.Thread(target=initialize) for _ in range(2)]
        for worker in workers:
            worker.start()
        for worker in workers:
            worker.join(3)
            self.assertFalse(worker.is_alive())
        self.assertEqual(failures, [])
        self.assertEqual(len(values), 2)
        self.assertEqual(values[0], values[1])
        self.assertEqual(len((Path(self.tmp.name) / '.task-request-hmac.key').read_bytes()), 32)

    def test_outcome_is_independent_of_lifecycle_and_internal_metadata_is_hidden(self):
        observed = threading.Event()
        def run(context):
            context.issued()
            context.mark_outcome('observed')
            observed.set()
            return {'ok': True}
        task = self.tasks.start('identify', 'agent', '', [TARGET], run, tracks_outcome=True)
        self.wait(observed)
        self.assertTrue(self.tasks.close())
        record = self.tasks.store.get(task['id'])
        self.assertEqual((record['state'], record['outcome']), ('completed', 'observed'))
        self.assertEqual(record['result'], {'ok': True})
        self.assertNotIn('_task_outcome', json.dumps(record))
        with self.assertRaises(TaskError):
            self.tasks.store.update(task['id'], outcome='success')
        with self.assertRaises(TaskError):
            self.tasks.store.update(task['id'], result={'_task_outcome': 'verified'})

    def test_restart_keeps_unissued_but_marks_issued_outcome_unknown(self):
        waiting = self.tasks.store.create('identify', 'agent', '', [TARGET])
        issued = self.tasks.store.create('hardware-reset', 'agent', '', [TARGET])
        self.tasks.store.update(issued, state='running', outcome='issued')
        self.tasks.store.recover()
        self.assertEqual(self.tasks.store.get(waiting)['outcome'], 'not-issued')
        self.assertEqual(self.tasks.store.get(issued)['outcome'], 'unknown')
        self.assertEqual(self.tasks.store.get(issued)['state'], 'interrupted')

    def test_native_policy_outage_after_adapter_entry_preserves_unknown_outcome(self):
        executions = []
        entered = threading.Event()

        def decide(_binary, payload):
            if payload['event'] == 'admit':
                return {'action': 'create', 'task_id': 'c' * 24}
            if payload['event'] == 'queue' and payload['queue']['operation'] == 'claim':
                return {'action': 'start', 'state': 'running', 'outcome': 'not-issued', 'hold': 'keep'}
            if payload['event'] == 'issue':
                return {'action': 'issue'}
            raise ConnectionError('decision worker stopped')

        def run(context):
            context.issued()
            executions.append(context.id)
            entered.set()
            return {'done': True}

        with patch('decklab_core.native_binary.bundled_gateway', return_value=Path('/fixture/gateway')), \
                patch('decklab_core.adb_native.decide_task_policy', side_effect=decide):
            task = self.tasks.start('adb-command', 'agent', '', [TARGET], run, tracks_outcome=True)
            self.wait(entered)
            self.assertTrue(self.tasks.close())
        saved = self.tasks.store.get(task['id'])
        self.assertEqual(executions, [task['id']])
        self.assertEqual((saved['state'], saved['outcome']), ('failed', 'unknown'))
        self.assertIn('native task policy unavailable', saved['error'])

    def test_native_admission_outage_keeps_original_requests_and_rejects_new_rows(self):
        original = self.tasks.store.create('identify', 'agent', '', [TARGET], 'known-request', 'a' * 64)
        from unittest.mock import Mock
        adapter, maintenance = Mock(), Mock()
        with patch('decklab_core.native_binary.bundled_gateway', return_value=Path('/fixture/gateway')), \
                patch('decklab_core.adb_native.decide_task_policy', side_effect=ConnectionError('worker stopped')):
            for submit in (
                    lambda: self.tasks.start('identify', 'agent', '', [TARGET], adapter,
                        request_id='new-request-id', input_digest='b' * 64),
                    lambda: self.tasks.start_board('flash', 'web', 'page', TARGET['serial'], adapter,
                        request_id='board-request-id', input_digest='b' * 64, maintenance=maintenance)):
                with self.assertRaisesRegex(TaskError, 'native task policy unavailable') as error:
                    submit()
                self.assertEqual(error.exception.status, 503)
            self.assertEqual(self.tasks.store.find_request('agent', 'known-request', 'a' * 64), original)
            self.assertEqual([task['id'] for task in self.tasks.store.list()], [original])
        adapter.assert_not_called()
        maintenance.admission.assert_not_called()
        with self.store.lock:
            self.assertEqual(self.store.db.execute('SELECT COUNT(*) FROM flash_resource_holds').fetchone()[0], 0)

    def test_native_dispatch_policy_failure_does_not_save_an_issued_receipt(self):
        task_id = self.tasks.store.create('adb-command', 'web', '', [TARGET])
        self.assertTrue(self.tasks.store.claim(task_id, tracks=True))
        self.tasks.store.update(task_id, result={'before': 'dispatch'})
        for response in (ConnectionError('issue decision lost'), {'action': 'release'}):
            with (patch('decklab_core.native_binary.bundled_gateway', return_value=Path('/fixture/gateway')),
                  patch('decklab_core.tasks._source_issue_action', side_effect=AssertionError('source dispatch policy')),
                  patch('decklab_core.adb_native.decide_task_policy', side_effect=(response,))):
                with self.assertRaisesRegex(TaskError, 'native task policy unavailable'):
                    self.tasks.store.issue(task_id, {'cleanup_confirmed': False})
            stored = self.tasks.store.get(task_id)
            self.assertEqual((stored['outcome'], stored['result']), ('not-issued', {'before': 'dispatch'}))

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY'), 'set native gateway under test')
    def test_native_dispatch_preserves_previous_receipt_and_permits_explicit_next_step(self):
        gateway = Path(os.environ['DECKLAB_TEST_NATIVE_GATEWAY']).resolve()
        task_id = self.tasks.store.create('board-test', 'web', 'page', [TARGET])
        self.assertTrue(self.tasks.store.claim(task_id, tracks=True))
        context = TaskContext(task_id, self.tasks.store, tracks_outcome=True)
        with (patch('decklab_core.native_binary.bundled_gateway', return_value=gateway),
              patch('decklab_core.tasks._source_issue_action', side_effect=AssertionError('source dispatch policy'))):
            context.issued(result={'round': 1})
            context.mark_outcome('observed')
            context.issued()
            stored = self.tasks.store.get(task_id)
            self.assertEqual((stored['state'], stored['outcome'], stored['result']),
                             ('running', 'issued', {'round': 1}))
            self.assertTrue(self.tasks.store.request_cancel(task_id))
            with self.assertRaises(TaskCancelled):
                context.issued(result={'round': 2})
            self.assertEqual(self.tasks.store.get(task_id)['result'], {'round': 1})

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY'), 'set native gateway under test')
    def test_dispatch_compare_and_swap_rejects_cancel_after_native_decision(self):
        from decklab_core import tasks
        gateway = Path(os.environ['DECKLAB_TEST_NATIVE_GATEWAY']).resolve()
        task_id = self.tasks.store.create('ssh-command', 'agent-a', '', [TARGET])
        self.assertTrue(self.tasks.store.claim(task_id, tracks=True))
        self.tasks.store.update(task_id, result={'before': 'dispatch'})
        second = Store(self.path)
        self.addCleanup(second.close)
        selected, commit = threading.Event(), threading.Event()
        authorize = tasks._authorize_issue

        def pause_after_decision(row):
            authorize(row)
            selected.set()
            self.assertTrue(commit.wait(4))

        with (patch('decklab_core.native_binary.bundled_gateway', return_value=gateway),
              patch('decklab_core.tasks._source_issue_action', side_effect=AssertionError('source dispatch policy')),
              patch.object(tasks, '_authorize_issue', side_effect=pause_after_decision), ThreadPoolExecutor(1) as worker):
            pending = worker.submit(self.tasks.store.issue, task_id, {'cleanup_confirmed': False})
            try:
                self.wait(selected)
                self.assertTrue(TaskStore(second).request_cancel(task_id, 'agent-a'))
            finally:
                commit.set()
            with self.assertRaises(TaskCancelled):
                pending.result(5)
        stored = self.tasks.store.get(task_id)
        self.assertEqual((stored['outcome'], stored['result']), ('not-issued', {'before': 'dispatch'}))

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_OLD_NATIVE_GATEWAY'), 'set the prior native gateway')
    def test_confirmed_legacy_worker_can_commit_the_dispatch_fence(self):
        from decklab_core import adb_native, tasks
        gateway = Path(os.environ['DECKLAB_TEST_OLD_NATIVE_GATEWAY']).resolve()
        task_id = self.tasks.store.create('serial-command', 'web', 'page', [TARGET])
        self.assertTrue(self.tasks.store.claim(task_id, tracks=True))
        with (patch('decklab_core.native_binary.bundled_gateway', return_value=gateway),
              patch.object(tasks, '_source_issue_action', wraps=tasks._source_issue_action) as source):
            self.assertFalse(adb_native._worker.supports_task_issue(gateway))
            self.tasks.store.issue(task_id, {'cleanup_confirmed': False})
            source.assert_called_once_with({'state': 'running', 'cancel_requested': False})
        stored = self.tasks.store.get(task_id)
        self.assertEqual((stored['outcome'], stored['result']), ('issued', {'cleanup_confirmed': False}))

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY'), 'set native gateway under test')
    def test_native_admission_reserves_one_worker_and_same_task_id_through_replay(self):
        from concurrent.futures import ThreadPoolExecutor
        from types import SimpleNamespace
        from decklab_core.adb_native import decide_task_policy
        from decklab_core.board_maintenance import maintenance_for
        from decklab_core.models import Board

        gateway = Path(os.environ['DECKLAB_TEST_NATIVE_GATEWAY']).resolve()
        record = self.store.bind({'serial': 'SN-ONE'}, '', '')
        maintenance = maintenance_for(SimpleNamespace(store=self.store, boards={'SN-ONE': Board(record)}))
        entered, release = threading.Event(), threading.Event()
        executions, admissions = [], []

        def run(context):
            executions.append(context.id)
            entered.set()
            release.wait(5)
            maintenance.release(context.id, confirmed=True)
            return {'done': True}

        def decide(binary, payload):
            response = decide_task_policy(binary, payload)
            if payload['event'] == 'admit':
                admissions.append(response)
            return response

        def submit(request='repeat-me', digest='a' * 64):
            return self.tasks.start_board('flash', 'web', 'page', 'SN-ONE', run,
                request_id=request, input_digest=digest, maintenance=maintenance)

        with patch('decklab_core.native_binary.bundled_gateway', return_value=gateway), \
                patch('decklab_core.adb_native.decide_task_policy', side_effect=decide), \
                patch('decklab_core.tasks._source_task_admission', side_effect=AssertionError('source admission')):
            try:
                with ThreadPoolExecutor(max_workers=2) as clients:
                    first, second = clients.submit(submit), clients.submit(submit)
                    task = first.result(3)
                    self.assertEqual(second.result(3)['id'], task['id'])
                self.wait(entered)
                self.assertEqual(executions, [task['id']])
                self.assertEqual(admissions[:2], [{'action': 'create', 'task_id': task['id']},
                                                {'action': 'replay', 'task_id': task['id']}])
                with self.assertRaises(TaskError) as capacity:
                    submit(request='different-request')
                self.assertEqual(capacity.exception.status, 429)
                with self.assertRaises(TaskError) as conflict:
                    submit(digest='b' * 64)
                self.assertEqual(conflict.exception.status, 409)
                self.assertEqual(len(self.tasks.store.list()), 1)
                self.assertEqual(maintenance.holds()[0]['task_id'], task['id'])
            finally:
                release.set()
                self.assertTrue(self.tasks.close())
            self.assertEqual(submit()['id'], task['id'])
        reopened = Store(self.path)
        try:
            self.assertEqual(TaskStore(reopened).get(task['id'])['request_id'], 'repeat-me')
            self.assertEqual(TaskStore(reopened).get(task['id'])['state'], 'completed')
        finally:
            reopened.close()

    def test_native_policy_outage_during_restart_keeps_existing_holds(self):
        task_id = self.tasks.store.create('ssh-command', 'agent', '', [TARGET])
        self.tasks.store.update(task_id, state='running', result={'cleanup_confirmed': True}, outcome='observed')
        with self.store.lock, self.store.db:
            self.store.db.execute('INSERT INTO flash_resource_holds VALUES(?,?,?,?)',
                                  ('board:' + TARGET['serial'], task_id, 'active', 0))

        with patch('decklab_core.native_binary.bundled_gateway', return_value=Path('/fixture/gateway')), \
                patch('decklab_core.adb_native.decide_task_policy', side_effect=ConnectionError('worker stopped')):
            self.assertEqual(self.tasks.store.recover(), 1)

        saved = self.tasks.store.get(task_id)
        self.assertEqual((saved['state'], saved['outcome']), ('interrupted', 'unknown'))
        self.assertIn('Native task policy unavailable', saved['error'])
        self.assertEqual(self.store.db.execute('SELECT state FROM flash_resource_holds WHERE task_id=?',
                                              (task_id,)).fetchone()[0], 'recovery')

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY'), 'set native gateway under test')
    def test_native_queue_cancel_commits_before_board_worker_can_enter(self):
        from types import SimpleNamespace
        from decklab_core.board_maintenance import maintenance_for
        from decklab_core.models import Board

        gateway = Path(os.environ['DECKLAB_TEST_NATIVE_GATEWAY']).resolve()
        board = self.store.bind({'serial': TARGET['serial']}, '', '')
        maintenance = maintenance_for(SimpleNamespace(store=self.store, boards={TARGET['serial']: Board(board)}))
        ready, proceed = threading.Event(), threading.Event()
        executed = []
        run_board = self.tasks._run_board

        def gated_worker(*args):
            ready.set()
            if proceed.wait(5):
                run_board(*args)

        def submit():
            return self.tasks.start_board('board-test', 'agent-a', '', TARGET['serial'],
                lambda current: executed.append(current.id), request_id='queue-test-001',
                input_digest='c' * 64, maintenance=maintenance)

        with patch('decklab_core.native_binary.bundled_gateway', return_value=gateway), \
                patch('decklab_core.tasks._source_queue_plan', side_effect=AssertionError('source queue fallback')), \
                patch.object(self.tasks, '_run_board', side_effect=gated_worker):
            try:
                task = submit()
                self.wait(ready)
                with self.assertRaises(TaskError) as denied:
                    self.tasks.cancel(task['id'], 'agent-b')
                self.assertEqual(denied.exception.status, 403)
                self.assertEqual(len(maintenance.holds()), 1)
                stopped = self.tasks.cancel(task['id'], 'agent-a')
                self.assertEqual((stopped['state'], stopped['outcome'], stopped['cancel_requested']),
                                 ('cancelled', 'not-issued', True))
                reopened = Store(self.path)
                try:
                    self.assertEqual(TaskStore(reopened).get(task['id'])['state'], 'cancelled')
                    self.assertIsNone(reopened.db.execute('SELECT 1 FROM flash_resource_holds').fetchone())
                finally:
                    reopened.close()
            finally:
                proceed.set()
                self.assertTrue(self.tasks.close())
            self.assertEqual(submit()['id'], task['id'])
            self.assertEqual(executed, [])
            self.assertEqual(self.tasks.store.recover(), 0)

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY'), 'set native gateway under test')
    def test_native_claim_rechecks_durable_state_after_another_connection_cancels(self):
        from decklab_core import tasks

        gateway = Path(os.environ['DECKLAB_TEST_NATIVE_GATEWAY']).resolve()
        task = self.tasks.store.create('serial-command', 'agent-a', '', [TARGET])
        second = Store(self.path)
        self.addCleanup(second.close)
        selected, commit = threading.Event(), threading.Event()
        plan = tasks._queue_plan

        def hold_after_decision(operation, row):
            decision = plan(operation, row)
            if decision[0] == 'start':
                selected.set()
                self.assertTrue(commit.wait(5))
            return decision

        with patch('decklab_core.native_binary.bundled_gateway', return_value=gateway), \
                patch('decklab_core.tasks._source_queue_plan', side_effect=AssertionError('source queue fallback')), \
                patch.object(tasks, '_queue_plan', side_effect=hold_after_decision), ThreadPoolExecutor(1) as worker:
            pending = worker.submit(self.tasks.store.claim, task)
            try:
                self.wait(selected)
                self.assertTrue(TaskStore(second).request_cancel(task, 'agent-a'))
            finally:
                commit.set()
            self.assertFalse(pending.result(5))
            self.assertFalse(self.tasks.store.claim(task))
        self.assertEqual(self.tasks.store.get(task)['outcome'], 'not-issued')

    def test_cancel_when_native_worker_is_unavailable_never_authorizes_claim(self):
        task = self.tasks.store.create('serial-command', 'agent-a', '', [TARGET])
        with self.store.lock, self.store.db:
            self.store.db.execute('INSERT INTO flash_resource_holds VALUES(?,?,?,?)',
                                  ('board:' + TARGET['serial'], task, 'active', 0))
        with patch('decklab_core.native_binary.bundled_gateway', return_value=Path('/fixture/gateway')), \
                patch('decklab_core.adb_native.decide_task_policy', side_effect=ConnectionError('worker stopped')):
            with self.assertRaises(TaskError) as denied:
                self.tasks.store.request_cancel(task, 'agent-b')
            self.assertEqual(denied.exception.status, 403)
            self.assertTrue(self.tasks.store.request_cancel(task, 'agent-a'))
            self.assertTrue(self.tasks.store.get(task)['cancel_requested'])
            self.assertEqual(self.tasks.store.get(task)['state'], 'queued')
            with self.assertRaisesRegex(TaskError, 'native task policy unavailable'):
                self.tasks.store.claim(task)
            self.assertEqual(self.tasks.store.recover(), 1)
        row = self.store.db.execute('SELECT state FROM flash_resource_holds WHERE task_id=?', (task,)).fetchone()
        self.assertEqual(row['state'], 'recovery')
        self.assertEqual(self.tasks.store.get(task)['state'], 'interrupted')

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY'), 'set native gateway under test')
    def test_packaged_task_lifecycle_and_restart_use_the_original_registry(self):
        gateway = Path(os.environ['DECKLAB_TEST_NATIVE_GATEWAY']).resolve()
        finished = threading.Event()

        def run(context):
            context.mark_outcome('observed')
            finished.set()
            return {'done': True}

        with patch('decklab_core.native_binary.bundled_gateway', return_value=gateway):
            completed = self.tasks.start('identify', 'agent', '', [TARGET], run)
            self.wait(finished)
            self.assertTrue(self.tasks.close())
            original = self.tasks.store.create('adb-command', 'agent', '', [TARGET])
            self.tasks.store.update(original, state='running', outcome='issued')
            self.assertEqual(self.tasks.store.recover(), 1)
        reopened = Store(self.path)
        try:
            history = TaskStore(reopened)
            self.assertEqual(history.get(completed['id'])['result'], {'done': True})
            self.assertEqual(history.get(completed['id'])['outcome'], 'observed')
            self.assertEqual(history.get(original)['state'], 'interrupted')
            self.assertEqual(history.get(original)['outcome'], 'unknown')
        finally:
            reopened.close()

    def test_revoke_check_precedes_replay_and_actor_stopped_waits_for_cleanup(self):
        ready, cleanup, release = threading.Event(), threading.Event(), threading.Event()
        def run(context):
            context.issued()
            ready.set()
            try:
                context.cancelled.wait(2)
                context.check()
            finally:
                cleanup.set(); release.wait(2)
        digest = self.tasks.store.request_digest({'kind': 'identify'})
        task = self.tasks.start('identify', 'agent', '', [TARGET], run,
                                request_id='revoke-request-001', input_digest=digest, tracks_outcome=True)
        self.wait(ready)
        self.tasks.cancel_actor('agent'); self.wait(cleanup)
        self.assertFalse(self.tasks.actor_stopped('agent'))
        class Revoked:
            def check_actor(self, actor):
                raise TaskError('actor revoked', 403)
        self.tasks.agent_grants = Revoked()
        with self.assertRaises(TaskError) as failure:
            self.tasks.start('identify', 'agent', '', [TARGET], run,
                             request_id='revoke-request-001', input_digest=digest)
        self.assertEqual(failure.exception.status, 403)
        release.set(); self.assertTrue(self.tasks.close())
        self.assertTrue(self.tasks.actor_stopped('agent'))
        self.assertEqual(self.tasks.store.get(task['id'])['outcome'], 'unknown')

    def test_failed_cleanup_retains_board_and_prevents_false_stopped_receipt_after_worker_exit(self):
        task_id = self.tasks.store.create('hardware-reset', 'agent', '', [TARGET])
        self.tasks.store.update(task_id, state='running', outcome='issued')
        self.tasks.store.retain_cleanup_failure(task_id, TARGET['serial'])
        self.tasks.store.update(task_id, state='failed', error='process stop not confirmed')
        record = self.tasks.store.get(task_id)
        self.assertEqual(record['result'], {'cleanup_confirmed': False})
        self.assertEqual(record['outcome'], 'unknown')
        self.assertFalse(self.tasks.actor_stopped('agent'))
        self.assertEqual(self.store.db.execute('SELECT state FROM flash_resource_holds WHERE task_id=?',
                                              (task_id,)).fetchone()[0], 'recovery')
        self.assertEqual(self.store.db.execute('SELECT count(*) FROM flash_details WHERE task_id=?',
                                              (task_id,)).fetchone()[0], 0)
        # A hold disappearing alone is not proof that a failed cleanup ended.
        with self.store.lock, self.store.db:
            self.store.db.execute('DELETE FROM flash_resource_holds WHERE task_id=?', (task_id,))
        self.assertFalse(self.tasks.actor_stopped('agent'))
        # The human recovery path adds evidence without rewriting old failure.
        with self.store.lock, self.store.db:
            self.store.db.execute("UPDATE tasks SET result=json_set(result,'$.recovery_confirmation',json(?)) WHERE id=?",
                (json.dumps({'confirmed_stopped': True, 'actor': 'web'}), task_id))
        self.assertTrue(self.tasks.actor_stopped('agent'))
        self.assertFalse(self.tasks.store.get(task_id)['result']['cleanup_confirmed'])

    @unittest.skipUnless(os.name == 'posix', 'symlink and owner mode protection uses POSIX')
    def test_request_key_symlink_is_never_followed(self):
        target = Path(self.tmp.name) / 'not-a-task-key'
        target.write_bytes(b'x' * 32)
        target.chmod(0o600)
        (Path(self.tmp.name) / '.task-request-hmac.key').symlink_to(target)
        with self.assertRaises(TaskError):
            self.tasks.store.request_digest({'ssh_password': 'private'})
        self.assertEqual(target.read_bytes(), b'x' * 32)

    def test_progress_and_result_survive_reopening_registry(self):
        ready, release = threading.Event(), threading.Event()
        def run(context):
            context.progress(10, 20, 'writing')
            ready.set(); release.wait(2)
            return {'ok': True, 'size': 20, 'sha256': 'test-digest'}
        task = self.tasks.start('file-copy', 'agent', 'ignored-client', [TARGET], run)
        self.wait(ready)
        self.assertEqual(self.tasks.store.get(task['id'])['progress']['done'], 10)
        release.set()
        self.assertTrue(self.tasks.close())
        reopened = Store(self.path)
        try:
            record = TaskStore(reopened).get(task['id'])
            self.assertEqual(record['state'], 'completed')
            self.assertEqual(record['result']['size'], 20)
            self.assertEqual(record['client_id'], '')
        finally:
            reopened.close()

    def test_connection_identification_resolves_all_history_without_changing_snapshots(self):
        history = self.tasks.store
        wanted = history.create('file-download', 'agent', '', [{'serial': '', 'connection_id': 'pending'}])
        history.update(wanted, state='failed', error='before identification')
        for number in range(4):
            history.create('identify', 'web', '', [{'serial': '', 'connection_id': 'other-' + str(number)}])
        self.store.bind({'serial': 'SN-NEW'}, 'usb', 'tty', connection_id='pending')
        task = history.get(wanted)
        self.assertEqual(task['targets'], [{'serial': '', 'connection_id': 'pending', 'resolved_serial': 'SN-NEW'}])
        self.assertTrue(history.visible_serial(task, 'SN-NEW'))
        self.assertEqual([row['id'] for row in history.list(target_serial='SN-NEW', limit=1)], [wanted])
        self.assertEqual([row['id'] for row in history.list(serials=['SN-NEW'], actor='agent')], [wanted])
        self.assertEqual(history.list(serials=['SN-OTHER']), [])
        reopened = Store(self.path)
        try:
            self.assertEqual(TaskStore(reopened).get(wanted)['targets'], task['targets'])
        finally:
            reopened.close()

    def test_multi_board_pending_history_is_resolved_per_target_without_widening_scope(self):
        history = self.tasks.store
        task_id = history.create('file-copy', 'agent', '', [
            {'serial': '', 'connection_id': 'one'}, {'serial': '', 'connection_id': 'two'}])
        self.store.bind({'serial': 'SN-A'}, 'usb-one', 'tty', connection_id='one')
        self.store.bind({'serial': 'SN-B'}, 'usb-two', 'tty', connection_id='two')
        for serial in ('SN-A', 'SN-B'):
            self.assertEqual([row['id'] for row in history.list(target_serial=serial)], [task_id])
            self.assertEqual(history.list(serials=[serial]), [])
            self.assertFalse(history.visible_serial(history.get(task_id), serial))
        self.assertEqual([row['id'] for row in history.list(serials=['SN-A', 'SN-B'])], [task_id])

    def test_arbitrary_result_serial_cannot_replace_connection_proof(self):
        history = self.tasks.store
        task_id = history.create('file-download', 'agent', '', [{'serial': '', 'connection_id': 'pending'}])
        history.update(task_id, state='completed', result={'serial': 'UNPROVEN'})
        self.assertFalse(history.visible_serial(history.get(task_id), 'UNPROVEN'))
        self.assertEqual(history.list(serials=['UNPROVEN']), [])
        self.store.bind({'serial': 'PROVEN'}, 'usb', 'tty', connection_id='pending')
        self.assertTrue(history.visible_serial(history.get(task_id), 'PROVEN'))
        self.assertFalse(history.visible_serial(history.get(task_id), 'UNPROVEN'))
        self.assertEqual(history.list(target_serial='UNPROVEN'), [])

    def test_connection_cannot_be_reassigned_and_new_generation_does_not_steal_history(self):
        from decklab_core.storage import IdentityError
        task_id = self.tasks.store.create('file-upload', 'agent', '', [{'serial': '', 'connection_id': 'old'}])
        self.store.bind({'serial': 'SN-A'}, 'usb', 'tty', connection_id='old')
        with self.assertRaises(IdentityError):
            self.store.bind({'serial': 'SN-B'}, 'usb', 'tty', connection_id='old')
        self.assertIsNone(self.store.get('SN-B'))  # Board insert and mapping roll back together.
        self.store.bind({'serial': 'SN-B'}, 'usb', 'tty', connection_id='new')
        self.assertTrue(self.tasks.store.visible_serial(self.tasks.store.get(task_id), 'SN-A'))
        self.assertEqual(self.tasks.store.list(target_serial='SN-B'), [])

    def test_explicit_serial_correction_migrates_resolution_without_rewriting_task_snapshot(self):
        self.store.bind({'serial': 'SN-OLD'}, 'usb', 'tty')
        task_id = self.tasks.store.create('file-download', 'agent', '', [
            {'serial': 'SN-OLD', 'connection_id': 'legacy-known'}])
        self.store.correct_serial('SN-OLD', 'SN-NEW')
        task = self.tasks.store.get(task_id)
        self.assertEqual(task['targets'][0]['serial'], 'SN-OLD')
        self.assertEqual(task['targets'][0]['resolved_serial'], 'SN-NEW')
        self.assertTrue(self.tasks.store.visible_serial(task, 'SN-NEW'))
        self.assertEqual(self.tasks.store.list(target_serial='SN-OLD'), [])

    def test_eeprom_promotion_updates_resolved_history_and_artifact_identity(self):
        import time
        old = {'serial': 'MARKER', 'serial_source': 'boot-marker', 'identity_status': 'provisional'}
        self.store.bind(old, 'usb', 'tty', connection_id='connection')
        task_id = self.tasks.store.create('file-download', 'agent', '', [
            {'serial': 'MARKER', 'connection_id': 'connection'}])
        with self.store.lock, self.store.db:
            self.store.db.execute('INSERT INTO transfer_artifacts VALUES(?,?,?,?,?,?,?,?,?,?,?,?)',
                ('artifact', 'agent', 'MARKER', 'download', 'file', 0, 0, '', 'failed', task_id, time.time(), time.time()))
        self.store.promote_eeprom_identity('MARKER', {'serial': 'EEPROM',
            'serial_source': 'eeprom-onie', 'identity_status': 'confirmed'}, 'usb', 'tty',
            connection_id='connection')
        task = self.tasks.store.get(task_id)
        self.assertEqual(task['targets'][0]['serial'], 'MARKER')
        self.assertEqual(task['targets'][0]['resolved_serial'], 'EEPROM')
        self.assertTrue(self.tasks.store.visible_serial(task, 'EEPROM'))
        self.assertEqual(self.store.db.execute('SELECT serial FROM transfer_artifacts').fetchone()[0], 'EEPROM')
        self.assertEqual(self.store.db.execute('PRAGMA foreign_key_check').fetchall(), [])

    def test_restart_interrupts_unfinished_records_without_replaying(self):
        history = self.tasks.store
        task_id = history.create('identify', 'web', 'page-one', [TARGET])
        history.update(task_id, state='running', progress={'done': 1, 'total': 2})
        replacement = TaskManager(self.store)
        self.addCleanup(replacement.close)
        record = replacement.store.get(task_id)
        self.assertEqual(record['state'], 'interrupted')
        self.assertEqual(record['progress']['done'], 1)
        self.assertFalse(history.update(task_id, state='completed', result={'ok': True}))
        self.assertEqual(history.get(task_id)['state'], 'interrupted')

    def test_cancel_wakes_worker_and_cannot_overwrite_terminal_state(self):
        ready, wake = threading.Event(), threading.Event()
        calls = []
        def run(context):
            context.on_cancel(lambda: (calls.append('wake'), wake.set()))
            ready.set(); wake.wait(2); context.check()
        task = self.tasks.start('identify', 'agent', '', [TARGET], run)
        self.wait(ready)
        with self.assertRaises(TaskError) as error:
            self.tasks.cancel(task['id'], 'other-agent')
        self.assertEqual(error.exception.status, 403)
        self.tasks.cancel(task['id'], 'web')
        self.assertTrue(self.tasks.close())
        record = self.tasks.store.get(task['id'])
        self.assertEqual(record['state'], 'cancelled')
        self.assertTrue(record['cancel_requested'])
        self.assertEqual(calls, ['wake'])
        self.tasks.cancel(task['id'], 'agent')
        self.assertFalse(self.tasks.store.update(task['id'], progress={'done': 999}))

    def test_completion_can_win_cancel_race_without_claiming_rollback(self):
        ready, wake = threading.Event(), threading.Event()
        def run(context):
            context.on_cancel(wake.set)
            ready.set(); wake.wait(2)
            return {'ok': True}
        task = self.tasks.start('identify', 'agent', '', [TARGET], run)
        self.wait(ready)
        self.tasks.cancel(task['id'], 'agent')
        self.assertTrue(self.tasks.close())
        record = self.tasks.store.get(task['id'])
        self.assertEqual(record['state'], 'completed')
        self.assertTrue(record['cancel_requested'])
        self.assertTrue(record['result']['ok'])

    def test_native_cancel_wakes_worker_only_after_durable_ack(self):
        from decklab_core.native_registry_owner import RegistryOutcomeUnknown

        for acknowledged in (True, False):
            with self.subTest(acknowledged=acknowledged):
                manager = TaskManager(self.store)
                ready, wake, release = (threading.Event() for _ in range(3))

                def run(context):
                    context.on_cancel(wake.set)
                    ready.set()
                    release.wait(2)
                    context.check()

                task = manager.start('identify', 'agent', '', [TARGET], run)
                self.wait(ready)
                owner = Mock()
                expected = {'id': task['id'], 'cancel_requested': True}
                owner.query.return_value = {'task': expected}

                def transition(*_):
                    self.assertFalse(wake.is_set())
                    if acknowledged:
                        return True
                    raise RegistryOutcomeUnknown(task['id'], 'cancel')

                owner.transition.side_effect = transition
                try:
                    if acknowledged:
                        self.assertEqual(manager.cancel(task['id'], 'agent', registry_owner=owner), expected)
                        self.wait(wake)
                        owner.query.assert_called_once_with(task_id=task['id'], actor='agent')
                    else:
                        with self.assertRaises(RegistryOutcomeUnknown):
                            manager.cancel(task['id'], 'agent', registry_owner=owner)
                        self.assertFalse(wake.is_set())
                        owner.query.assert_not_called()
                    owner.transition.assert_called_once_with('cancel', task['id'], 'agent')
                    self.assertFalse(manager.store.get(task['id'])['cancel_requested'])
                finally:
                    release.set()
                    self.assertTrue(manager.close())

    def test_worker_limit_and_close_refuse_new_commands(self):
        ready, wake = threading.Event(), threading.Event()
        def run(context):
            context.on_cancel(wake.set); ready.set(); wake.wait(2); context.check()
        self.tasks.start('identify', 'agent', '', [TARGET], run); self.wait(ready)
        with self.assertRaises(TaskError) as error:
            self.tasks.start('identify', 'agent', '', [TARGET], run)
        self.assertEqual(error.exception.status, 429)
        self.assertEqual(len(self.tasks.store.list()), 1)
        self.assertTrue(self.tasks.close())
        with self.assertRaises(TaskError) as error:
            self.tasks.start('identify', 'agent', '', [TARGET], run)
        self.assertEqual(error.exception.status, 503)

    def test_scoped_listing_excludes_copies_with_an_unshared_target(self):
        history = self.tasks.store
        own = history.create('identify', 'agent', '', [TARGET])
        history.create('file-copy', 'agent', '', [TARGET, {'serial': 'SN-TWO', 'connection_id': 'two'}])
        history.create('identify', 'other-agent', '', [TARGET])
        records = history.list(actor='agent', serials=['SN-ONE'])
        self.assertEqual([record['id'] for record in records], [own])
        self.assertEqual(history.list(serials=[]), [])
        self.assertEqual(len(history.list(limit=1)), 1)
        self.assertEqual(len(history.list(limit=1, offset=1)), 1)
        with self.assertRaises(TaskError):
            history.list(limit=0)

    def test_flash_history_includes_offline_usb_and_filters_before_pagination(self):
        history = self.tasks.store
        wanted = history.create('flash', 'web', '', [{'serial':'', 'connection_id':'usb-session'}])
        with self.store.lock, self.store.db:
            self.store.db.execute("INSERT INTO flash_targets(id,generation,document,seen,present) VALUES(?,?,'{}',0,0)",
                                  ('a' * 24, 'b' * 24))
            self.store.db.execute('INSERT INTO task_flash_targets VALUES(?,?,?)', (wanted, 'a' * 24, 'b' * 24))
        history.create('identify', 'web', '', [TARGET])
        self.assertEqual([t['id'] for t in history.list(flash_history=True, limit=1)], [wanted])
        self.assertEqual(history.list(flash_history=True, serials=['SN-ONE']), [])
        self.assertEqual(history.list(flash_history=True, actor='agent'), [])

    def test_file_transfer_history_filters_before_pagination_and_checks_scope(self):
        history = self.tasks.store
        alone = history.create('file-download', 'agent', '', [TARGET])
        copy = history.create('file-copy', 'agent', '', [TARGET, {'serial': 'SN-TWO', 'connection_id': 'two'}])
        history.create('flash', 'agent', '', [TARGET])
        records = history.list(file_transfer_history=True, actor='agent', connection_id=TARGET['connection_id'])
        self.assertEqual([record['id'] for record in records], [copy, alone])
        records = history.list(file_transfer_history=True, actor='agent', connection_id=TARGET['connection_id'],
                               connection_scope=True, limit=1)
        self.assertEqual([record['id'] for record in records], [alone])
        records = history.list(file_transfer_history=True, actor='agent', serials=[TARGET['serial']], limit=1)
        self.assertEqual([record['id'] for record in records], [alone])

    def test_connection_filter_is_applied_before_pagination_and_preserves_serial_scope(self):
        history = self.tasks.store
        wanted = history.create('identify', 'web', '', [TARGET])
        for number in range(15):
            history.create('identify', 'web', '', [{'serial': 'SN-TWO', 'connection_id': str(number)}])
        records = history.list(connection_id=TARGET['connection_id'], limit=1)
        self.assertEqual([record['id'] for record in records], [wanted])
        self.assertEqual(history.list(connection_id=TARGET['connection_id'], serials=['SN-TWO']), [])
        with self.assertRaises(TaskError):
            history.list(connection_id='')

    def test_pending_identity_result_is_visible_under_confirmed_serial_without_rewriting_snapshot(self):
        history = self.tasks.store
        task_id = history.create('identify', 'web', '', [{'serial': '', 'connection_id': 'pending'}])
        history.update(task_id, state='completed', result={'serial': 'SN-NEW'})
        task = history.get(task_id)
        self.assertEqual(task['targets'][0]['serial'], '')
        self.assertTrue(history.visible_serial(task, 'SN-NEW'))
        self.assertFalse(history.visible_serial(task, 'SN-OTHER'))
        self.assertEqual([row['id'] for row in history.list(serials=['SN-NEW'])], [task_id])
        self.assertEqual(history.list(serials=['SN-OTHER']), [])
        # A two-target operation cannot use one result serial to widen access.
        copy_id = history.create('file-copy', 'web', '', [
            {'serial': '', 'connection_id': 'pending'}, TARGET])
        history.update(copy_id, state='completed', result={'serial': 'SN-NEW'})
        self.assertFalse(history.visible_serial(history.get(copy_id), 'SN-NEW'))
        self.assertEqual([row['id'] for row in history.list(serials=['SN-NEW'])], [task_id])

    def test_progress_and_results_are_validated_without_persisting_bad_values(self):
        history = self.tasks.store
        task_id = history.create('identify', 'web', 'page', [TARGET])
        for progress in ({'done': -1}, {'done': True}, {'phase': 'x' * 161}, {'password': 'secret'},
                         {'phase': 'writing', 'bytes_per_second': -1}, {'partition': 'outside-writing'},
                         {'phase': 'writing', 'partition': ['invalid']}, {'phase': 'writing', 'password': 'secret'}):
            with self.assertRaises(TaskError):
                history.update(task_id, progress=progress)
        with self.assertRaises(ValueError):
            history.update(task_id, result={'rate': float('nan')})
        with self.assertRaises(TaskError):
            history.update(task_id, result={'output': 'x' * 65537})
        with self.assertRaises(TaskError):
            history.update(task_id, result={'nested': [{'ssh_password': 'secret'}]})
        self.assertEqual(history.get(task_id)['progress'], {})
        self.assertIsNone(history.get(task_id)['result'])
        with self.assertRaises(TaskError):
            history.create('identify', 'agent', '', [dict(TARGET, password='secret')])

    def test_cancel_hook_registered_after_request_runs_without_deadlock(self):
        context = TaskContext('test', self.tasks.store)
        context.cancel()
        called = []
        context.on_cancel(lambda: called.append('late'))
        context.cancel()
        self.assertEqual(called, ['late'])

    def test_worker_failure_is_durable_and_capacity_is_released(self):
        entered = threading.Event()
        def fail(context):
            entered.set()
            raise RuntimeError('transport closed')
        task = self.tasks.start('identify', 'web', '', [TARGET], fail)
        self.wait(entered)
        self.assertTrue(self.tasks.close())
        record = self.tasks.store.get(task['id'])
        self.assertEqual(record['state'], 'failed')
        self.assertEqual(record['error'], 'transport closed')
        self.assertEqual(len(self.tasks._active), 0)

    def test_worker_that_loses_its_registry_receipt_still_records_a_failure(self):
        """A timed-out registry read must not leave a task that looks live."""
        from decklab_core.tasks import RegistryUnavailable

        entered = threading.Event()
        original = self.tasks.store.advance
        attempts = []

        def flaky_advance(task_id, event, **fields):
            attempts.append(event)
            if len(attempts) <= 2:
                raise RegistryUnavailable()
            return original(task_id, event, **fields)

        def run(context):
            entered.set()
            raise RegistryUnavailable()

        with patch.object(self.tasks.store, 'advance', side_effect=flaky_advance), \
                patch('decklab_core.tasks.time.sleep'):
            task = self.tasks.start('identify', 'web', '', [TARGET], run)
            self.wait(entered)
            self.assertTrue(self.tasks.close())
        record = self.tasks.store.get(task['id'])
        self.assertEqual(record['state'], 'failed')
        self.assertEqual(attempts, ['fail', 'fail', 'fail'])
        self.assertEqual(len(self.tasks._active), 0)

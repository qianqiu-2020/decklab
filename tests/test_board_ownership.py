"""Board input ownership with fake connections and private temporary SQLite."""
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
import io
import json
import os
from pathlib import Path
from queue import Queue
import tempfile
import threading
import time
import sys
import unittest
from unittest import mock
from urllib.error import HTTPError
from urllib.request import Request

from decklab_core.actions import DeviceActions
from decklab_core.board_ownership import ownership_for
from decklab_core.device import Device
from decklab_core.devices import Manager
from decklab_core.storage import Store
from decklab_core.transactions import TransactionError
from test_integration_client import MemoryHTTP


class ObservedRegistry:
    def __init__(self, lock, maintenance):
        self.lock, self.maintenance = lock, maintenance
        self.waiting = threading.Event()
        self.thread = None
        self.probe_owned_maintenance = False
        self.wait_owned_maintenance = False

    def acquire(self, *args, **kwargs):
        if threading.get_ident() == self.thread and not self.waiting.is_set():
            if kwargs.get('blocking') is False:
                self.probe_owned_maintenance = self.maintenance._is_owned()
            elif self.probe_owned_maintenance:
                self.wait_owned_maintenance = self.maintenance._is_owned()
                self.waiting.set()
        return self.lock.acquire(*args, **kwargs)

    def __enter__(self):
        return self.acquire()

    def __exit__(self, *_):
        self.lock.release()

    def __getattr__(self, name):
        return getattr(self.lock, name)


class RecontendedRegistry(ObservedRegistry):
    def __init__(self, lock, maintenance):
        super().__init__(lock, maintenance)
        self.probes = []
        self.waits = Queue()
        self.first_wait_finished = threading.Event()
        self.retry = threading.Event()

    def acquire(self, *args, **kwargs):
        if threading.get_ident() == self.thread:
            owns_maintenance = self.maintenance._is_owned()
            if kwargs.get('blocking') is False:
                self.probes.append(owns_maintenance)
            else:
                self.waits.put(owns_maintenance)
        return self.lock.acquire(*args, **kwargs)

    def __exit__(self, *_):
        self.lock.release()
        if threading.get_ident() == self.thread and not self.first_wait_finished.is_set():
            self.first_wait_finished.set()
            if not self.retry.wait(3):
                raise AssertionError('test did not resume the registry retry')


class BoardOwnershipTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        logs = mock.patch('decklab_core.device.LOG_ROOT', directory.name)
        logs.start()
        self.addCleanup(logs.stop)
        self.path = str(Path(directory.name) / 'registry.sqlite3')
        self.store = Store(self.path)
        self.addCleanup(self.store.close)
        for serial in ('BOARD-A', 'BOARD-B'):
            self.store.bind({'serial': serial, 'serial_source': 'eeprom-onie'}, '', '', serial.lower())
        self.manager = Manager(self.store)
        self.addCleanup(self.manager.close)
        self.device = self.manager.resolve('board-a')
        if sys.platform == 'win32':
            self.device.fd = mock.Mock(spec=['close', 'write'])
            self.device.fd.write.side_effect = len
        else:
            self.device.fd = 98765
        self.device.present = True
        self.owner = ownership_for(self.manager)
        self.actions = DeviceActions(self.manager)

    @contextmanager
    def serial_writer(self, *, before_posix_write=None, on_write=None):
        """Record bytes at the transport boundary on both operating systems."""
        write = mock.Mock(side_effect=on_write or len)
        if sys.platform == 'win32':
            with mock.patch.object(self.device.fd, 'write', write):
                yield write
            return

        def write_fd(_path, text, *, identity, cancel):
            # write_serial checks cancellation after verifying the write-only fd.
            if before_posix_write is not None:
                before_posix_write()
            if cancel.is_set():
                return False, 'terminal stopped before writing'
            data = text.encode('utf-8', 'replace')
            return write(data) == len(data), ''

        with mock.patch('decklab_core.device.write_serial', side_effect=write_fd):
            yield write

    def claim(self, actor='platform', serial='BOARD-A'):
        return self.owner.claim(serial, actor)['execution_lease']

    def expire(self):
        with self.store.lock, self.store.db:
            self.store.db.execute('UPDATE board_input_owners SET expires=0')

    def send_via_handler(self, registry, proof=None, *, expected_connection=True, action='session-send'):
        if registry is not None:
            registry.thread = threading.get_ident()
        http = MemoryHTTP(self.manager)
        http.actor = 'web'
        payload = {'key': self.device.key, 'serial': self.device.serial,
                   'sid': 'serial', 'client_id': 'terminal-fixture', 'data': 'echo fixture\r'}
        if expected_connection:
            payload['connection_id'] = self.device.connection_id
        if proof is not None:
            payload['execution_lease'] = proof
        request = Request('http://fixture.invalid/api/' + action, json.dumps(payload).encode(), method='POST')
        try:
            result = http(request)
        except HTTPError as error:
            return error.code, json.load(error.fp)
        return 200, json.load(result)

    def test_uart_preflight_waiting_for_registry_lets_another_board_finish(self):
        self.assert_uart_preflight_waiting_for_registry_lets_another_board_finish(expected_connection=True)

    def test_browser_uart_preflight_waiting_for_registry_lets_another_board_finish(self):
        self.assert_uart_preflight_waiting_for_registry_lets_another_board_finish(expected_connection=False)

    def assert_uart_preflight_waiting_for_registry_lets_another_board_finish(self, *, expected_connection):
        maintenance = self.owner.maintenance
        committed, finish = threading.Event(), threading.Event()
        registry = ObservedRegistry(self.store.lock, maintenance._lock)

        def commit_and_finish():
            with maintenance.operation('BOARD-B'):
                self.store.record_session_input('BOARD-B', 'serial', 'web', ['echo durable'])
                committed.set()
                self.assertTrue(finish.wait(3))

        with (ThreadPoolExecutor(max_workers=2) as callers, mock.patch.object(self.store, 'lock', registry),
              mock.patch.object(self.device, '_write', return_value=(True, '')) as write):
            other = callers.submit(commit_and_finish)
            try:
                self.assertTrue(committed.wait(2))
                with self.store.lock:
                    pending = callers.submit(self.send_via_handler, registry, expected_connection=expected_connection)
                    self.assertTrue(registry.waiting.wait(2))
                    self.assertFalse(registry.wait_owned_maintenance)
                    finish.set()
                    other.result(2)
                    write.assert_not_called()
            finally:
                finish.set()
            self.assertEqual(pending.result(2)[0], 200)
        write.assert_called_once_with('echo fixture\r')
        for serial in ('BOARD-A', 'BOARD-B'):
            self.assertEqual([row['action'] for row in self.store.events(serial)], ['session-send'])

    def test_browser_uart_preflight_observes_lease_claimed_during_registry_wait(self):
        registry = ObservedRegistry(self.store.lock, self.owner.maintenance._lock)
        with (ThreadPoolExecutor(max_workers=1) as callers, mock.patch.object(self.store, 'lock', registry),
              mock.patch.object(self.device, '_write') as write):
            with self.store.lock:
                pending = callers.submit(self.send_via_handler, registry, expected_connection=False)
                self.assertTrue(registry.waiting.wait(2))
                self.assertFalse(registry.wait_owned_maintenance)
                self.claim()
            status, denied = pending.result(2)
        self.assertEqual((status, denied['code']), (423, 'input-owned'))
        write.assert_not_called()
        self.assertNotIn('session-send', [row['action'] for row in self.store.events('BOARD-A')])

    def test_other_terminal_inputs_use_regular_ownership_check(self):
        for sid, actor, status in (('ssh-fixture', 'web', 404), ('adb-fixture', 'web', 404),
                                   ('serial', 'agent-fixture', 200)):
            with self.subTest(sid=sid, actor=actor), \
                    mock.patch.object(self.owner, 'check', wraps=self.owner.check) as check, \
                    mock.patch.object(self.device, '_write', return_value=(True, '')):
                http = MemoryHTTP(self.manager)
                http.actor = actor
                request = Request('http://fixture.invalid/api/session-send',
                                  json.dumps({'key': self.device.key, 'serial': self.device.serial, 'sid': sid,
                                              'actor': actor, 'client_id': 'terminal-fixture', 'data': 'echo fixture\r'
                                              }).encode(), method='POST')
                if status == 200:
                    self.assertTrue(json.load(http(request))['ok'])
                else:
                    with self.assertRaises(HTTPError) as denied:
                        http(request)
                    self.assertEqual(denied.exception.code, status)
                client = 'terminal-fixture' if actor == 'web' else ''
                self.assertEqual(check.call_args_list[0], mock.call(self.device.serial, actor, client))
                self.assertTrue(all(not call.kwargs.get('registry_wait_outside_maintenance')
                                    for call in check.call_args_list))

    def test_web_serial_transaction_rechecks_expired_owner_after_registry_wait(self):
        self.assert_web_serial_rechecks_expired_owner(check_before_lease=True)

    def test_web_serial_prewrite_rechecks_expired_owner_after_registry_wait(self):
        self.assert_web_serial_rechecks_expired_owner(check_before_lease=False)

    def test_repeated_web_serial_registry_collision_leaves_maintenance_available(self):
        serial, client = self.device.serial, 'terminal-fixture'
        proof = self.owner.claim(serial, 'web', client)['execution_lease']
        transactions, maintenance = self.device.transactions, self.owner.maintenance
        registry = RecontendedRegistry(self.store.lock, maintenance._lock)
        entered, write_ready = threading.Event(), threading.Event()
        other_entered, other_finish = threading.Event(), threading.Event()

        def run():
            with self.owner.scope('web', client, proof), transactions.begin('input', 5, 'web', client_id=client):
                registry.thread = threading.get_ident()
                entered.set()
                self.assertTrue(write_ready.wait(3))
                return self.device._write('echo fixture\r')

        def unrelated_operation():
            with maintenance.operation('BOARD-B'):
                other_entered.set()
                self.assertTrue(other_finish.wait(3))

        with (ThreadPoolExecutor(max_workers=2) as callers, mock.patch.object(self.store, 'lock', registry),
              self.serial_writer() as write):
            other = callers.submit(unrelated_operation)
            pending = callers.submit(run)
            try:
                self.assertTrue(other_entered.wait(2))
                self.assertTrue(entered.wait(2))
                with registry.lock:
                    write_ready.set()
                    self.assertFalse(registry.waits.get(timeout=2))
                self.assertTrue(registry.first_wait_finished.wait(2))
                with registry.lock:
                    registry.retry.set()
                    self.assertFalse(registry.waits.get(timeout=2))
                    other_finish.set()
                    other.result(2)
                    self.assertEqual(maintenance._active, {'board:' + serial: 1})
                    self.expire()
            finally:
                write_ready.set()
                registry.retry.set()
                other_finish.set()
            with self.assertRaises(TransactionError) as denied:
                pending.result(2)
            self.assertEqual(denied.exception.code, 'lease-recovery')
            self.assertEqual(registry.probes, [True, True, True])
            write.assert_not_called()
        self.assertFalse(maintenance._active)
        self.assertEqual(self.owner.current(serial)['state'], 'recovery')

    def test_web_serial_admission_wait_leaves_another_board_free_to_finish(self):
        for action in ('send', 'session-send'):
            with self.subTest(action=action):
                self.assert_serial_admission_during_registry_write(action)

    def assert_serial_admission_during_registry_write(self, action, *, expire=False, reconnect=False):
        maintenance = self.owner.maintenance
        registry = RecontendedRegistry(self.store.lock, maintenance._lock)
        registry.retry.set()
        before_admission, proceed = threading.Event(), threading.Event()
        other_admitted, finish_other = threading.Event(), threading.Event()
        other_can_finish = Queue()
        operation = maintenance.operation
        proof = self.owner.claim(self.device.serial, 'web', 'terminal-fixture')['execution_lease'] if expire else None

        def intercept(serial, *args, **kwargs):
            if serial == self.device.serial and not before_admission.is_set():
                before_admission.set()
                self.assertTrue(proceed.wait(3))
                registry.thread = threading.get_ident()
            return operation(serial, *args, **kwargs)

        def enter_other():
            with maintenance.operation('BOARD-B'):
                self.store.record_session_input('BOARD-B', 'serial', 'web', ['echo durable'])
                other_admitted.set()
                self.assertTrue(finish_other.wait(3))
                acquired = maintenance._lock.acquire(blocking=False)
                other_can_finish.put(acquired)
                if acquired:
                    maintenance._lock.release()

        with (ThreadPoolExecutor(max_workers=2) as callers, mock.patch.object(self.store, 'lock', registry),
              mock.patch.object(maintenance, 'operation', side_effect=intercept),
              self.serial_writer() as write):
            other = callers.submit(enter_other)
            try:
                self.assertTrue(other_admitted.wait(2))
                pending = callers.submit(self.send_via_handler, None, proof, expected_connection=reconnect, action=action)
                self.assertTrue(before_admission.wait(2))
                with registry.lock:
                    proceed.set()
                    gate_held = registry.waits.get(timeout=2)
                    finish_other.set()
                    self.assertTrue(other_can_finish.get(timeout=2), 'unrelated board cannot finish during admission')
                    self.assertFalse(gate_held)
                    other.result(2)
                    self.assertFalse(maintenance._active)
                    if expire:
                        self.expire()
                    if reconnect:
                        self.device.connection_id = 'new-fixture-attachment'
                    write.assert_not_called()
            finally:
                proceed.set()
                finish_other.set()
            status, result = pending.result(2)
            if expire:
                self.assertEqual((status, result['code']), (423, 'lease-recovery'))
                write.assert_not_called()
            elif reconnect:
                self.assertEqual((status, result['code']), (409, 'stale'))
                self.assertIn('连接已变化', result['error'])
                write.assert_not_called()
            else:
                self.assertEqual(status, 200)
                self.assertTrue(result['ok'])
                write.assert_called_once_with(b'echo fixture\r')
                self.assertEqual(self.store.events(self.device.serial)[0]['action'], action)
        self.assertFalse(maintenance._active)

    def test_web_serial_admission_rechecks_expired_lease_before_writing(self):
        self.assert_serial_admission_during_registry_write('session-send', expire=True)
        self.assertEqual(self.owner.current(self.device.serial)['state'], 'recovery')
        self.assertNotIn('session-send', [row['action'] for row in self.store.events(self.device.serial)])

    def test_pinned_web_serial_admission_rechecks_a_competing_claim(self):
        self.assert_web_serial_admission_rechecks_a_competing_claim(expected_connection=True)

    def test_browser_serial_admission_rechecks_a_competing_claim(self):
        self.assert_web_serial_admission_rechecks_a_competing_claim(expected_connection=False)

    def assert_web_serial_admission_rechecks_a_competing_claim(self, *, expected_connection):
        maintenance = self.owner.maintenance
        original = maintenance.operation
        entered, proceed = threading.Event(), threading.Event()

        def wait_before_admission(serial, *args, **kwargs):
            entered.set()
            self.assertTrue(proceed.wait(3))
            return original(serial, *args, **kwargs)

        with (ThreadPoolExecutor(max_workers=1) as callers,
              mock.patch.object(self.owner, 'check', wraps=self.owner.check) as owner_check,
              mock.patch.object(maintenance, 'operation', wait_before_admission),
              self.serial_writer() as write):
            pending = callers.submit(self.send_via_handler, None, expected_connection=expected_connection)
            try:
                self.assertTrue(entered.wait(2))
                # Initial attachment checks do not read the registry.
                owner_check.assert_not_called()
                self.claim(actor='another-controller')
                write.assert_not_called()
            finally:
                proceed.set()
            status, denied = pending.result(2)
            self.assertEqual((status, denied['code']), (423, 'input-owned'))
            write.assert_not_called()
        self.assertFalse(maintenance._active)
        self.assertNotIn('session-send', [row['action'] for row in self.store.events(self.device.serial)])

    def test_nested_browser_serial_send_checks_owner_before_dispatch(self):
        serial, client = self.device.serial, 'terminal-fixture'
        proof = self.owner.claim(serial, 'web', client)['execution_lease']
        with (self.owner.scope('web', client, proof), self.owner.maintenance.operation(serial),
              mock.patch.object(self.device.transactions, 'check_owner', wraps=self.device.transactions.check_owner) as check,
              self.serial_writer() as write):
            self.expire()
            status, denied = self.send_via_handler(None, proof, expected_connection=False)
            check.assert_called_once()
            self.assertEqual((status, denied['code']), (423, 'lease-recovery'))
            write.assert_not_called()
        self.assertEqual(self.owner.current(serial)['state'], 'recovery')
        self.assertNotIn('session-send', [row['action'] for row in self.store.events(serial)])

    def test_pinned_web_serial_action_entry_wait_leaves_another_board_free(self):
        self.assert_serial_owner_wait_leaves_another_board_free(DeviceActions, 'execute', True)

    def test_pinned_web_serial_dispatch_wait_leaves_another_board_free(self):
        self.assert_serial_owner_wait_leaves_another_board_free(self.device.transactions, 'check_owner', True)

    def test_browser_serial_dispatch_wait_leaves_another_board_free(self):
        self.assert_serial_owner_wait_leaves_another_board_free(self.device.transactions, 'check_owner', False)

    def assert_serial_owner_wait_leaves_another_board_free(self, target, method, expected_connection):
        serial, client = self.device.serial, 'terminal-fixture'
        proof = self.owner.claim(serial, 'web', client)['execution_lease']
        maintenance = self.owner.maintenance
        registry = RecontendedRegistry(self.store.lock, maintenance._lock)
        registry.retry.set()
        original = getattr(target, method)
        entered, proceed = threading.Event(), threading.Event()
        other_entered, finish_other = threading.Event(), threading.Event()
        other_can_finish = Queue()

        def intercept(*args, **kwargs):
            if not entered.is_set():
                registry.thread = threading.get_ident()
                entered.set()
                self.assertTrue(proceed.wait(3))
            return original(*args, **kwargs)

        def enter_other():
            with maintenance.operation('BOARD-B'):
                self.store.record_session_input('BOARD-B', 'serial', 'web', ['echo durable'])
                other_entered.set()
                self.assertTrue(finish_other.wait(3))
                acquired = maintenance._lock.acquire(blocking=False)
                other_can_finish.put(acquired)
                if acquired:
                    maintenance._lock.release()

        with (ThreadPoolExecutor(max_workers=2) as callers, mock.patch.object(self.store, 'lock', registry),
              mock.patch.object(target, method, intercept), self.serial_writer() as write):
            other = callers.submit(enter_other)
            try:
                self.assertTrue(other_entered.wait(2))
                pending = callers.submit(self.send_via_handler, None, proof, expected_connection=expected_connection)
                self.assertTrue(entered.wait(2))
                with registry.lock:
                    proceed.set()
                    gate_held = registry.waits.get(timeout=2)
                    finish_other.set()
                    self.assertTrue(other_can_finish.get(timeout=2), 'unrelated board cannot finish during ownership check')
                    self.assertFalse(gate_held)
                    other.result(2)
                    self.expire()
                status, denied = pending.result(2)
                self.assertEqual((status, denied['code']), (423, 'lease-recovery'))
                write.assert_not_called()
            finally:
                proceed.set()
                finish_other.set()
        self.assertEqual(self.owner.current(serial)['state'], 'recovery')
        self.assertFalse(maintenance._active)
        self.assertNotIn('session-send', [row['action'] for row in self.store.events(serial)])
        self.assertEqual([row['action'] for row in self.store.events('BOARD-B')], ['session-send'])

    def test_web_serial_admission_rechecks_the_pinned_attachment(self):
        self.assert_serial_admission_during_registry_write('session-send', reconnect=True)
        self.assertNotIn('session-send', [row['action'] for row in self.store.events(self.device.serial)])

    def test_unleased_web_reuses_admission_until_the_verified_fd_write(self):
        maintenance = self.owner.maintenance
        serial = self.device.serial
        registry_check = maintenance.check

        def verify_admission():
            self.assertTrue(maintenance.admitted_web_serial(serial, 'terminal-fixture'))
            with self.assertRaises(TransactionError) as busy:
                self.owner.claim(serial, 'fleet/fixture')
            self.assertEqual(busy.exception.code, 'busy')

        def before_posix_write():
            self.assertEqual(check.call_count, 1)
            verify_admission()

        def on_write(data):
            self.assertEqual(check.call_count, 2)
            if sys.platform == 'win32':
                verify_admission()
            return len(data)

        with (mock.patch.object(maintenance, 'check', wraps=registry_check) as check,
              self.serial_writer(before_posix_write=before_posix_write, on_write=on_write) as write):
            status, result = self.send_via_handler(None)
        self.assertEqual(status, 200, result)
        self.assertTrue(result['ok'])
        self.assertEqual(check.call_count, 2)
        write.assert_called_once_with(b'echo fixture\r')
        self.assertFalse(maintenance.admitted_web_serial(serial, 'terminal-fixture'))
        self.assertTrue(any(row['action'] == 'session-send' for row in self.store.events(serial)))

    def test_unleased_web_final_write_rechecks_durable_authority(self):
        maintenance = self.owner.maintenance
        original = maintenance.check
        def check_registry(serial, **options):
            if check.call_count > 1:
                raise TransactionError('input-owned', 'fixture revoked', 423)
            return original(serial, **options)

        with (mock.patch.object(maintenance, 'check', side_effect=check_registry) as check,
              self.serial_writer() as write):
            status, result = self.send_via_handler(None)
        self.assertEqual(status, 503, result)
        self.assertEqual(check.call_count, 2)
        write.assert_not_called()
        self.assertFalse(any(row['action'] == 'session-send' for row in self.store.events(self.device.serial)))

    def test_only_explicit_web_serial_input_uses_registry_contention_admission(self):
        maintenance = self.owner.maintenance
        for action, actor, sid in (('probe', 'web', 'serial'), ('send', 'agent-fixture', 'serial'),
                                   ('session-send', 'web', 'adb-missing'), ('session-send', 'web', 'ssh-missing'),
                                   ('session-send', 'web', None), ('session-send', 'agent-fixture', 'serial')):
            with (self.subTest(action=action, actor=actor, sid=sid),
                  mock.patch.object(maintenance, 'operation', wraps=maintenance.operation) as operation,
                  self.serial_writer()):
                self.actions.execute(action, {'sid': sid, 'actor': 'web', 'data': 'echo fixture\r'}, self.device, actor)
                self.assertTrue(operation.call_args_list)
                self.assertTrue(all(not call.kwargs.get('web_serial_input') for call in operation.call_args_list))

    def assert_web_serial_rechecks_expired_owner(self, *, check_before_lease):
        serial, client = self.device.serial, 'terminal-fixture'
        proof = self.owner.claim(serial, 'web', client)['execution_lease']
        transactions, maintenance = self.device.transactions, self.owner.maintenance
        registry = ObservedRegistry(self.store.lock, maintenance._lock)
        reached, proceed = threading.Event(), threading.Event()
        original_context = transactions.check_context

        def pause():
            reached.set()
            self.assertTrue(proceed.wait(3))

        def check_context(*args, **kwargs):
            if check_before_lease:
                pause()
            return original_context(*args, **kwargs)

        def run():
            registry.thread = threading.get_ident()
            with self.owner.scope('web', client, proof), transactions.begin('input', 5, 'web', client_id=client):
                if not check_before_lease:
                    pause()
                return self.device._write('echo fixture\r')

        with (ThreadPoolExecutor(max_workers=1) as callers, mock.patch.object(self.store, 'lock', registry),
              mock.patch.object(transactions, 'check_context', side_effect=check_context),
              self.serial_writer() as write):
            pending = callers.submit(run)
            try:
                self.assertTrue(reached.wait(2))
                with self.store.lock:
                    proceed.set()
                    self.assertTrue(registry.waiting.wait(2))
                    self.assertFalse(registry.wait_owned_maintenance)
                    self.assertEqual(maintenance._active.get('board:' + serial), 1)
                    with self.assertRaises(TransactionError) as still_active:
                        self.owner.release(serial, 'web', client, proof)
                    self.assertEqual(still_active.exception.code, 'busy')
                    self.expire()
            finally:
                proceed.set()
            with self.assertRaises(TransactionError) as denied:
                pending.result(2)
            self.assertEqual(denied.exception.code, 'lease-recovery')
            write.assert_not_called()
        self.assertFalse(maintenance._active)
        self.assertEqual(self.owner.current(serial)['state'], 'recovery')

    def test_web_noninput_console_lease_keeps_regular_owner_check(self):
        serial, client = self.device.serial, 'terminal-fixture'
        transactions = self.device.transactions
        proof = self.owner.claim(serial, 'web', client)['execution_lease']
        with (self.owner.scope('web', client, proof),
              mock.patch.object(self.owner, 'check', wraps=self.owner.check) as check,
              transactions.begin('identify', 5, 'web', client_id=client) as lease):
            lease.check()
        self.assertTrue(check.call_args_list)
        self.assertTrue(all(not call.kwargs.get('registry_wait_outside_maintenance')
                            for call in check.call_args_list))

    def test_uart_preflight_rechecks_expired_owner_after_registry_wait(self):
        proof = self.owner.claim('BOARD-A', 'web', 'terminal-fixture')['execution_lease']
        registry = ObservedRegistry(self.store.lock, self.owner.maintenance._lock)
        with (ThreadPoolExecutor(max_workers=1) as callers, mock.patch.object(self.store, 'lock', registry),
              mock.patch.object(self.device, '_write') as write):
            with self.store.lock:
                pending = callers.submit(self.send_via_handler, registry, proof)
                self.assertTrue(registry.waiting.wait(2))
                self.assertFalse(registry.wait_owned_maintenance)
                self.expire()
            status, denied = pending.result(2)
        self.assertEqual((status, denied['code']), (423, 'lease-recovery'))
        self.assertEqual(self.owner.current('BOARD-A')['state'], 'recovery')
        write.assert_not_called()
        self.assertNotIn('session-send', [row['action'] for row in self.store.events('BOARD-A')])

    def test_uart_preflight_rechecks_attachment_after_registry_wait(self):
        registry = ObservedRegistry(self.store.lock, self.owner.maintenance._lock)
        with (ThreadPoolExecutor(max_workers=1) as callers, mock.patch.object(self.store, 'lock', registry),
              mock.patch.object(self.device, '_write') as write):
            with self.store.lock:
                pending = callers.submit(self.send_via_handler, registry)
                self.assertTrue(registry.waiting.wait(2))
                self.assertFalse(registry.wait_owned_maintenance)
                self.device.connection_id = 'fixture-new-attachment'
            status, denied = pending.result(2)
        self.assertEqual((status, denied['code']), (409, 'stale'))
        write.assert_not_called()
        self.assertNotIn('session-send', [row['action'] for row in self.store.events('BOARD-A')])

    def test_default_shared_input_remains_and_board_proof_is_not_public(self):
        with mock.patch.object(self.device, '_write', return_value=(True, '')) as write:
            for actor in ('one', 'two'):
                self.assertEqual(self.actions.execute('send', {'data': 'x'}, self.device, actor).status, 200)
            proof = self.claim()
            public = self.owner.current('BOARD-A')
            self.assertNotIn(proof['token'], json.dumps(public))
            self.assertNotIn(proof['token'], str(self.store.db.execute('SELECT * FROM board_input_owners').fetchall()))
            self.assertEqual(self.actions.execute('send', {'data': 'x'}, self.device, 'platform').status, 423)
            self.assertEqual(self.actions.execute('send', {'data': 'x', 'execution_lease': proof}, self.device,
                                                  'platform').status, 200)
            denied = self.actions.execute('send', {'data': 'x', 'execution_lease': proof}, self.device, 'other')
            self.assertEqual(denied.status, 423)
            self.assertEqual(write.call_count, 3)

    def test_lease_worker_failure_does_not_write_or_clear_proof(self):
        proof = self.claim()
        with mock.patch.object(self.owner, 'native', Path('fixture-station-worker')), \
                mock.patch('decklab_core.board_ownership.decide_board_lease', side_effect=ConnectionError), \
                mock.patch.object(self.device, '_write') as write:
            denied = self.actions.execute('send', {'data': 'x', 'execution_lease': proof}, self.device,
                                          'platform')
            self.assertEqual(denied.status, 503)
            self.assertEqual(denied.payload['code'], 'lease-worker-unavailable')
            with self.assertRaises(TransactionError):
                self.owner.release('BOARD-A', 'platform', '', proof)
            write.assert_not_called()
        self.assertEqual(self.owner.current('BOARD-A')['id'], proof['id'])

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_PRE_MAINTENANCE_GATEWAY'), 'set gateway without maintenance support')
    def test_old_worker_without_maintenance_capability_keeps_exclusive_scope(self):
        from decklab_core import adb_native, maintenance_policy
        gateway = Path(os.environ['DECKLAB_TEST_PRE_MAINTENANCE_GATEWAY']).resolve()
        scope = self.owner.maintenance
        with (mock.patch('decklab_core.native_binary.bundled_gateway', return_value=gateway),
              mock.patch.object(maintenance_policy, '_source_plan', wraps=maintenance_policy._source_plan) as source):
            self.assertFalse(adb_native._worker.supports_maintenance_gate(gateway))
            with scope.operation('BOARD-A', exclusive=True):
                self.assertEqual(scope._active, {'board:BOARD-A': 1})
            source.assert_called_once()
        self.assertFalse(scope._active)
        self.assertFalse(scope._exclusive)

    def test_malformed_maintenance_capability_does_not_enter_exclusive_scope(self):
        from decklab_core import adb_native
        worker = adb_native.StationAdbWorker()
        self.addCleanup(worker.close)
        process = mock.Mock()
        process.poll.return_value = None
        process.stdout = io.BytesIO(json.dumps({'version': 1, 'port': 1, 'key': 'a' * 64,
            'maintenance_gate': 'true'}).encode() + b'\n')
        scope = self.owner.maintenance
        with (mock.patch.object(adb_native, '_worker', worker),
              mock.patch('decklab_core.adb_native.subprocess.Popen', return_value=process),
              mock.patch('decklab_core.native_binary.bundled_gateway', return_value=Path('fixture-station-worker')),
              mock.patch('decklab_core.maintenance_policy._source_plan',
                         return_value={'code': 'allow', 'resources': ['board:BOARD-A']}) as source):
            with self.assertRaises(TransactionError) as denied:
                with scope.operation('BOARD-A', exclusive=True):
                    self.fail('entered exclusive scope without a valid capability')
            self.assertEqual((denied.exception.code, denied.exception.status), ('lease-worker-unavailable', 503))
            source.assert_not_called()
        self.assertFalse(scope._active)
        self.assertFalse(scope._exclusive)

    def test_read_only_checks_open_write_transaction_only_for_an_expired_owner(self):
        self.claim()
        statements = []
        self.store.db.set_trace_callback(statements.append)
        self.addCleanup(self.store.db.set_trace_callback, None)
        self.assertEqual(self.owner.current('BOARD-A')['state'], 'active')
        self.assertIsNone(self.owner.current('BOARD-B'))
        self.owner.check('BOARD-B')
        self.assertNotIn('BEGIN IMMEDIATE', statements)

        self.expire()
        statements.clear()
        self.assertEqual(self.owner.current('BOARD-A')['state'], 'recovery')
        self.assertIn('BEGIN IMMEDIATE', statements)
        with self.assertRaisesRegex(TransactionError, '等待恢复'):
            self.owner.check('BOARD-A')

    def test_serial_ownership_reuses_maintenance_check_for_the_same_principal(self):
        proof = self.owner.claim('BOARD-A', 'web', 'browser-one')['execution_lease']
        with self.owner.scope('web', 'browser-one', proof):
            with mock.patch.object(self.owner, 'check', wraps=self.owner.check) as check:
                self.device.transactions.check_owner('web', 'browser-one')
                check.assert_called_once_with('BOARD-A')
            with self.assertRaises(TransactionError):
                self.device.transactions.check_owner('web', 'browser-two')

    def test_live_ownership_snapshot_does_not_enter_the_maintenance_gate(self):
        proof = self.claim()
        with mock.patch.object(self.owner.maintenance, '_lock') as gate:
            self.assertIs(ownership_for(self.manager), self.owner)
            self.assertEqual(self.owner.current('BOARD-A')['id'], proof['id'])
            gate.__enter__.assert_not_called()

        self.expire()
        self.assertEqual(self.owner.current('BOARD-A')['state'], 'recovery')

    def test_platform_tracker_allows_execution_claim_and_fences_second_plan(self):
        from decklab_core.board_maintenance import maintenance_for
        from decklab_core.tasks import TaskError

        maintenance = maintenance_for(self.manager)
        task_store = self.manager.tasks.store
        with maintenance.team_plan_admission('BOARD-A') as resources:
            task_id = task_store.create_board('team-plan', 'web', '', 'BOARD-A', 'plan-request',
                                              'a' * 64, {}, resources, self.device.connection_id)
        self.assertEqual(task_store.get(task_id)['state'], 'queued')
        with self.assertRaises(TaskError):
            with maintenance.team_plan_admission('BOARD-A'):
                self.fail('two plans reserved the same board')
        proof = self.claim()
        with self.assertRaises(TransactionError):
            self.claim('other')
        self.owner.release('BOARD-A', 'platform', '', proof)
        self.assertIsNone(self.owner.current('BOARD-A'))

    def test_completed_titanx_plan_keeps_its_result_while_the_board_is_still_reserved(self):
        from decklab_core import team_run

        serial, connection = self.device.serial, self.device.connection_id
        mapping = {'code': 'TEST', 'device_id': 'edge:0'}
        row = {'code': 'TEST', 'deviceId': 'edge:0', 'decklabSerial': serial, 'decklabSlot': 0,
               'serial': 'usb:2-1', 'state': 'idle', 'project': 'K1'}
        info, proof = {}, {}

        def request(route, payload=None):
            if route == '/taskInfo/saveOrUpdate':
                info.update(payload['taskInfo'], id=23, status=0)
                return {'id': 23}
            if route == '/taskInfo/start?taskId=23':
                proof.update(self.claim())
                info['status'] = 2
                return None
            return {
                '/deviceBoard/listVO': {'list': [row], 'total': 1},
                '/userInfo/detail': {'id': 1},
                '/taskInfo/23': info,
                '/taskInfo/taskDevice/list/23': [{'deviceId': 'TEST'}],
                '/taskInfo/taskCase/list/23': [{'id': 42, 'caseId': 5, 'times': 1}],
                '/taskInfo/listJob/page': {'list': [{'id': 'job-23', 'taskId': 23, 'deviceId': 'TEST'}], 'total': 1},
                '/task/record/job/job-23': [{'jobId': 'job-23', 'taskCaseId': 42, 'index': 1, 'status': 1}],
            }[route]

        platform = mock.Mock()
        platform.request.side_effect = request
        platform.browse.return_value = {'case': {'name': 'Read-only test', 'runnable': True, 'reviewed': True, 'automated': True}}
        binding = {'serial': serial, 'connection_id': connection, 'usb_port': '2-1'}
        with mock.patch.object(team_run.TeamCases, 'configured', return_value=platform), \
                mock.patch.object(team_run, 'board_mapping', return_value=mapping), \
                mock.patch.object(team_run, 'adb_binding', return_value=binding):
            task = team_run.start(self.manager, self.device, {
                'source': 'titanx', 'serial': serial, 'connection_id': connection, 'case': 5,
                'rounds': 1, 'request_id': 'handoff-observation',
            }, 'web')
            tasks = self.manager.tasks
            with tasks._lock:
                worker = tasks._active.get(task['id'])
            if worker is not None:
                worker[1].join(5)
            task = tasks.store.get(task['id'])

        self.assertEqual((task['state'], task['outcome']), ('completed', 'acknowledged'), task['error'])
        self.assertEqual([(r['round'], r['status'], r['job_id']) for r in task['result']['recent_rounds']], [(1, 'passed', 'job-23')])
        self.assertEqual(self.owner.current(serial)['id'], proof['id'])
        with self.assertRaises(TransactionError), self.owner.maintenance.admission(serial, actor='web'):
            self.fail('maintenance must wait for the execution lease to be released')
        with mock.patch.object(self.device, '_write', return_value=(True, '')) as write:
            self.assertEqual(self.actions.execute('send', {'data': 'debug'}, self.device, 'web').status, 423)
            write.assert_not_called()
            self.owner.release(serial, 'platform', '', proof)
            with self.owner.maintenance.admission(serial, actor='web') as resources:
                self.assertEqual(resources, ['board:' + serial])
            self.assertEqual(self.actions.execute('send', {'data': 'debug'}, self.device, 'web').status, 200)
            write.assert_called_once()

    def test_concurrent_claims_have_one_winner(self):
        gate = threading.Barrier(3)
        results = []
        def run(actor):
            gate.wait()
            try:
                results.append(self.owner.claim('BOARD-A', actor))
            except TransactionError as error:
                results.append(error.status)
        threads = [threading.Thread(target=run, args=(actor,)) for actor in ('a', 'b')]
        for thread in threads:
            thread.start()
        gate.wait()
        for thread in threads:
            thread.join(2)
            self.assertFalse(thread.is_alive())
        self.assertEqual(sum(isinstance(value, dict) for value in results), 1)
        self.assertIn(423, results)

    def test_board_ownership_survives_uart_reenumeration_and_other_board_is_free(self):
        proof = self.claim()
        old = self.device
        old.present = False
        new = Device('new-uart', '', manager=self.manager, board=old.board)
        self.addCleanup(new.close_log)
        self.addCleanup(new.terminal.screen.close)
        old.board.attach(new)
        with self.assertRaises(TransactionError):
            new.transactions.check_owner('other')
        with self.owner.scope('platform', proof=proof):
            new.transactions.check_owner('platform')
        self.assertEqual(self.owner.current('BOARD-A')['id'], proof['id'])
        self.owner.check('BOARD-B', 'other')

    def test_automatic_terminal_replies_do_not_bypass_board_ownership(self):
        with self.serial_writer() as write:
            self.assertTrue(self.device._protocol_reply('\x1b[2;1R', self.device.connection_id))
            self.claim()
            self.assertFalse(self.device._protocol_reply('\x1b[2;1R', self.device.connection_id))
            write.assert_called_once_with(b'\x1b[2;1R')

    def test_ssh_parser_replies_remain_passive_during_board_ownership(self):
        from decklab_core.session_base import SessionBase
        session = SessionBase('ssh-protocol', '127.0.0.1', 'fixture', str(Path(self.path).parent))
        self.addCleanup(session.close)
        session._board_device = self.device
        with mock.patch.object(session.terminal, 'feed', return_value=['\x1b[2;1R']), \
                mock.patch.object(session, 'write', return_value=True) as write:
            session._append(b'first response request')
            self.claim()
            session._append(b'second response request')
            self.assertEqual(write.call_count, 1)
            self.assertIn(b'second response request', bytes(session.buf))

    def test_expiry_fences_old_owner_and_requires_explicit_recovery(self):
        proof = self.claim()
        self.expire()
        with self.owner.scope('platform', proof=proof):
            with self.assertRaisesRegex(TransactionError, '恢复'):
                self.owner.check('BOARD-A')
        self.assertEqual(self.owner.current('BOARD-A')['state'], 'recovery')
        with self.assertRaises(TransactionError):
            self.owner.renew('BOARD-A', 'platform', '', proof)
        with self.assertRaises(TransactionError):
            self.owner.release('BOARD-A', 'platform', '', proof)
        self.owner.release('BOARD-A', 'platform', '', proof, stopped=True, reason='original operation checked')
        next_proof = self.claim('next')
        self.assertEqual(next_proof['generation'], proof['generation'] + 1)
        with self.owner.scope('platform', proof=proof):
            with self.assertRaises(TransactionError):
                self.owner.check('BOARD-A')

    def test_renew_and_release_check_secret_actor_and_web_client(self):
        response = self.owner.claim('BOARD-A', 'web', 'page-a')
        proof = response['execution_lease']
        for actor, client, token in [('other', '', proof), ('web', 'page-b', proof),
                ('web', 'page-a', dict(proof, token='x' * 43))]:
            with self.assertRaises(TransactionError):
                self.owner.renew('BOARD-A', actor, client, token)
        renewed = self.owner.renew('BOARD-A', 'web', 'page-a', proof, 600)
        self.assertGreater(renewed['input_owner']['expires'], response['input_owner']['expires'])
        self.owner.release('BOARD-A', 'web', 'page-a', proof)
        self.assertIsNone(self.owner.current('BOARD-A'))
        with self.owner.scope('web', 'page-a', proof):
            with self.assertRaises(TransactionError):
                self.owner.check('BOARD-A')

    def test_active_operation_blocks_release_and_human_recovery_fences_before_waiting(self):
        proof = self.claim()
        with self.owner.scope('platform', proof=proof):
            with self.owner.maintenance.operation('BOARD-A'):
                with self.assertRaises(TransactionError):
                    self.owner.release('BOARD-A', 'platform', '', proof)
                with self.assertRaises(TransactionError):
                    self.owner.recover('BOARD-A', 'web', proof['generation'], stopped=True, reason='take over')
                self.assertEqual(self.owner.current('BOARD-A')['state'], 'recovery')
                with self.assertRaises(TransactionError):
                    self.owner.check('BOARD-A')
        self.owner.recover('BOARD-A', 'web', proof['generation'], stopped=True, reason='stopped and checked')

    def test_background_worker_keeps_proof_and_expired_worker_cannot_write(self):
        proof = self.claim()
        entered, proceed = threading.Event(), threading.Event()
        checks = []
        def run(context):
            context.issued()
            checks.append('entered')
            entered.set()
            proceed.wait(2)
            context.check()
            checks.append('wrote')
            return {'ok': True}
        with self.owner.scope('platform', proof=proof):
            task = self.manager.tasks.start('identify', 'platform', '',
                [{'serial': 'BOARD-A', 'connection_id': self.device.connection_id}], run)
        self.assertTrue(entered.wait(2))
        self.expire()
        proceed.set()
        deadline = time.monotonic() + 2
        while time.monotonic() < deadline:
            result = self.manager.tasks.store.get(task['id'])
            if result['state'] not in ('queued', 'running'):
                break
            time.sleep(.01)
        self.assertEqual(checks, ['entered'])
        self.assertEqual(result['outcome'], 'unknown')
        self.assertEqual(self.owner.current('BOARD-A')['state'], 'recovery')

    def test_restart_keeps_recovery_and_does_not_renew_old_proof(self):
        proof = self.claim()
        from decklab_core.board_ownership import BoardInputOwnership
        restarted = BoardInputOwnership(self.owner.maintenance)
        self.assertEqual(restarted.current('BOARD-A')['state'], 'recovery')
        with self.assertRaises(TransactionError):
            restarted.renew('BOARD-A', 'platform', '', proof)

    def test_atomic_claim_does_not_interrupt_existing_connection_owner(self):
        self.device.transactions.claim('other')
        with self.assertRaises(TransactionError):
            self.claim()
        self.assertIsNone(self.owner.current('BOARD-A'))

    def test_ownership_reads_do_not_commit_the_enclosing_task_transaction(self):
        with self.store.lock:
            self.store.db.execute('BEGIN IMMEDIATE')
            self.store.db.execute('INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,?,?)',
                                  ('BOARD-A', time.time(), 'test', 'must-rollback', ''))
            self.owner.current('BOARD-A')
            self.owner.check('BOARD-A')
            self.assertTrue(self.store.db.in_transaction)
            self.store.db.rollback()
        self.assertFalse(self.store.db.execute("SELECT 1 FROM events WHERE action='must-rollback'").fetchone())

    def test_late_recovery_cannot_release_a_replacement_owner(self):
        from contextlib import contextmanager
        proof = self.claim()
        original = self.owner._transaction
        replacement, injected = {}, False
        @contextmanager
        def interleaved_transaction():
            nonlocal injected
            with original():
                yield
            if not injected:
                injected = True
                self.owner.release('BOARD-A', 'platform', '', proof, stopped=True, reason='checked by another request')
                replacement.update(self.claim('replacement'))
        with mock.patch.object(self.owner, '_transaction', side_effect=interleaved_transaction):
            with self.assertRaisesRegex(TransactionError, '已变化'):
                self.owner.recover('BOARD-A', 'web', proof['generation'], stopped=True, reason='late recovery')
        current = self.owner.current('BOARD-A')
        self.assertEqual((current['id'], current['state']), (replacement['id'], 'active'))

    def test_hardware_recovery_preserves_failure_and_only_releases_observed_task(self):
        tasks = self.manager.tasks.store
        task_id = tasks.create('hardware-reset', 'platform', '',
                               [{'serial': 'BOARD-A', 'connection_id': self.device.connection_id}])
        tasks.retain_cleanup_failure(task_id, 'BOARD-A')
        tasks.update(task_id, state='failed', error='helper cleanup was not confirmed', outcome='unknown')
        task = tasks.get(task_id)
        self.assertFalse(self.manager.tasks.actor_stopped('platform'))
        maintenance = self.owner.maintenance
        for actor, revision, stopped in [('platform', task['updated'], True),
                ('web', task['updated'] - 1, True), ('web', task['updated'], False)]:
            from decklab_core.tasks import TaskError
            with self.assertRaises(TaskError):
                maintenance.recover_operation(task_id, actor, revision, stopped, 'original process checked')
        result = maintenance.recover_operation(task_id, 'web', task['updated'], True, 'original process checked')
        self.assertEqual((result['state'], result['outcome']), ('failed', 'unknown'))
        self.assertIs(result['result']['cleanup_confirmed'], False)
        self.assertTrue(result['result']['recovery_confirmation']['confirmed_stopped'])
        self.assertEqual(maintenance.holds('BOARD-A'), [])
        self.assertTrue(self.manager.tasks.actor_stopped('platform'))
        repeated = maintenance.recover_operation(task_id, 'web', task['updated'], True, 'original process checked')
        self.assertEqual(result['updated'], repeated['updated'])


if __name__ == '__main__':
    unittest.main()

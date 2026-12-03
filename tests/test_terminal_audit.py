"""Board input audits stay durable, scoped and independent of other writers."""
from concurrent.futures import ThreadPoolExecutor
from contextlib import closing
import json
import os
from pathlib import Path
import sqlite3
import tempfile
import threading
import unittest
from unittest import mock

from decklab_core.actions import DeviceActions
from decklab_core.agent_grants import AgentGrantStore
from decklab_core.devices import Manager
from decklab_core.schema import (SchemaError, TERMINAL_AUDIT_POLICY_TABLE, board_audit_bootstrapped,
                                 initialize)
from decklab_core.storage import Store
from decklab_core.tasks import RegistryUnavailable


class TerminalAuditTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.path = Path(directory.name) / 'registry.sqlite3'
        self.audits = self.path.parent / 'terminal-input-audits'
        with closing(self.open_store(enabled=False)) as store:
            store.bind({'serial': 'BOARD-A', 'serial_source': 'boot-marker',
                        'identity_status': 'provisional'}, '', '')
            store.bind({'serial': 'BOARD-B', 'serial_source': 'verified-manual'}, '', '')
            store.record_session_input('BOARD-A', 'serial', 'web', ['uname'] * 4)
            store.event('BOARD-A', 'web', 'session-takeover', 'serial')
        self.assertFalse(self.audits.exists())

    def open_store(self, enabled=True):
        with mock.patch.dict(os.environ, {'DECKLAB_TERMINAL_AUDIT_PER_BOARD': '1' if enabled else '0'}):
            return Store(self.path)

    def test_default_uses_reversible_schema_and_opt_in_takes_preupgrade_backup(self):
        with closing(self.open_store(enabled=False)) as store:
            self.assertEqual(store.db.execute('PRAGMA user_version').fetchone()[0], 16)
            self.assertIsNone(store.schema_backup)
            self.assertFalse(store.db.execute("SELECT 1 FROM sqlite_master WHERE name='terminal_audit_routes'").fetchone())
        with closing(self.open_store()) as enabled:
            self.assertEqual(enabled.db.execute('PRAGMA user_version').fetchone()[0], 17)
            self.assertTrue(Path(enabled.schema_backup).is_file())
            with closing(sqlite3.connect(enabled.schema_backup)) as backup:
                self.assertEqual(backup.execute('PRAGMA user_version').fetchone(), (16,))
                self.assertEqual(backup.execute('SELECT use_count FROM commands').fetchone(), (4,))
        with closing(self.open_store(enabled=False)) as reader:
            self.assertEqual(reader.db.execute('PRAGMA user_version').fetchone()[0], 17)
            self.assertEqual(reader.commands('BOARD-A')[0]['use_count'], 4)

    def test_opt_in_and_opt_out_keep_one_scoped_history(self):
        with closing(self.open_store()) as store:
            store.record_session_input('BOARD-A', 'adb1', 'agent', ['uname', 'pwd'])
            store.record_session_input('BOARD-B', 'ssh1', 'web', ['ls'])
            history = store.commands('BOARD-A', 1)
            self.assertEqual([(row['command'], row['use_count']) for row in history], [('uname', 5)])
            self.assertLess(history[0]['first_used'], history[0]['last_used'])
            audit = store.events('BOARD-A')[0]
            self.assertEqual((audit['actor'], audit['action'], audit['detail']),
                             ('agent', 'session-send', 'request: sid=adb1'))
            self.assertEqual(len(set(row['id'] for row in store.events('BOARD-A'))), 3)
            self.assertNotIn('pwd', str(audit))
            self.assertEqual([row['action'] for row in store.visible_events('BOARD-A')], ['session-takeover'])
            self.assertEqual(store.visible_event_count('BOARD-A'), 1)
            self.assertEqual(store.commands('BOARD-B')[0]['command'], 'ls')
            self.assertEqual(store.db.execute("SELECT COUNT(*) FROM events WHERE action='session-send'").fetchone()[0], 1)
        with closing(self.open_store(enabled=False)) as legacy_writer:
            legacy_writer.record_session_input('BOARD-A', 'serial', 'web', ['uname'])
            self.assertEqual(legacy_writer.commands('BOARD-A')[0]['use_count'], 6)
            self.assertEqual(legacy_writer.events('BOARD-A')[1]['audit_ref'], audit['audit_ref'])
        self.assertEqual(len(list(self.audits.glob('*.sqlite3'))), 2)

    def test_ordinary_board_audit_never_waits_for_another_boards_commit(self):
        with closing(self.open_store()) as store, ThreadPoolExecutor(max_workers=2) as workers:
            for serial in ('BOARD-A', 'BOARD-B'):
                store.record_session_input(serial, 'serial', 'web', [])
            key = store._terminal_audit_key('BOARD-A')
            db, _ = store._terminal_audit._writer(key)
            entered, released = threading.Event(), threading.Event()

            def hold(statement):
                if statement == 'COMMIT':
                    entered.set()
                    released.wait(4)

            db.set_trace_callback(hold)
            first = workers.submit(store.record_session_input, 'BOARD-A', 'serial', 'web', ['uname'])
            try:
                self.assertTrue(entered.wait(2))
                second = workers.submit(store.record_session_input, 'BOARD-B', 'serial', 'web', ['ls'])
                second.result(timeout=2)
                self.assertEqual(store.commands('BOARD-B')[0]['use_count'], 1)
                self.assertFalse(first.done())
            finally:
                released.set()
            first.result(timeout=2)

    def test_failed_transaction_publishes_neither_event_nor_command(self):
        with closing(self.open_store()) as store:
            key = store._terminal_audit_key('BOARD-A', create=True)
            db, _ = store._terminal_audit._writer(key)
            self.assertEqual(db.execute('PRAGMA synchronous').fetchone(), (2,))
            db.execute('CREATE TRIGGER fail_command BEFORE INSERT ON commands '
                       "BEGIN SELECT RAISE(ABORT, 'injected'); END")
            with self.assertRaises(sqlite3.IntegrityError):
                store.record_session_input('BOARD-A', 'serial', 'web', ['uname'])
            self.assertEqual(store.commands('BOARD-A')[0]['use_count'], 4)
            self.assertEqual(db.execute('SELECT COUNT(*) FROM input_audit').fetchone(), (0,))

    def test_verified_identity_change_keeps_audit_and_does_not_reuse_it_for_old_serial(self):
        with closing(self.open_store()) as store:
            store.record_session_input('BOARD-A', 'serial', 'web', ['uname'])
            key = store._terminal_audit_key('BOARD-A')
            store.promote_eeprom_identity('BOARD-A', {'serial': 'EEPROM-BOARD',
                'serial_source': 'eeprom-onie', 'identity_status': 'confirmed'}, '', '')
            self.assertEqual(store._terminal_audit_key('EEPROM-BOARD'), key)
            store.correct_serial('EEPROM-BOARD', 'VERIFIED-BOARD')
            self.assertEqual(store._terminal_audit_key('VERIFIED-BOARD'), key)
            store.bind({'serial': 'BOARD-A', 'serial_source': 'verified-manual'}, '', '')
            store.record_session_input('BOARD-A', 'adb1', 'agent', ['ls'])
            self.assertNotEqual(store._terminal_audit_key('BOARD-A'), key)
        with closing(self.open_store()) as store:
            self.assertEqual(store.commands('VERIFIED-BOARD')[0]['use_count'], 5)
            self.assertEqual([row['command'] for row in store.commands('BOARD-A')], ['ls'])
            self.assertEqual(store.db.execute('PRAGMA foreign_key_check').fetchall(), [])

    def test_missing_or_wrong_audit_is_never_silently_recreated(self):
        with closing(self.open_store()) as store:
            a = store._terminal_audit_key('BOARD-A', create=True)
            b = store._terminal_audit_key('BOARD-B', create=True)
        a_path = self.audits / (a + '.sqlite3')
        a_path.unlink()
        with closing(self.open_store()) as store:
            with self.assertRaises(sqlite3.OperationalError):
                store.record_session_input('BOARD-A', 'serial', 'web', ['uname'])
            with self.assertRaises(sqlite3.OperationalError):
                store.commands('BOARD-A')
            self.assertFalse(a_path.exists())
        (self.audits / (b + '.sqlite3')).replace(a_path)
        with closing(self.open_store()) as store, self.assertRaisesRegex(sqlite3.OperationalError, 'identity'):
            store.record_session_input('BOARD-A', 'serial', 'web', ['uname'])

    def test_initializing_an_audit_does_not_hold_the_registry(self):
        with closing(self.open_store()) as store, ThreadPoolExecutor(max_workers=2) as workers:
            store.record_session_input('BOARD-B', 'serial', 'web', ['ls'])
            entered, release = threading.Event(), threading.Event()
            provision = store._terminal_audit.provision

            def delay_first_audit():
                entered.set()
                if not release.wait(3):
                    raise RuntimeError('test did not release audit preparation')
                return provision()

            with mock.patch.object(store._terminal_audit, 'provision', side_effect=delay_first_audit):
                first = workers.submit(store.record_session_input, 'BOARD-A', 'serial', 'web', ['uname'])
                try:
                    self.assertTrue(entered.wait(2))
                    second = workers.submit(store.record_session_input, 'BOARD-B', 'serial', 'web', ['ls'])
                    second.result(2)
                    self.assertFalse(first.done())
                finally:
                    release.set()
                first.result(2)
            self.assertEqual(store.commands('BOARD-B')[0]['use_count'], 2)
            self.assertEqual(store.commands('BOARD-A')[0]['use_count'], 5)

    def test_initializing_an_audit_never_binds_a_reused_serial(self):
        with closing(self.open_store()) as store, ThreadPoolExecutor(max_workers=2) as workers:
            entered, release = threading.Event(), threading.Event()
            provision = store._terminal_audit.provision

            def delay_first_audit():
                entered.set()
                if not release.wait(3):
                    raise RuntimeError('test did not release audit preparation')
                return provision()

            with mock.patch.object(store._terminal_audit, 'provision', side_effect=delay_first_audit):
                original = workers.submit(store.prepare_session_input, 'BOARD-A')
                try:
                    self.assertTrue(entered.wait(2))
                    store.correct_serial('BOARD-A', 'VERIFIED-BOARD')
                    store.bind({'serial': 'BOARD-A', 'serial_source': 'verified-manual'}, '', '')
                finally:
                    release.set()
                with self.assertRaisesRegex(sqlite3.OperationalError, 'identity changed'):
                    original.result(2)
            self.assertIsNone(store._terminal_audit_key('BOARD-A'))
            self.assertIsNone(store._terminal_audit_key('VERIFIED-BOARD'))
            self.assertEqual(list(self.audits.glob('*.sqlite3')), [])
            self.assertEqual(store.commands('VERIFIED-BOARD')[0]['use_count'], 4)
            self.assertEqual(store.commands('BOARD-A'), [])

    def test_concurrent_first_audits_reuse_one_committed_route(self):
        with closing(self.open_store()) as store, ThreadPoolExecutor(max_workers=2) as workers:
            barrier = threading.Barrier(2, timeout=3)
            provision = store._terminal_audit.provision

            def prepare_together():
                barrier.wait()
                return provision()

            with mock.patch.object(store._terminal_audit, 'provision', side_effect=prepare_together):
                a = workers.submit(store.record_session_input, 'BOARD-B', 'serial', 'web', ['ls'])
                b = workers.submit(store.record_session_input, 'BOARD-B', 'serial', 'web', ['ls'])
                a.result(3)
                b.result(3)
            self.assertEqual(len(list(self.audits.glob('*.sqlite3'))), 1)
            self.assertEqual(store.commands('BOARD-B')[0]['use_count'], 2)
            self.assertEqual(len(store.events('BOARD-B')), 2)

    def action_fixture(self, store):
        logs = mock.patch('decklab_core.device.LOG_ROOT', str(self.path.parent))
        logs.start()
        self.addCleanup(logs.stop)
        manager = Manager(store)
        self.addCleanup(manager.close)
        device = manager.resolve(store.get('BOARD-A')['label'])
        device.fd, device.present = 98765, True
        payload = {'sid': 'serial', 'data': 'uname\r', 'client_id': 'fixture'}
        return DeviceActions(manager), device, payload

    def test_missing_shard_is_reported_before_serial_bytes_are_issued(self):
        store = self.open_store()
        self.addCleanup(store.close)
        key = store._terminal_audit_key('BOARD-A', create=True)
        path = self.audits / (key + '.sqlite3')
        path.unlink()
        actions, device, payload = self.action_fixture(store)
        with mock.patch.object(device, '_write', return_value=(True, '')) as write:
            result = actions.execute('session-send', payload, device)
        self.assertEqual((result.status, result.payload['code']), (503, 'input-audit-unavailable'))
        write.assert_not_called()
        self.assertFalse(path.exists())

    def test_native_literal_send_uses_serial_audit_and_ignores_session_id(self):
        store = self.open_store()
        self.addCleanup(store.close)
        actions, device, payload = self.action_fixture(store)
        payload.update(data='uname\r', sid='ssh-do-not-follow')
        with (mock.patch.multiple(actions.manager, store=None, terminal_registry=store),
              mock.patch.object(device, '_write', return_value=(True, '')) as write,
              mock.patch.object(device, 'get_session') as session):
            result = actions.execute('send', payload, device)
        self.assertEqual(result.status, 200, result.payload)
        self.assertEqual(result.payload, {'ok': True, 'error': '', 'dev': device.dev})
        write.assert_called_once_with('uname\r')
        session.assert_not_called()
        self.assertEqual(store.commands('BOARD-A')[0]['use_count'], 5)
        self.assertEqual(store.events('BOARD-A')[0]['action'], 'session-send')

    def test_native_literal_send_does_not_write_without_audit(self):
        store = self.open_store()
        self.addCleanup(store.close)
        actions, device, payload = self.action_fixture(store)
        journal = mock.Mock()
        journal.prepare_session_input.side_effect = RegistryUnavailable()
        with (mock.patch.multiple(actions.manager, store=None, terminal_registry=journal),
              mock.patch.object(device, '_write') as write):
            result = actions.execute('send', payload, device)
        self.assertEqual((result.status, result.payload['code']), (503, 'input-audit-unavailable'))
        write.assert_not_called()

    def test_error_committing_prepared_audit_preserves_unknown_input_result(self):
        store = self.open_store()
        self.addCleanup(store.close)
        key = store._terminal_audit_key('BOARD-A', create=True)
        db, _ = store._terminal_audit._writer(key)
        db.execute('CREATE TRIGGER fail_command BEFORE INSERT ON commands '
                   "BEGIN SELECT RAISE(ABORT, 'injected'); END")
        actions, device, payload = self.action_fixture(store)
        with mock.patch.object(device, '_write', return_value=(True, '')) as write:
            result = actions.execute('session-send', payload, device)
        self.assertEqual((result.status, result.payload['code']), (503, 'input-audit-unconfirmed'))
        write.assert_called_once_with('uname\r')
        self.assertEqual(store.commands('BOARD-A')[0]['use_count'], 4)
        self.assertEqual(db.execute('SELECT COUNT(*) FROM input_audit').fetchone(), (0,))

    def test_completed_serial_input_is_audited_if_cancelled_after_writing(self):
        store = self.open_store()
        self.addCleanup(store.close)
        actions, device, payload = self.action_fixture(store)
        before = sum(row['action'] == 'session-send' for row in store.events('BOARD-A'))

        def completed_write(text):
            lease = device.transactions.current
            lease.check(recheck_registry=True)
            device.transactions.cancel(lease.id)
            return True, ''

        with mock.patch.object(device, '_write', side_effect=completed_write) as write:
            result = actions.execute('session-send', payload, device)
        self.assertEqual(result.status, 200, result.payload)
        write.assert_called_once_with('uname\r')
        self.assertEqual(store.commands('BOARD-A')[0]['use_count'], 5)
        after = sum(row['action'] == 'session-send' for row in store.events('BOARD-A'))
        self.assertEqual(after, before + 1)

    def test_prepared_serial_audit_waits_for_commit_without_blocking_another_board(self):
        store = self.open_store()
        self.addCleanup(store.close)
        actions, device, payload = self.action_fixture(store)
        other = actions.manager.resolve(store.get('BOARD-B')['label'])
        other.fd, other.present = 98766, True
        audit_id = store._terminal_audit_key('BOARD-A', create=True)
        db, _ = store._terminal_audit._writer(audit_id)
        entered, release = threading.Event(), threading.Event()

        def hold(statement):
            if statement == 'COMMIT':
                entered.set()
                release.wait(3)

        db.set_trace_callback(hold)
        with (ThreadPoolExecutor(max_workers=2) as workers,
              mock.patch.object(device, '_write', return_value=(True, '')) as write,
              mock.patch.object(other, '_write', return_value=(True, '')) as other_write):
            pending = workers.submit(actions.execute, 'session-send', payload, device)
            try:
                self.assertTrue(entered.wait(2))
                self.assertFalse(pending.done())
                later = actions.execute('session-send', payload, device)
                self.assertEqual(later.status, 409)
                second = workers.submit(actions.execute, 'session-send', payload, other)
                self.assertEqual(second.result(2).status, 200)
                self.assertEqual(store.commands('BOARD-B')[0]['use_count'], 1)
                self.assertFalse(pending.done())
            finally:
                release.set()
            self.assertEqual(pending.result(2).status, 200)
        write.assert_called_once()
        other_write.assert_called_once()
        self.assertEqual(store.commands('BOARD-A')[0]['use_count'], 5)


class InstalledTerminalAuditPolicyTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.installation = self.root / 'app'
        self.installation.mkdir()
        self.registry = self.root / 'runtime' / 'registry.sqlite3'
        environment = mock.patch.dict(os.environ)
        environment.start()
        self.addCleanup(environment.stop)
        os.environ.pop('DECKLAB_TERMINAL_AUDIT_PER_BOARD', None)

    def declare(self, profile='station'):
        (self.installation / 'installation.json').write_text(json.dumps({
            'profile': profile, 'terminal_audit_default': 'per-board-fresh'}))

    def collector(self):
        return Store.for_collector(self.registry, installation=self.installation)

    def test_fresh_installed_default_remains_after_restart_and_explicit_disable(self):
        self.declare()
        (self.registry.parent / 'logs').mkdir(parents=True)
        with closing(self.collector()) as store:
            self.assertEqual(store.db.execute('PRAGMA user_version').fetchone()[0], 17)
            self.assertTrue(board_audit_bootstrapped(store.db))
            self.assertTrue(store._write_terminal_audit)
            store.bind({'serial': 'BOARD-A'}, '', '')
            store.record_session_input('BOARD-A', 'serial', 'web', ['uname'])
        with mock.patch.dict(os.environ, {'DECKLAB_TERMINAL_AUDIT_PER_BOARD': '0'}):
            with closing(self.collector()) as store:
                self.assertFalse(store._write_terminal_audit)
                self.assertEqual(store.db.execute('PRAGMA user_version').fetchone()[0], 17)
                store.record_session_input('BOARD-A', 'serial', 'web', ['uname'])
                self.assertEqual(store.commands('BOARD-A')[0]['use_count'], 2)
        (self.installation / 'installation.json').unlink()
        with closing(self.collector()) as store:
            self.assertTrue(store._write_terminal_audit)
            self.assertEqual(store.commands('BOARD-A')[0]['use_count'], 2)

    def test_full_package_policy_is_read_from_the_frozen_host_root(self):
        self.declare(profile='complete')
        with (mock.patch('decklab_core.storage.sys.frozen', True, create=True),
              mock.patch('decklab_core.storage.sys.executable', str(self.installation / 'decklab.exe'))):
            with closing(Store.for_collector(self.registry)) as store:
                self.assertTrue(board_audit_bootstrapped(store.db))
                self.assertTrue(store._write_terminal_audit)

    def test_explicit_disable_on_first_start_keeps_schema_16_on_upgrade(self):
        self.declare()
        with mock.patch.dict(os.environ, {'DECKLAB_TERMINAL_AUDIT_PER_BOARD': '0'}):
            with closing(self.collector()) as store:
                store.bind({'serial': 'BOARD-A'}, '', '')
                store.record_session_input('BOARD-A', 'serial', 'web', ['uname'])
                self.assertFalse(board_audit_bootstrapped(store.db))
                self.assertEqual(store.db.execute('PRAGMA user_version').fetchone()[0], 16)
        with closing(self.collector()) as store:
            self.assertFalse(store._write_terminal_audit)
            self.assertEqual(store.db.execute('PRAGMA user_version').fetchone()[0], 16)
            self.assertEqual(store.commands('BOARD-A')[0]['use_count'], 1)

    def test_existing_explicit_schema_17_without_marker_reopens_without_enabling_writes(self):
        self.declare()
        with mock.patch.dict(os.environ, {'DECKLAB_TERMINAL_AUDIT_PER_BOARD': '1'}):
            with closing(self.collector()) as store:
                self.assertFalse(board_audit_bootstrapped(store.db))
                store.bind({'serial': 'BOARD-A'}, '', '')
                store.record_session_input('BOARD-A', 'serial', 'web', ['uname'])
        with closing(self.collector()) as store:
            self.assertFalse(store._write_terminal_audit)
            self.assertEqual(store.db.execute('PRAGMA user_version').fetchone()[0], 17)
            self.assertEqual(store.commands('BOARD-A')[0]['use_count'], 1)

    def test_retained_logs_without_registry_keep_schema_16(self):
        self.declare()
        logs = self.registry.parent / 'logs' / 'old-board'
        logs.mkdir(parents=True)
        (logs / 'serial.log').write_text('previous serial output')
        with closing(self.collector()) as store:
            self.assertFalse(store._write_terminal_audit)
            self.assertEqual(store.db.execute('PRAGMA user_version').fetchone()[0], 16)

    def test_compatibility_core_profile_cannot_select_fresh_board_audit(self):
        self.declare(profile='core')
        with closing(self.collector()) as store:
            self.assertEqual(store.db.execute('PRAGMA user_version').fetchone()[0], 16)


    def test_failed_recording_of_first_choice_rolls_back_the_schema(self):
        class RejectBootstrapChoice(sqlite3.Connection):
            def execute(self, sql, parameters=()):
                if sql.startswith('INSERT INTO ' + TERMINAL_AUDIT_POLICY_TABLE):
                    raise sqlite3.OperationalError('test failed to store bootstrap policy')
                return super().execute(sql, parameters)

        self.registry.parent.mkdir()
        with closing(sqlite3.connect(self.registry, factory=RejectBootstrapChoice)) as database:
            with self.assertRaisesRegex(SchemaError, 'test failed to store bootstrap policy'):
                initialize(database, str(self.registry), 'registry-terminal-audit', fresh_board_audit=True)
            self.assertEqual(database.execute('PRAGMA user_version').fetchone(), (0,))
            self.assertFalse(board_audit_bootstrapped(database))
            self.assertEqual(database.execute("SELECT name FROM sqlite_master WHERE name='boards'").fetchall(), [])


    def test_web_can_initialize_agent_grants_before_the_collector(self):
        self.declare()
        grants = AgentGrantStore(self.registry.parent / 'agent-grants.sqlite3')
        self.addCleanup(grants.close)
        backups = self.registry.parent / 'backups'
        backups.mkdir()
        (backups / 'agent-grants.sqlite3.v2-to-v3.example.sqlite3').touch()
        with closing(self.collector()) as store:
            self.assertTrue(board_audit_bootstrapped(store.db))
            self.assertTrue(store._write_terminal_audit)

    def test_preexisting_uninitialized_sqlite_registry_can_resume_fresh_startup(self):
        self.declare()
        self.registry.parent.mkdir()
        with closing(sqlite3.connect(self.registry)) as uninitialized:
            self.assertEqual(uninitialized.execute('PRAGMA user_version').fetchone(), (0,))
        self.assertTrue(self.registry.is_file())
        with closing(self.collector()) as store:
            self.assertTrue(board_audit_bootstrapped(store.db))
            self.assertTrue(store._write_terminal_audit)

    def test_preexisting_unversioned_registry_with_data_remains_in_registry_mode(self):
        self.declare()
        with closing(Store(self.registry)) as old:
            old.bind({'serial': 'BOARD-A'}, '', '')
            old.record_session_input('BOARD-A', 'serial', 'web', ['uname'])
            old.db.execute('PRAGMA user_version=0')
        with closing(self.collector()) as store:
            self.assertEqual(store.db.execute('PRAGMA user_version').fetchone()[0], 16)
            self.assertFalse(board_audit_bootstrapped(store.db))
            self.assertFalse(store._write_terminal_audit)
            self.assertEqual(store.commands('BOARD-A')[0]['use_count'], 1)

    def test_malformed_existing_database_is_not_replaced_by_fresh_startup(self):
        self.declare()
        self.registry.parent.mkdir()
        data = b'retained malformed database content'
        self.registry.write_bytes(data)
        with self.assertRaises(sqlite3.DatabaseError):
            self.collector()
        self.assertEqual(self.registry.read_bytes(), data)


    def test_a_retained_registry_snapshot_prevents_automatic_audit_upgrade(self):
        self.declare()
        backups = self.registry.parent / 'backups'
        backups.mkdir(parents=True)
        (backups / 'registry.sqlite3.v15-to-v16.example.sqlite3').touch()
        with closing(self.collector()) as store:
            self.assertFalse(store._write_terminal_audit)
            self.assertEqual(store.db.execute('PRAGMA user_version').fetchone()[0], 16)

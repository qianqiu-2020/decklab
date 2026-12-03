"""Board input audits stay durable, scoped and independent of other writers."""
from concurrent.futures import ThreadPoolExecutor
from contextlib import closing
import os
from pathlib import Path
import sqlite3
import tempfile
import threading
import unittest
from unittest import mock

from decklab_core.storage import Store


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

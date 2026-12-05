from contextlib import closing
import os
from pathlib import Path
import sqlite3
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from decklab_core.collector_lock import CollectorLock
from decklab_core.schema import TERMINAL_AUDIT_POLICY_TABLE
from decklab_core.storage import Store
from decklab_core.terminal_audit import TerminalAudit
from decklab_core.terminal_audit_rollback import export_legacy_registry


class TerminalAuditRollbackTests(unittest.TestCase):
    def setUp(self):
        temporary = TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.base = Path(temporary.name)
        self.origin = self.base / 'registry.sqlite3'
        self.output = self.base / 'rollback'
        with patch.dict(os.environ, {'DECKLAB_TERMINAL_AUDIT_PER_BOARD': '0'}):
            with closing(Store(self.origin)) as registry:
                registry.bind({'serial': 'BOARD-A'}, '', '', 'first')
                registry.bind({'serial': 'BOARD-B'}, '', '', 'second')
                registry.record_session_input('BOARD-A', 'serial', 'web', ['uname'])
                registry.event('BOARD-A', 'web', 'session-takeover', 'serial')
        with closing(TerminalAudit(self.origin)) as audit:
            key_a, key_b = audit.provision(), audit.provision()
            self.file_a, self.file_b = audit._path(key_a), audit._path(key_b)
            audit.record(key_a, 'adb-1', 'agent', ['uname', 'pwd'])
            audit.record(key_a, 'adb-1', 'agent', ['uname'])
            audit.record(key_b, 'ssh-1', 'web', ['ls'])
        with closing(sqlite3.connect(self.origin)) as registry, registry:
            registry.execute('CREATE TABLE terminal_audit_routes ('
                             'serial TEXT PRIMARY KEY REFERENCES boards(serial) ON UPDATE CASCADE, '
                             'audit_key TEXT NOT NULL UNIQUE)')
            registry.executemany('INSERT INTO terminal_audit_routes VALUES(?,?)',
                                 [('BOARD-A', key_a), ('BOARD-B', key_b)])
            registry.execute('PRAGMA user_version=17')

    def test_restores_old_registry_view_and_preserves_both_sources(self):
        original = [path.read_bytes() for path in (self.origin, self.file_a, self.file_b)]
        report = export_legacy_registry(self.base, self.output)
        snapshot = self.output / 'registry.sqlite3'
        self.assertEqual(report, {'path': str(snapshot), 'schema': 16, 'audited_boards': 2,
                                  'terminal_events': 3, 'command_rows': 3})
        self.assertEqual(original, [path.read_bytes() for path in (self.origin, self.file_a, self.file_b)])
        self.assertEqual(list(self.output.iterdir()), [snapshot])
        if os.name == 'posix':
            self.assertEqual(snapshot.stat().st_mode & 0o777, 0o600)
        with patch.dict(os.environ, {'DECKLAB_TERMINAL_AUDIT_PER_BOARD': '0'}):
            with closing(Store(snapshot)) as prior:
                self.assertEqual(prior.db.execute('PRAGMA user_version').fetchone()[0], 16)
                self.assertEqual(prior.db.execute('SELECT label FROM boards WHERE serial=?', ('BOARD-A',))
                                 .fetchone()[0], 'first')
                history = [(row['command'], row['use_count']) for row in prior.commands('BOARD-A')]
                self.assertEqual(history, [('uname', 3), ('pwd', 1)])
                self.assertEqual(prior.commands('BOARD-B')[0]['command'], 'ls')
                events = [(row['actor'], row['action'], row['detail']) for row in prior.events('BOARD-A')]
                self.assertEqual(events.count(('agent', 'session-send', 'request: sid=adb-1')), 2)
                self.assertIn(('web', 'session-takeover', 'serial'), events)
                self.assertEqual(len(events), 4)

    def test_active_collector_refuses_export_before_creating_destination(self):
        with CollectorLock(self.base), self.assertRaisesRegex(RuntimeError, 'collector already owns'):
            export_legacy_registry(self.base, self.output)
        self.assertFalse(self.output.exists())

    def test_missing_audit_exposes_no_partial_registry(self):
        self.file_b.unlink()
        with self.assertRaises(sqlite3.OperationalError):
            export_legacy_registry(self.base, self.output)
        self.assertFalse((self.output / 'registry.sqlite3').exists())
        with closing(sqlite3.connect(self.origin)) as registry:
            self.assertEqual(registry.execute('PRAGMA user_version').fetchone()[0], 17)

    def test_existing_destination_is_preserved(self):
        self.output.mkdir()
        snapshot = self.output / 'registry.sqlite3'
        snapshot.write_bytes(b'existing snapshot')
        with self.assertRaises(FileExistsError):
            export_legacy_registry(self.base, self.output)
        self.assertEqual(snapshot.read_bytes(), b'existing snapshot')


    def test_schema_15_copy_preserves_fleet_history_and_removes_fresh_default(self):
        with closing(sqlite3.connect(self.origin)) as database, database:
            database.execute('CREATE TABLE ' + TERMINAL_AUDIT_POLICY_TABLE + ' (policy TEXT PRIMARY KEY)')
            database.execute('INSERT INTO ' + TERMINAL_AUDIT_POLICY_TABLE + " VALUES ('per-board')")
            database.execute('INSERT INTO fleet_claims VALUES (?,?,?,?,?)',
                             ('claim-a', 'BOARD-A', 'fixture-connection', 'fleet/test', 3))
        original = [path.read_bytes() for path in (self.origin, self.file_a, self.file_b)]
        report = export_legacy_registry(self.base, self.output, target_schema=15)
        self.assertEqual(report['schema'], 15)
        self.assertEqual(report['terminal_events'], 3)
        with closing(sqlite3.connect(report['path'])) as copied:
            self.assertEqual(copied.execute('PRAGMA user_version').fetchone(), (15,))
            self.assertEqual(copied.execute('SELECT id,generation FROM fleet_claims').fetchall(), [('claim-a', 3)])
            self.assertEqual(copied.execute("SELECT name FROM sqlite_master WHERE name LIKE 'terminal_audit_%'").fetchall(), [])
        self.assertEqual(original, [path.read_bytes() for path in (self.origin, self.file_a, self.file_b)])

    def test_schema_16_upgrade_can_export_existing_history_to_schema_15(self):
        first = self.base / 'schema16'
        first.mkdir()
        with patch.dict(os.environ, {'DECKLAB_TERMINAL_AUDIT_PER_BOARD': '0'}):
            with closing(Store(first / self.origin.name)) as registry:
                registry.bind({'serial': 'BOARD-A'}, '', '', 'first')
                registry.record_session_input('BOARD-A', 'serial', 'web', ['uname'])
        report = export_legacy_registry(first, self.output, target_schema=15)
        self.assertEqual(report['audited_boards'], 0)
        with closing(sqlite3.connect(report['path'])) as copied:
            self.assertEqual(copied.execute('PRAGMA user_version').fetchone(), (15,))
            self.assertEqual(copied.execute('SELECT serial,command,use_count FROM commands').fetchall(),
                             [('BOARD-A', 'uname', 1)])

    def test_schema_13_copy_keeps_data_for_the_next_upgrade(self):
        with closing(sqlite3.connect(self.origin)) as source, source:
            source.execute('INSERT INTO log_aliases VALUES (?,?,?,?)', ('BOARD-A', 'serial', 'boot.log', 'boot'))
            source.execute('INSERT INTO board_usage_history VALUES (?,?,?)', ('BOARD-A', 11, '{}'))
            source.execute('INSERT INTO fleet_claims VALUES (?,?,?,?,?)',
                           ('claim-a', 'BOARD-A', 'fixture-connection', 'fleet/test', 3))
        original = [path.read_bytes() for path in (self.origin, self.file_a, self.file_b)]

        report = export_legacy_registry(self.base, self.output, target_schema=13)
        with closing(sqlite3.connect(report['path'])) as legacy:
            self.assertEqual(legacy.execute('PRAGMA user_version').fetchone(), (13,))
            self.assertEqual(legacy.execute('PRAGMA quick_check').fetchone(), ('ok',))
            self.assertEqual(legacy.execute("SELECT use_count FROM commands WHERE serial='BOARD-A' AND command='uname'")
                             .fetchone(), (3,))
        with patch.dict(os.environ, {'DECKLAB_TERMINAL_AUDIT_PER_BOARD': '0'}):
            with closing(Store(report['path'])) as newer:
                self.assertEqual(newer.db.execute('PRAGMA user_version').fetchone()[0], 16)
                self.assertEqual(newer.db.execute('SELECT alias FROM log_aliases').fetchone()[0], 'boot')
                self.assertEqual(newer.db.execute('SELECT sampled_at FROM board_usage_history').fetchone()[0], 11)
                self.assertEqual(newer.db.execute('SELECT id FROM fleet_claims').fetchone()[0], 'claim-a')
        self.assertEqual(original, [path.read_bytes() for path in (self.origin, self.file_a, self.file_b)])

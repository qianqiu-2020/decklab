"""Real SQLite upgrades and WAL backups in temporary directories; no hardware."""
import hashlib
from contextlib import closing
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import sqlite3
import stat
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

from decklab_core import schema
from decklab_core.agent_grants import AgentGrantStore
from decklab_core.storage import Store, _private_registry_files


class SchemaTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.path = Path(self.tmp.name) / 'registry.sqlite3'

    def legacy(self):
        db = sqlite3.connect(self.path)
        db.execute('PRAGMA journal_mode=WAL')
        schema._registry_initial(db)
        db.execute('INSERT INTO boards VALUES (?,?,?,?,?,?,?)',
                   ('SN1', 'board-one', json.dumps({'serial': 'SN1'}), 1, 2, 'usb-one', '/dev/ttyUSB1'))
        db.execute('INSERT INTO sessions VALUES (?,?,?,?,?,?,?,?)',
                   ('ssh1', 'SN1', 'agent', 'uname', '192.0.2.1', 1, None, 'open'))
        db.execute('INSERT INTO events VALUES (?,?,?,?,?,?)',
                   (1, 'SN1', 2, 'agent', 'identified', 'legacy'))
        db.commit()
        self.addCleanup(db.close)
        return db

    def test_new_and_memory_databases_are_versioned_without_backup(self):
        for path, kind, factory in ((str(self.path), 'registry', Store),
                                    (':memory:', 'registry', Store),
                                    (':memory:', 'grants', AgentGrantStore)):
            store = factory(path)
            try:
                self.assertIsNone(store.schema_backup)
                self.assertEqual(store.db.execute('PRAGMA user_version').fetchone()[0],
                                 len(schema._SCHEMAS[kind][1]))
                self.assertEqual(store.db.execute('PRAGMA application_id').fetchone()[0],
                                 schema._SCHEMAS[kind][0])
            finally:
                store.close()
        self.assertFalse((self.path.parent / 'backups').exists())

    @unittest.skipUnless(os.name == 'posix', 'POSIX process-owned file locks')
    def test_tightening_open_registry_preserves_process_locks(self):
        import fcntl

        store = Store(self.path)
        self.addCleanup(store.close)
        self.path.chmod(0o640)
        body = '''
import fcntl
import sys

with open(sys.argv[1], 'r+b') as registry:
    try:
        fcntl.lockf(registry, fcntl.LOCK_EX | fcntl.LOCK_NB, 1, 0)
    except BlockingIOError:
        print('locked')
    else:
        print('unlocked')
'''
        with self.path.open('r+b') as registry:
            fcntl.lockf(registry, fcntl.LOCK_EX | fcntl.LOCK_NB, 1, 0)
            before = subprocess.check_output([sys.executable, '-c', body, str(self.path)], text=True, timeout=5)
            self.assertEqual(before.strip(), 'locked')
            _private_registry_files(str(self.path))
            after = subprocess.check_output([sys.executable, '-c', body, str(self.path)], text=True, timeout=5)
            self.assertEqual(after.strip(), 'locked')
        self.assertEqual(stat.S_IMODE(self.path.stat().st_mode), 0o600)

    def test_unversioned_upgrade_preserves_history_and_backs_up_committed_wal(self):
        legacy = self.legacy()  # Keep the WAL writer open; copying only the main file is insufficient.
        self.assertTrue(Path(str(self.path) + '-wal').exists())
        store = Store(str(self.path))
        try:
            self.assertEqual(store.resolve('board-one')['serial'], 'SN1')
            self.assertEqual(store.sessions('SN1')[0]['sid'], 'ssh1')
            self.assertIsNone(store.sessions('SN1')[0]['completed'])
            self.assertEqual(store.events('SN1')[0]['detail'], 'legacy')
            backup = sqlite3.connect(store.schema_backup)
            try:
                self.assertEqual(backup.execute('PRAGMA user_version').fetchone()[0], 0)
                self.assertEqual(backup.execute('SELECT label FROM boards').fetchone()[0], 'board-one')
                self.assertNotIn('completed', {row[1] for row in backup.execute('PRAGMA table_info(sessions)')})
                self.assertEqual(backup.execute('PRAGMA integrity_check').fetchone()[0], 'ok')
            finally:
                backup.close()
            self.assertEqual(legacy.execute('PRAGMA user_version').fetchone()[0], len(schema.REGISTRY_MIGRATIONS))
        finally:
            store.close()
        reopened = Store(str(self.path))
        try:
            self.assertIsNone(reopened.schema_backup)
            self.assertEqual(len(list((self.path.parent / 'backups').glob('*.sqlite3'))), 1)
        finally:
            reopened.close()

    def test_version_one_migrates_forward_without_recreating_boards(self):
        db = self.legacy()
        db.execute('PRAGMA user_version=1')
        db.commit()
        store = Store(str(self.path))
        try:
            self.assertEqual(store.get('SN1')['last_dev'], '/dev/ttyUSB1')
            store.record_command('SN1', 'uname -a')
            self.assertEqual(store.commands('SN1')[0]['command'], 'uname -a')
        finally:
            store.close()

    def test_version_two_adds_tasks_and_snapshot_preserves_old_schema(self):
        db = self.legacy()
        schema._registry_history(db)
        db.execute('PRAGMA user_version=2')
        db.commit()
        store = Store(str(self.path))
        try:
            self.assertEqual(store.get('SN1')['label'], 'board-one')
            self.assertEqual(store.db.execute('SELECT count(*) FROM tasks').fetchone()[0], 0)
            with closing(sqlite3.connect(store.schema_backup)) as backup:
                self.assertEqual(backup.execute('PRAGMA user_version').fetchone()[0], 2)
                self.assertIsNone(backup.execute("SELECT name FROM sqlite_master WHERE name='tasks'").fetchone())
        finally:
            store.close()

    def test_version_three_artifact_migration_preserves_tasks_and_backups(self):
        db = self.legacy()
        schema._registry_history(db)
        schema._registry_tasks(db)
        db.execute('INSERT INTO tasks VALUES (?,?,?,?,?,?,?,?,?,?,?)',
                   ('task-one', 'identify', 'agent', '', 'completed', '{}', '{}', '', 1, 2, 0))
        db.execute('INSERT INTO task_targets VALUES (?,?,?)', ('task-one', 'SN1', 'connection-one'))
        db.execute('PRAGMA user_version=3')
        db.commit()
        store = Store(str(self.path))
        try:
            self.assertEqual(store.db.execute('SELECT id FROM tasks').fetchone()[0], 'task-one')
            self.assertEqual(store.db.execute('SELECT COUNT(*) FROM transfer_artifacts').fetchone()[0], 0)
            with closing(sqlite3.connect(store.schema_backup)) as backup:
                self.assertEqual(backup.execute('PRAGMA user_version').fetchone()[0], 3)
                self.assertIsNone(backup.execute("SELECT name FROM sqlite_master WHERE name='transfer_artifacts'").fetchone())
                self.assertEqual(backup.execute('SELECT serial FROM task_targets').fetchone()[0], 'SN1')
        finally:
            store.close()

    def test_version_four_adds_connection_identity_without_guessing_old_task_ownership(self):
        db = self.legacy()
        for migrate in schema.REGISTRY_MIGRATIONS[1:4]:
            migrate(db)
        db.execute('INSERT INTO tasks VALUES (?,?,?,?,?,?,?,?,?,?,?)',
                   ('pending', 'file-copy', 'agent', '', 'completed', '{}', '{}', '', 1, 2, 0))
        db.execute('INSERT INTO task_targets VALUES (?,?,?)', ('pending', '', 'unidentified'))
        db.execute('PRAGMA user_version=4')
        db.commit()
        store = Store(str(self.path))
        try:
            self.assertEqual(store.db.execute('SELECT COUNT(*) FROM connection_identities').fetchone()[0], 0)
            self.assertEqual(store.db.execute('SELECT serial FROM task_targets').fetchone()[0], '')
            with closing(sqlite3.connect(store.schema_backup)) as backup:
                self.assertEqual(backup.execute('PRAGMA user_version').fetchone()[0], 4)
                self.assertIsNone(backup.execute("SELECT name FROM sqlite_master WHERE name='connection_identities'").fetchone())
        finally:
            store.close()

    def test_version_six_adds_private_ssh_credentials_and_preserves_existing_records(self):
        db = self.legacy()
        for migrate in schema.REGISTRY_MIGRATIONS[1:6]:
            migrate(db)
        db.execute('INSERT INTO connection_identities VALUES (?,?,?)', ('connection-one', 'SN1', 2))
        db.execute('PRAGMA user_version=6')
        db.commit()
        store = Store(str(self.path))
        try:
            self.assertEqual(store.get('SN1')['label'], 'board-one')
            self.assertEqual(store.sessions('SN1')[0]['sid'], 'ssh1')
            self.assertIsNone(store.get_ssh_credentials('SN1'))
            self.assertTrue(store.save_ssh_credentials('SN1', 'ubuntu', 'private-password',
                                                       'connection-one', 0))
            with closing(sqlite3.connect(store.schema_backup)) as backup:
                self.assertEqual(backup.execute('PRAGMA user_version').fetchone()[0], 6)
                self.assertIsNone(backup.execute(
                    "SELECT name FROM sqlite_master WHERE name='ssh_credentials'").fetchone())
                self.assertEqual(backup.execute('SELECT serial FROM boards').fetchone()[0], 'SN1')
        finally:
            store.close()
        reopened = Store(str(self.path))
        try:
            self.assertIsNone(reopened.schema_backup)
            self.assertEqual(reopened.get_ssh_credentials('SN1'),
                             {'ssh_user': 'ubuntu', 'ssh_password': 'private-password', 'revision': 1})
        finally:
            reopened.close()

    def test_failed_migration_rolls_back_ddl_data_and_version(self):
        db = self.legacy()
        owner, migrations, expected = schema._SCHEMAS['registry']

        def fail(connection):
            connection.execute('ALTER TABLE boards ADD COLUMN unwanted TEXT')
            connection.execute("UPDATE boards SET label='wrong'")
            raise RuntimeError('injected upgrade failure')

        with mock.patch.dict(schema._SCHEMAS, registry=(owner, (migrations[0], fail), expected)):
            with self.assertRaisesRegex(schema.SchemaError, 'pre-upgrade backup:'):
                Store(str(self.path))
        self.assertEqual(db.execute('PRAGMA user_version').fetchone()[0], 0)
        self.assertEqual(db.execute('SELECT label FROM boards').fetchone()[0], 'board-one')
        self.assertNotIn('unwanted', {row[1] for row in db.execute('PRAGMA table_info(boards)')})
        recovered = Store(str(self.path))
        recovered.close()

    def test_backup_failure_prevents_any_schema_change(self):
        db = self.legacy()
        with mock.patch.object(schema, '_backup', side_effect=OSError('disk full')):
            with self.assertRaisesRegex(schema.SchemaError, 'disk full'):
                Store(str(self.path))
        self.assertEqual(db.execute('PRAGMA user_version').fetchone()[0], 0)
        self.assertNotIn('completed', {row[1] for row in db.execute('PRAGMA table_info(sessions)')})

    def test_snapshot_flush_uses_writable_handle_without_changing_backup(self):
        self.legacy()
        real_sync = os.fsync
        def sync(handle):
            # Model Windows' write-access requirement, including on Linux.
            os.write(handle, b'')
            real_sync(handle)
        with mock.patch.object(schema.os, 'fsync', side_effect=sync):
            store = Store(str(self.path))
        try:
            with closing(sqlite3.connect(store.schema_backup)) as backup:
                self.assertEqual(backup.execute('PRAGMA quick_check').fetchone()[0], 'ok')
                self.assertEqual(backup.execute('SELECT label FROM boards').fetchone()[0], 'board-one')
                self.assertEqual(backup.execute('PRAGMA user_version').fetchone()[0], 0)
        finally:
            store.close()

    def test_backup_publish_failure_removes_temporary_snapshot(self):
        db = self.legacy()
        with mock.patch.object(schema.os, 'replace', side_effect=OSError('publish failed')):
            with self.assertRaisesRegex(schema.SchemaError, 'publish failed'):
                Store(str(self.path))
        self.assertEqual(db.execute('PRAGMA user_version').fetchone()[0], 0)
        self.assertEqual(list((self.path.parent / 'backups').iterdir()), [])

    def test_unrelated_unversioned_database_is_not_adopted(self):
        db = sqlite3.connect(self.path)
        db.execute('CREATE TABLE unrelated (value TEXT)')
        db.commit()
        db.close()
        with self.assertRaisesRegex(schema.SchemaError, 'unrecognized unversioned'):
            Store(str(self.path))
        self.assertFalse((self.path.parent / 'backups').exists())

    def test_newer_schema_and_wrong_application_are_rejected_without_backup(self):
        db = self.legacy()
        for pragma, value, message in (('user_version', 999, 'refusing downgrade'),
                                       ('application_id', 12345, 'different application')):
            db.execute('PRAGMA user_version=0')
            db.execute('PRAGMA {}={}'.format(pragma, value))
            db.commit()
            with self.assertRaisesRegex(schema.SchemaError, message):
                Store(str(self.path))
            self.assertEqual(db.execute('PRAGMA ' + pragma).fetchone()[0], value)
        self.assertFalse((self.path.parent / 'backups').exists())

    def test_existing_current_unversioned_registry_is_adopted_without_losing_commands(self):
        store = Store(str(self.path))
        store.bind({'serial': 'SN1', 'hostname': 'board-one'}, 'usb', '/fake/tty')
        store.record_command('SN1', 'dmesg')
        store.db.execute('PRAGMA user_version=0')
        store.db.execute('PRAGMA application_id=0')
        store.db.commit()
        store.close()
        adopted = Store(str(self.path))
        try:
            self.assertEqual(adopted.commands('SN1')[0]['command'], 'dmesg')
            self.assertIsNotNone(adopted.schema_backup)
        finally:
            adopted.close()

    def test_grant_upgrade_preserves_token_hash_scope_and_revocation(self):
        db = sqlite3.connect(self.path)
        schema._grants_initial(db)
        token = 'decklab-ag-test'
        db.execute('INSERT INTO grants VALUES (?,?,?,?,?,?,?,?)',
                   ('grant1', hashlib.sha256(token.encode()).hexdigest(), 'agent', 'device', 'SN1', 1, None, None))
        db.commit()
        db.close()
        store = AgentGrantStore(str(self.path))
        try:
            self.assertEqual(store.lookup(token)['serial'], 'SN1')
            self.assertNotIn(token.encode(), Path(store.schema_backup).read_bytes())
            self.assertEqual(store.revoke('grant1'), 'agent')
            self.assertIsNone(store.lookup(token))
        finally:
            store.close()

    def test_version_one_grants_upgrade_preserves_credentials_and_adds_connection_scope(self):
        db = sqlite3.connect(self.path)
        schema._grants_initial(db)
        token = 'decklab-ag-legacy'
        db.execute('INSERT INTO grants VALUES (?,?,?,?,?,?,?,?)',
                   ('legacy', hashlib.sha256(token.encode()).hexdigest(), 'agent', 'device', 'SN1', 1, None, None))
        db.execute('PRAGMA user_version=1')
        db.commit()
        db.close()
        store = AgentGrantStore(str(self.path))
        try:
            legacy = store.lookup(token)
            self.assertEqual((legacy['scope'], legacy['serial'], legacy['connection_id']), ('device', 'SN1', ''))
            current_token, current = store.issue('connection', key='pending', connection_id='attachment')
            self.assertEqual(store.lookup(current_token), current)
            self.assertIsNotNone(store.schema_backup)
            with closing(sqlite3.connect(store.schema_backup)) as saved:
                self.assertEqual(saved.execute('PRAGMA user_version').fetchone()[0], 1)
                self.assertNotIn('connection_id', {row[1] for row in saved.execute('PRAGMA table_info(grants)')})
        finally:
            store.close()

    def test_foreign_key_failure_rolls_back_adoption(self):
        db = self.legacy()
        db.execute("UPDATE sessions SET serial='missing'")
        db.commit()
        with self.assertRaisesRegex(schema.SchemaError, 'invalid board references'):
            Store(str(self.path))
        self.assertEqual(db.execute('PRAGMA user_version').fetchone()[0], 0)

    def test_concurrent_openers_perform_one_upgrade_and_one_backup(self):
        self.legacy()

        def open_store():
            store = Store(str(self.path))
            try:
                return store.schema_backup, store.get('SN1')['label']
            finally:
                store.close()

        with ThreadPoolExecutor(max_workers=2) as pool:
            results = list(pool.map(lambda _: open_store(), range(2)))
        self.assertEqual([label for _, label in results], ['board-one', 'board-one'])
        self.assertEqual(sum(backup is not None for backup, _ in results), 1)
        self.assertEqual(len(list((self.path.parent / 'backups').glob('*.sqlite3'))), 1)


if __name__ == '__main__':
    unittest.main()

"""Offline maintenance shares the collector's exclusion without blocking previews."""
import io
from contextlib import redirect_stderr
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from decklab_core import admin
from decklab_core.collector_lock import CollectorLock
from decklab_core.storage import Store


class AdminLockTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.base = Path(directory.name) / 'station'
        self.store = Store(self.base / 'registry.sqlite3')
        self.addCleanup(self.store.close)
        for serial, label in (('DT-OLD', 'old'), ('DT-PROVISIONAL', 'provisional'), ('DT-CONFLICT', 'duplicate')):
            self.store.bind({'serial': serial, 'serial_source': 'soc-sysfs'}, '', '', label)
        self.store.mark_conflict('DT-CONFLICT')
        archive = self.base / 'logs' / '_provisional' / 'soc-sysfs' / 'DT-OLD'
        archive.mkdir(parents=True)
        self.log = archive / 'serial-test.log'
        self.log.write_text('fixture archive\n')
        self.legacy = Path(directory.name) / 'legacy'
        legacy_logs = self.legacy / 'logs' / 'fixture'
        legacy_logs.mkdir(parents=True)
        (legacy_logs / 'serial.log').write_text('legacy archive\n')

    def operations(self, apply):
        return (
            lambda: admin.correct_serial(self.base, 'DT-OLD', 'DT-NEW', apply),
            lambda: admin.confirm_serial(self.base, 'DT-PROVISIONAL', apply),
            lambda: admin.resolve_conflict(self.base, 'DT-CONFLICT', 'Verified original archive ownership', apply),
            lambda: admin.import_legacy(self.legacy, self.base, [
                {'serial': 'DT-IMPORTED', 'label': 'imported', 'log_dirs': ['fixture']}], apply),
        )

    def test_all_previews_work_while_collector_blocks_apply_before_preflight(self):
        def preview():
            for operation in self.operations(False):
                self.assertFalse(operation()['applied'])

        owner = CollectorLock(self.base)
        snapshot = list(self.store.db.iterdump())
        preview()
        self.assertFalse(owner.path.exists())
        with owner:
            preview()
            with patch.object(admin.sqlite3, 'connect', side_effect=AssertionError('preflight ran while busy')):
                for operation in self.operations(True):
                    with self.assertRaisesRegex(RuntimeError, 'another collector'):
                        operation()
            args = ['decklab-admin', '--base', str(self.base), 'confirm-serial', '--serial', 'DT-PROVISIONAL',
                    '--apply']
            with (patch('sys.argv', args), redirect_stderr(io.StringIO()) as errors,
                  self.assertRaises(SystemExit) as failure):
                admin.main()
            self.assertEqual(failure.exception.code, 2)
            self.assertIn('another collector', errors.getvalue())
            self.assertNotIn('Traceback', errors.getvalue())
        self.assertEqual(list(self.store.db.iterdump()), snapshot)
        self.assertTrue(self.log.exists())
        self.assertFalse((self.base / 'logs' / 'DT-NEW').exists())
        self.assertFalse((self.base / 'logs' / 'DT-IMPORTED').exists())

    def test_correction_keeps_lock_through_preflight_copy_commit_and_cleanup(self):
        stages = []

        def guarded(operation):
            def run(*args, **kwargs):
                with self.assertRaisesRegex(RuntimeError, 'another collector'):
                    with CollectorLock(self.base):
                        self.fail('archive operation dropped the collector lock')
                stages.append(operation.__name__)
                return operation(*args, **kwargs)
            return run

        with (patch.object(admin, '_plan_archive_move', side_effect=guarded(admin._plan_archive_move)),
              patch.object(admin, '_copy_log', side_effect=guarded(admin._copy_log)),
              patch.object(Store, 'correct_serial', new=guarded(Store.correct_serial)),
              patch.object(admin, '_remove_migrated_sources', side_effect=guarded(admin._remove_migrated_sources))):
            result = admin.correct_serial(self.base, 'DT-OLD', 'DT-NEW', True)
        self.assertTrue(result['applied'])
        self.assertEqual(stages, ['_plan_archive_move', '_copy_log', 'correct_serial', '_remove_migrated_sources'])
        self.assertEqual((self.base / 'logs' / 'DT-NEW' / self.log.name).read_text(), 'fixture archive\n')
        with CollectorLock(self.base):
            self.assertIsNotNone(self.store.get('DT-NEW'))

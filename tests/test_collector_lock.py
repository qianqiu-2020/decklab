"""Process ownership guard, using private data directories and no devices."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch
from decklab_core.collector_lock import CollectorLock


class CollectorLockTests(unittest.TestCase):
    def test_second_local_or_network_collector_is_refused_until_the_owner_closes(self):
        with tempfile.TemporaryDirectory() as base:
            with CollectorLock(base):
                with self.assertRaises(RuntimeError):
                    with CollectorLock(base):
                        self.fail('two hardware owners entered')
                result = subprocess.run([sys.executable, '-c',
                    'from decklab_core.collector_lock import CollectorLock; '\
                    'guard=CollectorLock(__import__("sys").argv[1]); guard.__enter__()', base],
                    capture_output=True, text=True, timeout=5)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('another collector', result.stderr)
            with CollectorLock(base):
                pass

    def test_separate_backend_data_stores_do_not_share_a_process_lock(self):
        with tempfile.TemporaryDirectory() as base:
            with CollectorLock(Path(base) / 'a'), CollectorLock(Path(base) / 'b'):
                pass

    @unittest.skipUnless(os.name == 'posix', 'POSIX service file ownership')
    def test_first_sudo_lock_has_registry_ownership_before_publication(self):
        with tempfile.TemporaryDirectory() as base:
            base = Path(base)
            registry = base / 'registry.sqlite3'
            registry.touch()
            elevated = os.geteuid() == 0
            if elevated:
                os.chown(registry, 65534, 65534)
            owner = registry.stat()
            lock = CollectorLock(base)
            link = os.link

            def publish(staged, destination):
                ownership.assert_called_once()
                self.assertFalse(lock.path.exists())
                staged_info = Path(staged).stat()
                self.assertEqual((staged_info.st_uid, staged_info.st_gid), (owner.st_uid, owner.st_gid))
                return link(staged, destination)

            with (patch('decklab_core.collector_lock.os.geteuid', return_value=0),
                  patch('decklab_core.collector_lock.os.fchown', wraps=os.fchown) as ownership,
                  patch('decklab_core.collector_lock.os.link', side_effect=publish)):
                with lock:
                    self.assertEqual(lock.path.stat().st_mode & 0o777, 0o600)
            with CollectorLock(base):
                self.assertEqual(list(base.glob('.collector-lock-*')), [])

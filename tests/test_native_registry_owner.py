"""Check native and Python ownership against the same local runtime lock."""
from contextlib import contextmanager
import json
import os
from pathlib import Path
from queue import Queue
import subprocess
import sys
import tempfile
import threading
import time
import unittest

from decklab_core.collector_lock import CollectorLock
from decklab_core.storage import Store


NATIVE_GATEWAY = os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY')
APP = Path(__file__).resolve().parents[1]


@unittest.skipUnless(NATIVE_GATEWAY, 'set the native gateway under test')
class NativeRegistryOwnerTests(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory(prefix='decklab-native-owner-')
        self.addCleanup(scratch.cleanup)
        self.base = Path(scratch.name) / 'station'
        self.native = Path(NATIVE_GATEWAY).resolve(strict=True)
        self.env = {key: value for key, value in os.environ.items() if not key.startswith(('DECKLAB_', 'SERIALD_'))}
        self.env['DECKLAB_BASE'] = str(self.base)

    @contextmanager
    def native_owner(self, expected):
        with subprocess.Popen([str(self.native), 'station-registry-owner', str(self.base)],
                              stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              env=self.env) as process:
            delivery = Queue()
            reader = threading.Thread(target=lambda: delivery.put(process.stdout.readline(512)), daemon=True)
            reader.start()
            try:
                reply = json.loads(delivery.get(timeout=5))
                reader.join(2)
                self.assertEqual(reply, {'version': 1, 'status': expected})
                yield process
            finally:
                process.stdin.close()
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()
                    self.fail('native owner kept running after stdin closed')
                reader.join(2)

    def test_python_owner_fences_native_and_go_owner_fences_old_python(self):
        python = CollectorLock(self.base)
        with python:
            inode = python.path.stat().st_ino
            with self.native_owner('busy') as refused:
                self.assertEqual(refused.wait(timeout=5), 0)
        with self.native_owner('acquired') as owner:
            self.assertIsNone(owner.poll())
            with self.assertRaisesRegex(RuntimeError, 'another collector'):
                with python:
                    self.fail('Python bypassed native registry ownership')
            with self.native_owner('busy') as refused:
                self.assertEqual(refused.wait(timeout=5), 0)
        self.assertEqual(owner.returncode, 0)
        with python:
            self.assertEqual(python.path.stat().st_ino, inode)

    def test_native_empty_directory_and_process_death_allow_python_takeover(self):
        self.assertFalse(self.base.exists())
        with self.native_owner('acquired') as owner:
            python = CollectorLock(self.base)
            inode = python.path.stat().st_ino
            if os.name == 'nt':
                self.assertEqual(python.path.stat().st_size, 1)
            with self.assertRaisesRegex(RuntimeError, 'another collector'):
                with python:
                    self.fail('Python bypassed native registry ownership')
            owner.kill()
            self.assertNotEqual(owner.wait(timeout=5), 0)
        deadline = time.monotonic() + 3
        while True:
            try:
                with python:
                    self.assertEqual(python.path.stat().st_ino, inode)
                    self.assertFalse((self.base / 'registry.sqlite3').exists())
                    return
            except RuntimeError:
                if time.monotonic() >= deadline:
                    raise
                time.sleep(.05)

    def test_existing_admin_apply_is_fenced_until_go_release(self):
        store = Store(self.base / 'registry.sqlite3')
        self.addCleanup(store.close)
        serial = 'FIXTURE-BOARD'
        store.bind({'serial': serial}, '', '', 'fixture')
        store.mark_conflict(serial)
        args = [sys.executable, '-B', '-m', 'decklab_core.admin', '--base', str(self.base),
                'resolve-conflict', '--serial', serial, '--reason', 'Verified original archive ownership', '--apply']
        with self.native_owner('acquired'):
            refused = subprocess.run(args, cwd=APP, env=self.env, capture_output=True, text=True, timeout=5)
            self.assertEqual(refused.returncode, 2)
            self.assertIn('another collector', refused.stderr)
            self.assertTrue(store.has_conflict(serial))
            self.assertEqual(store.events(serial), [])
        finished = subprocess.run(args, cwd=APP, env=self.env, capture_output=True, text=True, timeout=5, check=True)
        self.assertTrue(json.loads(finished.stdout)['resolved'])
        self.assertFalse(store.has_conflict(serial))
        self.assertEqual(store.events(serial)[0]['action'], 'identity-conflict-resolved')

    def test_existing_empty_lock_is_reused(self):
        path = CollectorLock(self.base).path
        self.base.mkdir()
        path.touch()
        inode = path.stat().st_ino
        with self.native_owner('acquired'):
            with self.assertRaisesRegex(RuntimeError, 'another collector'):
                with CollectorLock(self.base):
                    self.fail('Python bypassed migrated registry ownership')
        self.assertEqual(path.stat().st_ino, inode)
        if os.name == 'nt':
            self.assertEqual(path.read_bytes(), b'0')

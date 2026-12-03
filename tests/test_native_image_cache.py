"""Cache cleanup follows Go references without opening a Python SQLite writer."""
import json
import os
from pathlib import Path
import tempfile
import threading
import unittest
from types import SimpleNamespace
from unittest.mock import Mock

from decklab_core.flash_runner import LocalFlashExecutor
from decklab_core.image_workspaces import origin_path
from decklab_core.native_image_cache import expire_images, purge_detached_images
from decklab_core.tasks import TaskError


def snapshot(**fields):
    cache = dict(blocked=False, referenced=False, digests=[], workspaces=[], directories=[])
    return {'image_prepare': {'cache': dict(cache, **fields)}}


class NativeImageCacheTests(unittest.TestCase):
    def test_quota_recovery_rechecks_registry_and_recovers_previous_detach(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            executor = LocalFlashExecutor(root)
            images = root / 'images'
            idle, starts_using, directory_source = (images / (char * 64) for char in 'abc')
            orphan = images / '.evicted' / ('d' * 64)
            for directory in (idle, starts_using, directory_source, orphan):
                directory.mkdir(parents=True)
                (directory / 'payload').write_bytes(b'image')
            paths = SimpleNamespace(policy=SimpleNamespace(ready_seconds=300),
                                    _path=lambda identifier, suffix: root / (identifier + suffix))
            artifact_id = '9' * 24
            origin_path(paths._path(artifact_id, '.bin')).write_text(json.dumps({'directory': str(directory_source)}))
            # The worker begins after the initial scan and before the first detach.
            os.utime(starts_using, (10, 10))
            os.utime(directory_source, (11, 11))
            os.utime(idle, (12, 12))
            manager = SimpleNamespace(artifacts=paths, flash_executor=executor, _flash_plans_lock=threading.RLock())
            responses = iter([snapshot(directories=[artifact_id])] +
                             [snapshot(digests=[starts_using.name], directories=[artifact_id])] * 3)
            owner = SimpleNamespace(_call=Mock(side_effect=lambda *args, consume: consume(next(responses))))
            self.assertEqual(expire_images(manager, owner, None, 6), 10)
            self.assertFalse(idle.exists())
            self.assertFalse(orphan.exists())
            self.assertTrue(starts_using.is_dir())
            self.assertTrue(directory_source.is_dir())
            self.assertEqual(owner._call.call_count, 4)

    def test_new_directory_origin_or_other_reference_prevents_immediate_eviction(self):
        with tempfile.TemporaryDirectory() as temp:
            executor = LocalFlashExecutor(Path(temp))
            image = executor.image_workspace({'sha256': 'a' * 64})
            image.mkdir(parents=True)
            manager = SimpleNamespace(artifacts=SimpleNamespace(policy=SimpleNamespace(ready_seconds=300)),
                                      flash_executor=executor, _flash_plans_lock=threading.RLock())
            for late in (snapshot(referenced=True), snapshot(directories=['b' * 24]), snapshot(blocked=True)):
                responses = iter((snapshot(), late))
                owner = SimpleNamespace(_call=Mock(side_effect=lambda *args, consume: consume(next(responses))))
                self.assertEqual(expire_images(manager, owner, image.name, 0), 0)
                self.assertTrue(image.is_dir())

    def test_interrupted_cleanup_can_free_enough_space_to_retry_by_itself(self):
        with tempfile.TemporaryDirectory() as temp:
            executor = LocalFlashExecutor(Path(temp))
            orphan = executor.root / 'images' / '.evicted' / ('a' * 64)
            orphan.mkdir(parents=True)
            (orphan / 'part').write_bytes(b'data')
            manager = SimpleNamespace(flash_executor=executor, _flash_plans_lock=threading.RLock())
            owner = SimpleNamespace(_call=Mock())
            self.assertEqual(expire_images(manager, owner, None, 4), 4)
            self.assertFalse(orphan.exists())
            owner._call.assert_not_called()

    def test_plain_directory_filename_does_not_protect_unrelated_cache(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            executor = LocalFlashExecutor(root)
            image = executor.image_workspace({'sha256': 'a' * 64})
            image.mkdir(parents=True)
            (image / 'payload').write_bytes(b'data')
            artifacts = SimpleNamespace(policy=SimpleNamespace(ready_seconds=300),
                                        _path=lambda identifier, suffix: root / (identifier + suffix))
            manager = SimpleNamespace(artifacts=artifacts, flash_executor=executor,
                                      _flash_plans_lock=threading.RLock())
            reply = snapshot(directories=['b' * 24])
            owner = SimpleNamespace(_call=Mock(side_effect=lambda *args, consume: consume(reply)))
            self.assertEqual(expire_images(manager, owner, None, 1), 4)
            self.assertFalse(image.exists())

    @unittest.skipIf(os.name == 'nt', 'directory symlinks can require Windows developer mode')
    def test_drain_refuses_a_redirected_cache_root(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            executor = LocalFlashExecutor(root / 'flashing')
            images = executor.root / 'images'
            images.mkdir(parents=True)
            unrelated = root / 'unrelated'
            (unrelated / ('a' * 64)).mkdir(parents=True)
            (images / '.evicted').symlink_to(unrelated, target_is_directory=True)
            with self.assertRaisesRegex(TaskError, 'directory changed'):
                purge_detached_images(executor, 0)
            self.assertTrue((unrelated / ('a' * 64)).is_dir())

"""Collector socket lifecycle using real private Unix listeners."""
import os
from pathlib import Path
import socket
import tempfile
import unittest
from unittest.mock import patch


@unittest.skipUnless(os.name == 'posix' and hasattr(socket, 'AF_UNIX'), 'Unix collector only')
class CollectorSocketTests(unittest.TestCase):
    def test_locked_startup_refuses_to_unlink_stale_socket(self):
        from decklab_core import collector_server
        from decklab_core.collector_lock import CollectorLock
        from decklab_core.profiles import ProfileBook

        with tempfile.TemporaryDirectory(prefix='decklab-owner-') as temporary:
            base = Path(temporary)
            path = str(base / 'collector.sock')
            with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as stale:
                stale.bind(path)
            original = os.lstat(path)

            with (CollectorLock(base), patch.object(collector_server, 'BASE', str(base)),
                  patch.object(collector_server, 'LOG_ROOT', str(base / 'logs')),
                  patch.object(collector_server, 'SETTINGS') as settings,
                  patch.object(ProfileBook, 'from_env'),
                  patch('sys.argv', ['collector', '--socket', path])):
                settings.path.exists.return_value = False
                settings.read.return_value = {}
                with self.assertRaisesRegex(RuntimeError, 'another collector'):
                    collector_server.main()
                self.assertTrue(os.path.samestat(original, os.lstat(path)))

    def test_owned_listener_rebinds_stale_but_preserves_replacement_on_exit(self):
        from decklab_core.collector_lock import CollectorLock
        from decklab_core.collector_server import _local_listener

        with tempfile.TemporaryDirectory(prefix='decklab-owner-') as temporary:
            path = str(Path(temporary) / 'collector.sock')
            with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as stale:
                stale.bind(path)
            with CollectorLock(temporary), socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as replacement:
                with _local_listener(path) as listener:
                    self.assertEqual(listener.socket.getsockname(), path)
                    os.unlink(path)
                    replacement.bind(path)
                    replacement.listen()
                    expected = os.lstat(path)
                self.assertTrue(os.path.samestat(expected, os.lstat(path)))
                with self.assertRaisesRegex(RuntimeError, 'already active'), _local_listener(path):
                    self.fail('another process socket was taken over')
            self.assertTrue(os.path.samestat(expected, os.lstat(path)))

    def test_non_socket_path_is_untouched_and_owned_socket_is_removed(self):
        from decklab_core.collector_lock import CollectorLock
        from decklab_core.collector_server import _local_listener

        with tempfile.TemporaryDirectory(prefix='decklab-owner-') as temporary, CollectorLock(temporary):
            path = Path(temporary) / 'collector.sock'
            path.write_text('existing file')
            with self.assertRaisesRegex(RuntimeError, 'not a Unix socket'), _local_listener(str(path)):
                self.fail('a regular file was taken over')
            self.assertEqual(path.read_text(), 'existing file')
            path.unlink()
            with _local_listener(str(path)):
                self.assertTrue(path.is_socket())
            self.assertFalse(path.exists())

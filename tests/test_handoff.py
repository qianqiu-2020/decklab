"""Clean collector handoff is short-lived, same-boot and one-shot."""
import json
from pathlib import Path
import tempfile
import unittest
from unittest import mock

from decklab_core import handoff
from decklab_core.devices import Manager


class HandoffTests(unittest.TestCase):
    def test_handoff_is_same_boot_recent_and_consumed_once(self):
        with tempfile.TemporaryDirectory() as temporary, \
                mock.patch.object(handoff, '_boot_id', return_value='host-boot'):
            path = str(Path(temporary) / 'handoff.json')
            connection = {'by_path': 'usb-1', 'dev': '/dev/ttyUSB0',
                          'serial': 'SN001', 'identity': [1, 2, 3]}
            handoff.write(path, [connection])
            saved = handoff.consume(path)
            self.assertTrue(saved.fresh)
            self.assertEqual(saved.connections, [connection])
            # An interrupted constructor never commits. Retry from the same bytes.
            data = json.loads(Path(path).read_text())
            self.assertEqual((data['version'], data['boot_id'], data['connections']), (1, 'host-boot', [connection]))
            with mock.patch('decklab_core.desktop.DesktopSessions', side_effect=RuntimeError('fixture')):
                with self.assertRaisesRegex(RuntimeError, 'fixture'):
                    Manager(handoff=saved)
            retry = handoff.consume(path)
            self.assertTrue(retry.fresh)
            manager = Manager(handoff=retry)
            self.assertEqual(manager.handoff['usb-1'], connection)
            retry.commit(path)
            manager.close()
            self.assertFalse(Path(path).exists())
            self.assertEqual(handoff.consume(path).connections, [])

    def test_rejected_handoff_stays_candidate_after_clock_rollback(self):
        with tempfile.TemporaryDirectory() as root, mock.patch.object(handoff, '_boot_id', return_value='same'), \
                mock.patch.object(handoff.time, 'time', return_value=1000) as clock:
            path = str(Path(root) / 'handoff.json')
            rows = [dict(by_path='port', dev='tty', identity=[1, 2, 3], serial='A')]
            handoff.write(path, rows)
            clock.return_value = 1400
            rejected = handoff.consume(path)
            self.assertFalse(rejected.fresh)
            rejected.commit(path)
            handoff.write(path, [])
            clock.return_value = 1050
            saved = handoff.consume(path)
            self.assertFalse(saved.fresh)
            self.assertEqual(saved.connections, rows)

    def test_legacy_upgrade_and_late_selection(self):
        with tempfile.TemporaryDirectory() as root, mock.patch.object(handoff, '_boot_id', return_value='same'), \
                mock.patch.object(handoff.time, 'time', return_value=1110):
            path = Path(root) / 'handoff.json'
            rows = [dict(by_path='port', dev='tty', identity=[1, 2, 3], serial='A')]
            path.write_text(json.dumps(dict(version=1, boot_id='same', created=1000, connections=rows)))
            saved = handoff.consume(path)
            manager = Manager(handoff=saved)
            manager.board_registry = mock.Mock()
            manager.board_registry.get.return_value = {'serial': 'A'}
            args = (None, 'port', None, 'tty', (1, 2, 3), False)
            self.assertEqual(manager._attachment_archive(*args)[0], {'serial': 'A'})
            with mock.patch.object(handoff.time, 'monotonic', return_value=saved.expires + 1):
                self.assertEqual(manager._attachment_archive(*args), (None, None))
            self.assertEqual(manager.handoff_candidates['port'], {'A': 1000})
            manager.close()

    def test_stale_or_other_boot_handoff_is_rejected(self):
        with tempfile.TemporaryDirectory() as temporary:
            path = Path(temporary) / 'handoff.json'
            data = {'version': 1, 'created': 0, 'boot_id': 'old', 'connections': []}
            with mock.patch.object(handoff, '_boot_id', return_value='old'):
                path.write_text(json.dumps(data))
                self.assertFalse(handoff.consume(path).fresh)
                self.assertTrue(path.exists())
            with mock.patch.object(handoff, '_boot_id', return_value='new'):
                for raw in (json.dumps(data), 'broken', '[]'):
                    path.write_text(raw)
                    saved = handoff.consume(path)
                    self.assertFalse(saved.fresh)
                    saved.commit(path)
                    handoff.write(str(path), [])
                    self.assertEqual(path.read_text(), raw)


if __name__ == '__main__':
    unittest.main()

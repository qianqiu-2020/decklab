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

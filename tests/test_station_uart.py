import io
import json
import unittest
from types import SimpleNamespace

from tools.check_station_uart import verify


class StationUARTTests(unittest.TestCase):
    def worker(self, *replies):
        frames = (json.dumps({'version': 1, **reply}) + '\n' for reply in replies)
        return SimpleNamespace(stdin=io.BytesIO(), stdout=io.BytesIO(''.join(frames).encode()))

    def test_linux_native_readback_and_redaction(self):
        snapshot = {'ports': [{'key': 'fixture', 'device': 'fixture-node', 'identity': [3, 4, 5]}]}
        worker = self.worker(snapshot, snapshot, {'matches': True})
        report = verify(worker, '/sample', False, 1, 1)
        self.assertEqual(report['matched_ports_per_round'], [1])
        self.assertNotIn('fixture', json.dumps(report))
        frames = [json.loads(line) for line in worker.stdin.getvalue().splitlines()]
        self.assertEqual([frame['mode'] for frame in frames], ['linux-snapshot', 'linux-snapshot', 'linux-match'])
        with self.assertRaises(ValueError):
            verify(self.worker(snapshot, snapshot, {'matches': False}), '/sample', False, 1, 1)

    def test_windows_requires_native_and_stable_identity(self):
        port = {'key': 'fixture', 'device': 'COM7', 'identity': [3, 4, 5]}
        first = {'windows_enumeration': True, 'ports': [port]}
        self.assertEqual(verify(self.worker(first, first), '', True, 1, 1)['matched_ports_per_round'], [1])
        for other in ({'ports': [port]}, {'ports': []}, {'ports': [dict(port, identity=[4, 5, 6])],
                                                        'windows_enumeration': True}):
            with self.assertRaises(ValueError):
                verify(self.worker(first, other), '', True, 1, 1)

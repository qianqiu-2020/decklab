import hashlib
from pathlib import Path
import tempfile
import unittest

from tools.compare_first_install import summarize, verify_artifact


def sample(package, number, size, seconds):
    return {
        'package': package, 'package_sha256': ('a' if package == 'old' else 'b') * 64,
        'round': number, 'image_id': 'fixture-image', 'http_limit_bps': 100_000_000,
        'serial': 'DEMO-001', 'connection_id': 'fixture-connection', 'archive': 'serial.log',
        'anchor': 4, 'utf8_bytes': 7, 'web_and_mcp_line_sha256': 'c' * 64,
        'downloaded_bytes': size, 'owned_allocated_bytes': size * 2,
        'start_to_web_archive_s': seconds, 'start_to_mcp_archive_s': seconds + 1,
    }


class FirstInstallComparisonTest(unittest.TestCase):
    def test_both_readers_and_download_must_meet_the_budget(self):
        previous = sample('old', 1, 100, 9)
        candidate = sample('new', 1, 70, 6)
        self.assertTrue(summarize([previous, candidate], 'old', 'new')['meets_30_percent_in_this_scenario'])
        candidate['start_to_mcp_archive_s'] = 7.01
        self.assertFalse(summarize([previous, candidate], 'old', 'new')['meets_30_percent_in_this_scenario'])

    def test_reject_incomparable_or_empty_receipts(self):
        old = sample('old', 1, 100, 9)
        candidate = sample('new', 1, 50, 4)
        for override in ({'utf8_bytes': 0}, {'anchor': 8}, {'image_id': 'new-os'}, {'round': 2},
                         {'start_to_web_archive_s': float('nan')}, {'package_sha256': 'bad'}):
            with self.subTest(override=override), self.assertRaises(ValueError):
                summarize([old, {**candidate, **override}], 'old', 'new')
        with self.assertRaises(ValueError):
            summarize([old, old, candidate], 'old', 'new')

    def test_different_profiles_or_different_artifact_bytes_are_rejected(self):
        old = {**sample('old', 1, 100, 9), 'install_profile': 'complete'}
        new = {**sample('new', 1, 50, 4), 'install_profile': 'station'}
        with self.assertRaises(ValueError):
            summarize([old, new], 'old', 'new')
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'installer'
            path.write_bytes(b'candidate')
            sha = hashlib.sha256(path.read_bytes()).hexdigest()
            verify_artifact(path, sha, len(b'candidate'))
            for wrong_size in (1, 100):
                with self.subTest(size=wrong_size), self.assertRaises(ValueError):
                    verify_artifact(path, sha, wrong_size)
            path.write_bytes(b'rebuilt')
            with self.assertRaises(ValueError):
                verify_artifact(path, sha, len(b'rebuilt'))

    def test_cold_gate_uses_bytes_of_all_dependency_downloads(self):
        old = dict(sample('old', 1, 100, 9), os_downloaded_bytes=100)
        new = dict(sample('new', 1, 50, 4), os_downloaded_bytes=110)
        report = summarize([old, new], 'old', 'new')
        self.assertEqual(report['metrics']['total_downloaded_bytes']['candidate'], 160)
        self.assertFalse(report['meets_30_percent_in_this_scenario'])
        for wrong in [dict(new, total_downloaded_bytes=50), sample('new', 1, 50, 4)]:
            with self.assertRaises(ValueError):
                summarize([old, wrong], 'old', 'new')

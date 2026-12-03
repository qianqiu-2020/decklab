import hashlib
from copy import deepcopy
import json
from pathlib import Path
import subprocess
import sys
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
    def physical_sample(self, name, size, browser, mcp):
        row = sample(name, 1, size, browser)
        for field in ('archive', 'anchor', 'utf8_bytes', 'web_and_mcp_line_sha256',
                      'start_to_web_archive_s', 'start_to_mcp_archive_s'):
            del row[field]
        marker = hashlib.sha256(name.encode()).hexdigest()
        reader = {'uart_id': 'example-uart-link', 'pid': 21, 'process_start_id': name,
                  'connection_id': name, 'read_handles': 1}
        evidence = {'line_sha256': marker, 'start_off': 20, 'end_off': 40}
        row.update(source_kind='physical-uart', edition='community', platform='linux-amd64', connection_id=name,
                   live={'marker_sha256': marker, 'boot_id': 'example-boot', 'start_ns': 1_000_000_000,
                         'issued_ns': 2_000_000_000, 'browser_visible_ns': int((1 + browser) * 1_000_000_000),
                         'mcp_read_ns': int((1 + mcp) * 1_000_000_000), 'reader_before': reader,
                         'reader_after': dict(reader), 'browser': dict(evidence, protocol='serial-sse', version='Chrome/123.0.0.0'),
                         'mcp': dict(evidence, protocol='streamable-http')})
        return row

    def test_physical_gate_compares_actual_browser_mcp_and_all_downloads(self):
        old = self.physical_sample('old', 100, 20, 25)
        new = self.physical_sample('new', 70, 14, 16)
        result = summarize([old, new], 'old', 'new', require_physical=True)
        self.assertEqual(result['source_kind'], 'physical-uart')
        self.assertEqual(result['verified_output_bytes_per_sample'], [20, 20])
        self.assertEqual(result['metrics']['start_to_browser_live_s']['candidate'], 14)
        self.assertTrue(result['meets_30_percent_in_this_scenario'])
        new['live']['mcp_read_ns'] = 19_000_000_000
        self.assertFalse(summarize([old, new], 'old', 'new', require_physical=True)['meets_30_percent_in_this_scenario'])

    def test_physical_gate_rejects_replay_and_inconsistent_device_evidence(self):
        old = self.physical_sample('old', 100, 20, 25)
        new = self.physical_sample('new', 70, 14, 16)
        for mutation in (
            lambda row: row.update(source_kind='fixture-pty'),
            lambda row: row.update(edition='internal'),
            lambda row: row['live'].update(marker_sha256=old['live']['marker_sha256']),
            lambda row: row['live'].update(issued_ns=0),
            lambda row: row['live']['browser'].update(protocol='archive'),
            lambda row: row['live']['mcp'].update(start_off=21),
            lambda row: row['live']['reader_after'].update(connection_id='fixture-replug'),
        ):
            broken = deepcopy(new)
            mutation(broken)
            with self.assertRaises(ValueError):
                summarize([old, broken], 'old', 'new', require_physical=True)
        for path in ('reader_before', 'reader_after'):
            new['live'][path]['read_handles'] = 2
        with self.assertRaisesRegex(ValueError, 'one reader'):
            summarize([old, new], 'old', 'new', require_physical=True)

    def test_reports_installation_and_post_install_wait_separately_for_each_platform(self):
        for installer in ('install_s', 'apt_s'):
            with self.subTest(installer=installer):
                rows = []
                for number, (total, download, setup) in enumerate(((20, 2, 15), (21, 10, 4), (22, 6, 2)), 1):
                    for package in ('old', 'new'):
                        row = sample(package, number, 100, total)
                        row.update(download_and_verify_s=download)
                        row[installer] = setup
                        rows.append(row)
                metrics = summarize(rows, 'old', 'new')['metrics']
                self.assertEqual(metrics[installer]['candidate'], 4)
                self.assertEqual(metrics['download_and_verify_s']['candidate'], 6)
                self.assertEqual(metrics['installed_to_web_archive_s']['candidate'], 7)
                self.assertEqual(metrics['installed_to_mcp_archive_s']['candidate'], 8)
                rows[0][installer] = 30
                with self.assertRaisesRegex(ValueError, 'predates'):
                    summarize(rows, 'old', 'new')

    def test_both_readers_and_download_must_meet_the_budget(self):
        previous = sample('old', 1, 100, 9)
        candidate = sample('new', 1, 70, 6)
        self.assertTrue(summarize([previous, candidate], 'old', 'new')['meets_30_percent_in_this_scenario'])
        candidate['start_to_mcp_archive_s'] = 7.01
        self.assertFalse(summarize([previous, candidate], 'old', 'new')['meets_30_percent_in_this_scenario'])

    def test_browser_uses_its_own_paired_medians_and_target(self):
        rows = []
        for i, (old_seconds, new_seconds) in enumerate([(18, 10), (20, 14), (22, 16)], 1):
            for payload, seconds in ((sample('old', i, 100, 9), old_seconds),
                                     (sample('new', i, 70, 6), new_seconds)):
                rows.append(dict(payload, start_to_browser_archive_s=seconds, browser_version='Chrome/123.0.0.0',
                                 browser_line_sha256=payload['web_and_mcp_line_sha256']))
        report = summarize(rows, 'old', 'new', require_browser=True)
        self.assertTrue(report['meets_30_percent_in_this_scenario'])
        edge = [dict(row, browser_version='Edg/123.0.0.0') for row in rows]
        self.assertTrue(summarize(edge, 'old', 'new', require_browser=True)['meets_30_percent_in_this_scenario'])
        self.assertEqual(report['browser_version'], 'Chrome/123.0.0.0')
        self.assertEqual(report['metrics']['start_to_browser_archive_s'],
                         {'baseline': 20, 'candidate': 14, 'change_percent': -30.0})
        rows[3]['start_to_browser_archive_s'] = 14.01
        self.assertFalse(summarize(rows, 'old', 'new')['meets_30_percent_in_this_scenario'])

    def test_browser_receipts_reject_missing_mixed_or_unverified_results(self):
        previous, candidate = sample('old', 1, 100, 9), sample('new', 1, 70, 6)
        with self.assertRaisesRegex(ValueError, 'browser receipt'):
            summarize([previous, candidate], 'old', 'new', require_browser=True)
        fields = dict(start_to_browser_archive_s=12, browser_version='Chrome/123.0.0.0',
                      browser_line_sha256=candidate['web_and_mcp_line_sha256'])
        old = {**previous, **fields}
        for field in fields:
            partial = {k: v for k, v in fields.items() if k != field}
            with self.subTest(missing=field), self.assertRaisesRegex(ValueError, 'browser receipt'):
                summarize([{**candidate, **partial}, old], 'old', 'new')
        failures = [{'browser_version': 'unknown'}, {'browser_version': 'Chrome/124.0.0.0'},
                    {'browser_line_sha256': 'd' * 64}, {'start_to_browser_archive_s': float('nan')},
                    {'start_to_browser_archive_s': 0}, {'apt_s': 11, 'download_and_verify_s': 2}]
        for invalid in failures:
            with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                summarize([old, {**candidate, **fields, **invalid}], 'old', 'new')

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

    def test_payload_identity_and_actual_transfer_count(self):
        old = sample('old', 1, 100, 12)
        receipt = {'bytes': 68, 'sha256': 'a' * 64}
        new = dict(sample('new', 1, 5, 6), payload_downloads={'data.wim': receipt})
        report = summarize([old, new], 'old', 'new')
        self.assertEqual(report['metrics']['total_downloaded_bytes']['candidate'], 73)
        self.assertFalse(report['meets_30_percent_in_this_scenario'])
        for payloads in ({'../data.wim': receipt}, {'new': receipt},
                         {'data.wim': receipt, 'DATA.WIM': receipt},
                         {'data.wim': dict(receipt, bytes=0)}):
            with self.subTest(payloads=payloads), self.assertRaises(ValueError):
                summarize([old, dict(new, payload_downloads=payloads)], 'old', 'new')
        changed = dict(new, round=2, payload_downloads={'data.wim': dict(receipt, sha256='d' * 64)})
        with self.assertRaisesRegex(ValueError, 'payload identity'):
            summarize([old, new, dict(old, round=2), changed], 'old', 'new')

    def test_artifact_validation_checks_bytes_of_adjacent_payload(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            old, new, payload = root / 'old', root / 'new', root / 'data.zip'
            old.write_bytes(b'a' * 100)
            new.write_bytes(b'b' * 5)
            payload.write_bytes(b'data')
            samples = [sample('old', 1, 100, 12), sample('new', 1, 5, 6)]
            for row, path in zip(samples, (old, new)):
                row['package_sha256'] = hashlib.sha256(path.read_bytes()).hexdigest()
            samples[1]['payload_downloads'] = {'data.zip': {
                'bytes': 4, 'sha256': hashlib.sha256(payload.read_bytes()).hexdigest()}}
            evidence = root / 'samples.json'
            evidence.write_text(json.dumps(samples), encoding='utf-8')
            compare = Path(__file__).resolve().parents[1] / 'tools' / 'compare_first_install.py'
            args = [sys.executable, str(compare), str(evidence), 'old', 'new', '--artifacts', str(old), str(new)]
            self.assertEqual(subprocess.run(args, capture_output=True).returncode, 0)
            payload.write_bytes(b'edit')
            failed = subprocess.run(args, capture_output=True, text=True)
            self.assertNotEqual(failed.returncode, 0)
            self.assertIn('data.zip', failed.stderr)

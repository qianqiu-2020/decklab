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
        challenge = 'DL-LIVE-' + hashlib.sha256(name.encode()).hexdigest()[:32]
        marker = hashlib.sha256(challenge.encode()).hexdigest()
        reader = {'uart_id': 'example-uart-link', 'pid': 21, 'process_start_id': name,
                  'connection_id': name, 'read_handles': 1, 'package_sha256': row['package_sha256'],
                  'source': 'linux-proc-fd', 'sysfs_device': '/sys/devices/pci0/usb1/1-2/ttyUSB0',
                  'tty': '/dev/ttyUSB0', 'rdev': '188:0', 'exclusive_flock': True}
        evidence = dict(key='example-board', serial=row['serial'], connection_id=name, sha256=marker,
                        armed_off=19, start_off=20, end_off=20 + len(challenge), frame_end_off=61)
        row.update(source_kind='physical-uart', edition='community', platform='linux-amd64', connection_id=name,
                   key='example-board', dependency_state='cold', os_downloaded_bytes=0,
                   install_profile='full' if name == 'old' else 'station',
                   live=dict(marker=challenge, marker_sha256=marker, boot_id='example-boot', start_ns=1_000_000_000,
                             download_verified_ns=1_100_000_000, installer_exited_ns=1_300_000_000,
                             browser_armed_ns=1_600_000_000, mcp_armed_ns=1_500_000_000, issued_ns=2_000_000_000,
                             browser_visible_ns=int((1 + browser)*1e9), mcp_read_ns=int((1 + mcp)*1e9),
                             reader_before=dict(reader, observed_ns=1_600_000_000),
                             reader_after=dict(reader, observed_ns=30_000_000_000),
                             emitter=dict(source='board-console', serial=row['serial'], sha256=marker,
                                          receipt_id='independent-output-' + name),
                             browser_expecting=dict(event='expecting', connection_id=name, off=19),
                             mcp_arm=dict(tool='read_terminal', key='example-board', sid='serial', serial=row['serial'],
                                          connection_id=name, off=19),
                             browser=dict(evidence, source='serial-sse-delta', renderer='visible-xterm-dom',
                                          event='visible', browser='Chrome/123.0.0.0'),
                             mcp=dict(evidence, protocol='streamable-http', tool='read_terminal', sid='serial',
                                      request_off=19, gap=False, truncated_bytes=0)))
        return row

    def test_physical_gate_compares_actual_browser_mcp_and_all_downloads(self):
        old = self.physical_sample('old', 100, 20, 25)
        new = self.physical_sample('new', 70, 14, 16)
        result = summarize([old, new], 'old', 'new', require_physical=True)
        self.assertEqual(result['source_kind'], 'physical-uart')
        self.assertEqual(result['verified_output_bytes_per_sample'], [40, 40])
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
            lambda row: row['live']['browser'].update(source='archive'),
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

    def test_physical_gate_rejects_unobserved_install_sources_and_stale_cursors(self):
        old = self.physical_sample('old', 100, 20, 25)
        new = self.physical_sample('new', 70, 14, 16)
        for changes in (
            ('browser', {'armed_off': 21}), ('mcp', {'armed_off': 21}), ('mcp', {'request_off': 0}),
            ('browser', {'serial': 'OTHER'}), ('browser', {'renderer': 'cached screenshot'}),
            ('mcp', {'tool': 'read_archive_log'}), ('mcp', {'gap': True}), ('mcp', {'truncated_bytes': 2}),
            ('mcp', {'frame_end_off': 22}), ('mcp', {'connection_id': 'old-connection'}),
            ('browser', {'start_off': 4, 'end_off': 44}), ('reader_before', {'tty': '/dev/pts/0'}),
            ('reader_before', {'sysfs_device': '/sys/devices/virtual/tty/pts/0'}),
            ('reader_before', {'package_sha256': 'f'*64}), ('reader_after', {'observed_ns': 5_000_000_000}),
            ('emitter', {'source': 'archive'}), ('emitter', {'serial': 'other'}),
            ('mcp_arm', {'off': 0}), ('browser_expecting', {'off': 0}),
            ('reader_before', {'exclusive_flock': False}), ('reader_after', {'rdev': '188:7'}),
        ):
            field, change = changes
            with self.subTest(field=field, change=change):
                bad = deepcopy(new)
                bad['live'][field].update(change)
                with self.assertRaises(ValueError):
                    summarize([old, bad], 'old', 'new', require_physical=True)
        for change in (dict(issued_ns=1_400_000_000), dict(installer_exited_ns=18_000_000_000)):
            with self.subTest(change=change):
                bad = deepcopy(new)
                bad['live'].update(change)
                with self.assertRaises(ValueError):
                    summarize([old, bad], 'old', 'new', require_physical=True)

    def test_windows_physical_com_uses_its_own_capture_evidence(self):
        rows = [self.physical_sample('old', 100, 20, 25), self.physical_sample('new', 70, 14, 16)]
        for row in rows:
            row['platform'] = 'windows-amd64'
            for name in ('reader_before', 'reader_after'):
                reader = row['live'][name]
                for k in ('rdev', 'tty', 'sysfs_device', 'exclusive_flock'):
                    del reader[k]
                instance = r'USB\VID_1234&PID_0001\EXAMPLE'
                reader.update(source='windows-com-handle', com_port='COM3', share_mode=0,
                              pnp_instance_id=instance, uart_id=instance, collector_pid=20,
                              collector_start_id='10000', process_start_id='10001', boot_id='example-boot')
        self.assertTrue(summarize(rows, 'old', 'new', require_physical=True)['meets_30_percent_in_this_scenario'])
        for field, value in (('collector_start_id', '10002'), ('collector_pid', 22), ('boot_id', 'next-boot')):
            with self.subTest(field=field):
                changed = deepcopy(rows)
                changed[1]['live']['reader_after'][field] = value
                with self.assertRaisesRegex(ValueError, 'collector process or host boot'):
                    summarize(changed, 'old', 'new', require_physical=True)
        for name in ('reader_before', 'reader_after'):
            rows[1]['live'][name]['pnp_instance_id'] = r'ROOT\VIRTUALPORT\0001'
        with self.assertRaises(ValueError):
            summarize(rows, 'old', 'new', require_physical=True)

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

    def test_default_full_and_station_profiles_can_be_paired_explicitly(self):
        old = dict(sample('old', 1, 100, 9), install_profile='complete', edition='community')
        new = dict(sample('new', 1, 50, 4), install_profile='station', edition='community')
        report = summarize([old, new], 'old', 'new', allow_profile_change=True)
        self.assertEqual(report['install_profiles'], {'baseline': 'complete', 'candidate': 'station'})
        for changed in (dict(new, install_profile='desktop'), dict(new, edition='internal')):
            with self.subTest(changed=changed), self.assertRaises(ValueError):
                summarize([old, changed], 'old', 'new', allow_profile_change=True)
        with self.assertRaisesRegex(ValueError, 'profile changed between rounds'):
            summarize([old, new, dict(old, round=2), dict(new, round=2, install_profile='complete')],
                      'old', 'new', allow_profile_change=True)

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

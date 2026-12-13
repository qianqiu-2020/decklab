"""The installed scanner must return the same public page and cursor as the text implementation."""
import os
import subprocess
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from decklab_core import archive_scan, log_archive


GATEWAY = os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY')


class NativeArchiveSearchTests(unittest.TestCase):
    def test_binary_replaced_between_lookup_and_start_uses_open_archive(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(archive_scan, 'MIN_SCAN_BYTES', 1):
            root = Path(tmp)
            log = root / 'serial.log'
            log.write_bytes(b'2026-03-14 10:00:00  U-Boot 2024.10\n' * 30)
            rows = [{'name': log.name, 'kind': 'serial', 'date': '20260314'}]
            with patch.object(archive_scan, 'bundled_gateway', return_value=None):
                expected_boots = log_archive.boot_epochs(tmp, rows)
                expected = log_archive.search_epochs(tmp, expected_boots, 'boot', count_all=True)
            with patch.object(archive_scan, 'bundled_gateway', return_value=root / 'removed-binary'):
                boots = log_archive.boot_epochs(tmp, rows)
                self.assertEqual(boots, expected_boots)
                self.assertEqual(log_archive.search_epochs(tmp, boots, 'boot', count_all=True), expected)

    @unittest.skipUnless(GATEWAY, 'set DECKLAB_TEST_NATIVE_GATEWAY to the binary under test')
    def test_delayed_boot_handoffs_match_reference_after_append(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(archive_scan, 'MIN_SCAN_BYTES', 1):
            path = Path(tmp) / 'serial-20260314.log'
            rows = [{'name': path.name, 'date': '20260314', 'kind': 'serial'}]
            cached = {}
            for block in (b'2026-03-14 10:00:00  sys: 0x10\n'
                          b'2026-03-14 10:00:10  ROM: usb download handler\n',
                          b'2026-03-14 10:02:00  U-Boot SPL 2024.10\n'
                          b'2026-03-14 10:03:00  fastboot_handle_command: continue\n'
                          b'2026-03-14 10:05:00  U-Boot 2024.10\n'
                          b'2026-03-14 10:08:00  Starting kernel ...\n'
                          b'2026-03-14 10:08:01  EFI stub: Booting Linux Kernel...\n'
                          b'2026-03-14 10:08:02  <6>[ 0.000] Booting Linux on CPU 0\n'
                          b'2026-03-14 10:08:03  Linux version 6',
                          b'\n'):
                with path.open('ab') as out:
                    out.write(block)
                reference = {}
                with patch.object(archive_scan, 'bundled_gateway', return_value=None):
                    expected = log_archive.boot_epochs(tmp, rows, reference)
                with patch.object(archive_scan, 'bundled_gateway', return_value=GATEWAY):
                    actual = log_archive.boot_epochs(tmp, rows, cached)
                self.assertEqual(cached, reference)
                self.assertEqual(actual, expected)
                self.assertEqual(len(actual), 1)
            self.assertEqual(len(log_archive.boot_ids(actual[0])), 4)

    @unittest.skipUnless(GATEWAY, 'set DECKLAB_TEST_NATIVE_GATEWAY to the binary under test')
    def test_boot_snapshot_and_incremental_append_match_reference(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            log = root / 'first.log'
            stamps = b'2026-01-02 00:00:01  '
            log.write_bytes(stamps + b'SYS: 0xA2\n' + stamps + b'U-Boot 2024.10\n'
                            + b'kernel output without timestamp\n' * 4200 + stamps + b'[0.0] Linux version 6')
            rows = [{'name': log.name, 'date': '20260102', 'kind': 'serial'}]
            cached, reference_cache = {}, {}
            with patch.object(archive_scan, 'MIN_SCAN_BYTES', 1):
                for extra in (b'', b'\n\x1b[1mU-BOOT SPL 2024.10\n', b'2026-01-01 10:00:00  Linux version 6.0\n'):
                    with log.open('ab') as f:
                        f.write(extra)
                    with patch.object(archive_scan, 'bundled_gateway', return_value=None):
                        expected = log_archive.boot_epochs(tmp, rows, reference_cache)
                    with patch.object(archive_scan, 'bundled_gateway', return_value=GATEWAY):
                        actual = log_archive.boot_epochs(tmp, rows, cached)
                    self.assertEqual(cached, reference_cache)
                    self.assertEqual(actual, expected)

    @unittest.skipUnless(GATEWAY, 'set DECKLAB_TEST_NATIVE_GATEWAY to the binary under test')
    def test_order_pages_unicode_offsets_time_filters_and_anchors(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            first, second = root / 'first.log', root / 'second.log'
            first.write_bytes(b'2026-03-14 10:00:00  U-Boot 2024.10\n'
                              + b'2026-03-14 10:00:01  Kernel ready\r\r\n' * 2800
                              + b'2026-03-14 10:00:02  a\0b ke\x1b[1mrnel\n')
            start = b'2026-03-15 10:00:00  U-Boot 2024.10\n'
            end = (b'2026-03-15 10:00:03  ' + b'a' * 131072 + b' Kernel\n'
                   + '2026-03-15 10:00:05  Kernel Straße\n'.encode()
                   + b'2026-03-15 10:00:05  broken\xe1\x80\n'
                   + b'2026-03-15 10:00:06  \x1b]only a title\x07Kernel')
            for clock in (b'2026-03-15 10:00:01', b'2026-03-09 10:00:01'):
                second.write_bytes(start + (clock + b'  Kernel ready\r\n') * 2200 + end)
                epochs = log_archive.boot_epochs(tmp, [{'name': first.name, 'date': '20260314', 'kind': 'serial'},
                                                       {'name': second.name, 'date': '20260315', 'kind': 'serial'}])
                cases = [('kernel', 0, {'count_all': True}), ('kernel', 1999, {}), ('kernel', 10**25, {}),
                         ('kernel', 5, {'anchor': (first.name, 40000), 'count_all': True}),
                         ('kernel', 0, {'anchor': (second.name, 73), 'since': '2026-03-12',
                                        'until': '2026-03-15 10:00:01'}),
                         ('a\0b', 0, {}), ('\ufffd', 0, {}), ('STRASSE', 0, {}), ('not-here', 0, {})]
                run = subprocess.run
                def successful_scan(*args, **kwargs):
                    self.assertEqual(len(args[0]), 6)
                    self.assertIn('DECKLAB_ARCHIVE_QUERY', kwargs['env'])
                    result = run(*args, **kwargs)
                    self.assertEqual(result.returncode, 0)
                    return result

                for q, offset, params in cases:
                    with self.subTest(clock=clock, q=q, params=params), patch.object(archive_scan, 'MIN_SCAN_BYTES', 1):
                        with patch.object(archive_scan, 'bundled_gateway', return_value=None):
                            expected = log_archive.search_epochs(tmp, epochs, q, offset=offset, limit=4, **params)
                        with patch.object(archive_scan, 'bundled_gateway', return_value=GATEWAY), \
                                patch.object(archive_scan.subprocess, 'run', side_effect=successful_scan) as call:
                            result = log_archive.search_epochs(tmp, epochs, q, offset=offset, limit=4, **params)
                        self.assertTrue(call.called)
                        self.assertEqual(expected, result)

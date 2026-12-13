"""Boot indexing keeps daily files intact while exposing logical boot epochs."""
import hashlib
from pathlib import Path
from types import SimpleNamespace
import tempfile
import unittest
from unittest import mock

from decklab_core.log_archive import boot_epochs, read_epoch, read_line_context, read_preview_page, search_epochs
from decklab_core.archive_io import open_archive
from decklab_core.maintenance import LogMaintenance
from decklab_core.queries import ArchiveQueries
from decklab_core.storage import Store


class LogArchiveTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)

    def files(self):
        return [{'name': path.name, 'kind': 'serial',
                 'date': path.stem[-8:], 'mtime': path.stat().st_mtime}
                for path in sorted(self.root.glob('serial-*.log'))]

    def test_line_link_keeps_exact_utf8_offset_after_archive_grows(self):
        path = self.root / 'serial-20261009.log'
        before = '之前的多字节日志\n'.encode() * 600
        target = '目标：第十一轮唤醒'
        path.write_bytes(before + target.encode() + b'\n' + b'later\n' * 200)
        for _ in range(2):
            data = read_line_context(path, len(before))
            self.assertEqual(data['focus'], len(before))
            self.assertLessEqual(len(data['lines']), 57)
            self.assertIn({'off': len(before), 'text': target}, data['lines'])
            self.assertLess(data['previous_off'], len(before))
            self.assertGreater(data['next_off'], len(before))
            with path.open('ab') as stream:
                stream.write(b'append only\n')
        with self.assertRaises(ValueError):
            read_line_context(path, path.stat().st_size)

    def test_aliases_survive_reopen_and_do_not_rename_the_logs(self):
        name = 'serial-20261009.log'
        path = self.root / name
        path.write_text('2026-10-09 10:00:00  U-Boot 2022.10\n', encoding='utf-8')
        serial = 'SERIAL-A'
        db_path = self.root / 'registry.sqlite3'
        store = Store(db_path)
        self.addCleanup(store.close)
        store.bind({'serial': serial}, '', '')
        manager = SimpleNamespace(store=store)
        device = SimpleNamespace(serial=serial, label='board-a', stable_dir=lambda: str(self.root),
                                 log_files=self.files, boot_epochs=lambda files: boot_epochs(str(self.root), files))
        query = ArchiveQueries(manager, log_root=str(self.root))
        boot = query.execute('logs', {}, device).payload['boots'][0]['id']
        file_binding = {'serial': serial, 'kind': 'file', 'name': name}
        self.assertEqual(query.set_alias(device, dict(file_binding, alias='唤醒记录')).status, 200)
        self.assertEqual(query.set_alias(device, {'serial': serial, 'kind': 'boot', 'name': boot,
                                                   'alias': '第 11 次'}).status, 200)
        self.assertEqual(query.set_alias(device, dict(file_binding, alias='invalid\nname')).status, 400)
        reopened = Store(db_path)
        self.addCleanup(reopened.close)
        query = ArchiveQueries(SimpleNamespace(store=reopened), log_root=str(self.root))
        logs = query.execute('logs', {}, device).payload
        self.assertEqual((logs['files'][0]['name'], logs['files'][0]['alias']), (name, '唤醒记录'))
        self.assertEqual((logs['boots'][0]['id'], logs['boots'][0]['alias']), (boot, '第 11 次'))
        self.assertEqual(query.set_alias(device, dict(file_binding, alias='')).status, 200)
        self.assertEqual(query.execute('logs', {}, device).payload['files'][0]['alias'], '')
        self.assertTrue(path.is_file())

    def test_preview_pages_walk_forward_and_backward_without_gaps(self):
        path = self.root / 'serial-20261009.log'
        expected = ['第 %d 行串口日志' % number for number in range(521)]
        path.write_bytes('\n'.join(expected).encode())
        size = path.stat().st_size
        for before, cursor in ((False, 0), (True, size)):
            result = []
            while (cursor > 0 if before else cursor < size):
                rows, left, right, _ = read_preview_page(path, 0, size, cursor, before)
                self.assertLessEqual(len(rows), 128)
                if before:
                    self.assertLess(left, cursor)
                    result[:0] = [row['text'] for row in rows]
                    cursor = left
                else:
                    self.assertGreater(right, cursor)
                    result.extend(row['text'] for row in rows)
                    cursor = right
            self.assertEqual(result, expected)

    def test_preview_keeps_multibyte_text_when_one_line_exceeds_a_page(self):
        path = self.root / 'long.log'
        line = '串' * 15000
        path.write_bytes(line.encode())
        first, _, offset, size = read_preview_page(path, 0, None)
        second, _, finish, _ = read_preview_page(path, 0, None, offset)
        self.assertEqual(first[0]['text'] + second[0]['text'], line)
        self.assertEqual(finish, size)

    def test_journal_pager_and_shell_echo_do_not_create_boots(self):
        path = self.root / 'serial-20261009.log'
        path.write_bytes(
            b'2026-10-09 10:00:00  [    0.000000] Linux version 6.18.3 board\n'
            + b'2026-10-09 15:39:15  Sep 30 17:20:08 riscv-118 kernel: Linux version 6.18.3\n' * 12
            + b'2026-10-09 15:39:15  root@board:~# echo "Linux version 6.18.3"\n'
            + b'2026-10-09 15:39:15  root@board:~# grep "U-Boot 2022.10" log\n'
            + b'2026-10-09 15:39:15  note: U-Boot SPL 2022.10\n')
        epochs = boot_epochs(str(self.root), self.files())
        self.assertEqual(len(epochs), 1)
        self.assertEqual(epochs[0]['started'], '2026-10-09 10:00:00')
        self.assertEqual(epochs[0]['size'], path.stat().st_size)

    def test_ansi_boot_chain_and_same_second_real_reboot_are_kept(self):
        path = self.root / 'serial-20261009.log'
        path.write_bytes(
            b'2026-10-09 10:00:00  old reboot message\x00sys: 0x10000200\n'
            b'2026-10-09 10:00:00  \x1b[0mU-Boot SPL 2022.10\n'
            b'2026-10-09 10:00:00  U-Boot 2022.10\n'
            b'2026-10-09 10:00:00  [    0.000000] Linux version 6.18.3\n'
            b'2026-10-09 10:00:00  \x00sys: 0x10000200\n'
            b'2026-10-09 10:00:00  U-Boot SPL 2022.10\n'
            b'2026-10-09 10:00:00  U-Boot 2022.10\n'
            b'2026-10-09 10:00:00  [    0.000000] Linux version 6.18.3\n')
        self.assertEqual(len(boot_epochs(str(self.root), self.files())), 2)

    def test_linux_restart_soon_after_firmware_chain_is_a_new_boot(self):
        path = self.root / 'serial-20261009.log'
        path.write_bytes(
            b'2026-10-09 10:00:00  U-Boot 2022.10\n'
            b'2026-10-09 10:00:10  [    0.000000] Linux version 6.18.3\n'
            b'2026-10-09 10:01:00  [    0.000000] Linux version 6.18.3\n')
        self.assertEqual(len(boot_epochs(str(self.root), self.files())), 2)

    def test_delayed_boot_requires_forward_handoff_and_valid_host_times(self):
        path = self.root / 'serial-20261009.log'
        for hint in ('Starting kernel ...', 'EFI stub: Booting Linux Kernel...',
                     '<6>[    0.000000] Booting Linux on hartid 0'):
            with self.subTest(hint=hint):
                path.write_text('2026-10-09 10:00:00  U-Boot 2022.10\n'
                                f'2026-10-09 10:59:50  \x1b[0m  {hint}\n'
                                '2026-10-09 11:00:00  Linux version 6\n'
                                '2026-10-09 11:00:01  Starting kernel ...\n'
                                '2026-10-09 11:00:02  Linux version 6\n', encoding='ascii')
                boots = boot_epochs(str(self.root), self.files())
                self.assertEqual([b['marker'] for b in boots], ['Linux', 'U-Boot'])
        for when, hint, end in (
                ('10:59:49', 'Starting kernel ...', '11:00:00'),
                ('11:00:00', 'Starting kernel ...', '11:00:01'),
                ('10:59:59', 'Starting kernel ...', '10:59:58'),
                ('10:59:59', 'Starting kernel ...', '09:59:59'),
                ('10:59:59', 'shell# echo Starting kernel ...', '11:00:00'),
                ('10:59:59', '[0.100] Booting Linux on hartid 1', '11:00:00'),
                ('10:59:59', 'ROM: usb download handler', '11:00:00'),
                ('99:99:99', 'EFI stub: Booting Linux', '11:00:00')):
            with self.subTest(when=when, hint=hint, end=end):
                path.write_text('2026-10-09 10:00:00  U-Boot 2022.10\n'
                                f'2026-10-09 {when}  {hint}\n'
                                f'2026-10-09 {end}  Linux version 6\n', encoding='ascii')
                self.assertEqual(len(boot_epochs(str(self.root), self.files())), 2)

    def test_download_hints_expire_at_the_next_real_banner(self):
        path = self.root / 'serial-20261009.log'
        path.write_bytes(b'2026-10-09 10:00:00  sys: 0x01\n'
                         b'2026-10-09 10:00:01  ROM: usb download handler\n'
                         b'2026-10-09 10:05:01  U-Boot SPL 2022.10\n'
                         b'2026-10-09 10:06:01  U-Boot 2022.10\n'
                         b'2026-10-09 10:07:00  fastboot_handle_command: continue\n'
                         b'2026-10-09 10:08:00  U-Boot 2022.10\n')
        boots = boot_epochs(str(self.root), self.files())
        self.assertEqual([b['marker'] for b in boots], ['U-Boot', 'U-Boot', 'Boot ROM'])

    def test_delayed_boot_preserves_old_links_alias_and_retention_across_midnight(self):
        first = self.root / 'serial-20261009.log'
        second = self.root / 'serial-20261010.log'
        first.write_bytes(b'2026-10-09 23:50:00  U-Boot SPL 2022.10\n'
                          b'2026-10-09 23:51:00  fastboot_handle_command: continue 0\n'
                          b'2026-10-09 23:52:00  U-Boot 2022.10\n'
                          b'2026-10-09 23:59:58  Starting kernel ...\n')
        second.write_bytes(b'2026-10-10 00:00:01  Linux version 6\n')
        old = 'boot-' + hashlib.sha256(f'{second.name}:0'.encode()).hexdigest()[:16]
        store = Store(self.root / 'registry.sqlite3')
        self.addCleanup(store.close)
        serial = 'SERIAL-A'
        store.bind({'serial': serial}, '', '')
        store.set_log_alias(serial, 'boot', old, 'old name')
        device = SimpleNamespace(serial=serial, key='fixture', label='fixture', stable_dir=lambda: str(self.root),
                                 log_files=self.files, boot_epochs=lambda files=None, directory=None:
                                 boot_epochs(str(self.root), files or self.files()))
        manager = SimpleNamespace(store=store, resolve=lambda key: device)
        query = ArchiveQueries(manager, log_root=str(self.root))
        boot, = query.execute('logs', {}, device).payload['boots']
        self.assertTrue(boot['cross_day'])
        self.assertEqual(boot['alias'], 'old name')
        self.assertNotIn('_legacy_ids', boot)
        self.assertNotEqual(boot['id'], old)
        read = query.execute('boot-log', {'id': old}, device)
        self.assertEqual(read.payload['data'], second.read_text())
        self.assertEqual(read.payload['id'], old)
        combined = query.execute('boot-log', {'id': boot['id']}, device)
        self.assertEqual(combined.payload['data'], first.read_text() + second.read_text())
        compared = query.compare(dict(left_key=device.key, right_key=device.key, left_serial=serial,
                                      right_serial=serial, left_id=old, right_id=boot['id']))
        self.assertEqual(compared.status, 200)
        self.assertNotIn('_legacy_ids', compared.payload['left']['boot'])
        protected = LogMaintenance._marked_files(store, device, str(self.root), {})
        self.assertEqual(protected, {first.name, second.name})
        request = dict(serial=serial, kind='boot', name=boot['id'], alias='')
        self.assertEqual(query.set_alias(device, request).status, 200)
        self.assertNotIn(('boot', old), store.log_aliases(serial))

    def test_search_reads_full_history_and_cross_day_parts_with_pagination(self):
        (self.root / 'serial-20260920.log').write_bytes(
            b'2026-09-20 10:00:00  U-Boot 2024.10\n'
            + b'x' * 70000 + b'\n'
            + b'2026-09-20 23:59:00  PA\x1b[31mNIC old\x1b[0m\n')
        (self.root / 'serial-20260921.log').write_bytes(
            b'2026-09-21 00:01:00  panic across midnight\n'
            b'2026-09-21 10:00:00  U-Boot 2024.10\n'
            b'2026-09-21 10:00:02  panic new\n')
        epochs = boot_epochs(str(self.root), self.files())
        page = search_epochs(str(self.root), epochs, 'panic', limit=2)
        self.assertEqual([row['number'] for row in page['results']], [2, 1])
        self.assertEqual([row['at'] for row in page['results']], ['2026-09-21 10:00:02', '2026-09-21 00:01:00'])
        self.assertTrue(page['more'])
        counted = search_epochs(str(self.root), epochs, 'panic', limit=2, count_all=True)
        self.assertEqual(counted, dict(page, total=3))
        rest = search_epochs(str(self.root), epochs, 'panic', offset=page['next_offset'], limit=2)
        self.assertEqual(len(rest['results']), 1)
        self.assertEqual(rest['results'][0]['date'], '2026-09-20')
        self.assertNotIn('\x1b', rest['results'][0]['excerpt'])
        self.assertEqual(rest['results'][0]['id'], page['results'][1]['id'])
        self.assertFalse(rest['more'])
        self.assertEqual(rest['total'], 3)

    def test_search_filters_line_timestamps_before_paginating_across_days(self):
        (self.root / 'serial-20260920.log').write_bytes(
            b'2026-09-20 10:00:00  U-Boot 2024.10\n'
            b'2026-09-20 23:00:00  panic before\n'
            b'2026-09-20 23:59:00  panic at start\n'
            b'panic with no timestamp\n')
        second_day = b'2026-09-21 00:00:00  unrelated\n'
        name = 'serial-20260921.log'
        (self.root / name).write_bytes(second_day +
            b'2026-09-21 00:01:00  PANIC at end\n'
            b'2026-09-21 00:01:01  panic after\n')
        epochs = boot_epochs(str(self.root), self.files())
        bounds = dict(since='2026-09-20 23:59:00', until='2026-09-21 00:01:00')
        first = search_epochs(str(self.root), epochs, 'panic', limit=1, **bounds)
        self.assertEqual([(r['at'], r['file'], r['file_off'], r['line']) for r in first['results']],
                         [(bounds['until'], name, len(second_day), 6)])
        self.assertTrue(first['more'])
        last = search_epochs(str(self.root), epochs, 'panic', limit=1, offset=1, **bounds)
        self.assertEqual(last['total'], 2)
        self.assertEqual(last['results'][0]['at'], bounds['since'])
        past = search_epochs(str(self.root), epochs, 'panic', offset=40, **bounds)
        self.assertEqual((past['results'], past['total']), ([], 2))

    def test_pages_keep_the_original_head_when_matching_lines_arrive(self):
        path = self.root / 'serial-20260920.log'
        path.write_bytes(b'2026-09-20 08:00:00  U-Boot 2024.10\n'
                         b'2026-09-20 09:00:00  match first\n'
                         b'2026-09-20 09:00:00  match second\n'
                         b'2026-09-20 09:00:00  match third\n')
        indexed = boot_epochs(str(self.root), self.files())
        first = search_epochs(str(self.root), indexed, 'match', limit=2)
        head = first['results'][0]
        self.assertTrue(head['excerpt'].endswith('match third'))
        with path.open('ab') as file:
            file.write(b'2026-09-20 09:00:00  match appended\n')
        indexed = boot_epochs(str(self.root), self.files())
        anchor = (head['file'], head['file_off'])
        count = search_epochs(str(self.root), indexed, 'match', limit=1, count_all=True, anchor=anchor)
        self.assertEqual(count['total'], 3)
        second = search_epochs(str(self.root), indexed, 'match', offset=2, limit=2, anchor=anchor)
        self.assertTrue(second['results'][0]['excerpt'].endswith('match first'))

    def test_clock_correction_still_sorts_matches_by_capture_time(self):
        (self.root / 'serial-20260919.log').write_bytes(b'2026-09-19 08:00:00  U-Boot 2024.10\n'
                                                      b'2026-09-19 09:00:00  match yesterday\n')
        path = self.root / 'serial-20260920.log'
        path.write_bytes(b'2026-09-20 08:00:00  U-Boot 2024.10\n'
                         b'2026-09-20 09:00:00  match later\n'
                         b'2026-09-20 08:25:00  match earlier\n')
        indexed = boot_epochs(str(self.root), self.files())
        def open_today(filename):
            self.assertTrue(filename.endswith(path.name), 'first page should skip the older file')
            return open_archive(filename)
        with mock.patch('decklab_core.log_archive.open_archive', side_effect=open_today):
            first = search_epochs(str(self.root), indexed, 'match', limit=1)
        self.assertNotIn('total', first)
        self.assertEqual(first['results'][0]['at'], '2026-09-20 09:00:00')
        head = first['results'][0]
        last = search_epochs(str(self.root), indexed, 'match', offset=1, limit=1,
                             anchor=(head['file'], head['file_off']))
        self.assertEqual(last['results'][0]['at'], '2026-09-20 08:25:00')
        self.assertEqual(last['total'], 3)

    def test_search_is_literal_and_unicode_and_stays_in_boot_ranges(self):
        (self.root / 'serial-20260920.log').write_text(
            '启动失败 before collection marker\n'
            '2026-09-20 10:00:00  U-Boot 2024.10\n'
            '2026-09-20 10:00:01  启动失败 foo.bar\n'
            '2026-09-20 10:00:02  Kernel\n'
            '2026-09-20 10:00:03  Kernel\n')
        epochs = boot_epochs(str(self.root), self.files())
        self.assertEqual(len(search_epochs(str(self.root), epochs, '启动失败')['results']), 1)
        self.assertEqual(len(search_epochs(str(self.root), epochs, 'foo.bar')['results']), 1)
        self.assertFalse(search_epochs(str(self.root), epochs, 'foo.*')['results'])
        counted = search_epochs(str(self.root), epochs, 'kernel', limit=1, count_all=True)
        self.assertEqual(counted['total'], 2)
        self.assertEqual(len(counted['results']), 1)

    def test_multiple_boots_per_day_and_one_boot_across_midnight(self):
        (self.root / 'serial-20260920.log').write_bytes(
            b'2026-09-20 10:00:00  U-Boot SPL 2022.10\n'
            b'2026-09-20 10:00:03  first boot\n'
            b'2026-09-20 23:59:59  \x00sys: 0x10000200\n')
        (self.root / 'serial-20260921.log').write_bytes(
            b'2026-09-21 00:00:00  U-Boot SPL 2022.10\n'
            b'2026-09-21 00:00:04  second boot continues\n')

        epochs = boot_epochs(str(self.root), self.files())
        self.assertEqual(len(epochs), 2)
        newest, oldest = epochs
        self.assertEqual((newest['number'], newest['files'], newest['cross_day']), (2, 2, True))
        self.assertEqual(newest['dates'], ['2026-09-20', '2026-09-21'])
        self.assertEqual(oldest['dates'], ['2026-09-20'])
        self.assertFalse(oldest['cross_day'])
        self.assertIn(b'second boot continues', read_epoch(str(self.root), newest))
        self.assertNotIn(b'first boot', read_epoch(str(self.root), newest))
        self.assertIn(b'first boot', read_epoch(str(self.root), oldest))

    def test_full_uboot_banner_does_not_double_count_spl(self):
        path = self.root / 'serial-20260921.log'
        path.write_bytes(b'2026-09-21 08:00:00  U-Boot SPL 2022.10\n'
                         b'2026-09-21 08:00:01  U-Boot 2022.10\n')
        self.assertEqual(len(boot_epochs(str(self.root), self.files())), 1)

    def test_next_day_reboot_does_not_make_previous_boot_cross_day(self):
        (self.root / 'serial-20260920.log').write_bytes(
            b'2026-09-20 23:00:00  U-Boot 2024.10\n'
            b'2026-09-20 23:00:01  running\n')
        (self.root / 'serial-20260921.log').write_bytes(
            b'2026-09-21 08:00:00  U-Boot 2024.10\n')
        newest, oldest = boot_epochs(str(self.root), self.files())
        self.assertEqual(oldest['dates'], ['2026-09-20'])
        self.assertFalse(oldest['cross_day'])
        self.assertEqual(newest['dates'], ['2026-09-21'])

    def test_linux_only_boot_is_counted_without_spl_or_uboot(self):
        path = self.root / 'serial-20260921.log'
        path.write_bytes(b'2026-09-21 08:00:00  Linux version 6.18.0 board\n'
                         b'2026-09-21 09:00:00  Linux version 6.18.0 board\n')
        self.assertEqual([x['marker'] for x in boot_epochs(str(self.root), self.files())],
                         ['Linux', 'Linux'])

    def test_unchanged_archives_are_not_read_again(self):
        path = self.root / 'serial-20260921.log'
        path.write_bytes(b'2026-09-21 08:00:00  U-Boot 2024.10\n')
        cache = {}
        self.assertEqual(len(boot_epochs(str(self.root), self.files(), cache=cache)), 1)
        with mock.patch('decklab_core.log_archive.open_archive', side_effect=AssertionError('archive rescanned')):
            self.assertEqual(len(boot_epochs(str(self.root), self.files(), cache=cache)), 1)
        with path.open('ab') as output:
            output.write(b'2026-09-21 09:00:00  Linux version 6.18.0\n')
        self.assertEqual(len(boot_epochs(str(self.root), self.files(), cache=cache)), 2)

    def test_growing_archive_reads_only_new_complete_lines(self):
        path = self.root / 'serial-20260921.log'
        path.write_bytes(b'2026-09-21 08:00:00  U-Boot 2024.10\n' + b'x' * 200000 + b'\n')
        cache = {}
        self.assertEqual(len(boot_epochs(str(self.root), self.files(), cache=cache)), 1)
        previous_end = cache[path.name][3]
        with path.open('ab') as output:
            output.write(b'2026-09-21 09:00:00  Linux version 6.18.0\n')
        seeks = []
        real_open = open_archive
        class TrackedFile:
            def __init__(self, filename):
                self.source = real_open(filename)
            def __enter__(self):
                return self
            def __exit__(self, *args):
                self.source.close()
            def seek(self, offset):
                seeks.append(offset)
                return self.source.seek(offset)
            def readline(self, size):
                return self.source.readline(size)
        with mock.patch('decklab_core.log_archive.open_archive', side_effect=TrackedFile):
            self.assertEqual(len(boot_epochs(str(self.root), self.files(), cache=cache)), 2)
        self.assertEqual(seeks, [previous_end])
        self.assertGreater(cache[path.name][3], 200000)

    def test_incomplete_boot_banner_is_indexed_after_newline(self):
        path = self.root / 'serial-20260921.log'
        path.write_bytes(b'2026-09-21 08:00:00  U-Boot 2024.')
        cache = {}
        self.assertEqual(boot_epochs(str(self.root), self.files(), cache=cache), [])
        with path.open('ab') as output:
            output.write(b'10\n')
        self.assertEqual(len(boot_epochs(str(self.root), self.files(), cache=cache)), 1)


if __name__ == '__main__':
    unittest.main()

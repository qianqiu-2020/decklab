"""Archive writer can run without a Device, Manager, registry or transport."""
from datetime import datetime
from pathlib import Path
import tempfile
import unittest
from unittest import mock

from decklab_core.serial_log import SerialLog


class SerialLogTests(unittest.TestCase):
    def make_log(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        log = SerialLog(lambda: directory.name)
        self.addCleanup(log.close)  # Close before directory cleanup, including failed assertions.
        return log

    def test_preview_keeps_three_timestamped_lines_and_ignores_history_and_internal_output(self):
        log = self.make_log()
        with mock.patch('decklab_core.serial_log.time.time', return_value=10):
            log.consume(b'old\n')
        with mock.patch('decklab_core.serial_log.time.time', return_value=20):
            log.consume('first\n--- 历史结束 ---\nsecond\n\n'.encode())
        with mock.patch('decklab_core.serial_log.time.time', return_value=30):
            log.consume(b'internal\n', internal=True)
            log.consume(b'\x1b[31mlog', received=True)
            log.consume(b'in:\x1b[0m', received=True)
        self.assertEqual(log.recent_output(), [
            {'text': 'first', 'at': 20}, {'text': 'second', 'at': 20}, {'text': 'login:', 'at': 30},
        ])

    def test_status_does_not_split_decoder_and_close_flushes_partial_line(self):
        log = self.make_log()
        raw = '中文 partial'.encode()
        self.assertEqual(log.consume(raw[:1]), '')
        self.assertIsNone(log.consume(b'local status', received=False))
        self.assertEqual(log.consume(raw[1:]), '中文 partial')
        log.close()
        text = Path(log.logpath).read_text(encoding='utf-8')
        self.assertIn('local status', text)
        self.assertIn('中文 partial', text)
        self.assertNotIn('\ufffd', text)

    def test_archive_preview_keeps_original_times_and_reads_only_serial_logs(self):
        log = self.make_log()
        root = Path(log.directory())
        previous = root / 'serial-20261201.log'
        previous.write_text('2026-12-01 23:38:01  ' + 'x' * 18000 + '\n'
                            '2026-12-01 23:38:02  first\n2026-12-01 23:38:03  second\n',
                            encoding='utf-8')
        current = root / 'serial-test-serial-20261202.log'
        current.write_text('2026-12-02 01:10:01  third\n2026-12-02 01:10:02  *** local status ***\n'
                           '2026-12-02 01:10:03  --- 历史结束 ---\n', encoding='utf-8')
        (root / 'ssh-demo-20261202.log').write_text('2026-12-02 01:10:04  ssh output\n', encoding='utf-8')
        preview = log.archived_output(str(root))
        times = ['2026-12-01 23:38:02', '2026-12-01 23:38:03', '2026-12-02 01:10:01']
        self.assertEqual(preview, [{'text': label, 'at': datetime.fromisoformat(at).timestamp(), 'archived': True}
                                   for label, at in zip(('first', 'second', 'third'), times)])
        with mock.patch.object(log, '_archive_tail', side_effect=AssertionError('unexpected disk scan')):
            self.assertIs(log.archived_output(str(root)), preview)
        self.assertEqual(log.recent_output(), [], 'archived text must never enter the live terminal preview')

    def test_write_failure_preserves_decoded_output_and_next_write_recovers(self):
        log = self.make_log()
        with mock.patch.object(log, 'opener', side_effect=OSError('disk full')):
            self.assertEqual(log.consume(b'first\n'), 'first\n')
        self.assertEqual(log.log_error, 'disk full')
        self.assertIsNone(log.logf)
        self.assertEqual(log.consume(b'second\n'), 'second\n')
        self.assertEqual(log.log_error, '')
        self.assertIn('second', Path(log.logpath).read_text(encoding='utf-8'))

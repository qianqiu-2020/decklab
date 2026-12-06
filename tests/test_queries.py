"""Archive/query contracts use real temporary files and no devices."""
import base64
import io
import json
import os
from pathlib import Path
import tempfile
import threading
import time
import types
import unittest
from unittest import mock
from datetime import datetime

from decklab_core.queries import ArchiveQueries, ArchiveDownload, SessionQueries
from decklab_core.archive_io import open_archive
from decklab_core.command_archive import CommandArchive
from decklab_core.serial_log import SerialLog
from decklab_core.native_board_tasks import NativeBoardTaskStore
from decklab_core import web


class QueryTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.data = b'U-Boot\nready\n' + b'line\n' * 15000
        self.file = self.root / 'serial-20261001.log'
        self.file.write_bytes(self.data)
        self.boot = {'id': 'boot1', 'number': 1, 'size': len(self.data), 'started': '2026-10-01',
                     'parts': [{'file': self.file.name, 'start': 0, 'end': len(self.data), 'line_end': 15002}]}
        self.device = mock.Mock(key='board', label='board', serial='SN1', dev='/fake/tty', terminal=None)
        self.device.log_lock = threading.RLock()
        self.device.log_files.return_value = [{'name': self.file.name, 'size': len(self.data)}]
        self.device.boot_epochs.return_value = [self.boot]
        self.device.stable_dir.return_value = str(self.root)
        self.manager = types.SimpleNamespace(resolve=lambda key: self.device, store=mock.Mock())
        self.manager.store.log_aliases.return_value = {}
        self.queries = ArchiveQueries(self.manager, log_root=str(self.root.parent))

    def http(self, action, params):
        from urllib.parse import urlencode
        handler = web.Handler.__new__(web.Handler)
        handler.path = '/api/' + action + '?' + urlencode(dict(params, key='board', serial='SN1'))
        handler.headers = {}
        handler.wfile = io.BytesIO()
        handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()
        with mock.patch.object(web, 'MGR', self.manager), mock.patch.object(web, 'LOG_ROOT', str(self.root.parent)):
            handler.do_GET()
        payload = json.loads(handler.wfile.getvalue())
        payload.pop('key', None)
        return handler.send_response.call_args.args[0], payload

    def test_listing_does_not_mutate_cached_boot_parts(self):
        result = self.queries.execute('logs', {}, self.device)
        self.assertNotIn('parts', result.payload['boots'][0])
        self.assertIn('parts', self.boot)
        self.assertEqual(self.http('logs', {}), (result.status, result.payload))
        self.assertIn('parts', self.boot)

    def test_task_window_checks_board_and_returns_only_the_task_time_range(self):
        def stamp(second):
            return time.strftime('%Y-%m-%d %H:%M:%S', time.localtime(second))

        now = time.mktime((2026, 10, 1, 12, 0, 0, 0, 0, -1))
        data = ''.join(f'{stamp(at)}  {label}\n' for at, label in
                       [(now - 40, 'before'), (now - 10, 'during'), (now + 10, 'after')])
        self.file.write_text(data, encoding='utf-8')
        self.device.log_files.return_value = [{'name': self.file.name, 'kind': 'serial', 'date': stamp(now)[:10]}]
        self.manager.tasks = mock.Mock()
        store = self.manager.tasks.store
        store.get.return_value = {'actor': 'web', 'created': now - 20, 'updated': now}
        store.visible_serial.return_value = True
        params = {'task_window': '1' * 24}
        result = self.queries.execute('logs', params, self.device)
        self.assertIn('during', result.payload['data'])
        self.assertNotIn('before', result.payload['data'])
        self.assertNotIn('after', result.payload['data'])
        self.assertEqual(self.queries.execute('logs', params, self.device, actor='other').status, 404)
        self.assertEqual(self.queries.execute('logs', params, self.device, allow_connection_history=False).status, 403)
        store.visible_serial.return_value = False
        self.assertEqual(self.queries.execute('logs', params, self.device).status, 404)

    def test_go_task_window_uses_same_target_visibility(self):
        owner = mock.Mock()
        self.manager.tasks = types.SimpleNamespace(store=NativeBoardTaskStore(owner))
        params = {'task_window': '7' * 24}
        task = {'actor': 'web', 'created': 1, 'updated': 2, 'kind': 'serial-command',
                'targets': [{'serial': 'SN1'}], 'board_targets': ['SN1']}
        with mock.patch.object(self.queries, 'serial_interval', return_value={'data': 'authorized output'}) as read:
            owner.query.return_value = {'task': task}
            allowed = self.queries.execute('logs', params, self.device)
            self.assertEqual((allowed.status, allowed.payload['data']), (200, 'authorized output'))
            owner.query.return_value = {'task': dict(task, board_targets=['another-board'])}
            self.assertEqual(self.queries.execute('logs', params, self.device).status, 404)
            pending = dict(task, kind='identify', board_targets=[], targets=[{'serial': ''}])
            owner.query.return_value = {'task': dict(pending, result={'serial': 'another-board'})}
            self.assertEqual(self.queries.execute('logs', params, self.device).status, 404)
            owner.query.return_value = {'task': dict(pending, result={'serial': 'SN1'})}
            self.assertEqual(self.queries.execute('logs', params, self.device, actor='other').status, 404)
            self.assertEqual(self.queries.execute('logs', params, self.device).status, 200)
            self.assertEqual(read.call_count, 2)

    def test_preview_full_read_and_boot_read_match_http(self):
        for action, params in [('log', {'file': self.file.name}),
                               ('log', {'file': self.file.name, 'full': '1'}),
                               ('boot-log', {'id': 'boot1'})]:
            result = self.queries.execute(action, params, self.device)
            self.assertEqual(self.http(action, params), (result.status, result.payload))
            expected = self.data[-65536:] if action == 'log' and not params.get('full') else self.data
            self.assertEqual(base64.b64decode(result.payload['data_b64']), expected)

    def test_preview_seek_uses_total_byte_position_across_boot_parts(self):
        next_file = self.root / 'serial-20261002.log'
        next_file.write_bytes('无关行\n新一行\n下一行\n'.encode())
        first_length = len(self.data) - 7
        second_start = len('无关行\n'.encode())
        total = first_length + next_file.stat().st_size - second_start
        self.boot['parts'].append({'file': next_file.name, 'start': second_start,
                                   'end': next_file.stat().st_size})
        self.boot['parts'][0]['start'] = 7
        params = {'id': 'boot1', 'view': 'preview', 'seek': str(first_length + 2)}
        status, result = self.http('boot-log', params)
        self.assertEqual(status, 200)
        self.assertEqual(result['range'], {'start': first_length, 'end': total, 'size': total})
        self.assertEqual(result['lines'][0], {'off': second_start, 'text': '新一行'})
        self.assertEqual(result['previous'], {'file': self.file.name, 'off': len(self.data), 'before': '1'})
        self.assertIsNone(result['next'])
        self.assertEqual(self.http('boot-log', dict(params, seek='-1'))[0], 400)

    def test_daily_preview_seek_to_end_loads_the_tail_only(self):
        status, result = self.http('log', {'file': self.file.name, 'view': 'preview', 'seek': str(len(self.data))})
        self.assertEqual(status, 200)
        self.assertEqual(result['range']['size'], len(self.data))
        self.assertEqual(result['range']['end'], len(self.data))
        self.assertGreater(result['range']['start'], 0)
        self.assertEqual(len(result['lines']), 128)
        self.assertIsNone(result['next'])

    def test_current_daily_archive_follows_new_bytes(self):
        self.device.logpath = str(self.file)
        params = {'file': self.file.name, 'view': 'preview'}
        with mock.patch('decklab_core.queries.time.strftime', return_value='20261001'):
            self.assertEqual(self.http('logs', {})[1]['current_serial_log'], self.file.name)
            _, page = self.http('log', dict(params, tail=1, complete='auto'))
            self.assertTrue(page['current'])
            end = page['range']['end']
            self.assertEqual(end, len(self.data))
            self.assertEqual(self.http('log', dict(params, after=end))[1]['lines'], [])
            with self.file.open('ab') as output:
                output.write(b'appended\n')
            _, updated = self.http('log', dict(params, after=end))
            self.assertEqual(updated['lines'], [{'off': end, 'text': 'appended'}])
        with mock.patch('decklab_core.queries.time.strftime', return_value='20261002'):
            self.assertFalse(self.http('log', dict(params, after=updated['range']['end']))[1]['current'])

    def test_current_boot_can_follow_into_the_next_daily_file(self):
        params = {'id': 'boot1', 'view': 'preview'}
        _, page = self.http('boot-log', dict(params, tail=1))
        self.assertTrue(page['current'])
        newest = self.root / 'serial-20261002.log'
        newest.write_bytes(b'continued boot\n')
        self.boot['parts'].append({'file': newest.name, 'start': 0, 'end': newest.stat().st_size})
        _, appended = self.http('boot-log', dict(params, after=page['range']['end']))
        self.assertTrue(appended['current'])
        self.assertEqual(appended['file'], newest.name)
        self.assertEqual(appended['lines'], [{'off': 0, 'text': 'continued boot'}])
        self.assertEqual(appended['range']['start'], len(self.data))

    def test_adaptive_preview_loads_small_files_and_keeps_large_files_paged(self):
        params = {'file': self.file.name, 'view': 'preview', 'complete': 'auto'}
        for data, lines in ((b'sample\n' * 2000 + b'last line', 2001),
                            (b'line\n' * 4097, None), (b'x' * (512 * 1024 + 1), None)):
            with self.subTest(size=len(data)):
                self.file.write_bytes(data)
                status, result = self.http('log', params)
                self.assertEqual(status, 200)
                self.assertEqual(result['range']['size'], len(data))
                if lines is None:
                    self.assertFalse(result.get('complete'))
                    self.assertLessEqual(len(result['lines']), 128)
                    self.assertIsNotNone(result['next'])
                else:
                    self.assertTrue(result['complete'])
                    self.assertEqual(len(result['lines']), lines)
                    self.assertEqual(result['lines'][-1]['text'], 'last line')
                    self.assertIsNone(result['next'])

    def test_adaptive_boot_preview_keeps_each_rows_file_and_offset(self):
        self.file.write_bytes(b'skip\nready\n')
        second = self.root / 'serial-20261002.log'
        second.write_bytes(b'skip\nstart\n')
        self.boot['parts'] = [{'file': path.name, 'start': 5, 'end': 11} for path in (self.file, second)]
        params = {'id': 'boot1', 'view': 'preview', 'complete': 'auto', 'file': second.name, 'off': '5'}
        status, result = self.http('boot-log', params)
        self.assertEqual(status, 200)
        self.assertTrue(result['complete'])
        self.assertEqual(result['lines'], [
            {'file': self.file.name, 'off': 5, 'archive_off': 0, 'text': 'ready'},
            {'file': second.name, 'off': 5, 'archive_off': 6, 'text': 'start'},
        ])
        self.assertEqual(self.http('boot-log', dict(params, off='12'))[0], 400)

    def test_live_share_survives_leaving_the_tail_with_duplicate_text(self):
        log = SerialLog(lambda: str(self.root))
        self.addCleanup(log.close)
        self.file.write_bytes(b'')
        with mock.patch('decklab_core.serial_log.time.strftime', return_value='20261001'):
            log.open()
        self.device.logpath = str(self.file)
        self.device.log_lock = log.log_lock
        log.opener = lambda: None  # Keep the fixture's date while appending test bytes.
        live = {'view': 'live'}
        log.consume(b'same row\nsecond row\nsame')
        status, first = self.http('log', live)
        self.assertEqual(status, 200)
        self.assertEqual(len(first['lines']), 2)
        log.consume(b' row\n')
        _, second = self.http('log', live)
        shared = second['lines'][-1]
        self.assertNotEqual(shared['off'], first['lines'][0]['off'])
        log.consume(b'filler\n' * 160)
        _, recent = self.http('log', live)
        self.assertEqual(len(recent['lines']), 128)
        self.assertNotIn(shared['off'], {row['off'] for row in recent['lines']})
        status, archive = self.http('log', {'view': 'preview', 'file': first['file'], 'off': shared['off']})
        self.assertEqual(status, 200)
        self.assertEqual(archive['lines'][0], shared)
        denied = self.queries.execute('log', live, self.device, allow_connection_history=False)
        self.assertEqual(denied.status, 403)

    def test_live_preview_only_offers_real_line_starts_for_sharing(self):
        self.device.logpath = str(self.file)
        payload = b'x' * (32 * 1024 + 1) + b'\n'
        self.file.write_bytes(payload)
        params = {'view': 'live'}
        self.assertEqual(self.http('log', params)[1]['lines'], [])
        with self.file.open('ab') as output:
            output.write(b'shareable line\n')
        self.assertEqual(self.http('log', params)[1]['lines'],
                         [{'off': len(payload), 'text': 'shareable line'}])

    def test_search_pages_actual_boot_ranges_and_preserves_cached_parts(self):
        result = self.queries.execute('boot-search', {'q': 'line', 'offset': 3, 'limit': 2}, self.device)
        self.assertEqual(result.status, 200)
        self.assertEqual(len(result.payload['results']), 2)
        self.assertTrue(result.payload['more'])
        self.assertEqual(self.http('boot-search', {'q': 'line', 'offset': 3, 'limit': 2}),
                         (result.status, result.payload))

    def test_command_views_include_prior_serial_ssh_and_adb_archives(self):
        self.device.command_archive = CommandArchive()
        serial = b'2026-10-01 10:00:00  root@board:~# uname -a\n'
        self.file.write_bytes(serial + b'2026-10-01 10:00:03  root@board:~#  hidden command\n'
                              b'2026-10-01 10:00:04  root@board:~# TOKEN=private tool\n')
        ssh = self.root / 'ssh-session-20261002.log'
        ssh.write_bytes(b'2026-10-02 10:00:00  demo@board:~$ uname -a\n')
        adb = self.root / 'adb-session-20261003.log'
        adb.write_bytes(b'2026-10-03 10:00:00  tablet:/ $ getprop\n')
        self.device.log_files.return_value = [{'name':path.name,'kind':kind,'date':day} for path,kind,day in (
            (self.file,'serial','2026-10-01'), (ssh,'ssh','2026-10-02'), (adb,'adb','2026-10-03'))]
        status, history = self.http('commands', dict(view='history', offset=1, limit=2))
        self.assertEqual((status, history['total']), (200, 3))
        self.assertEqual([(row['kind'], row['file'], row['off']) for row in history['commands']],
                         [('ssh', ssh.name, 0), ('serial', self.file.name, 0)])
        status, latest = self.http('commands', dict(view='history', limit=1))
        self.assertEqual((status, latest['commands'][0]['kind'], latest['commands'][0]['command']), (200, 'adb', 'getprop'))
        recorded_time = datetime(2026, 10, 2, 10).timestamp()
        self.manager.store.commands.return_value = [{'command':'uname -a','use_count':1,
            'first_used':recorded_time,'last_used':recorded_time}]
        _, frequent = self.http('commands', dict(view='frequent'))
        self.assertEqual([(row['command'],row['use_count']) for row in frequent['commands']], [('uname -a',2),('getprop',1)])
        with adb.open('ab') as output:
            output.write(b'2026-10-03 10:00:01  tablet:/ $ ls')
        self.assertEqual(self.http('commands', dict(view='history'))[1]['total'], 3)
        with adb.open('ab') as output:
            output.write(b' -la\n')
        _, appended = self.http('commands', dict(view='history', limit=1))
        self.assertEqual((appended['total'], appended['commands'][0]['command']), (4, 'ls -la'))

    def test_command_history_groups_repeated_echoes_and_omits_platform_setup(self):
        self.device.command_archive = CommandArchive()
        prefix = '2026-10-01 10:00:00  root@board:~# '
        lines = ['uptime', '{', "__decklab_command=''", 'echo SERIALD_BEGIN',
                 "stty echoctl -ixon -ixoff rows 40 cols 120 && printf '\\033[8;40;120t'",
                 'uptime', 'uname -a', 'uptime']
        self.file.write_text(''.join(prefix + line + '\n' for line in lines))
        self.device.log_files.return_value = [{'name':self.file.name, 'kind':'serial', 'date':'2026-10-01'}]
        self.manager.store.commands.return_value = [{'command':'{', 'use_count':99}]
        _, result = self.http('commands', dict(view='history', offset=2, limit=1))
        self.assertEqual(result['total'], 3)
        row, = result['commands']
        self.assertEqual((row['command'], row['repeat_count']), ('uptime', 2))
        self.assertEqual(row['off'], len(''.join(prefix + line + '\n' for line in lines[:5])))
        _, result = self.http('commands', dict(view='frequent'))
        self.assertEqual([(row['command'], row['use_count']) for row in result['commands']],
                         [('uptime', 3), ('uname -a', 1)])

    def test_invalid_queries_and_traversal_are_rejected(self):
        for action, params in [('log', {'file': '../registry.sqlite3'}),
                               ('log', {'file': self.file.name, 'off': -2}),
                               ('boot-search', {'q': '', 'limit': 0}),
                               ('activity', {'event_offset': -1})]:
            result = self.queries.execute(action, params, self.device)
            self.assertIn(result.status, (400, 404))
            self.assertEqual(self.http(action, params), (result.status, result.payload))
        self.assertEqual(self.queries.execute('logs', {'off': []}, self.device).status, 400)

    def test_download_is_a_streaming_descriptor_not_file_contents(self):
        result = self.queries.execute('log', {'file': self.file.name, 'download': 1}, self.device)
        self.assertIsInstance(result, ArchiveDownload)
        with open_archive(result.path) as source:
            self.assertEqual(source.read(), self.data)

    def test_symlink_replacement_is_rejected_for_preview_boot_and_search(self):
        self.file.unlink()
        self.file.symlink_to(self.root / 'target.log')
        (self.root / 'target.log').write_bytes(b'secret')
        for action, params in [('log', {'file': self.file.name}),
                               ('boot-log', {'id': 'boot1'}), ('boot-search', {'q': 'secret'})]:
            self.assertEqual(self.queries.execute(action, params, self.device).status, 404)

    @unittest.skipUnless(hasattr(os, 'mkfifo'), 'Unix FIFO fixture')
    def test_nonregular_archive_is_rejected_before_opening(self):
        fifo = self.root / 'fifo.log'
        os.mkfifo(fifo)
        with mock.patch('decklab_core.archive_io.os.open') as opener:
            with self.assertRaises(OSError):
                open_archive(str(fifo))
        opener.assert_not_called()

    def test_replaced_file_identity_closes_descriptor(self):
        before = os.lstat(self.file)
        changed = types.SimpleNamespace(st_mode=before.st_mode, st_dev=before.st_dev, st_ino=before.st_ino + 1)
        with mock.patch('decklab_core.archive_io.os.fstat', return_value=changed), \
                mock.patch('decklab_core.archive_io.os.close', wraps=os.close) as close:
            with self.assertRaisesRegex(OSError, 'changed'):
                open_archive(str(self.file))
        close.assert_called_once()

    def test_compare_requires_pinned_serials_before_reading(self):
        params = {'left_key': 'board', 'left_serial': 'wrong', 'left_id': 'boot1',
                  'right_key': 'board', 'right_serial': 'SN1', 'right_id': 'boot1'}
        with mock.patch.object(self.queries, 'read_epoch') as reader:
            self.assertEqual(self.queries.compare(params).status, 404)
        reader.assert_not_called()

    def test_session_cursors_are_independent_and_invalid_offsets_never_read(self):
        stream = SessionQueries()
        self.device.read.return_value = (12, b'\xffhello', True)
        first = stream.execute('session', {'off': 3}, self.device)
        second = stream.execute('session', {'off': 7}, self.device)
        self.assertEqual(self.device.read.call_args_list, [mock.call(3), mock.call(7)])
        self.assertEqual(first.payload['data_b64'], second.payload['data_b64'])
        self.assertEqual(stream.execute('session', {'off': -1}, self.device).status, 400)
        self.assertEqual(self.device.read.call_count, 2)

    def test_bounded_serial_window_starts_at_the_cursor_without_waiting(self):
        stream = SessionQueries()
        self.device.read.return_value = (19, b'abcdefghi', True)
        data = stream.execute('serial', {'off': 10, 'wait': 0, 'max_bytes': 4}, self.device).payload
        self.device.read.assert_called_once_with(10, wait=0)
        self.assertEqual((data['data'], data['off'], data['more']), ('abcd', 14, True))
        self.assertEqual(stream.execute('serial', {'off': 10, 'max_bytes': 65537}, self.device).status, 400)

    def test_terminal_wait_is_bounded_and_requires_an_attachment(self):
        stream = SessionQueries()
        query = {'off': 5, 'window': 'page', 'max_bytes': 12, 'wait_seconds': 5}
        self.assertEqual(stream.execute('session', query, self.device).status, 400)
        query['connection_id'] = 'connection-A'
        self.assertEqual(stream.execute('session', dict(query, wait_seconds=6), self.device).status, 400)
        self.device.read.assert_not_called()
        self.device.read.return_value = ({'off': 8}, b'abc', True)
        opened = stream.execute('session', query, self.device)
        self.assertEqual(opened.payload['data'], 'abc')
        self.assertEqual(self.device.read.call_args.args, (5,))
        self.assertEqual(self.device.read.call_args.kwargs['wait'], 5)


if __name__ == '__main__':
    unittest.main()

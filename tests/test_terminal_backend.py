"""Real terminal parser, fake transports: no boards, SSH or USB access."""
import base64
from concurrent.futures import ThreadPoolExecutor
import os
from pathlib import Path
import sys
import subprocess
import tempfile
import threading
import time
import unittest
from unittest import mock

from decklab_core.terminal_backend import ENGINE, SharedTerminal, TerminalEngine, node_binary, terminal_payload
from decklab_core.sessions_windows import SshSession
from decklab_core.config import SCROLLBACK
from decklab_core.device import Device


class TerminalEngineTests(unittest.TestCase):
    def engine(self, script):
        # Child intentionally reorders responses or exits with requests in flight.
        def child(_argv, **options):
            return subprocess.Popen([sys.executable, '-u', '-c', script], **options)
        engine = TerminalEngine()
        patches = (mock.patch('decklab_core.terminal_backend.PROCESS_FACTORY', child),
                   mock.patch('decklab_core.terminal_backend.node_binary', return_value='test-worker'))
        for patch in patches:
            patch.start()
            self.addCleanup(patch.stop)
        self.addCleanup(engine.close)
        return engine

    def test_two_inflight_replies_match_their_callers_in_reverse_order(self):
        engine = self.engine("""
import json, sys
requests = [json.loads(sys.stdin.readline()) for _ in range(2)]
for request in reversed(requests):
    print(json.dumps({'id': request['id'], 'result': {'session': request['sid']}}), flush=True)
sys.stdin.readline()
""")
        with ThreadPoolExecutor(2) as pool:
            result = list(pool.map(lambda sid: engine.call('create', sid), ('left', 'right')))
        self.assertEqual(result, [{'session': 'left'}, {'session': 'right'}])

    def test_worker_action_error_is_local_to_its_session(self):
        engine = self.engine("""
import json, sys
for line in sys.stdin:
    request = json.loads(line)
    response = {'error':'fixture action failed'} if request['sid'] == 'bad' else {'result': {'ok':True}}
    print(json.dumps(dict(id=request['id'], **response)), flush=True)
""")
        with ThreadPoolExecutor(2) as pool:
            replies = list(pool.map(lambda sid: engine.call('create', sid), ('bad', 'good')))
        self.assertEqual(replies, [{'error': 'fixture action failed'}, {'ok': True}])
        self.assertEqual(engine.call('snapshot', 'good'), {'ok': True})

    def test_unexpected_eof_releases_all_inflight_callers(self):
        engine = self.engine('import sys; sys.stdin.readline(); sys.stdin.readline()')
        with ThreadPoolExecutor(2) as pool:
            calls = [pool.submit(engine.call, 'create', sid) for sid in ('left', 'right')]
            for reply in calls:
                with self.assertRaisesRegex(RuntimeError, 'worker exited'):
                    reply.result(timeout=3)
        self.assertIsNone(engine.process)

    def test_timeout_invalidates_the_process_and_old_session(self):
        engine = self.engine('import time; time.sleep(60)')
        with mock.patch('decklab_core.terminal_backend.REPLY_TIMEOUT_SECONDS', .05):
            with self.assertRaisesRegex(RuntimeError, 'worker timed out'):
                engine.call('create', 'held', data='x' * (256 * 1024))
        with self.assertRaisesRegex(RuntimeError, 'worker exited'):
            engine.call('feed', 'held', data='', off=0)
        self.assertIsNone(engine.process)

    def test_configured_go_worker_runs_the_existing_protocol_without_node(self):
        script = """
import json, sys
for line in sys.stdin:
    message = json.loads(line)
    print(json.dumps({'id': message['id'], 'result': {'action': message['action']}}), flush=True)
"""
        with tempfile.TemporaryDirectory() as directory:
            worker = Path(directory) / 'optional worker.exe'
            worker.touch()
            with mock.patch.dict(os.environ, DECKLAB_TERMINAL_GO_WORKER=str(worker)):
                engine = TerminalEngine()
            self.addCleanup(engine.close)

            def child(command, **options):
                self.assertEqual(command, [str(worker)])
                return subprocess.Popen([sys.executable, '-u', '-c', script], **options)

            with mock.patch('decklab_core.terminal_backend.PROCESS_FACTORY', child), \
                    mock.patch('decklab_core.terminal_backend.node_binary', side_effect=AssertionError):
                self.assertEqual(engine.call('create', 'fixture'), {'action':'create'})
                self.assertEqual(engine.call('snapshot', 'fixture'), {'action':'snapshot'})

    def test_invalid_go_worker_path_fails_without_falling_back(self):
        with tempfile.TemporaryDirectory() as directory:
            for invalid in ('worker-relative.exe', str(Path(directory) / 'missing.exe')):
                with self.subTest(path=invalid), mock.patch.dict(os.environ, DECKLAB_TERMINAL_GO_WORKER=invalid):
                    engine = TerminalEngine()
                    with mock.patch('decklab_core.terminal_backend.PROCESS_FACTORY') as process:
                        with self.assertRaisesRegex(RuntimeError, 'DECKLAB_TERMINAL_GO_WORKER'):
                            engine.call('create', 'fixture')
                    process.assert_not_called()

    def test_packaged_worker_is_the_default_with_an_explicit_override(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            executable = root / 'terminal-worker' / ('decklab-terminal-worker.exe'
                                                     if sys.platform == 'win32' else 'decklab-terminal-worker')
            executable.parent.mkdir()
            module = str(root / 'decklab_core' / 'terminal_backend.py')
            with mock.patch('decklab_core.terminal_backend.__file__', module), \
                    mock.patch('decklab_core.terminal_backend.STATIC', str(root / 'updated-web')), \
                    mock.patch.dict(os.environ, DECKLAB_TERMINAL_GO_WORKER=''):
                self.assertEqual(TerminalEngine().go_worker, '')
                executable.touch()
                self.assertEqual(TerminalEngine().go_worker, str(executable.resolve()))
                frozen = root / 'frozen'
                frozen_worker = frozen / 'terminal-worker' / executable.name
                frozen_worker.parent.mkdir(parents=True)
                frozen_worker.touch()
                with mock.patch.object(sys, '_MEIPASS', str(frozen), create=True):
                    self.assertEqual(TerminalEngine().go_worker, str(frozen_worker))
                override = str(root / 'other-worker')
                with mock.patch.dict(os.environ, DECKLAB_TERMINAL_GO_WORKER=override):
                    self.assertEqual(TerminalEngine().go_worker, override)

    @unittest.skipUnless(node_binary(), 'requires the packaged Node terminal runtime')
    def test_idle_shutdown_retains_a_new_session_and_reaps_the_last(self):
        engine = TerminalEngine()
        self.addCleanup(engine.close)
        with mock.patch('decklab_core.terminal_backend.IDLE_WORKER_SECONDS', .15):
            engine.call('create', 'first', kind='ssh', cols=80, rows=24)
            original = engine.process
            engine.call('dispose', 'first')
            engine.call('create', 'second', kind='ssh', cols=80, rows=24)
            time.sleep(.2)
            self.assertIs(engine.process, original)
            self.assertIsNone(original.poll())
            engine.call('dispose', 'second')
            original.wait(timeout=3)
            self.assertIsNone(engine.process)


@unittest.skipUnless(node_binary(), 'requires the packaged Node terminal runtime')
class SharedTerminalTests(unittest.TestCase):
    def terminal(self, kind='ssh', cols=120, rows=32):
        terminal = SharedTerminal(kind, cols, rows)
        self.addCleanup(terminal.close)
        return terminal

    def session(self, adapter=SshSession):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        session = adapter('fixture', '192.0.2.1', 'board', temporary.name)
        self.addCleanup(session.terminal.close)
        self.addCleanup(session._close_log)
        return session

    def test_snapshot_is_shared_until_next_parser_operation(self):
        terminal = self.terminal()
        terminal.feed(b'one', 3)
        with mock.patch.object(ENGINE, 'call', wraps=ENGINE.call) as calls:
            a = terminal.snapshot()
            a['geometry']['cols'] = 4
            self.assertEqual(terminal.snapshot()['geometry']['cols'], 120)
            self.assertEqual(sum(call.args[0] == 'snapshot' for call in calls.call_args_list), 1)
            terminal.resize(140, 40)
            self.assertEqual(terminal.snapshot()['geometry'], {'cols': 140, 'rows': 40})
            terminal.feed(b'two', 6)
            b = terminal.snapshot()
            self.assertEqual(b['off'], 6)
            self.assertNotEqual(a['data'], b['data'])
            terminal.close()
            self.assertEqual(terminal.snapshot()['data'], b['data'])
            self.assertEqual(sum(call.args[0] == 'snapshot' for call in calls.call_args_list), 3)

    def test_live_queries_have_one_responder_without_any_browser(self):
        terminal = self.terminal()
        replies = []
        data = b'hello\r\n\x1b[6n\x1b[32766;32766H\x1b[6n'
        for off, char in enumerate(data, 1):
            replies.extend(terminal.feed(bytes([char]), off))
        self.assertEqual(replies, ['\x1b[2;1R', '\x1b[32;120R'])
        terminal.feed(b'\x1b[2;1Hcontinued', len(data) + 18)
        self.assertEqual(terminal.metadata()['cursor']['y'], 1)

    def test_restoring_history_never_generates_protocol_input(self):
        terminal = self.terminal()
        self.assertEqual(terminal.feed(b'\x1b[6n\x1b[c\x1b]11;?\x07', 20, live=False), [])

    def test_vim_capability_queries_are_answered_without_waiting_for_a_browser(self):
        terminal = self.terminal()
        replies = terminal.feed(b'\x1b[18t\x1bP+q436f\x1b\\\x1bP+q6b75\x1b\\\x1b]11;?\x07\x1b[?12$p', 60)
        self.assertEqual(replies[:3], ['\x1b[8;32;120t', '\x1bP1+r436f=323536\x1b\\', '\x1bP0+r\x1b\\'])
        self.assertTrue(replies[3].startswith('\x1b]11;rgb:'))
        self.assertRegex(replies[4], r'^\x1b\[\?12;[12]\$y$')

    def test_snapshot_preserves_vim_screen_modes_and_fragmented_control_bytes(self):
        prefix = b'shell\r\n\x1b[?1049h\x1b[?1h\x1b[?2004h\x1b[4;8Hvim\x1b]3008;start=context'
        suffix = b'\x1b\\\x1b[6n'
        original, observer = self.terminal(), self.terminal()
        original.feed(prefix, len(prefix))
        snapshot = original.snapshot()
        self.assertEqual(snapshot['cursor']['buffer'], 'alternate')
        self.assertTrue(snapshot['modes']['applicationCursorKeysMode'])
        self.assertTrue(snapshot['modes']['bracketedPasteMode'])
        restored = base64.b64decode(snapshot['data']) + base64.b64decode(snapshot['pending'])
        self.assertEqual(observer.feed(restored, len(prefix), live=False), [])
        self.assertEqual(original.feed(suffix, len(prefix) + len(suffix)),
                         observer.feed(suffix, len(prefix) + len(suffix)))
        self.assertEqual(original.metadata()['cursor'], observer.metadata()['cursor'])
        self.assertEqual(original.metadata()['modes'], observer.metadata()['modes'])

    def test_reconnect_preserves_sgr_pixel_mouse_tracking_and_live_mode_replies(self):
        original, viewer = self.terminal(), self.terminal()
        prefix = b'\x1b[?1002h\x1b[?1016h'
        original.feed(prefix[:11], 11, live=False)
        original.feed(prefix[11:], len(prefix), live=False)
        snapshot = original.snapshot()
        self.assertIn(b'\x1b[?1016h', base64.b64decode(snapshot['data']))
        self.assertTrue(viewer.restore(snapshot))
        query = b'\x1b[?1002$p\x1b[?1016$p'
        off = len(prefix) + len(query)
        expected = ['\x1b[?1002;1$y', '\x1b[?1016;1$y']
        self.assertEqual(original.feed(query, off), expected)
        self.assertEqual(viewer.feed(query, off), expected)
        change = b'\x1b[?1016l\x1b[?1006h\x1b[?1016$p\x1b[?1006$p'
        self.assertEqual(viewer.feed(change, off + len(change)), ['\x1b[?1016;2$y', '\x1b[?1006;1$y'])

    def test_utf8_pending_prefix_is_restored_without_replacement(self):
        original, observer = self.terminal(), self.terminal()
        text = '汉'.encode('utf8')
        original.feed(b'begin ' + text[:1], 7)
        snapshot = original.snapshot()
        self.assertEqual(base64.b64decode(snapshot['pending']), text[:1])
        observer.feed(base64.b64decode(snapshot['data']) + text[:1], 7, live=False)
        self.assertEqual(original.feed(text[1:] + b'\x1b[6n', 13), observer.feed(text[1:] + b'\x1b[6n', 13))

    def test_oversized_unfinished_serial_control_keeps_the_screen_available(self):
        terminal, viewer = self.terminal('serial'), self.terminal('serial')
        prefix = b'before\r\n\x1b]52;'
        terminal.feed(prefix, len(prefix))
        off = len(prefix)
        for _ in range(15):
            chunk = b'x' * (64 << 10)
            off += len(chunk)
            terminal.feed(chunk, off)
        saved = terminal.snapshot()
        self.assertTrue(base64.b64decode(saved['pending']).startswith(b'\x1b]52;'))
        self.assertTrue(viewer.restore(saved))

        overflow = b'x' * (64 << 10)
        terminal.feed(overflow, off + len(overflow))
        delta = terminal.presentation(off, saved['revision'])
        self.assertEqual(delta['off'], off + len(overflow))
        self.assertEqual(base64.b64decode(delta['data_b64']), overflow + b'\x18')
        viewer.feed(base64.b64decode(delta['data_b64']), delta['off'], live=False)

        text = b'after\r\n\x1b[6n'
        final_off = delta['off'] + len(text)
        self.assertEqual(terminal.feed(text, final_off), ['\x1b[3;1R'])
        viewer.feed(text, final_off, live=False)
        snapshot = terminal.snapshot()
        self.assertEqual(snapshot['off'], final_off)
        self.assertEqual(snapshot['pending'], '')
        self.assertEqual(snapshot['data'], viewer.snapshot()['data'])
        self.assertIn(b'before\r\nafter', base64.b64decode(snapshot['data']))
        self.assertTrue(terminal.metadata()['managed'])

    def test_snapshot_keeps_scrolling_margins_saved_cursor_attributes_and_pending_wrap(self):
        for prefix, suffix in [
                (b'first\r\n\x1b[2;20r\x1b[5;8H\x1b[31m\x1b7\x1b[30;1H\x1b[32mprogress',
                 b'\x1b8restored\r\n\x1b[6n'),
                (b'\x1b[?1049h\x1b[?1000h\x1b[?1006h\x1b[3;18r\x1b[?6h\x1b[5;8Hvim',
                 b'\r\nmore\x1b[6n\x1b[?1049l\x1b[6n'),
                (b'X' * 120, b'next\x1b[6n')]:
            with self.subTest(prefix=prefix):
                original, observer = self.terminal(), self.terminal()
                original.feed(prefix, len(prefix))
                snapshot = original.snapshot()
                observer.feed(base64.b64decode(snapshot['data']), len(prefix), live=False)
                self.assertEqual(original.feed(suffix, len(prefix) + len(suffix)),
                                 observer.feed(suffix, len(prefix) + len(suffix)))
                self.assertEqual(original.snapshot()['data'], observer.snapshot()['data'])

    def test_evicted_or_partial_cursors_recover_the_screen_and_closed_sessions_keep_it(self):
        terminal = self.terminal()
        terminal.feed(b'\x1b[?1049hvim', 11)
        revision = terminal.metadata()['revision']
        terminal.feed(b'output\r\n' * (SCROLLBACK // 8), 11 + SCROLLBACK)
        recovered = terminal.presentation(5, revision)
        self.assertIn('terminal_snapshot', recovered)
        self.assertEqual(recovered['terminal_gap'], {'from': 5, 'to': 11 + SCROLLBACK})
        self.assertEqual(recovered['terminal_snapshot']['cursor']['buffer'], 'alternate')
        terminal.close()
        self.assertEqual(terminal.presentation(0, revision)['terminal_snapshot']['data'], recovered['terminal_snapshot']['data'])

    def test_serial_presentation_corrections_are_shared_but_raw_bytes_remain_distinct(self):
        terminal = self.terminal('serial')
        prefix = b'root@board:~# \x1b[8;52;140t'
        terminal.feed(prefix, len(prefix))
        revision = terminal.metadata()['revision']
        raw = b'\x1b7\x1b[0;51r\x1b8\x1b[1Aprogress'
        terminal.feed(raw, len(prefix) + len(raw))
        presentation = terminal.presentation(len(prefix), revision)
        # A geometry correction changed revision, so viewers get a snapshot.
        snapshot = presentation.get('terminal_snapshot')
        if snapshot:
            revision = snapshot['revision']
        else:
            self.assertIn(b'\x1b[>52z', base64.b64decode(presentation['data_b64']))
        terminal.feed(b'continued', len(prefix) + len(raw) + 9)
        self.assertEqual(base64.b64decode(terminal.presentation(len(prefix) + len(raw), revision)['data_b64']), b'continued')

    def test_grub_clear_preserves_the_firmware_grid_without_pulling_scrollback_into_the_menu(self):
        terminal = self.terminal('serial', 80, 24)
        raw = b''.join(b'OpenSBI boot log %d\r\n' % line for line in range(100))
        terminal.feed(raw, len(raw), live=False)
        edk2 = b'\x1b[47m\x1b[2J\x1b[50;27HEDK2'
        terminal.feed(edk2, len(raw) + len(edk2), live=False)
        self.assertEqual(terminal.metadata()['geometry'], {'cols': 80, 'rows': 50})
        offset = len(raw) + len(edk2)
        for frame in (b'\x1b[0m\x1b[40m\x1b[2J\x1b[1;1H', b'\x1b[02;20HGNU GRUB',
                      b'\r\n\r\n /----------------', b'\x1b[45;02HPress Ctrl-x to boot'):
            offset += len(frame)
            terminal.feed(frame, offset, live=False)
        state = terminal.snapshot()
        self.assertEqual(state['geometry'], {'cols': 80, 'rows': 50})
        self.assertEqual(state['phase'], 'firmware')
        self.assertEqual(state['cursor']['buffer'], 'alternate')
        logs, menu = base64.b64decode(state['data']).split(b'\x1b[?1049h', 1)
        self.assertIn(b'OpenSBI boot log', logs)
        self.assertNotIn(b'OpenSBI boot log', menu)
        self.assertNotIn(b'EDK2', menu)
        self.assertIn(b'GNU GRUB', menu)
        self.assertIn(b'Press Ctrl-x to boot', menu)
        kernel = b'\r\n[    0.000000] Linux version 6.18.0\r\n'
        terminal.feed(kernel, offset + len(kernel), live=False)
        state = terminal.snapshot()
        self.assertEqual(state['phase'], 'text')
        self.assertEqual(state['cursor']['buffer'], 'normal')
        self.assertNotIn(b'EDK2', base64.b64decode(state['data']))
        self.assertNotIn(b'\x1b[47m', base64.b64decode(state['data']))
        data = base64.b64decode(state['data'])
        self.assertEqual(data.count(b'OpenSBI boot log '), 100)
        self.assertLess(data.index(b'OpenSBI boot log 99'), data.index(b'Linux version 6.18.0'))

    def test_kernel_handoff_sends_one_complete_screen_to_a_connected_observer(self):
        terminal = self.terminal('serial', 80, 24)
        firmware = (b'\x00sys: 0x200\r\nU-Boot SPL 2025.10\r\nU-Boot 2025.10\r\n'
                    b'\x1b[2J\x1b[15;10Hfirmware menu\r\n<6>[    0.000')
        terminal.feed(firmware, len(firmware))
        revision = terminal.metadata()['revision']
        kernel = b'000] Linux version 6.6\r\n' + b'output\r\n' * 150
        off = len(firmware) + len(kernel)
        terminal.feed(kernel, off)
        result = terminal.presentation(len(firmware), revision)
        screen = result['terminal_snapshot']
        self.assertEqual(screen['off'], off)
        self.assertEqual(screen['cursor']['buffer'], 'normal')
        data = base64.b64decode(screen['data'])
        self.assertNotIn(b'firmware menu', data)
        for text in (b'sys: 0x200', b'U-Boot SPL', b'U-Boot 2025', b'<6>[    0.000000] Linux version'):
            self.assertEqual(data.count(text), 1, text)
        terminal.feed(b'login:', off + 6)
        delta = terminal.presentation(off, screen['revision'])
        self.assertEqual(base64.b64decode(delta['data_b64']), b'login:')

    def test_clean_handoff_restores_dimensions_parser_prefix_and_uses_a_new_revision(self):
        original, resumed = self.terminal('serial'), self.terminal('serial')
        prefix = b'\x1b[8;52;140troot@board:~# \x1b]3008;command=' + '汉'.encode()[:1]
        original.feed(prefix, len(prefix))
        snapshot = original.snapshot()
        self.assertTrue(resumed.restore(snapshot))
        self.assertEqual(resumed.metadata()['geometry'], snapshot['geometry'])
        self.assertNotEqual(resumed.metadata()['revision'], snapshot['revision'])
        suffix = '汉'.encode()[1:] + b'\x1b\\\x1b[6n'
        self.assertEqual(original.feed(suffix, len(prefix) + len(suffix)), resumed.feed(suffix, len(prefix) + len(suffix)))
        self.assertFalse(self.terminal().restore({'geometry': {'cols': 'bad'}}))

    def test_debian_kernel_restores_approved_text_width_after_firmware(self):
        terminal = self.terminal('serial', 80, 24)
        terminal.resize(205, 52, presentation=True)
        terminal.feed(b'\x1b[47m\x1b[2J\x1b[50;27HEDK2', 100)
        self.assertEqual(terminal.metadata()['geometry'], {'cols': 80, 'rows': 50})
        terminal.feed(b'\x1b[2J\x1b[1;1HGRUB', 200)
        banner = (b'\r\n[    0.000000] Linux version 6.18.3+deb13+4-k3-uefi '
                  b'(weizhi.li@spacemit.com) (riscv64-linux-gnu-gcc-14 (Debian 14.2.0-19) 14.2.0, '
                  b'GNU ld (GNU Binutils for Debian) 2.44) #1 SMP PREEMPT_DYNAMIC '
                  b'Debian 6.18.3-1+spacemit8 (2026-10-23)\r\n')
        for offset, byte in enumerate(banner, 201):
            terminal.feed(bytes([byte]), offset)
        state = terminal.snapshot()
        self.assertEqual(state['phase'], 'text')
        self.assertEqual(state['geometry'], {'cols': 205, 'rows': 52})
        self.assertNotIn(b'EDK2', base64.b64decode(state['data']))
        self.assertNotIn(b'\x1b[47m', base64.b64decode(state['data']))

    def test_text_width_preference_survives_clean_handoff_from_firmware(self):
        original, resumed = self.terminal('serial'), self.terminal('serial')
        original.resize(205, 52, presentation=True)
        original.feed(b'\x1b[2J\x1b[50;27HEDK2', 100)
        self.assertTrue(resumed.restore(original.snapshot()))
        self.assertEqual(resumed.metadata()['geometry'], {'cols': 80, 'rows': 50})
        resumed.feed(b'\r\n[    0.000000] Linux version 6.18.3+deb13+4-k3-uefi\r\n', 200)
        self.assertEqual(resumed.metadata()['geometry'], {'cols': 205, 'rows': 52})

    def test_shared_ssh_controller_guards_size_and_can_be_taken_over(self):
        terminal = self.terminal()
        self.assertTrue(terminal.control('web', 'page-a'))
        self.assertFalse(terminal.control('web', 'page-b'))
        self.assertTrue(terminal.control('web', 'page-b', takeover=True))
        self.assertFalse(terminal.control('web', 'page-a'))

    def test_native_terminal_policy_changes_control_without_routing_each_write(self):
        terminal = self.terminal()
        with mock.patch('decklab_core.terminal_backend.decide_terminal_control',
                        side_effect=['change', 'remember-current', 'release']) as policy:
            self.assertTrue(terminal.control('device-agent/fixture'))
            for _ in range(32):
                self.assertTrue(terminal.control('device-agent/fixture'))
                self.assertFalse(terminal.control('web', 'observer'))
            self.assertEqual(policy.call_count, 1)
            self.assertFalse(terminal.control('web', 'operator', takeover=True, revision=0))
            self.assertTrue(terminal.control('web', 'operator', takeover=True, revision=1))
            self.assertEqual(terminal.return_controller, {'actor': 'device-agent/fixture', 'client_id': ''})
            self.assertFalse(terminal.release_control('web', 'observer', 2))
            self.assertFalse(terminal.release_control('web', 'operator', 1))
            self.assertTrue(terminal.release_control('web', 'operator', 2))
        self.assertEqual(terminal.controller, {'actor': 'device-agent/fixture', 'client_id': ''})
        self.assertEqual(terminal.control_revision, 3)
        self.assertIsNone(terminal.return_controller)
        self.assertEqual([call.args[0]['action'] for call in policy.call_args_list],
                         ['control', 'control', 'release'])

    def test_terminal_policy_failure_keeps_the_existing_controller(self):
        terminal = self.terminal()
        with mock.patch('decklab_core.terminal_backend.decide_terminal_control', return_value=None):
            self.assertTrue(terminal.control('web', 'owner'))
        with mock.patch('decklab_core.terminal_backend.decide_terminal_control', side_effect=OSError):
            self.assertFalse(terminal.control('web', 'observer', takeover=True))
            self.assertFalse(terminal.release_control('web', 'owner', 1))
            self.assertTrue(terminal.control('web', 'owner'))
        self.assertEqual(terminal.controller, {'actor': 'web', 'client_id': 'owner'})
        self.assertEqual(terminal.control_revision, 1)
        self.assertIsNone(terminal.return_controller)

    def test_takeover_is_serialized_with_pending_writes_and_resizes(self):
        session = self.session()
        session.fd = object()
        session.terminal.control('web', 'page-a')
        entered, release, taken = threading.Event(), threading.Event(), threading.Event()
        def send(*_):
            entered.set()
            self.assertTrue(release.wait(2))
        with mock.patch.object(session, '_send', side_effect=send) as writer, mock.patch.object(session, '_resize') as resize:
            thread = threading.Thread(target=session.write, args=('before', 'web', 'page-a'))
            thread.start()
            self.assertTrue(entered.wait(2))
            takeover = threading.Thread(target=lambda: (session.takeover('web', 'page-b'), taken.set()))
            takeover.start()
            self.assertFalse(taken.wait(.05))
            release.set()
            thread.join(2); takeover.join(2)
            self.assertFalse(session.write('late', 'web', 'page-a'))
            self.assertFalse(session.resize(80, 24, 'web', 'page-a'))
            self.assertEqual(writer.call_count, 1)
            resize.assert_not_called()

    def test_failed_transport_resize_keeps_the_previous_canonical_grid(self):
        session = self.session()
        session.fd = object()
        session.terminal.feed(b'prompt', 6)
        with mock.patch.object(session, '_resize', side_effect=OSError('channel closed')):
            self.assertFalse(session.resize(140, 50))
        self.assertEqual((session.cols, session.rows), (120, 32))
        self.assertEqual(session.terminal.metadata()['geometry'], {'cols': 120, 'rows': 32})

    @unittest.skipIf(sys.platform == 'win32', 'Linux sshpass wrapper signaling')
    def test_linux_resize_explicitly_notifies_the_sshpass_wrapper(self):
        import signal
        from decklab_core.sessions import SshSession as LinuxSession
        session = self.session(LinuxSession)
        session.proc = mock.Mock()
        session.proc.poll.return_value = None
        with mock.patch.object(session, '_set_winsize') as resize:
            session._resize(98765)
            resize.assert_called_once_with(98765)
            session.proc.send_signal.assert_called_once_with(signal.SIGWINCH)

    def test_parser_failure_preserves_capture_and_archive_output(self):
        session = self.session()
        with mock.patch.object(ENGINE, 'call', side_effect=RuntimeError('worker unavailable')):
            session._append(b'captured even when parser fails\r\n')
        self.assertIn(b'captured even when parser fails', session.read(0)[1])
        self.assertIn('worker unavailable', session.terminal.metadata()['error'])
        self.assertFalse(session.terminal.metadata()['managed'])
        self.assertIn('captured even when parser fails', Path(session.logpath).read_text())

    def test_uart_protocol_replies_are_connection_pinned_and_not_user_commands(self):
        device = Device('fake', '/fake/tty')
        device.fd, device.present = (mock.Mock() if sys.platform == 'win32' else 98765), True
        if sys.platform == 'win32':
            device.fd.write.side_effect = len
        self.addCleanup(device.terminal.screen.close)
        with mock.patch('decklab_core.device.write_serial', return_value=(True, '')) as write, \
                mock.patch.object(device, 'record_input') as record:
            self.assertFalse(device._protocol_reply('\x1b[2;1R', 'old-connection'))
            write.assert_not_called()
            self.assertTrue(device._protocol_reply('\x1b[2;1R', device.connection_id))
            self.assertFalse(device.terminal.input_pending)
            record.assert_not_called()

    def test_both_transport_adapters_use_the_same_response_and_snapshot_contract(self):
        adapters = [SshSession]
        try:
            from decklab_core.sessions import SshSession as LinuxSession
            adapters.append(LinuxSession)
        except ImportError:
            pass
        for adapter in adapters:
            with self.subTest(adapter=adapter), tempfile.TemporaryDirectory() as root:
                session = adapter('fixture', '192.0.2.1', 'board', root)
                session.fd = object()
                with mock.patch.object(session, '_send') as send, \
                        mock.patch.object(session, '_dispose_transport'), \
                        mock.patch.object(session, '_interrupt_transport'):
                    session._append(b'\x1b[?1049h\x1b[4;8Hvim\x1b[6n')
                    send.assert_called_once_with(session.fd, b'\x1b[4;11R')
                    raw_off, data, alive = session.read(0)
                    raw = dict(off=raw_off, data_b64=base64.b64encode(data).decode())
                    screen = terminal_payload(session, dict(raw), 0, screen=True)
                    self.assertTrue(alive)
                    self.assertEqual(raw['off'], screen['off'])
                    self.assertEqual(screen['terminal_snapshot']['cursor']['buffer'], 'alternate')
                    self.assertEqual(raw['data_b64'], base64.b64encode(data).decode())
                    session.close()

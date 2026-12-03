"""Automatic UART setup must never type into stale, owned or active consoles."""
import unittest
import tempfile
from unittest import mock

from decklab_core.actions import DeviceActions
from decklab_core.device import Device
from decklab_core.devices import Manager
from decklab_core.terminal_state import SerialTerminalState


class SerialTerminalTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        logs = mock.patch('decklab_core.device.LOG_ROOT', temporary.name)
        logs.start()
        self.addCleanup(logs.stop)
        manager = Manager()
        self.device = Device('fixture-port', '/fake/tty', manager, record={
            'serial': 'SN-terminal', 'label': 'board', 'info': {}})
        self.device.fd, self.device.present = 98765, True
        self.actions = DeviceActions(manager)
        self.writer = mock.patch.object(self.device, '_write', return_value=(True, ''))
        self.write = self.writer.start()
        self.addCleanup(self.writer.stop)
        self.recorder = mock.patch.object(self.device, 'record_input')
        self.recorder.start()
        self.addCleanup(self.recorder.stop)
        self.addCleanup(self.device.terminal.screen.close)
        self.addCleanup(self.device.close_log)
        replies = mock.patch.object(self.device, '_protocol_reply', return_value=True)
        replies.start()
        self.addCleanup(replies.stop)

    def feed(self, data):
        self.device.append(data)

    def resize(self, client='viewer1', **extra):
        payload = {'sid': 'serial', 'cols': 140, 'rows': 42, 'automatic': True,
                   'observed_off': self.device.now_off(), 'client_id': client}
        payload.update(extra)
        return self.actions.execute('session-resize', payload, self.device)

    def test_setup_only_at_live_idle_prompt_and_matching_offset(self):
        self.assertEqual(self.resize().status, 409)
        self.feed(b'root@ubuntu:~# ')
        self.assertEqual(self.resize(observed_off=0).status, 409)
        result = self.resize()
        self.assertEqual(result.status, 200)
        command = self.write.call_args.args[0]
        self.assertIn('stty echoctl -ixon -ixoff rows 42 cols 140', command)
        self.assertNotIn('infocmp', command)
        self.assertTrue(command.endswith('\r'))
        self.assertTrue(self.device.terminal.environment_pending)
        self.assertTrue(self.device.terminal.input_pending)
        self.device.record_input.assert_not_called()
        self.feed(b'\r\n\x1b[8;42;140t')
        self.assertEqual(self.resize().status, 409, 'a resize marker alone is not an idle prompt')
        self.feed(b'root@ubuntu:~# ')
        self.assertTrue(self.resize().payload['ok'])
        command = self.write.call_args.args[0]
        self.assertIn('infocmp xterm-256color', command)
        self.assertIn('${LC_ALL:-${LC_CTYPE:-$LANG}}', command)
        self.assertNotIn('rows 42 cols 140', command)
        self.assertTrue(command.endswith('\r'))
        self.assertFalse(self.device.terminal.environment_pending)
        self.assertTrue(self.device.terminal.input_pending)

    def test_shared_geometry_survives_buffer_eviction_and_deduplicates_viewers(self):
        self.feed(b'root@ubuntu:~# ')
        self.resize()
        self.feed(b'\r\n\x1b[8;42;140troot@ubuntu:~# ')
        self.resize()
        self.feed(b'\r\nroot@ubuntu:~# ')
        self.device.buf.clear()
        self.device.base = 1000000
        self.assertEqual(self.resize(client='viewer2', cols=100).payload['geometry'], {'rows': 42, 'cols': 140})
        self.resize()
        self.assertEqual(self.write.call_count, 2)
        self.resize(client='viewer2', cols=100, automatic=False)
        self.assertEqual(self.write.call_count, 3)

    def test_deferred_environment_respects_input_and_sizing_authority(self):
        self.feed(b'root@ubuntu:~# ')
        self.resize()
        self.feed(b'\r\n\x1b[8;42;140troot@ubuntu:~# ')
        self.assertTrue(self.resize(client='viewer2').payload['skipped'])
        self.assertTrue(self.device.terminal.environment_pending)
        self.assertEqual(self.resize(observed_off=0).status, 409)
        self.device.terminal.input_pending = True
        self.assertEqual(self.resize().status, 409)
        self.write.assert_called_once()
        self.feed(b'\r\nroot@ubuntu:~# ')
        self.assertTrue(self.resize().payload['ok'])
        self.assertIn('infocmp', self.write.call_args.args[0])
        self.feed(b'\r\nroot@ubuntu:~# ')
        self.assertTrue(self.resize().payload['skipped'])
        self.assertEqual(self.write.call_count, 2)

    def test_existing_geometry_still_requires_initial_terminal_settings(self):
        self.feed(b'\x1b[8;42;140troot@ubuntu:~# ')
        self.assertTrue(self.resize().payload['ok'])
        self.assertIn('stty echoctl', self.write.call_args.args[0])
        self.assertNotIn('infocmp', self.write.call_args.args[0])
        self.feed(b'\r\n\x1b[8;42;140troot@ubuntu:~# ')
        self.assertTrue(self.resize().payload['ok'])
        self.assertIn('infocmp', self.write.call_args.args[0])

    def test_fedora_prompt_and_busy_program_are_distinguished(self):
        self.feed(b'[root@fedora ~]# ')
        self.assertTrue(self.resize().payload['ok'])
        self.feed(b'\r\nInstalling packages...')
        self.assertEqual(self.resize().status, 409)

    def test_busybox_path_prompt_runs_both_setup_stages(self):
        self.feed(b'~ # ')
        result = self.resize()
        self.assertEqual(result.status, 200)
        self.assertTrue(result.payload['pending'])
        self.assertIn('stty echoctl -ixon -ixoff rows 42 cols 140', self.write.call_args.args[0])
        self.assertTrue(self.device.terminal.input_pending)
        self.feed(b'\r\n\x1b[8;42;140t~ # ')
        self.assertFalse(self.device.terminal.input_pending)
        self.assertEqual(self.device.terminal.geometry, {'rows': 42, 'cols': 140})
        self.assertTrue(self.resize().payload['pending'])
        self.assertIn('infocmp xterm-256color', self.write.call_args.args[0])
        self.feed(b'\r\n~ # ')
        self.assertTrue(self.resize().payload['skipped'])
        self.assertEqual(self.write.call_count, 2)

    def test_busybox_path_prompts_do_not_accept_incomplete_commands_or_other_consoles(self):
        state = self.device.terminal
        for prompt in (b'~ # ', b'/ # ', b'/etc # ', b'~/work $ ', b'/tmp/board-1 #\t'):
            with self.subTest(prompt=prompt):
                state.tail = prompt
                self.assertTrue(state.prompt())
        for output in (b'# ', b'=> ', b'U-Boot# ', b'login: ', b'Password: ', b'/bin/ash:',
                       b'~ # 1111111111111111111111111111111111111111111111111111111111',
                       b'/tmp # echo wait', b'/tmp #\ncommand still running', b'buildroot # ',
                       b'notes ~ # ', b'path with spaces # '):
            with self.subTest(output=output):
                state.tail = output
                self.assertFalse(state.prompt())

    def test_busybox_prompt_still_requires_current_offset_and_unclaimed_input(self):
        self.feed(b'~ # ')
        stale = self.resize(observed_off=0)
        self.assertEqual(stale.status, 409)
        self.assertEqual(stale.payload['code'], 'not-idle')
        self.device.terminal.input_pending = True
        pending = self.resize()
        self.assertEqual(pending.status, 409)
        self.assertEqual(pending.payload['code'], 'not-idle')
        self.device.terminal.input_pending = False
        with self.device.transactions.actor_scope('web', 'other'):
            self.device.transactions.claim('web')
        self.assertEqual(self.resize().status, 423)
        self.write.assert_not_called()

    def test_busybox_prompt_does_not_enable_setup_for_manual_or_custom_profiles(self):
        from types import SimpleNamespace
        self.feed(b'~ # ')
        for mode in ('manual', 'custom'):
            for automatic in (True, False):
                with self.subTest(mode=mode, automatic=automatic), mock.patch.object(
                        Device, 'profile', new_callable=mock.PropertyMock,
                        return_value=SimpleNamespace(probe=mode)):
                    result = self.resize(automatic=automatic)
                    self.assertEqual(result.status, 409)
                    self.assertEqual(result.payload['code'], 'terminal-mode-disabled')
                    self.assertEqual(result.payload['error'], '当前探测模式未启用 Linux 终端尺寸同步')
        self.write.assert_not_called()

    def test_replay_geometry_is_selected_at_the_first_byte_not_latest_state(self):
        from decklab_core.queries import SessionQueries
        self.feed(b'root@ubuntu:~# ')
        self.resize()
        old_start = self.device.now_off()
        self.feed(b'echoed setup\r\n\x1b[8;42;140t')
        new_start = self.device.now_off()
        self.feed(b'root@ubuntu:~# \x1b[8;54;200tmore output')
        first = SessionQueries().execute('session', {'off': old_start}, self.device).payload
        second = SessionQueries().execute('session', {'off': new_start}, self.device).payload
        self.assertEqual(first['terminal_initial_geometry'], {'cols': 80, 'rows': 24})
        self.assertEqual(second['terminal_initial_geometry'], {'cols': 140, 'rows': 42})
        self.assertEqual(first['terminal_geometry'], {'cols': 200, 'rows': 54})
        self.device.terminal.prune(new_start)
        self.assertEqual(self.device.terminal.geometry_at(new_start), {'cols': 140, 'rows': 42})

    def test_pending_input_ownership_and_transactions_block_setup(self):
        self.feed(b'root@ubuntu:~# ')
        self.device.terminal.input_pending = True
        self.assertEqual(self.resize().status, 409)
        self.device.terminal.input_pending = False
        with self.device.transactions.actor_scope('web', 'other'):
            self.device.transactions.claim('web')
        self.assertEqual(self.resize().status, 423)
        self.write.assert_not_called()

    def test_manual_profiles_never_setup_and_software_flow_is_preserved(self):
        from types import SimpleNamespace
        profile = SimpleNamespace(probe='manual', serial=SimpleNamespace(flow_control='xonxoff'))
        self.feed(b'root@ubuntu:~# ')
        with mock.patch.object(Device, 'profile', new_callable=mock.PropertyMock, return_value=profile):
            self.assertEqual(self.resize().status, 409)
            self.write.assert_not_called()
            profile.probe = 'linux'
            self.assertTrue(self.resize().payload['ok'])
        self.assertNotIn('-ixon', self.write.call_args.args[0])

    def test_actual_input_writer_becomes_sizing_coordinator(self):
        self.feed(b'root@ubuntu:~# ')
        self.resize()
        self.feed(b'\r\n\x1b[8;42;140troot@ubuntu:~# ')
        with self.device.transactions.actor_scope('web', 'viewer2'):
            self.device.send('uname -a\r')
        self.assertEqual(self.device.terminal.authority, ('web', 'viewer2'))
        self.assertTrue(self.device.terminal.input_pending)
        self.feed(b'\r\nLinux riscv64\r\nroot@ubuntu:~# ')
        result = self.resize(client='viewer2', cols=100)
        self.assertTrue(result.payload['pending'])

    def test_failed_setup_does_not_repeat_on_every_prompt(self):
        self.feed(b'root@ubuntu:~# ')
        self.resize()
        self.feed(b'\r\nstty: error\r\nroot@ubuntu:~# ')
        self.assertTrue(self.resize().payload['skipped'])
        self.write.assert_called_once()

    def test_collapsed_serial_view_recovers_history_without_writing_to_board(self):
        self.feed(b'\x1b[8;2;84t' + b'old serial output\r\n' * 60)
        self.assertEqual(self.device.terminal.geometry['rows'], 2)
        self.assertTrue(self.resize(rows=2).payload['skipped'])
        recovered = self.resize(presentation=True).payload['terminal_state']
        self.assertEqual(recovered['geometry'], {'rows': 42, 'cols': 84})
        self.assertIsNone(self.device.terminal.geometry)
        self.write.assert_not_called()

    def test_boot_presentation_remembers_controller_grid_without_board_input(self):
        self.feed(b'\x00sys: 0x1\r\n')
        result = self.resize(presentation=True)
        self.assertEqual(result.payload['terminal_state']['geometry'], {'cols': 140, 'rows': 42})
        self.assertIsNone(self.device.terminal.geometry, 'presentation does not configure the board tty')
        self.assertTrue(self.resize(client='viewer2', cols=100, presentation=True).payload['skipped'])
        self.feed(b'\x1b[2J\x1b[50;27HEDK2')
        self.assertTrue(self.resize(presentation=True).payload['skipped'])
        self.assertEqual(self.device.terminal.screen.metadata()['geometry'], {'cols': 80, 'rows': 50})
        self.feed(b'\r\n[    0.000000] Linux version 6.18.3+deb13+4-k3-uefi\r\n')
        self.assertEqual(self.device.terminal.screen.metadata()['geometry'], {'cols': 140, 'rows': 42})
        self.write.assert_not_called()

    def test_first_linux_log_viewport_after_input_preserves_the_input_controller(self):
        self.device.terminal.screen.control('web', 'previous-tab')
        self.device.terminal.input_pending = True
        self.feed(b'\r\n[    0.000000] Booting Linux on hartid 0\r\n')
        result = self.resize(client='new-tab', presentation=True)
        state = result.payload['terminal_state']
        self.assertEqual(state['geometry'], {'cols': 140, 'rows': 42})
        self.assertEqual(state['controller']['client_id'], 'previous-tab')
        self.assertFalse(state['needs_boot_viewport'])
        self.assertTrue(self.resize(client='other', cols=90, presentation=True).payload['skipped'])
        self.assertTrue(self.device.terminal.input_pending)
        self.write.assert_not_called()

    def test_split_resize_and_boot_reset(self):
        state = SerialTerminalState(self.device)
        state.observe(b'\x1b[8;42;')
        state.observe(b'140t')
        self.assertEqual(state.geometry, {'rows': 42, 'cols': 140})
        state.authority = ('web', 'viewer1')
        state.attempted = True
        state.environment_pending = True
        state.observe(b'\r\nLinux ver')
        state.observe(b'sion 6.18.0\r\n')
        self.assertIsNone(state.geometry)
        self.assertIsNone(state.authority)
        self.assertFalse(state.attempted)
        self.assertFalse(state.environment_pending)

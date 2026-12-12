"""The same observable session/log contracts on both SSH IO adapters."""
from contextlib import ExitStack, contextmanager
import os
from pathlib import Path
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock
import paramiko

from decklab_core.sessions_windows import SshSession as WindowsSession
from decklab_core.session_base import relocate_session_logs
from decklab_core.archive import stage_logs, finish_staged
from decklab_core.device import Device
from decklab_core.devices import Manager
from decklab_core.storage import Store, IdentityError
from decklab_core.config import SCROLLBACK

ADAPTERS = [WindowsSession]
if sys.platform != 'win32':
    from decklab_core.sessions import SshSession as LinuxSession
    ADAPTERS.append(LinuxSession)


class SessionContracts(unittest.TestCase):
    @contextmanager
    def session(self, adapter, directory):
        session = adapter('ssh-contract', '192.0.2.1', 'board', directory)
        # Real log files; fake transport hooks, never a PTY/process/network.
        with ExitStack() as cleanup:
            for hook in ('_dispose_transport', '_interrupt_transport'):
                cleanup.enter_context(mock.patch.object(session, hook))
            # Windows needs the writer closed before the enclosing directory is removed.
            cleanup.callback(session.close)
            yield session

    def test_sharing_returns_terminal_control_to_its_original_agent(self):
        from decklab_core.terminal_backend import terminal_payload
        with tempfile.TemporaryDirectory() as root, self.session(WindowsSession, root) as session:
            session.actor = 'device-agent/fixture'
            session.terminal.control(session.actor)
            self.assertTrue(session.takeover('web', 'first'))
            meta = session.terminal.metadata()
            self.assertFalse(session.release_control('web', 'second', meta['control_revision']))
            self.assertTrue(session.takeover('web', 'second'))
            self.assertFalse(session.release_control('web', 'first', meta['control_revision']))
            self.assertFalse(terminal_payload(session, {}, 0, actor=session.actor)['terminal_writable'])
            new_revision = session.terminal.metadata()['control_revision']
            self.assertTrue(session.release_control('web', 'second', new_revision))
            self.assertFalse(terminal_payload(session, {}, 0, actor='web', client_id='second')['terminal_writable'])
            self.assertTrue(terminal_payload(session, {}, 0, actor=session.actor)['terminal_writable'])

    def test_ssh_returns_to_the_original_browser_and_clears_unidentified_ownership(self):
        with tempfile.TemporaryDirectory() as root:
            for client_id in ('original-page', ''):
                with self.subTest(client_id=client_id), self.session(WindowsSession, root) as session:
                    session.terminal.control('web', client_id)
                    self.assertTrue(session.takeover('device-agent/fixture', '', revision=1))
                    self.assertFalse(session.takeover('web', 'stale-page', revision=1))
                    self.assertTrue(session.release_control('device-agent/fixture', '', revision=2))
                    controller = session.terminal.metadata()['controller']
                    self.assertEqual(controller, {'actor':'web', 'client_id':client_id} if client_id else None)

    def test_adb_close_conflict_reports_actual_transport_and_other_browser(self):
        from decklab_core.actions import DeviceActions
        with tempfile.TemporaryDirectory() as root, self.session(WindowsSession, root) as session:
            session.sid = 'adba1'
            session.terminal.control('web', 'other-page')
            board = mock.Mock()
            board.get_session.return_value = session
            action = DeviceActions(mock.Mock())
            with mock.patch('decklab_core.actions.transactions_for', return_value=mock.Mock(client_id='this-page')):
                result = action._dispatch('session-close', {'sid': session.sid}, board, 'web')
            self.assertEqual(result.status, 409)
            self.assertIn('ADB', result.payload['error'])
            self.assertNotIn('SSH', result.payload['error'])
            self.assertEqual(result.payload['terminal_state']['controller']['client_id'], 'other-page')
            board.close_session.assert_not_called()

    def test_reader_eof_audits_once_and_never_restarts(self):
        for adapter in ADAPTERS:
            with (self.subTest(adapter=adapter.__module__), tempfile.TemporaryDirectory() as root,
                  self.session(adapter, root) as session):
                session.store = mock.Mock()
                with mock.patch.object(session, '_open_transport', return_value=object()) as opening, \
                        mock.patch.object(session, '_receive', side_effect=[b'hello\n', b'']):
                    self.assertTrue(session.ensure())
                    session._thread.join(timeout=3)
                    self.assertFalse(session._thread.is_alive())
                    self.assertFalse(session.ensure())
                    self.assertFalse(session.write('must not restart'))
                    session.close()
                    session.close()
                opening.assert_called_once()
                session._dispose_transport.assert_called_once()
                session.store.close_session.assert_called_once_with(session.sid)
                self.assertIn(b'hello\n', session.read(0)[1])
                self.assertFalse(session.snapshot()['alive'])
                self.assertIn('hello', Path(session.logpath).read_text(encoding='utf-8'))

    def test_relocation_preserves_split_utf8_partial_line_and_concurrent_output(self):
        for adapter in ADAPTERS:
            with (self.subTest(adapter=adapter.__module__), tempfile.TemporaryDirectory() as root,
                  self.session(adapter, str(Path(root) / 'old')) as session):
                source, target = Path(root) / 'old', Path(root) / 'confirmed'
                session.fd = object()
                character = '汉'.encode()
                session._append(b'before\n' + '半'.encode() + character[:1])
                entered = threading.Event()

                def write():
                    entered.set()
                    session._append(character[1:] + b'after\n')

                with relocate_session_logs([session], str(target)) as relocation:
                    writer = threading.Thread(target=write)
                    writer.start()
                    self.assertTrue(entered.wait(2))
                    self.assertTrue(session.read(0)[2], 'log migration must not close transport')
                    staged = stage_logs(str(source), str(target))
                    relocation.commit()
                    finish_staged(staged, [str(source)])
                writer.join(timeout=3)
                self.assertFalse(writer.is_alive())
                session.close()
                text = Path(session.logpath).read_text(encoding='utf-8')
                self.assertIn('before', text)
                self.assertIn('半汉after', text)
                self.assertNotIn('\ufffd', text)
                self.assertEqual(Path(session.logpath).parent, target)
                self.assertFalse(source.exists())

    def test_uncommitted_relocation_resumes_original_log(self):
        for adapter in ADAPTERS:
            with (self.subTest(adapter=adapter.__module__), tempfile.TemporaryDirectory() as root,
                  self.session(adapter, str(Path(root) / 'old')) as session):
                source, target = Path(root) / 'old', Path(root) / 'new'
                session._append('before\n')
                with self.assertRaisesRegex(RuntimeError, 'database failed'):
                    with relocate_session_logs([session], str(target)):
                        stage_logs(str(source), str(target))
                        raise RuntimeError('database failed')
                session._append('after rollback\n')
                session.close()
                self.assertEqual(Path(session.logpath).parent, source)
                self.assertIn('after rollback', Path(session.logpath).read_text(encoding='utf-8'))

    def test_shared_stream_has_independent_offsets_and_bounded_history(self):
        for adapter in ADAPTERS:
            with (self.subTest(adapter=adapter.__module__), tempfile.TemporaryDirectory() as root,
                  self.session(adapter, root) as session):
                session.fd = object()
                payload = b'x' * (SCROLLBACK + 73)
                session._append(payload)
                off, data, alive = session.read(0)
                self.assertTrue(alive)
                self.assertEqual(off, len(payload))
                self.assertEqual(data, payload[-SCROLLBACK:])
                self.assertEqual(session.read(off - 10, wait=0)[1], b'x' * 10)
                self.assertEqual(session.read(off, wait=0)[1], b'')
                self.assertEqual(session.read(0)[1], data)
                session.close()

    def test_unchanged_archive_does_not_reopen_its_handle(self):
        with tempfile.TemporaryDirectory() as root, self.session(WindowsSession, root) as session:
            handle = session.logf
            with relocate_session_logs([session], root) as relocation:
                relocation.commit()
            self.assertIs(session.logf, handle)
            session.close()


class IdentitySessionMigration(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = self.temporary.name
        for module in ('decklab_core.device', 'decklab_core.devices'):
            patcher = mock.patch(module + '.LOG_ROOT', self.root)
            patcher.start()
            self.addCleanup(patcher.stop)
        self.store = Store(':memory:')
        self.addCleanup(self.store.close)
        self.serial = '0061020304050607'
        record = self.store.bind({'serial': self.serial, 'hostname': 'board',
                                  'serial_source': 'soc-sysfs', 'identity_status': 'provisional'},
                                 'fake-usb', '/fake/tty')
        self.manager = Manager(self.store)
        self.addCleanup(self.manager.close)
        self.device = Device('fake-usb', '/fake/tty', self.manager,
                             board=self.manager.boards[self.serial])
        self.device.board.attach(self.device)
        self.device.present = True
        self.manager.devices['fake-usb'] = self.device
        self.session = WindowsSession('ssh-identity', '192.0.2.1', 'board', self.device.stable_dir())
        self.device.ssh_sessions[self.session.sid] = self.session
        self.session._append('before migration\n')
        self.fields = {'serial': self.serial, 'eeprom_serial': self.serial, 'hostname': 'board'}

    def test_repeated_promotions_keep_each_same_day_log_and_resume_after_rollback(self):
        target = Path(self.root, self.serial)
        target.mkdir(exist_ok=True)
        source = Path(self.device.stable_dir())
        name = 'serial-20260102.log'
        (target / name).write_bytes(b'confirmed')
        for contents in (b'first', b'other'):
            (source / name).write_bytes(contents)
            # Mirror Manager's relocation order. Windows keeps a live SSH
            # log locked until all its writers pause for the promotion.
            with relocate_session_logs([self.session], str(target)) as relocation:
                staged = stage_logs(str(source), str(target))
                self.assertEqual(stage_logs(str(source), str(target)), staged)
                self.assertEqual((source / name).read_bytes(), contents)
                relocation.commit(staged)
                finish_staged(staged, [])
        self.assertEqual(Path(self.session.logpath).parent, target)
        self.assertEqual(Path(self.session.logpath).read_text(encoding='utf-8').count('before migration'), 1)
        (source / name).write_bytes(b'third')
        with mock.patch.object(self.store, 'bind', side_effect=RuntimeError('failed commit')):
            with self.assertRaisesRegex(RuntimeError, 'failed commit'):
                self.manager.identify(self.device, self.fields)
        self.assertEqual((source / name).read_bytes(), b'third')
        self.manager.identify(self.device, self.fields)
        self.assertEqual((target / name).read_bytes(), b'confirmed')
        self.assertCountEqual([p.read_bytes() for p in target.glob('*' + name)],
                              [b'confirmed', b'first', b'other', b'third'])
        self.assertFalse((source / name).exists())
        self.assertEqual(self.store.get(self.serial)['info']['identity_status'], 'confirmed')

    @unittest.skipIf(sys.platform == 'win32', 'symbolic links may need extra privileges')
    def test_log_promotion_refuses_a_broken_link_at_the_destination(self):
        from decklab_core.archive import ArchiveConflict
        target = Path(self.root, self.serial)
        target.mkdir(exist_ok=True)
        source = Path(self.device.stable_dir())
        name = 'serial-20260102.log'
        (source / name).write_bytes(b'original')
        (target / name).symlink_to(target / 'absent')
        with self.assertRaises(ArchiveConflict):
            stage_logs(str(source), str(target))
        self.assertTrue((target / name).is_symlink())
        self.assertEqual((source / name).read_bytes(), b'original')

    def test_identity_promotion_relocates_live_session_writer(self):
        original = self.session.logpath
        self.manager.identify(self.device, self.fields)
        self.session._append('after migration\n')
        self.assertNotEqual(original, self.session.logpath)
        self.assertFalse(Path(original).exists())
        self.assertEqual(self.session._logdir, self.device.stable_dir())
        text = Path(self.session.logpath).read_text(encoding='utf-8')
        self.assertIn('before migration', text)
        self.assertIn('after migration', text)
        self.assertIs(self.device.get_session(self.session.sid), self.session)

    def test_archive_rollback_only_withdraws_its_own_unchanged_copies(self):
        source, target = Path(self.root, 'temporary'), Path(self.root, 'archive')
        source.mkdir()
        target.mkdir()
        for name in ('untouched', 'replaced', 'new', 'orphaned'):
            (source / (name + '.log')).write_bytes(b'original')
        (target / 'untouched.log').write_bytes(b'original')
        with ExitStack() as rollback:
            stage_logs(str(source), str(target), rollback=rollback)
            (target / 'replaced.log').write_bytes(b'new content')
            (source / 'orphaned.log').unlink()
        self.assertFalse((target / 'new.log').exists())
        self.assertEqual((source / 'new.log').read_bytes(), b'original')
        self.assertEqual((target / 'untouched.log').read_bytes(), b'original')
        self.assertEqual((target / 'replaced.log').read_bytes(), b'new content')
        self.assertEqual((target / 'orphaned.log').read_bytes(), b'original')

    def test_log_directory_occupied_by_file_is_an_archive_conflict(self):
        from decklab_core.archive import ArchiveConflict
        target = Path(self.root, self.serial)
        target.write_bytes(b'untouched')
        with self.assertRaises(ArchiveConflict):
            self.manager.identify(self.device, self.fields)
        self.assertEqual(target.read_bytes(), b'untouched')
        self.assertEqual(self.store.get(self.serial)['info']['identity_status'], 'provisional')

    def test_database_failure_preserves_original_writer_and_identity(self):
        original = self.session.logpath
        with mock.patch.object(self.store, 'bind', side_effect=RuntimeError('database failed')):
            with self.assertRaises(RuntimeError):
                self.manager.identify(self.device, self.fields)
        self.session._append('after rollback\n')
        self.assertEqual(self.session.logpath, original)
        self.assertEqual(self.store.get(self.serial)['info']['identity_status'], 'provisional')
        self.assertIn('after rollback', Path(original).read_text(encoding='utf-8'))

    def test_uncertain_identity_commit_preserves_logs_at_both_locations_and_does_not_retry(self):
        from decklab_core.tasks import RegistryOutcomeUnknown
        source = Path(self.device.stable_dir())
        target = Path(self.root, self.serial)
        (source / 'serial-20260102.log').write_bytes(b'last serial line')
        bind = self.store.bind

        def lose_receipt(*args, **kwargs):
            bind(*args, **kwargs)
            raise RegistryOutcomeUnknown(None, 'board-identity')

        with mock.patch.object(self.store, 'bind', side_effect=lose_receipt) as operation:
            with self.assertRaises(RegistryOutcomeUnknown):
                self.manager.identify(self.device, self.fields)
        operation.assert_called_once()
        self.assertEqual(self.store.get(self.serial)['info']['identity_status'], 'confirmed')
        for path in [source / 'serial-20260102.log', Path(self.session.logpath)]:
            self.assertEqual(path.parent, source)
            self.assertEqual((target / path.name).read_bytes(), path.read_bytes())
        self.session._append('still writing\n')
        self.assertIn('still writing', Path(self.session.logpath).read_text())

    def test_conflicting_active_log_resumes_its_staged_copy_not_the_older_session(self):
        target = Path(self.root, self.serial)
        target.mkdir(exist_ok=True)
        history = target / Path(self.session.logpath).name
        history.write_bytes(b'older session\n')
        self.manager.identify(self.device, self.fields)
        self.session._append('more output\n')
        self.session._release_log_handle()
        self.session._append('after reopen\n')
        self.assertEqual(history.read_bytes(), b'older session\n')
        live = Path(self.session.logpath)
        self.assertEqual(live.parent, target)
        self.assertTrue(live.name.startswith('ssh-'))
        text = live.read_text()
        for marker in ('before migration', 'more output', 'after reopen'):
            self.assertEqual(text.count(marker), 1)

    def test_live_writers_continue_across_two_rollbacks_without_mixing_or_repeating_logs(self):
        from decklab_core.queries import ArchiveQueries
        today = time.strftime('%Y%m%d')
        stamp = time.strftime('%Y-%m-%d %H:%M:%S')
        old = Path(self.device.stable_dir())
        target = Path(self.root, self.serial)
        target.mkdir(exist_ok=True)
        uart = old / ('serial-' + today + '.log')
        uart.write_text(stamp + '  UART first\n')
        kept = target / uart.name
        kept.write_text(stamp + '  UART original\n')
        for line in ('second', 'third'):
            with mock.patch.object(self.store, 'bind', side_effect=RuntimeError('failed commit')):
                with self.assertRaisesRegex(RuntimeError, 'failed commit'):
                    self.manager.identify(self.device, self.fields)
            self.session._append('SSH ' + line + '\n')
            with uart.open('a') as stream:
                stream.write(stamp + '  UART ' + line + '\n')
        self.manager.identify(self.device, self.fields)
        self.session._append('SSH final\n')
        logs = self.device.log_files()
        self.assertEqual([r['kind'] for r in logs].count('ssh'), 1)
        text = Path(self.session.logpath).read_text()
        for marker in ('before migration', 'SSH second', 'SSH third', 'SSH final'):
            self.assertEqual(text.count(marker), 1)
        window = ArchiveQueries.serial_interval(self.device, time.time() - 90, time.time() + 90)
        self.assertNotIn('SSH', window['data'])
        for marker in ('original', 'first', 'second', 'third'):
            self.assertEqual(window['data'].count('UART ' + marker), 1)

    def test_migrated_session_logs_keep_their_channel_including_legacy_names(self):
        from decklab_core.queries import ArchiveQueries
        from decklab_core.serial_log import SerialLog
        source = Path(self.device.stable_dir())
        target = Path(self.root, self.serial)
        target.mkdir(exist_ok=True)
        stamp = time.strftime('%Y-%m-%d %H:%M:%S')
        for kind in ('ssh', 'adb'):
            name = kind + '-session-' + time.strftime('%Y%m%d') + '.log'
            connection = 'serial-' + 'c' * 24 + '-'
            for prefix in ('', 'a' * 12 + '-', 'b' * 24 + '-', connection,
                           'd' * 12 + '-' + connection, connection + 'e' * 24 + '-'):
                (target / (prefix + name)).write_text(stamp + '  original ' + kind + '\n')
            for data in ('one', 'two'):
                (source / name).write_text(stamp + '  migrated ' + data + '\n')
                staged = stage_logs(str(source), str(target))
                path, = [Path(dst) for src, dst in staged if Path(src).name == name]
                self.assertTrue(path.name.startswith(kind + '-'))
        self.manager.identify(self.device, self.fields)
        self.assertTrue(all(item['kind'] in ('ssh', 'adb') for item in self.device.log_files()))
        self.assertEqual(ArchiveQueries.serial_interval(self.device, time.time() - 90, time.time() + 90)['data'], '')
        self.device.logpath = None
        self.assertEqual(ArchiveQueries._live_preview(self.device).payload['file'], '')
        self.assertEqual(SerialLog._archive_tail(target), [])
        legacy = 'f' * 12 + '-serial-' + time.strftime('%Y%m%d') + '.log'
        (target / legacy).write_text(stamp + '  UART only\n')
        self.assertEqual(ArchiveQueries._live_preview(self.device).payload['file'], legacy)
        self.assertEqual([line['text'] for line in SerialLog._archive_tail(target)], ['UART only'])

    def test_cleanup_failure_keeps_committed_writer_at_destination(self):
        with mock.patch('decklab_core.devices.finish_staged', side_effect=OSError('cleanup failed')):
            with self.assertRaises(OSError):
                self.manager.identify(self.device, self.fields)
        self.session._append('after committed cleanup failure\n')
        self.assertEqual(self.store.get(self.serial)['info']['identity_status'], 'confirmed')
        self.assertEqual(Path(self.session.logpath).parent, Path(self.root) / self.serial)
        self.assertIn('after committed cleanup failure', Path(self.session.logpath).read_text(encoding='utf-8'))

    def test_pending_opener_blocks_migration_before_database_or_handle_changes(self):
        handle = self.session.logf
        self.device.ssh_pending = 1
        try:
            with self.assertRaises(IdentityError):
                self.manager.identify(self.device, self.fields)
            self.assertIs(self.session.logf, handle)
            self.assertFalse(handle.closed)
            self.assertEqual(self.store.get(self.serial)['info']['identity_status'], 'provisional')
        finally:
            self.device.ssh_pending = 0

    def test_boot_marker_promotion_moves_sessions_logs_and_persisted_history(self):
        marker = 'boot-11111111-2222-4333-8444-555555555555'
        self.store.bind({'serial': marker, 'hostname': 'old-board', 'serial_source': 'boot-marker',
                         'identity_status': 'provisional'}, 'fake-usb', '/fake/tty')
        manager = Manager(self.store)
        self.addCleanup(manager.close)
        old_board = manager.boards[marker]
        old_directory = Path(self.root) / old_board.archive_path
        session = WindowsSession('ssh-marker', '192.0.2.1', 'old-board', str(old_directory))
        session.store = self.store
        self.store.open_session(session.sid, marker, 'agent', 'diagnosis', session.ip)
        old_board.sessions.sessions[session.sid] = session
        session._append('before EEPROM provisioning\n')
        new_serial = 'ONIE-DEMO-00001'
        connection = Device('fake-usb', '/fake/tty', manager)
        connection.present = True
        manager.devices['fake-usb'] = connection
        manager.identify(connection, {'serial': new_serial, 'eeprom_serial': new_serial,
                                      'boot_marker': marker, 'hostname': 'new-board'})
        session._append('after EEPROM provisioning\n')
        self.assertNotIn(marker, manager.boards)
        self.assertIsNone(self.store.get(marker))
        self.assertIs(connection.get_session(session.sid), session)
        self.assertEqual(self.store.sessions(new_serial)[0]['sid'], session.sid)
        self.assertEqual(Path(session.logpath).parent, Path(self.root) / new_serial)
        text = Path(session.logpath).read_text(encoding='utf-8')
        self.assertIn('before EEPROM provisioning', text)
        self.assertIn('after EEPROM provisioning', text)
        self.assertFalse(old_directory.exists())


class WindowsAdapterContracts(unittest.TestCase):
    def session(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        session = WindowsSession('ssh-windows', '192.0.2.1', 'board', temporary.name)
        session.store = mock.Mock()
        self.addCleanup(session.close)
        return session

    def test_shell_failure_closes_client_and_audits_once(self):
        session = self.session()
        client = mock.Mock()
        client.invoke_shell.side_effect = paramiko.SSHException('shell denied')
        with mock.patch('decklab_core.sessions_windows._connect', return_value=client) as connect:
            self.assertFalse(session.ensure())
            self.assertFalse(session.ensure())
            session.close()
        connect.assert_called_once()
        client.close.assert_called_once()
        session.store.close_session.assert_called_once()
        self.assertIn('shell denied', session.snapshot()['transport_error'])

    def test_timeout_setup_failure_closes_channel_and_client(self):
        session = self.session()
        client, channel = mock.Mock(), mock.Mock()
        client.invoke_shell.return_value = channel
        channel.settimeout.side_effect = OSError('channel gone')
        with mock.patch('decklab_core.sessions_windows._connect', return_value=client):
            self.assertFalse(session.ensure())
        channel.close.assert_called_once()
        client.close.assert_called_once()
        self.assertTrue(session._disposed.is_set())

    def test_close_interrupts_reader_and_resources_are_disposed_once(self):
        session = self.session()
        client, channel = mock.Mock(), mock.Mock()
        client.invoke_shell.return_value = channel
        entered, release = threading.Event(), threading.Event()

        def receive(count):
            entered.set()
            release.wait(5)
            return b''

        channel.recv.side_effect = receive
        channel.close.side_effect = release.set
        with mock.patch('decklab_core.sessions_windows._connect', return_value=client):
            self.assertTrue(session.ensure())
            try:
                self.assertTrue(entered.wait(2))
                session.close()
            finally:
                release.set()
                session._thread.join(timeout=3)
        self.assertFalse(session._thread.is_alive())
        channel.close.assert_called_once()
        client.close.assert_called_once()
        session.store.close_session.assert_called_once()

    def test_channel_cleanup_failure_still_closes_client_and_reports_error(self):
        session = self.session()
        client, channel = mock.Mock(), mock.Mock()
        session.client, session.fd = client, channel
        channel.close.side_effect = OSError('channel close failed')
        session._finish()
        self.assertTrue(session._disposed.is_set())
        client.close.assert_called_once()
        session.store.close_session.assert_called_once()
        self.assertIn('channel close failed', session.snapshot()['transport_error'])


if __name__ == '__main__':
    unittest.main()

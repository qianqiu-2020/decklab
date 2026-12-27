"""Run the embedded GNOME probes without a desktop, bus or device."""
import os
from pathlib import Path
import subprocess
from types import ModuleType, SimpleNamespace
import unittest
from unittest import mock


SCRIPTS = Path(__file__).resolve().parents[1] / 'native/mcp-gateway/internal/stationdesktop'


def embedded(name):
    module = ModuleType(name)
    for filename in ('desktop_gnome_setup.py', name + '.py'):
        source = SCRIPTS / filename
        exec(compile(source.read_text(encoding='utf-8'), str(source), 'exec'), module.__dict__)
    return module


@unittest.skipUnless(os.name == 'posix', 'the board runs GNOME on Linux')
class FirstUserTests(unittest.TestCase):
    def setUp(self):
        self.setup = embedded('desktop_initial_user')
        self.user = SimpleNamespace(pw_name='example', pw_uid=1000, pw_gid=1000)

    def test_handover_requires_existing_services_and_free_endpoint(self):
        target = embedded('desktop_gnome_target')
        names = ['org.gnome.Mutter.RemoteDesktop', 'org.gnome.Mutter.ScreenCast',
                 'org.gnome.Shell', target.HANDOVER]
        for changed in [None, *names]:
            def reply(args, **options):
                self.assertEqual(args[-3:-1], ['NameHasOwner', 's'])
                self.assertEqual(options['user'], self.user.pw_uid)
                present = (args[-1] != target.HANDOVER) != (args[-1] == changed)
                return SimpleNamespace(returncode=0, stdout='b true' if present else 'b false')

            with self.subTest(changed=changed), mock.patch.object(subprocess, 'run', side_effect=reply) as call:
                self.assertEqual(target.handover_ready('example', self.user), changed is None)
                self.assertEqual([args[0][0][-1] for args in call.call_args_list],
                                 names if changed is None else names[:names.index(changed) + 1])

    def test_offline_helper_waits_for_its_own_dispatcher_object(self):
        target = embedded('desktop_gnome_target')
        root = '/org/gnome/RemoteDesktop/Rdp/Handovers'
        obj = root + '/sessionc2'
        route = {'org.gnome.RemoteDesktop.Rdp.Handover': {}}
        row = ('/example', '/client', 'c2')
        # A new GDM greeter can exist without a pending GRD handover, or
        # while only a previous session is registered. Never launch twice.
        for routes, calls in (([{}, {obj: {}}, {obj + '0': route}], 0),
                              ([{}, {obj: route}, {obj: route}], 1)):
            with self.subTest(calls=calls), \
                    mock.patch.object(target, 'remote_sessions', return_value=[row]), \
                    mock.patch.object(target, 'network_offline', return_value=True), \
                    mock.patch.object(target.signal, 'signal'), \
                    mock.patch.object(target.select, 'select', side_effect=[([],)] * 3 + [([0],)]), \
                    mock.patch.object(target, 'bus_value', side_effect=[[r] for r in routes]) as read, \
                    mock.patch.object(target, 'start_handover') as start:
                target.monitor_handover([])
                self.assertEqual(start.call_count, calls)
                if calls:
                    start.assert_called_once_with('c2')
                self.assertTrue(read.called)
                for call in read.call_args_list:
                    self.assertIn('--auto-start=no', call.args)
                    self.assertEqual(call.args[-3:], (root, 'org.freedesktop.DBus.ObjectManager', 'GetManagedObjects'))

    def test_handover_reaps_only_its_children_on_eof_or_interrupt(self):
        target = embedded('desktop_gnome_target')
        for interrupt in (None, 'query', 'start'):
            child = mock.Mock(poll=mock.Mock(return_value=None))
            handlers = {}

            def remember(sig, handler):
                handlers[sig] = handler

            def pending(session):
                if interrupt == 'query':
                    handlers[target.signal.SIGHUP]()
                return True

            def launch(session):
                if interrupt == 'start':
                    handlers[target.signal.SIGTERM]()
                return child

            existing = ('/display', '/old', 'c1')
            fresh = ('/new', '/client', 'c2')
            with self.subTest(interrupt=interrupt), \
                    mock.patch.object(target, 'remote_sessions', return_value=[existing, fresh]), \
                    mock.patch.object(target, 'network_offline', return_value=True), \
                    mock.patch.object(target.signal, 'signal', side_effect=remember), \
                    mock.patch.object(target.select, 'select', side_effect=[([],), ([0],)]), \
                    mock.patch.object(target, 'handover_pending', side_effect=pending), \
                    mock.patch.object(target, 'start_handover', side_effect=launch) as start:
                target.monitor_handover([existing])
                if interrupt == 'query':
                    start.assert_not_called()
                    child.terminate.assert_not_called()
                else:
                    start.assert_called_once_with('c2')
                    child.terminate.assert_called_once_with()
                    child.wait.assert_called_once()
                    self.assertLess(child.wait.call_args.kwargs['timeout'], .75)
                child.kill.assert_not_called()

    def test_handover_helpers_share_one_cleanup_deadline(self):
        target = embedded('desktop_gnome_target')
        finished, slow, last = mock.Mock(), mock.Mock(), mock.Mock()
        finished.poll.return_value = 0
        slow.poll.return_value = last.poll.return_value = None

        def timeout(**kwargs):
            # All active helpers must receive the stop before waiting for any one.
            last.terminate.assert_called_once_with()
            raise subprocess.TimeoutExpired('helper', kwargs['timeout'])

        slow.wait.side_effect = timeout
        with mock.patch.object(target.time, 'monotonic', side_effect=[0., .01, 1.]):
            target.stop_handovers([finished, slow, last])
        finished.terminate.assert_not_called()
        slow.terminate.assert_called_once_with()
        slow.wait.assert_called_once()
        self.assertGreater(slow.wait.call_args.kwargs['timeout'], 0)
        for child in (finished, slow, last):
            child.kill.assert_not_called()
        last.wait.assert_not_called()

    def test_login_snapshot_restarts_only_on_changed_membership(self):
        s = self.setup
        greeter = 'Id=c1\nClass=greeter'
        desktop = 'Id=2\nClass=user'
        gone = subprocess.CalledProcessError(1, ['loginctl', 'show-session'])
        for stale in (gone, desktop):
            with self.subTest(stale=type(stale).__name__):
                s.command = mock.Mock(side_effect=['c1\n2', greeter, stale, 'c1', greeter, 'c1'])
                self.assertEqual(s.sessions(), [{'Id': 'c1', 'Class': 'greeter'}])
                self.assertEqual([c.args[1] for c in s.command.call_args_list],
                                 ['list-sessions', 'show-session', 'show-session',
                                  'list-sessions', 'show-session', 'list-sessions'])
        # A user who arrived during enumeration must appear in the new snapshot.
        s.command = mock.Mock(side_effect=['c1', greeter, 'c1\n2', greeter, desktop, 'c1\n2'])
        self.assertEqual([r['Id'] for r in s.sessions()], ['c1', '2'])

    def test_incomplete_login_snapshot_cannot_authorize_an_action(self):
        s = self.setup
        gone = subprocess.CalledProcessError(1, ['loginctl', 'show-session'])
        for replies, error in [
                (['c1', gone, 'c1'], subprocess.CalledProcessError),
                (['c1', 'Id=c2\nClass=greeter'], ValueError),
                (['c1\nc1'], ValueError),
                (['c1', gone, 'c2', gone, 'c3', gone, 'c4'], ValueError)]:
            with self.subTest(replies=len(replies)):
                s.command = mock.Mock(side_effect=replies)
                self.assertRaises(error, s.sessions)
                self.assertEqual(s.command.call_count, len(replies))

    def test_no_overwrite_even_when_accounts_service_is_empty(self):
        s = self.setup
        s.accounts = mock.Mock(side_effect=['b true', 'ao 0'])
        s.normal_users = mock.Mock(return_value=[])
        with (mock.patch.object(s.grp, 'getgrnam', return_value=SimpleNamespace(gr_mem=[])) as sudo,
              mock.patch.object(s.pwd, 'getpwnam', side_effect=KeyError) as lookup,
              mock.patch.object(s.os.path, 'lexists', return_value=False) as home):
            s.setup_empty('example')
            home.return_value = True
            self.assertRaises(ValueError, s.setup_empty, 'example')
            home.return_value = False
            lookup.side_effect = None
            lookup.return_value = self.user
            self.assertRaises(ValueError, s.setup_empty, 'example')
            lookup.side_effect = KeyError
            sudo.return_value.gr_mem = ['other']
            self.assertRaises(ValueError, s.setup_empty, 'example')
            sudo.return_value.gr_mem = []
            s.normal_users.return_value = [self.user]
            self.assertRaises(ValueError, s.setup_empty, 'example')
        self.assertEqual(s.accounts.call_count, 2)

    def test_password_page_requires_both_empty_masked_rows(self):
        wizard = object.__new__(self.setup.Wizard)
        wizard.page = mock.Mock(return_value={'Password', 'Set a Password for example'})
        wizard.entries = [mock.Mock(), mock.Mock()]
        wizard.tree = lambda row: [row.reveal]
        wizard.states = lambda node, *states: all(state in node.states for state in states)
        for field, shortcut, caption in zip(wizard.entries, ('Alt+p', 'Alt+c'),
                                           ('Password Password', 'Confirm Password Confirm Password')):
            row = field.get_parent().get_parent().get_parent()
            row.get_role_name.return_value = 'list item'
            row.get_name.return_value = caption
            row.reveal.get_role_name.return_value = 'button'
            row.reveal.get_name.return_value = 'Show Password'
            row.reveal.states = set()
            field.get_attributes.return_value = {'keyshortcuts': shortcut}
            field.get_character_count.return_value = 0
            field.states = {'SENSITIVE', 'EDITABLE'}
        self.assertEqual(wizard.password_fields('example', [0, 0]), wizard.entries)
        self.assertRaises(ValueError, wizard.password_fields, 'other', [0, 0])
        row.reveal.states.add('PRESSED')
        self.assertRaises(ValueError, wizard.password_fields, 'example', [0, 0])
        row.reveal.states.clear()
        field.get_character_count.return_value = 1
        self.assertRaises(ValueError, wizard.password_fields, 'example', [0, 0])
        field.get_character_count.return_value = 0
        wizard.entries.reverse()
        self.assertRaises(ValueError, wizard.password_fields, 'example', [0, 0])

    def test_local_exit_requires_uninhibited_session_without_activation(self):
        for inhibited in ['b true', 'b false', '', subprocess.CalledProcessError(1, 'busctl')]:
            with self.subTest(reply=inhibited):
                self.setup.command = mock.Mock(side_effect=['', 'b true', inhibited])
                self.assertEqual(self.setup.session_ready(self.user), inhibited == 'b false')
                for call in self.setup.command.call_args_list[1:]:
                    self.assertIn('--auto-start=no', call.args)
                self.assertEqual(call.args[-3:], ('IsInhibited', 'u', '1'))

    def test_only_the_original_local_desktop_can_exit_once(self):
        s = self.setup
        row = dict(Id='c1', Name='example', Seat='seat0', Remote='no', Class='user',
                   Active='yes', LockedHint='no', User='1000', Type='wayland', Service='gdm-password')
        s.command = mock.Mock(return_value='c1')
        for changed in [dict(LockedHint='yes'), dict(Seat=''), dict(Remote='yes'), dict(Name='other')]:
            s.sessions = mock.Mock(return_value=[dict(row, **changed)])
            self.assertIsNone(s.snapshot(self.user, None)[2])
        s.sessions = mock.Mock(return_value=[row, dict(row, Id='other')])
        self.assertIsNone(s.snapshot(self.user, None)[2])
        active, empty = (False, 'active', row), (True, 'empty', None)
        for outcome in ['complete', 'changed', 'inhibited', 'still-active', 'lost-response']:
            with self.subTest(outcome=outcome):
                s.time = mock.Mock()
                s.time.monotonic.side_effect = range(200)
                s.account_status = mock.Mock(return_value=(self.user, True))
                s.command = mock.Mock()
                s.signal = mock.Mock()
                s.receive = mock.Mock(return_value=outcome != 'lost-response')
                s.session_ready = lambda user: outcome != 'inhibited' or not s.signal.called
                s.snapshot = mock.Mock(side_effect=lambda *_: (
                    active if not s.signal.called or outcome == 'still-active' else
                    (False, 'active', dict(row, Id='other')) if outcome == 'changed' else
                    empty if s.command.called else active))
                if outcome == 'complete':
                    s.settle(self.user, 'binding')
                else:
                    self.assertRaises(ValueError, s.settle, self.user, 'binding')
                s.signal.assert_called_once_with('logout', binding='binding')
                if outcome in ('complete', 'still-active'):
                    s.command.assert_called_once_with('gnome-session-quit', '--logout', '--no-prompt', user=self.user)
                else:
                    s.command.assert_not_called()

    def test_local_exit_needs_continuous_desktop_readiness(self):
        # An unconfirmed session or a transient greeter between two local
        # observations must not count toward the desktop's settling time.
        for gap in [(False, 'unknown', None), (True, 'empty', None)]:
            with self.subTest(gap=gap):
                s = self.setup
                s.time = mock.Mock()
                s.time.monotonic.side_effect = range(200)
                s.account_status = mock.Mock(return_value=(self.user, True))
                s.command, s.signal = mock.Mock(), mock.Mock()
                s.receive = mock.Mock(return_value=True)
                s.session_ready = mock.Mock(return_value=True)
                active = (False, 'active', {'Id': 'c1'})
                s.snapshot = mock.Mock(side_effect=[active, active, gap] * 50)
                self.assertRaises(ValueError, s.settle, self.user, 'binding')
                s.signal.assert_not_called()
                s.command.assert_not_called()

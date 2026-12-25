"""Run the board probes against synthetic files and read-only command replies."""
import contextlib
import errno
import io
import json
import os
from pathlib import Path, PurePosixPath
import stat
import subprocess
import sys
from types import SimpleNamespace
import unittest
from unittest.mock import patch


TARGET = Path(__file__).resolve().parents[1]
GNOME = (TARGET / 'desktop_gnome_target.py').read_text()
LXQT = (TARGET / 'desktop_lxqt_target.py').read_text()
HOME = '/var/lib/gnome-remote-desktop'
RUNTIME = '/run/user/1000'
SESSION = 'Active=yes\nType=wayland\nClass=user\nName=example\n'
SEAT = SESSION + 'Remote=no\nUser=1000\nScope=session-c1.scope\n'
LIMIT = 'desktop_access_limited'


def probe(system, uid=2000, automatic=True, stage_only=False, denial=errno.EACCES, ssh=False,
          platform='linux', owner=None, installed=True, release=None, session=None,
          seats=1, command_error=None, accounts='b false', existing=True, grd_error=None, changed=False):
    gnome = system == 'debian'
    commands = []
    stats = 0

    def query(argv, **kwargs):
        commands.append(PurePosixPath(argv[0]).name)
        if argv[0] == 'busctl':
            return accounts
        if argv[0] == 'loginctl':
            if command_error:
                raise command_error
            if argv[1] == 'show-seat':
                return 'c1' if gnome else 'ActiveSession=c1'
            if argv[1] == 'show-session':
                if session is not None:
                    return session
                return SESSION if gnome else SEAT
        if commands[-1] == 'grdctl':
            assert argv[0] == ('/usr/bin/grdctl' if automatic else 'grdctl')
            if grd_error:
                raise grd_error
            if not automatic or not uid:
                assert argv[1:] == ('--system', 'status', '--show-credentials')
                return 'RDP:\n Status: disabled\n'
            if argv[1:] == ('status', '--show-credentials') and uid == 888:
                return ('RDP:\n Status: enabled\n Port: 3389\n TLS fingerprint: ' + 'a' * 64
                        + '\n Username: demo\n Password: dummy\n')
        raise AssertionError('unexpected command')

    class TargetPath(PurePosixPath):
        def read_text(self):
            assert str(self) == '/etc/os-release'
            return release or 'ID=' + system

        def is_file(self):
            assert str(self) in ('/usr/bin/wayvnc', '/usr/bin/grdctl')
            return installed

        def lstat(self):
            nonlocal stats
            key = str(self)
            if key == HOME + '/.local' and denial:
                raise OSError(denial, 'private-example')
            if key.startswith(HOME):
                mode, user = stat.S_IFDIR, 888
            elif key == RUNTIME:
                mode, user = stat.S_IFDIR, 1000
            elif key.startswith(RUNTIME + '/wayland-'):
                mode, user = stat.S_IFSOCK, 1000
            else:
                raise FileNotFoundError()
            stats += 1
            if changed and stats > 1:
                user = 777
            return os.stat_result((mode, 1, 1, 1, user if owner is None else owner, 1, 0, 0, 0, 0))

        def iterdir(self):
            assert str(self) == RUNTIME
            if denial:
                raise OSError(denial, 'private-example')
            return [self / f'wayland-{n}' for n in range(seats)]

        def glob(self, pattern):
            return self.iterdir()

    def account(name):
        assert name == 'gnome-remote-desktop'
        if not existing:
            raise KeyError(name)
        return SimpleNamespace(pw_uid=888, pw_dir=HOME)

    transport = ('ssh' if ssh else 'adb') if automatic and not stage_only else ''
    args = ['--stage-only'] if stage_only else ['--usb-rdp']
    if transport:
        args = ['--ssh-inspect'] if ssh else ['--usb-rdp', '--check-access']
    script = GNOME if gnome else LXQT + f'\nreport_lxqt(transport={transport!r})'
    output = io.StringIO()
    blocked = AssertionError('unexpected active operation')
    with (patch('pathlib.Path', TargetPath), patch('pwd.getpwnam', account),
          patch('pwd.getpwuid', return_value=SimpleNamespace(pw_name='gnome-remote-desktop')),
          patch('os.geteuid', return_value=uid), patch('os.getuid', return_value=uid),
          patch('sys.argv', ['-'] + args), patch('sys.platform', platform),
          patch('subprocess.check_output', query), patch('subprocess.Popen', side_effect=blocked),
          patch('socket.socket', side_effect=blocked), contextlib.redirect_stdout(output)):
        exec(compile(script, '<target>', 'exec'), {'__name__': '__main__'})
    return json.loads(output.getvalue()), commands


class AccessProbes(unittest.TestCase):
    def test_exact_reports(self):
        for denial in (errno.EPERM, errno.EACCES):
            result, checks = probe('debian', denial=denial)
            self.assertEqual(result, {LIMIT: 'gnome-grdctl', 'system': 'debian', 'uid': '2000'})
            self.assertEqual(checks, ['busctl', 'loginctl', 'loginctl'])
            result, checks = probe('bianbu', denial=denial)
            self.assertEqual(result, {LIMIT: 'lxqt-seat', 'system': 'bianbu', 'uid': '2000', 'seat_uid': '1000'})
            self.assertEqual(checks, ['loginctl', 'loginctl'])
        # A confirmed socket owned by a different user would fail serve_lxqt.
        self.assertEqual(probe('bianbu', denial=None)[0], result)

    def test_unconfirmed_or_unrelated_denials(self):
        for system in ('debian', 'bianbu'):
            for case in (dict(platform='other'), dict(denial=errno.EIO), dict(denial=errno.ENOENT),
                         dict(release='ID=' + system + '\nID=other'), dict(owner=777), dict(changed=True),
                         dict(command_error=PermissionError(errno.EACCES, 'private-example')),
                         dict(command_error=subprocess.TimeoutExpired('loginctl', 1)),
                         dict(session=''), dict(session=SESSION + 'Active=no\n'), dict(stage_only=True)):
                with self.subTest(system=system, case=case):
                    result, checks = probe(system, **case)
                    self.assertNotIn(LIMIT, result)
                    self.assertNotIn('grdctl', checks)

    def test_no_privilege_request_for_unconfirmed_gnome(self):
        for case in (dict(existing=False), dict(installed=False), dict(accounts='b true'),
                     dict(accounts='invalid'), dict(denial=None)):
            with self.subTest(case=case):
                result, checks = probe('debian', **case)
                self.assertNotIn(LIMIT, result)
                self.assertNotIn('grdctl', checks)
        for case in (dict(automatic=False), dict(uid=0)):
            result, checks = probe('debian', **case)
            self.assertEqual(result['stage'], 'login')
            self.assertEqual(checks[-1], 'grdctl')

    def test_grdctl_errors_are_not_a_retry_signal(self):
        for uid in (0, 888):
            for error in (PermissionError(errno.EACCES, 'private-example'),
                          subprocess.CalledProcessError(1, 'grdctl'), subprocess.TimeoutExpired('grdctl', 1)):
                result, checks = probe('debian', uid=uid, grd_error=error)
                self.assertEqual(checks.count('grdctl'), 1)
                self.assertEqual(result['stage'], 'login')
                self.assertNotIn(LIMIT, result)
                self.assertNotIn('private-example', json.dumps(result))

    def test_ssh_uses_its_own_permissions(self):
        for system in ('debian', 'bianbu'):
            expected, _ = probe(system)
            self.assertEqual(probe(system, ssh=True)[0], dict(expected, transport='ssh'))
            self.assertNotIn(LIMIT, probe(system, ssh=True, stage_only=True)[0])
        for ssh in (True, False):
            result, _ = probe('debian', uid=888, ssh=ssh)
            self.assertEqual(result['port'], 3389)
            self.assertEqual(probe('bianbu', uid=1000, ssh=ssh, denial=None)[0]['stage'], 'lxqt-desktop')
        result, checks = probe('debian', ssh=True, denial=None)
        self.assertNotIn('grdctl', checks)
        self.assertNotIn(LIMIT, result)

    def test_other_seat_states(self):
        for case in (dict(denial=None, seats=0), dict(denial=None, seats=2),
                     dict(session=SEAT.replace('Remote=no', 'Remote=yes')),
                     dict(session=SEAT.replace('session-c1', 'session-c2')),
                     dict(session=SEAT + 'User=1000\n'), dict(automatic=False),
                     dict(uid=0), dict(uid=1000)):
            with self.subTest(case=case):
                result, _ = probe('bianbu', **case)
                self.assertEqual(result['stage'], 'lxqt-unavailable')
        for uid in (0, 1000):
            self.assertEqual(probe('bianbu', uid=uid, denial=None)[0]['stage'], 'lxqt-desktop')


if __name__ == '__main__':
    unittest.main()

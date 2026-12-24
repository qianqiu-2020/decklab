"""Exercise removal hooks with all station, service and privilege calls stubbed."""
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]


class FleetUninstallTests(unittest.TestCase):
    @unittest.skipUnless(shutil.which('sh'), 'requires a POSIX shell')
    def test_ubuntu_only_removes_settled_self_enrollment_once(self):
        source = (ROOT / 'packaging/prerm').read_text()
        self.assertNotIn('leave-center', (ROOT / 'packaging/postrm').read_text())
        self.assertEqual(source.count('leave-center'), 1)
        # Exercise only the removal branch. All commands in this fixture
        # are shell builtins. No installed program or real unit is touched.
        start = source.index('if [ "$1" = remove ]')
        body = (source[start:].replace('[ -d /run/systemd/system ]', 'true')
                .replace('/lib/systemd/system/', './')
                .replace('[ -f /usr/lib/decklab/fleet-center.json ]', '[ -f fleet-center.json ]')
                .replace('cd /usr/lib/decklab', 'cd .')
                .replace('/usr/sbin/runuser ', 'mock_runuser ')
                .replace('systemctl show ', 'mock_show ')
                .replace('deb-systemd-helper ', 'mock_service ')
                .replace('deb-systemd-invoke ', 'mock_service '))
        self.assertNotIn('/usr/sbin/runuser', body)
        self.assertNotIn('deb-systemd-invoke ', body)
        script = '''
set -eu
mock_runuser() { echo "admin $*"; return "$ADMIN_EXIT"; }
mock_service() { echo "$*"; }
mock_show() {
    if [ "$3" = "${BUSY_UNIT:-}" ]; then echo active; else echo inactive; fi
    return "${SHOW_EXIT:-0}"
}
''' + body
        with tempfile.TemporaryDirectory() as temp:
            def run(*args, **env):
                return subprocess.run([shutil.which('sh'), '-c', script, 'prerm', *args], text=True,
                                      env={'PATH': temp, 'ADMIN_EXIT': '0', **env}, cwd=temp, check=True,
                                      stdout=subprocess.PIPE, stderr=subprocess.PIPE)

            self.assertNotIn('leave-center', run('remove').stdout)
            (Path(temp) / 'fleet-center.json').touch()
            normal = run('remove').stdout
            self.assertEqual(normal.count('leave-center --apply'), 1)
            self.assertIn('admin -u decklab -- /usr/bin/env -i PATH=/usr/bin:/bin '
                          'HOME=/data/decklab-data /usr/bin/decklab-admin leave-center --apply --uninstall', normal)
            for service in ('decklab.service', 'decklab-agent-runner.service', 'decklab-collector.service'):
                self.assertLess(normal.index('stop ' + service), normal.index('leave-center'))
            for skip in (run('upgrade', '2.0'), run('remove', 'in-favour', 'decklab-station', '2.0'),
                         run('failed-upgrade', '2.0'), run('abort-remove'), run('deconfigure'),
                         run('remove', DPKG_ROOT='/staging'), run('remove', DECKLAB_KEEP_REGISTRATION='1')):
                self.assertNotIn('leave-center', skip.stdout)
            (Path(temp) / 'decklab-titanx.service').touch()
            for blocked in (run('remove', BUSY_UNIT='decklab-agent-runner.service'),
                            run('remove', BUSY_UNIT='decklab-titanx.service'), run('remove', SHOW_EXIT='1')):
                self.assertNotIn('leave-center', blocked.stdout)
                self.assertIn('Keep all data', blocked.stderr)
            unconfirmed = run('remove', ADMIN_EXIT='2')
            self.assertEqual(unconfirmed.stdout.count('leave-center'), 1)
            self.assertIn('Keep all data', unconfirmed.stderr)
            pending = run('remove', ADMIN_EXIT='3')
            self.assertEqual(pending.stdout.count('leave-center'), 1)
            self.assertNotIn('Leave center', pending.stderr)

    def test_windows_removal_is_separate_from_upgrade_and_does_not_delete_data(self):
        source = (ROOT / 'packaging/decklab-windows.iss').read_text(encoding='utf-8-sig')
        self.assertIn(r'Name: "{app}\data"; Flags: uninsneveruninstall', source)
        self.assertNotIn(r'\data', source.split('[UninstallDelete]')[1].split('[Dirs]')[0])
        self.assertEqual(source.count('leave-center --apply'), 1)
        action = source.split('function LeaveCenterOnRemoval: Integer;')[1].split('procedure CurUninstallStepChanged')[0]
        self.assertLess(action.index('ElevatedUninstallToken <> 0'), action.index('Exec(ProgramFile'))
        self.assertLess(action.index('GetSHA256OfFile(ProgramFile)'), action.index('Exec(ProgramFile'))
        self.assertIn('FleetConfigDigest', action)
        self.assertIn('ewWaitUntilTerminated', action)
        self.assertIn('admin --base "', action)
        self.assertNotIn('PowerShell', action)
        body = source.split('procedure CurUninstallStepChanged')[1].split('#endif')[0]
        for condition in ('CurUninstallStep <> usUninstall', 'IsAutomaticUpdate', 'KEEPREGISTRATION',
                          'if not UninstallSilent then', 'mbConfirmation, MB_YESNO) <> IDYES then Exit'):
            self.assertLess(body.index(condition), body.index('case LeaveCenterOnRemoval'))
        self.assertEqual(len(re.findall(r'\bLeaveCenterOnRemoval\b', source.split('[Code]')[1])), 3)
        self.assertIn("3: Notice := ExpandConstant('{cm:CenterDomainPending}')", body)
        self.assertIn('CenterReleaseUnknown', body)


if __name__ == '__main__':
    unittest.main()

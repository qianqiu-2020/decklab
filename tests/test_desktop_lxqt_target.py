"""Exercise the embedded Bianbu probe against a temporary board filesystem."""
from contextlib import redirect_stdout
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock


SCRIPT = Path(__file__).resolve().parents[1] / 'native/mcp-gateway/internal/stationdesktop/desktop_lxqt_target.py'


@unittest.skipUnless(os.name == 'posix', 'the board script imports pwd')
class BianbuDesktopProbeTests(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.root = Path(folder.name)
        (self.root / 'run/user/1000').mkdir(parents=True)
        spec = importlib.util.spec_from_file_location('desktop_lxqt_target', SCRIPT)
        self.probe = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(self.probe)
        self.probe.Path = lambda path: self.root / path.lstrip('/')
        self.probe.lxqt_seat = mock.Mock(return_value=None)
        self.probe.prepare_headless = mock.Mock(side_effect=AssertionError('probe changed the display'))
        self.probe.subprocess = mock.Mock(spec=subprocess)
        self.probe.subprocess.SubprocessError = subprocess.SubprocessError
        self.probe.subprocess.check_output.return_value = 'LoadState=not-found\nActiveState=inactive\n'
        self.probe.subprocess.run.side_effect = AssertionError('unexpected command')
        self.probe.subprocess.Popen.side_effect = AssertionError('unexpected worker')

    def report(self):
        output = io.StringIO()
        with redirect_stdout(output):
            self.probe.report_lxqt()
        return json.loads(output.getvalue())

    def test_minimal_system_has_no_desktop_even_with_graphical_default(self):
        (self.root / 'etc/systemd/system').mkdir(parents=True)
        (self.root / 'etc/systemd/system/default.target').symlink_to('graphical.target')
        report = self.report()
        self.assertEqual(report['stage'], 'lxqt-not-installed')
        self.assertFalse(report['headless'])
        self.probe.lxqt_seat.assert_not_called()
        self.probe.subprocess.check_output.assert_called_once()
        argv = self.probe.subprocess.check_output.call_args.args[0]
        self.assertEqual(argv[:3], ['/usr/bin/systemctl', 'show', 'display-manager.service'])

    def test_installed_components_or_session_markers_keep_unavailable(self):
        for path in ('usr/bin/wayvnc', 'usr/bin/labwc', 'usr/bin/lxqt-session', 'usr/bin/gnome-shell',
                     'usr/bin/grdctl', 'usr/share/wayland-sessions/custom.desktop',
                     'usr/share/xsessions/custom.desktop', 'run/user/1000/wayland-0'):
            with self.subTest(path=path):
                marker = self.root / path
                marker.parent.mkdir(parents=True, exist_ok=True)
                marker.touch()
                self.assertEqual(self.report()['stage'], 'lxqt-unavailable')
                marker.unlink()
        self.probe.lxqt_seat.assert_called_once()
        (self.root / 'usr/bin/wayvnc').symlink_to('missing')
        self.assertEqual(self.report()['stage'], 'lxqt-unavailable')
        self.probe.subprocess.check_output.assert_not_called()

    def test_service_or_probe_uncertainty_keeps_unavailable(self):
        for status in ('LoadState=loaded\nActiveState=inactive\n', 'LoadState=not-found\nActiveState=active\n',
                       'LoadState=not-found\n', '', PermissionError(), subprocess.TimeoutExpired('systemctl', 2)):
            with self.subTest(status=status):
                self.probe.subprocess.check_output.side_effect = [status]
                self.assertEqual(self.report()['stage'], 'lxqt-unavailable')
        self.probe.subprocess.check_output.side_effect = AssertionError('runtime could not be checked')
        (self.root / 'run/user/1000').rmdir()
        (self.root / 'run/user').rmdir()
        self.assertEqual(self.report()['stage'], 'lxqt-unavailable')

    def test_existing_wayvnc_session_keeps_its_stage_without_new_queries(self):
        (self.root / 'usr/bin').mkdir(parents=True)
        (self.root / 'usr/bin/wayvnc').touch()
        for kind, stage in (('greeter', 'lxqt-greeter'), ('user', 'lxqt-desktop')):
            with self.subTest(kind=kind):
                self.probe.lxqt_seat.return_value = (1000, None, kind, 'demo', None)
                self.assertEqual(self.report()['stage'], stage)
        self.probe.subprocess.check_output.assert_not_called()

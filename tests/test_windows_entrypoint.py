"""Offline Windows administration never imports the COM/HTTP host."""
import builtins
from contextlib import redirect_stderr, redirect_stdout
import io
import json
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

from decklab_core import admin


ROOT = Path(__file__).resolve().parents[1]


class WindowsEntrypointTests(unittest.TestCase):
    @unittest.skipUnless(shutil.which('powershell.exe') or shutil.which('pwsh'), 'requires PowerShell')
    def test_installer_rejects_other_edition_even_when_old_channel_file_is_lost(self):
        probe = ROOT / 'packaging/windows-install-edition.ps1'
        shell = shutil.which('powershell.exe') or shutil.which('pwsh')
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            resources = root / '_internal'
            resources.mkdir()
            for old in ('community', 'internal'):
                files = {'decklab.exe': {}}
                if old == 'internal':
                    files['_internal/update-channel.json'] = {}
                (root / 'bundle-manifest.json').write_text(json.dumps({
                    'schema': 1, 'scope': 'complete-distribution-files', 'files': files}))
                for packaged in (False, True):
                    marker = resources / 'release-edition.txt'
                    if packaged:
                        marker.write_text(old)
                    else:
                        marker.unlink(missing_ok=True)
                    for new in ('community', 'internal'):
                        result = subprocess.run([shell, '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass',
                                                 '-File', str(probe), '-InstallDir', tmp, '-Edition', new],
                                                capture_output=True, timeout=20)
                        with self.subTest(old=old, new=new, marker=packaged):
                            self.assertEqual(result.returncode == 0, old == new, result.stderr)

    @unittest.skipUnless(sys.platform == 'win32', 'requires Windows PowerShell')
    def test_upgrade_fences_running_host_in_another_windows_session(self):
        command = """
function Get-CimInstance {
    [pscustomobject]@{
        ExecutablePath = Join-Path $env:FIXTURE_RUNNING_DIR 'seriald.exe'
        SessionId = (Get-Process -Id $PID).SessionId + 1
    }
}
& $env:FIXTURE_PROBE -InstallDir $env:FIXTURE_UPGRADE_DIR
exit $LASTEXITCODE
"""
        with tempfile.TemporaryDirectory() as directory:
            for running_dir, code in ((directory, 4), (directory + '-different', 0)):
                with self.subTest(running_dir=running_dir):
                    result = subprocess.run(
                        ['powershell.exe', '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass',
                         '-Command', command],
                        env=dict(os.environ, FIXTURE_RUNNING_DIR=running_dir, FIXTURE_UPGRADE_DIR=directory,
                                 FIXTURE_PROBE=str(ROOT / 'packaging/windows-upgrade-mode.ps1')),
                        capture_output=True, timeout=20)
                    self.assertEqual(result.returncode, code, result.stderr)

    @unittest.skipUnless(sys.platform == 'win32', 'requires Windows PowerShell')
    def test_protected_lan_launcher_reports_actual_child_exit(self):
        with tempfile.TemporaryDirectory(prefix='launcher test ') as directory:
            launcher = shutil.copy(ROOT / 'tools/windows-launchers/Start-decklab-LAN.ps1', directory)
            compile_child = """Add-Type -OutputAssembly ./decklab.exe -OutputType ConsoleApplication -TypeDefinition '
public class Fixture {
    public static int Main(string[] args) {
        if (string.Join(" ", args) != "--bind 0.0.0.0 --port 19543") return 99;
        return int.Parse(System.Environment.GetEnvironmentVariable("FIXTURE_HOST_EXIT"));
    }
}'"""
            powershell = ['powershell.exe', '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass']
            subprocess.run([*powershell, '-Command', compile_child], cwd=directory,
                           check=True, capture_output=True, timeout=30)
            for code in (0, 37):
                # Isolate credential persistence from process supervision. Windows SSH
                # build accounts may have no DPAPI user profile.
                token_file = Path(directory, 'data', 'lan-token.dpapi')
                token_file.unlink(missing_ok=True)
                command = ("function ConvertTo-SecureString { param($String, [switch]$AsPlainText, [switch]$Force) 'secure' }; "
                           "function ConvertFrom-SecureString { process { 'fixture' } }; & $env:FIXTURE_LAUNCHER -Port 19543")
                result = subprocess.run([*powershell, '-Command', command],
                                        cwd=directory, env=dict(os.environ, FIXTURE_LAUNCHER=launcher,
                                                                FIXTURE_HOST_EXIT=str(code)),
                                        capture_output=True, timeout=30)
                if code:
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn(b'decklab exited with code 37', result.stderr)
                else:
                    self.assertEqual(result.returncode, 0, result.stderr)

    def run_admin(self, arguments):
        return self.run_dispatch('admin', arguments)

    def run_dispatch(self, command, arguments):
        original_import = builtins.__import__

        def without_host(name, *args, **kwargs):
            if name in ('decklab_core.windows_manager', 'decklab_core.httpd',
                        'decklab_core.control_server') or name == 'serial':
                raise AssertionError('offline administration imported host: ' + name)
            return original_import(name, *args, **kwargs)

        with tempfile.TemporaryDirectory() as directory:
            unused = Path(directory) / 'unused'
            with mock.patch.object(sys, 'platform', 'win32'), \
                    mock.patch.object(sys, 'argv', ['decklab.exe', command] + arguments), \
                    mock.patch.dict(os.environ, {'DECKLAB_BASE': str(unused)}), \
                    mock.patch('builtins.__import__', side_effect=without_host), \
                    self.assertRaises(SystemExit) as stopped:
                runpy.run_path(str(ROOT / 'decklab_windows.py'), run_name='__main__')
            self.assertFalse(unused.exists(), 'help/dispatch must not create runtime storage')
            return stopped.exception.code

    def test_admin_dispatch_preserves_arguments_and_returns_without_starting_host(self):
        arguments = ['--base', 'verified-data', 'resolve-conflict', '--serial', 'SN001',
                     '--reason', 'verified board', '--apply']
        received = []
        with mock.patch.object(admin, 'main', side_effect=lambda: received.extend(sys.argv[1:])):
            self.assertIsNone(self.run_admin(arguments))
        self.assertEqual(received, arguments)

    def test_admin_help_does_not_start_host_or_create_storage(self):
        output = io.StringIO()
        with redirect_stdout(output):
            self.assertEqual(self.run_admin(['--help']), 0)
        self.assertIn('correct-serial', output.getvalue())

    def test_invalid_admin_arguments_keep_failure_exit_status(self):
        with redirect_stderr(io.StringIO()):
            self.assertEqual(self.run_admin(['not-an-admin-command']), 2)

    def test_desktop_worker_starts_without_loading_com_host(self):
        with mock.patch('decklab_core.desktop_providers.worker_main', return_value=0) as worker:
            self.assertEqual(self.run_dispatch('desktop-worker', []), 0)
        worker.assert_called_once_with()

    def test_desktop_worker_reports_missing_optional_component(self):
        with tempfile.TemporaryDirectory() as directory, \
                mock.patch.object(sys, 'frozen', True, create=True), \
                mock.patch.object(sys, 'executable', str(Path(directory) / 'decklab.exe')):
            message = self.run_dispatch('desktop-worker', [])
        self.assertIn('desktop component is missing', message)


class WindowsSplitRoleTests(unittest.TestCase):
    def test_web_and_backend_dispatch_preserve_role_arguments_without_starting_com_host(self):
        from decklab_core import control_server, backend_server
        original_import = builtins.__import__
        def without_com(name, *args, **kwargs):
            if name == 'decklab_core.windows_manager' or name == 'serial':
                raise AssertionError('role dispatcher loaded the COM host')
            return original_import(name, *args, **kwargs)
        for role, module in [('web', control_server), ('backend', backend_server)]:
            arguments = ['--bind', '127.0.0.1', '--port', '18899']
            received = []
            with tempfile.TemporaryDirectory() as directory, \
                    mock.patch.object(sys, 'platform', 'win32'), \
                    mock.patch.object(sys, 'argv', ['decklab.exe', role] + arguments), \
                    mock.patch.dict(os.environ, {'DECKLAB_BASE': directory + '/unused', 'DECKLAB_BACKEND_URL': 'https://backend.test:8899'}), \
                    mock.patch('builtins.__import__', side_effect=without_com), \
                    mock.patch.object(module, 'main', side_effect=lambda: received.extend(sys.argv[1:])), \
                    self.assertRaises(SystemExit):
                runpy.run_path(str(ROOT / 'decklab_windows.py'), run_name='__main__')
            self.assertEqual(received, arguments)

    def test_network_backend_selects_the_existing_windows_manager(self):
        from decklab_core import backend_server
        from types import SimpleNamespace
        manager = object()
        with mock.patch.dict(sys.modules, {'decklab_core.windows_manager': SimpleNamespace(WindowsManager=manager)}), \
                mock.patch.object(backend_server.os, 'name', 'nt'):
            self.assertIs(backend_server.manager_type(), manager)

    def test_frozen_restart_preserves_web_or_backend_role(self):
        from decklab_core.settings_restart import reexecute
        for role in ('web', 'backend'):
            with self.subTest(role=role), mock.patch.object(sys, 'frozen', True, create=True), \
                    mock.patch.object(sys, 'argv', ['decklab.exe', '--port', '8899']), \
                    mock.patch('os.execve') as execute:
                reexecute({'fixture': 'environment'}, role=role)
            self.assertEqual(execute.call_args.args[1], [sys.executable, role, '--port', '8899'])


if __name__ == '__main__':
    unittest.main()

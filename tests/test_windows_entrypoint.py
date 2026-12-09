"""Offline Windows administration never imports the COM/HTTP host."""
import builtins
from contextlib import redirect_stderr, redirect_stdout
import io
import json
import os
from pathlib import Path
import runpy
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
from unittest import mock
from urllib.parse import urlencode
from urllib.error import HTTPError
from urllib.request import Request, urlopen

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
    def test_upgrade_probe_preserves_local_port_and_no_browser(self):
        command = """
function Get-CimInstance {
    $exe = Join-Path $env:FIXTURE_UPGRADE_DIR 'decklab.exe'
    [pscustomobject]@{
        ExecutablePath = $exe
        CommandLine = '"' + $exe + '" ' + $env:FIXTURE_ARGS
        SessionId = (Get-Process -Id $PID).SessionId
    }
}
& $env:FIXTURE_PROBE -InstallDir $env:FIXTURE_UPGRADE_DIR
exit $LASTEXITCODE
"""
        cases = (
            ('--bind 127.0.0.1 --port 18898', 65536 + 18898),
            ('--bind 127.0.0.1 --port 8898 --no-browser', 4 * 65536 + 8898),
            ('station --no-browser --bind 127.0.0.1 --port 18898', 4 * 65536 + 18898),
            ('--bind 127.0.0.1 --no-browser', 4 * 65536 + 8898),
            ('--bind 127.0.0.1 --port 8898 --no-browser --unexpected', 0),
        )
        with tempfile.TemporaryDirectory(prefix='launcher fixtures ') as directory:
            for args, code in cases:
                with self.subTest(args=args):
                    result = subprocess.run(
                        ['powershell.exe', '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass',
                         '-Command', command],
                        env=dict(os.environ, FIXTURE_ARGS=args, FIXTURE_UPGRADE_DIR=directory,
                                 FIXTURE_PROBE=str(ROOT / 'packaging/windows-upgrade-mode.ps1')),
                        capture_output=True, timeout=20)
                    self.assertEqual(result.returncode, code, result.stderr)

    @unittest.skipUnless(sys.platform == 'win32', 'requires Windows PowerShell')
    def test_upgrade_probe_reads_own_process_when_wmi_is_denied(self):
        command = """
$ErrorActionPreference = 'Stop'
Import-Module CimCmdlets
function Get-CimInstance { throw [Microsoft.Management.Infrastructure.CimException]::new() }
Add-Type -OutputAssembly ./decklab.exe -OutputType ConsoleApplication -TypeDefinition '
public class Fixture {
    public static int Main(string[] args) { System.Threading.Thread.Sleep(15000); return 0; }
}'
foreach ($case in @(
    @{args='station --bind 127.0.0.1 --port 19243 --no-browser'; result=(4 * 65536 + 19243)},
    @{args='--bind 127.0.0.1 --port 9298'; result=(65536 + 9298)},
    @{args='--bind 0.0.0.0 --port 9298'; result=0}
)) {
    $process = Start-Process -FilePath (Join-Path $PWD 'decklab.exe') -ArgumentList $case.args -PassThru
    try {
        & $env:FIXTURE_PROBE -InstallDir $PWD.Path
        if ($LASTEXITCODE -ne $case.result) { throw "Expected $($case.result), got $LASTEXITCODE" }
    } finally {
        if (!$process.HasExited) { $process.Kill(); $process.WaitForExit() }
        $process.Dispose()
    }
}
"""
        with tempfile.TemporaryDirectory(prefix='launcher fallback ') as directory:
            result = subprocess.run(
                ['powershell.exe', '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-Command', command],
                cwd=directory, env=dict(os.environ, FIXTURE_PROBE=str(ROOT / 'packaging/windows-upgrade-mode.ps1')),
                capture_output=True, timeout=45)
            self.assertEqual(result.returncode, 0, result.stderr)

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
                command = '& $env:FIXTURE_LAUNCHER -Port 19543'
                result = subprocess.run([*powershell, '-Command', command],
                                        cwd=directory, env=dict(os.environ, FIXTURE_LAUNCHER=launcher,
                                                                FIXTURE_HOST_EXIT=str(code)),
                                        capture_output=True, timeout=30)
                if code:
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn(b'decklab exited with code 37', result.stderr)
                else:
                    self.assertEqual(result.returncode, 0, result.stderr)
                self.assertFalse(Path(directory, 'data', 'lan-token.dpapi').exists())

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

    def test_explicit_https_addresses_use_the_effective_http_binding_at_startup(self):
        from decklab_core import config, control_server, httpd
        from decklab_core.web_settings import SettingsError, WebSettings

        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / 'web-settings.json'
            for split in (False, True):
                for saved_bind in ('', '127.0.0.1'):
                    with self.subTest(split=split, saved_bind=saved_bind):
                        saved = {'HTTPS_LISTEN_ADDRESSES': '127.0.0.1,192.0.2.10'}
                        if saved_bind:
                            saved['BIND'] = saved_bind
                        path.write_text(json.dumps({'version': 1, 'environment': saved, 'documents': {}}))
                        settings = WebSettings(path, {'DECKLAB_BASE': folder})
                        socket_boundary = mock.Mock(side_effect=InterruptedError)
                        with mock.patch.object(sys, 'platform', 'win32'), \
                                mock.patch.object(sys, 'argv', ['decklab.exe', '--bind', '0.0.0.0', '--port', '18899']), \
                                mock.patch.dict(sys.modules, {'decklab_core.windows_manager': SimpleNamespace(WindowsManager=mock.Mock())}), \
                                mock.patch.object(config, 'SETTINGS', settings), \
                                mock.patch.object(control_server, 'SETTINGS', settings), \
                                mock.patch.object(httpd, 'WebTCPServer', socket_boundary), \
                                mock.patch.object(control_server, 'WebTCPServer', socket_boundary), \
                                mock.patch.object(control_server, 'AgentGrantStore'):
                            with self.assertRaises(SettingsError if saved_bind else InterruptedError):
                                if split:
                                    control_server.main()
                                else:
                                    runpy.run_path(str(ROOT / 'decklab_windows.py'), run_name='__main__')
                        if saved_bind:
                            socket_boundary.assert_not_called()
                        else:
                            self.assertEqual(socket_boundary.call_args.args[0], ('0.0.0.0', 18899))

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
    def station_command(self):
        return [sys.executable, '-m', 'decklab_core.windows_station']

    def station_arguments(self, base):
        return ['station', '--demo', str(base), '--port', '0', '--no-browser']

    def test_windows_installer_holds_collector_lease_until_its_connection_closes(self):
        from ssl import DER_cert_to_PEM_cert
        from decklab_core.backend_link import BackendLink, server_context
        from decklab_core.backend_server import BackendServer
        from decklab_core.web_settings import SettingsError
        from decklab_core.web_tls import local_certificate
        from decklab_core.windows_station import _update_lease

        with tempfile.TemporaryDirectory() as directory:
            identity = Path(directory)
            cert, der = local_certificate(identity, {'127.0.0.1'})
            ca = identity / 'ca.pem'
            ca.write_text(DER_cert_to_PEM_cert(der), encoding='ascii')
            token = 'station-loopback-fixture-secret' * 2
            with BackendServer(('127.0.0.1', 0), server_context(cert, cert), token) as server:
                tasks = SimpleNamespace(_lock=threading.RLock(), _active={}, _closing=False)
                server.manager = SimpleNamespace(tasks=tasks, all_devices=lambda: [], stopping=threading.Event())
                server.configuration_gate = threading.RLock()
                server.configuration_posts = 0
                server.windows_station_local = True
                daemon = threading.Thread(target=server.serve_forever, daemon=True)
                daemon.start()
                link = BackendLink('https://127.0.0.1:%s' % server.server_address[1], token, str(ca))
                try:
                    with _update_lease(link):
                        self.assertTrue(tasks._closing)
                        self.assertTrue(server.update_installing)
                        with self.assertRaises(SettingsError) as rejected, _update_lease(link):
                            self.fail('second installer received the same collector lease')
                        self.assertEqual(rejected.exception.status, 423)
                    deadline = time.monotonic() + 3
                    while tasks._closing and time.monotonic() < deadline:
                        time.sleep(.01)
                    self.assertFalse(tasks._closing)
                    self.assertFalse(server.update_installing)
                finally:
                    server.shutdown()
                    daemon.join(timeout=4)

    def test_station_package_keeps_existing_installations_on_their_selected_process_model(self):
        from decklab_core import windows_station

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            base = root / 'data'
            base.mkdir()
            manifest = root / 'installation.json'

            def profile(**extra):
                manifest.write_text(json.dumps(dict({'profile': 'station', 'process_model': 'split'}, **extra)))

            profile()
            self.assertTrue(windows_station.default_start(root, base))
            (base / 'registry.sqlite3').touch()
            self.assertFalse(windows_station.default_start(root, base))
            (base / windows_station.RECEIPT).touch()
            self.assertTrue(windows_station.default_start(root, base))
            profile(titanx_worker=True)
            self.assertFalse(windows_station.default_start(root, base))
            profile()
            windows_station.select_legacy(base)
            self.assertFalse(windows_station.default_start(root, base))

    def test_complete_install_adopts_split_after_upgrade_unless_explicitly_disabled(self):
        from decklab_core import windows_station

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            base = root / 'data'
            base.mkdir()
            manifest = root / 'installation.json'
            manifest.write_text(json.dumps({'profile': 'complete', 'titanx_worker': True}))
            self.assertFalse(windows_station.default_start(root, base))

            manifest.write_text(json.dumps({'profile': 'complete', 'process_model': 'split', 'titanx_worker': True}))
            self.assertTrue(windows_station.default_start(root, base))
            (base / 'registry.sqlite3').touch()
            self.assertTrue(windows_station.default_start(root, base))

            receipt = base / windows_station.RECEIPT
            receipt.write_text(json.dumps({'state': 'starting'}))
            self.assertTrue(windows_station.default_start(root, base))
            manifest.write_text(json.dumps({'profile': 'complete', 'titanx_worker': True}))
            self.assertFalse(windows_station.default_start(root, base))
            receipt.write_text(json.dumps({'state': 'stopped', 'preferred_launch': 'split'}))
            self.assertTrue(windows_station.default_start(root, base))
            manifest.write_text(json.dumps({'profile': 'complete', 'process_model': 'split', 'titanx_worker': True}))
            windows_station.select_legacy(base)
            self.assertFalse(windows_station.default_start(root, base))

    def test_station_dispatch_does_not_construct_the_com_host(self):
        from decklab_core import windows_station

        for role, method in [('station', 'main'), ('station-child', 'child_main'),
                             ('station-reload-web', 'reload_main')]:
            with self.subTest(role=role), tempfile.TemporaryDirectory() as directory, \
                    mock.patch.object(sys, 'platform', 'win32'), \
                    mock.patch.object(sys, 'argv', ['decklab.exe', role, 'fixture']), \
                    mock.patch.dict(os.environ, {'DECKLAB_STATIC': directory, 'DECKLAB_BASE': directory}), \
                    mock.patch.object(windows_station, method, return_value=0) as called, \
                    self.assertRaises(SystemExit) as finished:
                runpy.run_path(str(ROOT / 'decklab_windows.py'), run_name='__main__')
            self.assertEqual(finished.exception.code, 0)
            called.assert_called_once_with(['fixture'])

    def test_staged_web_process_keeps_collector_connection_and_terminal_bytes(self):
        from decklab_core.windows_station import RECEIPT

        with tempfile.TemporaryDirectory(prefix='decklab-windows-station-test-') as directory:
            base = Path(directory) / 'station'
            original = Path(directory) / 'original'
            staged = Path(directory) / 'staged'
            base.mkdir()
            for assets in (original, staged):
                (assets / 'static').mkdir(parents=True)
                (assets / 'index.html').write_text(assets.name, encoding='utf-8')
                (assets / 'static' / 'app.js').write_text('// Station Web test fixture\n', encoding='utf-8')
            (base / 'web-settings.json').write_text(json.dumps({
                'version': 1, 'environment': {'STATIC': str(original), 'HTTPS_LISTEN_ADDRESSES': '127.0.0.1'},
                'documents': {}}), encoding='utf-8')
            env = {key: value for key, value in os.environ.items() if not key.startswith('DECKLAB_')}
            env.update(DECKLAB_BASE=str(base), DECKLAB_STATIC=str(ROOT), DECKLAB_AUTH_TOKEN='station-test-owner')
            command = self.station_command()
            creationflags = subprocess.CREATE_NEW_PROCESS_GROUP if os.name == 'nt' else 0
            logfile = Path(directory) / 'station.log'

            def receipt():
                for attempt in range(5):
                    try:
                        return json.loads((base / RECEIPT).read_text(encoding='utf-8'))
                    except PermissionError:
                        if os.name != 'nt' or attempt == 4:
                            raise
                        # Windows may briefly deny reads during the supervisor's atomic replacement.
                        time.sleep(.05)

            with logfile.open('wb') as output, subprocess.Popen(
                    [*command, *self.station_arguments(base)], cwd=ROOT, env=env,
                    stdout=output, stderr=output, creationflags=creationflags) as process:
                try:
                    deadline = time.monotonic() + 28
                    while process.poll() is None and time.monotonic() < deadline:
                        try:
                            before = receipt()
                        except FileNotFoundError:
                            pass
                        else:
                            if before['state'] == 'running':
                                break
                        time.sleep(.1)
                    else:
                        self.fail(logfile.read_text(encoding='utf-8', errors='replace'))
                    origin = 'http://127.0.0.1:%s' % before['web_port']

                    def request(path, payload=None):
                        req = Request(origin + path, data=json.dumps(payload).encode() if payload is not None else None,
                                      headers={'Authorization': 'Bearer station-test-owner',
                                               'Content-Type': 'application/json'})
                        with urlopen(req, timeout=5) as response:
                            raw = response.read()
                            return json.loads(raw) if response.headers.get_content_type() == 'application/json' else raw

                    self.assertEqual(request('/index.html'), b'original')
                    self.assertEqual(request('/healthz')['backend_transport'], 'https')
                    self.assertIn('needed', request('/api/components/desktop?status=1'))
                    with self.assertRaises(HTTPError) as rejected:
                        request('/api/local-update-lease')
                    self.assertEqual(rejected.exception.code, 404)
                    rejected.exception.close()
                    board = next(row for row in request('/api/devices')['devices'] if row['serial'] == 'DEMO-001')
                    scope = {field: board[field] for field in ('key', 'serial', 'connection_id')}
                    task = request('/api/task-start', dict(scope, kind='identify'))['task']
                    request('/api/session-send', dict(scope, sid='serial', data='echo station-before'))

                    reload = subprocess.run([*command, 'station-reload-web', str(staged)], cwd=ROOT, env=env,
                                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=52, check=False)
                    self.assertEqual(reload.returncode, 0, reload.stdout.decode(errors='replace'))
                    after = receipt()
                    self.assertEqual(after['reload_result'], 'applied')
                    self.assertEqual(after['backend_pid'], before['backend_pid'])
                    self.assertNotEqual(after['web_pid'], before['web_pid'])
                    self.assertEqual(request('/index.html'), b'staged')
                    current = next(row for row in request('/api/devices')['devices'] if row['serial'] == board['serial'])
                    self.assertEqual(current['connection_id'], board['connection_id'])
                    archived = request('/api/task?' + urlencode({'id': task['id'], 'key': board['key']}))['task']
                    self.assertEqual(archived['id'], task['id'])
                    self.assertEqual(archived['targets'], task['targets'])
                    request('/api/session-send', dict(scope, sid='serial', data='-after\r'))
                    terminal = request('/api/session?' + urlencode({'key': board['key'], 'sid': 'serial', 'off': 0}))
                    self.assertIn('\r\nstation-before-after\r\n', terminal['data'])
                finally:
                    if process.poll() is None:
                        try:
                            process.send_signal(signal.CTRL_BREAK_EVENT if os.name == 'nt' else signal.SIGINT)
                            process.wait(timeout=25)
                        except (OSError, subprocess.TimeoutExpired):
                            if os.name == 'nt':
                                subprocess.run(['taskkill.exe', '/t', '/f', '/pid', str(process.pid)],
                                               capture_output=True, timeout=10, check=False)
                            else:
                                process.kill()
                            process.wait(timeout=10)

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

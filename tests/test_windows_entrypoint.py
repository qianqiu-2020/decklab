"""Check Windows installation, launch and upgrade probes with synthetic hosts."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]


def fixture_env(**values):
    return {**{key: value for key, value in os.environ.items()
               if not key.upper().startswith(('DECKLAB_', 'SERIALD_'))}, **values}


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
                        env=fixture_env(FIXTURE_RUNNING_DIR=running_dir, FIXTURE_UPGRADE_DIR=directory,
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
        Name = 'decklab.exe'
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
            ('station --tray --bind 127.0.0.1 --port 18898', 9 * 65536 + 18898),
            ('station --tray --bind 0.0.0.0 --port 21900', 10 * 65536 + 21900),
            ('station --tray --bind 0.0.0.0 --port 21901 --no-browser', 11 * 65536 + 21901),
            ('station --tray --bind 127.0.0.1 --port 8898 --no-browser', 12 * 65536 + 8898),
            ('--tray --bind 127.0.0.1 --port 8898', 0),
            ('station --tray --bind 127.0.0.1', 0),
            ('station --tray --bind 0.0.0.0 --port 65536', 0),
            ('station --tray --no-browser --bind 127.0.0.1 --port 8898', 0),
            ('station --tray --bind 0.0.0.0 --port 21900 --unexpected', 0),
            ('station-child web', 0),
            ('station-child backend', 0),
        )
        with tempfile.TemporaryDirectory(prefix='launcher fixtures ') as directory:
            for args, code in cases:
                with self.subTest(args=args):
                    result = subprocess.run(
                        ['powershell.exe', '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass',
                         '-Command', command],
                        env=fixture_env(FIXTURE_ARGS=args, FIXTURE_UPGRADE_DIR=directory,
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
    @{args='station --tray --bind 0.0.0.0 --port 19244 --no-browser'; result=(11 * 65536 + 19244)},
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
                cwd=directory, env=fixture_env(FIXTURE_PROBE=str(ROOT / 'packaging/windows-upgrade-mode.ps1')),
                capture_output=True, timeout=45)
            self.assertEqual(result.returncode, 0, result.stderr)

    @unittest.skipUnless(sys.platform == 'win32', 'requires Windows PowerShell')
    def test_protected_lan_launcher_reports_actual_child_exit(self):
        with tempfile.TemporaryDirectory(prefix='launcher test ') as directory:
            launcher = shutil.copy(ROOT / 'tools/windows-launchers/Start-decklab-LAN.ps1', directory)
            shortcut = shutil.copy(ROOT / 'tools/windows-launchers/Start-decklab-LAN.cmd', directory)
            compile_child = """Add-Type -OutputAssembly ./decklab.exe -OutputType ConsoleApplication -TypeDefinition '
public class Fixture {
    public static int Main(string[] args) {
        if (string.Join(" ", args) != "--bind 0.0.0.0 --port 19543") return 99;
        int code = int.Parse(System.Environment.GetEnvironmentVariable("FIXTURE_HOST_EXIT"));
        if (code != 0) System.Console.Error.WriteLine("fixture startup error");
        return code;
    }
}'"""
            powershell = ['powershell.exe', '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass']
            subprocess.run([*powershell, '-Command', compile_child], cwd=directory,
                           check=True, capture_output=True, timeout=30)
            # A watcher receives an existing native supervisor, never an
            # arbitrary process or a request to launch a replacement host.
            bad_watcher = subprocess.run(
                [*powershell, '-File', launcher, '-Port', '19543', '-WatchTrayPID', str(os.getpid())],
                cwd=directory, env=fixture_env(FIXTURE_HOST_EXIT='0'), capture_output=True, timeout=30)
            self.assertNotEqual(bad_watcher.returncode, 0)
            self.assertIn(b'Unexpected DeckLab tray supervisor', bad_watcher.stderr)
            for entry in ([*powershell, '-File', launcher, '-Port', '19543', '-WaitOnError'],
                          ['cmd.exe', '/d', '/c', Path(shortcut).name, '-Port', '19543']):
                for code in (0, 37):
                    with self.subTest(launcher=entry[0], code=code):
                        result = subprocess.run(entry, cwd=directory, env=fixture_env(FIXTURE_HOST_EXIT=str(code)),
                                                stdin=subprocess.DEVNULL, capture_output=True, timeout=30)
                        self.assertEqual(result.returncode, code, result.stderr)
                        self.assertNotIn(b'listener is not ready', result.stdout + result.stderr)
                        if code:
                            self.assertIn(b'fixture startup error', result.stderr)
                            self.assertIn(b'decklab exited with code 37', result.stderr)
                self.assertFalse(Path(directory, 'data', 'lan-token.dpapi').exists())

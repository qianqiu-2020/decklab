"""Check Windows build prerequisites and installer gates without building."""
import base64
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


SHELL = shutil.which('powershell') or shutil.which('pwsh')


@unittest.skipUnless(SHELL, 'requires PowerShell')
class BuildEnvironmentTests(unittest.TestCase):
    def test_community_build_rejects_visual_inputs_before_loading_them(self):
        script = Path(__file__).resolve().parents[1] / 'tools/build_windows.ps1'
        for argument in ('-VisualCases', '-VisualFixtures'):
            with self.subTest(argument=argument):
                command = ('try { & $env:FIXTURE_BUILD ' + argument + ' unread-fixture } '
                           'catch { [Console]::Error.WriteLine($_.Exception.Message); exit 1 }')
                result = subprocess.run(
                    [SHELL, '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-Command', command],
                    env=dict(os.environ, OS='fixture', FIXTURE_BUILD=str(script)), capture_output=True, timeout=30)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(b'internal release channel', result.stdout + result.stderr)

    def test_native_stage_and_manifest_verification_precede_setup_compilation(self):
        tools = Path(__file__).resolve().parents[1] / 'tools'
        script = r'''
$ErrorActionPreference='Stop'
foreach ($name in @('build_windows.ps1','build_windows_installer.ps1','test_windows_installer.ps1')) {
    $tokens=$null
    $errors=$null
    $ast=[Management.Automation.Language.Parser]::ParseFile((Join-Path '__TOOLS__' $name),[ref]$tokens,[ref]$errors)
    if ($errors.Count -ne 0) { throw ('Invalid syntax: ' + $name) }
    if ($ast.Extent.Text -match 'pyinstaller|windows-venv') { throw 'Legacy build entry point' }
}
'''.replace('__TOOLS__', str(tools).replace("'", "''"))
        encoded = base64.b64encode(script.encode('utf-16-le')).decode('ascii')
        subprocess.run([SHELL, '-NoProfile', '-NonInteractive', '-EncodedCommand', encoded], check=True, timeout=30)
        builder = (tools / 'build_windows_installer.ps1').read_text(encoding='utf-8')
        self.assertLess(builder.index('bundle_manifest.py'), builder.index('stage_windows_native.py'))
        self.assertLess(builder.index('stage_windows_native.py'), builder.index('& $Compiler /Q'))

    def test_missing_desktop_sdk_does_not_touch_existing_staging(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            tools = root / 'tools'
            tools.mkdir()
            script = tools / 'build_windows.ps1'
            source = Path(__file__).resolve().parents[1] / 'tools'
            shutil.copyfile(source / script.name, script)
            compiler_helper = 'windows_installer_compiler.ps1'
            shutil.copyfile(source / compiler_helper, tools / compiler_helper)
            compiler = root / 'ISCC.exe'
            compiler.touch()
            (root / 'native/mcp-gateway').mkdir(parents=True)
            staging = root / 'dist/decklab'
            (root / 'build/terminal-worker/windows-amd64').mkdir(parents=True)
            staging.mkdir(parents=True)
            marker = staging / 'keep.txt'
            marker.write_bytes(b'previous staging')
            runner = r'''
param($Builder,$Compiler,$MissingSdk)
function Get-Command {
    param($Name,$CommandType,$ErrorAction)
    if ($Name -in @('py.exe','node.exe','npm.cmd','go.exe')) { return $Name }
    Microsoft.PowerShell.Core\Get-Command @PSBoundParameters
}
function cmd.exe {
    if ($args.Count -ne 3 -or $args[0] -ne '/d' -or $args[1] -ne '/c' -or
        $args[2] -ne 'go env GOVERSION 2>&1') { throw 'Unexpected Go version invocation' }
    $global:LASTEXITCODE = 0
    'go fixture'
}
try { & $Builder -Compiler $Compiler -DesktopRuntime $MissingSdk }
catch { [Console]::Error.WriteLine($_.Exception.Message); exit 1 }
'''
            wrapper = tools / 'build-fixture.ps1'
            wrapper.write_text(runner, encoding='ascii')
            result = subprocess.run(
                [SHELL, '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass',
                 '-File', str(wrapper), str(script), str(compiler), str(root / 'missing')],
                env=dict(os.environ, OS='Windows_NT'), capture_output=True, timeout=30)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn(b'prepared desktop SDK runtime-manifest.json is required', result.stdout + result.stderr)
            self.assertEqual(marker.read_bytes(), b'previous staging')

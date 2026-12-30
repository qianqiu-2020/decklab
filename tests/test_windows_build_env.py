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
    def test_round_trip_requires_two_distinct_earlier_installers_when_checking_editions(self):
        # Preflight only. Keep this independent of the account, Go and OpenSSL.
        source = Path(__file__).resolve().parents[1] / 'tools'
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / 'tools/release_inputs').mkdir(parents=True)
            shutil.copyfile(source / 'test_windows_installer.ps1', root / 'tools/test_windows_installer.ps1')
            (root / 'tools/release_inputs/version.py').write_text("__version__ = '1.2.3'\n")
            wrapper = root / 'check.ps1'
            wrapper.write_text(r'''
$ErrorActionPreference = 'Stop'
$env:OS = 'Windows_NT'
function Get-Command { return 'dependency' }
# Do not depend on module auto-loading with Test-Path and Get-Command replaced.
# Compare the actual files, including a byte-for-byte copy at another path.
function Get-FileHash([string]$LiteralPath) {
    $sha = [Security.Cryptography.SHA256]::Create()
    try {
        $digest = $sha.ComputeHash([IO.File]::ReadAllBytes($LiteralPath))
        return @{ Hash = [BitConverter]::ToString($digest).Replace('-', '') }
    } finally { $sha.Dispose() }
}
# A headless runner can have no desktop or startup folder.
function Join-Path($Path, $ChildPath) {
    if (!$Path -and $ChildPath -like '*.lnk') { $Path = $PSScriptRoot }
    Microsoft.PowerShell.Management\Join-Path -Path $Path -ChildPath $ChildPath
}
$interpreter = $PSCommandPath
function Test-Path { param($LiteralPath, $PathType) return $LiteralPath -eq $interpreter }
function Start-Process { throw 'Preflight tried to run a program' }
function Check([hashtable]$Options, [string]$Expected) {
    try { & ./tools/test_windows_installer.ps1 -PreflightOnly -BuildPython $PSCommandPath @Options }
    catch {
        if ($Expected -and $_.Exception.Message.Contains($Expected)) { return }
        throw
    }
    if ($Expected) { throw "Missed rejection: $Expected" }
}
$previous = 'decklab-1.2.2-windows-x64-setup.exe'
$other = Join-Path 'other' $previous
New-Item -ItemType Directory 'other' | Out-Null
Set-Content -LiteralPath $previous -Value 'baseline'
Copy-Item -LiteralPath $previous -Destination $other
Check @{CheckRollback=$true} 'need a complete previous installer'
Check @{SkipShortcutFixture=$true} 'need a complete previous installer'
Check @{OppositeSetup=$other} 'need a complete previous installer'
Check @{PreviousSetup=$previous; Station=$true} 'complete Windows installer'
Check @{PreviousSetup=$previous; OppositeSetup=$other} 'opposite edition'
Check @{PreviousSetup=$previous; OppositeSetup=$PSCommandPath} 'opposite edition'
Set-Content -LiteralPath $other -Value 'another edition'
Check @{PreviousSetup=$previous; OppositeSetup=$other; CheckRollback=$true} ''
Check @{PreviousSetup=$previous} ''
''', encoding='ascii')
            result = subprocess.run([SHELL, '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass',
                                     '-File', str(wrapper)], cwd=root, text=True, capture_output=True)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_internal_build_skips_source_suites_but_requires_station_defaults(self):
        # Stop at the defaults writer. No SDK, installer or system changes are needed.
        source = Path(__file__).resolve().parents[1] / 'tools'
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            tools = root / 'tools'
            tools.mkdir()
            for name in ('build_windows.ps1', 'windows_installer_compiler.ps1'):
                shutil.copyfile(source / name, tools / name)
            (root / 'native/mcp-gateway').mkdir(parents=True)
            (root / 'ISCC.exe').touch()
            (root / 'manifest.json').touch()
            for test in ('compiler_discovery', 'regressions'):
                (tools / f'test_windows_{test}.ps1').write_text(
                    f"Add-Content trace.txt '{test}'\n", encoding='ascii')
            wrapper = root / 'test.ps1'
            wrapper.write_text(r'''
param([string]$NexusUpdateBase, [switch]$LocalFast, [switch]$ValidateRuntime)
$ErrorActionPreference = 'Stop'
function Get-Command {
    param($Name, $CommandType, $ErrorAction)
    if ($Name -in @('py.exe','node.exe','npm.cmd','go.exe')) { return $Name }
    Microsoft.PowerShell.Core\Get-Command @PSBoundParameters
}
function cmd.exe { $global:LASTEXITCODE = 0; 'go fixture' }
function py.exe { $global:LASTEXITCODE = 0; 'Fake-Python' }
function Fake-Python {
    $global:LASTEXITCODE = 0
    switch ($args[0]) {
        'tools/check_public_docs.py' { Add-Content trace.txt 'docs' }
        'tools/stage_windows_native.py' { Add-Content trace.txt ('stage ' + $args[6]) }
        '-c' {
            if ($args[1] -match '__version__') { '1.0.0' }
            if ($args[1] -match 'write_packaged_defaults') {
                Add-Content trace.txt ('require ' + $args[2])
                throw 'fixture complete'
            }
        }
        default { throw "Unexpected command $args" }
    }
}
try {
    & .\tools\build_windows.ps1 -Compiler ISCC.exe -DesktopWorker tools -TerminalWorker tools -FlashComponents manifest.json @PSBoundParameters
    throw 'Missed defaults check'
} catch { if ($_.Exception.Message -cne 'fixture complete') { throw } }
''', encoding='ascii')
            channel = ['-NexusUpdateBase', 'https://example.test/downloads']
            for flags, expected in (
                    ([], ['compiler_discovery', 'docs', 'regressions', 'stage community', 'require 0']),
                    (['-LocalFast', '-ValidateRuntime'], ['stage community', 'require 0']),
                    (channel, ['stage internal', 'require 1']),
                    (channel + ['-ValidateRuntime'], ['stage internal', 'require 1']),
                    (channel + ['-LocalFast'], ['stage internal', 'require 0'])):
                with self.subTest(flags=flags):
                    trace = root / 'trace.txt'
                    trace.unlink(missing_ok=True)
                    result = subprocess.run(
                        [SHELL, '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass',
                         '-File', str(wrapper), *flags], cwd=root, env=dict(os.environ, OS='Windows_NT'),
                        capture_output=True, timeout=30)
                    self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                    self.assertEqual(trace.read_text(encoding='ascii').splitlines(), expected)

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
        entry = (tools / 'build_windows.ps1').read_text(encoding='utf-8')
        self.assertNotIn('check_native_install.py', entry)
        self.assertLess(entry.index('tools/bundle_manifest.py'), entry.index('-PublishTo $destination'))
        for command in ('publish $bundle $PublishTo', 'verify $bundle'):
            self.assertLess(builder.index('& $BuildPython $stage ' + command), builder.index('& $Compiler /Q'))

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

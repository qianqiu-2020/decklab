"""Packaging environment isolation, without freezing or accessing hardware."""
import base64
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

from tools.prepare_windows_build import prepare


class BuildEnvironmentTests(unittest.TestCase):
    @unittest.skipUnless(shutil.which('powershell') or shutil.which('pwsh'), 'requires PowerShell')
    def test_community_build_rejects_visual_inputs_before_loading_them(self):
        script = Path(__file__).resolve().parents[1] / 'tools/build_windows.ps1'
        for argument in ('-VisualCases', '-VisualFixtures'):
            with self.subTest(argument=argument):
                result = subprocess.run([shutil.which('powershell') or shutil.which('pwsh'), '-NoProfile',
                    '-NonInteractive', '-File', str(script), argument, 'unread-fixture'], capture_output=True, text=True)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('internal release channel', result.stdout + result.stderr)

    @unittest.skipUnless(shutil.which('powershell') or shutil.which('pwsh'), 'requires PowerShell')
    def test_native_stage_and_manifest_verification_precede_setup_compilation(self):
        tools = Path(__file__).resolve().parents[1] / 'tools'
        script = r'''
$ErrorActionPreference='Stop'
foreach ($name in @('build_windows.ps1','build_windows_installer.ps1','test_windows_installer.ps1')) {
    $tokens=$null
    $errors=$null
    $ast=[Management.Automation.Language.Parser]::ParseFile((Join-Path '__TOOLS__' $name),[ref]$tokens,[ref]$errors)
    if ($errors.Count -ne 0) { throw ('Invalid syntax: ' + $name) }
    if ($ast.Extent.Text -match 'pyinstaller|windows-venv|windows_frozen_inputs') { throw 'Legacy build entry point' }
}
'''.replace('__TOOLS__', str(tools).replace("'", "''"))
        encoded = base64.b64encode(script.encode('utf-16-le')).decode('ascii')
        subprocess.run([shutil.which('powershell') or shutil.which('pwsh'),
                        '-NoProfile', '-NonInteractive', '-EncodedCommand', encoded], check=True)
        builder = (tools / 'build_windows_installer.ps1').read_text()
        self.assertLess(builder.index('bundle_manifest.py'), builder.index('stage_windows_native.py'))
        self.assertLess(builder.index('stage_windows_native.py'), builder.index('& $Compiler /Q'))

    @unittest.skipUnless(shutil.which('powershell') or shutil.which('pwsh'), 'requires PowerShell')
    def test_formal_builder_rejects_missing_desktop_sdk_before_preparing_python(self):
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
            environment = root / 'build/windows-venv'
            (root / 'build/terminal-worker/windows-amd64').mkdir(parents=True)
            environment.mkdir(parents=True)
            marker = environment / 'keep.txt'
            marker.write_text('must not reset an environment for missing SDK input')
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
& $Builder -Compiler $Compiler -DesktopRuntime $MissingSdk
'''
            wrapper = tools / 'build-fixture.ps1'
            wrapper.write_text(runner, encoding='ascii')
            result = subprocess.run([shutil.which('powershell') or shutil.which('pwsh'),
                '-NoProfile', '-NonInteractive', '-File', str(wrapper), str(script), str(compiler), str(root / 'missing')],
                env=dict(os.environ, OS='Windows_NT'), capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('prepared desktop SDK runtime-manifest.json is required', result.stdout + result.stderr)
            self.assertTrue(marker.is_file())

    def test_fast_build_only_reuses_a_complete_matching_dependency_installation(self):
        with tempfile.TemporaryDirectory() as directory, mock.patch('venv.EnvBuilder') as builder:
            root = Path(directory).resolve()
            (root / 'tools').mkdir()
            (root / 'tools/build_windows.ps1').write_text('script')
            requirements = root / 'requirements-windows.txt'
            requirements.write_text('dependency==1')
            environment = root / 'build/windows-venv'
            scripts = environment / 'Scripts'
            scripts.mkdir(parents=True)
            for name in ('python.exe', 'pyinstaller.exe'):
                (scripts / name).touch()
            key = prepare(root, local_fast=True)
            builder.return_value.create.assert_called_once_with(environment)
            stamp = environment / 'decklab-dependencies.sha256'
            stamp.write_text(key)
            self.assertEqual(prepare(root, local_fast=True), 'cached')
            builder.return_value.create.assert_called_once()
            requirements.write_text('dependency==2')
            self.assertNotEqual(prepare(root, local_fast=True), key)
            requirements.write_text('dependency==1')
            (scripts / 'python.exe').unlink()
            self.assertEqual(prepare(root, local_fast=True), key)
            self.assertEqual(builder.return_value.create.call_count, 3)

    def test_rebuild_removes_extra_packages_and_preserves_development(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            development = root / '.venv' / 'keep.txt'
            development.parent.mkdir()
            development.write_text('development environment', encoding='utf-8')
            environment = prepare(root)
            python = environment / ('Scripts/python.exe' if sys.platform == 'win32' else 'bin/python')
            site = Path(subprocess.check_output(
                [str(python), '-I', '-c', 'import sysconfig; print(sysconfig.get_path("purelib"))'],
                text=True).strip())
            unwanted = site / 'decklab_unwanted_build_fixture.py'
            unwanted.write_text('VALUE = 42', encoding='utf-8')
            subprocess.run([str(python), '-I', '-c', 'import decklab_unwanted_build_fixture'], check=True)
            prepare(root)
            result = json.loads(subprocess.check_output([
                str(python), '-I', '-c',
                'import importlib.util,json,sys; print(json.dumps({'
                '"extra": importlib.util.find_spec("decklab_unwanted_build_fixture") is not None,'
                '"isolated": sys.prefix != sys.base_prefix}))'], text=True))
            self.assertEqual(result, {'extra': False, 'isolated': True})
            self.assertIn('include-system-site-packages = false',
                          (environment / 'pyvenv.cfg').read_text())
            self.assertEqual(development.read_text(), 'development environment')

    def test_rejects_redirected_build_directory_before_clearing(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            outside = root / 'other'
            outside.mkdir()
            try:
                (root / 'build').symlink_to(outside, target_is_directory=True)
            except OSError:
                self.skipTest('Creating directory symlinks is unavailable')
            with mock.patch('tools.prepare_windows_build.venv.EnvBuilder') as builder:
                with self.assertRaises(ValueError):
                    prepare(root)
                builder.assert_not_called()

    def test_rejects_redirected_environment_before_clearing(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / 'build').mkdir()
            outside = root / 'other'
            outside.mkdir()
            try:
                (root / 'build' / 'windows-venv').symlink_to(outside, target_is_directory=True)
            except OSError:
                self.skipTest('Creating directory symlinks is unavailable')
            with mock.patch('tools.prepare_windows_build.venv.EnvBuilder') as builder:
                with self.assertRaises(ValueError):
                    prepare(root)
                builder.assert_not_called()


if __name__ == '__main__':
    unittest.main()

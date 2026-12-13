"""Offline checks of the package acceptance driver, never starting Docker."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

from tools import installed_native_check as native, test_deb_container as driver


class DebianContainerTests(unittest.TestCase):
    def test_ubuntu_upgrade_is_disconnected_before_acceptance_and_cleaned_up_on_failure(self):
        with tempfile.TemporaryDirectory() as folder:
            args = ['test_deb_container.py']
            for option in ('package', 'desktop-component', 'upgrade-from'):
                path = Path(folder, option + '.deb')
                path.touch()
                args.extend(['--' + option, str(path)])
            args.extend(['--expect-registry-owner', 'go'])
            commands = []

            def run(argv, **kwargs):
                self.assertTrue(kwargs['check'])
                self.assertEqual(argv[0], 'docker')
                if argv[1] == 'cp':
                    self.assertTrue(Path(argv[2]).is_file())
                commands.append(argv)
                if '/tmp/check.py' in argv:
                    raise subprocess.CalledProcessError(1, argv)

            def read(argv, **kwargs):
                self.assertEqual(argv[0], 'dpkg-deb')
                return {'Package': 'decklab-station', 'Depends': 'libc6 (>= 2.35), sudo',
                        'Recommends': 'adb'}[argv[-1]]

            with (mock.patch.object(sys, 'argv', args),
                  mock.patch.object(driver.subprocess, 'run', side_effect=run),
                  mock.patch.object(driver.subprocess, 'check_output', side_effect=read)):
                with self.assertRaises(subprocess.CalledProcessError):
                    driver.main()
            name = commands[0][3]
            self.assertEqual(commands[0], ['docker', 'create', '--name', name, 'ubuntu:22.04', 'sleep', 'infinity'])
            self.assertEqual(commands[-1], ['docker', 'rm', '-f', name])
            self.assertEqual(commands[-2], ['docker', 'exec', name, 'python3', '/tmp/check.py', 'go'])
            self.assertEqual(commands[-3], ['docker', 'network', 'disconnect', 'bridge', name])
            installed = [cmd for cmd in commands if 'apt-get' in cmd and 'install' in cmd]
            self.assertEqual(installed[0][-1], '/tmp/decklab-previous.deb')
            self.assertEqual(installed[1][-3:], ['libc6', 'sudo', 'adb'])
            self.assertEqual(installed[-1][-2:], ['python3', 'openssl'])
            copied = {cmd[-1].split(':')[-1] for cmd in commands if cmd[1] == 'cp'}
            self.assertTrue({'/tmp/check.py', '/tmp/installed_native_check.py', '/tmp/desktop-component.deb',
                             '/tmp/installed_ssh_credentials_check.py', '/tmp/test_desktop_security.py'} <= copied)

    def test_system_interpreter_is_unavailable_then_restored_even_on_failure(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            for name in ('.dockerenv', 'tmp/decklab.deb', 'tmp/check.py', 'usr/bin/python3.10'):
                path = root / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.touch()
            binary = root / 'usr/bin/python3.10'
            binary.chmod(0o755)
            entry = root / 'usr/bin/python3'
            entry.symlink_to(binary.name)
            # Resolve every simulated absolute path under the test directory.
            with (mock.patch.object(native, 'Path', side_effect=lambda s: root / str(s).lstrip('/')),
                  mock.patch.object(native.os, 'geteuid', return_value=0),
                  mock.patch.object(native.sys, 'executable', '/usr/bin/python3'),
                  mock.patch.dict(os.environ, PATH=str(entry.parent))):
                with self.assertRaisesRegex(RuntimeError, 'simulated failure'):
                    with native.isolated_driver() as host:
                        self.assertFalse(entry.exists())
                        self.assertFalse(binary.exists())
                        self.assertTrue(Path(host).is_file())
                        raise RuntimeError('simulated failure')
                self.assertTrue(entry.is_file() and binary.is_file())
                self.assertFalse(Path(host).exists())

    def test_reject_python_dependencies_and_payloads(self):
        for field in ('Depends', 'Recommends', 'Pre-Depends'):
            for package in ('python3', 'python3-cryptography', 'libpython3.10', 'python3:any'):
                with self.subTest(field=field, package=package):
                    with mock.patch.object(native, 'package_field', side_effect=lambda _, f:
                                           'libc6 | ' + package if f == field else ''):
                        with self.assertRaises(AssertionError):
                            native.assert_dependencies('fixture.deb')
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            (root / 'index.html').touch()
            native.check_payload(root)
            for name in ('decklab.py', 'module.pyc', 'libpython3.10.so', 'wheel.whl', 'mcp-runtime'):
                file = root / name
                file.touch()
                with self.assertRaises(AssertionError):
                    native.check_payload(root)
                file.unlink()

    def test_stale_equal_timestamp_fixture(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            package = root / 'decklab_core'
            package.mkdir()
            (package / '__init__.py').write_text('from .version import __version__\n')
            (package / 'version.py').write_text("__version__ = '1.19.185'\n")
            with (mock.patch.object(native, 'ROOT', root),
                  mock.patch.object(native, 'Path', side_effect=lambda name:
                                   root / 'previous-version.py' if name == '/tmp/previous-version.py' else Path(name))):
                cache = native.stale_cache(legacy=True)
                for source in root.rglob('*.py'):
                    source.unlink()
                for other in root.rglob('*.pyc'):
                    if other != cache:
                        other.unlink()
                with self.assertRaises(AssertionError):
                    native.check_payload(root)
                cache.unlink()
                native.check_payload(root)


if __name__ == '__main__':
    unittest.main()

"""Exercise the macOS launcher contract without accessing a workstation."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

from tools import bundle_manifest, macos_install, package_docs


class MacInstallerTests(unittest.TestCase):
    def test_previews_do_not_select_installation(self):
        self.assertEqual(macos_install.executables({'decklab': {}}), ())
        with self.assertRaisesRegex(ValueError, 'Incomplete macOS installer'):
            macos_install.executables({'Install-DeckLab.command': {}})

    @unittest.skipUnless(os.name == 'posix', 'Requires Unix launcher permissions')
    def test_launchers_work_in_paths_with_spaces_without_forwarding_arguments(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / 'DeckLab Station'
            root.mkdir()
            package_docs.publish(root, 'darwin')
            macos_install.stage(root)
            inventory = bundle_manifest.files(root)
            self.assertEqual(macos_install.executables(inventory), macos_install.LAUNCHERS)
            stub = root / 'decklab'
            stub.write_text('#!/bin/sh\nprintf "%s\\n" "$@"\n')
            stub.chmod(0o755)
            for name, args in (
                ('Install-DeckLab.command', ['install', '--open', '--confirm']),
                ('Stop-DeckLab.command', ['service', 'stop']),
                ('Rollback-DeckLab.command', ['rollback', '--confirm']),
                ('Uninstall-DeckLab.command', ['uninstall', '--confirm']),
            ):
                with self.subTest(name=name):
                    result = subprocess.check_output([root / name, '--yes'], cwd=directory, text=True)
                    self.assertEqual(result.splitlines(), args)

    @unittest.skipUnless(os.name == 'posix', 'Requires Unix launcher permissions')
    def test_start_uses_its_own_folder_even_with_an_older_copy_on_cdpath(self):
        with tempfile.TemporaryDirectory() as directory:
            folder = Path('下载 目录/DeckLab')
            old = Path(directory) / '旧版本'
            for name, root in (('new', Path(directory) / folder), ('old', old / folder)):
                root.mkdir(parents=True)
                stub = root / 'decklab'
                stub.write_text(f'#!/bin/sh\necho {name} "$@"\n')
                stub.chmod(0o755)
            launcher = folder / 'Start-DeckLab.command'
            source = Path(__file__).resolve().parents[1] / 'packaging/macos' / launcher.name
            (Path(directory) / launcher).write_bytes(source.read_bytes())
            result = subprocess.check_output(
                ['/bin/sh', launcher, '--port', '0'], cwd=directory,
                env={**os.environ, 'CDPATH': str(old)}, text=True)
            self.assertEqual(result.strip(), 'new start --open --port 0')

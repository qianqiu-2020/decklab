"""Exercise the macOS launcher contract without accessing a workstation."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

from tools import bundle_manifest, macos_install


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

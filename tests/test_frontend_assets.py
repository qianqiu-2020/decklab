import os
from pathlib import Path
import subprocess
import unittest
from tempfile import TemporaryDirectory
from unittest.mock import patch

from tools import frontend_assets


def checkout(root):
    frontend = root / 'frontend'
    (frontend / 'src').mkdir(parents=True)
    (frontend / 'package.json').write_text('{"name": "fixture"}\n', encoding='utf-8')
    (frontend / 'package-lock.json').write_text('{"lockfileVersion": 3}\n', encoding='utf-8')
    (frontend / 'build.mjs').write_text('', encoding='utf-8')
    (frontend / 'src/main.ts').write_text('export {};\n', encoding='utf-8')
    (root / 'index.html').write_text('<!doctype html>\n', encoding='utf-8')
    return frontend


class PrepareFrontendTests(unittest.TestCase):
    def test_refuses_to_reinstall_through_a_linked_node_modules(self):
        with TemporaryDirectory() as folder:
            root = Path(folder) / 'checkout'
            frontend = checkout(root)
            shared = Path(folder) / 'other-checkout/node_modules'
            (shared / 'typescript').mkdir(parents=True)
            kept = shared / 'typescript/package.json'
            kept.write_text('{}\n', encoding='utf-8')
            try:
                os.symlink(shared, frontend / 'node_modules', target_is_directory=True)
            except OSError as error:
                self.skipTest(f'symbolic links are unavailable: {error}')
            with patch.object(frontend_assets.subprocess, 'run') as run, \
                    patch.object(frontend_assets.shutil, 'which', return_value='/usr/bin/fixture'):
                with self.assertRaisesRegex(RuntimeError, 'npm ci would delete'):
                    frontend_assets.prepare_frontend(root)
            run.assert_not_called()
            self.assertTrue(kept.is_file())
            self.assertTrue((frontend / 'node_modules').is_symlink())

    def test_installs_locked_dependencies_into_its_own_node_modules(self):
        with TemporaryDirectory() as folder:
            root = Path(folder)
            frontend = checkout(root)
            commands = []

            def run(command, cwd, **options):
                commands.append((Path(command[0]).name, command[1], Path(cwd)))
                if command[1] == 'ci':
                    installed = frontend / 'node_modules'
                    (installed / 'typescript/bin').mkdir(parents=True)
                    (installed / 'typescript/bin/tsc').write_text('', encoding='utf-8')
                    for name in ('esbuild', 'preact'):
                        (installed / name).mkdir()
                        (installed / name / 'package.json').write_text('{}\n', encoding='utf-8')
                    (installed / '.package-lock.json').write_text('{}\n', encoding='utf-8')
                return subprocess.CompletedProcess(command, 0)

            with patch.object(frontend_assets.subprocess, 'run', side_effect=run), \
                    patch.object(frontend_assets.shutil, 'which', side_effect=lambda name: '/usr/bin/' + name):
                frontend_assets.prepare_frontend(root)
            self.assertEqual(commands, [('npm', 'ci', frontend), ('node', 'frontend/build.mjs', root)])
            self.assertTrue((frontend / '.build-state.json').is_file())


if __name__ == '__main__':
    unittest.main()

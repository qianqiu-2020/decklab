from hashlib import sha256
import os
from pathlib import Path
import re
import subprocess
import unittest
from tempfile import TemporaryDirectory
from unittest.mock import patch

from tools import frontend_assets, native_station_assets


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
    def test_only_public_wiring_assets_ship(self):
        root = Path(__file__).resolve().parents[1]
        wiring = root / 'static/wiring'
        allowed = native_station_assets.WIRING_ASSETS
        self.assertEqual({item.name for item in wiring.iterdir()}, allowed)
        self.assertEqual({name for name in allowed if name.endswith('.3mf')}, {
            'u4f-kit.3mf', 'u4f-lite.3mf', 'u4f-tray.3mf', 'u4f-left.3mf', 'u4f-lite-left.3mf',
        })
        web = (root / 'native/mcp-gateway/internal/stationweb/assets.go').read_text(encoding='utf-8')
        self.assertEqual(set(re.findall(r'"/static/wiring/([^"]+)"\s*:', web)), allowed)
        with TemporaryDirectory() as folder:
            source = Path(folder) / 'checkout'
            private = source / 'static/wiring/extra.3mf'
            private.parent.mkdir(parents=True)
            private.write_bytes(b'sample')
            (source / 'index.html').touch()
            with self.assertRaisesRegex(ValueError, 'Unapproved wiring asset'):
                native_station_assets.copy_assets(source, Path(folder) / 'bundle')
            self.assertFalse((Path(folder) / 'bundle/static').exists())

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

    def test_pinned_browser_bundle_needs_exact_sources_and_assets_without_node(self):
        with TemporaryDirectory() as folder:
            root = Path(folder)
            frontend = checkout(root)
            app = root / 'static/app.js'
            fleet = root / frontend_assets.FLEET_BUNDLE
            for asset in (app, fleet):
                asset.parent.mkdir(parents=True, exist_ok=True)
                asset.write_bytes(b'compiled')
            installed = frontend / 'node_modules'
            for name in ('typescript/bin/tsc', 'esbuild/package.json', 'preact/package.json', '.package-lock.json'):
                (installed / name).parent.mkdir(parents=True, exist_ok=True)
                (installed / name).write_bytes(b'{}')
            with patch.object(frontend_assets.shutil, 'which', return_value='tool'), \
                    patch.object(frontend_assets.subprocess, 'run'):
                frontend_assets.prepare_frontend(root)
            installed.rename(root / 'unused')
            receipt = frontend / '.build-state.json'
            pin = sha256(receipt.read_bytes()).hexdigest()
            with patch.dict(os.environ, DECKLAB_BUILD_FRONTEND_SHA256=pin), \
                    patch.object(frontend_assets.subprocess, 'run') as run:
                frontend_assets.prepare_frontend(root)
                for path in (receipt, app, fleet, frontend / 'package-lock.json', frontend / 'src/main.ts'):
                    original = path.read_bytes()
                    path.write_bytes(original + b' ')
                    with self.subTest(path=path.name), self.assertRaisesRegex(ValueError, 'pinned build'):
                        frontend_assets.prepare_frontend(root)
                    path.write_bytes(original)
                extra = root / 'static/stale.js'
                extra.touch()
                with self.assertRaisesRegex(ValueError, 'pinned build'):
                    frontend_assets.prepare_frontend(root)
                extra.unlink()
                fleet.unlink()
                with self.assertRaisesRegex(ValueError, 'pinned build'):
                    frontend_assets.prepare_frontend(root)
                run.assert_not_called()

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
                example = root / 'examples/serial-drivers/board.json'
                example.parent.mkdir(parents=True)
                example.write_text('{"id":"board"}')
                frontend_assets.prepare_frontend(root)
                self.assertEqual(commands, [('npm', 'ci', frontend), ('node', 'frontend/build.mjs', root)])
                self.assertTrue((frontend / '.build-state.json').is_file())
                commands.clear()
                frontend_assets.prepare_frontend(root)
                self.assertEqual(commands, [])
                # Even an existing verified browser build must check the current test fixtures.
                with patch.object(frontend_assets.subprocess, 'run') as compile_tests:
                    frontend_assets.prepare_frontend(root, check_fixtures=True)
                self.assertEqual(compile_tests.call_args.args[0][-1], '--check-fixtures')
                example.write_text('{"id":"changed-board"}')
                frontend_assets.prepare_frontend(root)
                self.assertEqual(commands, [('node', 'frontend/build.mjs', root)])
                entry = root / 'native/mcp-gateway/internal/desktopentry/open.js'
                entry.parent.mkdir(parents=True)
                for version in (1, 2):
                    commands.clear()
                    entry.write_text(f'export const version = {version}')
                    frontend_assets.prepare_frontend(root)
                    self.assertEqual(commands, [('node', 'frontend/build.mjs', root)])


if __name__ == '__main__':
    unittest.main()

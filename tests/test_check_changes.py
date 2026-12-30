from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from tools import check_changes as checks


class FocusedChecks(unittest.TestCase):
    def test_macos_build_checks_cover_individual_components_and_shared_callers(self):
        for path, required in {
            'tools/build_macos_dmg.py': ['macos_dmg', 'check_release_editions', 'publish_release'],
            'tools/check_macos_dmg.py': ['macos_dmg', 'check_published_editions', 'verify_release'],
            'tools/macos_payload.py': ['macos_payload', 'check_release_editions', 'verify_release'],
            'packaging/macos/gui/Installer.swift': ['macos_payload', 'macos_dmg'],
            'tools/build_macos.py': ['macos', 'macos_desktop', 'macos_install', 'macos_cases',
                                     'macos_platform_tools', 'modbus_driver_package', 'package_docs'],
            'tools/rapidgzip/importer/build_importer.py': ['macos', 'macos_payload'],
            'tools/rapidgzip/importer/flashplan/pipeline_darwin.go': ['macos', 'macos_payload'],
            'native/mcp-gateway/internal/stationflash/import.sha256': ['macos', 'macos_payload', 'package'],
            'tools/package_docs.py': ['package_docs', 'macos_install'],
            'docs/operations/install-macos.md': ['package_docs'],
            'packaging/macos/Install-DeckLab.command': ['macos_install', 'macos'],
            'tools/check_macos_cases.py': ['macos_cases'],
            'tools/build_visual_runner.py': ['macos_cases'],
            'tools/stage_platform_tools.py': ['macos_platform_tools', 'verify_release'],
            'tools/build_modbus_driver.py': ['modbus_driver_package', 'verify_release', 'check_release_editions'],
            'native/freerdp/macos_trust.c': ['macos_desktop', 'desktop_runtime_package'],
        }.items():
            with self.subTest(path=path):
                commands, other = checks.plan(checks.ROOT, {path})
                self.assertEqual(other, [])
                suites = [c[-1] for c in commands if '-p' in c]
                for expected in required:
                    self.assertEqual(suites.count(f'test_{expected}.py'), 1)
                for suite in suites:
                    self.assertTrue((checks.ROOT / 'tests' / suite).is_file(), suite)
        for name in ('native/mcp-gateway/internal/usbstat/wire.go',
                     'native/mcp-gateway/internal/serialdriver/profile.go',
                     'native/mcp-gateway/internal/stationexec/window_windows.go',
                     'native/mcp-gateway/internal/stationflash/import.sha256'):
            with self.subTest(path=name):
                commands, other = checks.plan(checks.ROOT, {name})
                self.assertEqual(other, [])
                self.assertIn('test_package.py', [c[-1] for c in commands])
                self.assertTrue(any('./internal/' + Path(name).parent.name in c for c in commands))
        commands, other = checks.plan(checks.ROOT, {'native/mcp-gateway/internal/stationweb/login.html'})
        self.assertEqual(other, [])
        self.assertIn('./internal/stationweb', commands[0])

    def test_desktop_open_belongs_to_the_login_form_and_workbench(self):
        for name in ('open.js', 'open.d.ts'):
            commands, other = checks.plan(checks.ROOT, {'native/mcp-gateway/internal/desktopentry/' + name})
            self.assertFalse(other)
            self.assertIn(('node', 'tests/frontend.test.js'), commands)
            self.assertTrue(any('./internal/stationweb' in cmd for cmd in commands))
            self.assertTrue(any('test_frontend_assets.py' in cmd for cmd in commands))
            self.assertTrue(any('test_native_gateway.py' in cmd for cmd in commands))

    def test_driver_samples_trigger_native_and_web_checks(self):
        commands, other = checks.plan(checks.ROOT, {'examples/serial-drivers/relay.json'})
        self.assertFalse(other)
        self.assertIn((checks.PYTHON, 'tools/frontend_assets.py'), commands)
        self.assertIn(('node', 'tests/frontend.test.js'), commands)
        self.assertTrue(any('./internal/serialdriver' in cmd and '-count=1' in cmd for cmd in commands))

    def test_release_channels_and_installer_inputs_select_their_shared_checks(self):
        for name, suites in (
                ('.github/workflows/release.yml', {'test_publish_release.py', 'test_verify_release.py'}),
                ('tools/build_local_release.py', {'test_verify_release.py', 'test_windows_native.py'}),
                ('tools/verify_windows_install.py', {'test_verify_release.py', 'test_windows_native.py'}),
                ('tools/release_inputs/updates.py', {'test_native_release.py', 'test_check_published_editions.py'}),
                ('tools/release_inputs/station_ca.py', {'test_station_ca.py', 'test_package.py', 'test_macos.py',
                                                       'test_verify_release.py', 'test_windows_native.py'}),
                ('native/mcp-gateway/internal/stationca/root.go', {'test_station_ca.py'}),
                ('packaging/install-station-ca.sh', {'test_station_ca.py', 'test_package.py'}),
                ('packaging/windows-station-ca.ps1', {'test_station_ca.py', 'test_windows_native.py'}),
                ('tests/macos/GUI.swift', {'test_macos_dmg.py', 'test_macos_install.py'}),
                ('tests/macos/MenuActions.swift', {'test_macos_dmg.py', 'test_macos_install.py'}),
                ('packaging/decklab-tray', {'test_package.py', 'test_ubuntu_tray.py'}),
                ('packaging/decklab-tray.desktop', {'test_package.py', 'test_ubuntu_tray.py'}),
                ('tests/ubuntu/tray_panel.py', {'test_ubuntu_tray.py'}),
                ('packaging/windows-shortcuts.iss', {'test_windows_native.py', 'test_fleet_uninstall.py'}),
                ('tools/test_windows_shortcuts.ps1', {'test_windows_native.py'})):
            with self.subTest(name=name):
                commands, other = checks.plan(checks.ROOT, {name})
                self.assertEqual(other, [])
                self.assertTrue(suites.issubset({command[-1] for command in commands}))

    def test_macos_usb_fixture_rebuilds_and_uses_the_packaging_tests(self):
        commands, other = checks.plan(checks.ROOT, {
            'native/macusb/testdata/libusb.c', 'tools/macos_flash.py',
            'tools/check_macos_usb.py', 'packaging/flash-components/macos/manifest.json',
        })
        self.assertEqual(other, [])
        self.assertEqual([c for c in commands if c[0] == 'go'], [
            ('go', '-C', 'native/macusb', 'test', '-p=1', '-count=1', '.')])
        self.assertIn('test_macos.py', [c[-1] for c in commands])
        commands, _ = checks.plan(checks.ROOT, {'native/macusb/go.mod'})
        self.assertEqual(commands, [('go', '-C', 'native/macusb', 'test', '-p=1', '-count=1', './...')])

    def test_flash_component_changes_cover_commands_loaders_and_distribution(self):
        root = Path(__file__).resolve().parents[1]
        for changed in ('tests/fixtures/deckmedia_mock.c', 'tools/build_ram_loaders.py',
                        'packaging/flash-components/removable-media/common/card_device.go',
                        'packaging/flash-components/linux-amd64/decklab-flash'):
            with self.subTest(changed=changed):
                commands, other = checks.plan(root, {changed})
                self.assertEqual(other, [])
                self.assertEqual({cmd[-1] for cmd in commands}, {
                    'test_flash_loaders.py', 'test_install_components.py', 'test_prepared_loaders.py',
                    'test_removable_loader.py', 'test_check_flash_release.py', 'test_package_docs.py'})
                for cmd in commands:
                    self.assertTrue((root / 'tests' / cmd[-1]).is_file())

    def test_includes_both_sides_of_staged_moves_edits_and_new_files(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)

            def git(*args):
                subprocess.run(['git', *args], cwd=root, check=True)

            git('init', '-q')
            for name in ('first.go', 'other file.go'):
                (root / name).write_text('initial')
            git('add', '.')
            git('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.test',
                'commit', '-qm', 'initial')
            git('mv', 'first.go', 'second.go')
            (root / 'other file.go').write_text('updated')
            (root / 'new file.go').touch()
            _, changed = checks.changes(root, 'HEAD')
            self.assertEqual(changed, {'first.go', 'second.go', 'other file.go', 'new file.go'})

    def test_one_station_package_then_module_wide_for_dependency_change(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            module = 'native/mcp-gateway'
            package = root / module / 'internal/stationtask'
            package.mkdir(parents=True)
            (package / 'work.go').touch()
            paths = {module + '/internal/stationtask/' + name for name in ('work.go', 'work_test.go')}
            commands, other = checks.plan(root, paths)
            self.assertFalse(other)
            self.assertEqual(commands, [
                (checks.PYTHON, 'tools/contract_snapshot.py'),
                ('go', '-C', module, 'test', '-p=1', *checks.STATION, './internal/stationtask'),
            ])
            for extra in ('/registry-slice.sum', '/internal/removed/gone.go'):
                expanded, _ = checks.plan(root, paths | {module + extra})
                self.assertEqual(expanded[1:], [
                    (checks.PYTHON, 'tools/ci_station.py', group)
                    for group in ('connections', 'remaining')
                ])

    def test_only_station_core_is_split_and_keeps_the_original_timeout(self):
        commands, other = checks.plan(checks.ROOT, {
            'native/mcp-gateway/internal/stationcore/flash_cards.go',
            'native/mcp-gateway/internal/stationflash/media.go',
        })
        self.assertEqual(other, [])
        base = ('go', '-C', 'native/mcp-gateway', 'test', '-p=1', *checks.STATION)
        self.assertEqual([c for c in commands if c[0] == 'go'], [
            (*base, '-skip=' + checks.CONNECTION_TESTS, './internal/stationcore'),
            (*base, '-run=' + checks.CONNECTION_TESTS, './internal/stationcore'),
            (*base, './internal/stationflash'),
        ])
        self.assertIn("-timeout=15m", checks.STATION)

    def test_checkout_rules_cover_cross_platform_builds(self):
        commands, unknown = checks.plan(checks.ROOT, {'.gitattributes'})
        self.assertEqual(unknown, [])
        for suite in ('test_frontend_assets.py', 'test_windows_build_env.py', 'test_windows_native.py'):
            self.assertTrue(any(suite in command for command in commands))

    def test_frontend_and_packaging_are_deduplicated_and_unknown_paths_are_reported(self):
        commands, other = checks.plan(checks.ROOT, {
            'index.html', 'frontend/src/a.ts', 'tests/flashing.test.js',
            'tools/build_deb.py', 'tests/test_package.py', 'tools/verify_release.py',
            'tests/package-update-browser.test.js', 'new/file',
        })
        self.assertEqual(other, ['new/file', 'tests/package-update-browser.test.js'])
        self.assertEqual([c[-1] for c in commands if c[0] == 'node'],
                         [f'tests/{suite}.test.js' for suite in checks.WEB_SUITES])
        self.assertEqual([c[-1] for c in commands if 'unittest' in c],
                         ['test_arch_package.py', 'test_deb_archive.py', 'test_package.py', 'test_station_ca.py',
                          'test_verify_release.py'])

    def test_standalone_browser_checks_only_expand_for_shared_changes(self):
        for suite in checks.WEB_SUITES + checks.FRONTEND_SUITES:
            filename = f'tests/{suite}.test.js'
            with self.subTest(filename=filename):
                commands, other = checks.plan(checks.ROOT, {filename})
                self.assertFalse(other)
                self.assertEqual([c for c in commands if c[0] == 'node'], [('node', filename)])
                self.assertEqual(len(commands), 1 if suite == 'browser-process' else 2)
        commands, other = checks.plan(checks.ROOT, {'tests/frontend.test.js', 'tests/session-list.test.js',
                                                   'tests/share.test.js', 'tests/not-wired.test.js'})
        self.assertEqual(other, ['tests/not-wired.test.js'])
        self.assertEqual([c[-1] for c in commands if c[0] == 'node'],
                         ['tests/frontend.test.js', 'tests/share.test.js'])

    def test_typescript_test_fixtures_receive_their_own_typecheck(self):
        commands, other = checks.plan(checks.ROOT, {'tests/frontend-fixtures/desktop.ts',
                                                   'tests/desktop.test.js', 'tests/preact-dom.js'})
        self.assertFalse(other)
        self.assertEqual(commands[0], (checks.PYTHON, 'tools/frontend_assets.py'))
        self.assertEqual(commands[1][1:], ('--prefix', 'frontend', 'run', 'check'))
        self.assertEqual([c[-1] for c in commands if c[0] == 'node'],
                         [f'tests/{suite}.test.js' for suite in checks.WEB_SUITES])

    @patch.object(checks, 'changes', return_value=('a' * 40, {'index.html'}))
    @patch.object(checks.subprocess, 'run')
    def test_preview_never_builds_and_failure_stops_the_next_check(self, run, _changes):
        with patch('builtins.print'), patch('sys.argv', ['check_changes', '--list']):
            self.assertEqual(checks.main(), 0)
            run.assert_not_called()
        with patch('builtins.print'), patch('sys.argv', ['check_changes']):
            run.return_value.returncode = 7
            self.assertEqual(checks.main(), 7)
            self.assertEqual(run.call_count, 1)

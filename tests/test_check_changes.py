from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from tools import check_changes as checks


class FocusedChecks(unittest.TestCase):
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
                self.assertEqual(expanded[1], (*commands[1][:-1], './...'))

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
                         ['test_deb_archive.py', 'test_package.py', 'test_verify_release.py'])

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

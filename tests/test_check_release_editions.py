import hashlib
from pathlib import Path
import subprocess
import unittest
from tempfile import TemporaryDirectory
from unittest.mock import patch

from decklab_core.updates import MODBUS_COMPONENTS, component_name
from tools.build_native_gateway import gateway_source_inputs
from tools.check_release_editions import compare, inspect_shared_modbus, public_native_gateway, public_sources, public_windows_rows
from tools.verify_release import browser_source_digest, browser_source_files, shipped_station_sources


class ReleaseEditionTests(unittest.TestCase):
    def candidates(self):
        candidates = {}
        for edition in ('community', 'internal'):
            linux = {}
            windows = {}
            for profile in ('station', 'complete'):
                linux[profile] = {'index.html': '0' * 64, 'static/app.js': '1' * 64}
                windows[profile] = {'python': 'a' * 64,
                                    'browser': browser_source_digest(linux[profile])}
            candidates[edition] = {'linux': linux, 'windows': windows, 'assets': {}}
        return candidates

    def report(self, editions, public_native=None):
        reference = {'index.html': '0' * 64, 'static/app.js': '1' * 64}
        return compare('1.2.3', editions, 'c' * 40, reference, 'a' * 64, public_native)

    def test_all_four_profiles_share_sources(self):
        self.assertTrue(self.report(self.candidates())['application_matches'])

    def test_both_editions_must_ship_identical_verified_driver_archives(self):
        with TemporaryDirectory() as folder:
            directories = {edition: Path(folder) / edition for edition in ('community', 'internal')}
            for directory in directories.values():
                directory.mkdir()
            self.assertEqual(inspect_shared_modbus(directories, '1.2.3'), {})
            with self.assertRaises(FileNotFoundError):
                inspect_shared_modbus(directories, '1.2.3', required=True)
            for directory in directories.values():
                for role in MODBUS_COMPONENTS:
                    (directory / component_name(role, '1.2.3')).write_bytes(role.encode())
            with patch('tools.check_release_editions.verify_archive') as verify:
                assets = inspect_shared_modbus(directories, '1.2.3', required=True)
                self.assertEqual(assets['community'], assets['internal'])
                self.assertEqual(verify.call_count, 4)
                path = directories['internal'] / component_name('windows-modbus-driver', '1.2.3')
                path.write_bytes(b'different Windows driver archive')
                with self.assertRaisesRegex(ValueError, 'same independent Modbus'):
                    inspect_shared_modbus(directories, '1.2.3')
                path.unlink()
                with self.assertRaises(FileNotFoundError):
                    inspect_shared_modbus(directories, '1.2.3')

    def test_missing_or_different_file_and_stale_receipt_distinguished(self):
        editions = self.candidates()
        editions['internal']['linux']['station']['static/new.js'] = '9' * 64
        editions['community']['windows']['complete']['python'] = '7' * 64
        report = self.report(editions)
        self.assertFalse(report['application_matches'])
        self.assertEqual(report['linux_application']['different_paths'], ['static/new.js'])
        self.assertCountEqual(report['missing_or_different_digests'], ['python', 'browser'])

    def test_missing_evidence_on_all_four_windows_profiles_is_not_a_match(self):
        editions = self.candidates()
        for candidate in editions.values():
            for profile in candidate['windows'].values():
                profile['python'] = None
        self.assertEqual(self.report(editions)['missing_or_different_digests'], ['python'])

    def test_public_native_gateway_requires_proof_for_both_platforms_and_editions(self):
        digest = 'f' * 64
        candidates = self.candidates()
        self.assertEqual(self.report(candidates, digest)['missing_or_different_digests'], ['native-gateway'])
        for candidate in candidates.values():
            candidate['native'] = {'complete': digest, 'station': digest}
            for profile in candidate['windows'].values():
                profile['native-gateway'] = digest
        self.assertTrue(self.report(candidates, digest)['application_matches'])
        candidates['internal']['native']['station'] = 'e' * 64
        self.assertEqual(self.report(candidates, digest)['missing_or_different_digests'], ['native-gateway'])

    def test_public_native_source_reads_the_pinned_commit_and_supports_old_archives(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name, content in {'tools/build_native_gateway.py': 'GATEWAY_SOURCE_SCHEMA = 1\n',
                                  'native/mcp-gateway/go.mod': 'module example.test/station\n',
                                  'native/mcp-gateway/go.sum': '',
                                  'native/mcp-gateway/internal/stationadb/terminal.go': 'package stationadb\n',
                                  'packaging/visual-static-linux-amd64.json': '{}\n'}.items():
                path = root / name
                path.parent.mkdir(exist_ok=True, parents=True)
                path.write_text(content)
            git = ['git', '-C', str(root)]
            subprocess.run([*git, 'init', '--quiet'], check=True)
            subprocess.run([*git, 'add', '.'], check=True)
            commit = [*git, '-c', 'user.name=Tester', '-c', 'user.email=operator@example.test', 'commit', '-qm']
            subprocess.run([*commit, 'provenance fixture'], check=True)
            pinned = subprocess.check_output([*git, 'rev-parse', 'HEAD'], text=True).strip()
            expected = gateway_source_inputs(root)['sha256']
            recipe = root / 'tools/build_native_gateway.py'
            recipe.write_text('old build recipe without source inventory\n')
            subprocess.run([*git, 'add', '.'], check=True)
            subprocess.run([*commit, 'legacy recipe fixture'], check=True)
            self.assertNotEqual(gateway_source_inputs(root)['sha256'], expected)
            self.assertEqual(public_native_gateway(root, pinned), expected)
            self.assertIsNone(public_native_gateway(root, 'HEAD'))

    def test_exact_installed_source_rows_reject_a_missing_windows_file_even_when_aggregates_match(self):
        reference = {'index.html': '0' * 64, 'static/app.js': '1' * 64,
                     'decklab.py': '2' * 64, 'decklab_core/common.py': '3' * 64}
        windows = {'decklab_windows.py': '4' * 64, 'decklab_core/common.py': '3' * 64}
        candidates = self.candidates()
        installer = '5' * 64
        for candidate in candidates.values():
            candidate['assets'] = dict.fromkeys(('linux', 'linux-station', 'windows', 'windows-station'),
                                                {'sha256': installer})
            candidate['windows_rows'] = {}
            for profile in ('complete', 'station'):
                candidate['linux'][profile] = dict(reference)
                candidate['windows_rows'][profile] = {'python': dict(windows), 'browser': browser_source_files(reference)}
        report = compare('1.2.3', candidates, 'c' * 40, reference, 'a' * 64, windows_rows=windows)
        self.assertTrue(report['application_matches'])
        proof = report['installed_source_rows']
        self.assertEqual(proof['observed']['windows-community-station']['installer_sha256'], installer)
        self.assertEqual(proof['observed']['linux-internal-station']['python']['decklab_core/common.py'], '3' * 64)
        del candidates['community']['windows_rows']['station']['python']['decklab_core/common.py']
        report = compare('1.2.3', candidates, 'c' * 40, reference, 'a' * 64, windows_rows=windows)
        self.assertFalse(report['application_matches'])
        self.assertEqual(report['missing_or_different_digests'], [])
        self.assertEqual(report['installed_source_rows']['different_paths'],
                         {'windows-community-station': {'python': ['decklab_core/common.py']}})

    def test_windows_source_rows_read_committed_entry_and_activate_only_for_new_archives(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            entry = root / 'decklab_windows.py'
            entry.write_bytes(b'print("fixture")\n')
            git = ['git', '-C', str(root)]
            subprocess.run([*git, 'init', '--quiet'], check=True)
            commit = [*git, '-c', 'user.name=Tester', '-c', 'user.email=operator@example.test', 'commit', '-qm']
            subprocess.run([*git, 'add', '.'], check=True)
            subprocess.run([*commit, 'legacy fixture'], check=True)
            self.assertIsNone(public_windows_rows(root, 'HEAD', {}))
            recipe = root / 'tools/windows_app_sources.py'
            recipe.parent.mkdir()
            recipe.write_text('INSTALLED_SOURCE_ROWS_SCHEMA = 1\n')
            subprocess.run([*git, 'add', '.'], check=True)
            subprocess.run([*commit, 'rows fixture'], check=True)
            expected = hashlib.sha256(entry.read_bytes()).hexdigest()
            entry.write_text('working copy changes')
            self.assertEqual(public_windows_rows(root, 'HEAD', {'decklab_core/common.py': '3' * 64}),
                             {'decklab_windows.py': expected, 'decklab_core/common.py': '3' * 64})

    def test_cross_edition_agreement_does_not_hide_a_difference_from_the_public_commit(self):
        editions = self.candidates()
        for candidate in editions.values():
            for profile in candidate['linux'].values():
                profile['index.html'] = '2' * 64
        self.assertEqual(self.report(editions)['linux_application']['different_paths'], ['index.html'])

    def test_public_source_uses_committed_objects_and_rejects_subdirectories(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name in ('decklab_demo.py', 'decklab_mcp.py', 'decklabctl.py', 'decklab_windows.py', 'decklab.py',
                         'index.html', 'decklab_core/app.py', 'static/app.js', 'vendor/browser.js'):
                path = root / name
                path.parent.mkdir(exist_ok=True, parents=True)
                path.write_text(name)
            git = ['git', '-C', str(root)]
            subprocess.run([*git, 'init', '--quiet'], check=True)
            subprocess.run([*git, 'add', '.'], check=True)
            subprocess.run([*git, '-c', 'user.name=Tester', '-c', 'user.email=operator@example.test',
                            'commit', '-qm', 'source fixture'], check=True)
            commit, sources, digest = public_sources(root, 'HEAD')
            (root / 'decklab.py').write_text('uncommitted changes')
            self.assertNotIn('decklab_windows.py', sources)
            self.assertEqual(public_sources(root, commit), (commit, sources, digest))
            with self.assertRaisesRegex(ValueError, 'root of its own checkout'):
                public_sources(root / 'static', commit)

    def test_shipped_sources_include_frontend_and_backend_but_not_station_config(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name in ('index.html', 'static/file.js', 'vendor/browser/LICENSE', 'decklab_core/files.py',
                         'decklab.py', 'station-defaults.json', 'visual-fixtures/sample.txt'):
                path = root / name
                path.parent.mkdir(exist_ok=True, parents=True)
                path.write_text(name)
            sources = shipped_station_sources(root)
            self.assertEqual(set(sources), {'decklab.py', 'decklab_core/files.py', 'index.html',
                                            'static/file.js', 'vendor/browser/LICENSE'})
            browser = browser_source_digest(sources)
            sources['decklab_core/files.py'] = 'a' * 64
            self.assertEqual(browser_source_digest(sources), browser)
            sources['vendor/browser/LICENSE'] = 'b' * 64
            self.assertNotEqual(browser_source_digest(sources), browser)
            (root / 'static/file.js').unlink()
            (root / 'static/file.js').symlink_to(root / 'station-defaults.json')
            with self.assertRaisesRegex(ValueError, 'symbolic link'):
                shipped_station_sources(root)

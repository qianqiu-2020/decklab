from pathlib import Path
import subprocess
import unittest
from tempfile import TemporaryDirectory

from tools.check_release_editions import compare, public_sources
from tools.verify_release import browser_source_digest, shipped_station_sources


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

    def report(self, editions):
        reference = {'index.html': '0' * 64, 'static/app.js': '1' * 64}
        return compare('1.2.3', editions, 'c' * 40, reference, 'a' * 64)

    def test_all_four_profiles_share_sources(self):
        self.assertTrue(self.report(self.candidates())['application_matches'])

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

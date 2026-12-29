import io
import json
import unittest
from unittest.mock import Mock

from tools import ci_windows_upgrade as ci

CURRENT = '1.19.225'
PREVIOUS = '1.19.223'
CHANGELOG = """## [Unreleased]
## [1.19.225] - 2026-12-30
## [1.19.223] - 2026-12-29
## [1.19.222] - 2026-12-28
"""


class WindowsBaselineTests(unittest.TestCase):
    def setUp(self):
        self.release = dict(draft=False, prerelease=False, tag_name='v' + PREVIOUS, assets=[])
        for platform in ('linux', 'windows'):
            name = ci.updates.package_name(platform, PREVIOUS)
            self.release['assets'].append(dict(name=name, state='uploaded', size=12,
                                               digest='sha256:' + ('a' if platform == 'linux' else 'b') * 64,
                                               browser_download_url=f'{ci.updates.PROJECT}/releases/download/v{PREVIOUS}/{name}'))

    def test_version_differs_from_latest_and_only_metadata_is_read(self):
        opener = Mock(return_value=io.BytesIO(json.dumps(self.release).encode()))
        self.assertEqual(ci.previous_installer(CHANGELOG, CURRENT, opener), (PREVIOUS, 'b' * 64))
        opener.assert_called_once_with(ci.updates.LATEST.rsplit('/', 1)[0] + '/tags/v' + PREVIOUS)

    def test_windows_baseline_is_independent_of_other_platforms(self):
        self.release['assets'] = self.release['assets'][1:]
        opener = Mock(return_value=io.BytesIO(json.dumps(self.release).encode()))
        self.assertEqual(ci.previous_installer(CHANGELOG, CURRENT, opener), (PREVIOUS, 'b' * 64))
        opener.assert_called_once()

    def test_missing_or_out_of_order_baseline(self):
        opener = Mock()
        for text in ('', CHANGELOG.replace(CURRENT, PREVIOUS), CHANGELOG.replace(PREVIOUS, '1.20.3')):
            with self.assertRaises(ValueError):
                ci.previous_installer(text, CURRENT, opener)
        opener.assert_not_called()

    def test_no_fallback_to_a_draft_another_tag_or_unconfirmed_installer(self):
        for change in (dict(draft=True), dict(prerelease=True), dict(tag_name='v' + CURRENT),
                       dict(assets=self.release['assets'][:1]), dict(assets=self.release['assets'] * 2),
                       dict(assets=[self.release['assets'][0], {**self.release['assets'][1], 'digest': None}])):
            opener = Mock(return_value=io.BytesIO(json.dumps({**self.release, **change}).encode()))
            with self.subTest(change=change), self.assertRaises(ValueError):
                ci.previous_installer(CHANGELOG, CURRENT, opener)
            opener.assert_called_once()

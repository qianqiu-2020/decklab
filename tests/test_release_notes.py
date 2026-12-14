from datetime import date
import re
import unittest
from tools.check_release_tag import validate_notes
from tools.release_inputs.updates import PROJECT
from tools.release_notes import RELEASE_HEADING, extract, ROOT, __version__


class ReleaseNotesTests(unittest.TestCase):
    def test_extracts_only_selected_version_with_nested_headings_and_unicode(self):
        text = ('# Changelog\n\n## [Unreleased]\n- Future\n\n## [1.5.0] - 2026-10-12\n\n'
                '### Changed\n\n- 中文\n\n## [1.4.50] - 2026-10-11\n### Fixed\n\n- Old\n'
                '\n[1.4.50]: https://example.test/releases/v1.4.50\n')
        self.assertEqual(extract(text, '1.5.0'), '### Changed\n\n- 中文\n')
        self.assertEqual(extract(text, '1.4.50'), '### Fixed\n\n- Old\n')

    def test_missing_duplicate_and_empty_sections_fail(self):
        for text in ('## [Unreleased]\nFuture', '## [1.5.0] - 2026-10-12\n\n## [1.4.50] - 2026-10-11\nOld',
                     '## [1.5.0] - 2026-10-12\nOne\n## [1.5.0] - 2026-10-12\nTwo',
                     '## [1.5.0] - 2026-02-30\nInvalid date', '## 1.5.0\nLegacy heading'):
            with self.subTest(text=text), self.assertRaises(ValueError):
                extract(text, '1.5.0')

    def test_preflight_checks_comparisons_against_actual_previous_release(self):
        body = ('## [Unreleased]\n## [1.5.0] - 2026-10-12\n### Fixed\n- New\n'
                '## [1.4.48] - 2026-10-10\n### Added\n- Old\n')
        head = f'[Unreleased]: {PROJECT}/compare/v1.5.0...HEAD\n'
        current = f'[1.5.0]: {PROJECT}/compare/v1.4.48...v1.5.0\n'
        validate_notes(body + head + current, '1.5.0')
        for links in (head, current, head + head + current, head + current * 2,
                      head.replace('1.5.0', '1.4.48') + current, head + current.replace('48', '49')):
            with self.subTest(links=links), self.assertRaisesRegex(ValueError, 'changelog link'):
                validate_notes(body + links, '1.5.0')
        with self.assertRaisesRegex(ValueError, 'immediately after'):
            validate_notes(body.replace('## [1.5.0]', '## [1.5.1]\n## [1.5.0]') + head + current, '1.5.0')

    def test_project_changelog_uses_dated_linked_versions_and_change_types(self):
        text = (ROOT / 'CHANGELOG.md').read_text(encoding='utf-8')
        unreleased, *headings = re.findall(r'^## (.+)$', text, re.MULTILINE)
        self.assertEqual(unreleased, '[Unreleased]')
        self.assertIn('\n[Unreleased]: ', text)
        candidates = []
        while headings and (draft := re.fullmatch(r'\[(\d+\.\d+\.\d+)\]', headings[0])):
            version = draft[1]
            candidates.append(tuple(map(int, version.split('.'))))
            headings.pop(0)
            with self.assertRaisesRegex(ValueError, 'exactly one section'):
                extract(text, version)
        self.assertEqual(candidates, sorted(set(candidates), reverse=True))
        versions, dates = [], []
        for heading in headings:
            match = RELEASE_HEADING.fullmatch(heading)
            self.assertIsNotNone(match, heading)
            version, published = match.groups()
            versions.append(version)
            dates.append(date.fromisoformat(published))
            self.assertIn('\n[' + version + ']: ', text)
            body = extract(text, version)
            self.assertRegex(body, r'^### (Added|Changed|Deprecated|Removed|Fixed|Security)\n')
            self.assertIn('- ', body)
        current = '.'.join(map(str, candidates[0])) if candidates else versions[0]
        self.assertEqual(current, __version__)
        if not candidates:
            validate_notes(text, __version__)
        self.assertEqual(dates, sorted(dates, reverse=True))

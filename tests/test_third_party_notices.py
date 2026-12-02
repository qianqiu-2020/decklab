import json
import os
from pathlib import Path
import shutil
import tempfile
import unittest
import zipfile

from tools.build_third_party_notices import build, markdown_receipt, REQUIRED_NOTICES, VENDOR, verify_installed_markdown


class ThirdPartyNoticesTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.vendor = self.root / 'vendor'
        shutil.copytree(VENDOR, self.vendor)
        self.out = self.root / 'dist'

    def test_byte_identical_and_contains_all_six_notices(self):
        original = build('1.2.3', self.out, self.vendor)
        self.assertEqual(original.name, 'decklab-1.2.3-third-party-notices.zip')
        os.utime(self.vendor / 'notices/mdurl/LICENSE', (0, 0))
        fresh = build('1.2.3', self.root / 'second', self.vendor)
        self.assertEqual(original.read_bytes(), fresh.read_bytes())
        expected = {'LICENSE', 'source.json', 'notices/inventory.json'} | {
            'notices/' + name for name in REQUIRED_NOTICES}
        with zipfile.ZipFile(original) as archive:
            self.assertEqual(archive.namelist(), sorted('markdown-it/' + name for name in expected))
            for name in expected:
                self.assertEqual(archive.read('markdown-it/' + name), (self.vendor / name).read_bytes())

    def test_refuses_modified_script_or_notice_before_emitting_any_asset(self):
        for name in ['markdown-it.min.js', *['notices/' + path for path in REQUIRED_NOTICES]]:
            with self.subTest(name=name):
                path = self.vendor / name
                path.write_bytes(b'modified')
                with self.assertRaisesRegex(ValueError, 'digest differs'):
                    build('1.2.3', self.out, self.vendor)
                self.assertFalse(self.out.exists())
                shutil.copyfile(VENDOR / name, path)

    def test_rejects_truncated_inventory_or_archive(self):
        archive = build('1.2.3', self.out, self.vendor)
        archive.write_bytes(b'truncated')
        with self.assertRaisesRegex(ValueError, 'Existing notices ZIP differs'):
            build('1.2.3', self.out, self.vendor)
        self.assertEqual(archive.read_bytes(), b'truncated')
        inventory = self.vendor / 'notices/inventory.json'
        data = json.loads(inventory.read_bytes())
        del data['embedded']['mdurl']['source_notices']
        inventory.write_text(json.dumps(data))
        with self.assertRaisesRegex(ValueError, 'notice inventory'):
            build('1.2.3', self.out, self.vendor)

    def test_requires_inventory_review_for_new_notice_file(self):
        (self.vendor / 'notices/new-license.txt').write_text('More terms')
        with self.assertRaisesRegex(ValueError, 'reviewed inventory'):
            build('1.2.3', self.out, self.vendor)

    def test_installed_files_are_checked_against_release_even_if_rehashed(self):
        for directory in ['usr/lib/decklab', '_internal']:
            resources = self.root / directory
            target = resources / 'vendor/markdown-it'
            shutil.copytree(self.vendor, target)
            with self.subTest(directory=directory):
                self.assertEqual(verify_installed_markdown(resources), markdown_receipt(VENDOR))
                (target / 'LICENSE').write_bytes(b'different terms')
                with self.assertRaisesRegex(ValueError, 'differ from the release checkout'):
                    verify_installed_markdown(resources)
                (target / 'notices/mdurl/NODE-PARSER-LICENSE.txt').unlink()
                with self.assertRaisesRegex(ValueError, 'differ from the reviewed inventory'):
                    verify_installed_markdown(resources)

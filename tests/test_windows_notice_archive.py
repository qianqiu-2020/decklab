import hashlib
import json
from pathlib import Path
import tempfile
import unittest
import zipfile

from tools import windows_notice_archive as notices


class WindowsNativeNoticeArchiveTests(unittest.TestCase):
    def setUp(self):
        self.work = tempfile.TemporaryDirectory()
        self.addCleanup(self.work.cleanup)
        self.root = Path(self.work.name)
        data = b'Original license\r\n'
        digest = hashlib.sha256(data).hexdigest()
        catalog = json.dumps({'providers': {}, 'files': {'component/LICENSE': digest}}).encode()
        self.pins = {notices.HOST: hashlib.sha256(catalog).hexdigest()}
        self.rows = []
        for name, value in ((notices.HOST, catalog), ('native-source/component/LICENSE', data)):
            target = self.root / name
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(value)
            self.rows.append({'file': name, 'sha256': hashlib.sha256(value).hexdigest()})

    def test_logical_paths_and_byte_offsets_read_original_bytes(self):
        original = {r['file']: (self.root / r['file']).read_bytes() for r in self.rows}
        descriptor = notices.build(self.root, self.rows, self.pins)
        self.assertEqual(set(notices.verify(self.root, self.rows, self.pins, descriptor)), {notices.HOST})
        self.assertFalse((self.root / 'native-source').exists())
        self.assertTrue((self.root / notices.INDEX).is_file())
        with zipfile.ZipFile(self.root / notices.ARCHIVE) as packed:
            self.assertEqual({n: packed.read(n) for n in packed.namelist()}, original)
        text = (self.root / notices.INDEX).read_text(encoding='utf-8')
        table = json.loads(text.split('id="inventory">', 1)[1].split('</script>', 1)[0])
        with (self.root / notices.ARCHIVE).open('rb') as src:
            for name, start, size, digest in table['files']:
                src.seek(start)
                self.assertEqual(src.read(size), original[name])
                self.assertEqual(hashlib.sha256(original[name]).hexdigest(), digest)

    def test_verification_rejects_changed_index_and_forged_inventory_subset(self):
        descriptor = notices.build(self.root, self.rows, self.pins)
        with self.assertRaises(ValueError):
            notices.verify(self.root, self.rows[:1], self.pins, descriptor)
        (self.root / notices.INDEX).write_text('modified', encoding='utf-8')
        with self.assertRaisesRegex(ValueError, 'index changed'):
            notices.verify(self.root, self.rows, self.pins, descriptor)

    def test_rejects_unlisted_or_unsafe_paths_without_removing_originals(self):
        extra = self.root / 'native-source/unlisted'
        extra.write_bytes(b'additional data')
        with self.assertRaisesRegex(ValueError, 'unlisted or missing'):
            notices.build(self.root, self.rows, self.pins)
        self.assertEqual(extra.read_bytes(), b'additional data')
        for path in ('native-source/../other', 'native-source//other', '../other', 'native-source/C:/other'):
            with self.subTest(path=path), self.assertRaises(ValueError):
                notices.expected_files([{'file': path, 'sha256': '0' * 64}])

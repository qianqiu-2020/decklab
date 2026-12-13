"""Review package inputs only. No Fastboot command is executed."""
import base64
import hashlib
import json
from pathlib import Path
import tempfile
import unittest

from tools.release_inputs.fastboot_examples import FILENAME, load_examples, stage_examples
from tools.release_inputs.updates import write_packaged_update_channel
from tools.verify_release import inspect_edition


class FastbootExampleTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.source = self.root / 'examples.json'
        self.payload = b'example bytes'
        self.file = dict(base64=base64.b64encode(self.payload).decode('ascii'),
                         sha256=hashlib.sha256(self.payload).hexdigest())
        self.example = dict(id='sample', name='Sample', description='Fixture',
                            script='fastboot getvar version\nstage "sample.bin"\ncontinue',
                            files={'sample.bin': self.file})
        write_packaged_update_channel(self.root, 'https://updates.example.test/repository/software/decklab')

    def write(self, *examples):
        self.source.write_text(json.dumps(dict(version=1, examples=examples)))

    def test_stage_and_readback_are_internal_only(self):
        self.write(self.example)
        stage_examples(self.root, self.source)
        path = self.root / FILENAME
        self.assertEqual(path.read_bytes(), self.source.read_bytes())
        self.assertEqual(load_examples(self.root)['sample']['files']['sample.bin'],
                         (self.payload, self.file['sha256']))
        self.assertEqual(inspect_edition(self.root), 'internal')
        write_packaged_update_channel(self.root)
        with self.assertRaises(ValueError):
            inspect_edition(self.root)
        with self.assertRaises(ValueError):
            load_examples(self.root)
        with self.assertRaises(ValueError):
            stage_examples(self.root, self.source)
        stage_examples(self.root)
        self.assertEqual(load_examples(self.root), {})
        self.assertEqual(inspect_edition(self.root), 'community')

    def test_stage_and_release_inspection_reject_invalid_examples(self):
        for name, entries in (
            ('duplicate', [self.example, self.example]),
            ('digest', [dict(self.example, files={'sample.bin': dict(self.file, sha256='0' * 64)})]),
            ('path', [dict(self.example, files={'../sample.bin': self.file})]),
            ('extra action', [dict(self.example, script=self.example['script'] + '\nreboot')]),
            ('wrong file', [dict(self.example, script='stage other.bin\ncontinue')]),
        ):
            with self.subTest(name=name):
                self.write(*entries)
                with self.assertRaises(ValueError):
                    stage_examples(self.root, self.source)
                target = self.root / FILENAME
                self.assertFalse(target.exists())
                target.write_bytes(self.source.read_bytes())
                with self.assertRaises(ValueError):
                    inspect_edition(self.root)

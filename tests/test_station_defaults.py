import json
from pathlib import Path
import tempfile
import unittest

from tools.release_inputs.station_defaults import (FILENAME, IMAGE_BROWSE, MODEL_URL, TITANX_BROKER,
                                                   TITANX_URL, write_packaged_defaults)
from tools.release_inputs.updates import write_packaged_update_channel
from tools.verify_release import inspect_edition


class StationDefaultsTests(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.resources = [self.root / 'usr/lib/decklab', self.root / '_internal']
        for path in self.resources:
            path.mkdir(parents=True)
            write_packaged_update_channel(path, 'https://releases.example.test/repository/software/decklab')
        self.source = self.root / 'defaults.json'
        self.defaults = {MODEL_URL: 'https://models.example.test/v1', IMAGE_BROWSE: 'https://images.example.test/'}
        self.defaults.update({TITANX_URL: 'https://cases.example.test', TITANX_BROKER: 'ssl://broker.example.test:8883'})
        self.source.write_text(json.dumps(self.defaults), encoding='utf-8-sig')

    def test_both_packages_use_identical_defaults(self):
        contents = []
        for root in self.resources:
            write_packaged_defaults(root, self.source)
            contents.append((root / FILENAME).read_bytes())
            self.assertEqual(inspect_edition(root), 'internal')
            self.assertEqual(json.loads(contents[-1].decode('utf-8')), self.defaults)
        self.assertEqual(contents[0], contents[1])

    def test_private_input_is_rejected_in_the_community_package(self):
        root = self.resources[0]
        write_packaged_defaults(root, self.source)
        write_packaged_update_channel(root)
        with self.assertRaisesRegex(ValueError, 'internal release channel'):
            write_packaged_defaults(root, self.source)
        with self.assertRaisesRegex(ValueError, 'community package'):
            inspect_edition(root)
        write_packaged_defaults(root)
        self.assertEqual(inspect_edition(root), 'community')

    def test_build_and_acceptance_reject_invalid_fields_or_urls(self):
        root = self.resources[0]
        malformed = (json.dumps({TITANX_URL: 'http://cases.example.test'}),
                     json.dumps({TITANX_URL: 'https://cases.example.test/?key=sample'}),
                     json.dumps({TITANX_BROKER: 'ssl://user@broker.example.test:8883'}),
                     json.dumps({TITANX_BROKER: 'tcp://broker.example.test'}),
                     json.dumps({TITANX_BROKER: 'ssl://broker.example.test:8883/private'}),
                     json.dumps({TITANX_BROKER: 'tcp://broker.example.test:99999'}),
                     json.dumps({**self.defaults, 'DECKLAB_DEVICE_AGENT_KEY': 'fixture'}),
                     json.dumps({MODEL_URL: 'https://user@models.example.test/v1'}),
                     json.dumps({MODEL_URL: 'https://models.example.test/\0'}),
                     json.dumps({IMAGE_BROWSE: 'http://images.example.test/'}),
                     f'{{"{MODEL_URL}":"https://one.example.test","{MODEL_URL}":"https://two.example.test"}}')
        for value in malformed:
            with self.subTest(value=value):
                self.source.write_text(value)
                with self.assertRaises(ValueError):
                    write_packaged_defaults(root, self.source)
                (root / FILENAME).write_text(value)
                with self.assertRaises(ValueError):
                    inspect_edition(root)

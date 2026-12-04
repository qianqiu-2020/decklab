import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

from decklab_core.station_defaults import FILENAME, IMAGE_BROWSE, MODEL_URL, apply_packaged_defaults, write_packaged_defaults
from decklab_core.updates import write_packaged_update_channel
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
        self.source.write_text(json.dumps(self.defaults), encoding='utf-8-sig')

    def test_both_packages_use_identical_defaults_and_honor_environment_overrides(self):
        contents = []
        for root in self.resources:
            write_packaged_defaults(root, self.source)
            contents.append((root / FILENAME).read_bytes())
            self.assertEqual(inspect_edition(root), 'internal')
            environment = {MODEL_URL: 'https://override.example.test/v1'}
            apply_packaged_defaults(root, environment)
            self.assertEqual(environment, {MODEL_URL: 'https://override.example.test/v1',
                                           IMAGE_BROWSE: self.defaults[IMAGE_BROWSE]})
        self.assertEqual(contents[0], contents[1])

    def test_private_input_is_rejected_in_the_community_package(self):
        root = self.resources[0]
        write_packaged_defaults(root, self.source)
        write_packaged_update_channel(root)
        with self.assertRaisesRegex(ValueError, 'internal release channel'):
            write_packaged_defaults(root, self.source)
        environment = {}
        apply_packaged_defaults(root, environment)
        self.assertEqual(environment, {})
        with self.assertRaisesRegex(ValueError, 'community package'):
            inspect_edition(root)
        write_packaged_defaults(root)
        self.assertEqual(inspect_edition(root), 'community')

    def test_packaging_and_verification_do_not_import_the_web_agent(self):
        with patch.dict(sys.modules, {'decklab_core.device_agent': None}):
            for root in self.resources:
                write_packaged_defaults(root, self.source)
                self.assertEqual(inspect_edition(root), 'internal')

    def test_build_and_acceptance_reject_invalid_fields_or_urls(self):
        root = self.resources[0]
        malformed = (json.dumps({**self.defaults, 'DECKLAB_DEVICE_AGENT_KEY': 'fixture'}),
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
        (root / FILENAME).write_text(json.dumps({MODEL_URL: 'https://models.example.test/\0'}))
        environment = {}
        apply_packaged_defaults(root, environment)
        self.assertEqual(environment, {})

    @unittest.skipIf(sys.platform == 'win32', 'Windows applies defaults in its launcher')
    def test_linux_config_bootstrap_feeds_catalog_and_agent_then_preserves_saved_settings(self):
        resources = self.resources[0]
        write_packaged_defaults(resources, self.source)
        base = self.root / 'board-data'
        base.mkdir()
        environment = {key: value for key, value in os.environ.items() if not key.startswith('DECKLAB_')}
        environment['DECKLAB_BASE'] = str(base)
        probe = '''
import json
from pathlib import Path
import sys
from decklab_core import station_defaults
station_defaults.ROOT = Path(sys.argv[1])
from decklab_core.config import SETTINGS
from decklab_core.device_agent import model_settings
from decklab_core.image_catalog import configured_sources
catalog = configured_sources()['internal']
print(json.dumps([SETTINGS.effective()['environment']['IMAGE_INTERNAL_BROWSE'], catalog['browse'], model_settings()[0]]))
'''

        def launch():
            return json.loads(subprocess.check_output([sys.executable, '-B', '-c', probe, str(resources)],
                                                      env=environment, text=True))

        self.assertEqual(launch(), ['https://images.example.test/',
                                    'https://images.example.test/service/rest/repository/browse/image/',
                                    'https://models.example.test/v1/chat/completions'])
        (base / 'web-settings.json').write_text(json.dumps({'version': 1, 'environment': {
            'IMAGE_INTERNAL_BROWSE': 'https://saved-images.example.test/'}}))
        (base / 'device-agent.json').write_text(json.dumps({'url': 'https://saved-models.example.test/v1', 'key': 'fixture'}))
        self.assertEqual(launch(), ['https://saved-images.example.test/',
                                    'https://saved-images.example.test/service/rest/repository/browse/image/',
                                    'https://saved-models.example.test/v1/chat/completions'])


if __name__ == '__main__':
    unittest.main()

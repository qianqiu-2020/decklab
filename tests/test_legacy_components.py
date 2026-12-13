import hashlib
import json
from pathlib import Path
import tempfile
import unittest

from tools.release_inputs.legacy_components import FILENAME, read_legacy_components, stage_legacy_components
from tools.release_inputs.visual_suites import load_catalogue


class LegacyComponentTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.resources = self.root / 'resources'
        self.resources.mkdir()
        self.source = self.root / 'organization.json'
        self.exe = self.root / 'reviewed-helper'
        self.exe.write_bytes(b'reviewed fixture')
        self.source.write_text(json.dumps({
            'stream_v2_executors': [hashlib.sha256(self.exe.read_bytes()).hexdigest()],
            'login_actions': {'LEGACY-1': 'sign-in'}
        }))

    def test_staged_legacy_executor_pins_preserve_reviewed_hashes(self):
        stage_legacy_components(self.resources, 'internal', self.source)
        self.assertEqual(read_legacy_components(self.resources), json.loads(self.source.read_bytes()))
        stage_legacy_components(self.resources, 'community')
        self.assertEqual(read_legacy_components(self.resources), {'stream_v2_executors': [], 'login_actions': {}})

    def test_private_catalogue_upgrade_and_community_staging(self):
        stage_legacy_components(self.resources, 'internal', self.source)
        path = self.root / 'visual-cases.json'
        row = dict(id='LEGACY-1', title='Legacy', session='login', desktop='interact',
                   steps='Sign in', assertion='See the desktop')
        path.write_text(json.dumps({'gui_checks': [row]}))
        raw = path.read_bytes()
        self.assertEqual(load_catalogue(path, component_root=self.resources)['cases'][0]['login_action'], 'sign-in')
        self.assertEqual(path.read_bytes(), raw)
        stage_legacy_components(self.resources, 'community')
        self.assertFalse((self.resources / FILENAME).exists())
        with self.assertRaises(ValueError) as failure:
            load_catalogue(path, component_root=self.resources)
        self.assertIn('login_action', str(failure.exception.__cause__))
        with self.assertRaisesRegex(ValueError, 'internal channel'):
            stage_legacy_components(self.resources, 'community', self.source)
        row['login_action'] = 'lock-unlock'
        path.write_text(json.dumps({'gui_checks': [row]}))
        stage_legacy_components(self.resources, 'internal', self.source)
        self.assertEqual(load_catalogue(path, component_root=self.resources)['cases'][0]['login_action'], 'lock-unlock')

    def test_invalid_inputs_fail_packaging_before_altering_output(self):
        stage_legacy_components(self.resources, 'internal', self.source)
        before = (self.resources / FILENAME).read_bytes()
        for invalid in ({'stream_v2_executors': [True]}, {'login_actions': {'EXAMPLE': 'unknown'}}, {'other': 1}):
            with self.subTest(invalid=invalid):
                self.source.write_text(json.dumps(invalid))
                with self.assertRaises(ValueError):
                    stage_legacy_components(self.resources, 'internal', self.source)
                self.assertEqual((self.resources / FILENAME).read_bytes(), before)

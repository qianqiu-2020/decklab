import hashlib
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from decklab_core.flash_runner import _executor_capabilities, executor_capabilities
from decklab_core.legacy_components import FILENAME, stage_legacy_components
from decklab_core.visual_suites import load_catalogue
from decklab_core.device_agent_chats import ChatError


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
        self.addCleanup(_executor_capabilities.cache_clear)

    def test_legacy_installed_executor_requires_reviewed_bytes_and_cannot_override_a_denial(self):
        stage_legacy_components(self.resources, 'internal', self.source)
        reply = subprocess.CompletedProcess([], 0, stdout=b'{"eeprom_identity":true}')
        with patch('decklab_core.config.STATIC', str(self.resources)), \
                patch('decklab_core.flash_runner.subprocess.run', return_value=reply) as run:
            self.assertIn('stream_flash_v2', executor_capabilities([str(self.exe)]))
            self.assertIn('stream_flash_v2', executor_capabilities([str(self.exe)]))
            self.assertEqual(run.call_count, 1)
            self.exe.write_bytes(b'new unreviewed build')
            self.assertNotIn('stream_flash_v2', executor_capabilities([str(self.exe)]))
            denying = self.root / 'denying-helper'
            denying.write_bytes(b'reviewed fixture')
            reply.stdout = b'{"stream_flash_v2":false}'
            self.assertNotIn('stream_flash_v2', executor_capabilities([str(denying)]))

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
        with self.assertRaisesRegex(ChatError, 'login_action'):
            load_catalogue(path, component_root=self.resources)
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

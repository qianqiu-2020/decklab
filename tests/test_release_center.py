import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from tools.release_center import Center, OCI_REVISION, published_image, source_at
from tools.release_inputs.version import __version__


PREVIOUS_IMAGE = 'registry.example.test/center@sha256:' + '1' * 64
NEW_IMAGE = 'registry.example.test/center@sha256:' + '2' * 64
SOURCE = 'a' * 40


class CenterSourceTests(unittest.TestCase):
    def test_browser_stage_includes_shared_workbench_inputs(self):
        root = Path(__file__).resolve().parents[1]
        recipe = root / 'packaging/kubernetes/fleet-center/Dockerfile'
        instructions = recipe.read_text().splitlines()
        paths = recipe.with_suffix('.dockerignore').read_text().splitlines()
        for pattern, names in [('examples/serial-drivers/*.json', ['*.json']),
                               ('native/mcp-gateway/internal/desktopentry/open.*', ['open.js', 'open.d.ts'])]:
            folder = pattern.rsplit('/', 1)[0] + '/'
            copy = f'COPY {pattern} {folder}'
            self.assertLess(instructions.index(copy), instructions.index('RUN node frontend/build.mjs'))
            for name in names:
                self.assertIn('!' + folder + name, paths)

    def test_image_and_release_use_the_same_committed_version(self):
        root = Path(__file__).resolve().parents[1]
        version = 'tools/release_inputs/version.py'
        recipe = root / 'packaging/kubernetes/fleet-center/Dockerfile'
        self.assertIn('COPY ' + version + ' /source/version.py', recipe.read_text().splitlines())
        self.assertIn('!' + version, recipe.with_suffix('.dockerignore').read_text().splitlines())
        with patch('tools.release_center.output', side_effect=[SOURCE, (root / version).read_text()]) as git:
            self.assertEqual(source_at('HEAD'), (SOURCE, __version__))
        self.assertEqual(git.call_args.args, ('git', 'show', SOURCE + ':' + version))


class LocalCenter(Center):
    def __init__(self, state):
        self.state = state
        self.repository = 'registry.example.test/center'
        self.container = 'center'
        self.image = PREVIOUS_IMAGE
        self.version = '1.19.180'
        self.source = 'b' * 40
        self.snapshots = []
        self.transitions = []
        self.failure = None

    def deployment(self):
        return {'spec': {'template': {'spec': {'containers': [{'name': 'center', 'image': self.image}]}}}}

    def status(self):
        return dict(image=self.image, health={'version': self.version}, source=self.source, ready_replicas=1)

    def snapshot(self, image, destination):
        self.snapshots.append(image)
        destination.write_bytes(b'fixture')
        return '3' * 64

    def switch(self, expected, desired):
        assert self.read_receipt()['backup_sha256'] == '3' * 64
        assert (self.state / 'before.sqlite3').is_file()
        assert self.image == expected
        self.transitions.append((expected, desired))
        self.image = desired

    def ready(self, image, version):
        if image == NEW_IMAGE and self.failure:
            raise self.failure
        if self.image != image:
            raise ValueError('Wrong image')
        self.version = version
        self.source = SOURCE if self.image == NEW_IMAGE else 'b' * 40
        return self.status()


class CenterReleaseTests(unittest.TestCase):
    def setUp(self):
        root = tempfile.TemporaryDirectory()
        self.addCleanup(root.cleanup)
        self.center = LocalCenter(Path(root.name))
        source = patch('tools.release_center.source_at', return_value=(SOURCE, '1.19.181'))
        publish = patch('tools.release_center.published_image', return_value=NEW_IMAGE)
        self.addCleanup(source.stop)
        self.addCleanup(publish.stop)
        source.start()
        self.publish = publish.start()

    def test_deploy_saves_backup_then_switches_and_repeat_is_a_noop(self):
        receipt = self.center.deploy('HEAD')
        self.assertEqual(receipt['result'], 'deployed')
        self.assertEqual(self.center.read_receipt(), receipt)
        self.assertEqual(self.center.deploy('HEAD')['result'], 'already-deployed')
        self.assertEqual(self.center.snapshots, [PREVIOUS_IMAGE])
        self.assertEqual(self.center.transitions, [(PREVIOUS_IMAGE, NEW_IMAGE)])
        self.publish.assert_called_once()

    def test_unhealthy_release_restores_the_previous_image(self):
        self.center.failure = ValueError('Health check failed')
        with self.assertRaisesRegex(ValueError, 'Health check failed'):
            self.center.deploy('HEAD')
        self.assertEqual(self.center.transitions, [(PREVIOUS_IMAGE, NEW_IMAGE), (NEW_IMAGE, PREVIOUS_IMAGE)])
        receipt = self.center.read_receipt()
        self.assertEqual(receipt['result'], 'rolled-back')
        self.assertEqual(receipt['final']['health']['version'], '1.19.180')

    def test_interrupted_rollout_resumes_without_another_build_or_backup(self):
        self.center.failure = KeyboardInterrupt()
        with self.assertRaises(KeyboardInterrupt):
            self.center.deploy('HEAD')
        self.assertEqual(self.center.read_receipt()['result'], 'prepared')
        self.center.failure = None
        self.assertEqual(self.center.deploy('HEAD')['result'], 'deployed')
        self.assertEqual(self.center.transitions, [(PREVIOUS_IMAGE, NEW_IMAGE)])
        self.assertEqual(self.center.snapshots, [PREVIOUS_IMAGE])
        self.publish.assert_called_once()

    def test_rollback_will_not_replace_an_unrelated_deployment(self):
        self.center.deploy('HEAD')
        self.center.image = 'registry.example.test/center@sha256:' + '4' * 64
        with self.assertRaisesRegex(ValueError, 'does not match'):
            self.center.rollback()
        self.assertEqual(len(self.center.transitions), 1)

    def test_json_patch_guards_current_image_and_preserves_other_fields(self):
        deployment = self.center.deployment()
        with patch.object(self.center, 'deployment', return_value=deployment), patch('tools.release_center.run') as run:
            self.center.command = ('kubectl', '-n', 'example')
            self.center.name = 'decklab-center'
            Center.switch(self.center, PREVIOUS_IMAGE, NEW_IMAGE)
        patch_doc = json.loads(run.call_args.args[-1])
        prefix = '/spec/template/spec/containers/0'
        self.assertEqual(patch_doc, [
            {'op': 'test', 'path': prefix + '/name', 'value': 'center'},
            {'op': 'test', 'path': prefix + '/image', 'value': PREVIOUS_IMAGE},
            {'op': 'replace', 'path': prefix + '/image', 'value': NEW_IMAGE},
        ])


class CenterRegistryTests(unittest.TestCase):
    def test_harbor_missing_artifact_starts_a_build_but_denial_does_not(self):
        repository = 'registry.example.test/center'
        missing = subprocess.CompletedProcess([], 1, '', 'Error: GET https://registry.example.test/v2/center: '
                                               'NOT_FOUND: artifact center:go-fixture not found\n')
        ok = subprocess.CompletedProcess([], 0)
        metadata = {'architecture': 'amd64', 'config': {'Labels': {OCI_REVISION: SOURCE}}}
        with patch('tools.release_center.subprocess.run', side_effect=[missing, ok]), \
                patch('tools.release_center.render_image') as build, patch('tools.release_center.run'), \
                patch('tools.release_center.output', side_effect=['1.19.181', NEW_IMAGE.split('@')[1]]), \
                patch('tools.release_center.image_config', return_value=metadata):
            self.assertEqual(published_image(repository, SOURCE, '1.19.181'), NEW_IMAGE)
            build.assert_called_once()
        denied = subprocess.CompletedProcess([], 1, '', 'UNAUTHORIZED: authentication required')
        with patch('tools.release_center.subprocess.run', return_value=denied), \
                patch('tools.release_center.render_image') as build:
            with self.assertRaisesRegex(ValueError, 'Could not look up'):
                published_image(repository, SOURCE, '1.19.181')
            build.assert_not_called()

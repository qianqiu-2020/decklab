import gzip
import hashlib
import io
import json
from pathlib import Path
import subprocess
import tarfile
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from tools.release_inputs import __version__, hermes_component
from tools import build_hermes_component
from tools.verify_release import inspect_hermes_archive


class HermesComponentTests(unittest.TestCase):
    image = 'decklab/hermes-agent:0123456789ab'

    def archive(self, tags=None, *, platform='linux', architecture='amd64', **extra):
        raw = json.dumps({'os': platform, 'architecture': architecture}).encode()
        config = hashlib.sha256(raw).hexdigest()
        name = 'blobs/sha256/' + config
        manifest = [{'Config': name, 'RepoTags': tags if tags is not None else [self.image], 'Layers': []}]
        source = io.BytesIO()
        with tarfile.open(fileobj=source, mode='w:gz') as archive:
            for path, content in (('manifest.json', json.dumps(manifest).encode()), (name, raw), *extra.items()):
                item = tarfile.TarInfo(path)
                item.size = len(content)
                archive.addfile(item, io.BytesIO(content))
        return source.getvalue(), 'sha256:' + config

    def oci_archive(self, config_override=None):
        _, config = self.archive()
        manifest = json.dumps({'schemaVersion': 2, 'config': {'digest': config_override or config}, 'layers': []}).encode()
        digest = hashlib.sha256(manifest).hexdigest()
        index = {'schemaVersion': 2, 'manifests': [{
            'digest': 'sha256:' + digest, 'size': len(manifest),
            'annotations': {'io.containerd.image.name': 'docker.io/' + self.image,
                            'org.opencontainers.image.ref.name': self.image.split(':', 1)[1]},
        }]}
        archive, _ = self.archive(**{'index.json': json.dumps(index).encode(), 'blobs/sha256/' + digest: manifest})
        return archive, config, 'sha256:' + digest

    def test_verified_image_identity_matches_only_its_configuration_or_manifest(self):
        archive, config, manifest = self.oci_archive()
        stream = io.BytesIO(archive)
        image = hermes_component.image_archive_identity(stream, self.image)
        self.assertEqual(stream.tell(), 0)
        self.assertTrue(image.matches(config))
        self.assertTrue(image.matches(manifest))
        self.assertFalse(image.matches(None))
        self.assertFalse(image.matches('sha256:' + '0' * 64))
        classic, _ = self.archive()
        image = hermes_component.image_archive_identity(io.BytesIO(classic), self.image)
        self.assertTrue(image.matches(config))
        self.assertFalse(image.matches(manifest))
        self.assertFalse(image.matches(None))

    def test_rejects_other_tags_and_unsupported_image_platforms(self):
        other, _ = self.archive([self.image, 'unrelated/image:tag'])
        with self.assertRaisesRegex(ValueError, '镜像标签'):
            hermes_component.image_archive_id(io.BytesIO(other), self.image)
        for platform, architecture in [('linux', 'unknown'), ('windows', 'amd64')]:
            with self.subTest(platform=platform, architecture=architecture):
                archive, _ = self.archive(platform=platform, architecture=architecture)
                with self.assertRaises(ValueError):
                    hermes_component.image_archive_id(io.BytesIO(archive), self.image)

    def test_containerd_manifest_must_reference_the_verified_configuration(self):
        archive, _, _ = self.oci_archive('sha256:' + 'a' * 64)
        with self.assertRaisesRegex(ValueError, 'OCI 配置'):
            hermes_component.image_archive_id(io.BytesIO(archive), self.image)

    def test_export_from_containerd_preserves_the_public_configuration_id(self):
        archive, config, manifest = self.oci_archive()
        with TemporaryDirectory() as directory, \
             patch.object(build_hermes_component, 'docker_command', return_value='docker'), \
             patch.object(build_hermes_component, 'image_inputs', return_value=(self.image, {})), \
             patch.object(build_hermes_component, 'engine_image_id', return_value=manifest), \
             patch.object(build_hermes_component.subprocess, 'Popen') as popen:
            process = popen.return_value.__enter__.return_value
            process.stdout = io.BytesIO(gzip.decompress(archive))
            process.wait.return_value = 0
            path = Path(directory) / 'worker.tar.gz'
            result = build_hermes_component.build(path)
            self.assertEqual(result['image_id'], config)
            self.assertEqual(result['sha256'], hashlib.sha256(path.read_bytes()).hexdigest())

    def test_rejects_additional_tags_in_legacy_and_oci_archive_indexes(self):
        variants = {
            'repositories': {'decklab/hermes-agent': {'0123456789ab': 'fixture', 'another-tag': 'fixture'}},
            'index.json': {'manifests': [{'annotations': {
                'io.containerd.image.name': 'docker.io/unrelated/image:tag',
                'org.opencontainers.image.ref.name': '0123456789ab',
            }}]},
        }
        for filename, content in variants.items():
            with self.subTest(filename=filename):
                archive, _ = self.archive(**{filename: json.dumps(content).encode()})
                with self.assertRaisesRegex(ValueError, '标签'):
                    hermes_component.image_archive_id(io.BytesIO(archive), self.image)

    def test_release_readback_binds_filename_digest_and_current_worker_tag(self):
        archive, expected = self.archive()
        digest = hashlib.sha256(archive).hexdigest()
        with TemporaryDirectory() as directory:
            path = Path(directory) / f'decklab-{__version__}-hermes-linux-amd64.tar.gz'
            path.write_bytes(archive)
            with patch('tools.verify_release.image_inputs', return_value=(self.image, {})):
                report = inspect_hermes_archive(path, __version__, digest)
                self.assertEqual((report['image_id'], report['platform']), (expected, 'linux/amd64'))
                with self.assertRaisesRegex(ValueError, 'release version'):
                    inspect_hermes_archive(path, '1.0.0', digest)
                with self.assertRaisesRegex(ValueError, 'published SHA-256'):
                    inspect_hermes_archive(path, __version__, '0' * 64)
                arm, _ = self.archive(architecture='arm64')
                path.write_bytes(arm)
                with self.assertRaisesRegex(ValueError, 'linux/amd64'):
                    inspect_hermes_archive(path, __version__, hashlib.sha256(arm).hexdigest())
            path.write_bytes(archive)
            with self.assertRaisesRegex(ValueError, '镜像标签'):
                inspect_hermes_archive(path, __version__, digest)

    def test_engine_inspect_error_is_not_treated_as_absent_image(self):
        with patch.object(hermes_component.subprocess, 'run',
                          return_value=subprocess.CompletedProcess([], 1, b'', b'permission denied')):
            with self.assertRaisesRegex(ValueError, '无法核对'):
                hermes_component.engine_image_id('docker', self.image)
        with patch.object(hermes_component.subprocess, 'run',
                          return_value=subprocess.CompletedProcess([], 1, b'', b'Error: No such image: fixture')):
            self.assertIsNone(hermes_component.engine_image_id('docker', self.image))

    def test_windows_docker_cli_can_be_discovered_without_a_process_path_refresh(self):
        for variable, relative in (
            ('ProgramFiles', 'Rancher Desktop/resources/resources/win32/bin/docker.exe'),
            ('LOCALAPPDATA', 'Programs/Rancher Desktop/resources/resources/win32/bin/docker.exe'),
            ('ProgramFiles', 'Docker/Docker/resources/bin/docker.exe'),
            ('LOCALAPPDATA', 'Programs/DockerDesktop/resources/bin/docker.exe'),
        ):
            with self.subTest(variable=variable, relative=relative), TemporaryDirectory() as directory, \
                    patch.object(hermes_component.sys, 'platform', 'win32'), \
                    patch.object(hermes_component.shutil, 'which', return_value=None) as which, \
                    patch.dict(hermes_component.os.environ, {variable: directory}, clear=True):
                path = Path(directory) / relative
                self.assertIsNone(hermes_component.docker_command())
                path.parent.mkdir(parents=True)
                path.touch()
                self.assertEqual(hermes_component.docker_command(), str(path))
                with patch.object(hermes_component.sys, 'platform', 'linux'):
                    self.assertIsNone(hermes_component.docker_command())
                which.return_value = str(Path(directory) / 'from-path/docker.exe')
                self.assertEqual(hermes_component.docker_command(), which.return_value)

    def test_mac_docker_app_without_path(self):
        with TemporaryDirectory() as directory, patch.object(hermes_component.sys, 'platform', 'darwin'), \
                patch.object(hermes_component.shutil, 'which', return_value=None) as which, \
                patch.dict(hermes_component.os.environ, {'HOME': directory}, clear=True):
            app = Path(directory) / 'Applications/Docker.app/Contents/Resources/bin/docker'
            app.parent.mkdir(parents=True)
            app.touch(mode=0o700)
            self.assertEqual(hermes_component.docker_command(), str(app))
            with patch.object(hermes_component.os, 'access', return_value=False):
                self.assertIsNone(hermes_component.docker_command())
            which.return_value = str(Path(directory) / 'custom/docker')
            self.assertEqual(hermes_component.docker_command(), which.return_value)

    def test_docker_desktop_does_not_consult_relative_fallback_directories(self):
        with patch.object(hermes_component.sys, 'platform', 'win32'), \
                patch.object(hermes_component.shutil, 'which', return_value=None), \
                patch.dict(hermes_component.os.environ, {'LOCALAPPDATA': 'relative'}, clear=True), \
                patch.object(Path, 'is_file') as is_file:
            self.assertIsNone(hermes_component.docker_command())
            is_file.assert_not_called()
